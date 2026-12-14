package mnfs

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/lib4go/security/md5"
)

//---------- 线协议 ----------

//fileWire 行线格式（delta/snapshot 共用）
type fileWire struct {
	Path       string `json:"path"`
	Mode       int    `json:"mode"`
	RefID      string `json:"ref_id,omitempty"`
	VerID      string `json:"ver_id,omitempty"`
	FileID     string `json:"file_id,omitempty"`
	OrigName   string `json:"orig_name,omitempty"`
	Ext        string `json:"ext,omitempty"`
	Size       int64  `json:"size"`
	MD5        string `json:"md5,omitempty"`
	Status     int    `json:"status"`
	ATime      int64  `json:"atime"`
	StageTime  int64  `json:"stage_time"`
	ContentVer int64  `json:"content_ver"`
	Hosts      string `json:"hosts,omitempty"`
}

func rowToWire(r *meta.FileRow) *fileWire {
	return &fileWire{
		Path: r.Path, Mode: r.Mode, RefID: r.RefID, VerID: r.VerID, FileID: r.FileID,
		OrigName: r.OrigName, Ext: r.Ext, Size: r.Size, MD5: r.MD5, Status: r.Status,
		ATime: r.ATime, StageTime: r.StageTime, ContentVer: r.ContentVer, Hosts: r.Hosts,
	}
}

func wireToRow(w *fileWire) *meta.FileRow {
	return &meta.FileRow{
		Path: w.Path, Mode: w.Mode, RefID: w.RefID, VerID: w.VerID, FileID: w.FileID,
		OrigName: w.OrigName, Ext: w.Ext, Size: w.Size, MD5: w.MD5, Status: w.Status,
		ATime: w.ATime, StageTime: w.StageTime, ContentVer: w.ContentVer, Hosts: w.Hosts,
	}
}

//tombWire 墓碑线格式
type tombWire struct {
	Path       string `json:"path"`
	Mode       int    `json:"mode"`
	FileID     string `json:"file_id,omitempty"`
	TombTime   int64  `json:"tomb_time"`
	ContentVer int64  `json:"content_ver"`
	PurgeAfter int64  `json:"purge_after"`
}

func tombToWire(t *meta.TombRow) *tombWire {
	return &tombWire{
		Path: t.Path, Mode: t.Mode, FileID: t.FileID, TombTime: t.TombTime,
		ContentVer: t.ContentVer, PurgeAfter: t.PurgeAfter,
	}
}

func wireToTomb(w *tombWire) *meta.TombRow {
	return &meta.TombRow{
		Path: w.Path, Mode: w.Mode, FileID: w.FileID, TombTime: w.TombTime,
		ContentVer: w.ContentVer, PurgeAfter: w.PurgeAfter,
	}
}

//deltaChange 单条增量
type deltaChange struct {
	ID   int64     `json:"id"`
	Path string    `json:"path"`
	Kind string    `json:"kind"`
	Row  *fileWire `json:"row,omitempty"`
	Tomb *tombWire `json:"tomb,omitempty"`
}

//deltaResponse 增量响应
type deltaResponse struct {
	Since   int64         `json:"since"`
	Max     int64         `json:"max"`
	Changes []deltaChange `json:"changes"`
}

//snapshotResponse 全量响应
type snapshotResponse struct {
	Max   int64       `json:"max"`
	Files []*fileWire `json:"files"`
	Tombs []*tombWire `json:"tombs"`
}

//---------- 服务端 ----------

