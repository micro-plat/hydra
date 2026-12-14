package nfs

import (
	"strings"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/conf/app"
	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/context"
	"github.com/micro-plat/hydra/global"
	"github.com/micro-plat/hydra/hydra/servers/pkg/middleware"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/services"
	"github.com/micro-plat/lib4go/concurrent/cmap"
	"github.com/micro-plat/lib4go/types"
)

//currentModule 当前Module
var currentModule infs.Infs

type cnfs struct {
	c        *nfs.NFS
	app      app.IAPPConf
	services []string
	infs     infs.Infs
}

func newNFS(app app.IAPPConf, c *nfs.NFS) (*cnfs, error) {
	//已废止选项启动告警（conf 层归集：代码选项 WithUpload/WithRename… 与旧 JSON 字段
	//diableUpload 等）——不打印则"留启动告警"承诺落空，运维无从感知语义变更
	for _, w := range c.DeprecatedWarnings {
		hydra.G.Log().Warn("nfs.deprecated.option", w)
	}
	m, err := getNFS(app, c)
	if err != nil {
		return nil, err
	}
	currentModule = m
	//本地目录模式：内部区（冷存/回收/历史/临时/元数据库）对静态服务面不可见
	if !strings.HasPrefix(c.Local, "http://") && !strings.HasPrefix(c.Local, "https://") {
		middleware.SetStaticInternalExcludes(true)
		//标准布局（静态根=NFS根父目录+Domain前缀）下内部区URL带域前缀，判排除须一并剥离
		middleware.SetStaticInternalPrefix(c.Domain)
	}
	//注册静态未命中恢复钩子（本地目录模式：静态链路访问归档文件时透明回源）
	registerStaticRestore(m, c)
	return &cnfs{c: c,
		app:      app,
		infs:     m,
		services: make([]string, 0, 8)}, nil
}
func (c *cnfs) Start() error {
	return c.infs.Start()
}

func (r *cnfs) Close() error {
	return r.infs.Close()
}

func init() {
	global.OnReady(func() {
		//处理服务初始化
		services.Def.OnSetup(func(c app.IAPPConf) error {
			//取消服务注册
			closeNFS(c.GetServerConf().GetServerType())
			//清除上一轮注册的静态恢复钩子：Disable/配置出错/不适用等提前返回路径都不再持有旧钩子
			//（适用时下方newNFS会重新注册）；内部区排除开关与域前缀一并复位，避免热更残留
			middleware.SetStaticMissHook(nil)
			middleware.SetStaticInternalExcludes(false)
			n, err := c.GetNFSConf()
			if err != nil {
				return err
			}
			if n.Disable {
				return nil
			}

			//构建并缓存nfs（构建失败阻断启动：存储/元数据库不可用须暴露而非静默降级）
			nf, err := newNFS(c, n)
			if err != nil {
				return err
			}
			nfsCaches.Set(c.GetServerConf().GetServerType(), nf)

			//注册服务
			registry(c.GetServerConf().GetServerType(), nf, n)
			nf.infs.Registry(c.GetServerConf().GetServerType())
			return nil
		}, global.API, global.Web)

		//处理服务启动完成
		services.Def.OnStarted(func(c app.IAPPConf) error {
			return startNFS(c.GetServerConf().GetServerType())
		}, global.API, global.Web)

	})

}

var nfsCaches cmap.ConcurrentMap = cmap.New(2)

func startNFS(tp string) error {
	v, ok := nfsCaches.Get(tp)
	if !ok {
		return nil
	}
	m := v.(*cnfs)
	return m.Start()
}

func closeNFS(tp string) error {
	nfsCaches.RemoveIterCb(func(k string, v interface{}) bool {
		if k == tp {
			m := v.(*cnfs)
			for _, s := range m.services {
				services.Def.Remove(s)
			}

			m.Close()
			return true
		}
		return false
	})
	return nil

}

//routeDesc 服务路由描述（enable=false 或 path 为空不注册）
type routeDesc struct {
	enable bool
	path   string
	h      func(ctx context.IContext) interface{}
}

//routeDescs 全量路由表：旧端点沿用开关+默认路径；三模式新端点显式配置服务名才注册
func (c *cnfs) routeDescs(cnf *nfs.NFS) []routeDesc {
	return []routeDesc{
		//旧端点（行为不变；/nfs/upload 与 /nfs/create/:dir/:ndir 已下线，D12 §9.5）
		{cnf.AllowDownload, types.GetString(cnf.DownloadService, infs.SVSDonwload), c.Download},
		{cnf.AllowListFile, types.GetString(cnf.ListFileService, infs.SVSList), c.GetFileList},
		{cnf.AllowListDir, types.GetString(cnf.ListDirService, infs.SVSDir), c.GetDirList},
		{cnf.AllowPreview, types.GetString(cnf.PreviewService, infs.SVSPreview), c.GetPDF4Preview},
		{cnf.AllowScaleImage, types.GetString(cnf.ScaleImageService, infs.SVSScalrImage), c.ImgScale},
		{cnf.AllowCreateDir, types.GetString(cnf.CreateDirService, infs.SVSCreateDir), c.CreateDir},
		{cnf.AllowReplace, types.GetString(cnf.ReplaceService, infs.SVSReplace), c.Replace},
		{cnf.AllowHistory, types.GetString(cnf.HistoryListService, infs.SVSHistoryList), c.GetHistory},
		{cnf.AllowHistory, types.GetString(cnf.HistoryDownloadService, infs.SVSHistoryGet), c.GetHistoryFile},

		//三模式上传端点
		{cnf.UploadSctService != "", cnf.UploadSctService, c.UploadSct},
		{cnf.UploadVerService != "", cnf.UploadVerService, c.UploadVer},
		{cnf.UploadRefService != "", cnf.UploadRefService, c.UploadRef},

		//版本端点族
		{cnf.VerLatestService != "", cnf.VerLatestService, c.VerLatest},
		{cnf.VerGetService != "", cnf.VerGetService, c.VerGet},
		{cnf.VerListService != "", cnf.VerListService, c.VerList},

		//标识端点族
		{cnf.RefListService != "", cnf.RefListService, c.RefList},
		{cnf.RefGetService != "", cnf.RefGetService, c.RefGet},
		{cnf.RefDeleteService != "", cnf.RefDeleteService, c.RefDelete},

		//回收站端点族
		{cnf.RecycleListService != "", cnf.RecycleListService, c.RecycleList},
		{cnf.RecycleRestoreService != "", cnf.RecycleRestoreService, c.RecycleRestore},

		//通用读取与业务清理端点
		{cnf.GetService != "", cnf.GetService, c.GetFile},
		{cnf.DeleteService != "", cnf.DeleteService, c.DeleteSVC},
		{cnf.DeleteBatchService != "", cnf.DeleteBatchService, c.DeleteBatch},
	}
}

//registry 注册服务路由（API 与 Web 同表；逐项记录已注册路径供反注册）
func registry(tp string, c *cnfs, cnf *nfs.NFS) {
	if tp != global.API && tp != global.Web {
		return
	}
	for _, r := range c.routeDescs(cnf) {
		if !r.enable || r.path == "" {
			continue
		}
		if tp == global.API {
			services.Def.API(r.path, r.h)
		} else {
			services.Def.Web(r.path, r.h)
		}
		c.services = append(c.services, r.path)
	}
}
