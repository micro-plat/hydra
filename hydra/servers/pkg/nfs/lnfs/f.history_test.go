package lnfs

import (
	"testing"
)

func newTestHistory(t *testing.T, max int, exts []string) *history {
	t.Helper()
	return newHistory(t.TempDir(), max, exts)
}

func TestHistoryAddAndList(t *testing.T) {
	h := newTestHistory(t, 3, []string{"txt", "docx"})
	if err := h.Add("docs/a.txt", []byte("v1"), "zhangsan", "初版定稿"); err != nil {
		t.Fatal(err)
	}
	if err := h.Add("docs/a.txt", []byte("v2"), "lisi", "修订第二章"); err != nil {
		t.Fatal(err)
	}
	list, err := h.List("docs/a.txt")
	if err != nil || len(list) != 2 {
		t.Fatalf("应有2个版本: %v %v", list, err)
	}
	if list[0].Seq != 1 || list[0].User != "zhangsan" || list[0].Summary != "初版定稿" {
		t.Fatalf("v1记录错误: %+v", list[0])
	}
	if list[1].Seq != 2 || list[1].User != "lisi" {
		t.Fatalf("v2记录错误: %+v", list[1])
	}
}

func TestHistoryTrackByExt(t *testing.T) {
	h := newTestHistory(t, 3, []string{"txt"})
	if h.track("a.txt") != true {
		t.Fatal("txt应受管")
	}
	if h.track("b.png") {
		t.Fatal("png不应受管")
	}
	if h.track("无扩展名") {
		t.Fatal("无扩展名不应受管")
	}
}

func TestHistoryPrune(t *testing.T) {
	h := newTestHistory(t, 2, []string{"txt"})
	h.Add("a.txt", []byte("v1"), "u1", "s1")
	h.Add("a.txt", []byte("v2"), "u2", "s2")
	h.Add("a.txt", []byte("v3"), "u3", "s3") //超出max=2 → v1被裁剪
	list, _ := h.List("a.txt")
	if len(list) != 2 || list[0].Seq != 2 || list[1].Seq != 3 {
		t.Fatalf("应只保留v2,v3: %+v", list)
	}
	if _, _, err := h.ReadVersion("a.txt", 1); err == nil {
		t.Fatal("v1内容应已删除")
	}
}

func TestHistoryReadVersion(t *testing.T) {
	h := newTestHistory(t, 3, []string{"txt"})
	h.Add("a.txt", []byte("v1内容"), "u1", "s1")
	buff, ctp, err := h.ReadVersion("a.txt", 1)
	if err != nil || string(buff) != "v1内容" {
		t.Fatalf("读取版本失败: %v", err)
	}
	if ctp != "text/plain" {
		t.Fatalf("content type错误: %s", ctp)
	}
}

func TestHistoryListEmpty(t *testing.T) {
	h := newTestHistory(t, 3, []string{"txt"})
	list, err := h.List("never.txt")
	if err != nil || len(list) != 0 {
		t.Fatalf("无历史应返回空列表: %v %v", list, err)
	}
}
