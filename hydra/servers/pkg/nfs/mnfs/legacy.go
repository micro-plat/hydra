package mnfs

import (
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/internal"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/lib4go/errs"
	"github.com/micro-plat/lib4go/security/md5"
)

//infs.Infs 兼容层：旧调用面（Download/List/Dir/Save/Replace/History…）映射到元数据模型

var _ infs.Infs = &Module{}

//GetDirList 目录树（从文件行派生虚拟目录：Size=子文件字节和，ModTime=子文件最新访问）
func (m *Module) GetDirList(p string, deep int) infs.DirList {
	rows, err := m.mt.AllFiles()
	if err != nil || len(rows) == 0 {
		return make(infs.DirList, 0)
	}
	type dirAgg struct {
		size   int64
		atime  int64
		parent string
	}
	aggs := make(map[string]*dirAgg)
	for _, row := range rows {
		if row.Status == meta.StatusRecycled {
			continue
		}
		//路径各祖先目录聚合（根不产出）
		segs := strings.Split(row.Path, "/")
		for i := 1; i < len(segs); i++ {
			k := strings.Join(segs[:i], "/")
			agg := aggs[k]
			if agg == nil {
				agg = &dirAgg{parent: strings.Join(segs[:i-1], "/")}
				aggs[k] = agg
			}
			agg.size += row.Size
			if row.ATime > agg.atime {
				agg.atime = row.ATime
			}
		}
	}
	list := make(infs.DirList, 0, len(aggs))
	//空目录兼容：旧 /nfs/dir/list 扫描物理目录树（预建空目录可见），纯行派生的目录树
	//看不见它们——含本地层后端补扫物理空目录（跳过内部区/库文件/排除目录；
	//冷热分层扫热层根=工作区，冷区前缀本就被跳过），纯云后端无物理目录概念维持纯行派生
	if root, ok := m.st.LocalRoot(); ok {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() || p == root {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil || rel == "." || strings.HasPrefix(rel, "..") {
				return nil
			}
			k := filepath.ToSlash(rel)
			seg0 := strings.SplitN(k, "/", 2)[0]
			switch seg0 {
			case ".archive", ".recycle", ".history", "tmp", ".fp":
				return filepath.SkipDir
			}
			if strings.HasPrefix(seg0, "nfs.db") || strings.HasPrefix(seg0, ".fp.imported") {
				return nil
			}
			if infs.Exclude(k, m.c.Excludes, m.c.Includes...) {
				return filepath.SkipDir
			}
			if _, has := aggs[k]; !has {
				parent := ""
				if i := strings.LastIndex(k, "/"); i > 0 {
					parent = k[:i]
				}
				aggs[k] = &dirAgg{parent: parent}
			}
			return nil
		})
	}
	pp := strings.Trim(p, "/")
	for k, agg := range aggs {
		//成员判定必须落在目录边界上：TrimLeft(k,p) 是字符集语义（p="a/b" 会把 k="a/bb/c" 的
		//"bb"也切掉），前缀无 "/" 界则 p="a" 误纳 "ab/c"——重名前缀目录全部错乱
		if k == pp {
			continue
		}
		rel := k
		if pp != "" {
			if !strings.HasPrefix(k, pp+"/") {
				continue
			}
			rel = k[len(pp)+1:]
		}
		if strings.Count(rel, "/") > deep {
			continue
		}
		mt := ""
		if agg.atime > 0 {
			mt = time.Unix(agg.atime, 0).Format("2006/01/02 15:04:05")
		}
		list = append(list, &infs.DirInfo{
			ID:      md5.Encrypt(k)[8:16],
			Path:    k,
			ModTime: mt,
			Size:    agg.size,
			DPath:   infs.UnMultiPath(k),
			PID:     agg.parent,
			Name:    path.Base(k),
		})
	}
	sort.Sort(list)
	return list.GetMultiLevel(p)
}

//GetFileList 文件列表（元数据真分页；不含回收站）
func (m *Module) GetFileList(p string, q string, all bool, index int, count int) infs.FileList {
	rows, err := m.mt.ListPage(p, q, all, index, count)
	if err != nil {
		return make(infs.FileList, 0)
	}
	list := make(infs.FileList, 0, len(rows))
	for _, row := range rows {
		status := ""
		if row.Status == meta.StatusArchived {
			status = "archived"
		}
		name := row.OrigName
		if name == "" {
			name = path.Base(row.Path)
		}
		list = append(list, &infs.FileInfo{
			Path:       row.Path,
			DPath:      infs.UnMultiPath(row.Path),
			Name:       name,
			Type:       row.Ext,
			Status:     status,
			ModTime:    time.Unix(row.ATime, 0).Format("2006/01/02 15:04:05"),
			Size:       row.Size,
			Mode:       row.Mode,
			RefID:      row.RefID,
			VerID:      row.VerID,
			FileID:     row.FileID,
			ContentVer: row.ContentVer,
		})
	}
	return list
}

//Save 保存零散文件（旧入口）：返回逻辑路径
func (m *Module) Save(name string, buff []byte) (string, error) {
	row, err := m.UploadSct(name, buff, "")
	if err != nil {
		return "", err
	}
	return row.Path, nil
}

