package mnfs

import (
	"bytes"
	"database/sql"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/lib4go/errs"
	"github.com/micro-plat/lib4go/security/md5"
)

//extOf 扩展名（小写、无点）
func extOf(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

//sanitizeName 清洗显示名：剔除路径分隔符防目录逃逸
func sanitizeName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return errs.NewErrorf(http.StatusNotAcceptable, "文件名非法:%q", name)
	}
	return nil
}

//sanitizeRefID 清洗标识：字母/数字/-/_，1-128字符
func sanitizeRefID(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" || len(ref) > 128 {
		return errs.NewErrorf(http.StatusNotAcceptable, "标识不能为空且不超过128字符")
	}
	for _, c := range ref {
		if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return errs.NewErrorf(http.StatusNotAcceptable, "标识仅允许字母/数字/-/_:%q", ref)
		}
	}
	return nil
}

//isUniqueErr 唯一约束冲突（ver_id 撞号重试判定）
func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

//StoreName 上传存储名：默认重命名为 8字符短ID+原扩展名（规避中文/特殊字符文件名入路径；
//扩展名仅保留字母/数字且≤10位，中文等非ASCII扩展名丢弃）。显式配置 Rename=true 恒重命名
//（默认即开启，与 keepName 同配时显式开启优先）；KeepName 开启且未显式 Rename 时保留原始名。
//原始文件名不丢失：由调用方记入元数据 OrigName（端点响应 name 字段）
func (m *Module) StoreName(name string) string {
	if m.c.KeepName && !m.c.Rename {
		return name
	}
	if ext := extOf(name); isSafeExt(ext) {
		return genShortID() + "." + ext
	}
	return genShortID()
}

//isSafeExt 安全扩展名：1-10位小写字母/数字（extOf 已统一转小写）；
//非安全扩展名丢弃——保留它等于把中文/特殊字符重新带回路径
func isSafeExt(ext string) bool {
	if len(ext) == 0 || len(ext) > 10 {
		return false
	}
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

//newFileRow 构造新行公共字段
func newFileRow(logical string, mode int, size int64, sum string) *meta.FileRow {
	return &meta.FileRow{
		Path:     logical,
		Mode:     mode,
		OrigName: path.Base(logical),
		Ext:      extOf(logical),
		Size:     size,
		MD5:      sum,
		Status:   meta.StatusActive,
		ATime:    meta.Now(),
	}
}

//UploadSct 模式三上传（零散/存量兼容）：logical 为完整逻辑路径。
//可选 origName：端点上传在存储名已重命名为 GUID 时传入原始显示名记入 OrigName；
//进程内 Save（调用方显式指定路径，不重命名）与既有调用不传，行为不变
//
//冲突规则（D17/§10.2）：活跃行→409；回收行→顶替（清回收物理+删行+新行 content_ver=old+1）；
//墓碑命中→上传必胜，撤碑并接续版本号。
func (m *Module) UploadSct(logical string, buff []byte, actor string, origName ...string) (*meta.FileRow, error) {
	logical = strings.Trim(logical, "/")
	if logical == "" {
		return nil, errs.NewErrorf(http.StatusNotAcceptable, "路径不能为空")
	}
	//整路径段校验：调用方拼接的文件名可能带 ../..（multipart 原始名），path.Join+Clean
	//会把它洗出目标前缀；sanitizeName 只看 base 段拦不住整名拼接穿越。
	//空段拒绝：a//b 落库后与 resolve 归一的物理键（a/b）背离，对账每轮 LostRows+重收养震荡
	segs := strings.Split(logical, "/")
	for _, seg := range segs {
		if seg == ".." || seg == "." || seg == "" {
			return nil, errs.NewErrorf(http.StatusNotAcceptable, "路径非法(禁穿越/空段):%s", logical)
		}
	}
	//内部物理区首段拒绝（模块层兜底：新端点已拦，旧 /nfs/replace 与进程内 Save 仍可达此处）。
	//此类前缀与冷存/回收/历史/元数据物理键冲突，落行后 ParsePhysical 把它解析成内部区物理，
	//行被当 LostRows 清除、内容被当逻辑路径收养——区/行错乱。
	//注意不得拦 ver/ref/sct：端点上传的合法逻辑路径恒以 sct/ 开头，存量业务目录亦可能叫 ver/ref
	switch segs[0] {
	case ".archive", ".recycle", ".history", ".fp", "tmp":
		return nil, errs.NewErrorf(http.StatusNotAcceptable, "路径首段为NFS内部保留名:%s", logical)
	}
	if err := sanitizeName(path.Base(logical)); err != nil {
		return nil, err
	}
	old, hasRow, rerr := m.mt.GetFile(logical)
	if rerr != nil {
		return nil, rerr
	}
	tomb, hasTomb, terr := m.mt.GetTomb(logical)
	if terr != nil {
		return nil, terr
	}
	if hasRow && old.Status != meta.StatusRecycled {
		return nil, errs.NewErrorf(http.StatusConflict, "文件已存在:%s", logical)
	}

	//物理先行（工作区覆盖写），回收区旧副本随即清除
	if err := m.st.Put(workKey(logical), bytes.NewReader(buff), int64(len(buff))); err != nil {
		return nil, err
	}
	if hasRow {
		m.st.Delete(recycleKey(old.Mode, logical))
	}

	contentVer := int64(0)
	nrow := newFileRow(logical, meta.ModeSct, int64(len(buff)), md5.EncryptBytes(buff))
	if len(origName) > 0 && origName[0] != "" {
		nrow.OrigName = origName[0] //端点上传：存储名已重命名，原始显示名显式传入
	}
	if err := m.mt.WithTx(func(tx *sql.Tx) error {
		if hasRow { //回收行顶替
			if _, err := meta.DeleteFile(tx, logical); err != nil {
				return err
			}
			if err := meta.AddEvent(tx, logical, "purge", actor, "recycle-overwritten"); err != nil {
				return err
			}
			contentVer = old.ContentVer + 1
		}
		if hasTomb { //墓碑命中：上传必胜
			if err := meta.DeleteTomb(tx, logical); err != nil {
				return err
			}
			if err := meta.AddEvent(tx, logical, "resurrect", actor, "tombstone-cleared"); err != nil {
				return err
			}
			if contentVer == 0 {
				contentVer = tomb.ContentVer + 1
			}
		}
		nrow.ContentVer = contentVer
		if err := meta.InsertFile(tx, nrow); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, logical, "put", actor, "sct"); err != nil {
			return err
		}
		return meta.AppendSync(tx, logical, "put")
	}); err != nil {
		return nil, err
	}
	return nrow, nil
}

