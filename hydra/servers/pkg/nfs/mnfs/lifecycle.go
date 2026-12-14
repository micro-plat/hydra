package mnfs

import (
	"database/sql"
	"time"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/internal"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
)

const sweepBatch = 500 //单轮每阶段处理上限（防长事务/长占锁）

//touchLoop 访问时间批量落盘（30s 去抖）
func (m *Module) touchLoop() {
	defer m.wg.Done()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.doneCh:
			return
		case <-t.C:
			m.mt.FlushTouches()
		}
	}
}

//sweeperLoop 生命周期清扫主循环（EvictInterval 秒）
func (m *Module) sweeperLoop() {
	defer m.wg.Done()
	t := time.NewTicker(time.Duration(m.c.EvictInterval) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.doneCh:
			return
		case <-t.C:
			m.sweepOnce()
		}
	}
}

//sweepOnce 单轮清扫：T1归档 → T2回收 → T3清除 → 高水位 → 墓碑GC → 对端维护
func (m *Module) sweepOnce() {
	defer func() {
		if r := recover(); r != nil {
			hydra.G.Log().Errorf("nfs.sweep.panic %v", r)
		}
	}()
	if m.c.EnableEvict {
		m.sweepArchive()
		m.sweepRecycle()
	}
	m.sweepPurge()
	m.sweepWatermark()
	m.sweepTombGC()
	m.sweepPeers()
}

//sweepArchive T1：超时未访问的活跃文件归档（模式一 T1v / 零散+存量 T1s；模式二结构性豁免）
func (m *Module) sweepArchive() {
	rows, err := m.mt.ArchiveCandidates(m.c.ArchiveAfter*3600, m.c.ArchiveAfterVer*3600, sweepBatch)
	if err != nil {
		hydra.G.Log().Warn("nfs.sweep.archive.err", err)
		return
	}
	for _, row := range rows {
		if err := m.archiveRow(row, "t1"); err != nil {
			hydra.G.Log().Warn("nfs.archive.err", row.Path, err)
		}
	}
}

//sweepRecycle T2：归档期满转入回收站（不写墓碑——确定性淘汰各节点自行得出；墓碑在 T3 清除时写）
func (m *Module) sweepRecycle() {
	rows, err := m.mt.RecycleCandidates(m.c.RecycleAfter*3600, m.c.RecycleAfterVer*3600, sweepBatch)
	if err != nil {
		hydra.G.Log().Warn("nfs.sweep.recycle.err", err)
		return
	}
	for _, row := range rows {
		if err := m.recycleRow(row, "t2"); err != nil {
			hydra.G.Log().Warn("nfs.recycle.err", row.Path, err)
		}
	}
}

//recycleRow 行转回收：冷存区→回收区 + 状态迁移 + 事件/同步
func (m *Module) recycleRow(row *meta.FileRow, reason string) error {
	if err := m.st.Move(archiveKey(row.Mode, row.Path), recycleKey(row.Mode, row.Path)); err != nil {
		return err
	}
	return m.mt.WithTx(func(tx *sql.Tx) error {
		changed, err := meta.UpdateStatus(tx, row.Path, meta.StatusArchived, meta.StatusRecycled)
		if err != nil {
			return err
		}
		if !changed {
			return nil //并发方已迁移：目标态已达成，不重复记事件/同步
		}
		if err := meta.AddEvent(tx, row.Path, "recycle", "", reason); err != nil {
			return err
		}
		return meta.AppendSync(tx, row.Path, "delete")
	})
}

//sweepPurge T3：回收期满物理清除 + 删行 + 写墓碑（防对端复活；业务删除的墓碑已在回收时写，不覆盖）
func (m *Module) sweepPurge() {
	rows, err := m.mt.PurgeCandidates(m.c.PurgeAfter*3600, sweepBatch)
	if err != nil {
		hydra.G.Log().Warn("nfs.sweep.purge.err", err)
		return
	}
	for _, row := range rows {
		if err := m.purgeRow(row, "t3"); err != nil {
			hydra.G.Log().Warn("nfs.purge.err", row.Path, err)
		}
	}
}

//purgeRow 单行物理清除（T3 到期与高水位①共用）
func (m *Module) purgeRow(row *meta.FileRow, reason string) error {
	if err := m.st.Delete(recycleKey(row.Mode, row.Path)); err != nil {
		return err
	}
	if m.hist != nil {
		m.hist.Remove(row.Path)
	}
	return m.mt.WithTx(func(tx *sql.Tx) error {
		deleted, err := meta.DeleteFileInStatus(tx, row.Path, meta.StatusRecycled)
		if err != nil {
			return err
		}
		if !deleted {
			//行已被并发方迁移/清除：恢复者接管行与物理（勿删，见 DeleteFileInStatus 注释）、
			//清除胜者（双模块共库/并发清扫）负责碑与流水、Rebuild 丢失的回收行由对端各自
			//走完 T2→T3 收敛（对端回收行按自身 stage_time 到期，墓碑在对端 T3 时落地）——均不重复
			return nil
		}
		//墓碑：业务删除场景已存在（沿用原 purge_after）；时间淘汰场景此刻补写。
		//GetTomb 无墓碑返回 nil 指针（判空即"无碑"）；出错必须中止——误判无碑会把
		//业务墓碑按新值覆盖，违反"沿用原 purge_after"契约
		old, _, gerr := m.mt.GetTomb(row.Path)
		if gerr != nil {
			return gerr
		}
		if old == nil {
			tomb := &meta.TombRow{
				Path:       row.Path,
				Mode:       row.Mode,
				FileID:     row.FileID,
				TombTime:   meta.Now(),
				ContentVer: row.ContentVer,
				PurgeAfter: meta.Now() + m.c.PurgeAfter*3600 + 2*m.c.SyncInterval,
			}
			if err := meta.UpsertTomb(tx, tomb); err != nil {
				return err
			}
		}
		if err := meta.AddEvent(tx, row.Path, "purge", "", reason); err != nil {
			return err
		}
		return meta.AppendSync(tx, row.Path, "purge")
	})
}

