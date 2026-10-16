package lnfs

import (
	"sort"
	"strings"
	"time"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/internal"
)

//淘汰参数默认值
const (
	defaultArchiveAfter = 720 * time.Hour  //30天
	defaultDeleteAfter  = 2160 * time.Hour //90天
	defaultEvictTick    = 600 * time.Second
	defaultHighWater    = 85
	defaultLowWater     = 70
)

//defaultDiskUsage 生产磁盘查询
var defaultDiskUsage = internal.DiskUsage

//diskUsageFn 当前生效的磁盘查询（生产用defaultDiskUsage，测试可注入；须与实现同文件供非测试构建引用）
var diskUsageFn = defaultDiskUsage

//startEvictSweeper 启动淘汰清扫协程（EnableEvict时）
func (m *Module) startEvictSweeper() {
	interval := time.Duration(m.c.EvictInterval) * time.Second
	if interval <= 0 {
		interval = defaultEvictTick
	}
	go func() {
		tk := time.Tick(interval)
		for range tk {
			if m.isDone() {
				return
			}
			archiveTTL, deleteTTL := m.evictTTLs()
			high, low := m.watermarks()
			if err := m.sweepOnce(time.Now(), archiveTTL, deleteTTL, high, low); err != nil {
				hydra.G.Log().Debug("nfs.sweep.err", err)
			}
		}
	}()
}

func (m *Module) evictTTLs() (time.Duration, time.Duration) {
	a := time.Duration(m.c.ArchiveAfter) * time.Hour
	if a <= 0 {
		a = defaultArchiveAfter
	}
	d := time.Duration(m.c.DeleteAfter) * time.Hour
	if d <= 0 {
		d = defaultDeleteAfter
	}
	return a, d
}

func (m *Module) watermarks() (high int, low int) {
	high, low = m.c.DiskHighWatermark, m.c.DiskLowWatermark
	if high <= 0 {
		high = defaultHighWater
	}
	if low <= 0 {
		low = defaultLowWater
	}
	return
}

//isTmpArtifact 临时产物（缩略图/PDF转换缓存）不参与淘汰：无访问语义，归档/恢复只会造成缓存抖动
func isTmpArtifact(p string) bool {
	return strings.HasPrefix(p, "tmp/") || strings.HasPrefix(p, `tmp\`)
}

//sweepOnce 执行一轮清扫：先归档，再按磁盘水位删除最久未访问的归档文件
//归档/删除走核心操作（不逐个落盘），仅本轮指纹有变更时才在末尾统一写一次.fp——避免首轮大量归档时逐文件全量重写；无变更则不落盘
func (m *Module) sweepOnce(now time.Time, archiveTTL time.Duration, deleteTTL time.Duration, high int, low int) error {
	changed := false //本轮是否发生归档/删除，无变更则跳过末尾落盘

	//1.归档：active且超过T1未访问（tmp/临时产物不参与淘汰）
	//读取不持fpMu跨越核心操作（archiveTo内部取archMu→fpMu，外持fpMu会死锁），
	//改为持fpMu整体值拷贝得到一致性快照后再决策
	for _, item := range m.Local.FPS.Items() {
		m.Local.fpMu.Lock()
		lfp := *item.(*eFileFP) //整体值拷贝：Hosts头与time.Time多字字段均在锁内读取（Hosts背挂数组只被整体替换不被原地改写）
		m.Local.fpMu.Unlock()
		if isTmpArtifact(lfp.Path) {
			continue
		}
		if shouldArchive(now, &lfp, archiveTTL) {
			if err := m.Local.archiveTo(lfp.Path); err != nil {
				hydra.G.Log().Warn("nfs.archive.err", lfp.Path, err)
			} else {
				changed = true
			}
		}
	}

	//2.删除候选：archived且超过T2，按最后访问时间从旧到新（候选用快照拷贝，非活指针）
	candidates := make([]*eFileFP, 0, 8)
	for _, item := range m.Local.FPS.Items() {
		m.Local.fpMu.Lock()
		lfp := *item.(*eFileFP) //同上：锁内整体值拷贝
		m.Local.fpMu.Unlock()
		if shouldDelete(now, &lfp, deleteTTL) {
			candidates = append(candidates, &lfp)
		}
	}
	if len(candidates) > 0 {
		sort.Slice(candidates, func(i, j int) bool {
			return candidates[i].GetATime().Before(candidates[j].GetATime())
		})

		//集群语义（已知限制）：删除仅在本节点生效，不做tombstone广播；
		//对端仍持有的文件会在后续集群查询中被重新拉回（churn周期≈T1+T2）。
		//多节点部署下EnableEvict的语义 = 各节点独立按自身磁盘压力淘汰。

		//3.磁盘无压力不删；有压力则删到低水位为止
		used, err := diskUsageFn(m.c.Local)
		if err != nil {
			return err
		}
		if used >= high {
			hydra.G.Log().Infof("nfs.evict 磁盘使用率%d%%≥%d%%，开始淘汰%d个候选文件", used, high, len(candidates))
			for _, fp := range candidates {
				//deleteArchivedTo内部持archMu重查活状态，关闭快照与删除间的TOCTOU
				if err := m.Local.deleteArchivedTo(fp.Path); err != nil {
					hydra.G.Log().Debug("nfs.evict.delete.err", fp.Path, err)
					continue
				}
				changed = true
				//文件已删，历史版本一并清理（尽力而为：失败不影响淘汰）
				m.history.Remove(fp.Path)
				used2, err := diskUsageFn(m.c.Local)
				if err != nil {
					//中途查询失败：保守起见停止本轮淘汰（已删的保持删除，剩余留下轮）
					hydra.G.Log().Debug("nfs.evict.usage.err", err)
					break
				}
				if used2 <= low {
					break
				}
			}
		}
	}

	//4.本轮无变更则跳过落盘（避免每tick全量marshal+重写.fp，fpMu在Get/Touch热路径上）
	if !changed {
		return nil
	}
	return m.Local.FPWrite(m.Local.FPS.Items())
}
