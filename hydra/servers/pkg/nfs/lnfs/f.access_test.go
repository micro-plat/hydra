package lnfs

import (
	"bytes"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestTouchUpdatesATime(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	l.SaveFile("a.txt", []byte("x"))
	fp, _ := l.GetFP("a.txt")
	old := fp.GetATime()
	time.Sleep(10 * time.Millisecond)

	l.Touch("a.txt")
	fp, _ = l.GetFP("a.txt")
	if !fp.ATime.After(old) {
		t.Fatal("ATime应被更新")
	}
	//Touch自身应已标记脏，无需手工markDirty
	if atomic.LoadInt32(&l.access.dirty) != 1 {
		t.Fatal("Touch应标记脏")
	}
	l.flushFP()
	fps, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := fps["a.txt"]; !ok || v.ATime.IsZero() {
		t.Fatal("ATime应已持久化到.fp")
	}
}

func TestTouchUnknownFile(t *testing.T) {
	l := newTestLocal(t)
	l.Touch("ghost.txt") //不应panic
}

func TestFlushFPNoopWhenClean(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	//真实落盘一次建立干净状态（dirty: 1→0）
	l.markDirty()
	if err := l.flushFP(); err != nil {
		t.Fatal(err)
	}
	//覆写哨兵字节，干净状态下flushFP必须是no-op
	sentinel := []byte("__sentinel_no_rewrite__")
	if err := os.WriteFile(l.fpPath, sentinel, 0666); err != nil {
		t.Fatal(err)
	}
	if err := l.flushFP(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(l.fpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Fatalf("干净状态下flushFP不应改写.fp：期望%q，实际%q", sentinel, got)
	}
}

func TestCloseFlushesDirtyATime(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	//直接注入FPS条目：SaveFile的文件事件会触发异步check，
	//其收尾清脏标志与Touch竞态（I2），使本测试非确定性地失败
	now := time.Now()
	l.FPS.Set("a.txt", &eFileFP{Path: "a.txt", Name: "a.txt", ModTime: now, Hosts: []string{"10.0.0.1:8080"}})
	l.Touch("a.txt")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	//Close应已将脏ATime落盘（t.Cleanup的二次Close经once.Do幂等）
	fps, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	v, ok := fps["a.txt"]
	if !ok {
		t.Fatal("Close后.fp应包含a.txt")
	}
	if v.ATime.IsZero() {
		t.Fatal("Close应将脏ATime落盘")
	}
}
