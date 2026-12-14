package store

import (
	"fmt"
	"io"
	"strings"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/obs/obs"
)

//HuaweiOBS 华为云 OBS 后端：对象键=逻辑路径（自描述命名与本地目录同一套）
type HuaweiOBS struct {
	client *obs.ObsClient
	bucket string
}

//NewHuaweiOBS 构建华为 OBS 后端（旧配置 CloudNFS="OBS" + 四件套原样兼容，行为升级）
func NewHuaweiOBS(ak, sk, bucket, endpoint string) (*HuaweiOBS, error) {
	client, err := obs.New(ak, sk, endpoint)
	if err != nil {
		return nil, fmt.Errorf("初始化华为OBS客户端失败:%w", err)
	}
	return &HuaweiOBS{client: client, bucket: bucket}, nil
}

func isOBSNotExist(err error) bool {
	oe, ok := err.(obs.ObsError)
	return ok && oe.StatusCode == 404
}

func (h *HuaweiOBS) Put(p string, r io.Reader, size int64) error {
	input := &obs.PutObjectInput{}
	input.Bucket = h.bucket
	input.Key = p
	input.Body = r
	input.ContentLength = size
	if _, err := h.client.PutObject(input); err != nil {
		return fmt.Errorf("OBS写入对象失败(%s):%w", p, err)
	}
	return nil
}

func (h *HuaweiOBS) Get(p string) (io.ReadCloser, error) {
	input := &obs.GetObjectInput{}
	input.Bucket = h.bucket
	input.Key = p
	output, err := h.client.GetObject(input)
	if err != nil {
		if isOBSNotExist(err) {
			return nil, ErrNotExist
		}
		return nil, fmt.Errorf("OBS读取对象失败(%s):%w", p, err)
	}
	return output.Body, nil
}

//Move = CopyObject + DeleteObject（同 bucket 服务器侧拷贝，无下载流量）
func (h *HuaweiOBS) Move(from, to string) error {
	//幂等：源失+目标在＝本次移动已完成（Move 先行、后续事务失败重试/并发方已完成时
	//源已不在；local 同款语义——按失败处理会把行卡死在旧状态直到对账）
	if _, ok, err := h.Stat(from); err == nil && !ok {
		if _, ok2, _ := h.Stat(to); ok2 {
			return nil
		}
		return ErrNotExist
	}
	cp := &obs.CopyObjectInput{}
	cp.Bucket = h.bucket
	cp.Key = to
	cp.CopySourceBucket = h.bucket
	cp.CopySourceKey = from
	if _, err := h.client.CopyObject(cp); err != nil {
		if isOBSNotExist(err) {
			return ErrNotExist
		}
		return fmt.Errorf("OBS拷贝对象失败(%s→%s):%w", from, to, err)
	}
	if err := h.Delete(from); err != nil {
		return fmt.Errorf("OBS移动后删除源对象失败(%s):%w", from, err)
	}
	return nil
}

func (h *HuaweiOBS) Delete(p string) error {
	input := &obs.DeleteObjectInput{}
	input.Bucket = h.bucket
	input.Key = p
	if _, err := h.client.DeleteObject(input); err != nil {
		if isOBSNotExist(err) {
			return nil
		}
		return fmt.Errorf("OBS删除对象失败(%s):%w", p, err)
	}
	return nil
}

func (h *HuaweiOBS) List(prefix string) ([]ObjectInfo, error) {
	list := make([]ObjectInfo, 0, 128)
	marker := ""
	for {
		input := &obs.ListObjectsInput{}
		input.Bucket = h.bucket
		input.Prefix = prefix
		input.MaxKeys = 1000
		input.Marker = marker
		output, err := h.client.ListObjects(input)
		if err != nil {
			return nil, fmt.Errorf("OBS枚举对象失败(%s):%w", prefix, err)
		}
		for _, c := range output.Contents {
			list = append(list, ObjectInfo{
				Path:  c.Key,
				Size:  c.Size,
				Mtime: c.LastModified.Unix(),
			})
		}
		if !output.IsTruncated {
			return list, nil
		}
		next := output.NextMarker
		if strings.TrimSpace(next) == "" {
			if len(output.Contents) == 0 {
				return list, nil
			}
			next = output.Contents[len(output.Contents)-1].Key
		}
		marker = next
	}
}

func (h *HuaweiOBS) Stat(p string) (*ObjectInfo, bool, error) {
	input := &obs.GetObjectMetadataInput{}
	input.Bucket = h.bucket
	input.Key = p
	output, err := h.client.GetObjectMetadata(input)
	if err != nil {
		if isOBSNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("OBS探测对象失败(%s):%w", p, err)
	}
	return &ObjectInfo{Path: p, Size: output.ContentLength, Mtime: output.LastModified.Unix()}, true, nil
}

func (h *HuaweiOBS) Local() bool  { return false }
func (h *HuaweiOBS) Close() error { h.client.Close(); return nil }

//LocalRoot 纯云后端无本地层
func (h *HuaweiOBS) LocalRoot() (string, bool) { return "", false }
