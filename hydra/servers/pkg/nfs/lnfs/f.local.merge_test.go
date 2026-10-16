package lnfs

import (
	"testing"
)

func TestMergeTriggersDownloadWhenRemoteNewer(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	l.SaveFile("a.txt", []byte("old"))
	localFP, _ := l.GetFP("a.txt")
	localFP.Version = 1 //本地已被替换过一次

	//远端又被替换：Version更高
	remote := &eFileFP{
		Path: "a.txt", Name: "a.txt", Size: 99,
		Version: 2,
		Hosts:   []string{"10.0.0.2:8080"},
	}
	_, download, err := l.Merge(EFileFPLists{"a.txt": remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := download["a.txt"]; !ok {
		t.Fatal("远端版本较新应触发download")
	}
}

func TestMergeReportsWhenLocalNewer(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	l.SaveFile("a.txt", []byte("new-content"))
	localFP, _ := l.GetFP("a.txt")
	localFP.Version = 3 //本地已被替换过三次

	remote := &eFileFP{
		Path: "a.txt", Name: "a.txt", Size: 3,
		Version: 1, //远端更旧
		Hosts:   []string{"10.0.0.2:8080"},
	}
	reports, download, err := l.Merge(EFileFPLists{"a.txt": remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := download["a.txt"]; ok {
		t.Fatal("远端版本较旧不应download")
	}
	if _, ok := reports["a.txt"]; !ok {
		t.Fatal("本地版本较新应触发report（让对方来拉取）")
	}
	//钉死report来自版本分支而非Hosts合并（旧路径放fp(v1)，新路径放lk(v3)，可判伪）
	if reports["a.txt"].Version != 3 {
		t.Fatalf("本地较新的report应携带本地指纹(v3)，实际v%d", reports["a.txt"].Version)
	}
}

func TestMergeZeroVersionKeepsLegacyBehavior(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	l.SaveFile("a.txt", []byte("x")) //存量文件：Version恒为0

	//双方都是0版本（从未替换）→ 不比较内容，仅合并Hosts（保持现状）
	remote := &eFileFP{
		Path: "a.txt", Name: "a.txt", Size: 1, Version: 0,
		Hosts: []string{"10.0.0.2:8080"},
	}
	reports, download, err := l.Merge(EFileFPLists{"a.txt": remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := download["a.txt"]; ok {
		t.Fatal("零版本存量文件不应触发download（保持现状）")
	}
	if _, ok := reports["a.txt"]; !ok {
		t.Fatal("Hosts合并有变化应触发report（保持现状）")
	}
}
