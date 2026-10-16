package lnfs

import (
	"fmt"
	"os"
	"sort"
	"sync"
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
	if err := h.Add("a.txt", []byte("v1"), "u1", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := h.Add("a.txt", []byte("v2"), "u2", "s2"); err != nil {
		t.Fatal(err)
	}
	if err := h.Add("a.txt", []byte("v3"), "u3", "s3"); err != nil { //超出max=2 → v1被裁剪
		t.Fatal(err)
	}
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

func TestHistoryRemove(t *testing.T) {
	h := newTestHistory(t, 5, []string{"txt"})
	for i := 1; i <= 3; i++ {
		if err := h.Add("a.txt", []byte(fmt.Sprintf("v%d", i)), "u", "s"); err != nil {
			t.Fatal(err)
		}
	}
	indexPath := h.indexPath("a.txt")
	versionPaths := []string{h.versionPath("a.txt", 1), h.versionPath("a.txt", 2), h.versionPath("a.txt", 3)}
	h.Remove("a.txt")
	if list, err := h.List("a.txt"); err != nil || len(list) != 0 {
		t.Fatalf("Remove后清单应为空: %v %v", list, err)
	}
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("清单文件应已删除: %v", err)
	}
	for i, p := range versionPaths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("版本文件v%d应已删除: %v", i+1, err)
		}
	}
}

func TestHistoryAddFailsOnCorruptIndex(t *testing.T) {
	h := newTestHistory(t, 5, []string{"txt"})
	if err := h.Add("a.txt", []byte("v1"), "u1", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.indexPath("a.txt"), []byte("{broken"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := h.Add("a.txt", []byte("v2"), "u2", "s2"); err == nil {
		t.Fatal("清单损坏时Add应响亮失败，而非静默重置seq覆盖旧版本")
	}
}

func TestHistoryConcurrentAdd(t *testing.T) {
	h := newTestHistory(t, 100, []string{"txt"})
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if err := h.Add("a.txt", []byte(fmt.Sprintf("g%d-v%d", g, i)), "u", "s"); err != nil {
					t.Errorf("并发Add失败: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
	list, err := h.List("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 50 {
		t.Fatalf("50次并发Add应全部留存，实际%d个", len(list))
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Seq < list[j].Seq })
	for i, v := range list {
		if v.Seq != i+1 {
			t.Fatalf("seq应严格为1..50无重复，位置%d为seq%d", i+1, v.Seq)
		}
	}
}

func TestHistoryListOnCorruptIndexReturnsEmpty(t *testing.T) {
	h := newTestHistory(t, 3, []string{"txt"})
	if err := h.Add("a.txt", []byte("v1"), "u1", "s1"); err != nil {
		t.Fatal(err)
	}
	//模拟磁盘满半写：清单损坏后查询不得panic，返回空列表
	if err := os.WriteFile(h.indexPath("a.txt"), []byte("{broken"), 0666); err != nil {
		t.Fatal(err)
	}
	list, err := h.List("a.txt")
	if err != nil {
		t.Fatalf("查询路径应吞掉损坏错误返回空: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("损坏清单查询应返回空列表: %+v", list)
	}
}
