package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"device-utilization-review/internal/doctor"
	"device-utilization-review/internal/rulecheck"
)

// runRuleCheck 离线规则单测：逐条 pass / fail，退出码反映结果。
//
// 这是设备科主管与信息科的共同保险：**口径改了先跑单测**，别等结论发到
// 科室才发现改坏了。
//
// 形态对齐源产品的 unittest 子命令：收 YAML 用例集 → 逐条求值比对 →
// 逐条 pass / fail → 有没过就返回非零退出码。差别只在领域：源产品考的是
// 告警规则，本产品考的是设备闲置判定口径。
//
// 两条纪律：
//
//  1. **退出码是契约**：0 = 全绿，非 0 = 有没过。CI 与合入流程靠它判断，
//     所以「一条都没跑」也算非 0 —— 没跑过的单测不等于通过的单测。
//  2. **差异要落到字段**：没过时打印「哪条用例、哪台设备、哪个字段不同」，
//     而不是只说一句「没过」。
func runRuleCheck(args []string) error {
	fs := flag.NewFlagSet("rulecheck", flag.ContinueOnError)
	rules := fs.String("rules", "config/rules", "规则集路径（文件或目录；目录按 *.yaml 逐个装）")
	files := fs.String("files", "", "用例集路径（文件或目录，多个用逗号分隔；也可直接写位置参数）")
	asJSON := fs.Bool("json", false, "以 JSON 输出结果（供 CI 或其他程序读取）")
	verbose := fs.Bool("verbose", false, "逐条打印每一条用例的结果（默认只打印没过的）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 用例集路径：--files 与位置参数都收。两边都给就合并。
	casePaths := splitPaths(*files)
	casePaths = append(casePaths, fs.Args()...)
	if len(casePaths) == 0 {
		casePaths = []string{"tests/gold/rules"}
	}

	rep, err := rulecheck.Run(rulecheck.Options{
		CasePaths: casePaths,
		RulePaths: splitPaths(*rules),
	})
	if err != nil {
		return err
	}

	if *asJSON {
		payload := map[string]any{
			"ok":         rep.OK(),
			"total":      rep.Total(),
			"passed":     rep.Passed(),
			"failed":     rep.Failed(),
			"skipped":    rep.Skipped(),
			"case_files": rep.CaseFiles,
			"report":     rep,
		}
		data, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			return fmt.Errorf("输出 JSON 失败: %w", merr)
		}
		fmt.Println(string(data))
	} else {
		printRuleCheck(rep, *verbose)
	}

	if !rep.OK() {
		return errRuleCheckFailed
	}
	return nil
}

// errRuleCheckFailed 离线用例没过。
//
// 单独一个错误值：命令行层要靠它决定退出码，不能靠错误文案里有没有
// 「没过」两个字去判断。
var errRuleCheckFailed = errors.New("离线规则用例没过：这次口径改动不能合入，在跑的旧版本保持不动")

// printRuleCheck 打印离线单测结果。
func printRuleCheck(rep *rulecheck.Report, verbose bool) {
	fmt.Printf("用例集: %s\n", strings.Join(rep.CaseFiles, " / "))
	for _, s := range rep.Sets {
		fmt.Printf("\n规则集 %s（版本 %s）\n", s.RuleSetID, s.Version)
		fmt.Printf("  用例 %d 条：通过 %d ／ 没过 %d ／ 未认领 %d ／ 已认领 %d\n",
			s.Total, s.Passed, s.Failed, s.Skipped, s.Bound)
		for _, c := range s.Cases {
			switch c.Status {
			case rulecheck.StatusFail:
				fmt.Printf("  FAIL %s（%s @ %s，设备 %s，规则 %s）\n",
					c.CaseID, c.AlertName, c.EvalTime, orNone(c.DeviceCode), orNone(c.RuleID))
				fmt.Printf("       %s\n", c.Reason)
				for _, d := range c.Differences {
					fmt.Printf("       · %s\n", d.String())
				}
			case rulecheck.StatusSkip:
				if verbose {
					fmt.Printf("  SKIP %s（%s）：%s\n", c.CaseID, c.AlertName, c.Reason)
				}
			default:
				if verbose {
					fmt.Printf("  PASS %s（%s @ %s，设备 %s）\n",
						c.CaseID, c.AlertName, c.EvalTime, orNone(c.DeviceCode))
				}
			}
		}
		if len(s.Notes) > 0 {
			fmt.Println("  口径差异提示:")
			for _, n := range s.Notes {
				fmt.Printf("    · %s\n", n)
			}
		}
		if len(s.Completeness) > 0 {
			fmt.Printf("  完备度口径复核 %d 条：冲突 %d 条\n",
				len(s.Completeness), s.CompletenessConflicts)
			for _, c := range s.Completeness {
				if c.Conflict {
					fmt.Printf("    CONFLICT %s：期望 %s，按 %s 复算是 %s\n",
						c.CaseID, c.Expected, c.CandidatePolicy, c.Actual)
					fmt.Printf("       %s\n", c.Detail)
					continue
				}
				if c.Failed {
					fmt.Printf("    FAILED %s：%s\n", c.CaseID, c.Detail)
					continue
				}
				if verbose {
					fmt.Printf("    PASS %s：按 %s 复算仍是 %s\n",
						c.CaseID, c.CandidatePolicy, c.Actual)
				}
			}
		}
	}
	fmt.Printf("\n合计: 用例 %d 条 ／ 通过 %d ／ 没过 %d ／ 未认领 %d\n",
		rep.Total(), rep.Passed(), rep.Failed(), rep.Skipped())
	if rep.OK() {
		fmt.Println("结论: 全绿 —— 这次口径改动可以合入")
		return
	}
	fmt.Println("结论: 有没过 —— 这次口径改动不能合入")
}

