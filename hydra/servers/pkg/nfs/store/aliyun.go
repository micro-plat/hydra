package store

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

//AliyunOSS 阿里云 OSS 后端：对象键=逻辑路径（与本地目录同一套自描述命名）
type AliyunOSS struct {
	client *oss.Client
	bucket *oss.Bucket
}

//NewAliyunOSS 构建阿里云 OSS 后端（CloudNFS="aliyun-oss"，Local=bucket，Endpoint/AK/SK 沿用现有 conf 字段）
func NewAliyunOSS(endpoint, ak, sk, bucket string) (*AliyunOSS, error) {
	client, err := oss.New(endpoint, ak, sk)
	if err != nil {
		return nil, fmt.Errorf("初始化阿里云OSS客户端失败:%w", err)
	}
	bk, err := client.Bucket(bucket)
	if err != nil {
		return nil, fmt.Errorf("获取OSS bucket失败(%s):%w", bucket, err)
	}
	return &AliyunOSS{client: client, bucket: bk}, nil
}

func isOSSNotExist(err error) bool {
	se, ok := err.(oss.ServiceError)
	return ok && se.StatusCode == http.StatusNotFound
}

//Put 写入对象；大对象（>100MB）自动分片上传（spool 到临时文件后 UploadFile，断点续传列后续项）
func (a *AliyunOSS) Put(p string, r io.Reader, size int64) error {
	if size > 100*1024*1024 {
		tmp, err := os.CreateTemp("", "nfs-oss-spool-*.tmp")
		if err != nil {
			return fmt.Errorf("创建分片上传临时文件失败:%w", err)
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		_, cerr := io.Copy(tmp, r)
		tmp.Close()
		if cerr != nil {
			return fmt.Errorf("分片上传临时文件写入失败:%w", cerr)
		}
		if err := a.bucket.UploadFile(p, tmpName, 10*1024*1024); err != nil {
			return fmt.Errorf("OSS分片上传失败(%s):%w", p, err)
		}
		return nil
	}
	if err := a.bucket.PutObject(p, r); err != nil {
		return fmt.Errorf("OSS写入对象失败(%s):%w", p, err)
	}
	return nil
}

func (a *AliyunOSS) Get(p string) (io.ReadCloser, error) {
	body, err := a.bucket.GetObject(p)
	if err != nil {
		if isOSSNotExist(err) {
			return nil, ErrNotExist
		}
		return nil, fmt.Errorf("OSS读取对象失败(%s):%w", p, err)
	}
	return body, nil
}

//Move = CopyObject + DeleteObject（同 bucket 服务器侧拷贝，无下载流量）
func (a *AliyunOSS) Move(from, to string) error {
	//幂等：源失+目标在＝本次移动已完成（Move 先行、后续事务失败重试/并发方已完成时
	//源已不在；local 同款语义——按失败处理会把行卡死在旧状态直到对账）
	if _, ok, err := a.Stat(from); err == nil && !ok {
		if _, ok2, _ := a.Stat(to); ok2 {
			return nil
		}
		return ErrNotExist
	}
	if _, err := a.bucket.CopyObject(from, to); err != nil {
		if isOSSNotExist(err) {
			return ErrNotExist
		}
		return fmt.Errorf("OSS拷贝对象失败(%s→%s):%w", from, to, err)
	}
	if err := a.bucket.DeleteObject(from); err != nil {
		return fmt.Errorf("OSS移动后删除源对象失败(%s):%w", from, err)
	}
	return nil
}

func (a *AliyunOSS) Delete(p string) error {
	if err := a.bucket.DeleteObject(p); err != nil && !isOSSNotExist(err) {
		return fmt.Errorf("OSS删除对象失败(%s):%w", p, err)
	}
	return nil
}

func (a *AliyunOSS) List(prefix string) ([]ObjectInfo, error) {
	list := make([]ObjectInfo, 0, 128)
	marker := ""
	for {
		result, err := a.bucket.ListObjects(oss.Prefix(prefix), oss.Marker(marker), oss.MaxKeys(1000))
		if err != nil {
			return nil, fmt.Errorf("OSS枚举对象失败(%s):%w", prefix, err)
		}
		for _, o := range result.Objects {
			list = append(list, ObjectInfo{
				Path:  o.Key,
				Size:  o.Size,
				Mtime: o.LastModified.Unix(),
			})
		}
		if !result.IsTruncated {
			return list, nil
		}
		marker = result.NextMarker
	}
}

func (a *AliyunOSS) Stat(p string) (*ObjectInfo, bool, error) {
	header, err := a.bucket.GetObjectMeta(p)
	if err != nil {
		if isOSSNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("OSS探测对象失败(%s):%w", p, err)
	}
	size, _ := strconv.ParseInt(header.Get("Content-Length"), 10, 64)
	mtime := int64(0)
	if t, perr := http.ParseTime(header.Get("Last-Modified")); perr == nil {
		mtime = t.Unix()
	}
	return &ObjectInfo{Path: p, Size: size, Mtime: mtime}, true, nil
}

func (a *AliyunOSS) Local() bool  { return false }
func (a *AliyunOSS) Close() error { return nil }

//LocalRoot 纯云后端无本地层
func (a *AliyunOSS) LocalRoot() (string, bool) { return "", false }
