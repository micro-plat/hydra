package nfs

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/micro-plat/hydra/conf/app"
	"github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/mnfs"
	"github.com/micro-plat/lib4go/errs"
)

//getNFS 构建NFS模块：http前缀=远程代理模式（无本地元数据）；其余按 CloudNFS 选择存储后端
func getNFS(app app.IAPPConf, c *nfs.NFS) (infs.Infs, error) {
	if strings.HasPrefix(c.Local, "http://") || strings.HasPrefix(c.Local, "https://") {
		return newProxyNFS(c), nil
	}
	m, err := mnfs.NewModule(c)
	if err != nil {
		return nil, fmt.Errorf("构建NFS模块失败:%w", err)
	}
	return m, nil
}

//---------- http 远程代理模式 ----------
//
//Local 为远端服务地址：上传/替换在处理器层代理（nfs.service.go uploadToHTTP/replaceToHTTP），
//读取直连远端 RMT_FILE_DOWNLOAD；元数据能力（列表/目录/回收站/三模式端点）不成立。

type proxyNFS struct {
	c      *nfs.NFS
	client *http.Client
}

func newProxyNFS(c *nfs.NFS) *proxyNFS {
	return &proxyNFS{c: c, client: &http.Client{Timeout: 5 * time.Minute}}
}

var _ infs.Infs = &proxyNFS{}

func (p *proxyNFS) Start() error { return nil }
func (p *proxyNFS) Close() error { return nil }
func (p *proxyNFS) Registry(tp string) {}

func (p *proxyNFS) unsupported(op string) error {
	return errs.NewErrorf(http.StatusNotImplemented, "http代理模式不支持该操作:%s", op)
}

//Get 从远端拉取文件内容
func (p *proxyNFS) Get(name string) ([]byte, string, error) {
	base := strings.TrimRight(p.c.Local, "/")
	//线协议参数为path（与 fileDownloadHandle 的 Check("path") 一致；FILENAME="name" 必406）
	u := base + infs.RMT_FILE_DOWNLOAD + "?path=" + url.QueryEscape(strings.Trim(name, "/"))
	resp, err := p.client.Get(u)
	if err != nil {
		return nil, "", errs.NewErrorf(http.StatusBadGateway, "远端文件拉取失败:%s %v", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", errs.NewErrorf(resp.StatusCode, "远端文件拉取失败:%s", name)
	}
	buff, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return buff, infs.GetContentType(name), nil
}

func (p *proxyNFS) Exists(name string) bool {
	_, _, err := p.Get(name)
	return err == nil
}

func (p *proxyNFS) GetDirList(string, int) infs.DirList { return infs.DirList{} }

func (p *proxyNFS) GetFileList(string, string, bool, int, int) infs.FileList {
	return infs.FileList{}
}

func (p *proxyNFS) Save(string, []byte) (string, error) {
	return "", p.unsupported("save") //处理器层已拦截http模式，此处防御性兜底
}

func (p *proxyNFS) CreateDir(string) error { return nil }

func (p *proxyNFS) Rename(string, string) error { return p.unsupported("rename") }

//GetScaleImage 缩略图退化为原图直传（缩放由客户端自理）
func (p *proxyNFS) GetScaleImage(path string, width int, height int, quality int) ([]byte, string, error) {
	return p.Get(path)
}

//GetPDF4Preview 预览退化为原文件直传（转换能力在远端）
func (p *proxyNFS) GetPDF4Preview(path string) ([]byte, string, error) {
	return p.Get(path)
}

func (p *proxyNFS) Replace(string, []byte, string, string) (string, error) {
	return "", p.unsupported("replace") //处理器层已拦截http模式
}

func (p *proxyNFS) GetHistory(string) (infs.FileHistoryList, error) {
	return infs.FileHistoryList{}, nil
}

func (p *proxyNFS) GetHistoryFile(string, int) ([]byte, string, error) {
	return nil, "", p.unsupported("history")
}
