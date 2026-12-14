package mnfs

import (
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/internal"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/lib4go/errs"
)

//restoreRow 行恢复：冷存区移回工作区 + 状态迁移 + 事件/同步（访问即激活）
func (m *Module) restoreRow(row *meta.FileRow) error {
	if err := m.st.Move(archiveKey(row.Mode, row.Path), workKey(row.Path)); err != nil {
		return err
	}
	return m.mt.WithTx(func(tx *sql.Tx) error {
		changed, err := meta.UpdateStatus(tx, row.Path, meta.StatusArchived, meta.StatusActive)
		if err != nil {
			return err
		}
		if !changed {
			return nil //并发方已完成迁移：不再追加事件/同步（防重复流水扩散）
		}
		//恢复即访问：同步刷新 atime，否则静态回源文件 atime 停留在冷存前，
		//下轮 T1 立即再归档——冷存/恢复每轮震荡并全集群扩散双份同步流水
		if err := meta.SetATime(tx, row.Path, meta.Now()); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, row.Path, "restore", "", "access"); err != nil {
			return err
		}
		return meta.AppendSync(tx, row.Path, "restore")
	})
}

//ensureActive 命中归档行时先恢复到工作区（恢复失败留给下次访问重试）
func (m *Module) ensureActive(row *meta.FileRow) error {
	if row.Status != meta.StatusArchived {
		return nil
	}
	if err := m.restoreRow(row); err != nil {
		hydra.G.Log().Warn("nfs.restore.err", row.Path, err)
		return err
	}
	return nil
}

//RestoreIfArchived 静态未命中钩子入口：归档行透明回源（nfs.restore.go 断言的可选接口）
func (m *Module) RestoreIfArchived(name string) bool {
	name = strings.Trim(name, "/")
	row, ok, err := m.mt.GetFile(name)
	if err != nil || !ok || row.Status != meta.StatusArchived {
		return false
	}
	return m.restoreRow(row) == nil
}

//readAll 读取物理内容（可在任意区，不迁移）
func (m *Module) readAll(key string) ([]byte, error) {
	r, err := m.st.Get(key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

//Get 通用读取：归档自动恢复 + Touch（Infs 兼容入口）
func (m *Module) Get(logical string) ([]byte, string, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, "", err
	}
	if !ok || row.Status == meta.StatusRecycled {
		return nil, "", errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, "", err
	}
	buff, err := m.readAll(workKey(logical))
	if err != nil {
		return nil, "", err
	}
	m.mt.Touch(logical)
	return buff, infs.GetContentType(logical), nil
}

//Exists 行存在且未回收（含归档）
func (m *Module) Exists(logical string) bool {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	return err == nil && ok && row.Status != meta.StatusRecycled
}

//VerLatest 模式一最新版本（跳过已回收）
func (m *Module) VerLatest(refID string) (*meta.FileRow, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, err
	}
	row, ok, err := m.mt.LatestByRef(refID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errs.NewErrorf(http.StatusNotFound, "标识无可用版本:%s", refID)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, err
	}
	m.mt.Touch(row.Path)
	return row, nil
}

//VerGet 模式一指定版本读取
func (m *Module) VerGet(refID, verID string) (*meta.FileRow, []byte, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, nil, err
	}
	if !meta.ValidVerID(verID) {
		return nil, nil, errs.NewErrorf(http.StatusNotAcceptable, "版本标识非法:%q", verID)
	}
	row, ok, err := m.mt.GetFileByRefVer(refID, verID)
	if err != nil {
		return nil, nil, err
	}
	if !ok || row.Status == meta.StatusRecycled {
		return nil, nil, errs.NewErrorf(http.StatusNotFound, "版本不存在:%s/%s", refID, verID)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, nil, err
	}
	buff, err := m.readAll(workKey(row.Path))
	if err != nil {
		return nil, nil, err
	}
	m.mt.Touch(row.Path)
	return row, buff, nil
}

//VerList 模式一版本清单（ver_id 倒序）
func (m *Module) VerList(refID string) ([]*meta.FileRow, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, err
	}
	return m.mt.ListByRef(refID, meta.ModeVer)
}

