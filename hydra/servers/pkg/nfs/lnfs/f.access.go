package lnfs

import (
	"sync/atomic"
	"time"

	"github.com/micro-plat/hydra"
)

//accessTracker 访问时间跟踪：内存即时更新，去抖持久化
type accessTracker struct {
	dirty int32
}

//Touch 更新文件最近访问时间（内存），标记待落盘
func (l *local) Touch(name string) {
	if fx, ok := l.FPS.Get(name); ok {
		fp := fx.(*eFileFP)
		l.fpMu.Lock()
		fp.ATime = time.Now()
		l.fpMu.Unlock()
		l.markDirty()
	}
}

func (l *local) markDirty() {
	atomic.StoreInt32(&l.access.dirty, 1)
}

//flushFP 脏数据落盘（去抖协程与清扫协程共用）
func (l *local) flushFP() error {
	if atomic.CompareAndSwapInt32(&l.access.dirty, 1, 0) {
		if err := l.FPWrite(l.FPS.Items()); err != nil {
			//写失败恢复脏标志，下个tick重试（与markDirty并发是幂等的）
			atomic.StoreInt32(&l.access.dirty, 1)
			return err
		}
	}
	return nil
}

//startAccessFlusher 每30秒落盘一次访问时间
func (l *local) startAccessFlusher() {
	go func() {
		tk := time.Tick(30 * time.Second)
		for range tk {
			l.wlock.RLock()
			done := l.done
			l.wlock.RUnlock()
			if done {
				return
			}
			if err := l.flushFP(); err != nil {
				hydra.G.Log().Debug("nfs.flushfp.err", err)
			}
		}
	}()
}
