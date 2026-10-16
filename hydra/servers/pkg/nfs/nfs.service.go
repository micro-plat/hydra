package nfs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/micro-plat/hydra/conf/server/auth"
	"github.com/micro-plat/hydra/context"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/lib4go/errs"
	"github.com/micro-plat/lib4go/security/md5"
)

// GetDirList 获取本机目录信息
func (c *cnfs) GetDirList(ctx context.IContext) interface{} {
	return c.infs.GetDirList(infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME,
		ctx.Request().GetString(infs.DIRNAME))),
		ctx.Request().GetInt("deep", 1))
}

// Upload 用户上传文件
func (c *cnfs) Upload(ctx context.IContext) interface{} {
	//读取文件
	name := ctx.Request().GetString(infs.FILENAME, "file")
	name, reader, size, err := ctx.Request().GetFile(name)
	if err != nil {
		return err
	}

	//读取内容
	defer reader.Close()
	buff, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	// 判断是否为 HTTP 远程路径
	if strings.HasPrefix(c.c.Local, "http://") || strings.HasPrefix(c.c.Local, "https://") {
		// 调用 HTTP 远程上传
		return c.uploadToHTTP(ctx, name, buff, size)
	}

	// 保存文件
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))

	npath, err := c.infs.Save(filepath.Join(path, name), buff)
	if err != nil {
		return err
	}

	// 处理返回结果
	xpath := fmt.Sprintf("%s/%s", strings.TrimRight(c.c.Domain, "/"), strings.Trim(npath, "/"))
	xpath = strings.Replace(xpath, "\\", "/", -1)
	ctx.Response().AddSpecial(fmt.Sprintf("nfs|%s|%d", name, size))
	return map[string]interface{}{
		"path": xpath,
		"ext":  filepath.Ext(name),
		"size": size,
		"md5":  md5.EncryptBytes(buff),
	}
}

// Download 用户下载文件
func (c *cnfs) Download(ctx context.IContext) interface{} {

	//检查参数
	dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME))
	name := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.FILENAME))
	if name == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求路径中应包含参数 \":%s\"", infs.FILENAME)
	}

	//获取文件
	path := filepath.Join(dir, name)
	buff, tp, err := c.infs.Get(path)
	if err != nil {
		return err
	}

	//写入文件
	//未设置文件头
	ctx.Response().ContentType(tp)
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

// GetFileList 获取本机的指定文件的指纹信息，仅master提供对外查询功能
func (c *cnfs) GetFileList(ctx context.IContext) interface{} {
	return c.infs.GetFileList(infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME,
		ctx.Request().GetString(infs.DIRNAME))),
		ctx.Request().GetString("kw"),
		ctx.Request().GetBool("all", false),
		ctx.Request().GetInt("pi", 0),
		ctx.Request().GetInt("ps", 100))
}

// CreateDir 创建目录
func (c *cnfs) CreateDir(ctx context.IContext) interface{} {
	//检查参数
	dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
	if dir == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求路径中应包含参数 \":%s\"", infs.DIRNAME)
	}
	return c.infs.CreateDir(dir)
}

// RenameDir 重命名目录
func (c *cnfs) RenameDir(ctx context.IContext) interface{} {
	//检查参数
	dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
	ndir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.NDIRNAME, ctx.Request().GetString(infs.NDIRNAME)))
	if dir == "" || ndir == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求路径中应包含参数 \":%s\",\":%s\"", infs.DIRNAME, infs.NDIRNAME)
	}
	if dir == ndir {
		return nil
	}
	return c.infs.Rename(dir, ndir)
}

// ImgScale 缩略图生成
func (c *cnfs) ImgScale(ctx context.IContext) interface{} {
	//检查参数
	dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
	name := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.FILENAME, ctx.Request().GetString(infs.FILENAME)))
	if name == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求路径中应包含参数 \":%s\"", infs.FILENAME)
	}

	//获取文件
	path := filepath.Join(dir, name)
	width := ctx.Request().GetInt("w")
	height := ctx.Request().GetInt("h")
	quality := ctx.Request().GetInt("q")
	buff, ctp, err := c.infs.GetScaleImage(path, width, height, quality)
	if err == nil {
		ctx.Response().ContentType(ctp)
		ctx.Response().GetHTTPReponse().Write(buff)
		return nil
	}
	return err
}

