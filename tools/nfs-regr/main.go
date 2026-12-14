//nfs-regr NFS 三模式改造回归测试器（设计 §13.3 / T6）
//
//黑盒 HTTP 驱动 C01-C40 全部用例。被测服务默认以子进程拉起：测试器 re-exec
//自身并附 REGR_SRVCONF=<json> 环境变量，子进程先用 creator 构建 NFS/Static
//配置，再走 hydra.NewApp().Start() 真实 CLI 引导链（run 命令 → Bind 触发
//OnReady 钩子 → 发布 lm://. → Responsive 构建 → NFS 模块启停），与生产部署
//完全同路径；配置经环境变量传递避免 CLI 未知旗标报错。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/micro-plat/hydra"
	"github.com/micro-plat/hydra/creator"

	//注册 web/api 服务器创建器（否则 -S web 因类型未注册被拒，子进程无法引导）
	_ "github.com/micro-plat/hydra/hydra/servers/http"
)

const (
	regrPlat    = "regr" //子进程 CLI 旗标（-p/-s/-c/-S/-r）
	regrSys     = "regr"
	regrCluster = "prod"
)

func main() {
	//子进程服务模式：构建配置后进入真实 hydra 启动（阻塞至进程被杀）
	if p := os.Getenv("REGR_SRVCONF"); p != "" {
		serve(p)
		return
	}

	suite := flag.String("suite", "all", "套件: legacy|ver|ref|sct|life|recycle|clean|sync|meta|rebuild|cloud|conf|all（逗号分隔多个）")
	out := flag.String("out", "", "报告目录（默认 <exe目录>/reports）")
	work := flag.String("work", "", "实例工作目录（默认 %TEMP%/nfs-regr-<ts>，-keep 保留现场）")
	keep := flag.Bool("keep", false, "保留实例目录与子进程日志便于排查")
	flag.Parse()

	outDir := *out
	if outDir == "" {
		exe, _ := os.Executable()
		outDir = filepath.Join(filepath.Dir(exe), "reports")
	}
	workDir := *work
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), fmt.Sprintf("nfs-regr-%s", time.Now().Format("20060102-150405")))
	}
	if err := os.MkdirAll(workDir, 0755); err != nil {
		fmt.Println("工作目录创建失败:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		fmt.Println("报告目录创建失败:", err)
		os.Exit(1)
	}

	r := &runner{work: workDir, keep: *keep}
	start := time.Now()
	fails := 0
	for _, cs := range allCases {
		if !suiteMatch(*suite, cs.Suite) {
			continue
		}
		rec := r.run(cs)
		r.results = append(r.results, rec)
		switch rec.Status {
		case statusFail:
			fmt.Printf("[FAIL] %s %s (%.1fs)\n", rec.ID, rec.Name, rec.Cost.Seconds())
			fails++
		case statusSkip:
			fmt.Printf("[SKIP] %s %s (%.1fs) %s\n", rec.ID, rec.Name, rec.Cost.Seconds(), rec.SkipNote)
		default:
			fmt.Printf("[PASS] %s %s (%.1fs)\n", rec.ID, rec.Name, rec.Cost.Seconds())
		}
	}
	env := collectEnv(workDir, time.Since(start))
	if err := writeReport(outDir, r.results, env); err != nil {
		fmt.Println("报告写入失败:", err)
		fails++
	}
	fmt.Printf("\n报告: %s\n用例: %d  失败: %d  总耗时: %.1fs\n", filepath.Join(outDir, "report.md"), len(r.results), fails, time.Since(start).Seconds())
	if fails > 0 {
		os.Exit(1)
	}
}

//serve 子进程入口：读 JSON 配置 → creator 构建 → 真实 CLI 引导
func serve(confPath string) {
	buff, err := os.ReadFile(confPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取服务配置失败:", err)
		os.Exit(1)
	}
	sc := &srvOpt{}
	if err := json.Unmarshal(buff, sc); err != nil {
		fmt.Fprintln(os.Stderr, "解析服务配置失败:", err)
		os.Exit(1)
	}
	b := creator.Conf.Web(sc.Addr)
	b.NFS(sc.Root, sc.nfsOptions()...)
	b.Static(sc.staticOptions()...)
	hydra.NewApp().Start() //阻塞：真实生产引导链
}

//suiteMatch 套件过滤：all 全跑；多套件逗号分隔；用例可属多套件（"ver+life"）
func suiteMatch(want, have string) bool {
	if want == "all" || want == "" {
		return true
	}
	for _, w := range strings.Split(want, ",") {
		for _, h := range strings.Split(have, "+") {
			if strings.TrimSpace(w) == strings.TrimSpace(h) {
				return true
			}
		}
	}
	return false
}
