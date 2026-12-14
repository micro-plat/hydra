package meta

import (
	"database/sql"
	"fmt"
	"strings"
)

//FileRow files 表行
type FileRow struct {
	ID         int64
	Path       string
	Mode       int
	RefID      string
	VerID      string
	FileID     string
	OrigName   string
	Ext        string
	Size       int64
	MD5        string
	Status     int
	ATime      int64
	StageTime  int64
	ContentVer int64
	Hosts      string
}

const fileColumns = `id,path,mode,ref_id,ver_id,file_id,orig_name,ext,size,md5,status,atime,stage_time,content_ver,hosts`

func scanFiles(rs *sql.Rows) ([]*FileRow, error) {
	list := make([]*FileRow, 0, 16)
	for rs.Next() {
		r, err := scanFileRow(rs)
		if err != nil {
			rs.Close()
			return nil, err
		}
		list = append(list, r)
	}
	err := rs.Err()
	rs.Close()
	return list, err
}

func scanFileRow(sc interface{ Scan(...interface{}) error }) (*FileRow, error) {
	f := &FileRow{}
	var refID, verID, fileID, origName, ext, md5, hosts sql.NullString
	err := sc.Scan(&f.ID, &f.Path, &f.Mode, &refID, &verID, &fileID, &origName, &ext,
		&f.Size, &md5, &f.Status, &f.ATime, &f.StageTime, &f.ContentVer, &hosts)
	if err != nil {
		return nil, err
	}
	f.RefID, f.VerID, f.FileID, f.OrigName, f.Ext, f.MD5, f.Hosts =
		refID.String, verID.String, fileID.String, origName.String, ext.String, md5.String, hosts.String
	return f, nil
}

