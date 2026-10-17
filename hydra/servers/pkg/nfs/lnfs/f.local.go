package lnfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/micro-plat/hydra"
	"github.com/micro-plat/lib4go/concurrent/cmap"
)

//local 本地文件管理
type local struct {
	path        string
	fpPath      string
	currentAddr string
	FPS         cmap.ConcurrentMap
	once        sync.Once
	fsWatcher   *fsnotify.Watcher
	init        bool
	nfsChecker  sync.WaitGroup
	dirs        cmap.ConcurrentMap
	excludes    []string
	includes    []string
	wlock      sync.RWMutex
	//fpMu保护FPWrite序列化与eFileFP字段变异互斥（所有pointee变更须持此锁）
	fpMu sync.Mutex
	//archMu串行化归档/恢复/删除的检查与执行，防互斥操作交错删除活动条目
	archMu    sync.Mutex
	lockValue int32
	done       bool
	access     accessTracker
}

//newLocal 构建本地处理服务
func newLocal(path string, excludes []string, includes []string) *local {
	l := &local{
		FPS:       cmap.New(8),
		dirs:      cmap.New(4),
		excludes:  excludes,
		includes:  includes,
		path:      path,
		lockValue: 0,
		init:      true,
		fpPath:    filepath.Join(path, ".fp"),
	}
	l.nfsChecker.Add(1)
	l.fsWatcher, _ = fsnotify.NewWatcher()
	l.fsWatcher.Add(path)
	go l.loopWatch()
	l.startAccessFlusher()
	return l
}
func (l *local) loopWatch() {
	if l.fsWatcher == nil {
		return
	}
	for {
		select {
		case ev, ok := <-l.fsWatcher.Events:
			if !ok {
				return
			}
			l.wlock.RLock()
			done := l.done
			l.wlock.RUnlock()
			if done {
				return
			}
			if strings.HasPrefix(filepath.Base(ev.Name), ".") {
				continue
			}
			if ev.Op&fsnotify.Create == fsnotify.Create ||
				ev.Op&fsnotify.Remove == fsnotify.Remove ||
				ev.Op&fsnotify.Rename == fsnotify.Rename {

				if err := l.check(); err != nil {
					hydra.G.Log().Debug("check.err", err)
				}
			}

		}
	}
}

//Update 更新配置数据
func (l *local) Update(currentAddr string) {
	needCheck := l.currentAddr != currentAddr
	l.currentAddr = currentAddr
	l.fpPath = filepath.Join(l.path, ".fp")
	if !needCheck {
		return
	}
	if err := l.check(); err != nil {
		hydra.G.Log().Debug("check.err", err)
	}
	return
}

//Merge 合并到本地列表
func (l *local) Merge(list EFileFPLists) (reports EFileFPLists, download EFileFPLists, err error) {
	reports = make(EFileFPLists, 10)
	download = make(EFileFPLists, 10)
	for _, fp := range list {
		//键防御性归一：混版本集群中旧版Windows节点上报的反斜杠键转为斜杠再比对
		//（远端消息反序列化产物，非共享pointee，无锁变更与下方fp.MergeHosts同约定）
		fp.Path = filepath.ToSlash(fp.Path)
		nlk, ok := l.FPS.Get(fp.Path)
		if !ok {
			download[fp.Path] = fp
			continue
		}
		lk := nlk.(*eFileFP)
		//内容版本比较：远端版本较新则拉取内容；本地较新则上报让对方来拉取
		//（Version仅Replace递增；双方为0=存量文件→不比较内容，走原有Hosts合并，生产行为不变）
		//lk.Version持fpMu快照读取：Replace在fpMu内递增，对齐"lk.Hosts读取须与lk变异同锁"的
		//既有约定；不加锁虽在64位平台对齐读写不撕裂，但读到旧值会在本地较新分支漏报（至多延迟一个同步周期，自愈）
		l.fpMu.Lock()
		lkVer := lk.Version
		l.fpMu.Unlock()
		if fp.Version > lkVer {
			download[fp.Path] = fp
			continue
		}
		if lkVer > fp.Version {
			reports[lk.Path] = lk
			continue
		}
		v0 := fp.MergeHosts(l.currentAddr)
		l.fpMu.Lock()
		v1 := lk.MergeHosts(fp.Hosts...)
		v2 := fp.MergeHosts(lk.Hosts...) //lk.Hosts读取须与lk变异同锁
		l.fpMu.Unlock()
		if v0 || v1 || v2 {
			reports[fp.Path] = fp
		}
	}
	if len(reports) > 0 {
		err = l.FPWrite(l.FPS.Items())
	}
	return reports, download, err
}

