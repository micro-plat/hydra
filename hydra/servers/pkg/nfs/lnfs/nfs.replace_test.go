package lnfs

import (
	"testing"

	"github.com/micro-plat/hydra/conf/server/nfs"
)

func newReplaceModule(t *testing.T) *Module {
	t.Helper()
	m := newModule(&nfs.NFS{Local: t.TempDir()}, "")
	t.Cleanup(func() { m.Close() })
	return m
}

func TestReplaceCreatesHistory(t *testing.T) {
	m := newReplaceModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("docs/a.txt", []byte("v1"))

	npath, err := m.Replace("docs/a.txt", []byte("v2"), "修订第二章", "zhangsan")
	if err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if npath != "docs/a.txt" {
		t.Fatalf("路径不应变化: %s", npath)
	}
	//内容已覆盖
	buff, _, _ := m.Get("docs/a.txt")
	if string(buff) != "v2" {
		t.Fatal("内容应被覆盖")
	}
	//历史v1=旧内容
	list, _ := m.GetHistory("docs/a.txt")
	if len(list) != 1 || list[0].User != "zhangsan" || list[0].Summary != "修订第二章" {
		t.Fatalf("历史记录错误: %+v", list)
	}
	vb, _, err := m.GetHistoryFile("docs/a.txt", 1)
	if err != nil || string(vb) != "v1" {
		t.Fatalf("v1应为旧内容: %s %v", vb, err)
	}
}

func TestReplaceRequiresSummary(t *testing.T) {
	m := newReplaceModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("a.txt", []byte("v1"))
	if _, err := m.Replace("a.txt", []byte("v2"), "", "u"); err == nil {
		t.Fatal("受管扩展名缺少摘要应报错")
	}
}

func TestReplaceUntrackedExtNoHistory(t *testing.T) {
	m := newReplaceModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("b.png", []byte("img1"))
	if _, err := m.Replace("b.png", []byte("img2"), "", "u"); err != nil {
		t.Fatalf("非受管扩展名摘要应可选: %v", err)
	}
	if list, _ := m.GetHistory("b.png"); len(list) != 0 {
		t.Fatal("图片不应产生历史")
	}
}

func TestReplaceMissingFile(t *testing.T) {
	m := newReplaceModule(t)
	if _, err := m.Replace("none.txt", []byte("x"), "s", "u"); err == nil {
		t.Fatal("目标不存在应报错")
	}
}

func TestReplaceArchivedFile(t *testing.T) {
	m := newReplaceModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("a.txt", []byte("v1"))
	m.Local.Archive("a.txt")
	if _, err := m.Replace("a.txt", []byte("v2"), "s", "u"); err != nil {
		t.Fatalf("归档文件替换应先恢复: %v", err)
	}
	if fp, _ := m.Local.GetFP("a.txt"); fp.IsArchived() {
		t.Fatal("替换后应为active")
	}
}