//CreateDir 创建物理目录标记（仅含本地层后端；纯云后端目录为虚拟概念，直接成功）
func (m *Module) CreateDir(dir string) error {
	dir = strings.Trim(dir, "/")
	if dir == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "目录不能为空")
	}
	if root, ok := m.st.LocalRoot(); ok {
		return internal.CreateDir(fmt.Sprintf("%s/%s", root, dir))
	}
	return nil
}

//Rename 路径重命名（仅模式零存量；ver/ref 模式路径由服务端生成，不接受改名）
func (m *Module) Rename(opath, npath string) error {
	opath, npath = strings.Trim(opath, "/"), strings.Trim(npath, "/")
	if opath == "" || npath == "" || opath == npath {
		return errs.NewErrorf(http.StatusNotAcceptable, "路径非法:%s->%s", opath, npath)
	}
	//目标路径段/内部保留首段校验（与 UploadSct 同规）：改名把行落进内部区物理键
	//会与冷存/回收区键冲突，ParsePhysical 误判导致区/行错乱
	nsegs := strings.Split(npath, "/")
	for _, seg := range nsegs {
		if seg == "" || seg == "." || seg == ".." {
			return errs.NewErrorf(http.StatusNotAcceptable, "目标路径非法:%s", npath)
		}
	}
	switch nsegs[0] {
	case ".archive", ".recycle", ".history", ".fp", "tmp":
		return errs.NewErrorf(http.StatusNotAcceptable, "目标路径首段为NFS内部保留名:%s", npath)
	}
	//目标路径不得被占用（行或墓碑任一存在即拒绝）
	if _, ok, _ := m.mt.GetFile(npath); ok {
		return errs.NewErrorf(http.StatusConflict, "目标路径已存在:%s", npath)
	}
	if _, ok, _ := m.mt.GetTomb(npath); ok {
		return errs.NewErrorf(http.StatusConflict, "目标路径已存在:%s", npath)
	}
	rows, err := m.mt.ListPage(opath, "", true, 0, 0)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errs.NewErrorf(http.StatusNotFound, "路径不存在:%s", opath)
	}
	for _, row := range rows {
		if row.Mode != meta.ModeSct {
			return errs.NewErrorf(http.StatusNotAcceptable, "版本/标识模式路径不支持重命名:%s", row.Path)
		}
	}
	//物理先行，事务改写行路径（crash 中断：孤儿由 Rebuild 收养/对账）
	for _, row := range rows {
		np := npath + strings.TrimPrefix(row.Path, opath)
		if err := m.st.Move(m.zoneKeyByStatus(row), m.zoneKeyByStatus(&meta.FileRow{Path: np, Mode: row.Mode, Status: row.Status})); err != nil {
			return err
		}
	}
	return m.mt.WithTx(func(tx *sql.Tx) error {
		for _, row := range rows {
			np := npath + strings.TrimPrefix(row.Path, opath)
			if _, err := meta.DeleteFile(tx, row.Path); err != nil {
				return err
			}
			nrow := *row
			nrow.Path = np
			nrow.OrigName = path.Base(np)
			if err := meta.InsertFile(tx, &nrow); err != nil {
				return err
			}
			//旧路径写短命墓碑：裸 delete 流水在 ServeDelta 侧因行/碑皆无被跳过，
			//对端旧路径行永不清除（快照也不删本地多出行）——改名在集群视角是
			//"旧路径删除+新路径落盘"，删除必须由墓碑承载才可达
			tomb := &meta.TombRow{
				Path:       row.Path,
				Mode:       row.Mode,
				FileID:     row.FileID,
				TombTime:   meta.Now(),
				ContentVer: row.ContentVer,
				PurgeAfter: meta.Now() + m.c.PurgeAfter*3600 + 2*m.c.SyncInterval,
			}
			if err := meta.UpsertTomb(tx, tomb); err != nil {
				return err
			}
			if err := meta.AddEvent(tx, np, "rename", "", opath); err != nil {
				return err
			}
			if err := meta.AppendSync(tx, np, "put"); err != nil {
				return err
			}
			if err := meta.AppendSync(tx, row.Path, "delete"); err != nil {
				return err
			}
		}
		return nil
	})
}

//Replace 覆盖式变更（接口层）：返回逻辑路径
func (m *Module) Replace(name string, buff []byte, summary string, user string) (string, error) {
	row, err := m.ReplaceRow(name, buff, summary, user)
	if err != nil {
		return "", err
	}
	return row.Path, nil
}

//GetHistory 文件历史变更记录（冻结历史；云后端无历史返回空表）
func (m *Module) GetHistory(name string) (infs.FileHistoryList, error) {
	if m.hist == nil {
		return make(infs.FileHistoryList, 0), nil
	}
	return m.hist.List(name)
}

//GetHistoryFile 读取指定历史版本
func (m *Module) GetHistoryFile(name string, seq int) ([]byte, string, error) {
	if m.hist == nil {
		return nil, "", errs.NewErrorf(http.StatusNotFound, "历史版本不存在:%s[%d]", name, seq)
	}
	buff, ext, err := m.hist.ReadVersion(name, seq)
	if err != nil {
		return nil, "", err
	}
	return buff, ext, nil
}
