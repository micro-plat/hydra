package lnfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"sync"
)

const historyDir = ".history"

//默认需要保留历史的扩展名
var defaultHistoryExts = []string{
	"txt", "md", "doc", "docx", "xls", "xlsx",
	"ppt", "pptx", "pdf", "csv", "json", "xml", "html", "log",
}

//eFileVersion 历史版本记录
type eFileVersion struct {
	Seq     int       `json:"seq"`
	Time    time.Time `json:"time"`
	User    string    `json:"user"`
	Summary string    `json:"summary"`
	Size    int64     `json:"size"`
}

//eFileHistory 单文件变更清单
type eFileHistory struct {
	Path     string          `json:"path"`
	Versions []*eFileVersion `json:"versions"`
}

//history 历史版本管理器（<root>/.history 扁平存储）
//内部互斥锁序列化磁盘读-改-写（Add/Remove/List整体持锁）；ReadVersion仅读版本文件无需持锁；调用方无需额外串行化
type history struct {
	mu   sync.Mutex
	root string
	max  int
	exts map[string]struct{}
}

func newHistory(root string, max int, exts []string) *history {
	if max <= 0 {
		max = 5
	}
	if len(exts) == 0 {
		exts = defaultHistoryExts
	}
	m := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		m[strings.ToLower(strings.Trim(e, "."))] = struct{}{}
	}
	return &history{root: filepath.Join(root, historyDir), max: max, exts: m}
}

//track 扩展名是否需要保留历史
func (h *history) track(name string) bool {
	ext := strings.Trim(filepath.Ext(name), ".")
	if ext == "" {
		return false
	}
	_, ok := h.exts[strings.ToLower(ext)]
	return ok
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

func (h *history) writeIndex(his *eFileHistory) error {
	buff, err := json.Marshal(his)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.root, 0777); err != nil {
		return err
	}
	return os.WriteFile(h.indexPath(his.Path), buff, 0666)
}

//Add 将被覆盖的旧内容存为新版本并裁剪超限版本
func (h *history) Add(name string, buff []byte, user string, summary string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	his, err := h.readIndex(name)
	if err != nil {
		return fmt.Errorf("读取历史清单失败(可能损坏):%w", err)
	}
	seq := 1
	if n := len(his.Versions); n > 0 {
		seq = his.Versions[n-1].Seq + 1
	}
	if err := os.MkdirAll(h.root, 0777); err != nil {
		return err
	}
	if err := os.WriteFile(h.versionPath(name, seq), buff, 0666); err != nil {
		return fmt.Errorf("写入历史版本失败:%w", err)
	}
	his.Versions = append(his.Versions, &eFileVersion{
		Seq: seq, Time: time.Now(), User: user, Summary: summary, Size: int64(len(buff)),
	})

	//裁剪：只保留最近max个
	if overflow := len(his.Versions) - h.max; overflow > 0 {
		for _, v := range his.Versions[:overflow] {
			os.Remove(h.versionPath(name, v.Seq))
		}
		his.Versions = append([]*eFileVersion{}, his.Versions[overflow:]...)
	}
	return h.writeIndex(his)
}

//List 变更记录（按seq升序）
func (h *history) List(name string) (infs.FileHistoryList, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	//损坏清单对查询返回空，对写入响亮失败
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

//Remove 文件被删除时清理其全部历史
func (h *history) Remove(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	//清单损坏时版本文件清单不可信，跳过逐版本删除，尽力清理清单文件本身
	if his, err := h.readIndex(name); err == nil {
		for _, v := range his.Versions {
			os.Remove(h.versionPath(name, v.Seq))
		}
	}
	os.Remove(h.indexPath(name))
}
