package nfs

import "fmt"

//Option 配置选项
type Option func(*NFS)

//WithRename 显式开启上传GUID重命名（存储名=GUID+原扩展名，规避中文/特殊字符文件名入路径）。
//重命名本为默认行为，此选项用于配置显式声明——防默认翻转/误配 keepName 时静默漂移；
//与 WithKeepName 同配时以此为准（显式开启优先）。原始名保留在元数据 OrigName 与响应 name 字段
func WithRename() Option {
	return func(a *NFS) {
		a.Rename = true
	}
}

//WithKeepName 上传保留原始文件名入路径（关闭默认的 GUID 重命名）。
//默认行为：三模式上传端点（sct/ver/ref）存储名重命名为 GUID+原扩展名，规避中文/特殊字符
//文件名入路径；原始名保留在元数据 OrigName 与响应 name 字段，读取/下载按路径寻址不受影响
func WithKeepName() Option {
	return func(a *NFS) {
		a.KeepName = true
	}
}

//WithWatch 启动文件夹监控（已废止：Watch/fsnotify 对账机制退役；此选项被忽略并留启动告警）
func WithWatch() Option {
	return func(a *NFS) {
		a.DeprecatedWarnings = append(a.DeprecatedWarnings, "WithWatch:文件夹监控机制已退役（DB 对账取代），该选项被忽略")
	}
}

//WithDisableUpload 禁用上传文件（已废止：上传开关由是否配置 UploadSctService/UploadVerService/
//UploadRefService 决定，此选项被忽略并留启动告警）
func WithDisableUpload() Option {
	return func(a *NFS) {
		a.DeprecatedWarnings = append(a.DeprecatedWarnings, "WithDisableUpload:上传禁用开关已废止（上传端点是否注册即是否可用），该选项被忽略")
	}
}

//WithUpload 设置上传服务名称（已废止：/nfs/upload 下线；此选项被忽略并留启动告警，改用 WithUploadSct）
func WithUpload(service string) Option {
	return func(a *NFS) {
		a.DeprecatedWarnings = append(a.DeprecatedWarnings, fmt.Sprintf("WithUpload(%s):/nfs/upload 已下线，该选项被忽略（改用 WithUploadSct 同路径策略）", service))
	}
}

//WithScaleImage 压缩图片文件服务
func WithScaleImage(service string) Option {
	return func(a *NFS) {
		a.AllowScaleImage = true
		a.ScaleImageService = service
	}
}

//WithListFile 列出文件服务
func WithListFile(service string) Option {
	return func(a *NFS) {
		a.AllowListFile = true
		a.ListFileService = service
	}
}

//WithListDir 列出目录服务
func WithListDir(service string) Option {
	return func(a *NFS) {
		a.AllowListDir = true
		a.ListDirService = service
	}
}

//WithDownload 允许下载文件
func WithDownload(service string) Option {
	return func(a *NFS) {
		a.AllowDownload = true
		a.DownloadService = service
	}
}

//WithPreview 允许预览
func WithPreview(service string) Option {
	return func(a *NFS) {
		a.AllowPreview = true
		a.PreviewService = service
	}
}

//WithCreateDir 允许创建目录
func WithCreateDir(service string) Option {
	return func(a *NFS) {
		a.AllowCreateDir = true
		a.CreateDirService = service
	}
}

//WithRenameDir 重命名目录（已废止：/nfs/create/:dir/:ndir 下线（D12 死功能）；此选项被忽略并留启动告警）
func WithRenameDir(service string) Option {
	return func(a *NFS) {
		a.DeprecatedWarnings = append(a.DeprecatedWarnings, fmt.Sprintf("WithRenameDir(%s):目录重命名端点已下线，该选项被忽略", service))
	}
}

//WithEvict 启用文件淘汰，参数：零散归档时长 T1s(h)、转回收时长 T2s(h)、清扫间隔(秒)、磁盘高水位(%)、低水位(%)
//（兼容旧签名：旧 DeleteAfter 语义在此映射为 T2s"进回收站"；版本模式独立阈值用 WithEvictVer）
func WithEvict(archiveAfter int64, recycleAfter int64, interval int64, high int, low int) Option {
	return func(a *NFS) {
		a.EnableEvict = true
		a.ArchiveAfter = archiveAfter
		a.RecycleAfter = recycleAfter
		a.EvictInterval = interval
		a.DiskHighWatermark = high
		a.DiskLowWatermark = low
	}
}

//WithReplace 文件替换服务
func WithReplace(service string) Option {
	return func(a *NFS) {
		a.AllowReplace = true
		a.ReplaceService = service
	}
}

//WithHistory 历史版本服务，参数：清单服务、版本下载服务
func WithHistory(listService string, downloadService string) Option {
	return func(a *NFS) {
		a.AllowHistory = true
		a.HistoryListService = listService
		a.HistoryDownloadService = downloadService
	}
}

//WithHistoryExts 需要保留历史的扩展名（不含点、小写）
func WithHistoryExts(exts ...string) Option {
	return func(a *NFS) { a.HistoryExts = exts }
}

//WithHistoryCount 历史版本保留数量
func WithHistoryCount(count int) Option {
	return func(a *NFS) { a.HistoryCount = count }
}

//WithHWOBS 使用华为OBS
func WithHWOBS(ak string, sk string, bucket string, endpoint string) Option {
	return func(a *NFS) {
		a.CloudNFS = "OBS"
		a.AccessKey = ak
		a.SecretKey = sk
		a.Local = bucket
		a.Endpoint = endpoint
	}
}

//WithInclude 只包含目录
func WithIncludes(name ...string) Option {
	return func(a *NFS) {
		a.Includes = name
	}
}