//RefList 模式二标识清单（atime 倒序，含回收项供审计）
func (m *Module) RefList(refID string) ([]*meta.FileRow, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, err
	}
	return m.mt.ListByRef(refID, meta.ModeRef)
}

//RefGetByFileID 模式二按 fileID 定位读取
func (m *Module) RefGetByFileID(fileID string) (*meta.FileRow, []byte, error) {
	row, ok, err := m.mt.GetFileByFileID(fileID)
	if err != nil {
		return nil, nil, err
	}
	if !ok || row.Status == meta.StatusRecycled {
		return nil, nil, errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", fileID)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, nil, err
	}
	buff, err := m.readAll(workKey(row.Path))
	if err != nil {
		return nil, nil, err
	}
	m.mt.Touch(row.Path)
	return row, buff, nil
}

//FileByFileID 按 fileID 元数据定位（不读内容、不迁移；删除等管理操作用）
func (m *Module) FileByFileID(fileID string) (*meta.FileRow, bool, error) {
	return m.mt.GetFileByFileID(fileID)
}

//RecycleList 回收站清单
func (m *Module) RecycleList(mode int, pi, ps int) ([]*meta.FileRow, error) {
	return m.mt.RecyclePage(mode, pi, ps)
}

//RecycleRemain 回收站剩余保留秒数（<=0 已到期待清除）
func (m *Module) RecycleRemain(row *meta.FileRow) int64 {
	remain := row.StageTime + m.c.PurgeAfter*3600 - meta.Now()
	if remain < 0 {
		return 0
	}
	return remain
}

//RecycleRestore 回收站恢复：移回工作区 + 撤墓碑（删除意图撤销）
func (m *Module) RecycleRestore(logical string) (*meta.FileRow, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if row.Status != meta.StatusRecycled {
		//非回收态：回收站已无此副本（活跃行=可能已被新上传顶替 D17；归档=冷存可正常读）
		return nil, errs.NewErrorf(http.StatusGone, "回收站无此文件(可能已被顶替):%s", logical)
	}
	if err := m.st.Move(recycleKey(row.Mode, logical), workKey(logical)); err != nil {
		return nil, err
	}
	if err := m.mt.WithTx(func(tx *sql.Tx) error {
		changed, err := meta.UpdateStatus(tx, logical, meta.StatusRecycled, meta.StatusActive)
		if err != nil {
			return err
		}
		if !changed {
			//败者不撤碑：changed=false 时行已被并发方清除（T3 清除/高水位泄压胜出并写新碑）
			//或已恢复（胜者已撤碑）——无条件 DeleteTomb 会撤掉清除胜者刚写的墓碑，
			//行/碑双失+物理滞留工作区，下轮对账收养成孤儿、快照扩散=集群级复活已删文件
			return nil
		}
		if err := meta.SetATime(tx, logical, meta.Now()); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, logical, "restore", "", "recycle-restore"); err != nil {
			return err
		}
		if err := meta.AppendSync(tx, logical, "restore"); err != nil {
			return err
		}
		//胜者撤碑：恢复撤销删除意图（此刻行必为 active，恢复语义完整成立）
		return meta.DeleteTomb(tx, logical)
	}); err != nil {
		return nil, err
	}
	if nrow, ok2, _ := m.mt.GetFile(logical); ok2 {
		return nrow, nil
	}
	return row, nil
}

