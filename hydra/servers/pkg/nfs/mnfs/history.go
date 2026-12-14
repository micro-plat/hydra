package mnfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
)

const historyDir = ".history"

//eFileVersion 历史版本记录（旧格式原样）
type eFileVersion struct {
	Seq     int       `json:"seq"`
	Time    time.Time `json:"time"`
	User    string    `json:"user"`
	Summary string    `json:"summary"`
	Size    int64     `json:"size"`
}

//eFileHistory 单文件变更清单（旧格式原样）
type eFileHistory struct {
	Path     string          `json:"path"`
	Versions []*eFileVersion `json:"versions"`
}

//history 历史版本管理器——设计 §7.4 历史机制冻结：只读（List/ReadVersion）+删除清理（Remove），
//不再产生新版本（Replace 改为覆盖+content_ver+1）。格式与旧 .history 完全兼容。
type history struct {
	mu   sync.Mutex
	root string
}

//newHistory 历史版本只读管理器（HistoryCount/HistoryExts 已随机制冻结废弃，签名仅留根目录）
func newHistory(root string) *history {
	return &history{root: filepath.Join(root, historyDir)}
}

//key 多级路径拍平为单文件名（复用|约定；|是Windows非法文件名字符，落盘替换为^）
func (h *history) key(name string) string {
	return strings.ReplaceAll(infs.UnMultiPath(filepath.ToSlash(name)), "|", "^")
}

func (h *history) indexPath(name string) string {
	return filepath.Join(h.root, h.key(name)+".json")
}

//versionPath 版本内容文件：key.v0001.ext
func (h *history) versionPath(name string, seq int) string {
	ext := strings.ToLower(filepath.Ext(name))
	return filepath.Join(h.root, fmt.Sprintf("%s.v%04d%s", h.key(name), seq, ext))
}

//readIndex 读取清单（不存在返回空记录；损坏向上返回错误）
func (h *history) readIndex(name string) (*eFileHistory, error) {
	his := &eFileHistory{Path: name, Versions: make([]*eFileVersion, 0)}
	buff, err := os.ReadFile(h.indexPath(name))
	if os.IsNotExist(err) {
		return his, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取%s失败:%w", h.indexPath(name), err)
	}
	if err := json.Unmarshal(buff, his); err != nil {
		return nil, fmt.Errorf("解析历史清单失败(可能损坏):%w", err)
	}
	return his, nil
}

//List 变更记录（按seq升序）
func (h *history) List(name string) (infs.FileHistoryList, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	his, err := h.readIndex(name)
	if err != nil || his == nil {
		return make(infs.FileHistoryList, 0), nil
	}
	list := make(infs.FileHistoryList, 0, len(his.Versions))
	for _, v := range his.Versions {
		list = append(list, &infs.FileHistoryInfo{
			Seq: v.Seq, Time: v.Time.Format("2006/01/02 15:04:05"),
			User: v.User, Summary: v.Summary, Size: v.Size,
		})
	}
	return list, nil
}

//ReadVersion 读取指定版本内容（buff, contentType）
func (h *history) ReadVersion(name string, seq int) ([]byte, string, error) {
	p := h.versionPath(name, seq)
	if _, err := os.Stat(p); err != nil {
		return nil, "", fmt.Errorf("历史版本不存在:%w", err)
	}
	buff, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	return buff, infs.GetContentType(name), nil
}

//Remove 文件删除时清理其全部历史
func (h *history) Remove(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if his, err := h.readIndex(name); err == nil {
		for _, v := range his.Versions {
			os.Remove(h.versionPath(name, v.Seq))
		}
	}
	os.Remove(h.indexPath(name))
}