//ServeDelta 增量服务：since 之后的变更 + 各路径当前行/墓碑（请求水位即对端 ack，D18）
func (m *Module) ServeDelta(since int64, limit int, peer string) (*deltaResponse, error) {
	if peer != "" {
		_ = m.mt.UpsertPeer(peer, since)
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	//水位先于批次读取，且仅推进到已返回批次尾：两读之间新落库/limit 截断的条目
	//不得被本响应 Max 越过——客户端按 Max 推进水位会永久跳过它们（且 ack 已记账，
	//墓碑确认制 GC 会误清未送达的删除）
	maxID, err := m.mt.MaxSyncID()
	if err != nil {
		return nil, err
	}
	rows, err := m.mt.SyncSince(since, limit)
	if err != nil {
		return nil, err
	}
	resp := &deltaResponse{Since: since, Max: maxID, Changes: make([]deltaChange, 0, len(rows))}
	for _, sr := range rows {
		ch := deltaChange{ID: sr.ID, Path: sr.Path, Kind: sr.Kind}
		if row, ok, _ := m.mt.GetFile(sr.Path); ok && row != nil {
			ch.Row = rowToWire(row)
		}
		if t, ok, _ := m.mt.GetTomb(sr.Path); ok && t != nil {
			ch.Tomb = tombToWire(t)
		}
		if ch.Row == nil && ch.Tomb == nil {
			continue //行墓皆失（已被GC）：无操作，水位由 Max 承载
		}
		resp.Changes = append(resp.Changes, ch)
	}
	if n := len(resp.Changes); n > 0 {
		resp.Max = resp.Changes[n-1].ID
	}
	return resp, nil
}

//ServeSnapshot 全量服务：全部行 + 全部墓碑（新节点引导/周期校准）
func (m *Module) ServeSnapshot() (*snapshotResponse, error) {
	files, err := m.mt.AllFiles()
	if err != nil {
		return nil, err
	}
	tombs, err := m.mt.AllTombs()
	if err != nil {
		return nil, err
	}
	maxID, err := m.mt.MaxSyncID()
	if err != nil {
		return nil, err
	}
	resp := &snapshotResponse{Max: maxID, Files: make([]*fileWire, 0, len(files)), Tombs: make([]*tombWire, 0, len(tombs))}
	for _, f := range files {
		resp.Files = append(resp.Files, rowToWire(f))
	}
	for _, t := range tombs {
		resp.Tombs = append(resp.Tombs, tombToWire(t))
	}
	return resp, nil
}

//SyncFileContent 按需拉内容：从所在区直读（不迁移、不激活）
func (m *Module) SyncFileContent(logical string) ([]byte, string, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, "", err
	}
	if !ok || row.Status == meta.StatusRecycled {
		//回收态不供内容：同步协议从不请求回收行（applyChange/快照均跳过），
		//可达此分支的只有未持凭证直打的旁路请求
		return nil, "", fmt.Errorf("文件不存在:%s", logical)
	}
	buff, err := m.readAll(m.zoneKeyByStatus(row))
	if err != nil {
		return nil, "", err
	}
	return buff, infs.GetContentType(logical), nil
}

//---------- 客户端 ----------

//syncer 增量同步器：周期拉各对端 delta，按 §10.2 规则合并
type syncer struct {
	m      *Module
	client *http.Client
	mu     sync.Mutex
	cursor map[string]int64 //peer 基址 → 已应用水位
}

func newSyncer(m *Module) *syncer {
	return &syncer{
		m:      m,
		client: &http.Client{Timeout: 5 * time.Minute},
		cursor: make(map[string]int64),
	}
}

func (s *syncer) getCursor(base string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor[base]
}

func (s *syncer) setCursor(base string, v int64) {
	s.mu.Lock()
	s.cursor[base] = v
	s.mu.Unlock()
}

//loop 同步主循环：启动先快照校准，此后按 SyncInterval 拉增量；周期快照兜底增量漂移
func (s *syncer) loop() {
	defer s.m.wg.Done()
	for _, peer := range s.m.c.SyncPeers {
		s.pullSnapshot(strings.TrimRight(peer, "/"))
	}
	t := time.NewTicker(time.Duration(s.m.c.SyncInterval) * time.Second)
	defer t.Stop()
	st := time.NewTicker(time.Hour) //周期快照校准（增量漂移/失败缺口的兜底对账）
	defer st.Stop()
	for {
		select {
		case <-s.m.doneCh:
			return
		case <-t.C:
			for _, peer := range s.m.c.SyncPeers {
				s.pullDelta(strings.TrimRight(peer, "/"))
			}
		case <-st.C:
			for _, peer := range s.m.c.SyncPeers {
				s.pullSnapshot(strings.TrimRight(peer, "/"))
			}
		}
	}
}

