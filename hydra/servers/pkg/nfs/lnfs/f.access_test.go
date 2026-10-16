package lnfs

import (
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

	//去抖落盘：标记脏后强制flush可见
	l.markDirty()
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
