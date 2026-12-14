package meta

import (
	"crypto/rand"
	"database/sql"
	"fmt"
	"time"
)

//---------- node_meta（节点自身属性） ----------

//NodeName 本节点持久同步身份：首取随机生成并落库，此后跨重启稳定。
//hostname+pid 式身份每次重启注册成新对端，死名的旧 ack 会压制 MinPeerAck
//（墓碑 GC 与 sync_log 裁剪）直到 30 天逐出
func (m *Meta) NodeName() string {
	var name string
	if err := m.db.QueryRow(`SELECT v FROM node_meta WHERE k='node_name'`).Scan(&name); err == nil && name != "" {
		return name
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	name = fmt.Sprintf("n%x", b)
	if _, err := m.db.Exec(`INSERT OR IGNORE INTO node_meta(k,v) VALUES('node_name',?)`, name); err != nil {
		return name //落库失败退回内存值：本轮进程内仍一致，重启后重新生成
	}
	return name
}

//---------- events（全变更事件流水 F13） ----------

//EventRow events 表行
type EventRow struct {
	ID     int64
	Path   string
	Kind   string
	Actor  string
	Detail string
	At     int64
}

//AddEvent 追加事件（在调用方事务内执行保证与业务变更原子）
func AddEvent(r runner, path, kind, actor, detail string) error {
	_, err := r.Exec(`INSERT INTO events(path,kind,actor,detail,at) VALUES(?,?,?,?,?)`,
		path, kind, nullStr(actor), nullStr(detail), Now())
	return err
}

//ListEvents 路径事件流（新→旧）
func (m *Meta) ListEvents(path string, limit int) ([]*EventRow, error) {
	q := `SELECT id,path,kind,COALESCE(actor,''),COALESCE(detail,''),at FROM events WHERE path=?`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rs, err := m.db.Query(q, path)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*EventRow, 0, 8)
	for rs.Next() {
		e := &EventRow{}
		if err := rs.Scan(&e.ID, &e.Path, &e.Kind, &e.Actor, &e.Detail, &e.At); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rs.Err()
}

//---------- tombstones（删除防复活） ----------

//TombRow tombstones 表行
type TombRow struct {
	Path       string
	Mode       int
	FileID     string
	TombTime   int64
	ContentVer int64
	PurgeAfter int64
}

//UpsertTomb 写墓碑（INSERT OR REPLACE：同路径重复删除以新墓为准）
func UpsertTomb(r runner, t *TombRow) error {
	_, err := r.Exec(`INSERT OR REPLACE INTO tombstones(path,mode,file_id,tomb_time,content_ver,purge_after) VALUES(?,?,?,?,?,?)`,
		t.Path, t.Mode, nullStr(t.FileID), t.TombTime, t.ContentVer, t.PurgeAfter)
	return err
}

//GetTomb 取墓碑
func (m *Meta) GetTomb(path string) (*TombRow, bool, error) {
	t := &TombRow{}
	var fileID sql.NullString
	err := m.db.QueryRow(`SELECT path,mode,file_id,tomb_time,content_ver,purge_after FROM tombstones WHERE path=?`, path).
		Scan(&t.Path, &t.Mode, &fileID, &t.TombTime, &t.ContentVer, &t.PurgeAfter)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	t.FileID = fileID.String
	return t, true, nil
}

//DeleteTomb 撤墓碑（重传顶替/同步删除胜出/完成 GC）
func DeleteTomb(r runner, path string) error {
	_, err := r.Exec(`DELETE FROM tombstones WHERE path=?`, path)
	return err
}

//TombsDueGC 到期墓碑（purge_after 已过；是否可清还须全体对端确认，D18）
func (m *Meta) TombsDueGC(now int64) ([]*TombRow, error) {
	rs, err := m.db.Query(`SELECT path,mode,file_id,tomb_time,content_ver,purge_after FROM tombstones WHERE purge_after<=?`, now)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*TombRow, 0, 8)
	for rs.Next() {
		t := &TombRow{}
		var fileID sql.NullString
		if err := rs.Scan(&t.Path, &t.Mode, &fileID, &t.TombTime, &t.ContentVer, &t.PurgeAfter); err != nil {
			return nil, err
		}
		t.FileID = fileID.String
		list = append(list, t)
	}
	return list, rs.Err()
}

