package mnfs

import (
	"net/http"

	"github.com/micro-plat/hydra/conf/app"
	"github.com/micro-plat/hydra/context"
	"github.com/micro-plat/hydra/global"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/services"
	"github.com/micro-plat/lib4go/concurrent/cmap"
	"github.com/micro-plat/lib4go/errs"
)

var servicesCache = cmap.New(2)

func init() {
	global.OnReady(func() {
		//服务初始化时反注册旧路由（配置变更/多实例重启防重复注册）
		services.Def.OnSetup(func(c app.IAPPConf) error {
			return unregistry(c.GetServerConf().GetServerType())
		}, global.API, global.Web)
	})
}

//unregistry 清除指定服务器类型下的内部路由
func unregistry(tp string) error {
	srv, ok := servicesCache.Get(tp)
	if !ok {
		return nil
	}
	service := srv.([]string)
	for _, s := range service {
		services.Def.Remove(s)
		servicesCache.Remove(s)
	}
	return nil
}

//Registry 注册同步内部服务（增量/全量/按需拉内容），API 与 Web 双通道
func (m *Module) Registry(tp string) {
	if tp != global.API && tp != global.Web {
		return
	}
	apis := map[string]func(ctx context.IContext) interface{}{
		infs.RMT_SYNC_DELTA:    m.syncDeltaHandle,
		infs.RMT_SYNC_SNAPSHOT: m.syncSnapshotHandle,
		infs.RMT_FILE_DOWNLOAD: m.fileDownloadHandle,
	}
	service := make([]string, 0, len(apis))
	for p, h := range apis {
		if tp == global.API {
			services.Def.API(p, h)
		} else {
			services.Def.Web(p, h)
		}
		service = append(service, p)
	}
	servicesCache.Set(tp, service)
}

//checkSyncAuth 同步凭证校验：配置 SyncToken 时要求请求头一致（对内路由亦不裸奔）
func (m *Module) checkSyncAuth(ctx context.IContext) error {
	if m.c.SyncToken == "" {
		return nil
	}
	//头名大小写不敏感：入站键被 net/http 规范化为 X-Nfs-Token（同 checkAPIToken）
	if token := infs.HeaderOf(ctx.Request().Headers(), "X-NFS-Token"); token != m.c.SyncToken {
		return errs.NewError(http.StatusUnauthorized, "同步凭证无效")
	}
	return nil
}

//syncDeltaHandle 增量同步服务端点：GET /_/nfs/sync/delta?since=&limit=
func (m *Module) syncDeltaHandle(ctx context.IContext) interface{} {
	if err := m.checkSyncAuth(ctx); err != nil {
		return err
	}
	peer := infs.HeaderOf(ctx.Request().Headers(), "X-NFS-Self")
	resp, err := m.ServeDelta(ctx.Request().GetInt64("since"), ctx.Request().GetInt("limit"), peer)
	if err != nil {
		return err
	}
	return resp
}

//syncSnapshotHandle 全量同步服务端点：GET /_/nfs/sync/snapshot
func (m *Module) syncSnapshotHandle(ctx context.IContext) interface{} {
	if err := m.checkSyncAuth(ctx); err != nil {
		return err
	}
	resp, err := m.ServeSnapshot()
	if err != nil {
		return err
	}
	return resp
}

//fileDownloadHandle 按需拉内容端点：GET /_/nfs/file/download?path=（从所在区直读，不迁移）
func (m *Module) fileDownloadHandle(ctx context.IContext) interface{} {
	if err := m.checkSyncAuth(ctx); err != nil {
		return err
	}
	//线协议参数为path（与syncng.download一致；FILENAME="name"致406拉取失败）
	if err := ctx.Request().Check("path"); err != nil {
		return err
	}
	buff, ctp, err := m.SyncFileContent(ctx.Request().GetString("path"))
	if err != nil {
		return errs.NewError(http.StatusNotFound, err)
	}
	ctx.Response().AddSpecial("nfs")
	w := ctx.Response().GetHTTPReponse()
	w.Header().Set("Content-Type", ctp)
	if _, err := w.Write(buff); err != nil {
		return err
	}
	return nil
}