// splitPaths 拆路径列表：逗号分隔 + 去空白 + 去空项。
func splitPaths(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// runDoctor 运行环境体检：打印体检表，缺什么写什么。
//
// 与 rulecheck 的分工：doctor 看**环境**（配置、目录、凭据位、存储、
// 规则集能不能装），rulecheck 看**口径**（改完的规则还认不认当初的用例）。
//
// 体检表是要贴进工单、发到群里的，所以凭据一栏只报「已设置 / 未设置」，
// 不带真值。
func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则按内置默认值体检）")
	rulesDir := fs.String("rules", "", "规则集目录（缺省取配置里的 rules.dir）")
	asJSON := fs.Bool("json", false, "以 JSON 输出体检表")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rep := doctor.Run(doctor.Options{
		ConfigPath: *configPath,
		RulesDir:   *rulesDir,
		LookupEnv:  os.LookupEnv,
	})
	if *asJSON {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fmt.Errorf("输出 JSON 失败: %w", err)
		}
		fmt.Println(string(data))
	} else {
		printDoctor(rep)
	}

	ok, warn, fail := rep.Counts()
	if fail > 0 {
		return fmt.Errorf("体检没过：%d 项 fail（%d 项 ok / %d 项 warn）", fail, ok, warn)
	}
	return nil
}

// printDoctor 打印体检表。
//
// 表按分类分组打印：同一类的问题放在一起，看的人不用在一堆行里找。
func printDoctor(rep *doctor.Report) {
	lastCat := ""
	for _, c := range rep.Checks {
		if c.Category != lastCat {
			fmt.Printf("\n%s\n", c.Category)
			lastCat = c.Category
		}
		fmt.Printf("  [%s] %s %s\n", doctorStatusMark(c.Status), padRight(c.Name, 22), c.Detail)
	}
	ok, warn, fail := rep.Counts()
	fmt.Printf("\n合计: %d 项 ok ／ %d 项 warn ／ %d 项 fail\n", ok, warn, fail)
	if fail > 0 {
		fmt.Println("结论: 有 fail 项 —— 这套东西现在跑不起来，先把 fail 项处理掉")
		return
	}
	if warn > 0 {
		fmt.Println("结论: 没有 fail 项，但有 warn 项 —— 跑得起来，接入前把 warn 项补上")
		return
	}
	fmt.Println("结论: 全部就绪")
}

// padRight 按**显示宽度**右侧补空格。
//
// 中文是全角，一个汉字占两列 —— 用 fmt 的 %-18s 会让中文列错开一截。
// 这里按 East Asian Wide / Fullwidth 逐字算宽度。
func padRight(s string, width int) string {
	w := displayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// displayWidth 算字符串的终端显示宽度（东亚全角字符算两列）。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		switch {
		case r >= 0x1100 && r <= 0x115F, // 韩文字母
			r >= 0x2E80 && r <= 0xA4CF,   // CJK 部首 … 彝文
			r >= 0xAC00 && r <= 0xD7A3,   // 韩文音节
			r >= 0xF900 && r <= 0xFAFF,   // CJK 兼容表意
			r >= 0xFE30 && r <= 0xFE6F,   // CJK 兼容形式
			r >= 0xFF00 && r <= 0xFF60,   // 全角 ASCII
			r >= 0xFFE0 && r <= 0xFFE6,   // 全角符号
			r >= 0x20000 && r <= 0x3FFFD: // CJK 扩展
			w += 2
		default:
			w++
		}
	}
	return w
}

// doctorStatusMark 状态标记（不用 emoji：终端与工单里都一样能看）。
func doctorStatusMark(s doctor.Status) string {
	switch s {
	case doctor.StatusOK:
		return "OK"
	case doctor.StatusWarn:
		return "WARN"
	default:
		return "FAIL"
	}
}
