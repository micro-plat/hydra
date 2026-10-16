package lnfs

import (
	"os"
	"path/filepath"
	"testing"
)

func newTestLocal(t *testing.T) *local {
	t.Helper()
	l := newLocal(t.TempDir(), nil, nil)
	t.Cleanup(func() { l.Close() })
	return l
}

func TestArchiveAndRestore(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a/b.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}

	//归档：工作区消失、.archive出现、FPS状态变更
	if err := l.Archive("a/b.txt"); err != nil {
		t.Fatalf("归档失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.path, "a/b.txt")); !os.IsNotExist(err) {
		t.Fatal("工作区文件应已移走")
	}
	if _, err := os.Stat(l.ArchPath("a/b.txt")); err != nil {
		t.Fatalf("冷存区文件应存在: %v", err)
	}
	fp, ok := l.GetFP("a/b.txt")
	if !ok || !fp.IsArchived() || fp.AArchTime.IsZero() {
		t.Fatalf("FPS状态错误: %+v", fp)
	}

	//check对账后归档条目仍在
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.GetFP("a/b.txt"); !ok {
		t.Fatal("check后归档条目不应被清除")
	}

	//恢复：回到工作区、状态active、AArchTime清零
	if err := l.Restore("a/b.txt"); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.path, "a/b.txt")); err != nil {
		t.Fatal("文件应回到工作区")
	}
	fp, _ = l.GetFP("a/b.txt")
	if fp.IsArchived() {
		t.Fatal("恢复后状态应为active")
	}
}

func TestDeleteArchived(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	l.SaveFile("a/b.txt", []byte("hello"))
	l.Archive("a/b.txt")
	if err := l.DeleteArchived("a/b.txt"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, ok := l.GetFP("a/b.txt"); ok {
		t.Fatal("FPS条目应已删除")
	}
	if _, err := os.Stat(l.ArchPath("a/b.txt")); !os.IsNotExist(err) {
		t.Fatal("冷存区文件应已删除")
	}
}

func TestArchiveMissingFile(t *testing.T) {
	l := newTestLocal(t)
	if err := l.Archive("not/exists.txt"); err == nil {
		t.Fatal("不存在的文件归档应报错")
	}
}
