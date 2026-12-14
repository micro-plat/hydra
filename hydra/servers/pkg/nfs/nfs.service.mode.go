package nfs

import (
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/micro-plat/hydra/context"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/mnfs"
	"github.com/micro-plat/lib4go/errs"
)

//三模式端点处理器（设计 §HTTP 服务面）
//
//注册规则：显式配置对应 Service 名才注册（nfs.go registry 表驱动）；
//凭证：配置 APIToken 时全部要求请求头 X-NFS-Token 一致；操作人取 X-NFS-Actor → 会话用户 → userName。

//checkAPIToken 业务端点凭证校验
func (c *cnfs) checkAPIToken(ctx context.IContext) error {
	if c.c.APIToken == "" {
		return nil
	}
	//头名大小写不敏感：入站键被 net/http 规范化为 X-Nfs-Token（RFC 7230）
	if infs.HeaderOf(ctx.Request().Headers(), "X-NFS-Token") != c.c.APIToken {
		return errs.NewError(http.StatusUnauthorized, "API凭证无效")
	}
	return nil
}

//actorOf 操作人：请求头 → 会话 → 参数 → unknown
func (c *cnfs) actorOf(ctx context.IContext) string {
	if a := infs.HeaderOf(ctx.Request().Headers(), "X-NFS-Actor"); a != "" {
		return a
	}
	if u := ctx.User().GetUserName(); u != "" {
		return u
	}
	return ctx.Request().GetString("userName", "unknown")
}

//modeModule 元数据模块断言（http代理模式无元数据能力）
func (c *cnfs) modeModule() (*mnfs.Module, error) {
	m, ok := c.infs.(*mnfs.Module)
	if !ok {
		return nil, errs.NewErrorf(http.StatusNotImplemented, "当前存储模式不支持元数据端点")
	}
	return m, nil
}

//fileOf 读取 multipart 上传文件（文件名经合法性校验：客户端可控，拼路径前必须先验）
func (c *cnfs) fileOf(ctx context.IContext) (string, []byte, error) {
	field := ctx.Request().GetString(infs.FILENAME, "file")
	name, reader, _, err := ctx.Request().GetFile(field)
	if err != nil {
		return "", nil, err
	}
	defer reader.Close()
	//原始文件名不得携带分隔符/穿越段：path.Join+Clean 会把 "../../ver/x" 洗出目标
	//前缀，落库后污染版本命名空间；模块侧 sanitizeName 只看 base 段拦不住整名拼接
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", nil, errs.NewErrorf(http.StatusNotAcceptable, "文件名非法:%q", name)
	}
	buff, err := io.ReadAll(reader)
	if err != nil {
		return "", nil, err
	}
	return name, buff, nil
}

//xpath 逻辑路径转外部URL路径（拼Domain前缀）
func (c *cnfs) xpath(logical string) string {
	if c.c.Domain == "" {
		return logical
	}
	return strings.Replace(fmt.Sprintf("%s/%s", strings.TrimRight(c.c.Domain, "/"), strings.Trim(logical, "/")), "\\", "/", -1)
}

//rowMap 行 → 响应映射
func (c *cnfs) rowMap(row *meta.FileRow) map[string]interface{} {
	return map[string]interface{}{
		"path":        c.xpath(row.Path),
		"mode":        row.Mode,
		"ref_id":      row.RefID,
		"ver_id":      row.VerID,
		"file_id":     row.FileID,
		"name":        row.OrigName,
		"ext":         row.Ext,
		"size":        row.Size,
		"md5":         row.MD5,
		"content_ver": row.ContentVer,
		"status":      statusName(row.Status),
	}
}

//rowsMap 行集 → 响应映射（含时间列）
func (c *cnfs) rowsMap(rows []*meta.FileRow) []map[string]interface{} {
	list := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		m := c.rowMap(row)
		m["time"] = time.Unix(row.ATime, 0).Format("2006/01/02 15:04:05")
		list = append(list, m)
	}
	return list
}