//pullSnapshot 快照校准：墓碑先行（删除优先），行按 content_ver 合并；本地多出的行不删（新上传未及扩散）。
//任一路径应用失败则不推进水位：下轮 delta since=0 全量重放现行态（ServeDelta 按路径供当前行/墓碑，幂等）
func (s *syncer) pullSnapshot(base string) {
	resp := &snapshotResponse{}
	if err := s.doJSON(http.MethodGet, base+infs.RMT_SYNC_SNAPSHOT, nil, resp); err != nil {
		hydra.G.Log().Warn("nfs.sync.snapshot.err", base, err)
		return
	}
	failed := false
	for _, t := range resp.Tombs {
		ch := deltaChange{Path: t.Path, Kind: "delete", Tomb: t}
		if err := s.applyChange(ch, base); err != nil {
			hydra.G.Log().Warn("nfs.sync.snapshot.tomb.err", t.Path, err)
			failed = true
		}
	}
	for _, w := range resp.Files {
		ch := deltaChange{Path: w.Path, Kind: "put", Row: w}
		if err := s.applyChange(ch, base); err != nil {
			hydra.G.Log().Warn("nfs.sync.snapshot.row.err", w.Path, err)
			failed = true
		}
	}
	if failed {
		return
	}
	s.setCursor(base, resp.Max)
	hydra.G.Log().Infof("nfs.sync.snapshot.done %s files=%d tombs=%d watermark=%d", base, len(resp.Files), len(resp.Tombs), resp.Max)
}

//pullDelta 增量拉取：单条失败不头堵整批（其余路径照常应用，已应用者下轮重放幂等），
//水位只推进到首个失败条目之前；全部成功才到响应 Max
func (s *syncer) pullDelta(base string) {
	since := s.getCursor(base)
	resp := &deltaResponse{}
	q := base + infs.RMT_SYNC_DELTA + "?since=" + strconv.FormatInt(since, 10) + "&limit=500"
	if err := s.doJSON(http.MethodGet, q, nil, resp); err != nil {
		hydra.G.Log().Warn("nfs.sync.delta.err", base, err)
		return
	}
	failID := int64(0)
	for _, ch := range resp.Changes {
		if err := s.applyChange(ch, base); err != nil {
			if failID == 0 {
				failID = ch.ID
			}
			hydra.G.Log().Warn("nfs.sync.apply.err", ch.Path, err)
			continue
		}
	}
	if failID > 0 {
		s.setCursor(base, failID-1)
		return
	}
	s.setCursor(base, resp.Max)
}

