package nfs

import (
	"testing"

	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
)

//fakeRestorer 仅实现RestoreIfArchived的桩（嵌入nil接口补齐infs.Infs其余方法）
type fakeRestorer struct {
	infs.Infs
	names []string
}

func (f *fakeRestorer) RestoreIfArchived(name string) bool {
	f.names = append(f.names, name)
	return true
}

//fakePlain 无RestoreIfArchived实现的桩（模拟OBS等无归档语义的模块）
type fakePlain struct{ infs.Infs }

//TestStaticRelPath Domain前缀剥离映射
func TestStaticRelPath(t *testing.T) {
	//正常剥离Domain前缀得到FPS相对键
	if rel, ok := staticRelPath("/source", "/source/docs/a.txt"); !ok || rel != "docs/a.txt" {
		t.Fatalf("映射错误: rel=%s ok=%v", rel, ok)
	}
	//Domain配置为无前导斜杠/尾部斜杠形态也应归一
	if rel, ok := staticRelPath("source/", "/source/docs/a.txt"); !ok || rel != "docs/a.txt" {
		t.Fatalf("Domain应归一处理: rel=%s ok=%v", rel, ok)
	}
	//前缀不匹配
	if _, ok := staticRelPath("/source", "/api/docs/a.txt"); ok {
		t.Fatal("前缀不匹配应返回false")
	}
	//兄弟前缀（/sources不是/source子路径）
	if _, ok := staticRelPath("/source", "/sources/a.txt"); ok {
		t.Fatal("兄弟前缀不应误匹配")
	}
	//剥离后为空
	if _, ok := staticRelPath("/source", "/source/"); ok {
		t.Fatal("rel为空应返回false")
	}
	if _, ok := staticRelPath("/source", "/source"); ok {
		t.Fatal("无子路径应返回false")
	}
}

//TestNewStaticRestoreHook 钩子构建的适用条件与Domain剥离透传
func TestNewStaticRestoreHook(t *testing.T) {
	//http远程代理模式不注册
	if h := newStaticRestoreHook(&fakeRestorer{}, &nfs.NFS{Local: "http://x.com", Domain: "/source"}); h != nil {
		t.Fatal("http模式不应构建钩子")
	}
	if h := newStaticRestoreHook(&fakeRestorer{}, &nfs.NFS{Local: "https://x.com", Domain: "/source"}); h != nil {
		t.Fatal("https模式不应构建钩子")
	}
	//Domain为空不注册（无法建立URL→FPS键映射）
	if h := newStaticRestoreHook(&fakeRestorer{}, &nfs.NFS{Local: "d:/upload"}); h != nil {
		t.Fatal("Domain为空不应构建钩子")
	}
	//无恢复能力的模块不注册
	if h := newStaticRestoreHook(&fakePlain{}, &nfs.NFS{Local: "d:/upload", Domain: "/source"}); h != nil {
		t.Fatal("无RestoreIfArchived实现不应构建钩子")
	}
	//云配置（冷热分层）工作区在本地热层：静态未命中恢复语义成立，应注册
	if h := newStaticRestoreHook(&fakeRestorer{}, &nfs.NFS{Local: "bucket-x", CloudNFS: "OBS", Domain: "/source"}); h == nil {
		t.Fatal("冷热分层模式（工作区本地热层）应构建钩子")
	}
	if h := newStaticRestoreHook(&fakeRestorer{}, &nfs.NFS{Local: "bucket-x", CloudNFS: "aliyun-oss", Domain: "/source"}); h == nil {
		t.Fatal("aliyun-oss 冷热分层模式应构建钩子")
	}
	//本地目录模式：钩子剥离Domain后透传给模块
	f := &fakeRestorer{}
	h := newStaticRestoreHook(f, &nfs.NFS{Local: "d:/upload", Domain: "/source"})
	if h == nil {
		t.Fatal("本地目录模式应构建钩子")
	}
	if !h("/source/docs/a.txt") || len(f.names) != 1 || f.names[0] != "docs/a.txt" {
		t.Fatalf("钩子应剥离Domain后调用模块: %v", f.names)
	}
	if h("/api/docs/a.txt") || len(f.names) != 1 {
		t.Fatalf("非本域路径不应调用模块: %v", f.names)
	}
}
