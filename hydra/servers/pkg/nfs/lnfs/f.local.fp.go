package lnfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/micro-plat/hydra"
)

// FPHas 本地是否存在文件
func (l *local) Has(name string) bool {
	return l.FPS.Has(name)
}

// GetFP 获以FP配置
func (l *local) GetFP(name string) (*eFileFP, bool) {
	if fx, ok := l.FPS.Get(name); ok {
		f := fx.(*eFileFP)
		return f, true
	}
	return nil, false
}

// GetFPs 获以FP列表
func (l *local) GetFPs() EFileFPLists {
	//检查是否正在初始化，如果是则等待初始化完成
	if l.init {
		l.nfsChecker.Wait()
	}
	list := make(EFileFPLists)
	for k, v := range l.FPS.Items() {
		list[k] = v.(*eFileFP)
	}
	return list
}

// FPWrite 写入本地文件
//串行化所有.fp写入：去抖flusher/check/Merge/SaveFile等并发调用时避免交错写坏JSON
func (l *local) FPWrite(content interface{}) error {
	l.fpMu.Lock()
	defer l.fpMu.Unlock()
	buff, err := json.Marshal(content)
	if err != nil {
		return err
	}
	_, s := os.Stat(l.path)
	if os.IsNotExist(s) {
		os.MkdirAll(l.path, 0777)
	}
	//原子落盘：先写临时文件再rename顶替，进程被杀至多留下.tmp残骸而不损坏.fp
	//（rename在Windows/Linux上均可原子顶替已存在的目标文件）
	tmp := l.fpPath + ".tmp"
	if err := os.WriteFile(tmp, buff, 0666); err != nil {
		return err
	}
	//Windows下目标文件可能被杀软/索引器瞬时持有，rename报共享冲突（Access denied），
	//短暂重试规避；Linux的rename原子顶替无此问题，失败立即返回
	var rerr error
	for i := 0; i < 3; i++ {
		if rerr = os.Rename(tmp, l.fpPath); rerr == nil {
			return nil
		}
		if runtime.GOOS != "windows" {
			return rerr
		}
		time.Sleep(10 * time.Millisecond)
	}
	return rerr
}

// FPRead 读取指纹信息
func (l *local) FPRead() (EFileFPLists, error) {
	list := make(EFileFPLists)
	buff, err := os.ReadFile(l.fpPath)
	if os.IsNotExist(err) {
		return list, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取%s失败%w", l.fpPath, err)
	}
	if len(buff) == 0 {
		return list, nil
	}
	if err := json.Unmarshal(buff, &list); err != nil {
		//损坏隔离：改名保留现场后按空表重建。若直接报错会让check()每轮早退，
		//FPS永远为空（模块"变砖"）；条目由工作区扫描与冷存收养按磁盘事实兜底恢复
		backup := fmt.Sprintf("%s.corrupt.%d", l.fpPath, time.Now().UnixNano())
		if rerr := os.Rename(l.fpPath, backup); rerr != nil {
			return nil, fmt.Errorf("指纹文件损坏且隔离失败:%w(源错误:%v)", rerr, err)
		}
		hydra.G.Log().Errorf("nfs.fp.corrupt 指纹文件损坏已隔离: %s -> %s err:%v", l.fpPath, backup, err)
		pruneCorruptBackups(l.fpPath)
		return make(EFileFPLists), nil
	}
	return list, nil
}

//pruneCorruptBackups 清理历史隔离备份，仅保留最近2份
//（反复损坏/隔离竞态事件不应在本就关注磁盘的模块里无界累积隐藏文件）
func pruneCorruptBackups(fpPath string) {
	old, err := filepath.Glob(fpPath + ".corrupt.*")
	if err != nil || len(old) <= 2 {
		return
	}
	sort.Strings(old) //备份名含UnixNano，字典序即时序
	for _, f := range old[:len(old)-2] {
		os.Remove(f)
	}
}
