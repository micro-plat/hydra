package infs

import "time"

type FileInfo struct {
	Path    string `json:"path"`
	DPath   string `json:"dpath"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Status  string `json:"status,omitempty"`
	ModTime string `json:"time,omitempty"`
	Size    int64  `json:"size"`
	//模式化新增字段（列表响应增强，旧消费方可忽略）
	Mode       int    `json:"mode,omitempty"`          //0零散/1版本/2标识
	RefID      string `json:"ref_id,omitempty"`        //标识（模式一/二）
	VerID      string `json:"ver_id,omitempty"`        //版本标识（模式一）
	FileID     string `json:"file_id,omitempty"`       //文件ID（模式二）
	ContentVer int64  `json:"content_ver,omitempty"`   //内容版本（同步判据）
}

func (f *FileInfo) Copy() *FileInfo {
	n := *f
	return &n
}

type FileList []*FileInfo

func (s FileList) Len() int {
	return len(s)
}

// 在比较的方法中，定义排序的规则
func (s FileList) Less(i, j int) bool {
	if s[i].Type == DIR {
		return true
	} else if s[j].Type == DIR {
		return false
	}
	if s[i].ModTime == "" {
		return true
	}
	if s[j].ModTime == "" {
		return false
	}
	left, _ := time.Parse("2006/01/02 15:04:05", s[i].ModTime)
	right, _ := time.Parse("2006/01/02 15:04:05", s[j].ModTime)

	return !left.Before(right)
}

func (s FileList) Swap(i, j int) {
	temp := s[i]
	s[i] = s[j]
	s[j] = temp
}

//FileHistoryInfo 文件历史变更记录
type FileHistoryInfo struct {
	Seq     int    `json:"seq"`
	Time    string `json:"time"`
	User    string `json:"user"`
	Summary string `json:"summary"`
	Size    int64  `json:"size"`
}

type FileHistoryList []*FileHistoryInfo
