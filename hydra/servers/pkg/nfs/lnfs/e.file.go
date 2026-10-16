package lnfs

import (
	"time"

	"github.com/micro-plat/lib4go/types"
)

type EFileFPLists map[string]*eFileFP

func (e EFileFPLists) Merge(list EFileFPLists) {
	for k, v := range list {
		if _, ok := e[k]; !ok {
			e[k] = v
			continue
		}
		e[k].MergeHosts(v.Hosts...)
	}
}

//GetAlives 获取可用于通知所有alive的tp列表
func (e EFileFPLists) GetAlives(allAliveHosts []string) map[string]EFileFPLists {
	if len(e) == 0 {
		return nil
	}
	list := make(map[string]EFileFPLists, len(allAliveHosts))
	for _, v := range allAliveHosts {
		list[v] = e
	}
	return list
}

const (
	FileStatusActive   = "active"   //工作区（零值视为active，兼容旧.fp）
	FileStatusArchived = "archived" //冷存区
)

//eRomotingFileFP 远程文件清单
type eFileFP struct {
	Path string `json:"path,omitempty" valid:"required" `

	Name string `json:"name,omitempty" valid:"required"`

	ModTime time.Time `json:"modTime,omitempty" valid:"required"`

	// CRC64 uint64   `json:"crc64,omitempty" valid:"required" `
	Hosts []string `json:"hosts,omitempty" valid:"required" `

	//文件大小
	Size int64 `json:"size,omitempty"`

	//文件状态：""/active=工作区, archived=冷存区（文件淘汰用）
	Status string `json:"status,omitempty"`

	//最近访问时间（零值以ModTime兜底）
	ATime time.Time `json:"atime,omitempty"`

	//进入冷存区时间
	AArchTime time.Time `json:"aarch,omitempty"`

	//内容版本号：仅Replace递增，集群内容同步比较用
	//（不能用ModTime比较：各节点拉取落盘的mtime=各自下载时刻，会无限互拉）
	//零值=从未替换过的存量文件，零版本对零版本永不触发内容同步
	Version int64 `json:"version,omitempty"`
}

//eFileEntity 文件实体
type eFileEntity struct {
	Path    string    `json:"path,omitempty" valid:"required"`
	ModTime time.Time `json:"modTime,omitempty" valid:"required"`
	Name    string    `json:"name,omitempty" valid:"required"`
	Size    int64     `json:"buffer,omitempty" valid:"required"`
}

type eFileEntityList []*eFileEntity

func (l eFileEntityList) GetMap() map[string]*eFileEntity {
	mp := make(map[string]*eFileEntity)
	for _, v := range l {
		mp[v.Path] = v
	}
	return mp
}

//MergeHosts 合并hosts
func (e *eFileFP) MergeHosts(hosts ...string) bool {
	hasChange := false
	mp := make(map[string]interface{})
	nhost := make([]string, 0, len(hosts)+len(e.Hosts))
	for _, h := range e.Hosts {
		if _, ok := mp[h]; !ok && h != "" && h != ":" {
			mp[h] = 0
			nhost = append(nhost, h)
		}
	}

	for _, h := range hosts {
		if _, ok := mp[h]; !ok && h != "" && h != ":" {
			mp[h] = 0
			nhost = append(nhost, h)
			hasChange = true
		}
	}
	e.Hosts = nhost
	return hasChange
}

//GetAliveHost 根据传入的Hosts检查所有hosts,只有在传入列表的才是可用的
func (e *eFileFP) GetAliveHost(aliveHosts ...string) []string {
	mp := make(map[string]interface{})
	nhost := make([]string, 0, len(aliveHosts)+len(e.Hosts))
	for _, h := range aliveHosts {
		if _, ok := mp[h]; !ok {
			mp[h] = 0
		}
	}
	for _, h := range e.Hosts {
		if _, ok := mp[h]; ok && h != "" {
			nhost = append(nhost, h)
		}
	}
	return nhost
}

func (e *eFileFP) Has(host string) bool {
	for _, h := range e.Hosts {
		if h == host {
			return true
		}
	}
	return false
}
func (e *eFileFP) String() string {
	return types.ToJSON(e)
}
func (e *eFileFP) GetMAP() EFileFPLists {
	return map[string]*eFileFP{
		e.Path: e,
	}
}

//GetATime 获取访问时间，零值时以ModTime兜底
func (e *eFileFP) GetATime() time.Time {
	if e.ATime.IsZero() {
		return e.ModTime
	}
	return e.ATime
}

//IsArchived 是否已归档
func (e *eFileFP) IsArchived() bool {
	return e.Status == FileStatusArchived
}