//Delete 业务删除（全模式）：移入回收站 + 写墓碑（删除时刻即写，防对端同步复活）
//
//墓碑保留期 = T3 + 2×同步间隔（D18：全体对端确认后方可 GC）。幂等：已删/墓碑仍在→成功。
func (m *Module) Delete(logical string, actor string) (*meta.FileRow, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, err
	}
	if !ok {
		//墓碑仍在=已删（幂等成功）
		tomb, hasTomb, terr := m.mt.GetTomb(logical)
		if terr == nil && hasTomb && tomb != nil {
			return nil, nil
		}
		return nil, errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if row.Status == meta.StatusRecycled {
		return row, nil //已删：幂等
	}
	if err := m.st.Move(m.zoneKeyByStatus(row), recycleKey(row.Mode, logical)); err != nil {
		return nil, err
	}
	tomb := &meta.TombRow{
		Path:       logical,
		Mode:       row.Mode,
		FileID:     row.FileID,
		TombTime:   meta.Now(),
		ContentVer: row.ContentVer,
		PurgeAfter: meta.Now() + m.c.PurgeAfter*3600 + 2*m.c.SyncInterval,
	}
	if err := m.mt.WithTx(func(tx *sql.Tx) error {
		changed, err := meta.UpdateStatus(tx, logical, row.Status, meta.StatusRecycled)
		if err != nil {
			return err
		}
		if !changed {
			return nil //并发删除已落回收态：幂等成功，不重复写碑/事件/同步
		}
		if err := meta.UpsertTomb(tx, tomb); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, logical, "delete", actor, "business"); err != nil {
			return err
		}
		return meta.AppendSync(tx, logical, "delete")
	}); err != nil {
		return nil, err
	}
	return row, nil
}

//DeleteBatch 批量业务删除
func (m *Module) DeleteBatch(logicals []string, actor string) []DeleteResult {
	list := make([]DeleteResult, 0, len(logicals))
	for _, p := range logicals {
		r := DeleteResult{Path: p}
		if _, err := m.Delete(p, actor); err != nil {
			r.Err = err.Error()
		}
		list = append(list, r)
	}
	return list
}

//DeleteResult 批量删除单项结果
type DeleteResult struct {
	Path string `json:"path"`
	Err  string `json:"err,omitempty"`
}

//GetScaleImage 缩略图（Infs 兼容）：含本地层（本地/冷热分层热层）走路径直读，纯云后端取字节后缩放，失败回源原图
func (m *Module) GetScaleImage(logical string, width, height, quality int) ([]byte, string, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, "", err
	}
	if !ok || row.Status == meta.StatusRecycled {
		return nil, "", errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, "", err
	}
	defer m.mt.Touch(logical)
	ctp := infs.GetContentType(logical)
	if root, isLocal := m.st.LocalRoot(); isLocal {
		if buff, serr := internal.ScaleImageByPath(root, logical, width, height, quality); serr == nil {
			return buff, ctp, nil
		}
		buff, rerr := m.readAll(workKey(logical))
		if rerr != nil {
			return nil, "", rerr
		}
		return buff, ctp, nil
	}
	buff, rerr := m.readAll(workKey(logical))
	if rerr != nil {
		return nil, "", rerr
	}
	if sbuff, serr := internal.ScaleImage(buff, width, height, quality); serr == nil {
		return sbuff, ctp, nil
	}
	return buff, ctp, nil
}

//GetPDF4Preview 预览（Infs 兼容）：含本地层直转；纯云后端落临时文件后转换，失败回源
func (m *Module) GetPDF4Preview(logical string) ([]byte, string, error) {
	logical = strings.Trim(logical, "/")
	row, ok, err := m.mt.GetFile(logical)
	if err != nil {
		return nil, "", err
	}
	if !ok || row.Status == meta.StatusRecycled {
		return nil, "", errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if err := m.ensureActive(row); err != nil {
		return nil, "", err
	}
	defer m.mt.Touch(logical)
	if root, isLocal := m.st.LocalRoot(); isLocal {
		buff, ctp, _, cerr := internal.Conver2PDF(root, filepath.Join(root, filepath.FromSlash(logical)))
		return buff, ctp, cerr
	}
	buff, rerr := m.readAll(workKey(logical))
	if rerr != nil {
		return nil, "", rerr
	}
	//云后端：spool 到临时目录转换（office/cad 转换产物留在临时目录，用后即删）
	dir, terr := os.MkdirTemp("", "nfs-preview-*")
	if terr != nil {
		return buff, infs.GetContentType(logical), nil
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, filepath.Base(logical))
	if werr := os.WriteFile(src, buff, 0666); werr != nil {
		return buff, infs.GetContentType(logical), nil
	}
	pbuff, ctp, _, cerr := internal.Conver2PDF(dir, src)
	if cerr != nil {
		return buff, infs.GetContentType(logical), nil
	}
	return pbuff, ctp, nil
}
