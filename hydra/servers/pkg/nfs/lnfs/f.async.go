package lnfs

import (
	"time"

	"github.com/micro-plat/lib4go/concurrent/cmap"
)

//async 异步处理任务
type async struct {
	remoting       *remoting
	local          *local
	reportChan     chan struct{}
	downloadChan   chan *eFileFP
	queryChan      chan struct{}
	reportList     cmap.ConcurrentMap
	done           bool
	reportExit     bool
	downloadExit   bool
	maxGocoroutine int
}

func newAsync(l *local, r *remoting) *async {
	m := &async{
		remoting:       r,
		local:          l,
		reportChan:     make(chan struct{}),
		downloadChan:   make(chan *eFileFP, 10000),
		queryChan:      make(chan struct{}, 1),
		maxGocoroutine: 10,
		reportList:     cmap.New(36),
	}
	go m.loopReport()
	go m.loopQuery()
	for i := 0; i < m.maxGocoroutine; i++ {
		go m.loopDownload()
	}
	return m
}

//DoReport 上报指纹信息
func (m *async) DoReport(f EFileFPLists) {
	if len(f) == 0 || m.done {
		return
	}
	for k, v := range f {
		mv, ok := m.reportList.Get(k)
		if ok {
			nv := mv.(*eFileFP)
			//reportList中的指针可能即FPS在册指针，变异须与FPWrite序列化互斥
			m.local.fpMu.Lock()
			nv.MergeHosts(v.Hosts...)
			m.local.fpMu.Unlock()
			m.reportList.Set(k, nv)
			continue
		}
		m.reportList.Set(k, v)
	}
}

//DoQuery 执行远程服务查询
func (m *async) DoQuery() {
	if m.done {
		return
	}
	select {
	case m.queryChan <- struct{}{}:
	default:
	}
}

//DoDownload 下载文件
func (m *async) DoDownload(f *eFileFP) {
	if m.done {
		return
	}
	m.downloadChan <- f
}

func (m *async) loopReport() {
	tk := time.Tick(time.Millisecond * 30)
	for {
		select {
		case <-m.reportChan:
			return
		case <-tk:
			list := m.reportList.PopAll()
			nlist := make(EFileFPLists)
			for k, v := range list {
				nlist[k] = v.(*eFileFP)
			}
			if len(nlist) > 0 {
				//序列化前加锁深拷贝：reportList持有的是FPS在册活动指针，
				//锁外types.ToJSON与Touch/MergeHosts等变异存在撕裂竞态，且污染会被对端合并持久化
				m.local.fpMu.Lock()
				snap := make(EFileFPLists, len(nlist))
				for k, v := range nlist {
					c := *v
					c.Hosts = append([]string(nil), v.Hosts...)
					snap[k] = &c
				}
				m.local.fpMu.Unlock()
				m.remoting.Report(snap)
			}
		}
	}
}

//loopReport 循环处理上报
func (m *async) loopQuery() {
	for {
		select {
		case _, ok := <-m.queryChan:
			if !ok {
				return
			}

			//查询远程服务器列表
			mp, err := m.remoting.Query()
			if err != nil {
				go func() {
					time.Sleep(time.Second * 60)
					m.DoQuery()
				}()
				continue
			}
			//结合外部传入，与当前服务器，进行整体合并，并进行通知
			mp.Merge(m.local.GetFPs())
			m.DoReport(mp) //?应该包含自己
		}
	}
}

//loopDownload  循环处理下载
func (m *async) loopDownload() {
	for {
		select {
		case f, ok := <-m.downloadChan:
			if !ok {
				return
			}
			//本地已有且版本不低于远端才跳过（本地为旧版本时需拉取覆盖；双方0版本=存量文件，与原Has行为等价）
			if fx, ok := m.local.GetFP(f.Path); ok && fx.Version >= f.Version {
				continue
			}
			//从远程拉取文件
			buff, err := m.remoting.Pull(f)
			if err != nil {
				go func() {
					time.Sleep(time.Second * 60)
					m.DoDownload(f) //出错自动下载
				}()
				continue
			}
			//拉取期间本地可能已被并发Replace成更新版本（网络窗口可达秒级）——落盘前复核，
			//避免远端旧内容覆盖本地新内容；此时本地自会经report周期传播，无需处理
			if fx, ok := m.local.GetFP(f.Path); ok && fx.Version >= f.Version {
				continue
			}
			fx, err := m.local.SaveFile(f.Path, buff, f.Hosts...)
			if err != nil {
				go func() {
					time.Sleep(time.Second * 60)
					m.DoDownload(f) //出错自动下载
				}()
				continue
			}
			//保留远端版本号（SaveFile重建指纹会清零，否则下轮Merge又判定远端更新重复下载）；
			//fx即FPS在册活指针，变异持fpMu与FPWrite序列化/Touch互斥
			m.local.fpMu.Lock()
			fx.Version = f.Version
			m.local.fpMu.Unlock()
			m.local.markDirty() //版本回写后标记落盘：不等30s去抖/check()，缩小崩溃后版本回退窗口
			m.DoReport(fx.GetMAP())
		}
	}
}

//Close 关闭任务
func (m *async) Close() error {
	m.done = true
	close(m.reportChan)
	close(m.downloadChan)
	close(m.queryChan)
	return nil
}