//UploadVer 模式一上传（版本）：refID+显示名，服务端生成 ver_id
//
//路径：ver/{refID}/{verID}_{name}；UNIQUE(ref_id,ver_id) 撞号重试3次。
func (m *Module) UploadVer(refID, name string, buff []byte, actor string) (*meta.FileRow, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, err
	}
	if err := sanitizeName(name); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		verID := genVerID()
		//存储名默认短ID重命名（原始名保留在 OrigName），KeepName 开启时原样入路径
		logical := "ver/" + refID + "/" + verID + "_" + m.StoreName(name)
		if err := m.st.Put(workKey(logical), bytes.NewReader(buff), int64(len(buff))); err != nil {
			return nil, err
		}
		nrow := newFileRow(logical, meta.ModeVer, int64(len(buff)), md5.EncryptBytes(buff))
		nrow.RefID, nrow.VerID, nrow.OrigName = refID, verID, name
		err := m.mt.WithTx(func(tx *sql.Tx) error {
			if err := meta.InsertFile(tx, nrow); err != nil {
				return err
			}
			if err := meta.AddEvent(tx, logical, "put", actor, "ver"); err != nil {
				return err
			}
			return meta.AppendSync(tx, logical, "put")
		})
		if err != nil {
			m.st.Delete(workKey(logical)) //清理孤儿物理，撞号则换号重试
			if isUniqueErr(err) && attempt < 2 {
				continue
			}
			return nil, err
		}
		m.enforceMaxVersions(refID)
		return nrow, nil
	}
	return nil, fmt.Errorf("版本标识生成失败(冲突重试耗尽):%s", refID)
}

