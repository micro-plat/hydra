package mnfs

import (
	"bytes"
	"database/sql"
	"path"
	"strings"
	"testing"

	nfsconf "github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
)

//newTestModule 构建真实模块（本地后端+SQLite），压扁时间窗口便于生命周期测试
func newTestModule(t *testing.T, mutate func(c *nfsconf.NFS)) *Module {
	t.Helper()
	c := nfsconf.New(t.TempDir())
	if mutate != nil {
		mutate(c)
	}
	m, err := NewModule(c)
	if err != nil {
		t.Fatalf("module: %v", err)
	}
	if err := m.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

//ageRow 直接压旧行时间（绕过 Touch 缓冲，模拟长期未访问）
func (m *Module) ageRow(t *testing.T, path string, past int64) {
	t.Helper()
	if err := m.mt.WithTx(func(tx *sql.Tx) error { return meta.SetATime(tx, path, past) }); err != nil {
		t.Fatalf("set atime %s: %v", path, err)
	}
}

//stageRow 直接压旧状态进入时刻（模拟 T2/T3 计时到期）
func (m *Module) stageRow(t *testing.T, path string, past int64) {
	t.Helper()
	if err := m.mt.WithTx(func(tx *sql.Tx) error { return meta.SetStageTime(tx, path, past) }); err != nil {
		t.Fatalf("set stage_time %s: %v", path, err)
	}
}

func TestUploadSctConflictAndIdempotentDelete(t *testing.T) {
	m := newTestModule(t, nil)

	row, err := m.UploadSct("sct/a.txt", []byte("v1"), "u1")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if row.ContentVer != 0 || row.Mode != meta.ModeSct || row.Status != meta.StatusActive {
		t.Fatalf("row: %+v", row)
	}

	//活跃行重复上传 → 409 冲突
	if _, err := m.UploadSct("sct/a.txt", []byte("v2"), "u1"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("conflict expected, got %v", err)
	}

	//业务删除：进回收站 + 写墓碑
	if _, err := m.Delete("sct/a.txt", "u1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	drow, ok, _ := m.mt.GetFile("sct/a.txt")
	if !ok || drow.Status != meta.StatusRecycled {
		t.Fatalf("after delete: %+v", drow)
	}
	if _, ok, _ := m.mt.GetTomb("sct/a.txt"); !ok {
		t.Fatalf("tombstone missing after delete")
	}
	//回收后读取 → 404
	if _, _, err := m.Get("sct/a.txt"); err == nil {
		t.Fatalf("get recycled should fail")
	}

	//删除幂等（墓碑仍在 → 成功）
	if _, err := m.Delete("sct/a.txt", "u1"); err != nil {
		t.Fatalf("idempotent delete: %v", err)
	}

	//回收行顶替（D17）：清回收副本 + content_ver 接续 + 撤墓碑
	nrow, err := m.UploadSct("sct/a.txt", []byte("v3"), "u1")
	if err != nil {
		t.Fatalf("resurrect upload: %v", err)
	}
	if nrow.ContentVer != 1 {
		t.Fatalf("content_ver should continue: %+v", nrow)
	}
	if _, ok, _ := m.mt.GetTomb("sct/a.txt"); ok {
		t.Fatalf("tombstone should be cleared by upload")
	}
	if m.hasPhysicalAt(recycleKey(meta.ModeSct, "sct/a.txt")) {
		t.Fatalf("recycle copy should be removed")
	}
	buff, ctp, err := m.Get("sct/a.txt")
	if err != nil || string(buff) != "v3" || ctp != "text/plain" {
		t.Fatalf("get after resurrect: %q %s %v", buff, ctp, err)
	}
}

//isBase62 测试辅助：全部为 base62 字母表字符
func isBase62(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func TestUploadRenameToShortID(t *testing.T) {
	m := newTestModule(t, nil) //缺省：短ID重命名开启

	//StoreName：8字符base62短ID+原扩展名
	sn := m.StoreName("报价单 v2.pdf")
	if len(sn) != 12 || !strings.HasSuffix(sn, ".pdf") || !isBase62(sn[:8]) {
		t.Fatalf("store name should be 8-char base62 + ext: %q", sn)
	}

	//ver：路径尾段=verID_短ID+原扩展名，不含原始名；OrigName 保留原始名
	row, err := m.UploadVer("r1", "报价单 v2.pdf", []byte("x"), "u1")
	if err != nil {
		t.Fatalf("upload ver: %v", err)
	}
	base := path.Base(row.Path)
	if !strings.HasPrefix(row.Path, "ver/r1/"+row.VerID+"_") ||
		!strings.HasSuffix(base, ".pdf") || strings.Contains(row.Path, "报价") {
		t.Fatalf("ver path should be shortid+ext: %s", row.Path)
	}
	if row.OrigName != "报价单 v2.pdf" || row.Ext != "pdf" {
		t.Fatalf("ver orig name lost: %+v", row)
	}

	//ref：同规；读取按返回路径寻址不受影响
	rrow, err := m.UploadRef("r1", "图.png", []byte("p"), "u1")
	if err != nil {
		t.Fatalf("upload ref: %v", err)
	}
	rbase := path.Base(rrow.Path)
	if !strings.HasPrefix(rrow.Path, "ref/r1/"+rrow.FileID+"_") ||
		!strings.HasSuffix(rbase, ".png") || strings.Contains(rrow.Path, "图") {
		t.Fatalf("ref path should be guid+ext: %s", rrow.Path)
	}
	if rrow.OrigName != "图.png" {
		t.Fatalf("ref orig name lost: %+v", rrow)
	}
	if buff, _, err := m.Get(rrow.Path); err != nil || string(buff) != "p" {
		t.Fatalf("get renamed: %q %v", buff, err)
	}

	//中文扩展名：非安全字符扩展名丢弃，GUID 裸名
	erow, err := m.UploadRef("r2", "表格.表格", []byte("e"), "u1")
	if err != nil {
		t.Fatalf("upload cn-ext: %v", err)
	}
	if strings.Contains(erow.Path, ".") || strings.Contains(erow.Path, "表格") {
		t.Fatalf("unsafe ext should be dropped: %s", erow.Path)
	}

	//进程内 Save 语义：UploadSct 直调（调用方显式指定路径）不重命名
	srow, err := m.UploadSct("sct/报表 v1.txt", []byte("s"), "u1")
	if err != nil || srow.Path != "sct/报表 v1.txt" {
		t.Fatalf("sct direct path should keep: %+v %v", srow, err)
	}

	//端点语义：存储名经 StoreName 重命名，origName 传入记入 OrigName
	guid := m.StoreName("报表 v1.txt")
	enrow, err := m.UploadSct("sct/"+guid, []byte("s2"), "u1", "报表 v1.txt")
	if err != nil {
		t.Fatalf("sct endpoint-like: %v", err)
	}
	if enrow.OrigName != "报表 v1.txt" || enrow.Path != "sct/"+guid {
		t.Fatalf("sct origName: %+v", enrow)
	}

	//KeepName：保留原始名入路径（旧行为）
	k := newTestModule(t, func(c *nfsconf.NFS) { c.KeepName = true })
	krow, err := k.UploadRef("r1", "图.png", []byte("p"), "u1")
	if err != nil || !strings.HasSuffix(krow.Path, "_图.png") {
		t.Fatalf("keepname path: %+v %v", krow, err)
	}

	//显式 Rename 优先：KeepName 同配时仍重命名（配置显式声明防漂移）
	e := newTestModule(t, func(c *nfsconf.NFS) { c.KeepName = true; c.Rename = true })
	erow2, err := e.UploadRef("r1", "图.png", []byte("p"), "u1")
	if err != nil || strings.Contains(erow2.Path, "图") || !strings.HasSuffix(path.Base(erow2.Path), ".png") {
		t.Fatalf("explicit rename should win: %+v %v", erow2, err)
	}
}

func TestUploadVerMaxVersions(t *testing.T) {
	//该测试断言原始名入路径（_doc.txt 固定字面量），固定保留原始名；
	//GUID重命名行为由 TestUploadRenameToGUID 独立覆盖
	m := newTestModule(t, func(c *nfsconf.NFS) { c.KeepName = true; c.MaxVersions = 2 })

	contents := map[string]string{}
	verIDs := make([]string, 0, 3)
	for _, txt := range []string{"one", "two", "three"} {
		row, err := m.UploadVer("r1", "doc.txt", []byte(txt), "u1")
		if err != nil {
			t.Fatalf("upload ver: %v", err)
		}
		if !strings.HasPrefix(row.Path, "ver/r1/"+row.VerID+"_") {
			t.Fatalf("path layout: %s", row.Path)
		}
		contents[row.VerID] = txt
		verIDs = append(verIDs, row.VerID)
	}

	//MaxVersions=2：仅 2 个活跃，ver_id 字典序最旧者下沉冷存（脱离 latest）
	actives, err := m.mt.ActiveVersionsByRef("r1")
	if err != nil || len(actives) != 2 {
		t.Fatalf("active versions = %d err=%v", len(actives), err)
	}
	sunk := verIDs[0]
	for _, v := range verIDs[1:] {
		if v < sunk {
			sunk = v
		}
	}
	srow, _, _ := m.mt.GetFile("ver/r1/" + sunk + "_doc.txt")
	if srow == nil || srow.Status != meta.StatusArchived {
		t.Fatalf("oldest should sink: %+v", srow)
	}
	latest := verIDs[0]
	for _, v := range verIDs[1:] {
		if v > latest {
			latest = v
		}
	}

	//VerLatest 命中字典序最新
	lrow, err := m.VerLatest("r1")
	if err != nil || lrow.VerID != latest {
		t.Fatalf("latest: %+v err=%v", lrow, err)
	}

	//VerGet 读旧版本：归档自动恢复 + 内容正确
	//（返回值为恢复前读取的行快照，状态以库为准另行断言）
	vrow, buff, err := m.VerGet("r1", sunk)
	if err != nil || string(buff) != contents[sunk] {
		t.Fatalf("verget old: %q err=%v", buff, err)
	}
	if fresh, _, _ := m.mt.GetFile(vrow.Path); fresh == nil || fresh.Status != meta.StatusActive {
		t.Fatalf("access should restore: %+v", fresh)
	}
	if !m.hasPhysicalAt("ver/r1/" + sunk + "_doc.txt") {
		t.Fatalf("restored physical missing in work zone")
	}

	//非法 verID → 406
	if _, _, err := m.VerGet("r1", "bad"); err == nil {
		t.Fatalf("invalid ver id accepted")
	}
	//未知 refID → 404
	if _, err := m.VerLatest("no-such-ref"); err == nil {
		t.Fatalf("missing ref accepted")
	}
}

func TestUploadRefByFileID(t *testing.T) {
	m := newTestModule(t, nil)
	row, err := m.UploadRef("r1", "图.png", []byte("png"), "u1")
	if err != nil {
		t.Fatalf("upload ref: %v", err)
	}
	if len(row.FileID) != 36 || !strings.Contains(row.Path, "ref/r1/") || row.Mode != meta.ModeRef {
		t.Fatalf("row: %+v", row)
	}
	got, buff, err := m.RefGetByFileID(row.FileID)
	if err != nil || string(buff) != "png" || got.Path != row.Path {
		t.Fatalf("refget: %+v %v", got, err)
	}
	if _, _, err := m.RefGetByFileID("no-such-fileid"); err == nil {
		t.Fatalf("missing fileid accepted")
	}
	list, err := m.RefList("r1")
	if err != nil || len(list) != 1 {
		t.Fatalf("ref list: %+v err=%v", list, err)
	}
}

func TestRecycleRestoreFlow(t *testing.T) {
	m := newTestModule(t, nil)
	if _, err := m.UploadSct("sct/x.txt", []byte("x"), "u1"); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := m.Delete("sct/x.txt", "u1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	rows, err := m.RecycleList(-1, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Path != "sct/x.txt" {
		t.Fatalf("recycle list: %+v err=%v", rows, err)
	}
	if m.RecycleRemain(rows[0]) <= 0 {
		t.Fatalf("remain should be positive: %+v", rows[0])
	}
	//恢复：回工作区 + 撤墓碑
	row, err := m.RecycleRestore("sct/x.txt")
	if err != nil || row.Status != meta.StatusActive {
		t.Fatalf("restore: %+v err=%v", row, err)
	}
	if _, ok, _ := m.mt.GetTomb("sct/x.txt"); ok {
		t.Fatalf("tombstone should be withdrawn on restore")
	}
	buff, _, err := m.Get("sct/x.txt")
	if err != nil || string(buff) != "x" {
		t.Fatalf("get after restore: %v", err)
	}
	//再恢复（已在工作区）：回收站无副本 → 410（D17 顶替后不可"恢复"出旧内容）
	if _, err := m.RecycleRestore("sct/x.txt"); err == nil {
		t.Fatalf("restore on active row should 410")
	}
}

func TestSweepLifecycle(t *testing.T) {
	m := newTestModule(t, func(c *nfsconf.NFS) {
		c.ArchiveAfter, c.ArchiveAfterVer = 1, 1
		c.RecycleAfter, c.RecycleAfterVer = 1, 1
		c.PurgeAfter = 1
	})
	srow, err := m.UploadSct("sct/old.txt", []byte("old"), "u1")
	if err != nil {
		t.Fatal(err)
	}
	past := meta.Now() - 2*3600

	//T1：超时未访问 → 归档（物理迁冷存区）
	m.ageRow(t, srow.Path, past)
	m.sweepArchive()
	row, _, _ := m.mt.GetFile(srow.Path)
	if row == nil || row.Status != meta.StatusArchived {
		t.Fatalf("t1 status: %+v", row)
	}
	if !m.hasPhysicalAt(archiveKey(row.Mode, row.Path)) {
		t.Fatalf("t1 physical missing in archive zone")
	}
	if m.hasPhysicalAt(workKey(srow.Path)) {
		t.Fatalf("t1 work copy should be moved away")
	}

	//归档行访问自动恢复
	if buff, _, err := m.Get(srow.Path); err != nil || string(buff) != "old" {
		t.Fatalf("get archived: %v", err)
	}
	if row, _, _ = m.mt.GetFile(srow.Path); row.Status != meta.StatusActive {
		t.Fatalf("access should restore: %+v", row)
	}

	//T2：归档期满 → 回收（确定性淘汰不写墓碑）
	m.ageRow(t, srow.Path, past)
	m.sweepArchive()
	m.stageRow(t, srow.Path, past)
	m.sweepRecycle()
	row, _, _ = m.mt.GetFile(srow.Path)
	if row == nil || row.Status != meta.StatusRecycled {
		t.Fatalf("t2 status: %+v", row)
	}
	if _, ok, _ := m.mt.GetTomb(srow.Path); ok {
		t.Fatalf("t2 should not write tombstone")
	}

	//T3：回收期满 → 物理清除 + 删行 + 补写墓碑
	m.stageRow(t, srow.Path, past)
	m.sweepPurge()
	if _, ok, _ := m.mt.GetFile(srow.Path); ok {
		t.Fatalf("t3 row should be deleted")
	}
	tomb, ok, _ := m.mt.GetTomb(srow.Path)
	if !ok || tomb.PurgeAfter <= meta.Now() {
		t.Fatalf("t3 tomb: %+v", tomb)
	}
	if m.hasPhysicalAt(recycleKey(meta.ModeSct, srow.Path)) {
		t.Fatalf("t3 physical should be purged")
	}

	//模式二结构性豁免（D16）：atime 再旧也不参与 T1 归档
	rrow, err := m.UploadRef("rr", "n.txt", []byte("n"), "u1")
	if err != nil {
		t.Fatal(err)
	}
	m.ageRow(t, rrow.Path, past)
	m.sweepArchive()
	if row, _, _ = m.mt.GetFile(rrow.Path); row == nil || row.Status != meta.StatusActive {
		t.Fatalf("D16 violated: %+v", row)
	}
}

func TestSyncApplyChangeRules(t *testing.T) {
	m := newTestModule(t, nil)
	s := newSyncer(m) //不启动 loop，单测合并规则
	peer := "http://peer.invalid"

	//远端行 + 本地缺失：物理预置目标区（免download），行收下
	if err := m.st.Put("sct/sync.txt", bytes.NewReader([]byte("remote")), 6); err != nil {
		t.Fatal(err)
	}
	w := &fileWire{Path: "sct/sync.txt", Mode: meta.ModeSct, OrigName: "sync.txt",
		Status: meta.StatusActive, ATime: meta.Now(), ContentVer: 5, Size: 6}
	if err := s.applyChange(deltaChange{Path: "sct/sync.txt", Kind: "put", Row: w}, peer); err != nil {
		t.Fatalf("apply put: %v", err)
	}
	row, ok, _ := m.mt.GetFile("sct/sync.txt")
	if !ok || row.ContentVer != 5 || row.Size != 6 {
		t.Fatalf("row after apply: %+v", row)
	}

	//平局一致（同版同态同尺寸）：hosts 并集，不产生新水位
	maxBefore, _ := m.mt.MaxSyncID()
	if err := s.applyChange(deltaChange{Path: "sct/sync.txt", Kind: "put", Row: w}, peer); err != nil {
		t.Fatalf("apply tie: %v", err)
	}
	if maxAfter, _ := m.mt.MaxSyncID(); maxAfter != maxBefore {
		t.Fatalf("tie should not bump watermark: %d→%d", maxBefore, maxAfter)
	}

	//本地更新胜（远端行 content_ver 更低）：不回退
	if err := m.mt.WithTx(func(tx *sql.Tx) error { return meta.IncContentVer(tx, "sct/sync.txt") }); err != nil {
		t.Fatal(err)
	}
	if err := s.applyChange(deltaChange{Path: "sct/sync.txt", Kind: "put", Row: w}, peer); err != nil {
		t.Fatalf("apply older row: %v", err)
	}
	if row, _, _ = m.mt.GetFile("sct/sync.txt"); row.ContentVer != 6 {
		t.Fatalf("local newer should win: %+v", row)
	}

	//墓碑胜（远端墓碑 content_ver 更高）：删行 + 清三区物理 + 落墓
	tw := &tombWire{Path: "sct/sync.txt", Mode: meta.ModeSct, TombTime: meta.Now(),
		ContentVer: 9, PurgeAfter: meta.Now() + 3600}
	if err := s.applyChange(deltaChange{Path: "sct/sync.txt", Kind: "delete", Tomb: tw}, peer); err != nil {
		t.Fatalf("apply tomb: %v", err)
	}
	if _, ok, _ := m.mt.GetFile("sct/sync.txt"); ok {
		t.Fatalf("row should be removed by tomb")
	}
	if _, ok, _ := m.mt.GetTomb("sct/sync.txt"); !ok {
		t.Fatalf("tomb should be applied")
	}
	if m.hasPhysicalAt("sct/sync.txt") {
		t.Fatalf("physical should be removed by tomb")
	}

	//墓碑 vs 本地更新（复活场景）：本地 content_ver 更高 → 保留 + 冲突事件
	if _, err := m.UploadSct("sct/live.txt", []byte("live"), "u1"); err != nil {
		t.Fatal(err)
	}
	if err := m.mt.WithTx(func(tx *sql.Tx) error { return meta.SetContentVer(tx, "sct/live.txt", 8) }); err != nil {
		t.Fatal(err)
	}
	ltw := &tombWire{Path: "sct/live.txt", Mode: meta.ModeSct, TombTime: meta.Now(),
		ContentVer: 3, PurgeAfter: meta.Now() + 3600}
	if err := s.applyChange(deltaChange{Path: "sct/live.txt", Kind: "delete", Tomb: ltw}, peer); err != nil {
		t.Fatalf("apply tomb vs local: %v", err)
	}
	if row, ok, _ := m.mt.GetFile("sct/live.txt"); !ok || row.ContentVer != 8 {
		t.Fatalf("local newer should survive tomb: %+v", row)
	}
	if buff, _, err := m.Get("sct/live.txt"); err != nil || string(buff) != "live" {
		t.Fatalf("survivor content: %v", err)
	}
}

func TestReplaceRowBumpsContentVer(t *testing.T) {
	m := newTestModule(t, nil)
	if _, err := m.UploadSct("sct/r.txt", []byte("first"), "u1"); err != nil {
		t.Fatal(err)
	}
	row, err := m.ReplaceRow("sct/r.txt", []byte("second"), "换版", "u2")
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if row.ContentVer != 1 || row.Size != 6 || row.MD5 == "" {
		t.Fatalf("replaced row: %+v", row)
	}
	buff, _, err := m.Get("sct/r.txt")
	if err != nil || string(buff) != "second" {
		t.Fatalf("get after replace: %v", err)
	}

	//404 场景：不存在的路径 Replace 拒绝（旧 lnfs nfs.replace.go 同语义——静默新建
	//会让"传错路径/文件已清除"的调用无感知累积垃圾文件）
	if _, err := m.ReplaceRow("sct/new.txt", []byte("n"), "", "u"); err == nil {
		t.Fatalf("replace-missing accepted")
	}
	//回收中 → 409
	if _, err := m.UploadSct("sct/new.txt", []byte("n"), "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Delete("sct/new.txt", "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReplaceRow("sct/new.txt", []byte("n"), "", "u"); err == nil {
		t.Fatalf("recycled replace accepted")
	}
}

func TestGetScaleImageFallback(t *testing.T) {
	m := newTestModule(t, nil)
	if _, err := m.UploadSct("sct/img.png", []byte("not-a-real-png"), "u1"); err != nil {
		t.Fatal(err)
	}
	//非真图：缩放失败回源原图，Content-Type 不丢
	buff, ctp, err := m.GetScaleImage("sct/img.png", 10, 10, 50)
	if err != nil || string(buff) != "not-a-real-png" {
		t.Fatalf("scale fallback: %q %v", buff, err)
	}
	if ctp != "image/png" {
		t.Fatalf("ctp: %s", ctp)
	}
}

func TestDeleteBatchMixed(t *testing.T) {
	m := newTestModule(t, nil)
	if _, err := m.UploadSct("sct/b1.txt", []byte("1"), "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UploadSct("sct/b2.txt", []byte("2"), "u"); err != nil {
		t.Fatal(err)
	}
	results := m.DeleteBatch([]string{"sct/b1.txt", "missing.txt"}, "u")
	if len(results) != 2 {
		t.Fatalf("results: %+v", results)
	}
	if results[0].Err != "" {
		t.Fatalf("b1 should delete: %+v", results[0])
	}
	if results[1].Err == "" {
		t.Fatalf("missing should error: %+v", results[1])
	}
	if _, ok, _ := m.mt.GetTomb("sct/b1.txt"); !ok {
		t.Fatalf("b1 tombstone missing")
	}
	//b2 未在清单：不受影响
	if !m.Exists("sct/b2.txt") {
		t.Fatalf("b2 should remain")
	}
}
