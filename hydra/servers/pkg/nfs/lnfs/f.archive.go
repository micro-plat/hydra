package lnfs

import (
	"fmt"
	"os"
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