// View 获取PDF预览文件
func (c *cnfs) GetPDF4Preview(ctx context.IContext) interface{} {
	//检查参数
	dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
	name := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.FILENAME, ctx.Request().GetString(infs.FILENAME)))
	if name == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求路径中应包含参数 \":%s\"", infs.FILENAME)
	}

	//获取文件
	path := filepath.Join(dir, name)

	buff, _, err := c.infs.GetPDF4Preview(path)
	if err != nil {
		return err
	}
	// ctx.Response().ContentType(contentType) 直接输出流，无需设置contentType
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

// Replace 替换文件（覆盖原内容，受管扩展名保留历史版本）
func (c *cnfs) Replace(ctx context.IContext) interface{} {
	//读取文件
	name := ctx.Request().GetString(infs.FILENAME, "file")
	name, reader, size, err := ctx.Request().GetFile(name)
	if err != nil {
		return err
	}
	defer reader.Close()
	buff, err := io.ReadAll(reader)
	if err != nil {
		return err
	}

	// 判断是否为 HTTP 远程路径（与 Upload 的 uploadToHTTP 同模式）
	if strings.HasPrefix(c.c.Local, "http://") || strings.HasPrefix(c.c.Local, "https://") {
		return c.replaceToHTTP(ctx, name, buff, size)
	}

	//参数：目标目录、变更摘要、变更人
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	summary := ctx.Request().GetString("summary")
	user := ctx.User().GetUserName()
	if user == "" {
		user = ctx.Request().GetString("userName", "unknown")
	}

	//替换
	npath, err := c.infs.Replace(filepath.Join(path, name), buff, summary, user)
	if err != nil {
		return err
	}

	//处理返回结果
	xpath := fmt.Sprintf("%s/%s", strings.TrimRight(c.c.Domain, "/"), strings.Trim(npath, "/"))
	xpath = strings.Replace(xpath, "\\", "/", -1)
	ctx.Response().AddSpecial(fmt.Sprintf("nfs-replace|%s|%d", name, size))
	return map[string]interface{}{
		"path": xpath,
		"ext":  filepath.Ext(name),
		"size": size,
		"md5":  md5.EncryptBytes(buff),
	}
}

// GetHistory 获取文件历史变更记录
func (c *cnfs) GetHistory(ctx context.IContext) interface{} {
	//path 整参优先（/nfs/history/list 路由无:dir/:name路径参数，仅靠dir+name会取不到）
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	if path == "" {
		dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
		name := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.FILENAME, ctx.Request().GetString(infs.FILENAME)))
		if name == "" {
			return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请传path或\":%s\"+\":%s\"", infs.DIRNAME, infs.FILENAME)
		}
		path = filepath.Join(dir, name)
	}
	list, err := c.infs.GetHistory(path)
	if err != nil {
		return err
	}
	return map[string]interface{}{
		"path":     path,
		"count":    len(list),
		"versions": list,
	}
}

// GetHistoryFile 下载指定历史版本
func (c *cnfs) GetHistoryFile(ctx context.IContext) interface{} {
	//path 整参优先，dir+name 兜底
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	if path == "" {
		dir := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.DIRNAME, ctx.Request().GetString(infs.DIRNAME)))
		name := infs.MultiPath(ctx.Request().Path().Params().GetString(infs.FILENAME, ctx.Request().GetString(infs.FILENAME)))
		if name == "" {
			return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请传path或\":%s\"+\":%s\"", infs.DIRNAME, infs.FILENAME)
		}
		path = filepath.Join(dir, name)
	}
	seq := ctx.Request().GetInt("seq", 0)
	if seq <= 0 {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请求应包含参数 seq")
	}
	buff, ctp, err := c.infs.GetHistoryFile(path, seq)
	if err != nil {
		//下层为plain error（框架归为400且debug模式可能带出服务端路径）——版本不存在语义上是404
		ctx.Log().Warn("nfs.history.read.err", path, seq, err)
		return errs.NewErrorf(http.StatusNotFound, "历史版本不存在:%s[%d]", path, seq)
	}
	ctx.Response().ContentType(ctp)
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

func init() {
	auth.AppendExcludes(infs.NOTEXCLUDES...)
}

