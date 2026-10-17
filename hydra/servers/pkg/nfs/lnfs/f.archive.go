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
//ATime/AArchTime按ModTime兜底：真实访问/归档时刻已不可知，取保守近似（与存量扫描兜底同源）
func (l *local) adoptArchived() (int, error) {
	archRoot := filepath.Join(l.path, archiveDir)
	if _, err := os.Stat(archRoot); os.IsNotExist(err) {
		return 0, nil //冷存区尚未创建：无孤儿可收养
	}
	count := 0
	err := filepath.WalkDir(archRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err //真实IO错误上抛，由check()统一失败重试
		}
		if d.IsDir() {
			return nil
		}
		//p = archRoot + 分隔符 + 相对路径；ToSlash统一为FPS键形式（Windows分隔符归一）
		key := filepath.ToSlash(p[len(archRoot)+1:])
		if l.FPS.Has(key) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil //单文件stat失败跳过，下轮check重试
		}
		l.FPS.Set(key, &eFileFP{
			Path:      key,
			Name:      path.Base(key),
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			Status:    FileStatusArchived,
			ATime:     info.ModTime(),
			AArchTime: info.ModTime(),
			Hosts:     []string{l.currentAddr},
		})
		count++
		return nil
	})
	return count, err
}
