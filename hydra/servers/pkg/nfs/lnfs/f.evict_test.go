package lnfs

import (
	"errors"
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

func TestSweepOnceLowWatermarkBreakKeepsNewerCandidates(t *testing.T) {
	defer func() { diskUsageFn = defaultDiskUsage }()

	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	//三个候选均超T2，ATime互不相同（old1最旧）：删到低水位即止，不应清空全部候选
	for i, name := range []string{"old1.txt", "old2.txt", "old3.txt"} {
		m.Local.SaveFile(name, []byte("x"))
		m.Local.Archive(name)
		if fx, ok := m.Local.FPS.Get(name); ok {
			fx.(*eFileFP).AArchTime = time.Now().AddDate(0, 0, -100)
			fx.(*eFileFP).ATime = time.Now().Add(-time.Duration(3-i) * 100 * time.Hour)
		}
	}

	//首次90≥高水位85开始淘汰；删除old1后复查60≤低水位70 → 中止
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
	if _, ok := m.Local.GetFP("old1.txt"); ok {
		t.Fatal("最旧候选应被删除")
	}
	for _, name := range []string{"old2.txt", "old3.txt"} {
		if _, ok := m.Local.GetFP(name); !ok {
			t.Fatalf("到达低水位后应停止删除，%s不应被删除", name)
		}
	}
}

func TestSweepOnceStopsDeletingOnUsageError(t *testing.T) {
	defer func() { diskUsageFn = defaultDiskUsage }()

	m := newTestModule(t)
	m.Local.Update("10.0.0.1:8080")
	//两个候选均超T2，c1更旧（先删）
	for i, name := range []string{"c1.txt", "c2.txt"} {
		m.Local.SaveFile(name, []byte("x"))
		m.Local.Archive(name)
		if fx, ok := m.Local.FPS.Get(name); ok {
			fx.(*eFileFP).AArchTime = time.Now().AddDate(0, 0, -100)
			fx.(*eFileFP).ATime = time.Now().Add(-time.Duration(2-i) * 100 * time.Hour)
		}
	}

	//首次查询(90,nil)触发淘汰；删除c1后复查出错 → 本轮应保守中止，不能fail-open删光
	calls := 0
	diskUsageFn = func(path string) (int, error) {
		calls++
		if calls == 1 {
			return 90, nil
		}
		return 0, errors.New("inject usage error")
	}
	if err := m.sweepOnce(time.Now(), time.Hour, 24*time.Hour, 85, 70); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Local.GetFP("c1.txt"); ok {
		t.Fatal("最旧候选应已删除")
	}
	if _, ok := m.Local.GetFP("c2.txt"); !ok {
		t.Fatal("中途查询失败应中止本轮淘汰，c2应保留")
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
