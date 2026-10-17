package lnfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

//buildOrphanArchive 直接在冷存区摆放物理文件（不经归档流程），
//模拟.fp元数据整体丢失（非原子写截断/误清空）后仅剩物理冷存文件的事故现场
func buildOrphanArchive(t *testing.T, l *local, name, content string) {
	t.Helper()
	dst := l.ArchPath(name)
	if err := os.MkdirAll(filepath.Dir(dst), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(content), 0666); err != nil {
		t.Fatal(err)
	}
}

//waitAdopted 轮询等待收养生效：显式check与watcher触发的异步check任一完成即可
//（显式check可能被CAS跳过空转返回，不能假设单次调用后状态就绪）
func waitAdopted(t *testing.T, l *local, names ...string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := l.check(); err != nil {
			t.Fatal(err)
		}
		ok := true
		for _, name := range names {
			if fp, exist := l.GetFP(name); !exist || !fp.IsArchived() {
				ok = false
				break
			}
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("冷存孤儿未被收养: %v", names)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

//TestCheckAdoptsOrphanArchiveFiles 冷存收养：.archive物理存在但FPS/.fp无条目 → check()收养为归档条目并持久化
func TestCheckAdoptsOrphanArchiveFiles(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	buildOrphanArchive(t, l, "20260610/a.vue", "aaa")
	buildOrphanArchive(t, l, "20260610/b.vue", "bbbb")

	waitAdopted(t, l, "20260610/a.vue", "20260610/b.vue")
	for _, name := range []string{"20260610/a.vue", "20260610/b.vue"} {
		fp, ok := l.GetFP(name)
		if !ok || !fp.IsArchived() {
			t.Fatalf("孤儿冷存文件未被收养为归档条目: %s -> %+v", name, fp)
		}
		if fp.Name != filepath.Base(name) {
			t.Fatalf("收养条目Name应为文件名: %s", fp.Name)
		}
		if fp.Size != int64(len("aaa")) && fp.Size != int64(len("bbbb")) {
			t.Fatalf("收养条目Size应取自物理文件: %d", fp.Size)
		}
		if fp.GetATime().IsZero() || fp.AArchTime.IsZero() {
			t.Fatalf("收养条目ATime/AArchTime应按ModTime兜底: %+v", fp)
		}
		if len(fp.Hosts) == 0 {
			t.Fatal("收养条目Hosts应包含本机地址")
		}
	}
	//收养结果须落盘（轮询至.fp可见，覆盖Set与FPWrite之间的窗口）
	persisted, err := l.FPRead()
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) != 2 {
		t.Fatalf("收养条目应已写入.fp: %d", len(persisted))
	}
}

//TestCheckAdoptIdempotent 收养幂等：已有条目不重建，重复check条目数稳定
func TestCheckAdoptIdempotent(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	buildOrphanArchive(t, l, "x/a.txt", "x")
	waitAdopted(t, l, "x/a.txt")
	before := len(l.GetFPs())
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	after := len(l.GetFPs())
	if before != 1 || after != 1 {
		t.Fatalf("收养应幂等: before=%d after=%d", before, after)
	}
}

//TestCheckAdoptSkipsExistingEntry 收养只填缺失键：工作区active条目与冷存孤儿并存时互不干扰
func TestCheckAdoptSkipsExistingEntry(t *testing.T) {
	l := newTestLocal(t)
	l.Update("10.0.0.1:8080")
	if _, err := l.SaveFile("wk.txt", []byte("live")); err != nil {
		t.Fatal(err)
	}
	buildOrphanArchive(t, l, "orphan/x.txt", "cold")
	waitAdopted(t, l, "orphan/x.txt")
	fp, ok := l.GetFP("wk.txt")
	if !ok || fp.IsArchived() {
		t.Fatalf("工作区条目不应被收养影响: %+v", fp)
	}
}

//TestAdoptEndToEndRestore 事故全景端到端：.fp丢失+冷存物理在 → check收养 → RestoreIfArchived透明恢复
func TestAdoptEndToEndRestore(t *testing.T) {
	m := newRestoreModule(t)
	m.Local.Update("10.0.0.1:8080")
	buildOrphanArchive(t, m.Local, "20260610/4138983173.vue", "vue content")

	waitAdopted(t, m.Local, "20260610/4138983173.vue")
	if !m.RestoreIfArchived("20260610/4138983173.vue") {
		t.Fatal("收养后应可透明恢复")
	}
	buff, err := m.Local.FRead("20260610/4138983173.vue")
	if err != nil {
		t.Fatalf("恢复后应可读取: %v", err)
	}
	if string(buff) != "vue content" {
		t.Fatalf("内容不符: %s", buff)
	}
}