//InsertFile 插入行（同 path 唯一冲突返回错误；调用方判 UNIQUE 决定重试/拒绝）
func InsertFile(r runner, f *FileRow) error {
	_, err := r.Exec(`INSERT INTO files(path,mode,ref_id,ver_id,file_id,orig_name,ext,size,md5,status,atime,stage_time,content_ver,hosts)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.Path, f.Mode, nullStr(f.RefID), nullStr(f.VerID), nullStr(f.FileID), nullStr(f.OrigName), nullStr(f.Ext),
		f.Size, nullStr(f.MD5), f.Status, f.ATime, f.StageTime, f.ContentVer, nullStr(f.Hosts))
	return err
}

func nullStr(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

//GetFile 按逻辑路径取行
func (m *Meta) GetFile(path string) (*FileRow, bool, error) {
	return getFile(m.db, path)
}

func getFile(r runner, path string) (*FileRow, bool, error) {
	f, err := scanFileRow(r.QueryRow(`SELECT `+fileColumns+` FROM files WHERE path=?`, path))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return f, true, nil
}

//GetFileByFileID 按 fileID 取行（模式二定位）
func (m *Meta) GetFileByFileID(fileID string) (*FileRow, bool, error) {
	f, err := scanFileRow(m.db.QueryRow(`SELECT `+fileColumns+` FROM files WHERE file_id=?`, fileID))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return f, true, nil
}

//GetFileByRefVer 按标识+版本标识取行（模式一定位）
func (m *Meta) GetFileByRefVer(refID, verID string) (*FileRow, bool, error) {
	f, err := scanFileRow(m.db.QueryRow(`SELECT `+fileColumns+` FROM files WHERE ref_id=? AND ver_id=?`, refID, verID))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return f, true, nil
}

//ListByRef 标识下全部行（模式一：ver_id 倒序=最新在前；模式二：atime 倒序）
func (m *Meta) ListByRef(refID string, mode int) ([]*FileRow, error) {
	order := "atime DESC"
	if mode == ModeVer {
		order = "ver_id DESC"
	}
	rs, err := m.db.Query(`SELECT `+fileColumns+` FROM files WHERE ref_id=? AND mode=? ORDER BY `+order, refID, mode)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}

//LatestByRef 标识下最新版本（ver_id 最大=字典序创建序；跳过已回收）
func (m *Meta) LatestByRef(refID string) (*FileRow, bool, error) {
	f, err := scanFileRow(m.db.QueryRow(
		`SELECT `+fileColumns+` FROM files WHERE ref_id=? AND mode=? AND status!=? ORDER BY ver_id DESC LIMIT 1`,
		refID, ModeVer, StatusRecycled))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return f, true, nil
}

//UpdateStatus 状态迁移（stage_time 重置为当前时刻，T2/T3 计时起点）
//UpdateStatus 条件状态迁移（from 不符=已被并发方迁移，changed=false 且不报错）
//
//事件/同步追加之责在调用方：changed=false 时必须跳过——双模块共库（API+Web 同进程）
//或并发清扫同候选时，输家无条件改写会造成重复事件/重复同步流水随集群扩散
func UpdateStatus(r runner, path string, from, to int) (changed bool, err error) {
	res, err := r.Exec(`UPDATE files SET status=?, stage_time=? WHERE path=? AND status=?`, to, Now(), path, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

//SetATime 直接落 atime（重建/收养等场景）
func SetATime(r runner, path string, atime int64) error {
	_, err := r.Exec(`UPDATE files SET atime=? WHERE path=?`, atime, path)
	return err
}

//SetStageTime 指定进入当前状态的时刻（导入/收养保守计时）
func SetStageTime(r runner, path string, t int64) error {
	_, err := r.Exec(`UPDATE files SET stage_time=? WHERE path=?`, t, path)
	return err
}

//IncContentVer 内容版本+1（覆盖式变更）
func IncContentVer(r runner, path string) error {
	_, err := r.Exec(`UPDATE files SET content_ver=content_ver+1 WHERE path=?`, path)
	return err
}

//SetContentVer 显式设定内容版本（同步拉取回写/顶替接续）
func SetContentVer(r runner, path string, ver int64) error {
	_, err := r.Exec(`UPDATE files SET content_ver=? WHERE path=?`, ver, path)
	return err
}

//SetSize 以物理为准修正尺寸（对账）
func SetSize(r runner, path string, size int64) error {
	_, err := r.Exec(`UPDATE files SET size=? WHERE path=?`, size, path)
	return err
}

//UpdateContent 覆盖式变更：size/md5 同步修正（content_ver 由 IncContentVer 另行递增）
func UpdateContent(r runner, path string, size int64, md5 string) error {
	_, err := r.Exec(`UPDATE files SET size=?, md5=? WHERE path=?`, size, nullStr(md5), path)
	return err
}

//MergeHosts hosts 并集维护（同步平局一致时；诊断用，不参与胜败判定）
func MergeHosts(r runner, path string, host string) error {
	if host == "" {
		return nil
	}
	f, ok, err := getFile(r, path)
	if err != nil || !ok {
		return err
	}
	if strings.Contains(","+f.Hosts+",", ","+host+",") {
		return nil
	}
	merged := f.Hosts
	if merged != "" {
		merged += ","
	}
	merged += host
	_, err = r.Exec(`UPDATE files SET hosts=? WHERE path=?`, merged, path)
	return err
}

//DeleteFile 删行（物理清除/顶替/对账消失）
//DeleteFile 删行（deleted=false=行本就不在：并发方已删，调用方据此跳过事件/同步）
func DeleteFile(r runner, path string) (deleted bool, err error) {
	res, err := r.Exec(`DELETE FROM files WHERE path=?`, path)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

//DeleteFileInStatus 条件删行：仅当行仍处 from 态才删（deleted=false=已被并发方迁移/清除）
//
//T3 清除用：候选查询与删行之间回收行可能被并发恢复（recycled→active），
//无条件删行会把刚恢复的行连同物理滞留一起清掉——恢复者 changed=false 不撤
//清除方的墓碑无从谈起，终态=无行无碑+工作区孤儿物理
func DeleteFileInStatus(r runner, path string, from int) (deleted bool, err error) {
	res, err := r.Exec(`DELETE FROM files WHERE path=? AND status=?`, path, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

//likeEscape LIKE 通配符转义（配合 ESCAPE '\'：dir/kw 含 % _ \ 时按字面匹配，
//否则 dir="a_" 会把 "ab/…" 当直属子项、kw="%" 匹配全部）
func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

//---------- sweeper 候选查询（§8.1：mode 维度过滤；模式二结构性不参与） ----------

//ArchiveCandidates 归档候选：mode=1 按 T1v、mode=0 按 T1s 分别取阈值
func (m *Meta) ArchiveCandidates(t1s, t1v int64, limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE ((mode=? AND status=? AND atime<?) OR (mode=? AND status=? AND atime<?))`,
		[]interface{}{ModeVer, StatusActive, Now() - t1v, ModeSct, StatusActive, Now() - t1s}, limit)
}

