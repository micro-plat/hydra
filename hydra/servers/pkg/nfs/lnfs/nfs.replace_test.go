package lnfs

import (
	"net/http"
	"testing"

	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/lib4go/errs"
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
	//历史v1=旧内容（含变更人/摘要/时间——需求3：历史变更记录）
	list, _ := m.GetHistory("docs/a.txt")
	if len(list) != 1 || list[0].User != "zhangsan" || list[0].Summary != "修订第二章" || list[0].Time == "" {
		t.Fatalf("历史记录错误: %+v", list)
	}
	vb, _, err := m.GetHistoryFile("docs/a.txt", 1)
	if err != nil || string(vb) != "v1" {
		t.Fatalf("v1应为旧内容: %s %v", vb, err)
	}
	//Version持久化契约（Task 13按Version比较做集群内容同步）
	fps, err := m.Local.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if v := fps["docs/a.txt"]; v == nil || v.Version != 1 {
		t.Fatalf("首次替换后.fp应记录version=1: %+v", v)
	}
	if _, err := m.Replace("docs/a.txt", []byte("v3"), "三次修订", "lisi"); err != nil {
		t.Fatal(err)
	}
	if fps, _ = m.Local.FPRead(); fps["docs/a.txt"] == nil || fps["docs/a.txt"].Version != 2 {
		t.Fatalf("第二次替换后version应为2: %+v", fps["docs/a.txt"])
	}
}

func TestReplaceRequiresSummary(t *testing.T) {
	m := newReplaceModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Save("a.txt", []byte("v1"))
	if _, err := m.Replace("a.txt", []byte("v2"), "", "u"); err == nil {
		t.Fatal("受管扩展名缺少摘要应报错")
	} else if code := errs.GetCode(err); code != http.StatusNotAcceptable {
		t.Fatalf("缺少摘要应为406,实际%d", code)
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
	//钉死ensureActive→FRead顺序：归档前内容成为历史v1，新内容可读
	if buff, _, _ := m.Get("a.txt"); string(buff) != "v2" {
		t.Fatalf("替换后应可读新内容: %s", buff)
	}
	if list, _ := m.GetHistory("a.txt"); len(list) != 1 || list[0].Seq != 1 {
		t.Fatalf("归档文件替换应将归档前内容存为v1: %+v", list)
	}
	if vb, _, err := m.GetHistoryFile("a.txt", 1); err != nil || string(vb) != "v1" {
		t.Fatalf("v1应为归档前旧内容: %s %v", vb, err)
	}
}
