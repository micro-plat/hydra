package lnfs

import (
	"github.com/micro-plat/hydra"
)

//RestoreIfArchived 归档文件透明恢复：命中归档条目则移回工作区并刷新访问时间
//非归档/不存在返回false；恢复失败返回false（留给下次访问重试）
func (m *Module) RestoreIfArchived(name string) bool {
	fx, ok := m.Local.FPS.Get(name)
	if !ok {
		return false
	}
	fp := fx.(*eFileFP)
	//活指针的Status读取须持fpMu（点内变异互斥，锁序约定见f.local.go头部注释）
	m.Local.fpMu.Lock()
	archived := fp.IsArchived()
	m.Local.fpMu.Unlock()
	if !archived {
		return false
	}
	//Restore内部持archMu→fpMu，不得在持有fpMu时调用（锁序颠倒会死锁）
	if err := m.Local.Restore(name); err != nil {
		//恢复失败（如Windows下文件被占用）：留给下次访问重试
		hydra.G.Log().Warn("nfs.static.restore.err", name, err)
		return false
	}
	//恢复即一次访问：刷新ATime，否则旧值会让下一轮清扫立即重新归档（抖动）
	m.Local.Touch(name)
	return true
}
