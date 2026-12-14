package mnfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	nfsconf "github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/store"
)

//newHybridModule 冷热分层模块（双本地目录模拟冷热层——Tiered 前缀路由语义与云冷层一致）
func newHybridModule(t *testing.T) (*Module, *store.Local, *store.Local) {
	t.Helper()
	hot, err := store.NewLocal(filepath.Join(t.TempDir(), "hot"))
	if err != nil {
		t.Fatal(err)
	}
	cold, err := store.NewLocal(filepath.Join(t.TempDir(), "cold"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.NewTiered(hot.Root(), cold)
	if err != nil {
		t.Fatal(err)
	}
	//Local 仅占位（分层后端经 NewModuleWithStore 注入，不走 newStore）
	c := nfsconf.New(t.TempDir())
	c.ArchiveAfter, c.ArchiveAfterVer = 1, 1
	c.RecycleAfter, c.RecycleAfterVer = 1, 1
	c.PurgeAfter = 1
	m, err := NewModuleWithStore(c, st)
	if err != nil {
		t.Fatalf("module: %v", err)
	}
	if err := m.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	return m, hot, cold
}

//atLayer 指定层上物理键是否存在
func atLayer(t *testing.T, l *store.Local, key string) bool {
	t.Helper()
	_, ok, err := l.Stat(key)
	return err == nil && ok
}

//TestHybridLifecycle 冷热分层全生命周期：
//上传仅热层 → T1 跨层归档（热层真释盘）→ 读归档透明恢复 → 删除回收落冷层 → T3 冷层清除
func TestHybridLifecycle(t *testing.T) {
	m, hot, cold := newHybridModule(t)
	past := meta.Now() - 2*3600

	//nfs.db 落热层（metaDBPath 经 LocalRoot seam；.history 同理）
	if _, err := os.Stat(filepath.Join(hot.Root(), "nfs.db")); err != nil {
		t.Fatalf("nfs.db 应落热层: %v", err)
	}

	//上传：物理仅在工作区（热层）
	if _, err := m.UploadSct("sct/h.txt", []byte("hybrid"), "u1"); err != nil {
		t.Fatal(err)
	}
	akey := archiveKey(meta.ModeSct, "sct/h.txt")
	rkey := recycleKey(meta.ModeSct, "sct/h.txt")
	if !atLayer(t, hot, "sct/h.txt") || atLayer(t, cold, "sct/h.txt") {
		t.Fatal("上传后物理应仅在热层")
	}

	//T1：超时未访问 → 跨层归档（热层真释盘，磁盘水位泄压由此生效）
	m.ageRow(t, "sct/h.txt", past)
	m.sweepArchive()
	row, ok, _ := m.mt.GetFile("sct/h.txt")
	if !ok || row.Status != meta.StatusArchived {
		t.Fatalf("t1: %+v", row)
	}
	if !atLayer(t, cold, akey) || atLayer(t, hot, "sct/h.txt") || atLayer(t, hot, akey) {
		t.Fatal("T1 后物理应仅在冷层归档区（热层无任何副本）")
	}

	//读归档=透明恢复（冷→热拉回）
	buff, _, err := m.Get("sct/h.txt")
	if err != nil || string(buff) != "hybrid" {
		t.Fatalf("get archived: %q %v", buff, err)
	}
	if row, _, _ = m.mt.GetFile("sct/h.txt"); row.Status != meta.StatusActive {
		t.Fatalf("restore status: %+v", row)
	}
	if !atLayer(t, hot, "sct/h.txt") || atLayer(t, cold, akey) {
		t.Fatal("恢复后物理应仅在工作区热层")
	}

	//业务删除：回收副本落冷层
	if _, err := m.Delete("sct/h.txt", "u1"); err != nil {
		t.Fatal(err)
	}
	if row, _, _ = m.mt.GetFile("sct/h.txt"); row.Status != meta.StatusRecycled {
		t.Fatalf("delete: %+v", row)
	}
	if !atLayer(t, cold, rkey) || atLayer(t, hot, "sct/h.txt") {
		t.Fatal("删除后回收副本应仅在冷层")
	}

	//T3：回收期满 → 冷层物理清除 + 删行 + 墓碑
	m.stageRow(t, "sct/h.txt", past)
	m.sweepPurge()
	if _, ok, _ := m.mt.GetFile("sct/h.txt"); ok {
		t.Fatal("t3 行应删除")
	}
	if _, ok, _ := m.mt.GetTomb("sct/h.txt"); !ok {
		t.Fatal("t3 墓碑应存在")
	}
	if atLayer(t, cold, rkey) {
		t.Fatal("t3 后冷层回收副本应清除")
	}
}

//TestHybridRebuildAdoptColdOrphan 冷层孤儿物理（DB 丢失场景）→ 对账收养 + 透明恢复回热层
func TestHybridRebuildAdoptColdOrphan(t *testing.T) {
	m, hot, cold := newHybridModule(t)

	//直接向冷层放归档区孤儿（模拟 nfs.db 丢失后冷层仍有归档物理）
	akey := archiveKey(meta.ModeSct, "sct/orphan.txt")
	if err := cold.Put(akey, strings.NewReader("orphan"), 6); err != nil {
		t.Fatal(err)
	}
	if _, err := m.mt.Rebuild(m.st, nil, nil); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	row, ok, _ := m.mt.GetFile("sct/orphan.txt")
	if !ok || row.Status != meta.StatusArchived {
		t.Fatalf("孤儿应收养为归档行: %+v", row)
	}

	//读归档行 → 冷→热透明恢复
	buff, _, err := m.Get("sct/orphan.txt")
	if err != nil || string(buff) != "orphan" {
		t.Fatalf("get orphan: %q %v", buff, err)
	}
	if !atLayer(t, hot, "sct/orphan.txt") || atLayer(t, cold, akey) {
		t.Fatal("恢复后物理应回热层")
	}
}

//TestHybridDirOps 目录面：CreateDir 落热层 + GetDirList 热层补扫可见
func TestHybridDirOps(t *testing.T) {
	m, hot, _ := newHybridModule(t)
	//GetDirList 零行时提前返回空（既有行为）——先上传一个文件使行非空
	if _, err := m.UploadSct("sct/anchor.txt", []byte("a"), "u1"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateDir("docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hot.Root(), "docs")); err != nil {
		t.Fatalf("目录应创建在热层: %v", err)
	}
	found := false
	for _, d := range m.GetDirList("", 3) {
		if d.Path == "docs" {
			found = true
		}
	}
	if !found {
		t.Fatal("GetDirList 应经热层补扫看到空目录 docs")
	}
}
