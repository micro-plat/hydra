package store

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//newTieredFixture 双本地目录模拟冷热两层（Tiered 语义本地即可全覆盖）
func newTieredFixture(t *testing.T) (*Tiered, *Local, *Local) {
	t.Helper()
	hot, err := NewLocal(filepath.Join(t.TempDir(), "hot"))
	if err != nil {
		t.Fatal(err)
	}
	cold, err := NewLocal(filepath.Join(t.TempDir(), "cold"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewTiered(hot.Root(), cold)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, hot, cold
}

func mustPut(t *testing.T, st Primitives, key string, content string) {
	t.Helper()
	if err := st.Put(key, strings.NewReader(content), int64(len(content))); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func mustRead(t *testing.T, st Primitives, key string) string {
	t.Helper()
	r, err := st.Get(key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer r.Close()
	buff, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return string(buff)
}

func atPhysical(t *testing.T, l *Local, key string) bool {
	t.Helper()
	_, ok, err := l.Stat(key)
	return err == nil && ok
}

//TestTieredRouting 键前缀路由：工作区键落热层，.archive/.recycle 键落冷层
func TestTieredRouting(t *testing.T) {
	st, hot, cold := newTieredFixture(t)

	mustPut(t, st, "sct/a.txt", "hot-data")
	mustPut(t, st, ".archive/s/sct/b.txt", "cold-data")
	mustPut(t, st, ".recycle/s/sct/c.txt", "cold-data-2")

	if !atPhysical(t, hot, "sct/a.txt") || atPhysical(t, cold, "sct/a.txt") {
		t.Fatal("工作区键应仅在热层")
	}
	if !atPhysical(t, cold, ".archive/s/sct/b.txt") || atPhysical(t, hot, ".archive/s/sct/b.txt") {
		t.Fatal(".archive 键应仅在冷层")
	}
	if !atPhysical(t, cold, ".recycle/s/sct/c.txt") || atPhysical(t, hot, ".recycle/s/sct/c.txt") {
		t.Fatal(".recycle 键应仅在冷层")
	}

	//Get/Stat/Delete 同规路由
	if got := mustRead(t, st, "sct/a.txt"); got != "hot-data" {
		t.Fatalf("get hot: %q", got)
	}
	if got := mustRead(t, st, ".archive/s/sct/b.txt"); got != "cold-data" {
		t.Fatalf("get cold: %q", got)
	}
	if _, ok, err := st.Stat(".recycle/s/sct/c.txt"); err != nil || !ok {
		t.Fatalf("stat cold: ok=%v err=%v", ok, err)
	}
	if err := st.Delete(".archive/s/sct/b.txt"); err != nil {
		t.Fatalf("delete cold: %v", err)
	}
	if atPhysical(t, cold, ".archive/s/sct/b.txt") {
		t.Fatal("delete 应作用于冷层")
	}
}

//TestTieredCrossTierMove 跨层搬运（T1 归档热→冷 / 恢复冷→热）：内容完整 + 源清理
func TestTieredCrossTierMove(t *testing.T) {
	st, hot, cold := newTieredFixture(t)

	//热→冷（T1）
	mustPut(t, st, "sct/doc.txt", "tiered-content")
	if err := st.Move("sct/doc.txt", ".archive/s/sct/doc.txt"); err != nil {
		t.Fatalf("hot→cold: %v", err)
	}
	if atPhysical(t, hot, "sct/doc.txt") || !atPhysical(t, cold, ".archive/s/sct/doc.txt") {
		t.Fatal("T1 后热层应无副本、冷层应有")
	}
	if got := mustRead(t, st, ".archive/s/sct/doc.txt"); got != "tiered-content" {
		t.Fatalf("cold content: %q", got)
	}

	//冷→热（透明恢复）
	if err := st.Move(".archive/s/sct/doc.txt", "sct/doc.txt"); err != nil {
		t.Fatalf("cold→hot: %v", err)
	}
	if atPhysical(t, cold, ".archive/s/sct/doc.txt") || !atPhysical(t, hot, "sct/doc.txt") {
		t.Fatal("恢复后冷层应无副本、热层应有")
	}
	if got := mustRead(t, st, "sct/doc.txt"); got != "tiered-content" {
		t.Fatalf("restored content: %q", got)
	}
}

//TestTieredSameTierMove 同层委派：热=同盘 rename、冷=冷层内移动
func TestTieredSameTierMove(t *testing.T) {
	st, hot, cold := newTieredFixture(t)

	mustPut(t, st, "sct/x.txt", "same-hot")
	if err := st.Move("sct/x.txt", "sct/y.txt"); err != nil {
		t.Fatalf("hot move: %v", err)
	}
	if atPhysical(t, hot, "sct/x.txt") || !atPhysical(t, hot, "sct/y.txt") {
		t.Fatal("热层内移动应完成")
	}

	mustPut(t, st, ".archive/s/sct/z.txt", "same-cold")
	if err := st.Move(".archive/s/sct/z.txt", ".recycle/s/sct/z.txt"); err != nil {
		t.Fatalf("cold move: %v", err)
	}
	if atPhysical(t, cold, ".archive/s/sct/z.txt") || !atPhysical(t, cold, ".recycle/s/sct/z.txt") {
		t.Fatal("冷层内移动应完成")
	}
}

//TestTieredMoveIdempotent 幂等语义：源失+目标在=nil；源目标俱失=ErrNotExist
func TestTieredMoveIdempotent(t *testing.T) {
	st, _, _ := newTieredFixture(t)

	mustPut(t, st, "sct/gone.txt", "g")
	//预置完成态：目标已在冷层、源已删
	if err := st.Move("sct/gone.txt", ".archive/s/sct/gone.txt"); err != nil {
		t.Fatal(err)
	}
	if err := st.Move("sct/gone.txt", ".archive/s/sct/gone.txt"); err != nil {
		t.Fatalf("重复跨层 Move 应幂等成功: %v", err)
	}
	//反向重放同理
	if err := st.Move(".archive/s/sct/gone.txt", "sct/gone.txt"); err != nil {
		t.Fatal(err)
	}
	if err := st.Move(".archive/s/sct/gone.txt", "sct/gone.txt"); err != nil {
		t.Fatalf("重复恢复 Move 应幂等成功: %v", err)
	}

	//源目标俱失
	if err := st.Move("sct/none.txt", ".archive/s/sct/none.txt"); !os.IsNotExist(err) {
		t.Fatalf("俱失应返回 ErrNotExist: %v", err)
	}
}

//TestTieredListUnion 冷热并集枚举；前缀精确落冷区时热层为空集，反之亦然
func TestTieredListUnion(t *testing.T) {
	st, _, _ := newTieredFixture(t)

	mustPut(t, st, "sct/1.txt", "a")
	mustPut(t, st, "ver/r/v1_f.txt", "b")
	mustPut(t, st, ".archive/s/sct/2.txt", "c")
	mustPut(t, st, ".recycle/s/sct/3.txt", "d")

	all, err := st.List("")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, o := range all {
		seen[o.Path] = true
	}
	for _, k := range []string{"sct/1.txt", "ver/r/v1_f.txt", ".archive/s/sct/2.txt", ".recycle/s/sct/3.txt"} {
		if !seen[k] {
			t.Fatalf("List 并集缺 %s: %v", k, seen)
		}
	}

	arch, err := st.List(".archive/")
	if err != nil || len(arch) != 1 || arch[0].Path != ".archive/s/sct/2.txt" {
		t.Fatalf("cold prefix: %+v err=%v", arch, err)
	}
	scts, err := st.List("sct/")
	if err != nil || len(scts) != 1 || scts[0].Path != "sct/1.txt" {
		t.Fatalf("hot prefix: %+v err=%v", scts, err)
	}
}

//TestTieredLocalRoot 本地能力面：Local=true、LocalRoot=热层根
func TestTieredLocalRoot(t *testing.T) {
	st, hot, _ := newTieredFixture(t)
	if !st.Local() {
		t.Fatal("Tiered 应含本地层")
	}
	root, ok := st.LocalRoot()
	if !ok || root != hot.Root() {
		t.Fatalf("LocalRoot: %s ok=%v", root, ok)
	}
	if hr := st.HotRoot(); hr != hot.Root() {
		t.Fatalf("HotRoot: %s", hr)
	}
}

//TestTieredContentIntegrity 大对象跨层搬运逐字节一致（多段内容）
func TestTieredContentIntegrity(t *testing.T) {
	st, _, _ := newTieredFixture(t)
	var sb bytes.Buffer
	for i := 0; i < 10000; i++ {
		sb.WriteString("0123456789abcdef")
	}
	want := sb.String()
	mustPut(t, st, "sct/big.bin", want)
	if err := st.Move("sct/big.bin", ".archive/s/sct/big.bin"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, st, ".archive/s/sct/big.bin"); got != want {
		t.Fatalf("跨层内容不一致: %d vs %d 字节", len(got), len(want))
	}
}
