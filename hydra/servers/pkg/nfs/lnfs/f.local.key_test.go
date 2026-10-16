package lnfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

//pauseWatch 停用watcher触发的异步check，保证测试内check调用时序确定
//（文件创建事件会异步触发check，与手工构造的.fp状态交错会产生竞态）
func pauseWatch(l *local) {
	l.wlock.Lock()
	l.done = true
	l.wlock.Unlock()
}

//newKeyTestLocal 构建关闭watcher的测试实例
func newKeyTestLocal(t *testing.T) *local {
	t.Helper()
	l := newTestLocal(t)
	pauseWatch(l)
	return l
}

//TestFListProducesSlashKeys FList产出的文件/目录实体路径须为斜杠形式
func TestFListProducesSlashKeys(t *testing.T) {
	l := newKeyTestLocal(t)
	if err := os.MkdirAll(filepath.Join(l.path, "docs", "sub"), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.path, "docs", "a.txt"), []byte("a"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.path, "docs", "sub", "b.txt"), []byte("b"), 0666); err != nil {
		t.Fatal(err)
	}
	lst, dirs, err := l.FList(l.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(lst) != 2 || len(dirs) != 2 {
		t.Fatalf("清单数量不符 files=%d dirs=%d", len(lst), len(dirs))
	}
	for _, v := range lst {
		if strings.Contains(v.Path, `\`) {
			t.Fatalf("文件实体路径应为斜杠形式: %q", v.Path)
		}
	}
	for _, v := range dirs {
		if strings.Contains(v.Path, `\`) {
			t.Fatalf("目录实体路径应为斜杠形式: %q", v.Path)
		}
	}
}

//TestSaveFileNormalizesKey SaveFile写入的FPS键须为斜杠形式
func TestSaveFileNormalizesKey(t *testing.T) {
	l := newKeyTestLocal(t)

	//模拟getFileName的filepath.Join输出（Windows为反斜杠，Linux为斜杠）
	name := filepath.Join("docs", "a.txt")
	if _, err := l.SaveFile(name, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if !l.FPS.Has("docs/a.txt") {
		t.Fatalf("FPS应包含斜杠键 docs/a.txt, 实际: %v", l.FPS.Keys())
	}
	fp, ok := l.GetFP("docs/a.txt")
	if !ok || fp.Path != "docs/a.txt" {
		t.Fatalf("指纹Path应为斜杠形式: %+v", fp)
	}
	if _, err := os.Stat(filepath.Join(l.path, "docs", "a.txt")); err != nil {
		t.Fatalf("物理文件应写入docs/a.txt: %v", err)
	}

	//Windows上字面反斜杠输入同样归一（Linux反斜杠是合法文件名字符，不归一）
	if runtime.GOOS == "windows" {
		if _, err := l.SaveFile(`docs\b.txt`, []byte("world")); err != nil {
			t.Fatal(err)
		}
		if !l.FPS.Has("docs/b.txt") || l.FPS.Has(`docs\b.txt`) {
			t.Fatalf("反斜杠键应归一为 docs/b.txt, 实际: %v", l.FPS.Keys())
		}
		if _, err := os.Stat(filepath.Join(l.path, "docs", "b.txt")); err != nil {
			t.Fatalf("物理文件应写入docs/b.txt: %v", err)
		}
	}
}

//TestCheckMigratesLegacyBackslashKeys check将存量反斜杠键迁移为斜杠键并保留元数据
func TestCheckMigratesLegacyBackslashKeys(t *testing.T) {
	l := newKeyTestLocal(t)
	if err := os.MkdirAll(filepath.Join(l.path, "docs"), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.path, "docs", "b.txt"), []byte("legacy"), 0666); err != nil {
		t.Fatal(err)
	}
	arch := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := l.FPWrite(EFileFPLists{
		`docs\b.txt`: {Path: `docs\b.txt`, Name: "b.txt", Status: FileStatusActive, Version: 5, AArchTime: arch, Hosts: []string{"10.0.0.1:8080"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.check(); err != nil {
		t.Fatal(err)
	}

	if l.FPS.Has(`docs\b.txt`) {
		t.Fatal("旧反斜杠键应已迁移")
	}
	fp, ok := l.GetFP("docs/b.txt")
	if !ok {
		t.Fatal("迁移后应存在斜杠键 docs/b.txt")
	}
	if fp.Version != 5 || fp.Status != FileStatusActive || !fp.AArchTime.Equal(arch) {
		t.Fatalf("迁移应保留原条目元数据: %+v", fp)
	}

	//幂等：重复check不产生重复键
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	if l.FPS.Has(`docs\b.txt`) || !l.FPS.Has("docs/b.txt") {
		t.Fatal("重复check后键形态应保持稳定")
	}

	//落盘内容同样只含斜杠键
	persist, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := persist[`docs\b.txt`]; ok {
		t.Fatal("持久化内容不应包含反斜杠键")
	}
	if v, ok := persist["docs/b.txt"]; !ok || v.Version != 5 {
		t.Fatalf("持久化内容应保留斜杠键及其版本号: %+v", persist)
	}
}

//TestCheckMigrationConflictKeepsSlashEntry 冲突时丢弃反斜杠键条目，保留斜杠键条目
func TestCheckMigrationConflictKeepsSlashEntry(t *testing.T) {
	l := newKeyTestLocal(t)
	if err := os.MkdirAll(filepath.Join(l.path, "docs"), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.path, "docs", "b.txt"), []byte("conflict"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := l.FPWrite(EFileFPLists{
		`docs\b.txt`: {Path: `docs\b.txt`, Name: "b.txt", Version: 5},
		"docs/b.txt": {Path: "docs/b.txt", Name: "b.txt", Version: 9},
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.check(); err != nil {
		t.Fatal(err)
	}

	if l.FPS.Has(`docs\b.txt`) {
		t.Fatal("冲突时旧反斜杠键条目应被丢弃")
	}
	fp, ok := l.GetFP("docs/b.txt")
	if !ok {
		t.Fatal("应仅保留斜杠键条目")
	}
	if fp.Version != 9 {
		t.Fatalf("冲突时应保留斜杠键条目的版本号(9), 实际: %d", fp.Version)
	}
}

//TestInScanStillMatchesBothForms 固化inScan双形态查找行为（混版本集群兼容窗口）
func TestInScanStillMatchesBothForms(t *testing.T) {
	mp := map[string]*eFileEntity{
		filepath.FromSlash("a/b.txt"): {Path: filepath.FromSlash("a/b.txt")},
	}
	//斜杠形态查询：两平台均命中（Linux直接命中，Windows经FromSlash转换命中）
	if !inScan(mp, "a/b.txt") {
		t.Fatal("斜杠形态查询应命中")
	}
	//反斜杠形态查询：仅Windows上构成第二种形态（Linux反斜杠不是路径分隔符，无此形态）
	if runtime.GOOS == "windows" && !inScan(mp, `a\b.txt`) {
		t.Fatal("Windows上反斜杠形态查询应命中")
	}
}
