package lnfs

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

//TestFPWriteAtomicNoTempLeftover 原子落盘：写入/覆写后不残留.tmp临时文件，内容可完整读回
func TestFPWriteAtomicNoTempLeftover(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.fpPath); err != nil {
		t.Fatalf(".fp应已生成: %v", err)
	}
	if _, err := os.Stat(l.fpPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("临时文件应随rename顶替清理，不应残留")
	}
	//覆写路径：再次写入仍无残留且内容正确
	if _, err := l.SaveFile("b.txt", []byte("world")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.fpPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("覆写后临时文件不应残留")
	}
	list, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("指纹条目应为2: %d", len(list))
	}
}

//TestFPReadQuarantinesCorruptFile 损坏.fp隔离：改名保留现场、返回空表不报错（防check()永久早退）
func TestFPReadQuarantinesCorruptFile(t *testing.T) {
	l := newTestLocal(t)
	if err := os.WriteFile(l.fpPath, []byte(`{"path":"a.txt","name":"a`), 0666); err != nil {
		t.Fatal(err)
	}
	list, err := l.FPRead()
	if err != nil {
		t.Fatalf("损坏.fp应被隔离而非向上报错: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("隔离后应返回空表: %d", len(list))
	}
	if _, err := os.Stat(l.fpPath); !os.IsNotExist(err) {
		t.Fatal("损坏的.fp应已被改名移走")
	}
	matches, err := filepath.Glob(l.fpPath + ".corrupt.*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("应保留一份损坏现场备份: %v %v", matches, err)
	}
	//隔离只发生一次：文件已不存在，二次读取安静返回空表
	list, err = l.FPRead()
	if err != nil || len(list) != 0 {
		t.Fatalf("隔离后二次读取应为空表: %v %d", err, len(list))
	}
}

//TestFPReadPrunesCorruptBackups 损坏备份只保留最近2份：反复隔离事件不无界累积隐藏文件
func TestFPReadPrunesCorruptBackups(t *testing.T) {
	l := newTestLocal(t)
	for i := 1; i <= 3; i++ {
		if err := os.WriteFile(fmt.Sprintf("%s.corrupt.%d", l.fpPath, i), []byte("junk"), 0666); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(l.fpPath, []byte(`{"broken`), 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := l.FPRead(); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(l.fpPath + ".corrupt.*")
	if err != nil || len(matches) != 2 {
		t.Fatalf("应只保留最近2份备份: %v %v", matches, err)
	}
	//字典序最大的两份保留（新隔离的UnixNano名必然最新）
	sort.Strings(matches)
	if !strings.HasSuffix(matches[1], ".corrupt.3") {
		t.Fatalf("保留的应是最新两份: %v", matches)
	}
}

//TestCheckRecoversFromCorruptFP 事故自愈闭环：损坏.fp + 冷存物理文件在 → check()收养条目并重建.fp
func TestCheckRecoversFromCorruptFP(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	buildOrphanArchive(t, l, "20260610/a.vue", "aaa")
	//留一份损坏的.fp（模拟进程被杀时的截断现场）
	if err := os.WriteFile(l.fpPath, []byte(`{"broken`), 0666); err != nil {
		t.Fatal(err)
	}
	//显式check与watcher触发的异步check任一完成自愈即可，轮询至稳定
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := l.check(); err != nil {
			t.Fatalf("损坏.fp下check应隔离后正常完成: %v", err)
		}
		if fp, ok := l.GetFP("20260610/a.vue"); ok && fp.IsArchived() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("冷存孤儿未被收养为归档条目")
		}
		time.Sleep(10 * time.Millisecond)
	}
	//重建后的.fp是合法JSON
	if _, err := l.FPRead(); err != nil {
		t.Fatalf("重建后的.fp应可正常读取: %v", err)
	}
}
