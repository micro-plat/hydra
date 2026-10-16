package lnfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestArchiveWindowCheckKeepsEntry(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a/b.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	//模拟归档后、持久化前的窗口期：核心操作不落盘即触发check
	if err := l.archiveTo("a/b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.GetFP("a/b.txt"); !ok {
		t.Fatal("归档窗口期check不应清除条目")
	}
}

func TestCheckHealsOrphanArchiveFile(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a/b.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	//手工移入冷存区（模拟持久化失败/崩溃重启：.fp仍为active）
	dst := l.ArchPath("a/b.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(l.path, "a/b.txt"), dst); err != nil {
		t.Fatal(err)
	}
	//显式check与watcher触发的异步check任一完成自愈即可，轮询至稳定
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := l.check(); err != nil {
			t.Fatal(err)
		}
		if fp, ok := l.GetFP("a/b.txt"); ok && fp.IsArchived() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("冷存区孤儿文件未被check自愈为归档态")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDeleteArchivedRejectsActive(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a/b.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := l.DeleteArchived("a/b.txt"); err == nil {
		t.Fatal("未归档文件应拒绝DeleteArchived")
	}
	if _, ok := l.GetFP("a/b.txt"); !ok {
		t.Fatal("active条目不应被DeleteArchived清除")
	}
}

func TestRestoreMissingFile(t *testing.T) {
	l := newTestLocal(t)
	if err := l.Restore("not/exists.txt"); err == nil {
		t.Fatal("冷存区不存在的文件恢复应报错")
	}
}

func TestCheckHealsZombieArchivedEntry(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a/b.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := l.Archive("a/b.txt"); err != nil {
		t.Fatal(err)
	}
	//模拟崩溃窗口：文件已移回工作区但归档状态未持久化（FPS/.fp仍记archived、冷存区物理消失）
	if err := os.Rename(l.ArchPath("a/b.txt"), filepath.Join(l.path, "a/b.txt")); err != nil {
		t.Fatal(err)
	}
	//显式check与watcher触发的异步check任一完成自愈即可，轮询至稳定
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := l.check(); err != nil {
			t.Fatal(err)
		}
		if fp, ok := l.GetFP("a/b.txt"); ok && !fp.IsArchived() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("僵尸归档未被check自愈为active")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := l.FRead("a/b.txt"); err != nil {
		t.Fatalf("自愈后应可正常读取: %v", err)
	}
}