//RecycleCandidates 转回收候选：mode=1 按 T2v、mode=0 按 T2s（模式二无 status=1 行）
func (m *Meta) RecycleCandidates(t2s, t2v int64, limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE ((mode=? AND status=? AND stage_time<?) OR (mode=? AND status=? AND stage_time<?))`,
		[]interface{}{ModeVer, StatusArchived, Now() - t2v, ModeSct, StatusArchived, Now() - t2s}, limit)
}

//PurgeCandidates 清除候选：T3 全局统一（含模式二业务删除项）
func (m *Meta) PurgeCandidates(t3 int64, limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE status=? AND stage_time<?`,
		[]interface{}{StatusRecycled, Now() - t3}, limit)
}

//OldestRecycled 高水位①清回收站（最老优先；含模式二已删项）
func (m *Meta) OldestRecycled(limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE status=?`,
		[]interface{}{StatusRecycled}, limit, ` ORDER BY stage_time ASC`)
}

//OldestArchived 高水位②最老 archived 提前入回收（仅模式一/三，模式二豁免 D16）
func (m *Meta) OldestArchived(limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE mode IN (?,?) AND status=?`,
		[]interface{}{ModeVer, ModeSct, StatusArchived}, limit, ` ORDER BY stage_time ASC`)
}

//OldestActive 高水位③最久未访问 active 提前归档（仅模式一/三，模式二豁免 D16）
func (m *Meta) OldestActive(limit int) ([]*FileRow, error) {
	return m.candidates(
		`SELECT `+fileColumns+` FROM files WHERE mode IN (?,?) AND status=?`,
		[]interface{}{ModeVer, ModeSct, StatusActive}, limit, ` ORDER BY atime ASC`)
}

func (m *Meta) candidates(query string, args []interface{}, limit int, orderBy ...string) ([]*FileRow, error) {
	q := query
	if len(orderBy) > 0 {
		q += orderBy[0]
	}
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rs, err := m.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}

//ActiveVersionsByRef 模式一活跃版本清单（ver_id 倒序；MaxVersions 下沉用）
func (m *Meta) ActiveVersionsByRef(refID string) ([]*FileRow, error) {
	rs, err := m.db.Query(`SELECT `+fileColumns+` FROM files WHERE ref_id=? AND mode=? AND status=? ORDER BY ver_id DESC`,
		refID, ModeVer, StatusActive)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}

//ListPage 文件列表（SQL 真分页；all=false 仅当前目录，all=true 递归前缀；kw 按原始名过滤；不含回收站）
func (m *Meta) ListPage(dir string, kw string, all bool, pi int, ps int) ([]*FileRow, error) {
	dir = strings.Trim(dir, "/")
	var where []string
	var args []interface{}
	if dir == "" {
		if !all {
			//顶层直属：路径无斜杠
			where = append(where, "path NOT LIKE '%/%'")
		}
	} else {
		if all {
			where = append(where, "(path=? OR path LIKE ? ESCAPE '\\')")
			args = append(args, dir, likeEscape(dir)+"/%")
		} else {
			//当前目录直属：前缀匹配且剩余部分无斜杠（? 绑定 dir+"/%"，其长度恰为剩余段起点：
			//多 +2 会跳过第一段子目录，孙辈文件混入直属清单）
			where = append(where, "(path LIKE ? ESCAPE '\\' AND substr(path, length(?)) NOT LIKE '%/%')")
			args = append(args, likeEscape(dir)+"/%", dir+"/%")
		}
	}
	if kw != "" {
		where = append(where, "orig_name LIKE ? ESCAPE '\\'")
		args = append(args, "%"+likeEscape(kw)+"%")
	}
	where = append(where, "status!=2")
	q := `SELECT ` + fileColumns + ` FROM files`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY atime DESC"
	if ps > 0 {
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", ps, pi*ps)
	}
	rs, err := m.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}

//AllFiles 全量行（snapshot/对账）
func (m *Meta) AllFiles() ([]*FileRow, error) {
	rs, err := m.db.Query(`SELECT ` + fileColumns + ` FROM files`)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}

//RecyclePage 回收站清单（分页/按 mode 过滤；remain 计算由调用方做）
func (m *Meta) RecyclePage(mode int, pi int, ps int) ([]*FileRow, error) {
	q := `SELECT ` + fileColumns + ` FROM files WHERE status=?`
	var args []interface{}
	args = append(args, StatusRecycled)
	if mode >= 0 {
		q += ` AND mode=?`
		args = append(args, mode)
	}
	q += ` ORDER BY stage_time ASC`
	if ps > 0 {
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", ps, pi*ps)
	}
	rs, err := m.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	return scanFiles(rs)
}
