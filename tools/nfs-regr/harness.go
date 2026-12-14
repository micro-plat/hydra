package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	nfsconf "github.com/micro-plat/hydra/conf/server/nfs"
	"github.com/micro-plat/hydra/conf/server/static"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/infs"
	"github.com/micro-plat/hydra/hydra/servers/pkg/nfs/meta"
)

//---------- 子进程服务配置 ----------

//srvOpt 子进程服务配置（JSON 落盘经 REGR_SRVCONF 传递）
type srvOpt struct {
	Name       string `json:"name"`
	Addr       string `json:"addr"`       //":19090"
	Root       string `json:"root"`       //NFS 根（<T>/source）
	StaticPath string `json:"staticPath"` //静态服务目录（<T>，与生产布局一致）
	Domain     string `json:"domain"`     //"/source"

	Minimal bool `json:"minimal"` //C34：不注册三模式端点

	APIToken string `json:"apiToken"`

	EnableEvict     bool  `json:"enableEvict"`
	ArchiveAfter    int64 `json:"archiveAfter"`  //小时
	RecycleAfter    int64 `json:"recycleAfter"`  //小时
	EvictInterval   int64 `json:"evictInterval"` //秒
	DiskHigh        int   `json:"diskHigh"`
	DiskLow         int   `json:"diskLow"`
	ArchiveAfterVer int64 `json:"archiveAfterVer"`
	RecycleAfterVer int64 `json:"recycleAfterVer"`
	PurgeAfter      int64 `json:"purgeAfter"` //小时
	MaxVersions     int   `json:"maxVersions"`

	SyncPeers    []string `json:"syncPeers"`
	SyncToken    string   `json:"syncToken"`
	SyncName     string   `json:"syncName"`
	SyncInterval int64    `json:"syncInterval"`

	EncryptVue bool `json:"encryptVue"` //.vue AES-GCM 加密链路（C01）

	Fixtures []fixture `json:"fixtures"` //启动前落盘的存量夹具（相对root）
}

//fixture 存量夹具：Rel 相对 root（可用 .archive/s/.. 等内部区路径）
type fixture struct {
	Rel     string `json:"rel"`
	Content []byte `json:"content"`
}

//nfsOptions 组装 NFS 配置选项（端点路径用生产常量）
func (sc *srvOpt) nfsOptions() []nfsconf.Option {
	opts := []nfsconf.Option{nfsconf.WithDomain(sc.Domain)}
	//回归断言基于原始文件名入路径：固定保留原始名（默认行为已改为GUID重命名）
	opts = append(opts, nfsconf.WithKeepName())
	if !sc.Minimal {
		opts = append(opts,
			//三模式端点（显式注册）
			nfsconf.WithUploadSct(infs.SVSUploadSct),
			nfsconf.WithUploadVer(infs.SVSUploadVer),
			nfsconf.WithUploadRef(infs.SVSUploadRef),
			nfsconf.WithVer(infs.SVSVerLatest, infs.SVSVerGet, infs.SVSVerList),
			nfsconf.WithRef(infs.SVSRefList, infs.SVSRefDelete),
			nfsconf.WithRefGet(infs.SVSRefGet),
			nfsconf.WithRecycle(infs.SVSRecycleList, infs.SVSRecycleRestore),
			nfsconf.WithGet(infs.SVSGet),
			nfsconf.WithDelete(infs.SVSDelete, infs.SVSDeleteBatch),
			//旧端点兼容
			nfsconf.WithDownload(infs.SVSDonwload),
			nfsconf.WithListFile(infs.SVSList),
			nfsconf.WithListDir(infs.SVSDir),
			nfsconf.WithPreview(infs.SVSPreview),
			nfsconf.WithScaleImage(infs.SVSScalrImage),
			nfsconf.WithCreateDir(infs.SVSCreateDir),
			nfsconf.WithReplace(infs.SVSReplace),
			nfsconf.WithHistory(infs.SVSHistoryList, infs.SVSHistoryGet),
		)
	}
	if sc.APIToken != "" {
		opts = append(opts, nfsconf.WithAPIToken(sc.APIToken))
	}
	if sc.EnableEvict {
		opts = append(opts, nfsconf.WithEvict(sc.ArchiveAfter, sc.RecycleAfter, sc.EvictInterval, sc.DiskHigh, sc.DiskLow))
	}
	if sc.ArchiveAfterVer > 0 || sc.RecycleAfterVer > 0 {
		opts = append(opts, nfsconf.WithEvictVer(sc.ArchiveAfterVer, sc.RecycleAfterVer))
	}
	if sc.PurgeAfter > 0 {
		opts = append(opts, nfsconf.WithPurge(sc.PurgeAfter))
	}
	if sc.MaxVersions > 0 {
		opts = append(opts, nfsconf.WithMaxVersions(sc.MaxVersions))
	}
	if len(sc.SyncPeers) > 0 {
		opts = append(opts, nfsconf.WithSyncPeers(sc.SyncPeers...),
			nfsconf.WithSyncInterval(sc.SyncInterval), nfsconf.WithSyncName(sc.SyncName))
	}
	if sc.SyncToken != "" {
		opts = append(opts, nfsconf.WithSyncToken(sc.SyncToken))
	}
	return opts
}

