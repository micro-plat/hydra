//Package mnfs 元数据驱动的 NFS 编排模块（设计 §7.3）
//
//取代 lnfs：store 物理原语 + meta SQLite 元数据 + 生命周期清扫 + 增量同步；
//三模式统一 files 表模型，历史版本冻结只读。
package mnfs

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/store"
)

//Module 元数据驱动 NFS 模块
type Module struct {
	c    *nfs.NFS
	st   store.Primitives
	mt   *meta.Meta
	hist *history //含本地层即启用（本地/冷热分层）；纯云后端为 nil（历史版本冻结，云上从未有过）

	syncer *syncer

	doneCh    chan struct{}
	closeOnce sync.Once
	done      atomic.Bool
	wg        sync.WaitGroup
}

//NewModule 构建模块：按配置构建存储后端并打开元数据库
func NewModule(c *nfs.NFS) (*Module, error) {
	if strings.HasPrefix(c.Local, "http://") || strings.HasPrefix(c.Local, "https://") {
		return nil, fmt.Errorf("http代理模式不支持元数据模块（由代理模块处理）")
	}
	st, err := newStore(c)
	if err != nil {
		return nil, err
	}
	return NewModuleWithStore(c, st)
}

//NewModuleWithStore 以给定后端构建模块（测试注入分层后端用）；
//所有权归模块——Close 时统一释放
func NewModuleWithStore(c *nfs.NFS, st store.Primitives) (*Module, error) {
	mt, err := meta.Open(metaDBPath(c, st))
	if err != nil {
		st.Close()
		return nil, err
	}
	m := &Module{c: c, st: st, mt: mt, doneCh: make(chan struct{})}
	if root, ok := st.LocalRoot(); ok {
		m.hist = newHistory(root)
	}
	if len(c.SyncPeers) > 0 {
		m.syncer = newSyncer(m)
	}
	return m, nil
}

//newStore 按配置构建存储后端（空=纯本地磁盘；OBS/aliyun-oss=冷热分层：
//工作区/nfs.db/.history 在本地热层保读速与静态直读，.archive/.recycle 搬至云冷层释盘）
func newStore(c *nfs.NFS) (store.Primitives, error) {
	switch strings.ToUpper(strings.TrimSpace(c.CloudNFS)) {
	case "", "LOCAL":
		return store.NewLocal(c.Local)
	case "OBS":
		//旧配置兼容：CloudNFS="OBS" 四件套原样（行为升级为冷热分层）
		cold, err := store.NewHuaweiOBS(c.AccessKey, c.SecretKey, c.Local, c.Endpoint)
		if err != nil {
			return nil, err
		}
		return store.NewTiered(hotRoot(c), cold)
	case "ALIYUN-OSS", "ALIYUN", "OSS":
		cold, err := store.NewAliyunOSS(c.Endpoint, c.AccessKey, c.SecretKey, c.Local)
		if err != nil {
			return nil, err
		}
		return store.NewTiered(hotRoot(c), cold)
	default:
		return nil, fmt.Errorf("不支持的NFS存储类型:%s", c.CloudNFS)
	}
}

//hotRoot 云配置下的本地热层根：HotDir 显式指定优先，默认 ./nfs-files/<bucket>
func hotRoot(c *nfs.NFS) string {
	if dir := strings.TrimSpace(c.HotDir); dir != "" {
		return dir
	}
	return filepath.Join("nfs-files", c.Local)
}

//metaDBPath 元数据库路径：显式配置优先；含本地层=<本地根>/nfs.db；
//纯云（无本地层，仅历史遗留形态）=./nfs-meta/<bucket>/nfs.db
func metaDBPath(c *nfs.NFS, st store.Primitives) string {
	if c.MetaPath != "" {
		return c.MetaPath
	}
	if root, ok := st.LocalRoot(); ok {
		return filepath.Join(root, "nfs.db")
	}
	return filepath.Join("nfs-meta", c.Local, "nfs.db")
}

//Start 启动：对账自愈 → 后台清扫 → 同步
func (m *Module) Start() error {
	rp, err := m.mt.Rebuild(m.st, m.c.Excludes, m.c.Includes)
	if err != nil {
		return err
	}
	hydra.G.Log().Infof("nfs.rebuild 导入:%d 收养:%d 修区:%d 修尺寸:%d 丢行:%d",
		rp.FPImported, rp.Adopted, rp.ZoneFixed, rp.SizeFixed, rp.LostRows)

	m.wg.Add(1)
	go m.sweeperLoop()
	m.wg.Add(1)
	go m.touchLoop()
	if m.syncer != nil {
		m.wg.Add(1)
		go m.syncer.loop()
	}
	return nil
}