//WithExcludes 排除目录
func WithExcludes(name ...string) Option {
	return func(a *NFS) {
		a.Excludes = name
	}
}

//WithDomain 下载域名
func WithDomain(domain string) Option {
	return func(a *NFS) {
		a.Domain = domain
	}
}

//WithDisable 关闭
func WithDisable() Option {
	return func(a *NFS) {
		a.Disable = true
	}
}

//WithEnable 开启
func WithEnable() Option {
	return func(a *NFS) {
		a.Disable = false
	}
}

//WithUploadSct 零散模式上传端点（显式配置才注册；可沿用原 /nfs/upload 路径实现零前端改动升级）
func WithUploadSct(service string) Option {
	return func(a *NFS) {
		a.UploadSctService = service
	}
}

//WithUploadVer 版本模式上传端点（显式配置才注册）
func WithUploadVer(service string) Option {
	return func(a *NFS) {
		a.UploadVerService = service
	}
}

//WithUploadRef 标识模式上传端点（显式配置才注册）
func WithUploadRef(service string) Option {
	return func(a *NFS) {
		a.UploadRefService = service
	}
}

//WithVer 版本端点组，参数：最新版读取、指定版读取、版本列表
func WithVer(latestService string, getService string, listService string) Option {
	return func(a *NFS) {
		a.VerLatestService = latestService
		a.VerGetService = getService
		a.VerListService = listService
	}
}

//WithRef 标识端点组，参数：文件列表、删除
func WithRef(listService string, deleteService string) Option {
	return func(a *NFS) {
		a.RefListService = listService
		a.RefDeleteService = deleteService
	}
}

//WithRefGet 标识按 fileID 读取端点（可独立于 WithRef 单独配置）
func WithRefGet(service string) Option {
	return func(a *NFS) {
		a.RefGetService = service
	}
}

//WithRecycle 回收站端点组，参数：列表、恢复
func WithRecycle(listService string, restoreService string) Option {
	return func(a *NFS) {
		a.RecycleListService = listService
		a.RecycleRestoreService = restoreService
	}
}

//WithGet 通用认证读取端点（任意逻辑路径，含归档自动恢复）
func WithGet(service string) Option {
	return func(a *NFS) {
		a.GetService = service
	}
}

//WithDelete 业务清理端点组，参数：单文件删除、批量删除
func WithDelete(service string, batchService string) Option {
	return func(a *NFS) {
		a.DeleteService = service
		a.DeleteBatchService = batchService
	}
}

//WithEvictVer 版本模式独立淘汰阈值（T1v 归档时长、T2v 转回收时长，单位小时；零散走 WithEvict）
//
//联动启用淘汰：sweeper 全程以 EnableEvict 为总闸，只配版本阈值不启用会导致
//"配了阈值却永不清扫"的静默失效；零散阈值缺省用默认值（与不配 WithEvict 时一致）
func WithEvictVer(archiveAfter int64, recycleAfter int64) Option {
	return func(a *NFS) {
		a.EnableEvict = true
		a.ArchiveAfterVer = archiveAfter
		a.RecycleAfterVer = recycleAfter
	}
}

//WithPurge 回收站保留期 T3（小时）；确需立即释放空间由运维清空 .recycle 或调低此值
func WithPurge(hours int64) Option {
	return func(a *NFS) {
		a.PurgeAfter = hours
	}
}

//WithMaxVersions 模式一版本数上限（0=不限，超出时最旧版本立即下沉归档）
func WithMaxVersions(n int) Option {
	return func(a *NFS) {
		a.MaxVersions = n
	}
}

//WithSyncPeers 跨服务同步对端地址（双方互配=全互联）
func WithSyncPeers(urls ...string) Option {
	return func(a *NFS) {
		a.SyncPeers = urls
	}
}

//WithSyncToken 内部同步端点校验凭证（对端请求头 X-NFS-Token）
func WithSyncToken(token string) Option {
	return func(a *NFS) {
		a.SyncToken = token
	}
}

//WithSyncInterval delta 增量同步频率（秒，默认 30；snapshot 固定 1h+启动时）
func WithSyncInterval(seconds int64) Option {
	return func(a *NFS) {
		a.SyncInterval = seconds
	}
}

//WithSyncName 本节点对端标识（peers 表主键；默认 hostname+pid）
func WithSyncName(name string) Option {
	return func(a *NFS) {
		a.SyncName = name
	}
}

//WithAPIToken 业务程序调用清理端点凭证（请求头 X-NFS-Token + 必填 X-NFS-Actor）
func WithAPIToken(token string) Option {
	return func(a *NFS) {
		a.APIToken = token
	}
}

//WithMetaPath 元数据库路径（默认：本地后端=<root>/nfs.db；云后端=./nfs-meta/<bucket>/nfs.db）
func WithMetaPath(path string) Option {
	return func(a *NFS) {
		a.MetaPath = path
	}
}

//WithCloudNFS 云对象存储后端，provider=aliyun-oss / huawei-obs（旧配置 CloudNFS="OBS" 兼容映射华为）
func WithCloudNFS(provider string, endpoint string, ak string, sk string, bucket string) Option {
	return func(a *NFS) {
		a.CloudNFS = provider
		a.Endpoint = endpoint
		a.AccessKey = ak
		a.SecretKey = sk
		a.Local = bucket
	}
}

//WithHotDir 云配置下的本地热层根目录（工作区/nfs.db/.history 落位；默认 ./nfs-files/<bucket>）。
//仅云配置（WithCloudNFS/WithHWOBS）时生效，纯本地模式忽略
func WithHotDir(dir string) Option {
	return func(a *NFS) {
		a.HotDir = dir
	}
}
