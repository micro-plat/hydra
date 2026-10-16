package lnfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

//newRestartLocal 在指定目录上构建关闭watcher的实例，模拟（重）启动进程
func newRestartLocal(t *testing.T, dir string) *local {
	t.Helper()
	l := newLocal(dir, nil, nil)
	pauseWatch(l)
	t.Cleanup(func() { l.Close() })
	return l
}

//TestCheckRestoresArchivedEntriesAfterRestart 重启后FPS为空，check须从.fp恢复归档条目并保留元数据
func TestCheckRestoresArchivedEntriesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	l1 := newRestartLocal(t, dir)
	l1.Update("10.0.0.1:8080")
	if _, err := l1.SaveFile("docs/a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := l1.Archive("docs/a.txt"); err != nil {
		t.Fatal(err)
	}
	old, ok := l1.GetFP("docs/a.txt")
	if !ok || !old.IsArchived() {
		t.Fatalf("归档后条目应为归档态: %+v", old)
	}
	//白盒注入历史Replace累计的版本号并落盘，验证重启恢复不丢失
	old.Version = 3
	if err := l1.FPWrite(l1.FPS.Items()); err != nil {
		t.Fatal(err)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	//重启：新实例FPS为空，仅有留盘的.fp
	l2 := newRestartLocal(t, dir)
	if _, ok := l2.GetFP("docs/a.txt"); ok {
		t.Fatal("重启后FPS应为空")
	}
	if err := l2.check(); err != nil {
		t.Fatal(err)
	}
	fp, ok := l2.GetFP("docs/a.txt")
	if !ok {
		t.Fatal("check后应从.fp恢复归档条目")
	}
	if !fp.IsArchived() {
		t.Fatalf("恢复的条目应为归档态: %+v", fp)
	}
	if fp.Version != 3 {
		t.Fatalf("版本号应保留: want 3 got %d", fp.Version)
	}
	if !fp.AArchTime.Equal(old.AArchTime) {
		t.Fatalf("归档时间应保留: want %v got %v", old.AArchTime, fp.AArchTime)
	}
	if _, err := os.Stat(l2.ArchPath("docs/a.txt")); err != nil {
		t.Fatalf("冷存区物理文件应仍存在: %v", err)
	}

	//落盘内容同样保留归档条目（不得被check末尾的FPWrite抹掉）
	persist, err := l2.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := persist["docs/a.txt"]; !ok || !v.IsArchived() || v.Version != 3 {
		t.Fatalf("持久化内容应包含归档条目: %+v", persist)
	}
}

//TestCheckMigratesArchivedBackslashKeys 存量反斜杠归档键迁移为斜杠键并恢复条目
func TestCheckMigratesArchivedBackslashKeys(t *testing.T) {
	l := newKeyTestLocal(t)
	arch := time.Date(2024, 6, 1, 9, 0, 0, 0, time.UTC)
	if err := l.FPWrite(EFileFPLists{
		`docs\old.txt`: {Path: `docs\old.txt`, Name: "old.txt", Status: FileStatusArchived, Version: 7, AArchTime: arch, Hosts: []string{"10.0.0.1:8080"}},
	}); err != nil {
		t.Fatal(err)
	}
	//冷存区物理文件位于ArchPath推导路径（filepath.FromSlash语义）
	dst := l.ArchPath("docs/old.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("archived"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := l.check(); err != nil {
		t.Fatal(err)
	}

	fp, ok := l.GetFP("docs/old.txt")
	if !ok {
		t.Fatal("归档条目应迁移为斜杠键并被恢复")
	}
	if !fp.IsArchived() || fp.Version != 7 || !fp.AArchTime.Equal(arch) {
		t.Fatalf("迁移恢复应保留归档元数据: %+v", fp)
	}
	if l.FPS.Has(`docs\old.txt`) {
		t.Fatal("FPS不应再持有反斜杠键")
	}

	persist, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := persist[`docs\old.txt`]; ok {
		t.Fatal("持久化内容不应包含反斜杠键")
	}
	if v, ok := persist["docs/old.txt"]; !ok || !v.IsArchived() || v.Version != 7 {
		t.Fatalf("持久化内容应保留斜杠归档条目: %+v", persist)
	}
}

//TestCheckDoesNotReviveArchivedWithoutPhysicalFile 并发删除竞态：
//check()开头的FPRead快照后，DeleteArchived/sweep已删除冷存物理文件（.fp尚未被删除侧覆盖），
//重启后check不得把这类无物理文件的归档条目复活进FPS
func TestCheckDoesNotReviveArchivedWithoutPhysicalFile(t *testing.T) {
	dir := t.TempDir()
	l1 := newRestartLocal(t, dir)
	l1.Update("10.0.0.1:8080")
	if _, err := l1.SaveFile("docs/a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := l1.Archive("docs/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	//构造竞态终态：冷存物理文件已删除而.fp仍保留归档条目
	if err := os.Remove(l1.ArchPath("docs/a.txt")); err != nil {
		t.Fatal(err)
	}

	//重启：新实例FPS为空，.fp带归档条目但物理文件已不存在
	l2 := newRestartLocal(t, dir)
	if _, ok := l2.GetFP("docs/a.txt"); ok {
		t.Fatal("重启后FPS应为空")
	}
	if err := l2.check(); err != nil {
		t.Fatal(err)
	}
	if _, ok := l2.GetFP("docs/a.txt"); ok {
		t.Fatal("冷存物理文件不存在时check不得复活归档条目")
	}
	//落盘内容亦应被末尾FPWrite自然清理，不残留僵尸归档条目
	persist, err := l2.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := persist["docs/a.txt"]; ok {
		t.Fatalf("持久化内容不应包含无物理文件的归档条目: %+v", persist)
	}
}

//TestCheckKeepsInMemoryArchivedOverPersisted 归档后未持久化窗口：内存归档条目优先于.fp旧值
func TestCheckKeepsInMemoryArchivedOverPersisted(t *testing.T) {
	l := newKeyTestLocal(t)
	older := time.Date(2024, 6, 1, 9, 0, 0, 0, time.UTC)
	newer := time.Date(2024, 6, 2, 9, 0, 0, 0, time.UTC)
	//.fp记录上一轮持久化的旧版本条目
	if err := l.FPWrite(EFileFPLists{
		"docs/a.txt": {Path: "docs/a.txt", Name: "a.txt", Status: FileStatusArchived, Version: 5, AArchTime: older},
	}); err != nil {
		t.Fatal(err)
	}
	//冷存区物理文件存在（归档动作已完成）
	dst := l.ArchPath("docs/a.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("x"), 0666); err != nil {
		t.Fatal(err)
	}
	//白盒：内存FPS持有更新的归档条目（archiveTo后、FPWrite前）
	l.FPS.Set("docs/a.txt", &eFileFP{Path: "docs/a.txt", Name: "a.txt", Status: FileStatusArchived, Version: 9, AArchTime: newer})

	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	fp, ok := l.GetFP("docs/a.txt")
	if !ok || !fp.IsArchived() {
		t.Fatalf("归档条目应保留: %+v", fp)
	}
	if fp.Version != 9 || !fp.AArchTime.Equal(newer) {
		t.Fatalf("内存归档条目应优先于.fp旧值: %+v", fp)
	}
}