//staticOptions 组装静态服务选项（生产布局：静态根=NFS根父目录）
func (sc *srvOpt) staticOptions() []static.Option {
	opts := []static.Option{static.WithAssetsPath(sc.StaticPath)}
	if sc.EncryptVue {
		opts = append(opts,
			static.WithEnableEncryption(),
			static.WithEncryptKey("0123456789abcdef0123456789abcdef"), //32B
			static.WithEncryptIV("0123456789ab"),                      //12B
			static.WithEncryptExts(".vue"))
	}
	return opts
}

//---------- 被测实例 ----------

//server 一个被测子进程实例
type server struct {
	sc       *srvOpt
	dir      string //实例目录 <T>
	root     string //NFS 根 <T>/source
	confPath string
	logPath  string
	port     int
	base     string
	cmd      *exec.Cmd
	logFile  *os.File
	mt       *meta.Meta
	client   *http.Client
}

//newInstance 建目录+夹具+配置（不启动）
func newInstance(work, name string, mutate func(*srvOpt)) (*server, error) {
	dir, err := os.MkdirTemp(work, name+"-*")
	if err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(dir, "source")
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	sc := &srvOpt{
		Name: name, Addr: fmt.Sprintf("%d", port), Root: root, StaticPath: dir, //Addr 为纯端口（web 地址校验拒 ":port" 形式）
		Domain: "/source", SyncInterval: 1, EncryptVue: false,
	}
	if mutate != nil {
		mutate(sc)
	}
	//夹具落盘
	for _, f := range sc.Fixtures {
		p := filepath.Join(root, filepath.FromSlash(f.Rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, f.Content, 0644); err != nil {
			return nil, err
		}
	}
	//就绪探针（静态根下，不污染 NFS root）
	if err := os.WriteFile(filepath.Join(dir, "preflight.txt"), []byte("ok"), 0644); err != nil {
		return nil, err
	}
	confPath := filepath.Join(dir, "srvconf.json")
	buff, _ := json.Marshal(sc)
	if err := os.WriteFile(confPath, buff, 0644); err != nil {
		return nil, err
	}
	return &server{
		sc: sc, dir: dir, root: root, confPath: confPath,
		logPath: filepath.Join(dir, "server.log"),
		port:    port, base: fmt.Sprintf("http://127.0.0.1:%d", port),
		client:  &http.Client{Timeout: 30 * time.Second},
	}, nil
}

//start 拉起子进程并等待就绪（静态探针 200）
func (s *server) start() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.Create(s.logPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "run", "-p", regrPlat, "-s", regrSys, "-c", regrCluster, "-S", "web", "-r", "lm://.")
	cmd.Env = append(os.Environ(), "REGR_SRVCONF="+s.confPath)
	cmd.Dir = s.dir
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	s.cmd, s.logFile = cmd, logf
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(s.base + "/preflight.txt")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("实例 %s 就绪超时，子进程日志尾部:\n%s", s.sc.Name, s.tailLog(40))
}

