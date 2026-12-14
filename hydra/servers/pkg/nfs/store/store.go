//Package store 存储原语抽象层（设计 §11.1）
//
//模式核心（三模式路径规则、元数据、生命周期、回收站、同步）不直接触碰文件系统/对象存储，
//统一经 Primitives 接口访问物理层；local/aliyun-oss/huawei-obs 三后端实现同一接口。
//对象键/相对路径恒为 slash 逻辑路径（自描述命名：ver/ ref/ sct/ .archive/ .recycle/）。
package store

import (
	"io"
	"os"
)

//ErrNotExist 对象不存在哨兵（各后端统一返回，调用方 errors.Is 判定）
var ErrNotExist = os.ErrNotExist

//ObjectInfo 物理对象信息（DB 重建/对账用）
type ObjectInfo struct {
	Path  string `json:"path"`  //逻辑路径（slash）
	Size  int64  `json:"size"`  //字节
	Mtime int64  `json:"mtime"` //unix 秒
}

//Primitives 存储原语：写入/读取/移动/删除/枚举/探测
//
//Move 表达归档/回收/恢复的全部物理迁移（本地=rename；云=服务器侧 Copy+Delete）；
//Delete 仅物理删除（墓碑/清行等语义由模式核心负责）。
type Primitives interface {
	//Put 写入对象（云后端大对象自动分片）；size<=0 时按 reader 实际内容写入
	Put(path string, r io.Reader, size int64) error
	//Get 读取对象（流式，调用方负责 Close）
	Get(path string) (io.ReadCloser, error)
	//Move 移动对象（目标不存在时覆盖语义）
	Move(from, to string) error
	//Delete 删除对象（不存在不报错）
	Delete(path string) error
	//List 递归枚举前缀下全部对象（含 .archive/.recycle 等内部前缀，由调用方分类）
	List(prefix string) ([]ObjectInfo, error)
	//Stat 探测对象（不存在时返回 nil,false,nil）
	Stat(path string) (*ObjectInfo, bool, error)
	//Local 是否含本地目录层（静态直读/恢复钩子/磁盘水位仅本地有意义）
	Local() bool
	//LocalRoot 本地层根目录（本地/冷热分层后端返回 true；纯云后端返回 false）
	//——nfs.db/.history/静态面挂载点与磁盘水位监测点
	LocalRoot() (string, bool)
	//Close 释放后端资源（云客户端连接等）
	Close() error
}
