package meta

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/store"
)

//---------- 物理键 ↔ 逻辑路径（新旧布局统一解析） ----------

//ZonePath 冷存/回收区物理键：{prefix}/{v|r|s}/{logical}（prefix 为 ".archive"/".recycle"）
func ZonePath(prefix string, mode int, logical string) string {
	return prefix + "/" + zoneLetter(mode) + "/" + logical
}

func zoneLetter(mode int) string {
	switch mode {
	case ModeVer:
		return "v"
	case ModeRef:
		return "r"
	default:
		return "s"
	}
}

func letterMode(letter string) (int, bool) {
	switch letter {
	case "v":
		return ModeVer, true
	case "r":
		return ModeRef, true
	case "s":
		return ModeSct, true
	}
	return 0, false
}

const (
	archivePrefix = ".archive"
	recyclePrefix = ".recycle"
)

//ParsePhysical 解析物理键 → (zone=Status*, mode, logical)
//
//新布局：.archive/{v|r|s}/<logical>；旧布局（字母段缺位）：.archive/<logical> 视为存量(mode=0)。
//工作区键原样返回 zone=StatusActive。
func ParsePhysical(key string) (zone int, mode int, logical string) {
	for _, z := range []struct {
		prefix string
		status int
	}{
		{archivePrefix, StatusArchived},
		{recyclePrefix, StatusRecycled},
	} {
		if strings.HasPrefix(key, z.prefix+"/") {
			rest := key[len(z.prefix)+1:]
			seg := rest
			if i := strings.Index(rest, "/"); i >= 0 {
				seg = rest[:i]
			}
			if m, ok := letterMode(seg); ok && len(rest) > len(seg)+1 {
				return z.status, m, rest[len(seg)+1:]
			}
			//旧布局：无字母段，全部视为存量
			return z.status, ModeSct, rest
		}
	}
	return StatusActive, 0, key
}

//Classify 逻辑路径分类：ver/→模式一、ref/→模式二、其余→模式三/存量
//
//返回 (mode, refID, verID, fileID, origName)；ver/ref 文件名自描述段解析失败时降级 mode=0。
func Classify(logical string) (mode int, refID, verID, fileID, origName string) {
	origName = path.Base(logical)
	if strings.HasPrefix(logical, "ver/") {
		rest := logical[len("ver/"):]
		ref := rest
		if i := strings.Index(rest, "/"); i >= 0 {
			ref = rest[:i]
		} else {
			return ModeSct, "", "", "", origName //ver/ 根直属异常键：降级存量
		}
		base := rest[len(ref)+1:]
		if vid, name, ok := splitVerName(base); ok {
			return ModeVer, ref, vid, "", name
		}
		return ModeSct, "", "", "", origName //解析失败：降级存量（事件留痕）
	}
	if strings.HasPrefix(logical, "ref/") {
		rest := logical[len("ref/"):]
		ref := rest
		if i := strings.Index(rest, "/"); i >= 0 {
			ref = rest[:i]
		} else {
			return ModeSct, "", "", "", origName
		}
		base := rest[len(ref)+1:]
		if fid, name, ok := splitRefName(base); ok {
			return ModeRef, ref, "", fid, name
		}
		return ModeSct, "", "", "", origName
	}
	return ModeSct, "", "", "", origName
}

//splitVerName 拆 {verID}_{name}；verID 固定22字符（v+17位毫秒时间戳+4位hex）
func splitVerName(base string) (verID, name string, ok bool) {
	i := strings.Index(base, "_")
	if i != 22 {
		return "", "", false
	}
	vid := base[:i]
	if !ValidVerID(vid) {
		return "", "", false
	}
	return vid, base[i+1:], true
}

