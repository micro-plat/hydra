package lnfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/micro-plat/hydra/conf/server/nfs"
)

func newRestoreModule(t *testing.T) *Module {
	t.Helper()
	m := newModule(&nfs.NFS{Local: t.TempDir()}, "")
	t.Cleanup(func() { m.Close() })
	return m
}

//TestRestoreIfArchived 归档文件透明恢复：物理文件回工作区、状态active、ATime刷新
func TestRestoreIfArchived(t *testing.T) {
	m := newRestoreModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("docs/a.txt", []byte("v1"))

	//记录归档前访问时间（零值时以ModTime兜底）
	fp, ok := m.Local.GetFP("docs/a.txt")
	if !ok {
		t.Fatal("保存后应存在指纹")
	}
	before := fp.GetATime()

	if err := m.Local.Archive("docs/a.txt"); err != nil {
		t.Fatalf("归档失败: %v", err)
	}
	//工作区物理文件已移入冷存区
	if _, err := os.Stat(filepath.Join(m.c.Local, "docs", "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("归档后工作区不应存在物理文件: %v", err)
	}

	if !m.RestoreIfArchived("docs/a.txt") {
		t.Fatal("归档文件应恢复成功")
	}
	//物理文件已回到工作区
	if _, err := os.Stat(filepath.Join(m.c.Local, "docs", "a.txt")); err != nil {
		t.Fatalf("恢复后工作区应存在物理文件: %v", err)
	}
	//状态非归档
	fp, ok = m.Local.GetFP("docs/a.txt")
	if !ok {
		t.Fatal("恢复后应存在指纹")
	}
	if fp.IsArchived() {
		t.Fatal("恢复后状态应为active")
	}
	//ATime已刷新：不早于归档前，且距当前时刻数秒内
	if fp.GetATime().Before(before) {
		t.Fatalf("恢复后ATime应已刷新: %v 早于 %v", fp.GetATime(), before)
	}
	if d := time.Since(fp.GetATime()); d > 5*time.Second {
		t.Fatalf("恢复后ATime应接近当前时刻, 实际距今%v", d)
	}
}

//TestRestoreIfArchivedNotArchived active文件与不存在文件均不应触发恢复
func TestRestoreIfArchivedNotArchived(t *testing.T) {
	m := newRestoreModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("a.txt", []byte("v1"))
	if m.RestoreIfArchived("a.txt") {
		t.Fatal("active文件不应触发恢复")
	}
	if m.RestoreIfArchived("none/x.txt") {
		t.Fatal("不存在文件应返回false")
	}
}

//TestRestoreIfArchivedDoesNotRearchive 恢复即访问：ATime刷新后不得立即被重新归档（防抖动回归）
func TestRestoreIfArchivedDoesNotRearchive(t *testing.T) {
	m := newRestoreModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("docs/a.txt", []byte("v1"))
	m.Local.Archive("docs/a.txt")
	if !m.RestoreIfArchived("docs/a.txt") {
		t.Fatal("归档文件应恢复成功")
	}
	fp, ok := m.Local.GetFP("docs/a.txt")
	if !ok {
		t.Fatal("恢复后应存在指纹")
	}
	if shouldArchive(time.Now(), fp, time.Hour) {
		t.Fatal("恢复后ATime新鲜, 一小时内不应再归档")
	}
}

//TestRestoreIfArchivedConcurrent 并发恢复同一归档文件：输家Restore失败后经活状态重查返回true
func TestRestoreIfArchivedConcurrent(t *testing.T) {
	m := newRestoreModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("docs/a.txt", []byte("v1"))
	m.Local.Archive("docs/a.txt")

	//channel对齐起点：两协程同时进入RestoreIfArchived，都读到归档态后并发抢恢复
	start := make(chan struct{})
	res := make([]bool, 2)
	done := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			<-start
			res[i] = m.RestoreIfArchived("docs/a.txt")
			done <- struct{}{}
		}(i)
	}
	close(start)
	for i := 0; i < 2; i++ {
		<-done
	}
	if !res[0] || !res[1] {
		t.Fatalf("并发恢复双方都应返回true（输家经重查路径）: %v %v", res[0], res[1])
	}
	if fp, ok := m.Local.GetFP("docs/a.txt"); !ok || fp.IsArchived() {
		t.Fatal("并发恢复后应为active")
	}
}
