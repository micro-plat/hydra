package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//---------- 结果记录 ----------

const (
	statusPass = "PASS"
	statusFail = "FAIL"
	statusSkip = "SKIP"
)

//stepRec 单条断言/步骤
type stepRec struct {
	Desc string `json:"desc"`
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

//caseRec 单用例结果
type caseRec struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Suite    string        `json:"suite"`
	Status   string        `json:"status"`
	SkipNote string        `json:"skip_note,omitempty"`
	Cost     time.Duration `json:"cost"`
	Steps    []stepRec     `json:"steps"`
}

//envInfo 环境信息（报告头）
type envInfo struct {
	When    string `json:"when"`
	GOOS    string `json:"goos"`
	Arch    string `json:"arch"`
	WorkDir string `json:"work_dir"`
	Total   string `json:"total_cost"`
	Pass    int    `json:"pass"`
	Fail    int    `json:"fail"`
	Skip    int    `json:"skip"`
}

//collectEnv 汇总环境信息
func collectEnv(workDir string, cost time.Duration) *envInfo {
	return &envInfo{
		When:    time.Now().Format("2006-01-02 15:04:05"),
		GOOS:    runtime.GOOS,
		Arch:    runtime.GOARCH,
		WorkDir: workDir,
		Total:   cost.Truncate(time.Millisecond).String(),
	}
}

//writeReport 输出 markdown + JSON 双报告（全 PASS 为 T6 收口标准）
func writeReport(outDir string, cases []*caseRec, env *envInfo) error {
	env.Pass, env.Fail, env.Skip = 0, 0, 0
	for _, c := range cases {
		switch c.Status {
		case statusPass:
			env.Pass++
		case statusFail:
			env.Fail++
		case statusSkip:
			env.Skip++
		}
	}

	//JSON（CI 机读）
	jb, err := json.MarshalIndent(map[string]interface{}{"env": env, "cases": cases}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "report.json"), jb, 0644); err != nil {
		return err
	}

	//markdown（人读）
	var b strings.Builder
	b.WriteString("# NFS 三模式改造回归测试报告\n\n")
	fmt.Fprintf(&b, "- 时间：%s（%s/%s）\n", env.When, env.GOOS, env.Arch)
	fmt.Fprintf(&b, "- 实例目录：`%s`\n", env.WorkDir)
	fmt.Fprintf(&b, "- 总耗时：%s\n\n", env.Total)
	fmt.Fprintf(&b, "**PASS %d / FAIL %d / SKIP %d**\n\n", env.Pass, env.Fail, env.Skip)

	b.WriteString("| # | 用例 | 套件 | 结果 | 耗时 | 备注 |\n|---|---|---|---|---|---|\n")
	for _, c := range cases {
		note := c.SkipNote
		if c.Status == statusFail {
			var failed []string
			for _, s := range c.Steps {
				if !s.OK {
					d := s.Desc
					if s.Note != "" {
						d += "（" + s.Note + "）"
					}
					failed = append(failed, d)
				}
			}
			note = strings.Join(failed, "；")
		}
		if len(note) > 160 {
			note = note[:160] + "…"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | **%s** | %s | %s |\n", c.ID, c.Name, c.Suite, c.Status, c.Cost, strings.ReplaceAll(note, "|", "\\|"))
	}

	//逐用例步骤明细
	b.WriteString("\n## 用例明细\n")
	for _, c := range cases {
		fmt.Fprintf(&b, "\n### %s %s（%s · %s · %s）\n\n", c.ID, c.Name, c.Suite, c.Status, c.Cost)
		if c.SkipNote != "" {
			fmt.Fprintf(&b, "> SKIP：%s\n\n", c.SkipNote)
		}
		for _, s := range c.Steps {
			mark := "✓"
			if !s.OK {
				mark = "✗"
			}
			if s.Note != "" {
				fmt.Fprintf(&b, "- %s %s（%s）\n", mark, s.Desc, s.Note)
			} else {
				fmt.Fprintf(&b, "- %s %s\n", mark, s.Desc)
			}
		}
	}
	return os.WriteFile(filepath.Join(outDir, "report.md"), []byte(b.String()), 0644)
}
