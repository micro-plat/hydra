package lnfs

import (
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/lib4go/errs"
)

//Replace 覆盖已有文件内容；受管扩展名先保存历史版本（summary必填）
func (m *Module) Replace(name string, buff []byte, summary string, user string) (string, error) {
	name = filepath.ToSlash(filepath.Clean(name))

	//1.目标必须已存在（本地或集群）
	if !m.Local.Has(name) {
		//未配置集群（单机模式）时跳过远程查询：本地不存在即不存在
		//（远程查询依赖运行时容器，测试/无集群场景不应触达；生产中空master请求亦必然失败，行为等价）
		if m.remoting.masterHost == "" {
			return "", errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", name)
		}
		if err := m.CheckAndDownload(name); err != nil {
			return "", errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", name)
		}
	}

	//2.归档文件先恢复（替换即访问）
	if err := m.ensureActive(name); err != nil {
		return "", err
	}

	//3.受管扩展名：旧内容存历史，摘要必填
	if m.history.track(name) {
		if summary == "" {
			return "", errs.NewErrorf(http.StatusNotAcceptable, "替换%s必须提供变更摘要(summary)", name)
		}
		if user == "" {
			user = "unknown"
		}
		old, err := m.Local.FRead(name)
		if err != nil {
			return "", fmt.Errorf("读取原文件失败:%w", err)
		}
		if err := m.history.Add(name, old, user, summary); err != nil {
			return "", err
		}
	}

	//4.覆盖写入并更新指纹
	if err := m.Local.FWrite(name, buff); err != nil {
		return "", err
	}
	//活指针字段变异须持fpMu（与归档/恢复/Touch/check的点内变异互斥）；
	//GetFP入锁并检查ok：check()并发重建FPS条目时指针可能中途消失（孤儿指针→nil解引用）；
	//FPWrite自身持fpMu（不可重入），须先释放再落盘
	m.Local.fpMu.Lock()
	fp, ok := m.Local.GetFP(name)
	if !ok {
		m.Local.fpMu.Unlock()
		return "", errs.NewErrorf(http.StatusNotFound, "文件指纹丢失:%s", name)
	}
	fp.Size = int64(len(buff))
	fp.ModTime = time.Now()
	fp.ATime = fp.ModTime
	fp.Status = FileStatusActive
	fp.Version++ //内容版本+1：驱动集群内容同步（Task 13按Version比较）；存量文件首次替换0→1
	m.Local.fpMu.Unlock()
	m.Local.markDirty()
	if err := m.Local.FPWrite(m.Local.FPS.Items()); err != nil {
		return "", err
	}

	//5.通知集群（存在性；内容同步依赖Task 13的Merge增强）
	m.async.DoReport(fp.GetMAP())
	return fp.Path, nil
}

//GetHistory 历史变更记录
func (m *Module) GetHistory(name string) (infs.FileHistoryList, error) {
	return m.history.List(name)
}

//GetHistoryFile 读取指定历史版本
func (m *Module) GetHistoryFile(name string, seq int) ([]byte, string, error) {
	return m.history.ReadVersion(name, seq)
}