//applyChange §10.2 合并规则：
//墓碑：本地更新(content_ver更高)→保留+冲突事件；否则删除胜（清物理+删行+落墓）
//行：本地更新→不回退+冲突事件；同版同态→hosts 并集；否则远端胜（补物理+覆盖行）
func (s *syncer) applyChange(ch deltaChange, peerBase string) error {
	m := s.m
	local, lok, lerr := m.mt.GetFile(ch.Path)
	if lerr != nil {
		return lerr
	}
	if ch.Tomb != nil {
		if lok && local.ContentVer > ch.Tomb.ContentVer {
			//本地更新胜：保留内容并继续传播（对端拉到更高版本会撤墓复活）
			return m.mt.WithTx(func(tx *sql.Tx) error {
				if err := meta.AddEvent(tx, ch.Path, "conflict", "sync", "tomb-vs-newer-local"); err != nil {
					return err
				}
				return meta.AppendSync(tx, ch.Path, "conflict")
			})
		}
		//墓碑回声幂等：行已失且本地墓碑与来值同源（对端在转播本端已持有的同一删除）。
		//任何重放都会产出新水位，引发 delete↔delete 无限回声——确认制GC的 minAck 永远
		//追不上滚动的 MaxSyncIDForPath，墓碑永不清除且 sync_log 无界膨胀。
		if !lok {
			if et, ok, _ := m.mt.GetTomb(ch.Path); ok && et != nil &&
				et.TombTime == ch.Tomb.TombTime && et.ContentVer == ch.Tomb.ContentVer &&
				et.PurgeAfter == ch.Tomb.PurgeAfter && et.FileID == ch.Tomb.FileID {
				return nil
			}
		}
		//删除胜：三区物理清除 + 删行 + 落墓（沿用远端 ver/purge_after）
		mode := ch.Tomb.Mode
		if lok {
			mode = local.Mode
			m.removePhysicalAll(local)
		} else {
			m.st.Delete(workKey(ch.Path))
			m.st.Delete(archiveKey(mode, ch.Path))
			m.st.Delete(recycleKey(mode, ch.Path))
		}
		if m.hist != nil {
			m.hist.Remove(ch.Path)
		}
		tomb := wireToTomb(ch.Tomb)
		tomb.Mode = mode
		return m.mt.WithTx(func(tx *sql.Tx) error {
			if lok {
				if _, err := meta.DeleteFile(tx, ch.Path); err != nil {
					return err
				}
			}
			if err := meta.UpsertTomb(tx, tomb); err != nil {
				return err
			}
			if err := meta.AddEvent(tx, ch.Path, "delete", "sync", "remote-tomb"); err != nil {
				return err
			}
			return meta.AppendSync(tx, ch.Path, "delete")
		})
	}
	if ch.Row != nil {
		//回收态来行不应用：T2为确定性淘汰各节点自行得出（sweepRecycle不外传），
		//业务删除的回收暂态由墓碑承载删除——传播回收行会在快照重连时复活已删文件再级联re-delete
		if ch.Row.Status == meta.StatusRecycled {
			return nil
		}
		//本地墓碑在世：更旧且不晚于墓碑＝迟到旧副本，删除胜不回灌；cv 更旧但晚于
		//墓碑＝碑后重传（源端墓碑已GC、cv重新从0起），行胜出并撤碑——否则复活在持碑
		//节点被静默吞掉且水位照推，该路径再无后续条目可补救。不旧于墓碑＝重传/存续，
		//行胜出落位时墓碑随之作废（下发端上传已清墓碑）
		clearTomb := false
		if t, hasT, terr := m.mt.GetTomb(ch.Path); terr == nil && hasT && t != nil {
			if ch.Row.ContentVer < t.ContentVer && ch.Row.ATime <= t.TombTime {
				return nil
			}
			clearTomb = true
		}
		if lok && local.ContentVer > ch.Row.ContentVer {
			return m.mt.WithTx(func(tx *sql.Tx) error {
				if err := meta.AddEvent(tx, ch.Path, "conflict", "sync", "newer-local"); err != nil {
					return err
				}
				return meta.AppendSync(tx, ch.Path, "conflict")
			})
		}
		if lok && local.ContentVer == ch.Row.ContentVer {
			//平局一致（md5/尺寸/状态全同，典型=.fp 存量双写导入）：仅合并 hosts，不产生新水位
			sameMD5 := local.MD5 == ch.Row.MD5 || (local.MD5 == "" && ch.Row.MD5 == "")
			if sameMD5 && local.Size == ch.Row.Size && local.Status == ch.Row.Status {
				return m.mt.WithTx(func(tx *sql.Tx) error {
					return meta.MergeHosts(tx, ch.Path, m.syncSelfName())
				})
			}
			//平局不同内容（§10.2）：atime 新者胜；仍平以内容摘要定向（双侧对同一对候选结果一致，不震荡）
			localWins := local.ATime > ch.Row.ATime
			if local.ATime == ch.Row.ATime {
				localWins = md5.Encrypt(local.Path+"|"+local.MD5) <= md5.Encrypt(ch.Row.Path+"|"+ch.Row.MD5)
			}
			if localWins {
				return m.mt.WithTx(func(tx *sql.Tx) error {
					if err := meta.AddEvent(tx, ch.Path, "conflict", "sync", "tie-local-wins"); err != nil {
						return err
					}
					return meta.AppendSync(tx, ch.Path, "conflict")
				})
			}
			if err := s.applyConflictRemote(ch.Row, peerBase, clearTomb); err != nil {
				return err
			}
			return m.mt.WithTx(func(tx *sql.Tx) error {
				return meta.AddEvent(tx, ch.Path, "conflict", "sync", "tie-remote-wins")
			})
		}
		//远端胜/本地缺失：按目标状态补物理，再覆盖行
		if err := s.ensurePhysical(ch.Row, peerBase); err != nil {
			return err
		}
		row := wireToRow(ch.Row)
		return m.mt.WithTx(func(tx *sql.Tx) error {
			if lok {
				if _, err := meta.DeleteFile(tx, ch.Path); err != nil {
					return err
				}
			}
			if clearTomb {
				if err := meta.DeleteTomb(tx, ch.Path); err != nil {
					return err
				}
			}
			if err := meta.InsertFile(tx, row); err != nil {
				return err
			}
			if err := meta.MergeHosts(tx, ch.Path, m.syncSelfName()); err != nil {
				return err
			}
			return meta.AppendSync(tx, ch.Path, ch.Kind)
		})
	}
	return nil
}

