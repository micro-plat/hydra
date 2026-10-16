package lnfs

import (
	"testing"
	"time"
)

//diskUsageFn注入点在f.evict.go（生产代码引用，不能只放测试文件——否则依赖方非测试构建失败）

func TestSweepOnceArchive(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("a.txt", []byte("x"))
	//最后访问=1小时前（SaveFile后ATime为零值会以ModTime兜底为当前时刻，须回拨），TTL=30分钟 → 归档
	if fx, ok := m.Local.FPS.Get("a.txt"); ok {
		fx.(*eFileFP).ATime = time.Now().Add(-time.Hour)
	}
	if err := m.sweepOnce(time.Now(), 30*time.Minute, 24*time.Hour, 100, 50); err != nil {
		t.Fatal(err)
	}
	if fp, _ := m.Local.GetFP("a.txt"); !fp.IsArchived() {
		t.Fatal("应被归档")
	}
}

func TestSweepOnceDeleteByWatermark(t *testing.T) {
	defer func() { diskUsageFn = defaultDiskUsage }()

	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("old.txt", []byte("x"))
	m.Local.SaveFile("new.txt", []byte("x"))
	//old: 归档且超T2；new: 归档但未超T2
	m.Local.Archive("old.txt")
	m.Local.Archive("new.txt")
	if fx, ok := m.Local.FPS.Get("old.txt"); ok {
		fx.(*eFileFP).AArchTime = time.Now().AddDate(0, 0, -100)
	}

	//水位降到60时停止 → 注入水位递减
	seq := []int{90, 60}
	diskUsageFn = func(path string) (int, error) {
		v := seq[0]
		if len(seq) > 1 {
			seq = seq[1:]
		}
		return v, nil
	}
	if err := m.sweepOnce(time.Now(), time.Hour, 24*time.Hour, 85, 70); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Local.GetFP("old.txt"); ok {
		t.Fatal("超过T2且高水位 → 应删除old.txt")
	}
	if _, ok := m.Local.GetFP("new.txt"); !ok {
		t.Fatal("未超T2 → 不应删除new.txt")
	}
}

func TestSweepOnceNoDeleteWithoutPressure(t *testing.T) {
	diskUsageFn = func(path string) (int, error) { return 50, nil } //低水位
	defer func() { diskUsageFn = defaultDiskUsage }()

	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("old.txt", []byte("x"))
	m.Local.Archive("old.txt")
	fx, _ := m.Local.GetFP("old.txt")
	fx.AArchTime = time.Now().AddDate(0, 0, -200)
	if err := m.sweepOnce(time.Now(), time.Hour, 24*time.Hour, 85, 70); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Local.GetFP("old.txt"); !ok {
		t.Fatal("磁盘无压力 → 不应删除")
	}
}

func TestSweepOnceSkipsTmpFiles(t *testing.T) {
	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	m.Local.SaveFile("tmp/thumbnail/a.txt", []byte("x"))
	//回拨访问时间确保超T1，验证tmp/豁免才是阻止归档的原因
	if fx, ok := m.Local.FPS.Get("tmp/thumbnail/a.txt"); ok {
		fx.(*eFileFP).ATime = time.Now().Add(-time.Hour)
	}
	//超T1 → 也不应归档（临时产物不参与淘汰）
	if err := m.sweepOnce(time.Now(), time.Minute, 24*time.Hour, 100, 50); err != nil {
		t.Fatal(err)
	}
	if fp, _ := m.Local.GetFP("tmp/thumbnail/a.txt"); fp.IsArchived() {
		t.Fatal("tmp/下文件不应被归档")
	}
}
