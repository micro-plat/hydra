package nfs

import (
	"strings"

	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/middleware"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
)

//registerStaticRestore 注册静态未命中恢复钩子（含本地层的工作区模式）
//在newNFS构建本地模块后调用；http远程代理模式无本地工作区，不注册
func registerStaticRestore(m infs.Infs, c *nfs.NFS) {
	hook := newStaticRestoreHook(m, c)
	if hook == nil {
		return
	}
	//nfs→middleware单向依赖（middleware不得反向import nfs，否则成环）
	middleware.SetStaticMissHook(hook)
}

//newStaticRestoreHook 构建静态未命中恢复函数，不适用场景返回nil（不注册）
func newStaticRestoreHook(m infs.Infs, c *nfs.NFS) func(rpath string) bool {
	//http远程代理模式无本地工作区，归档语义不成立。
	//云配置（OBS/OSS）现为冷热分层：工作区在本地热层（静态服务面落本地盘），
	//未命中+归档行=冷层透明拉回热层——与纯本地同一语义，照常注册
	if strings.HasPrefix(c.Local, "http://") || strings.HasPrefix(c.Local, "https://") {
		return nil
	}
	//Domain为空无法建立URL→FPS键映射
	if strings.Trim(c.Domain, "/") == "" {
		return nil
	}
	//可选接口断言拿恢复能力：不改infs.Infs接口，无归档语义的实现不受影响
	r, ok := m.(interface{ RestoreIfArchived(name string) bool })
	if !ok {
		return nil
	}
	domain := "/" + strings.Trim(c.Domain, "/")
	return func(rpath string) bool {
		//剥离Domain得到FPS键形式（斜杠相对路径），直接用于归档恢复
		rel, ok := staticRelPath(domain, rpath)
		if !ok {
			return false
		}
		return r.RestoreIfArchived(rel)
	}
}

//staticRelPath 剥离静态Domain前缀，将请求路径映射为NFS相对键（斜杠路径）
//Domain归一为/xxx形式；前缀不匹配或剥离后为空返回false
func staticRelPath(domain string, rpath string) (string, bool) {
	domain = "/" + strings.Trim(domain, "/")
	rel := strings.TrimPrefix(rpath, domain+"/")
	if rel == rpath || rel == "" {
		return "", false
	}
	return rel, true
}