//Close 关闭（停后台任务并落盘访问时间）
func (m *Module) Close() error {
	m.closeOnce.Do(func() {
		m.done.Store(true)
		close(m.doneCh)
		m.mt.FlushTouches()
		m.st.Close()
	})
	m.wg.Wait()
	return m.mt.Close()
}

//---------- 物理键定位 ----------

//workKey 工作区物理键（=逻辑路径）
func workKey(logical string) string { return logical }

//archiveKey 冷存区物理键
func archiveKey(mode int, logical string) string {
	return meta.ZonePath(".archive", mode, logical)
}

//recycleKey 回收站物理键
func recycleKey(mode int, logical string) string {
	return meta.ZonePath(".recycle", mode, logical)
}

//zoneKeyByStatus 按行状态取物理键（active→工作区/archived→冷存/recycled→回收站）
func (m *Module) zoneKeyByStatus(row *meta.FileRow) string {
	switch row.Status {
	case meta.StatusArchived:
		return archiveKey(row.Mode, row.Path)
	case meta.StatusRecycled:
		return recycleKey(row.Mode, row.Path)
	default:
		return workKey(row.Path)
	}
}

//hasPhysicalAt 探测指定物理键是否存在
func (m *Module) hasPhysicalAt(key string) bool {
	_, ok, err := m.st.Stat(key)
	return err == nil && ok
}

//physicalMatches 目标区物理与行元数据一致（md5 优先，行无 md5 退化为尺寸比对）。
//平局换内容/残留旧副本时"目标区已有物理"不等于"已是该内容"——不校验会让行指向新内容
//而盘上仍旧内容，读出与元数据永久背离（同步收敛失效）
func (m *Module) physicalMatches(key string, row *meta.FileRow) bool {
	buff, err := m.readAll(key)
	if err != nil {
		return false
	}
	if row.MD5 != "" {
		sum := md5.Sum(buff)
		return hex.EncodeToString(sum[:]) == strings.ToLower(row.MD5)
	}
	return int64(len(buff)) == row.Size
}

//removePhysicalAll 清除逻辑路径三区全部物理副本（同步删除胜出/对账丢失）
func (m *Module) removePhysicalAll(row *meta.FileRow) {
	m.st.Delete(workKey(row.Path))
	m.st.Delete(archiveKey(row.Mode, row.Path))
	m.st.Delete(recycleKey(row.Mode, row.Path))
}

//---------- 标识生成 ----------

//genVerID 生成版本标识：v + 17位毫秒时间戳(yyyyMMddHHmmssSSS) + 4位小写hex（共22字符）
func genVerID() string {
	t := time.Now()
	return fmt.Sprintf("v%s%03d%s", t.Format("20060102150405"), t.Nanosecond()/1e6, randHex(2))
}

//randHex n字节随机十六进制小写（2字节=4字符）
func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		//密码学源不可用退化为时间熵（仅影响随机后缀 uniqueness 兜底）
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	return hex.EncodeToString(b)
}

//genFileID 生成文件ID：标准 GUID（8-4-4-4-12，36字符）
func genFileID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40 //version 4
	b[8] = (b[8] & 0x3f) | 0x80 //variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

//shortIDAlphabet 短ID字母表：base62（0-9a-zA-Z）
const shortIDAlphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

//genShortID 生成8字符短ID：base62，62^8≈2.2e14 组合。用于上传存储名——
//ver/ref 模式唯一性由前缀 verID/fileID（GUID）承载，短ID仅装饰；
//sct 模式存储名自身是唯一键，撞号概率 N/62^8（10万文件≈4.6e-10/次），可忽略
func genShortID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	for i := range b {
		b[i] = shortIDAlphabet[int(b[i])%62]
	}
	return string(b)
}

//syncSelfName 本节点同步身份标识：配置显式指定优先；否则用 nfs.db 持久化随机名。
//hostname+pid 每次重启都是一个"新对端"，死名残留的低 ack 会压制 MinPeerAck（墓碑GC/流水裁剪）30天
func (m *Module) syncSelfName() string {
	if m.c.SyncName != "" {
		return m.c.SyncName
	}
	if m.mt != nil {
		if n := m.mt.NodeName(); n != "" {
			return n
		}
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}