//tailLog 取子进程日志尾部（失败诊断）
func (s *server) tailLog(n int) string {
	buff, err := os.ReadFile(s.logPath)
	if err != nil {
		return "(无日志) " + err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(buff), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

//stop 杀子进程并释放 DB 句柄（Windows 删库前必须关闭）
func (s *server) stop() error {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
		s.cmd = nil
	}
	if s.logFile != nil {
		s.logFile.Close()
		s.logFile = nil
	}
	s.closeDB()
	return nil
}

//restart 停止→（可选删库）→重启（C26/C29/C30/C31/C38）
func (s *server) restart(purgeDB bool) error {
	if err := s.stop(); err != nil {
		return err
	}
	if purgeDB {
		s.closeDB() //Windows 文件句柄占用会删除失败
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(filepath.Join(s.root, "nfs.db"+suffix))
		}
	}
	time.Sleep(300 * time.Millisecond) //端口释放缓冲
	return s.start()
}

//reconf 更新配置落盘并重启：SyncPeers 等启动期互引项须两实例地址就绪后回填（newInstance序列化时对端尚不存在）
func (s *server) reconf(mutate func(*srvOpt)) error {
	if mutate != nil {
		mutate(s.sc)
	}
	buff, err := json.Marshal(s.sc)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.confPath, buff, 0644); err != nil {
		return err
	}
	return s.restart(false)
}

func (s *server) closeDB() {
	if s.mt != nil {
		s.mt.Close()
		s.mt = nil
	}
}

//db 惰性打开元数据库（WAL 跨进程与子进程并存）
func (s *server) db() (*meta.Meta, error) {
	if s.mt == nil {
		mt, err := meta.Open(filepath.Join(s.root, "nfs.db"))
		if err != nil {
			return nil, err
		}
		s.mt = mt
	}
	return s.mt, nil
}

//---------- HTTP 客户端 ----------

//resp 一次请求的原始结果
type resp struct {
	Code int
	Body []byte
	Hdr  http.Header
}

func (r *resp) json() map[string]interface{} {
	m := map[string]interface{}{}
	if err := json.Unmarshal(r.Body, &m); err != nil {
		return nil
	}
	return m
}

//jarr 数组响应解析
func (r *resp) jarr() []map[string]interface{} {
	a := []map[string]interface{}{}
	if err := json.Unmarshal(r.Body, &a); err != nil {
		return nil
	}
	return a
}

func (s *server) do(method, p string, hdr map[string]string, body []byte, ct string) *resp {
	req, err := http.NewRequest(method, s.base+p, bytes.NewReader(body))
	if err != nil {
		return &resp{Code: -1, Body: []byte(err.Error())}
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := s.client.Do(req)
	if err != nil {
		return &resp{Code: -1, Body: []byte(err.Error())}
	}
	defer r.Body.Close()
	buff, _ := io.ReadAll(r.Body)
	return &resp{Code: r.StatusCode, Body: buff, Hdr: r.Header}
}

func (s *server) get(p string) *resp { return s.do("GET", p, nil, nil, "") }

func (s *server) getAuth(p, token, actor string) *resp {
	return s.do("GET", p, authHdr(token, actor), nil, "")
}

//postJSON JSON 体请求（delete/batch 等；token/actor 可空）
func (s *server) postJSON(p string, body interface{}, token, actor string) *resp {
	buff, err := json.Marshal(body)
	if err != nil {
		return &resp{Code: -1, Body: []byte(err.Error())}
	}
	return s.do("POST", p, authHdr(token, actor), buff, "application/json")
}

func authHdr(token, actor string) map[string]string {
	h := map[string]string{}
	if token != "" {
		h["X-NFS-Token"] = token
	}
	if actor != "" {
		h["X-NFS-Actor"] = actor
	}
	return h
}

//upload multipart 上传（file 字段与生产一致）
func (s *server) upload(p string, fields map[string]string, filename string, content []byte, token, actor string) *resp {
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		return &resp{Code: -1, Body: []byte(err.Error())}
	}
	part.Write(content)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	w.Close()
	return s.do("POST", p, authHdr(token, actor), body.Bytes(), w.FormDataContentType())
}

//uploadSct/Ver/Ref 三模式上传便捷方法
func (s *server) uploadSct(path, filename string, content []byte) *resp {
	return s.upload(infs.SVSUploadSct, map[string]string{"path": path}, filename, content, s.sc.APIToken, "")
}
func (s *server) uploadVer(ref, filename string, content []byte) *resp {
	return s.upload(infs.SVSUploadVer, map[string]string{"ref": ref}, filename, content, s.sc.APIToken, "")
}
func (s *server) uploadRef(ref, filename string, content []byte) *resp {
	return s.upload(infs.SVSUploadRef, map[string]string{"ref": ref}, filename, content, s.sc.APIToken, "")
}