//AllTombs 全量墓碑（snapshot 下发）
func (m *Meta) AllTombs() ([]*TombRow, error) {
	rs, err := m.db.Query(`SELECT path,mode,file_id,tomb_time,content_ver,purge_after FROM tombstones`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*TombRow, 0, 8)
	for rs.Next() {
		t := &TombRow{}
		var fileID sql.NullString
		if err := rs.Scan(&t.Path, &t.Mode, &fileID, &t.TombTime, &t.ContentVer, &t.PurgeAfter); err != nil {
			return nil, err
		}
		t.FileID = fileID.String
		list = append(list, t)
	}
	return list, rs.Err()
}

//---------- sync_log（增量同步水位） ----------

//SyncRow sync_log 表行
type SyncRow struct {
	ID   int64
	Path string
	Kind string
}

//AppendSync 追加同步流水（调用方事务内；id 自增即全局水位）
func AppendSync(r runner, path, kind string) error {
	_, err := r.Exec(`INSERT INTO sync_log(path,kind) VALUES(?,?)`, path, kind)
	return err
}

//SyncSince 增量拉取（id 严格大于 since，升序）
func (m *Meta) SyncSince(since int64, limit int) ([]*SyncRow, error) {
	q := `SELECT id,path,kind FROM sync_log WHERE id>? ORDER BY id ASC`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rs, err := m.db.Query(q, since)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*SyncRow, 0, 64)
	for rs.Next() {
		s := &SyncRow{}
		if err := rs.Scan(&s.ID, &s.Path, &s.Kind); err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rs.Err()
}

//MaxSyncID 当前最大水位（首次全量判断/对端注册基线）
func (m *Meta) MaxSyncID() (int64, error) {
	var id sql.NullInt64
	err := m.db.QueryRow(`SELECT MAX(id) FROM sync_log`).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id.Int64, nil
}

//MaxSyncIDForPath 路径最大水位（墓碑确认制 GC：对端须越过该 id）
func (m *Meta) MaxSyncIDForPath(path string) (int64, error) {
	var id sql.NullInt64
	err := m.db.QueryRow(`SELECT MAX(id) FROM sync_log WHERE path=?`, path).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id.Int64, nil
}

//TrimSync 水位裁剪（删除 id<=belowID 的流水；belowID 由调用方按对端最小 ack 计算）
func (m *Meta) TrimSync(belowID int64) (int64, error) {
	if belowID <= 0 {
		return 0, nil
	}
	res, err := m.db.Exec(`DELETE FROM sync_log WHERE id<=?`, belowID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

//---------- peers（对端拉取水位，D18 墓碑 GC 依据） ----------

//PeerRow peers 表行
type PeerRow struct {
	Name    string
	LastAck int64
	Updated int64
}

//UpsertPeer 对端回报水位（首次见到的水位作为注册基线）
func (m *Meta) UpsertPeer(name string, lastAck int64) error {
	_, err := m.db.Exec(`INSERT INTO peers(name,last_ack,updated) VALUES(?,?,?)
ON CONFLICT(name) DO UPDATE SET last_ack=MAX(last_ack,excluded.last_ack), updated=excluded.updated`,
		name, lastAck, Now())
	return err
}

//MinPeerAck 全体对端最小 ack（false=尚无对端；墓碑 GC 需全部越过路径水位）
func (m *Meta) MinPeerAck() (int64, bool, error) {
	var ack sql.NullInt64
	err := m.db.QueryRow(`SELECT MIN(last_ack) FROM peers`).Scan(&ack)
	if err != nil {
		return 0, false, err
	}
	if !ack.Valid {
		return 0, false, nil
	}
	return ack.Int64, true, nil
}

//ListPeers 对端清单（诊断）
func (m *Meta) ListPeers() ([]*PeerRow, error) {
	rs, err := m.db.Query(`SELECT name,last_ack,updated FROM peers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*PeerRow, 0, 4)
	for rs.Next() {
		p := &PeerRow{}
		if err := rs.Scan(&p.Name, &p.LastAck, &p.Updated); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rs.Err()
}

//RemovePeer 摘除对端（下线清理）
func (m *Meta) RemovePeer(name string) error {
	_, err := m.db.Exec(`DELETE FROM peers WHERE name=?`, name)
	return err
}

//StalePeers 超期未回报对端（默认30天；逐出需告警，D18）
func (m *Meta) StalePeers(cutoffUnix int64) ([]*PeerRow, error) {
	rs, err := m.db.Query(`SELECT name,last_ack,updated FROM peers WHERE updated<?`, cutoffUnix)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	list := make([]*PeerRow, 0, 4)
	for rs.Next() {
		p := &PeerRow{}
		if err := rs.Scan(&p.Name, &p.LastAck, &p.Updated); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rs.Err()
}