//UploadRef 模式二上传（标识）：refID+显示名，服务端生成 GUID fileID
//
//路径：ref/{refID}/{fileID}_{name}；无时间淘汰（D16），仅业务删除。
func (m *Module) UploadRef(refID, name string, buff []byte, actor string) (*meta.FileRow, error) {
	if err := sanitizeRefID(refID); err != nil {
		return nil, err
	}
	if err := sanitizeName(name); err != nil {
		return nil, err
	}
	fileID := genFileID()
	//存储名默认短ID重命名（原始名保留在 OrigName），KeepName 开启时原样入路径
	logical := "ref/" + refID + "/" + fileID + "_" + m.StoreName(name)
	if err := m.st.Put(workKey(logical), bytes.NewReader(buff), int64(len(buff))); err != nil {
		return nil, err
	}
	nrow := newFileRow(logical, meta.ModeRef, int64(len(buff)), md5.EncryptBytes(buff))
	nrow.RefID, nrow.FileID, nrow.OrigName = refID, fileID, name
	if err := m.mt.WithTx(func(tx *sql.Tx) error {
		if err := meta.InsertFile(tx, nrow); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, logical, "put", actor, "ref"); err != nil {
			return err
		}
		return meta.AppendSync(tx, logical, "put")
	}); err != nil {
		m.st.Delete(workKey(logical))
		return nil, err
	}
	return nrow, nil
}

//enforceMaxVersions 模式一版本数上限：超限的最旧活跃版本下沉冷存（脱离热区，不再参与 latest）
func (m *Module) enforceMaxVersions(refID string) {
	if m.c.MaxVersions <= 0 {
		return
	}
	actives, err := m.mt.ActiveVersionsByRef(refID)
	if err != nil {
		return
	}
	for i := m.c.MaxVersions; i < len(actives); i++ {
		//下沉失败不阻断上传，留待下轮清扫
		_ = m.archiveRow(actives[i], "max-versions")
	}
}

//archiveRow 行归档：物理移冷存区 + 状态迁移 + 事件/同步
func (m *Module) archiveRow(row *meta.FileRow, reason string) error {
	if err := m.st.Move(workKey(row.Path), archiveKey(row.Mode, row.Path)); err != nil {
		return err
	}
	return m.mt.WithTx(func(tx *sql.Tx) error {
		changed, err := meta.UpdateStatus(tx, row.Path, meta.StatusActive, meta.StatusArchived)
		if err != nil {
			return err
		}
		if !changed {
			return nil //并发方已迁移（双模块共库/并发清扫）：目标态已达成，不重复记事件/同步
		}
		if err := meta.AddEvent(tx, row.Path, "archive", "", reason); err != nil {
			return err
		}
		return meta.AppendSync(tx, row.Path, "archive")
	})
}

//ReplaceRow 覆盖式变更（存量兼容）：覆盖内容 + content_ver+1，历史版本冻结不再新增
//
//（接口层 infs.Infs.Replace 签名返回 path，由 legacy.go 包装）
func (m *Module) ReplaceRow(logical string, buff []byte, summary, user string) (*meta.FileRow, error) {
	logical = strings.Trim(logical, "/")
	row, ok, rerr := m.mt.GetFile(logical)
	if rerr != nil {
		return nil, rerr
	}
	if !ok {
		//旧实现（lnfs nfs.replace.go）对不存在的路径明确 404：静默新建会让"传错路径/
		//文件已被清除"的调用无感知地累积垃圾文件，保持既有失败暴露语义
		return nil, errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", logical)
	}
	if row.Status == meta.StatusRecycled {
		return nil, errs.NewErrorf(http.StatusConflict, "文件已删除:%s", logical)
	}
	if row.Status == meta.StatusArchived {
		if err := m.restoreRow(row); err != nil {
			return nil, err
		}
	}
	if err := m.st.Put(workKey(logical), bytes.NewReader(buff), int64(len(buff))); err != nil {
		return nil, err
	}
	sum := md5.EncryptBytes(buff)
	if err := m.mt.WithTx(func(tx *sql.Tx) error {
		if err := meta.UpdateContent(tx, logical, int64(len(buff)), sum); err != nil {
			return err
		}
		if err := meta.IncContentVer(tx, logical); err != nil {
			return err
		}
		if err := meta.AddEvent(tx, logical, "replace", user, summary); err != nil {
			return err
		}
		return meta.AppendSync(tx, logical, "replace")
	}); err != nil {
		return nil, err
	}
	if nrow, ok2, _ := m.mt.GetFile(logical); ok2 {
		return nrow, nil
	}
	return row, nil
}