//applyConflictRemote 平局不同内容且远端胜：补物理 + 覆盖行（ver 不变——平局语义，胜者即收敛目标）
func (s *syncer) applyConflictRemote(w *fileWire, peerBase string, clearTomb bool) error {
	m := s.m
	if err := s.ensurePhysical(w, peerBase); err != nil {
		return err
	}
	row := wireToRow(w)
	return m.mt.WithTx(func(tx *sql.Tx) error {
		if _, err := meta.DeleteFile(tx, w.Path); err != nil {
			return err
		}
		if clearTomb {
			if err := meta.DeleteTomb(tx, w.Path); err != nil {
				return err
			}
		}
		if err := meta.InsertFile(tx, row); err != nil {
			return err
		}
		return meta.MergeHosts(tx, w.Path, m.syncSelfName())
	})
}

//ensurePhysical 按行状态就位物理：目标区已有「同内容」即剔除他区残留；否则从对端拉取落位。
//已有物理必须过 md5 校验——盘上可能是平局败方/旧版残留，按存在即跳过会造成行与盘内容背离
func (s *syncer) ensurePhysical(w *fileWire, peerBase string) error {
	m := s.m
	row := wireToRow(w)
	want := m.zoneKeyByStatus(row)
	if m.hasPhysicalAt(want) && m.physicalMatches(want, row) {
		//其他区残留副本清除（状态漂移遗留）
		for _, k := range []string{workKey(row.Path), archiveKey(row.Mode, row.Path), recycleKey(row.Mode, row.Path)} {
			if k != want {
				m.st.Delete(k)
			}
		}
		return nil
	}
	buff, err := s.download(peerBase, row.Path)
	if err != nil {
		return err
	}
	//拉回内容与行元数据校验：对端在供行与供内容之间换版会拉到错版字节，
	//落盘即造成行指向X盘上是Y的永久背离（且随同步扩散、md5全链同谎无法自愈）
	if row.MD5 != "" {
		if md5.EncryptBytes(buff) != strings.ToLower(row.MD5) {
			return fmt.Errorf("对端内容校验不一致:%s", row.Path)
		}
	} else if int64(len(buff)) != row.Size {
		return fmt.Errorf("对端内容尺寸不一致:%s", row.Path)
	}
	return m.st.Put(want, bytes.NewReader(buff), int64(len(buff)))
}

//download 从对端拉内容（RMT_FILE_DOWNLOAD）
func (s *syncer) download(peerBase, logical string) ([]byte, error) {
	q := peerBase + infs.RMT_FILE_DOWNLOAD + "?path=" + url.QueryEscape(logical)
	req, err := http.NewRequest(http.MethodGet, q, nil)
	if err != nil {
		return nil, err
	}
	s.setAuth(req)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("对端拉取失败(%d):%s", resp.StatusCode, logical)
	}
	return io.ReadAll(resp.Body)
}

//setAuth 同步请求头：身份 + 凭证
func (s *syncer) setAuth(req *http.Request) {
	req.Header.Set("X-NFS-Self", s.m.syncSelfName())
	if s.m.c.SyncToken != "" {
		req.Header.Set("X-NFS-Token", s.m.c.SyncToken)
	}
}

//doJSON 发请求并解码 JSON
func (s *syncer) doJSON(method, u string, body io.Reader, out interface{}) error {
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return err
	}
	s.setAuth(req)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("同步请求失败(%d):%s", resp.StatusCode, u)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