// uploadToHTTP 上传文件到 HTTP 远程服务
func (c *cnfs) uploadToHTTP(ctx context.IContext, name string, buff []byte, size int64) interface{} {
	// 获取 Processor 配置中的 ServicePrefix
	processor, err := c.app.GetProcessorConf()
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "获取Processor配置失败: %v", err)
	}
	servicePrefix := strings.Trim(processor.ServicePrefix, "/")

	// 构建 HTTP 请求 URL: c.c.Local + servicePrefix + c.c.UploadService
	baseURL := strings.TrimRight(c.c.Local, "/")
	uploadPath := strings.Trim(c.c.UploadService, "/")
	url := fmt.Sprintf("%s/%s/%s", baseURL, servicePrefix, uploadPath)

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// 创建文件字段
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "创建表单文件失败: %v", err)
	}

	// 写入文件内容
	if _, err := part.Write(buff); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "写入文件内容失败: %v", err)
	}

	// 关闭 writer 以完成 multipart 写入
	if err := writer.Close(); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "关闭 writer 失败: %v", err)
	}

	// 创建 HTTP 请求
	req, err := http.NewRequest("POST", url, body)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "创建HTTP请求失败: %v", err)
	}

	// 设置 Content-Type 为 multipart/form-data，包含 boundary
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// 发送请求（不设置超时：Timeout为0，等待远程服务完成）
	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "发送HTTP请求失败: %v", err)
	}
	defer resp.Body.Close()

	// 检查响应状态
	if resp.StatusCode != http.StatusOK {
		return errs.NewErrorf(resp.StatusCode, "远程上传失败，URL: %s, 状态码: %d", url, resp.StatusCode)
	}

	// 处理返回结果 - 尝试解析远程服务返回的 JSON
	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "远程服务返回无效 JSON: %v", err)
	}

	ctx.Response().AddSpecial("nfs-remote")
	return result
}

// replaceToHTTP 代理替换请求到 HTTP 远程服务（仿 uploadToHTTP）
func (c *cnfs) replaceToHTTP(ctx context.IContext, name string, buff []byte, size int64) interface{} {
	// 获取 Processor 配置中的 ServicePrefix
	processor, err := c.app.GetProcessorConf()
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "获取Processor配置失败: %v", err)
	}
	servicePrefix := strings.Trim(processor.ServicePrefix, "/")

	// 构建 HTTP 请求 URL: c.c.Local + servicePrefix + c.c.ReplaceService
	baseURL := strings.TrimRight(c.c.Local, "/")
	replacePath := strings.Trim(c.c.ReplaceService, "/")
	url := fmt.Sprintf("%s/%s/%s", baseURL, servicePrefix, replacePath)

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// 创建文件字段
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "创建表单文件失败: %v", err)
	}

	// 写入文件内容
	if _, err := part.Write(buff); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "写入文件内容失败: %v", err)
	}

	//透传目标目录与变更信息（代理请求无用户会话，变更人以userName字段传递）
	for k, v := range map[string]string{
		"path":     ctx.Request().GetString("path"),
		"summary":  ctx.Request().GetString("summary"),
		"userName": ctx.User().GetUserName(),
	} {
		if v != "" {
			if err := writer.WriteField(k, v); err != nil {
				return errs.NewErrorf(http.StatusInternalServerError, "写入表单字段失败: %v", err)
			}
		}
	}

	// 关闭 writer 以完成 multipart 写入
	if err := writer.Close(); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "关闭表单失败: %v", err)
	}

	// 创建 HTTP 请求
	req, err := http.NewRequest("POST", url, body)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "创建HTTP请求失败: %v", err)
	}

	// 设置 Content-Type 为 multipart/form-data，包含 boundary
	req.Header.Set("Content-Type", writer.FormDataContentType())

	// 发送请求（不设置超时：Timeout为0，等待远程服务完成）
	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "发送HTTP请求失败: %v", err)
	}
	defer resp.Body.Close()

	// 检查响应状态
	if resp.StatusCode != http.StatusOK {
		return errs.NewErrorf(resp.StatusCode, "远程替换失败，URL: %s, 状态码: %d", url, resp.StatusCode)
	}

	// 处理返回结果 - 尝试解析远程服务返回的 JSON
	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return errs.NewErrorf(http.StatusInternalServerError, "远程服务返回无效 JSON: %v", err)
	}

	ctx.Response().AddSpecial("nfs-replace-remote")
	return result
}
