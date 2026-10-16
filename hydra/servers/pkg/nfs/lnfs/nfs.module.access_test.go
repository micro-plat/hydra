package lnfs

import (
	"testing"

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
