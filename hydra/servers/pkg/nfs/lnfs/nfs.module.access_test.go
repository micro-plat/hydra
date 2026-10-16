package lnfs

import (
	"os"
	"testing"
	"time"

	"github.com/micro-plat/hydra/conf/server/nfs"
)

func newTestModule(t *testing.T) *Module {
	t.Helper()
	m := newModule(&nfs.NFS{Local: t.TempDir()}, "")
	t.Cleanup(func() { m.Close() })
	return m
}

func TestGetRestoresArchivedFile(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("docs/a.txt", []byte("v1"))
	m.Local.Archive("docs/a.txt")

	//Get命中归档文件 → 自动恢复到工作区并返回内容
	buff, _, err := m.Get("docs/a.txt")
	if err != nil {
		t.Fatalf("读取归档文件失败: %v", err)
	}
	if string(buff) != "v1" {
		t.Fatalf("内容错误: %s", buff)
	}
	if fp, _ := m.Local.GetFP("docs/a.txt"); fp.IsArchived() {
		t.Fatal("读取后应恢复为active")
	}
}

func TestGetAdvancesATime(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("docs/a.txt", []byte("v1"))
	before, _ := m.Local.GetFP("docs/a.txt")
	b1 := before.GetATime()
	time.Sleep(10 * time.Millisecond)
	if _, _, err := m.Get("docs/a.txt"); err != nil {
		t.Fatal(err)
	}
	after, _ := m.Local.GetFP("docs/a.txt")
	if !after.GetATime().After(b1) {
		t.Fatalf("Get后访问时间应前进: before=%v after=%v", b1, after.GetATime())
	}
}

func TestGetFailsWhenArchiveFileMissing(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("docs/a.txt", []byte("v1"))
	m.Local.Archive("docs/a.txt")
	//冷存区物理文件丢失且工作区也无文件：无法恢复，Get应报错（该状态check亦无法自愈）
	if err := os.Remove(m.Local.ArchPath("docs/a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Get("docs/a.txt"); err == nil {
		t.Fatal("冷存区文件丢失时Get应报错")
	}
}

func TestCheckAndDownloadShortCircuitsArchived(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("docs/a.txt", []byte("v1"))
	m.Local.Archive("docs/a.txt")
	//归档文件视为本地已有，不触发任何集群拉取
	if err := m.CheckAndDownload("docs/a.txt"); err != nil {
		t.Fatalf("归档文件CheckAndDownload应短路返回nil: %v", err)
	}
}