func statusName(s int) string {
	switch s {
	case meta.StatusArchived:
		return "archived"
	case meta.StatusRecycled:
		return "recycled"
	default:
		return "active"
	}
}

//UploadSct 模式三上传（零散区 sct/ 前缀）
func (c *cnfs) UploadSct(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	//http 代理模式：multipart 转发远端（设计 §2.4 代理后端行为不变；目标取
	//UploadService，缺省 /nfs/upload——远端为旧版时原样承接，远端升级到新版后
	//须把远端 UploadSctService 配成同路径才可继续承接代理流量）
	if strings.HasPrefix(c.c.Local, "http://") || strings.HasPrefix(c.c.Local, "https://") {
		name, buff, err := c.fileOf(ctx)
		if err != nil {
			return err
		}
		return c.uploadToHTTP(ctx, name, buff, int64(len(buff)))
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	name, buff, err := c.fileOf(ctx)
	if err != nil {
		return err
	}
	upath := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	//path 可选（空=文件名平铺到 sct 根）：不发 path 的旧客户端从 /nfs/upload 平移时
	//不再406，与旧版"根目录平铺"仅差 sct/ 命名空间前缀；穿越/保留首段仍拒绝
	for _, seg := range strings.Split(upath, "/") {
		if seg == ".." || seg == "." {
			return errs.NewErrorf(http.StatusNotAcceptable, "路径非法(禁穿越):%s", upath)
		}
	}
	if upath != "" {
		switch strings.ToLower(strings.Split(strings.Trim(upath, "/"), "/")[0]) {
		case "ver", "ref", "sct", "tmp", ".archive", ".recycle", ".history", ".fp":
			return errs.NewErrorf(http.StatusNotAcceptable, "路径首段为保留名(ver/ref/sct/tmp及内部目录):%s", upath)
		}
	}
	//逻辑路径恒/分隔（Windows下filepath.Join产出的\无法与DB行/静态URL匹配）。
	//存储名默认GUID重命名（规避中文文件名入路径），原始名记入 OrigName（响应 name 字段）
	row, err := m.UploadSct(path.Join("sct", upath, m.StoreName(name)), buff, c.actorOf(ctx), name)
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial(fmt.Sprintf("nfs-sct|%s|%d", name, len(buff)))
	return c.rowMap(row)
}

//UploadVer 模式一上传（ref + 显示名，服务端生成 ver_id）
func (c *cnfs) UploadVer(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	name, buff, err := c.fileOf(ctx)
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	name = ctx.Request().GetString("name", name)
	row, err := m.UploadVer(ref, name, buff, c.actorOf(ctx))
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial(fmt.Sprintf("nfs-ver|%s|%s|%d", ref, row.VerID, len(buff)))
	return c.rowMap(row)
}

//UploadRef 模式二上传（ref + 显示名，服务端生成 GUID fileID）
func (c *cnfs) UploadRef(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	name, buff, err := c.fileOf(ctx)
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	name = ctx.Request().GetString("name", name)
	row, err := m.UploadRef(ref, name, buff, c.actorOf(ctx))
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial(fmt.Sprintf("nfs-ref|%s|%s|%d", ref, row.FileID, len(buff)))
	return c.rowMap(row)
}

//VerLatest 模式一最新版本读取（内容流）
func (c *cnfs) VerLatest(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	row, err := m.VerLatest(ref)
	if err != nil {
		return err
	}
	buff, ctp, err := c.infs.Get(row.Path)
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial("nfs-ver-latest")
	ctx.Response().Header("X-NFS-VerID", row.VerID)
	ctx.Response().ContentType(ctp)
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

//VerGet 模式一指定版本读取（内容流）
func (c *cnfs) VerGet(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	ver := ctx.Request().GetString("ver")
	row, buff, err := m.VerGet(ref, ver)
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial("nfs-ver-get")
	ctx.Response().Header("X-NFS-VerID", row.VerID)
	ctx.Response().ContentType(infs.GetContentType(row.Path))
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

//VerList 模式一版本清单
func (c *cnfs) VerList(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	rows, err := m.VerList(ref)
	if err != nil {
		return err
	}
	return map[string]interface{}{
		"ref":      ref,
		"count":    len(rows),
		"versions": c.rowsMap(rows),
	}
}

//RefList 模式二标识清单（含回收项供审计）
func (c *cnfs) RefList(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	ref := ctx.Request().GetString("ref")
	rows, err := m.RefList(ref)
	if err != nil {
		return err
	}
	return map[string]interface{}{
		"ref":   ref,
		"count": len(rows),
		"files": c.rowsMap(rows),
	}
}

//RefGet 模式二按 fileID 读取（内容流）
func (c *cnfs) RefGet(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	fileID := ctx.Request().GetString("file_id")
	row, buff, err := m.RefGetByFileID(fileID)
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial("nfs-ref-get")
	ctx.Response().Header("X-NFS-FileID", row.FileID)
	ctx.Response().ContentType(infs.GetContentType(row.Path))
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

//RefDelete 模式二按 fileID 业务删除
func (c *cnfs) RefDelete(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	fileID := ctx.Request().GetString("file_id")
	row, ok, gerr := m.FileByFileID(fileID)
	if gerr != nil {
		return gerr
	}
	if !ok {
		return errs.NewErrorf(http.StatusNotFound, "文件不存在:%s", fileID)
	}
	if _, derr := m.Delete(row.Path, c.actorOf(ctx)); derr != nil {
		return derr
	}
	return map[string]interface{}{"file_id": fileID, "path": row.Path, "deleted": true}
}

//RecycleList 回收站清单（mode 过滤 + 剩余保留秒数）
func (c *cnfs) RecycleList(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	mode := ctx.Request().GetInt("mode", -1)
	rows, err := m.RecycleList(mode, ctx.Request().GetInt("pi", 0), ctx.Request().GetInt("ps", 100))
	if err != nil {
		return err
	}
	files := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		im := c.rowMap(row)
		im["time"] = time.Unix(row.StageTime, 0).Format("2006/01/02 15:04:05")
		im["remain"] = m.RecycleRemain(row)
		files = append(files, im)
	}
	return map[string]interface{}{"count": len(files), "files": files}
}

//RecycleRestore 回收站恢复（撤墓碑 + 回工作区）
func (c *cnfs) RecycleRestore(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	row, err := m.RecycleRestore(path)
	if err != nil {
		return err
	}
	return c.rowMap(row)
}

//GetFile 通用认证读取（任意逻辑路径；归档自动恢复）
func (c *cnfs) GetFile(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	if path == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请传path")
	}
	buff, ctp, err := c.infs.Get(path)
	if err != nil {
		return err
	}
	ctx.Response().AddSpecial("nfs-get")
	ctx.Response().ContentType(ctp)
	ctx.Response().GetHTTPReponse().Write(buff)
	return nil
}

//DeleteSVC 业务删除（全模式；幂等）
func (c *cnfs) DeleteSVC(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	path := infs.MultiPath(ctx.Request().Path().Params().GetString("path", ctx.Request().GetString("path")))
	if path == "" {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请传path")
	}
	if _, derr := m.Delete(path, c.actorOf(ctx)); derr != nil {
		return derr
	}
	return map[string]interface{}{"path": path, "deleted": true}
}

//deleteBatchBody 批量删除请求体
type deleteBatchBody struct {
	Paths []string `json:"paths"`
}

//DeleteBatch 批量业务删除（逐项结果）
func (c *cnfs) DeleteBatch(ctx context.IContext) interface{} {
	if err := c.checkAPIToken(ctx); err != nil {
		return err
	}
	m, err := c.modeModule()
	if err != nil {
		return err
	}
	body := &deleteBatchBody{}
	if err := ctx.Request().ToStruct(body); err != nil {
		return err
	}
	if len(body.Paths) == 0 {
		return errs.NewErrorf(http.StatusNotAcceptable, "参数不能为空,请传paths")
	}
	results := m.DeleteBatch(body.Paths, c.actorOf(ctx))
	return map[string]interface{}{"count": len(results), "results": results}
}
