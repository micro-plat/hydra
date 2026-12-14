package meta

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/store"
)

func openTestMeta(t *testing.T) *Meta {
	t.Helper()
	dir := t.TempDir()
	mt, err := Open(filepath.Join(dir, "nfs.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { mt.Close() })
	return mt
}

func TestFileCRUD(t *testing.T) {
	mt := openTestMeta(t)
	row := &FileRow{
		Path: "a/b.txt", Mode: ModeSct, OrigName: "b.txt", Ext: "txt",
		Size: 3, MD5: "x", Status: StatusActive, ATime: Now(),
	}
	if err := mt.WithTx(func(tx *sql.Tx) error { return InsertFile(tx, row) }); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, ok, err := mt.GetFile("a/b.txt")
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	if got.OrigName != "b.txt" || got.Status != StatusActive {
		t.Fatalf("row mismatch: %+v", got)
	}

	//重复路径插入必须失败（UNIQUE path）
	if err := mt.WithTx(func(tx *sql.Tx) error { return InsertFile(tx, row) }); err == nil {
		t.Fatalf("duplicate path insert should fail")
	}

	//状态迁移 + content_ver 递增
	if err := mt.WithTx(func(tx *sql.Tx) error {
		if _, err := UpdateStatus(tx, "a/b.txt", StatusActive, StatusArchived); err != nil {
			return err
		}
		return IncContentVer(tx, "a/b.txt")
	}); err != nil {
		t.Fatalf("tx: %v", err)
	}
	got, _, _ = mt.GetFile("a/b.txt")
	if got.Status != StatusArchived || got.ContentVer != 1 {
		t.Fatalf("status/ver mismatch: %+v", got)
	}

	//条件迁移：from 不符（已被并发方迁走）必须 changed=false 且无副作用
	if err := mt.WithTx(func(tx *sql.Tx) error {
		changed, err := UpdateStatus(tx, "a/b.txt", StatusActive, StatusRecycled)
		if err != nil {
			return err
		}
		if changed {
			t.Fatalf("stale from-status should not change")
		}
		return nil
	}); err != nil {
		t.Fatalf("cond-tx: %v", err)
	}
	got, _, _ = mt.GetFile("a/b.txt")
	if got.Status != StatusArchived {
		t.Fatalf("status must stay archived: %+v", got)
	}

	if err := mt.WithTx(func(tx *sql.Tx) error {
		_, err := DeleteFile(tx, "a/b.txt")
		return err
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, _ := mt.GetFile("a/b.txt"); ok {
		t.Fatalf("should be deleted")
	}
}

func TestCandidatesTimeWindows(t *testing.T) {
	mt := openTestMeta(t)
	old := Now() - 10*3600
	fresh := Now()
	rows := []*FileRow{
		{Path: "old.txt", Mode: ModeSct, Status: StatusActive, ATime: old, Size: 1},
		{Path: "fresh.txt", Mode: ModeSct, Status: StatusActive, ATime: fresh, Size: 1},
		{Path: "arc-old.txt", Mode: ModeSct, Status: StatusArchived, StageTime: old, ATime: old, Size: 1},
		{Path: "arc-new.txt", Mode: ModeSct, Status: StatusArchived, StageTime: fresh, ATime: old, Size: 1},
		{Path: "rec-old.txt", Mode: ModeSct, Status: StatusRecycled, StageTime: old, ATime: old, Size: 1},
		//模式二结构性豁免（D16）：候选查询不产出
		{Path: "ref/r1/f-1_n.txt", Mode: ModeRef, Status: StatusActive, ATime: old, RefID: "r1", FileID: "f-1", Size: 1},
	}
	for _, r := range rows {
		if err := mt.WithTx(func(tx *sql.Tx) error { return InsertFile(tx, r) }); err != nil {
			t.Fatalf("insert %s: %v", r.Path, err)
		}
	}

	//T1：超时未访问的活跃（mode 0）
	arc, err := mt.ArchiveCandidates(5*3600, 5*3600, 10)
	if err != nil {
		t.Fatalf("archive cand: %v", err)
	}
	if len(arc) != 1 || arc[0].Path != "old.txt" {
		t.Fatalf("archive candidates = %+v", arc)
	}

	//T2：归档期满
	rec, err := mt.RecycleCandidates(5*3600, 5*3600, 10)
	if err != nil {
		t.Fatalf("recycle cand: %v", err)
	}
	if len(rec) != 1 || rec[0].Path != "arc-old.txt" {
		t.Fatalf("recycle candidates = %+v", rec)
	}

	//T3：回收期满
	pg, err := mt.PurgeCandidates(5*3600, 10)
	if err != nil {
		t.Fatalf("purge cand: %v", err)
	}
	if len(pg) != 1 || pg[0].Path != "rec-old.txt" {
		t.Fatalf("purge candidates = %+v", pg)
	}

	//水位候选：模式二豁免（返回最老在前，fresh 亦为 mode0 活跃在列）
	old2, err := mt.OldestActive(10)
	if err != nil || len(old2) != 2 || old2[0].Path != "old.txt" {
		t.Fatalf("oldest active (D16 exempt) = %+v err=%v", old2, err)
	}
}

func TestSyncLogWatermark(t *testing.T) {
	mt := openTestMeta(t)
	for i, p := range []string{"a.txt", "b.txt", "a.txt"} {
		kind := []string{"put", "delete", "put"}[i]
		if err := mt.WithTx(func(tx *sql.Tx) error { return AppendSync(tx, p, kind) }); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	max, err := mt.MaxSyncID()
	if err != nil || max != 3 {
		t.Fatalf("max = %d err=%v", max, err)
	}
	pID, _ := mt.MaxSyncIDForPath("a.txt")
	if pID != 3 {
		t.Fatalf("path watermark = %d", pID)
	}
	rows, err := mt.SyncSince(0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("since0 = %+v err=%v", rows, err)
	}
	rows, _ = mt.SyncSince(2, 10)
	if len(rows) != 1 || rows[0].Path != "a.txt" {
		t.Fatalf("since2 = %+v", rows)
	}
	//对端 ack：取最小值
	if err := mt.UpsertPeer("p1", 2); err != nil {
		t.Fatalf("peer: %v", err)
	}
	if err := mt.UpsertPeer("p2", 3); err != nil {
		t.Fatalf("peer: %v", err)
	}
	minAck, has, err := mt.MinPeerAck()
	if err != nil || !has || minAck != 2 {
		t.Fatalf("minAck = %d has=%v err=%v", minAck, has, err)
	}
	//裁剪
	n, err := mt.TrimSync(2)
	if err != nil || n != 2 {
		t.Fatalf("trim n=%d err=%v", n, err)
	}
	if rows, _ = mt.SyncSince(0, 10); len(rows) != 1 {
		t.Fatalf("after trim rows=%d", len(rows))
	}
}

func TestTombstones(t *testing.T) {
	mt := openTestMeta(t)
	now := Now()
	if err := mt.WithTx(func(tx *sql.Tx) error {
		return UpsertTomb(tx, &TombRow{Path: "x.txt", Mode: ModeSct, TombTime: now, ContentVer: 2, PurgeAfter: now - 1})
	}); err != nil {
		t.Fatalf("tomb: %v", err)
	}
	if err := mt.WithTx(func(tx *sql.Tx) error {
		return UpsertTomb(tx, &TombRow{Path: "y.txt", Mode: ModeSct, TombTime: now, ContentVer: 1, PurgeAfter: now + 3600})
	}); err != nil {
		t.Fatalf("tomb: %v", err)
	}
	due, err := mt.TombsDueGC(now)
	if err != nil || len(due) != 1 || due[0].Path != "x.txt" {
		t.Fatalf("due = %+v err=%v", due, err)
	}
	//UpsertTomb 覆盖语义
	if err := mt.WithTx(func(tx *sql.Tx) error {
		return UpsertTomb(tx, &TombRow{Path: "x.txt", Mode: ModeSct, TombTime: now, ContentVer: 2, PurgeAfter: now + 7200})
	}); err != nil {
		t.Fatalf("tomb upsert: %v", err)
	}
	if due, _ = mt.TombsDueGC(now); len(due) != 0 {
		t.Fatalf("after upsert due=%d", len(due))
	}
}

func TestVerIDAndZonePaths(t *testing.T) {
	if !ValidVerID("v20261025120000123abcd") {
		t.Fatalf("valid ver id rejected")
	}
	for _, bad := range []string{"", "x20261025120000123abcd", "v20261025120000123ABC", "v2026102512000012abcd"} {
		if ValidVerID(bad) {
			t.Fatalf("invalid ver id accepted: %q", bad)
		}
	}
	cases := []struct {
		zone    int //ParsePhysical 返回状态位（Status*），非前缀字符串
		mode    int
		logical string
		key     string
	}{
		{StatusArchived, ModeVer, "ver/r1/v20261025120000123abcd_x.txt", ".archive/v/ver/r1/v20261025120000123abcd_x.txt"},
		{StatusArchived, ModeRef, "ref/r1/0a0b0c0d-0004-4000-8000-0a0b0c0d0e0f_x.txt", ".archive/r/ref/r1/0a0b0c0d-0004-4000-8000-0a0b0c0d0e0f_x.txt"},
		{StatusRecycled, ModeSct, "a/b.txt", ".recycle/s/a/b.txt"},
	}
	for _, c := range cases {
		if key := ZonePath(map[int]string{StatusArchived: ".archive", StatusRecycled: ".recycle"}[c.zone], c.mode, c.logical); key != c.key {
			t.Fatalf("zonepath: %s != %s", key, c.key)
		}
		z, m, l := ParsePhysical(c.key)
		if z != c.zone || m != c.mode || l != c.logical {
			t.Fatalf("roundtrip %v: got %v %v %v", c, z, m, l)
		}
	}
	//工作区键原样返回 active
	zw, mw, lw := ParsePhysical("a/b.txt")
	if zw != StatusActive || mw != ModeSct || lw != "a/b.txt" {
		t.Fatalf("work key parse: %v %v %v", zw, mw, lw)
	}
	//旧格式（无字母段）按 mode 0 解析
	z, m, l := ParsePhysical(".archive/a/b.txt")
	if z != StatusArchived || m != ModeSct || l != "a/b.txt" {
		t.Fatalf("legacy parse: %v %v %v", z, m, l)
	}
	//Classify 三模式
	mode, ref, ver, fid, name := Classify("ver/r1/v20261025120000123abcd_x.txt")
	if mode != ModeVer || ref != "r1" || !ValidVerID(ver) || fid != "" || name != "x.txt" {
		t.Fatalf("classify ver: %v %v %v %v %v", mode, ref, ver, fid, name)
	}
	mode, ref, ver, fid, name = Classify("ref/r1/0a0b0c0d-0004-4000-8000-0a0b0c0d0e0f_y.png")
	if mode != ModeRef || ref != "r1" || ver != "" || len(fid) != 36 || name != "y.png" {
		t.Fatalf("classify ref: %v %v %v %v", mode, ref, fid, name)
	}
	mode, _, _, _, name = Classify("sct/普通.txt")
	if mode != ModeSct || name != "普通.txt" {
		t.Fatalf("classify sct: %v %v", mode, name)
	}
}

func TestParsePhysicalLetterBounds(t *testing.T) {
	//字母段后必须有内容：单字母段键（".archive/v"）曾触发切片越界 panic
	//（rest[len(seg)+1:] 对 len==len(seg)+1 越界）——按旧布局整体视为逻辑路径
	cases := []struct {
		key     string
		zone    int
		mode    int
		logical string
	}{
		{".archive/v", StatusArchived, ModeSct, "v"},
		{".archive/r", StatusArchived, ModeSct, "r"},
		{".recycle/s", StatusRecycled, ModeSct, "s"},
		{".archive/v/", StatusArchived, ModeSct, "v/"}, //字母段后空段：非新布局
		{".archive/vv", StatusArchived, ModeSct, "vv"}, //非字母段：旧布局
		{".archive/v/x", StatusArchived, ModeVer, "x"}, //新布局下界（最短合法）
		{".archive/s/a/b.txt", StatusArchived, ModeSct, "a/b.txt"},
		{".archive/a/b.txt", StatusArchived, ModeSct, "a/b.txt"}, //旧布局深层
		{".recycle/r/ref/g/f_x", StatusRecycled, ModeRef, "ref/g/f_x"},
	}
	for _, c := range cases {
		z, m, l := ParsePhysical(c.key)
		if z != c.zone || m != c.mode || l != c.logical {
			t.Fatalf("%q: got (%d,%d,%q) want (%d,%d,%q)", c.key, z, m, l, c.zone, c.mode, c.logical)
		}
	}
}

func TestOpenQuarantinesCorruptDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "nfs.db")
	//非 SQLite 内容：首读页头即报损坏特征（not a database）
	if err := os.WriteFile(dbPath, []byte("this is definitely not a sqlite database file"), 0666); err != nil {
		t.Fatal(err)
	}
	mt, err := Open(dbPath)
	if err != nil {
		t.Fatalf("损坏库应隔离重建而非启动失败: %v", err)
	}
	t.Cleanup(func() { mt.Close() })

	//重建后的空库必须可用
	row := &FileRow{Path: "q.txt", Mode: ModeSct, OrigName: "q.txt", Status: StatusActive, ATime: Now()}
	if err := mt.WithTx(func(tx *sql.Tx) error { return InsertFile(tx, row) }); err != nil {
		t.Fatalf("重建库写入: %v", err)
	}
	if got, ok, _ := mt.GetFile("q.txt"); !ok || got.Path != "q.txt" {
		t.Fatalf("重建库读回: ok=%v row=%+v", ok, got)
	}

	//损坏文件必须改名保留（nfs.db.corrupt.<nano>），绝不静默删除
	backups, err := filepath.Glob(dbPath + ".corrupt.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("corrupt 备份 = %v err=%v", backups, err)
	}
	if b, rerr := os.ReadFile(backups[0]); rerr != nil || !strings.Contains(string(b), "not a sqlite database") {
		t.Fatalf("备份内容应保留原始损坏字节: err=%v", rerr)
	}
}

func TestImportFPAndAdopt(t *testing.T) {
	dir := t.TempDir()
	mt, err := Open(filepath.Join(dir, "nfs.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer mt.Close()

	st, err := store.NewLocal(dir)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	//物理在场：工作区存量 + 冷存区孤儿（无行）
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "存量.txt"), []byte("hello"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".archive", "a"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".archive", "a", "冷存.txt"), []byte("cold"), 0666); err != nil {
		t.Fatal(err)
	}

	//旧 .fp：只登记了工作区那个（冷存孤儿留给物理收养）
	mod := time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local)
	fp := map[string]*legacyFPEntry{
		"a/存量.txt": {Path: "a/存量.txt", Name: "存量.txt", ModTime: mod, Hosts: []string{"h1"}, Size: 5, Status: "active"},
	}
	buff, _ := json.Marshal(fp)
	if err := os.WriteFile(filepath.Join(dir, ".fp"), buff, 0666); err != nil {
		t.Fatal(err)
	}

	rp, err := mt.Rebuild(st, nil, nil)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if rp.FPImported != 1 || rp.Adopted != 1 {
		t.Fatalf("report = %+v", rp)
	}
	//FP 导入行
	row, ok, _ := mt.GetFile("a/存量.txt")
	if !ok || row.Status != StatusActive || row.Size != 5 {
		t.Fatalf("fp import row: %+v", row)
	}
	//孤儿收养：按冷存区归档态入册
	row, ok, _ = mt.GetFile("a/冷存.txt")
	if !ok || row.Status != StatusArchived || row.Size != 4 {
		t.Fatalf("adopted row: %+v", row)
	}
	//导入后 .fp 必须改名隔离（防二次导入）
	if _, err := os.Stat(filepath.Join(dir, ".fp")); !os.IsNotExist(err) {
		t.Fatalf(".fp should be renamed after import")
	}
}