//rowOf 全库拉取后按 path 精确匹配（kw 按 orig_name 匹配，ver 行文件名带版本前缀搜不到）
func (s *server) rowOf(path string) map[string]interface{} {
	r := s.get(infs.SVSList + "?all=true&pi=0&ps=100000")
	if r.Code != 200 {
		return nil
	}
	for _, m := range r.jarr() {
		if mstr(m, "path") == path {
			return m
		}
	}
	return nil
}

//statusOf 行状态（file/list：""=active "archived"；回收站不在此列）
func (s *server) statusOf(path string) string {
	if m := s.rowOf(path); m != nil {
		st := mstr(m, "status")
		if st == "" {
			return "active"
		}
		return st
	}
	return ""
}

//existRow 行存在（不含回收态）
func (s *server) existRow(path string) bool { return s.rowOf(path) != nil }

//---------- JSON 取值 ----------

func mstr(m map[string]interface{}, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k]; ok {
		switch t := v.(type) {
		case string:
			return t
		case float64:
			return fmt.Sprintf("%v", int64(t))
		}
	}
	return ""
}

func mint(m map[string]interface{}, k string) int64 {
	if m == nil {
		return 0
	}
	if v, ok := m[k].(float64); ok {
		return int64(v)
	}
	return 0
}

//rowsOf 兼容 {files|versions|list|results:[...]} 嵌套数组形状
func rowsOf(m map[string]interface{}) []map[string]interface{} {
	if m == nil {
		return nil
	}
	for _, k := range []string{"files", "versions", "list", "results"} {
		if a, ok := m[k].([]interface{}); ok {
			out := make([]map[string]interface{}, 0, len(a))
			for _, it := range a {
				if mm, ok := it.(map[string]interface{}); ok {
					out = append(out, mm)
				}
			}
			return out
		}
	}
	return nil
}

//---------- DB 直操作（跨进程 WAL） ----------

//ageRow 压旧 atime（模拟长期未访问）
func (s *server) ageRow(path string, past int64) error {
	mt, err := s.db()
	if err != nil {
		return err
	}
	return mt.WithTx(func(tx *sql.Tx) error { return meta.SetATime(tx, path, past) })
}

//stageRow 压旧 stage_time（模拟 T2/T3 计时到期）
func (s *server) stageRow(path string, past int64) error {
	mt, err := s.db()
	if err != nil {
		return err
	}
	return mt.WithTx(func(tx *sql.Tx) error { return meta.SetStageTime(tx, path, past) })
}

//setTomb 直接写墓碑（模拟迟到墓碑/调整 GC 时机）
func (s *server) setTomb(t *meta.TombRow) error {
	mt, err := s.db()
	if err != nil {
		return err
	}
	return mt.WithTx(func(tx *sql.Tx) error { return meta.UpsertTomb(tx, t) })
}

//tomb 查墓碑
func (s *server) tomb(path string) *meta.TombRow {
	mt, err := s.db()
	if err != nil {
		return nil
	}
	t, ok, _ := mt.GetTomb(path)
	if !ok {
		return nil
	}
	return t
}

//events 查路径事件 kind 列表
func (s *server) events(path string) []string {
	rows := s.eventRows(path)
	kinds := make([]string, 0, len(rows))
	for _, e := range rows {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

//eventRows 查路径事件明细（含 actor）
func (s *server) eventRows(path string) []*meta.EventRow {
	mt, err := s.db()
	if err != nil {
		return nil
	}
	rows, err := mt.ListEvents(path, 100)
	if err != nil {
		return nil
	}
	return rows
}

//hasEventKind 是否存在某类事件
func (s *server) hasEventKind(path, kind string) bool {
	for _, k := range s.events(path) {
		if k == kind {
			return true
		}
	}
	return false
}

//physicalExist 磁盘物理存在性（相对 root 的区键）
func (s *server) physicalExist(zoneKey string) bool {
	_, err := os.Stat(filepath.Join(s.root, filepath.FromSlash(zoneKey)))
	return err == nil
}

//freePort 探测空闲端口
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

//waitUntil 轮询等待条件成立
func waitUntil(timeout time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fn()
}
