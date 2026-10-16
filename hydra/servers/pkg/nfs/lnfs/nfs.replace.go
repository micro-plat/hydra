package lnfs

import (
	"net/http"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/lib4go/errs"
)

//Replace 替换文件（保留历史版本）——过渡桩，正式实现由后续任务提供
func (m *Module) Replace(name string, buff []byte, summary string, user string) (string, error) {
	return "", errs.NewErrorf(http.StatusNotImplemented, "文件替换功能未启用")
}

//GetHistory 获取文件历史变更记录——过渡桩，正式实现由后续任务提供
func (m *Module) GetHistory(name string) (infs.FileHistoryList, error) {
	return nil, errs.NewErrorf(http.StatusNotImplemented, "历史版本功能未启用")
}

//GetHistoryFile 下载指定历史版本——过渡桩，正式实现由后续任务提供
func (m *Module) GetHistoryFile(name string, seq int) ([]byte, string, error) {
	return nil, "", errs.NewErrorf(http.StatusNotImplemented, "历史版本功能未启用")
}