//sweepWatermark 磁盘高水位泄压（仅含本地层后端：本地/冷热分层；①清回收站 ②最老归档提前入回收 ③最久活跃提前归档）
//
//模式二结构性豁免（D16）：②③查询已按 mode IN (0,1) 过滤。
//冷热分层下③提前归档=跨层搬运真实释放热层盘（纯本地同盘搬运不释空间，仅转移区）。
func (m *Module) sweepWatermark() {
	if !m.c.EnableEvict {
		return
	}
	root, ok := m.st.LocalRoot()
	if !ok {
		return //纯云后端无本地盘压概念
	}
	usage := func() int {
		pct, err := internal.DiskUsage(root)
		if err != nil {
			return 0
		}
		return pct
	}
	if usage() < int(m.c.DiskHighWatermark) {
		return
	}
	hydra.G.Log().Warnf("nfs.watermark.high 磁盘水位超限，启动泄压 high=%d%% low=%d%%",
		m.c.DiskHighWatermark, m.c.DiskLowWatermark)
	low := int(m.c.DiskLowWatermark)

	//①清空回收站（最老优先，T3 未满也清）；轮次上限+无进展即断，防持续失败时自旋卡死清扫协程
	for i := 0; usage() > low && i < 200; i++ {
		rows, err := m.mt.OldestRecycled(50)
		if err != nil || len(rows) == 0 {
			break
		}
		progress := false
		for _, row := range rows {
			if err := m.purgeRow(row, "watermark-purge"); err != nil {
				hydra.G.Log().Warn("nfs.watermark.purge.err", row.Path, err)
			} else {
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	//②最老归档提前入回收
	for i := 0; usage() > low && i < 200; i++ {
		rows, err := m.mt.OldestArchived(50)
		if err != nil || len(rows) == 0 {
			break
		}
		progress := false
		for _, row := range rows {
			if err := m.recycleRow(row, "watermark-recycle"); err != nil {
				hydra.G.Log().Warn("nfs.watermark.recycle.err", row.Path, err)
			} else {
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	//③最久未访问提前归档
	for i := 0; usage() > low && i < 200; i++ {
		rows, err := m.mt.OldestActive(50)
		if err != nil || len(rows) == 0 {
			break
		}
		progress := false
		for _, row := range rows {
			if err := m.archiveRow(row, "watermark-archive"); err != nil {
				hydra.G.Log().Warn("nfs.watermark.archive.err", row.Path, err)
			} else {
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	hydra.G.Log().Warnf("nfs.watermark.done 泄压完成 当前=%d%%", usage())
}

//sweepTombGC 墓碑确认制 GC（D18）：purge_after 到期 且 全体对端 ack 越过该路径删除水位
func (m *Module) sweepTombGC() {
	tombs, err := m.mt.TombsDueGC(meta.Now())
	if err != nil {
		hydra.G.Log().Warn("nfs.sweep.tombgc.err", err)
		return
	}
	if len(tombs) == 0 {
		return
	}
	minAck, hasPeers, err := m.mt.MinPeerAck()
	if err != nil {
		return
	}
	for _, t := range tombs {
		if hasPeers {
			pathID, err := m.mt.MaxSyncIDForPath(t.Path)
			if err != nil || minAck < pathID {
				continue //尚有对端未确认
			}
		}
		//无对端=单机：到期即可清
		if err := m.mt.WithTx(func(tx *sql.Tx) error {
			if err := meta.DeleteTomb(tx, t.Path); err != nil {
				return err
			}
			return meta.AddEvent(tx, t.Path, "tomb-gc", "", "")
		}); err != nil {
			hydra.G.Log().Warn("nfs.tombgc.err", t.Path, err)
		}
	}
}

//sweepPeers 对端维护：30天未回报逐出（告警）+ sync_log 水位裁剪
func (m *Module) sweepPeers() {
	stale, err := m.mt.StalePeers(meta.Now() - 30*24*3600)
	if err == nil {
		for _, p := range stale {
			hydra.G.Log().Warnf("nfs.peer.stale 逐出超期对端(需人工核查是否下线):%s last_ack=%d", p.Name, p.LastAck)
			_ = m.mt.RemovePeer(p.Name)
			_ = m.mt.WithTx(func(tx *sql.Tx) error {
				return meta.AddEvent(tx, "*", "peer-evict", "", p.Name)
			})
		}
	}
	//裁剪：保留最近1万条且不低于全体最小ack
	maxID, err := m.mt.MaxSyncID()
	if err != nil || maxID <= 0 {
		return
	}
	below := maxID - 10000
	if minAck, has, err := m.mt.MinPeerAck(); err == nil && has && minAck < below {
		below = minAck
	}
	if n, err := m.mt.TrimSync(below); err == nil && n > 0 {
		hydra.G.Log().Infof("nfs.sync.trim 裁剪同步流水 %d 条(至水位 %d)", n, below)
	}
}
