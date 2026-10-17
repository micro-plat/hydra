package lnfs

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"
)

const archiveDir = ".archive"

//ArchPath 冷存区中的物理路径
func (l *local) ArchPath(name string) string {
	return filepath.Join(l.path, archiveDir, filepath.FromSlash(name))
}

//archiveTo 核心归档：移动文件并更新FPS状态（不落盘.fp，由调用方统一持久化）
func (l *local) archiveTo(name string) error {
	l.archMu.Lock()
	defer l.archMu.Unlock()
	src := filepath.Join(l.path, name)
	dst := l.ArchPath(name)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("工作区文件不存在:%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		return fmt.Errorf("创建冷存目录失败:%w", err)
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("归档移动失败:%w", err)
	}
	if fx, ok := l.FPS.Get(name); ok {
		fp := fx.(*eFileFP)
		l.fpMu.Lock()
		fp.Status = FileStatusArchived
		fp.AArchTime = time.Now()
		l.fpMu.Unlock()
	}
	return nil
}

//Archive 工作区文件移入冷存区（单次调用，立即持久化）
func (l *local) Archive(name string) error {
	if err := l.archiveTo(name); err != nil {
		return err
	}
	return l.FPWrite(l.FPS.Items())
}

//restoreTo 核心恢复：移回工作区并更新FPS状态（不落盘.fp）
func (l *local) restoreTo(name string) error {
	l.archMu.Lock()
	defer l.archMu.Unlock()
	dst := filepath.Join(l.path, name)
	src := l.ArchPath(name)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("冷存区文件不存在:%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		return fmt.Errorf("创建工作目录失败:%w", err)
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("恢复移动失败:%w", err)
	}
	if fx, ok := l.FPS.Get(name); ok {
		fp := fx.(*eFileFP)
		l.fpMu.Lock()
		fp.Status = FileStatusActive
		fp.AArchTime = time.Time{}
		fp.ATime = time.Now()
		l.fpMu.Unlock()
	}
	return nil
}

//Restore 冷存区文件移回工作区（单次调用，立即持久化）
func (l *local) Restore(name string) error {
	if err := l.restoreTo(name); err != nil {
		return err
	}
	return l.FPWrite(l.FPS.Items())
}

//deleteArchivedTo 核心删除：删除冷存文件并移除FPS条目（不落盘.fp）
func (l *local) deleteArchivedTo(name string) error {
	l.archMu.Lock()
	defer l.archMu.Unlock()
	if fx, ok := l.FPS.Get(name); ok && !fx.(*eFileFP).IsArchived() {
		return fmt.Errorf("文件%s未归档,拒绝删除", name)
	}
	if err := os.Remove(l.ArchPath(name)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除冷存文件失败:%w", err)
	}
	l.FPS.Remove(name)
	return nil
}

//DeleteArchived 删除冷存区文件并移除FPS条目（单次调用，立即持久化）
func (l *local) DeleteArchived(name string) error {
	if err := l.deleteArchivedTo(name); err != nil {
		return err
	}
	return l.FPWrite(l.FPS.Items())
}

//adoptArchived 冷存收养：.archive中物理存在但FPS无条目的文件，重建为归档条目
//覆盖.fp元数据整体丢失的事故现场（非原子写截断/误清空）：物理冷存文件悬空无引用时，
//凭磁盘事实恢复条目，使透明恢复（静态钩子/ensureActive）重新可用
//幂等性：仅填补缺失键。归档/恢复/删除的各变更方全程保持键存在于FPS（先建条目后移动，
//或移动后改状态），故与本函数无竞态；新指针尚未共享，构造无需持fpMu（锁序约定见f.local.go头部）
func (l *local) adoptArchived() (int, error) {
	//地址未定的启动窗口（newLocal后、Update前）不收养：条目Hosts须含本机地址，
	//带空串会干扰集群下载路由；留待下轮check收养
	if l.currentAddr == "" {
		return 0, nil
	}
	archRoot := filepath.Join(l.path, archiveDir)
	if _, err := os.Stat(archRoot); os.IsNotExist(err) {
		return 0, nil //冷存区尚未创建：无孤儿可收养
	}
	count := 0
	err := filepath.WalkDir(archRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			//根级错误上抛由check()统一失败重试；子级降级跳过——
			//单个子目录不可读（ACL/杀软隔离）不应让整个持久化层每轮早退
			if p == archRoot {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		//p = archRoot + 分隔符 + 相对路径；ToSlash统一为FPS键形式（Windows分隔符归一）
		key := filepath.ToSlash(p[len(archRoot)+1:])
		if l.adoptOne(key) {
			count++
		}
		return nil
	})
	return count, err
}

//adoptOne 收养单个冷存文件：仅当键缺失且物理文件现场确认存在时重建归档条目
//现场os.Stat复核（不用WalkDir的DirEntry信息）闭合与deleteArchivedTo的TOCTOU：
//其先删物理后删键，故Has未命中即证明删除两步已完成，Stat必看不到文件；
//DirEntry.Info可能取自readdir时刻的缓存（Windows尤甚），已删文件不报错会复活僵尸条目
func (l *local) adoptOne(key string) bool {
	if l.FPS.Has(key) {
		return false
	}
	info, err := os.Stat(l.ArchPath(key))
	if err != nil {
		return false //物理不存在（并发删除）/不可读：跳过，下轮check重试
	}
	l.FPS.Set(key, &eFileFP{
		Path:    key,
		Name:    path.Base(key),
		Size:    info.Size(),
		ModTime: info.ModTime(),
		Status:  FileStatusArchived,
		//ATime按ModTime兜底：真实访问时刻不可知（仅影响淘汰排序，不参与删除判定）
		ATime: info.ModTime(),
		//AArchTime从收养时刻起算：真实归档时刻不可知，若按ModTime兜底则旧内容
		//（被归档的恰是旧文件）立即满足T2删除条件，磁盘高压节点上会把"事故恢复"
		//放大为"批量物理删除"；与check()对账分支的零值兜底对齐（f.local.go用time.Now）
		AArchTime: time.Now(),
		Hosts:     []string{l.currentAddr},
	})
	return true
}
