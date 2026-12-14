package store

import (
	"fmt"
	"io"
	"strings"
)

//Tiered 冷热分层后端（配置云对象存储后启用）：工作区等热数据走本地热层，
//.archive/.recycle 冷区走云冷层（OSS/OBS）。
//
//设计动机（§冷热分层）：本地热层保障读速度与静态面直读（工作区物理路径=URL路径），
//云冷层承接容量；T1 归档=跨层搬运（真实释放本地盘，磁盘水位泄压由此生效），
//读归档=透明恢复（冷层拉回热层）。键空间按 zone 前缀天然 disjoint：
//上传/改名层校验禁用内部保留首段，工作区键不可能以 .archive//.recycle/ 开头，
//路由无歧义。.history/tmp/nfs.db 恒在热层（仅本地附属设施）。
type Tiered struct {
	hot  *Local
	cold Primitives
}

var _ Primitives = (*Tiered)(nil)

//NewTiered 构建分层后端：hotRoot 为本地热层根（自动创建），cold 为云冷层
func NewTiered(hotRoot string, cold Primitives) (*Tiered, error) {
	if cold == nil {
		return nil, fmt.Errorf("分层后端冷层不能为空")
	}
	hot, err := NewLocal(hotRoot)
	if err != nil {
		return nil, err
	}
	return &Tiered{hot: hot, cold: cold}, nil
}

//HotRoot 热层根目录（nfs.db/.history 挂载点）
func (t *Tiered) HotRoot() string { return t.hot.Root() }

//coldKey 键是否属冷层（.archive/.recycle 前缀；物理键恒带斜杠，见 meta.ZonePath）
func coldKey(p string) bool {
	return strings.HasPrefix(p, ".archive/") || strings.HasPrefix(p, ".recycle/")
}

func (t *Tiered) backendOf(p string) Primitives {
	if coldKey(p) {
		return t.cold
	}
	return t.hot
}

func (t *Tiered) Put(p string, r io.Reader, size int64) error {
	return t.backendOf(p).Put(p, r, size)
}

func (t *Tiered) Get(p string) (io.ReadCloser, error) {
	return t.backendOf(p).Get(p)
}

func (t *Tiered) Delete(p string) error {
	return t.backendOf(p).Delete(p)
}

func (t *Tiered) Stat(p string) (*ObjectInfo, bool, error) {
	return t.backendOf(p).Stat(p)
}

//Move 同层委派（热=同盘 rename；冷=云服务器侧 Copy+Delete）；
//跨层=T1 归档（热→冷）与恢复（冷→热）的搬运：源 Stat 取尺寸 → 流式转存 → 删源。
//
//幂等语义与各后端一致：源已失且目标在=本次移动已完成；源目标俱失=ErrNotExist。
//非原子性窗口（转存成功、删源失败/进程被杀）：两侧并存，重试覆盖收敛；
//残留副本由 Rebuild 对账按"工作区优先"归一（restoreRow 物理先行的既有语义）。
func (t *Tiered) Move(from, to string) error {
	fb, tb := t.backendOf(from), t.backendOf(to)
	if fb == tb {
		return fb.Move(from, to)
	}
	info, ok, err := fb.Stat(from)
	if err != nil {
		return err
	}
	if !ok {
		if _, ok2, _ := tb.Stat(to); ok2 {
			return nil
		}
		return ErrNotExist
	}
	r, err := fb.Get(from)
	if err != nil {
		return err
	}
	//先关源句柄再删源：Windows 禁止删除打开中的文件，
	//而 defer 要等 return 表达式求值后才执行——届时 Delete 已撞锁失败
	perr := tb.Put(to, r, info.Size)
	r.Close()
	if perr != nil {
		return fmt.Errorf("分层搬运失败(%s→%s):%w", from, to, perr)
	}
	return fb.Delete(from)
}

//List 冷热并集（键空间 disjoint 无重复）；Rebuild 全量对账依赖本语义
//——prefix 精确落在冷区前缀时热层自然为空集，反之亦然
func (t *Tiered) List(prefix string) ([]ObjectInfo, error) {
	hot, err := t.hot.List(prefix)
	if err != nil {
		return nil, err
	}
	cold, err := t.cold.List(prefix)
	if err != nil {
		return nil, err
	}
	return append(hot, cold...), nil
}

//Local 含本地层（静态直读/恢复钩子/磁盘水位对热层成立）
func (t *Tiered) Local() bool { return true }

//LocalRoot 热层根（nfs.db/.history/静态面挂载点与水位监测点）
func (t *Tiered) LocalRoot() (string, bool) { return t.hot.Root(), true }

func (t *Tiered) Close() error { return t.cold.Close() }