//ValidVerID v + 17位数字(yyyyMMddHHmmssSSS) + 4位小写hex
func ValidVerID(vid string) bool {
	if len(vid) != 22 || vid[0] != 'v' {
		return false
	}
	for i := 1; i <= 17; i++ {
		if vid[i] < '0' || vid[i] > '9' {
			return false
		}
	}
	for i := 18; i < 22; i++ {
		c := vid[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

//splitRefName 拆 {fileID}_{name}；fileID 为 GUID（8-4-4-4-12）
func splitRefName(base string) (fileID, name string, ok bool) {
	i := strings.Index(base, "_")
	if i != 36 {
		return "", "", false
	}
	fid := base[:i]
	for _, p := range [4]int{8, 13, 18, 23} {
		if fid[p] != '-' {
			return "", "", false
		}
	}
	return fid, base[i+1:], true
}

//---------- 旧 .fp 导入 ----------

//legacyFPEntry 旧 .fp 条目（仅迁移解析；字段与 lnfs/eFileFP 一致）
type legacyFPEntry struct {
	Path    string    `json:"path"`
	Name    string    `json:"name"`
	ModTime time.Time `json:"modTime"`
	Hosts   []string  `json:"hosts"`
	Size    int64     `json:"size"`
	Status  string    `json:"status"`
	ATime   time.Time `json:"atime"`
	AArch   time.Time `json:"aarch"`
	Version int64     `json:"version"`
}

//ImportFP 导入旧 .fp（仅填补缺失键，幂等；成功后改名 .fp.imported.<nano> 防重复导入）
//
//映射：全部 mode=0 存量；status=archived→1 其余→0；version→content_ver；
//atime 零值以 ModTime 兜底；aarch→stage_time（零值取当前时刻，与收养保守计时对齐）。
func (m *Meta) ImportFP(fpPath string) (int, error) {
	data, err := os.ReadFile(fpPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("读取旧元数据失败(%s):%w", fpPath, err)
	}
	legacy := make(map[string]*legacyFPEntry)
	if err := json.Unmarshal(data, &legacy); err != nil {
		//损坏的旧文件：移走留证，按无 .fp 处理（后续凭物理收养）
		backupLegacyFP(fpPath)
		return 0, nil
	}
	//墓碑在世的路径不导入：备份还入的旧 .fp 会把已删文件复活成行（行+碑并存，
	//本地 Get 不受碑阻拦即可读，快照下发后按清碑规则扩散成集群复活）——
	//其物理副本若一并还入，由下方收养循环的墓碑抑制统一清除
	tombs, terr := m.AllTombs()
	if terr != nil {
		return 0, terr
	}
	tombSet := make(map[string]bool, len(tombs))
	for _, t := range tombs {
		tombSet[t.Path] = true
	}
	imported := 0
	if err := m.WithTx(func(tx *sql.Tx) error {
		for key, e := range legacy {
			if key == "" || e == nil {
				continue
			}
			p := e.Path
			if p == "" {
				p = key
			}
			if tombSet[p] {
				continue
			}
			status := StatusActive
			stage := int64(0)
			if e.Status == "archived" {
				status = StatusArchived
				stage = e.AArch.Unix()
				if e.AArch.IsZero() {
					stage = Now()
				}
			}
			atime := e.ATime.Unix()
			if e.ATime.IsZero() {
				atime = e.ModTime.Unix()
			}
			row := &FileRow{
				Path:       p,
				Mode:       ModeSct,
				OrigName:   e.Name,
				Ext:        strings.ToLower(strings.TrimPrefix(path.Ext(p), ".")),
				Size:       e.Size,
				Status:     status,
				ATime:      atime,
				StageTime:  stage,
				ContentVer: e.Version,
				Hosts:      strings.Join(e.Hosts, ","),
			}
			if row.OrigName == "" {
				row.OrigName = path.Base(p)
			}
			res, ierr := tx.Exec(`INSERT OR IGNORE INTO files(path,mode,ref_id,ver_id,file_id,orig_name,ext,size,md5,status,atime,stage_time,content_ver,hosts)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				row.Path, row.Mode, nullStr(row.RefID), nullStr(row.VerID), nullStr(row.FileID), nullStr(row.OrigName), nullStr(row.Ext),
				row.Size, nullStr(row.MD5), row.Status, row.ATime, row.StageTime, row.ContentVer, nullStr(row.Hosts))
			if ierr != nil {
				return fmt.Errorf("导入 %s: %w", p, ierr)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				imported++
			}
		}
		return nil
	}); err != nil {
		return imported, err
	}
	//非空文件处理后移走（含全量命中的幂等场景），避免每次启动重复解析
	backupLegacyFP(fpPath)
	return imported, nil
}

//backupLegacyFP 改名旧 .fp（.fp.imported.<nano>；已移走则忽略）
func backupLegacyFP(fpPath string) {
	if _, err := os.Stat(fpPath); err != nil {
		return
	}
	os.Rename(fpPath, fpPath+".imported."+strconv.FormatInt(time.Now().UnixNano(), 10))
}

//---------- 对账收养 ----------

//RebuildReport 对账报告
type RebuildReport struct {
	FPImported int //旧 .fp 导入行数
	Adopted    int //物理存在无行 → 收养
	ZoneFixed  int //行状态与物理区不符 → 以物理为准修正
	SizeFixed  int //尺寸偏差修正
	LostRows   int //行存在物理全失 → 删行
}

//Rebuild 启动自愈：旧 .fp 导入 + DB↔物理全量对账（设计 §12 零人工维护）
//
//物理为准原则：区不符/尺寸偏差按磁盘事实修 DB（mtime 保守计时）；
//行指向的物理三区全失则删行留 repair 事件。物理有而 DB 无 → 收养建行。
//excludes/includes 沿用旧排除规则（排除目录不纳管）。
func (m *Meta) Rebuild(st store.Primitives, excludes, includes []string) (*RebuildReport, error) {
	rp := &RebuildReport{}
	if root, ok := st.LocalRoot(); ok {
		n, err := m.ImportFP(filepath.Join(root, ".fp"))
		if err != nil {
			return rp, err
		}
		rp.FPImported = n
	}

	//物理清单（跳过内部区/库文件/临时文件）
	objs, err := st.List("")
	if err != nil {
		return rp, fmt.Errorf("枚举物理文件失败:%w", err)
	}
	type phys struct {
		zone    int
		mode    int
		logical string
		size    int64
		mtime   int64
	}
	physMap := make(map[string]*phys, len(objs))
	for _, o := range objs {
		if skipPhysical(o.Path) {
			continue
		}
		zone, mode, logical := ParsePhysical(o.Path)
		if logical == "" || infs.Exclude(logical, excludes, includes...) {
			continue
		}
		//旧布局归一：lnfs 时代 .archive/<logical>（无 v/r/s 字母段）迁至新布局键。
		//行状态→物理键的映射只认新布局，不迁移则收养行/归档恢复链全找不到物理——
		//存量部署升级后所有旧归档文件读失败
		if zone != StatusActive {
			prefix := archivePrefix
			if zone == StatusRecycled {
				prefix = recyclePrefix
			}
			nk := ZonePath(prefix, mode, logical)
			if nk != o.Path {
				if _, has, _ := st.Stat(nk); has {
					st.Delete(o.Path) //新布局已有副本：以新布局为准，旧键残副本清除
				} else if err := st.Move(o.Path, nk); err != nil {
					continue //迁移失败：该键不可用，不产出条目（留待下轮启动重试）
				}
			}
		}
		if zone == StatusActive {
			mode, _, _, _, _ = Classify(logical)
		}
		//同逻辑路径多区物理并存（顶替/恢复的崩溃窗口）：以工作区为准，其余区交给行状态对账处理
		if prev, exists := physMap[logical]; exists && prev.zone == StatusActive {
			continue
		}
		physMap[logical] = &phys{zone: zone, mode: mode, logical: logical, size: o.Size, mtime: o.Mtime}
	}

	rows, err := m.AllFiles()
	if err != nil {
		return rp, err
	}
	//墓碑清单预载（收养判定用；事务外读，避免与写事务争连接）
	tombs, err := m.AllTombs()
	if err != nil {
		return rp, err
	}
	tombSet := make(map[string]bool, len(tombs))
	for _, t := range tombs {
		tombSet[t.Path] = true
	}
	err = m.WithTx(func(tx *sql.Tx) error {
		for _, row := range rows {
			p, ok := physMap[row.Path]
			if !ok {
				//三区全失：删行留痕
				if _, err := DeleteFile(tx, row.Path); err != nil {
					return err
				}
				if err := AddEvent(tx, row.Path, "repair", "rebuild", "physical-lost"); err != nil {
					return err
				}
				rp.LostRows++
				continue
			}
			delete(physMap, row.Path) //已对上行：剩余即孤儿
			if p.zone != row.Status {
				//物理为准：修正状态；计时从修正时刻起算（lnfs adoptOne 同款保守语义——
				//真实进入该态的时刻不可知，若按 mtime 兜底则旧内容立即满足 T2/T3，
				//磁盘高压节点上"事故恢复"会变成"延迟数据销毁"）
				if _, err := tx.Exec(`UPDATE files SET status=?, stage_time=? WHERE path=?`, p.zone, Now(), row.Path); err != nil {
					return err
				}
				if err := AddEvent(tx, row.Path, "repair", "rebuild", fmt.Sprintf("zone %d→%d", row.Status, p.zone)); err != nil {
					return err
				}
				rp.ZoneFixed++
			}
			if p.size != row.Size {
				if err := SetSize(tx, row.Path, p.size); err != nil {
					return err
				}
				rp.SizeFixed++
			}
		}
		//收养孤儿物理
		for _, p := range physMap {
			//墓碑在世的孤儿不收养：业务删除/T3 清除后的事务中断残留（Put 成功、tx 崩）、
			//备份还入的旧副本——收养即复活，本节点会沦为集群已删路径的"僵尸供给方"。
			//删除胜：物理清除、留碑待 GC、记事件
			if tombSet[p.logical] {
				for _, key := range zoneKeysAll(p.mode, p.logical) {
					st.Delete(key)
				}
				if err := AddEvent(tx, p.logical, "repair", "rebuild", "tomb-suppress"); err != nil {
					return err
				}
				continue
			}
			var refID, verID, fileID, origName string
			mode := p.mode
			if p.zone == StatusActive {
				mode, refID, verID, fileID, origName = Classify(p.logical)
			} else {
				//冷存/回收区：字母段为模式权威，自描述段仅补充 ref/ver/file/名称
				_, refID, verID, fileID, origName = Classify(p.logical)
			}
			stage := int64(0)
			if p.zone != StatusActive {
				//收养计时从收养时刻起算（lnfs adoptOne 同款）：冷存区孤儿恰是旧文件，
				//按 mtime 兜底则 .fp 丢失后的全量收养立即满足 T2 回收条件，
				//高压节点上"事故恢复"变成"延迟数据销毁"
				stage = Now()
			}
			row := &FileRow{
				Path:      p.logical,
				Mode:      mode,
				RefID:     refID,
				VerID:     verID,
				FileID:    fileID,
				OrigName:  origName,
				Ext:       strings.ToLower(strings.TrimPrefix(path.Ext(p.logical), ".")),
				Size:      p.size,
				Status:    p.zone,
				ATime:     p.mtime,
				StageTime: stage,
			}
			if row.OrigName == "" {
				row.OrigName = path.Base(p.logical)
			}
			if err := InsertFile(tx, row); err != nil {
				return fmt.Errorf("收养 %s: %w", p.logical, err)
			}
			if err := AddEvent(tx, p.logical, "adopt", "rebuild", fmt.Sprintf("zone=%d mode=%d", p.zone, mode)); err != nil {
				return err
			}
			rp.Adopted++
		}
		return nil
	})
	if err != nil {
		return rp, err
	}
	if rp.Adopted+rp.ZoneFixed+rp.SizeFixed+rp.LostRows > 0 {
		detail, _ := json.Marshal(rp)
		_ = m.WithTx(func(tx *sql.Tx) error {
			return AddEvent(tx, "*", "rebuild", "rebuild", string(detail))
		})
	}
	return rp, nil
}

//zoneKeysAll 逻辑路径在三区的全部物理键（mode 为存量时连旧布局无字母段形式一并给出）
func zoneKeysAll(mode int, logical string) []string {
	keys := []string{logical, ZonePath(archivePrefix, mode, logical), ZonePath(recyclePrefix, mode, logical)}
	if mode == ModeSct {
		keys = append(keys, archivePrefix+"/"+logical, recyclePrefix+"/"+logical)
	}
	return keys
}

//skipPhysical 物理扫描跳过：内部区/库文件（含 -wal/-shm 伴生与损坏备份）/临时文件/旧 .fp 备份
func skipPhysical(key string) bool {
	if key == "" || key == ".fp" || key == ".history" || key == "tmp" {
		return true
	}
	if strings.HasPrefix(key, "nfs.db") || strings.HasPrefix(key, ".fp.imported") {
		return true
	}
	if strings.HasPrefix(key, ".history/") || strings.HasPrefix(key, "tmp/") {
		return true
	}
	//Put 原子落盘的临时残骸（进程被杀遗留）：不得当真实文件收养并在集群扩散
	if strings.HasSuffix(key, ".nfs.tmp") {
		return true
	}
	return false
}
