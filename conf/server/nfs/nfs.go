package nfs

import (
	"errors"
	"fmt"

	"github.com/asaskevich/govalidator"
	"github.com/micro-plat/hydra/conf"
	"github.com/micro-plat/hydra/conf/pkgs/security"
)

const TypeNodeName = "nfs"

//NFS 网络文件系统配置
type NFS struct {
	security.ConfEncrypt
	Local  string `json:"local,omitempty" toml:"local,omitempty"`
	Domain string `json:"domain,omitempty" toml:"domain,omitempty"`
	//Rename 显式开启上传GUID重命名（重命名本为默认行为；与 keepName 同配时以此为准=开启）
	Rename bool `json:"rename,omitempty" toml:"rename,omitempty"`
	Watch  bool `json:"watch,omitempty" toml:"watch,omitempty"`

	//KeepName 上传保留原始文件名入路径（缺省 false=三模式上传端点存储名重命名为 GUID+原扩展名，
	//规避中文/特殊字符文件名入路径；原始名保留在元数据 OrigName 与响应 name 字段）
	KeepName bool `json:"keepName,omitempty" toml:"keepName,omitempty"`

	CloudNFS  string `json:"cloudNfs,omitempty" toml:"cloudNfs,omitempty"`
	Endpoint  string `json:"endpoint,omitempty" toml:"endpoint,omitempty"`
	AccessKey string `json:"ak,omitempty" toml:"ak,omitempty"`
	SecretKey string `json:"sk,omitempty" toml:"sk,omitempty"`

	//HotDir 云配置下的本地热层根（工作区/nfs.db/.history 落位；默认 ./nfs-files/<bucket>）
	HotDir string `json:"hotDir,omitempty" toml:"hotDir,omitempty"`

	AllowDownload   bool   `json:"allowDownload,omitempty" toml:"allowDownload,omitempty"`
	DownloadService string `json:"downloadService,omitempty" toml:"downloadService,omitempty"`

	UploadService string `json:"uploadService,omitempty" toml:"uploadService,omitempty"`
	DiableUpload  bool   `json:"diableUpload,omitempty" toml:"diableUpload,omitempty"`

	ListFileService string `json:"listFileService,omitempty" toml:"listFileService,omitempty"`
	AllowListFile   bool   `json:"allowListFile,omitempty" toml:"allowListFile,omitempty"`

	ListDirService string `json:"listDirService,omitempty" toml:"listDirService,omitempty"`
	AllowListDir   bool   `json:"allowListDir,omitempty" toml:"allowListDir,omitempty"`

	PreviewService string `json:"previewService,omitempty" toml:"previewService,omitempty"`
	AllowPreview   bool   `json:"allowPreview,omitempty" toml:"allowPreview,omitempty"`

	ScaleImageService string `json:"scaleImageService,omitempty" toml:"scaleImageService,omitempty"`
	AllowScaleImage   bool   `json:"allowScaleImage,omitempty" toml:"allowScaleImage,omitempty"`

	CreateDirService string `json:"createDirService,omitempty" toml:"createDirService,omitempty"`
	AllowCreateDir   bool   `json:"allowCreateDir,omitempty" toml:"allowCreateDir,omitempty"`

	RenameDirService string `json:"renameDirService,omitempty" toml:"renameDirService,omitempty"`
	AllowRenameDir   bool   `json:"allowRenameDir,omitempty" toml:"allowRenameDir,omitempty"`

	//文件淘汰（零散模式 T1s/T2s；DeleteAfter 为旧字段名兼容别名）
	EnableEvict   bool  `json:"enableEvict,omitempty" toml:"enableEvict,omitempty"`
	ArchiveAfter  int64 `json:"archiveAfter,omitempty" toml:"archiveAfter,omitempty"`   //小时
	DeleteAfter   int64 `json:"deleteAfter,omitempty" toml:"deleteAfter,omitempty"`     //小时（旧名，语义=进回收站）
	RecycleAfter  int64 `json:"recycleAfter,omitempty" toml:"recycleAfter,omitempty"`   //小时（T2s，与 DeleteAfter 二选一）
	EvictInterval int64 `json:"evictInterval,omitempty" toml:"evictInterval,omitempty"` //秒

	//版本模式独立阈值（T1v/T2v，零值沿用零散值）
	ArchiveAfterVer int64 `json:"archiveAfterVer,omitempty" toml:"archiveAfterVer,omitempty"`  //小时
	RecycleAfterVer int64 `json:"recycleAfterVer,omitempty" toml:"recycleAfterVer,omitempty"` //小时

	PurgeAfter int64 `json:"purgeAfter,omitempty" toml:"purgeAfter,omitempty"` //小时（T3 回收站保留期）

	MaxVersions int `json:"maxVersions,omitempty" toml:"maxVersions,omitempty"` //模式一版本数上限（0=不限）

	DiskHighWatermark int `json:"diskHighWatermark,omitempty" toml:"diskHighWatermark,omitempty"` //%
	DiskLowWatermark  int `json:"diskLowWatermark,omitempty" toml:"diskLowWatermark,omitempty"`   //%

	//三模式上传端点（显式配置才注册）
	UploadSctService string `json:"uploadSctService,omitempty" toml:"uploadSctService,omitempty"`
	UploadVerService string `json:"uploadVerService,omitempty" toml:"uploadVerService,omitempty"`
	UploadRefService string `json:"uploadRefService,omitempty" toml:"uploadRefService,omitempty"`

	//版本/标识/回收站端点组
	VerLatestService      string `json:"verLatestService,omitempty" toml:"verLatestService,omitempty"`
	VerGetService         string `json:"verGetService,omitempty" toml:"verGetService,omitempty"`
	VerListService        string `json:"verListService,omitempty" toml:"verListService,omitempty"`
	RefListService        string `json:"refListService,omitempty" toml:"refListService,omitempty"`
	RefGetService         string `json:"refGetService,omitempty" toml:"refGetService,omitempty"`
	RefDeleteService      string `json:"refDeleteService,omitempty" toml:"refDeleteService,omitempty"`
	RecycleListService    string `json:"recycleListService,omitempty" toml:"recycleListService,omitempty"`
	RecycleRestoreService string `json:"recycleRestoreService,omitempty" toml:"recycleRestoreService,omitempty"`

	//通用读取与业务清理端点
	GetService         string `json:"getService,omitempty" toml:"getService,omitempty"`
	DeleteService      string `json:"deleteService,omitempty" toml:"deleteService,omitempty"`
	DeleteBatchService string `json:"deleteBatchService,omitempty" toml:"deleteBatchService,omitempty"`

	//跨服务同步
	SyncPeers    []string `json:"syncPeers,omitempty" toml:"syncPeers,omitempty"` //对端地址（双方互配=全互联）
	SyncToken    string   `json:"syncToken,omitempty" toml:"syncToken,omitempty"`
	SyncInterval int64    `json:"syncInterval,omitempty" toml:"syncInterval,omitempty"` //秒（delta 频率）
	SyncName     string   `json:"syncName,omitempty" toml:"syncName,omitempty"`        //本节点对端标识（默认 hostname+pid）
	APIToken     string   `json:"apiToken,omitempty" toml:"apiToken,omitempty"`        //业务清理端点凭证

	//元数据库路径（默认：含本地层=<本地根>/nfs.db；纯云=./nfs-meta/<bucket>/nfs.db）
	MetaPath string `json:"metaPath,omitempty" toml:"metaPath,omitempty"`

	//DeprecatedWarnings 已废弃选项的启动告警（WithUpload/WithRename 等忽略并留痕）
	DeprecatedWarnings []string `json:"-" toml:"-"`

	//替换与历史版本
	AllowReplace   bool   `json:"allowReplace,omitempty" toml:"allowReplace,omitempty"`
	ReplaceService string `json:"replaceService,omitempty" toml:"replaceService,omitempty"`

	AllowHistory           bool     `json:"allowHistory,omitempty" toml:"allowHistory,omitempty"`
	HistoryListService     string   `json:"historyListService,omitempty" toml:"historyListService,omitempty"`
	HistoryDownloadService string   `json:"historyDownloadService,omitempty" toml:"historyDownloadService,omitempty"`
	HistoryExts            []string `json:"historyExts,omitempty" toml:"historyExts,omitempty" label:"历史版本扩展名"`
	HistoryCount           int      `json:"historyCount,omitempty" toml:"historyCount,omitempty"`

	Excludes []string `json:"excludes,omitempty" toml:"excludes,omitempty" label:"排除目录"`

	Includes []string `json:"includes,omitempty" toml:"includes,omitempty" label:"目录"`

	Disable bool `json:"disable,omitempty" toml:"disable,omitempty"`
}

