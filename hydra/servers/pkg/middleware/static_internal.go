package middleware

import (
	"strings"
	"sync/atomic"
)

//NFS内部区静态排除开关：本地NFS模式开启后，冷存/回收/历史/临时/元数据库
//即使物理上位于静态根目录之下也不对外提供（绕过NFS鉴权直达内部数据面）
var nfsInternalExcludes atomic.Bool

//nfsInternalDomain NFS下载域前缀（如 /source）：标准布局静态根=NFS根的父目录，
//内部区URL形如 /source/.archive/…，判排除须先剥离该前缀再取首段，否则永不命中
var nfsInternalDomain atomic.Value //string

//SetStaticInternalExcludes 设置NFS内部区排除开关（NFS本地模块构建时开启）
func SetStaticInternalExcludes(v bool) {
	nfsInternalExcludes.Store(v)
	if !v {
		nfsInternalDomain.Store("")
	}
}

//SetStaticInternalPrefix 设置NFS下载域前缀（NFS配置Domain；空=URL直映静态根）
func SetStaticInternalPrefix(prefix string) {
	nfsInternalDomain.Store(strings.Trim(prefix, "/"))
}

//isNFSInternalExclude 判定请求路径是否落入NFS内部区（剥离域前缀后首段精确匹配）
//
//域前缀已配置时仅域内路径可判排除：静态站点自身的顶级 tmp/.history 等目录与NFS
//无关，一刀切404会误伤非NFS静态资产；域为空=URL直映NFS根，顶级内部区即NFS内部区
func isNFSInternalExclude(rpath string) bool {
	if !nfsInternalExcludes.Load() {
		return false
	}
	p := strings.TrimLeft(rpath, "/")
	if v := nfsInternalDomain.Load(); v != nil {
		if pre, ok := v.(string); ok && pre != "" {
			if !strings.HasPrefix(p, pre+"/") {
				return false //域外路径：与NFS内部区无关
			}
			p = p[len(pre)+1:]
		}
	}
	seg := strings.SplitN(p, "/", 2)[0]
	switch seg {
	case ".archive", ".recycle", ".history", "tmp":
		return true
	}
	//元数据库及其伴生文件（nfs.db-wal / nfs.db-shm）与 .fp 元数据目录（含导入后
	//改名残留 .fp.imported.<nano>——内容为全量清单与主机名，不可静态外泄）
	if strings.HasPrefix(seg, "nfs.db") || seg == ".fp" || strings.HasPrefix(seg, ".fp.imported") {
		return true
	}
	//Put 原子落盘残骸（<dst>.nfs.tmp）：在途写入被旁路直读会读到半写内容
	return strings.HasSuffix(p, ".nfs.tmp")
}
