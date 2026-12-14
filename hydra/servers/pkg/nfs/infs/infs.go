package infs

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/micro-plat/lib4go/types"
)

type Infs interface {
	Start() error
	Close() error
	Exists(string) bool

	GetDirList(string, int) DirList
	GetFileList(path string, q string, all bool, index int, count int) FileList

	Save(string, []byte) (string, error)
	Get(string) ([]byte, string, error)
	CreateDir(string) error
	Rename(string, string) error
	GetScaleImage(path string, width int, height int, quality int) (buff []byte, ctp string, err error)
	GetPDF4Preview(path string) (buff []byte, ctp string, err error)
	Replace(name string, buff []byte, summary string, user string) (string, error)
	GetHistory(name string) (FileHistoryList, error)
	GetHistoryFile(name string, seq int) ([]byte, string, error)
	Registry(tp string)
}

//处理多级目录
func MultiPath(path string) string {
	return strings.Trim(strings.ReplaceAll(path, "|", "/"), "/")
}

//HeaderOf 大小写不敏感取请求头：net/http 将入站键规范化为 X-Nfs-Token 形式，
//按字面量 X-NFS-Token 直接查 XMap（大小写敏感）会漏（RFC 7230 头名不区分大小写）
func HeaderOf(headers types.XMap, name string) string {
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return types.GetString(v, "")
		}
	}
	return ""
}

//处理多级目录
func UnMultiPath(path string) string {
	return strings.Trim(strings.ReplaceAll(path, "/", "|"), "|")
}

func GetFileType(p string) string {
	return strings.ToLower(strings.Trim(filepath.Ext(p), "."))
}
func GetFullFileName(p string) string {
	return path.Base(p)
}
func GetFileName(p string) string {
	filenameall := GetFullFileName(p)
	ext := path.Ext(p)
	return filenameall[0 : len(filenameall)-len(ext)]
}

var exclude = []string{".", "~"}

func Exclude(p string, excludes []string, includes ...string) (v bool) {
	f := GetFullFileName(p)
	for _, ex := range exclude {
		if strings.HasPrefix(f, ex) {
			return true
		}
	}
	for _, v := range excludes {
		if strings.Contains(p, v) {
			return true
		}
	}
	if len(includes) > 0 {
		for _, v := range includes {
			if strings.Contains(p, v) {
				return false
			}
		}
		return true
	}

	return false
}