//Open 读取文件
func (l *local) Open(name string) (fs.File, error) {
	return os.Open(filepath.Join(l.path, name))
}

//Close 将缓存数据写入本地文件
func (l *local) Close() error {
	l.once.Do(func() {
		l.wlock.Lock()
		l.done = true
		if l.fsWatcher != nil {
			l.fsWatcher.Close()
		}
		l.wlock.Unlock()
		//等待进行中的check完成，避免其FPWrite在关闭后重建.fp
		for atomic.LoadInt32(&l.lockValue) != 0 {
			time.Sleep(time.Millisecond)
		}
		//关闭前将脏访问时间落盘
		if err := l.flushFP(); err != nil {
			hydra.G.Log().Debug("nfs.close.flushfp.err", err)
		}
		//不清空FPS：Close后迟到的flusher仍可能写.fp，清空会导致写出空元数据；对象已废弃无需主动清理
	})
	return nil
}

//check 处理本地文件与指纹不一致，以文件为准
func (l *local) check() error {
	//只允许一个协程执行检查任务
	if !atomic.CompareAndSwapInt32(&l.lockValue, 0, 1) {
		return nil
	}
	//添加等待任务，完成后结束任务，并释放任务数
	l.nfsChecker.Add(1)
	defer atomic.CompareAndSwapInt32(&l.lockValue, 1, 0)
	defer l.nfsChecker.Done()
	defer func() {
		if l.init {
			l.init = false
			l.nfsChecker.Done()
		}
	}()

	//读取本地指纹
	fps, err := l.FPRead()
	if err != nil {
		return err
	}

	//存量键迁移：旧版本在Windows上写入的反斜杠键统一为斜杠形式（一文件一键，版本管理前提）
	//fps是FPRead新反序列化的值，尚未Set进FPS被其他协程共享，无需fpMu
	//用ReplaceAll而非ToSlash：ToSlash在Linux上为恒等会使迁移失效，ReplaceAll两平台行为一致
	for key, fp := range fps {
		if !strings.Contains(key, `\`) {
			continue
		}
		//运行中进程的FPS可能仍持有旧反斜杠键（迁移上线前已加载的存量条目）：
		//一并移除，否则末尾FPWrite(l.FPS.Items())会把旧键重新写回.fp，迁移永不收敛
		//（GetFP查不到斜杠键→ensureActive不触发，归档文件不可达）；斜杠键条目由下方对账循环统一Set进FPS
		l.FPS.Remove(key)
		nkey := strings.ReplaceAll(key, `\`, "/")
		if _, ok := fps[nkey]; ok {
			//斜杠键已存在（双键并存期的冲突条目）：丢弃旧键条目，保留斜杠键条目
			hydra.G.Log().Debug("nfs.fp.key.migrate.conflict", key, nkey)
			delete(fps, key)
			continue
		}
		fp.Path = nkey
		fps[nkey] = fp
		delete(fps, key)
	}

	//获取本地文件列表
	lst, dirs, err := l.FList(l.path)
	if err != nil {
		return err
	}
	//处理不一致数据
	for _, entity := range lst {
		fp := &eFileFP{
			Path:    entity.Path,
			Name:    entity.Name,
			Size:    entity.Size,
			ModTime: entity.ModTime,
			Hosts:   []string{l.currentAddr},
		}
		if iv, ok := l.FPS.Get(entity.Path); ok {
			v := iv.(*eFileFP)
			//活指针字段拷贝须持fpMu，与归档/恢复/Touch的点内变异互斥
			l.fpMu.Lock()
			fp.ATime, fp.AArchTime, fp.Status, fp.Version = v.ATime, v.AArchTime, v.Status, v.Version
			fp.MergeHosts(v.Hosts...)
			l.fpMu.Unlock()
		} else if v, ok := fps[entity.Path]; ok {
			fp.ATime, fp.AArchTime, fp.Status, fp.Version = v.ATime, v.AArchTime, v.Status, v.Version
			fp.MergeHosts(v.Hosts...)
		}
		l.FPS.Set(entity.Path, fp)
	}

	lstMap := lst.GetMap()
	for _, fp := range fps {
		if !inScan(lstMap, fp.Path) && !fp.IsArchived() {
			//归档条目保护：内存FPS最新状态优先（归档后、持久化前的窗口期）
			if v, ok := l.FPS.Get(fp.Path); ok && v.(*eFileFP).IsArchived() {
				continue
			}
			//冷存区存在物理文件：持久化失败/崩溃自愈，保留条目并重建为归档态
			if _, err := os.Stat(l.ArchPath(fp.Path)); err == nil {
				fp.Status = FileStatusArchived
				if fp.AArchTime.IsZero() {
					fp.AArchTime = time.Now()
				}
				l.FPS.Set(fp.Path, fp)
				continue
			}
			delete(fps, fp.Path)
			l.FPS.Remove(fp.Path)
			continue
		}
		//归档条目的常态（工作区无文件）：重启后FPS为空，归档条目须从.fp恢复；
		//否则末尾FPWrite(l.FPS.Items())只写出FPS现有条目，会把归档元数据（Status/Version/ATime/Hosts）
		//从.fp抹掉，归档文件对Query/Get/淘汰不可见，冷存物理文件悬空无引用
		//内存已有同键且亦为归档态时以内存为准（归档后未持久化窗口，内存较.fp新）
		if fp.IsArchived() && !inScan(lstMap, fp.Path) {
			if v, ok := l.FPS.Get(fp.Path); ok && v.(*eFileFP).IsArchived() {
				continue
			}
			//并发删除竞态：check开头的FPRead快照后，DeleteArchived/sweep可能已删除条目与冷存物理文件，
			//物理文件不存在时不得复活僵尸条目（跳过，由末尾FPWrite自然清理出.fp）
			if _, err := os.Stat(l.ArchPath(fp.Path)); err != nil {
				continue
			}
			l.FPS.Set(fp.Path, fp)
			continue
		}
		//僵尸归档自愈：条目记归档但工作区已存在且冷存区物理消失（崩溃窗口/旧快照覆盖）→恢复为active
		if fp.IsArchived() && inScan(lstMap, fp.Path) {
			if _, err := os.Stat(l.ArchPath(fp.Path)); err != nil {
				if iv, ok := l.FPS.Get(fp.Path); ok {
					v := iv.(*eFileFP)
					l.fpMu.Lock()
					v.Status = FileStatusActive
					v.AArchTime = time.Time{}
					l.fpMu.Unlock()
				}
			}
		}
	}

	//冷存收养：物理存在但FPS/.fp均无条目的冷存文件，重建为归档条目
	//（.fp元数据整体丢失的事故自愈，恢复透明访问能力；幂等，仅填缺失键）
	if n, aerr := l.adoptArchived(); aerr != nil {
		return aerr
	} else if n > 0 {
		hydra.G.Log().Infof("nfs.archive.adopt 冷存区孤儿文件收养%d个（.fp元数据丢失自愈）", n)
	}

	//更新数据
	l.dirs.Clear()
	l.dirs.MSet(dirs.GetMap())
	if err := l.FPWrite(l.FPS.Items()); err != nil {
		return err
	}
	//check已全量落盘，清掉脏标志避免flusher多余写一次
	atomic.StoreInt32(&l.access.dirty, 0)
	return nil
}

//inScan 判断.fp条目路径是否命中磁盘扫描清单（.fp键为斜杠，扫描键为OS分隔符，两种形态都查）
func inScan(lstMap map[string]*eFileEntity, p string) bool {
	if _, ok := lstMap[p]; ok {
		return true
	}
	_, ok := lstMap[filepath.FromSlash(p)]
	return ok
}