//withDefaults 填充默认值（配置层可见原则：默认值不依赖运行时兜底）
func (s *NFS) withDefaults() *NFS {
	if s.ArchiveAfter <= 0 {
		s.ArchiveAfter = 720
	}
	//旧字段名 DeleteAfter 兼容：语义已改为"进回收站"（T2s）
	if s.RecycleAfter <= 0 && s.DeleteAfter > 0 {
		s.RecycleAfter = s.DeleteAfter
	}
	if s.RecycleAfter <= 0 {
		s.RecycleAfter = 2160
	}
	if s.ArchiveAfterVer <= 0 {
		s.ArchiveAfterVer = s.ArchiveAfter
	}
	if s.RecycleAfterVer <= 0 {
		s.RecycleAfterVer = s.RecycleAfter
	}
	if s.PurgeAfter <= 0 {
		s.PurgeAfter = 168
	}
	if s.EvictInterval <= 0 {
		s.EvictInterval = 600
	}
	if s.DiskHighWatermark <= 0 {
		s.DiskHighWatermark = 85
	}
	if s.DiskLowWatermark <= 0 {
		s.DiskLowWatermark = 70
	}
	if s.SyncInterval <= 0 {
		s.SyncInterval = 30
	}
	//旧 JSON diableUpload:true：上传开关已由"是否配置上传端点"决定，该字段零读取——
	//静默忽略比报错更危险（运维以为禁用生效），归集到启动告警统一打印
	if s.DiableUpload {
		s.DeprecatedWarnings = append(s.DeprecatedWarnings, "diableUpload:上传禁用开关已废止（上传端点是否注册即是否可用），该配置被忽略")
	}
	return s
}

//New 构建NFS配置，默认为对等模式
func New(local string, opts ...Option) *NFS {
	s := &NFS{Local: local}
	for _, opt := range opts {
		opt(s)
	}
	return s.withDefaults()
}

//GetConf 获取主配置信息
func GetConf(cnf conf.IServerConf) (*NFS, error) {
	s := NFS{}
	_, err := cnf.GetSubObject(TypeNodeName, &s)
	if errors.Is(err, conf.ErrNoSetting) {
		s.Disable = true
		return &s, nil
	}
	if err != nil {
		return nil, err
	}

	if b, err := govalidator.ValidateStruct(&s); !b {
		return nil, fmt.Errorf("nfs服务器配置数据有误:%v %v", err, s)
	}
	return s.withDefaults(), nil
}
