package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"device-utilization-review/internal/goldmatch"
)

// runGoldMatch 金标准对拍：把人工标注的 80 条判断逐条跑一遍，产出混淆
// 矩阵与 precision / recall / 拒判率三个数。
//
// 这一层的意义是回答「产品算出来的结论，跟设备科当初人工认下的那批
// 是不是同一批」。人工标注是**另一条来源**（设备管理员 2 人主标 +
// 临床科室设备联络员 1 人裁决 + 信息科数据工程师 1 人复核），所以这是
// 真检查，不是自己给自己判卷。
//
// 两条纪律：
//
//  1. **退出码是契约**：0 = 过门槛，非 0 = 没过。没跑过的对拍不等于通过
//     的对拍 —— 用例集读不出来直接报错退出，不打「0 条通过，过了门槛」。
//  2. **判不过回改规则，不改门槛**：门槛写在 spec.md 里，这里只读不改。
//
// 形态上与 rulecheck 是一对：rulecheck 守「规则用例集」（28 条，覆盖每条
// 规则的边界），goldmatch 守「人工认下的判断」（80 条，覆盖结论对不对）。
func runGoldMatch(args []string) error {
	fs := flag.NewFlagSet("goldmatch", flag.ContinueOnError)
	casesPath := fs.String("cases", "tests/gold/cases.jsonl", "金标准用例集路径（JSONL）")
	out := fs.String("out", "reports/gold-matrix.json", "机器可读报告输出路径")
	mdOut := fs.String("md", "reports/gold-matrix.md", "人读报告输出路径")
	mistakes := fs.String("mistakes", "reports/gold-mistakes.jsonl", "误判清单输出路径")
	override := fs.String("override", "", "口径覆盖文件路径（YAML；模拟改了口径后这批人工结论还成不成立）")
	minPrecision := fs.Float64("min-precision", goldmatch.DefaultThresholds().Precision, "精确率门槛")
	minRecall := fs.Float64("min-recall", goldmatch.DefaultThresholds().Recall, "召回率门槛")
	maxRejection := fs.Float64("max-rejection-rate", goldmatch.DefaultThresholds().MaxRejectionRate, "拒判率上限")
	asJSON := fs.Bool("json", false, "以 JSON 输出结果摘要（供 CI 或其他程序读取）")
	quiet := fs.Bool("quiet", false, "只打印结论与三个数，不打印逐例明细")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cases, err := goldmatch.LoadCases(*casesPath)
	if err != nil {
		return err
	}

	var ov goldmatch.Override
	if strings.TrimSpace(*override) != "" {
		ov, err = goldmatch.LoadOverride(*override)
		if err != nil {
			return err
		}
		if err := ov.CheckCaseIDs(cases); err != nil {
			return err
		}
	}

	rep := goldmatch.Run(cases, ov)
	rep.CasesFile = *casesPath
	rep.Thresholds = goldmatch.Thresholds{
		Precision:        *minPrecision,
		Recall:           *minRecall,
		MaxRejectionRate: *maxRejection,
	}
	rep.Passed, rep.FailedChecks = goldmatch.EvaluateThresholds(rep.Metrics, rep.Thresholds)

	if err := rep.WriteJSON(*out); err != nil {
		return err
	}
	if err := rep.WriteMarkdown(*mdOut); err != nil {
		return err
	}
	if err := rep.WriteMistakes(*mistakes); err != nil {
		return err
	}

	if *asJSON {
		payload := map[string]any{
			"ok":             rep.Passed,
			"cases":          rep.Metrics.Cases,
			"matched":        rep.Metrics.Matched,
			"mismatched":     rep.Metrics.Mismatched,
			"precision":      rep.Metrics.Precision,
			"recall":         rep.Metrics.Recall,
			"rejection_rate": rep.Metrics.RejectionRate,
			"report":         *out,
			"markdown":       *mdOut,
			"mistakes":       *mistakes,
		}
		data, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			return fmt.Errorf("输出 JSON 失败: %w", merr)
		}
		fmt.Println(string(data))
	} else {
		printGoldMatch(rep, *quiet)
	}

	if !rep.Passed {
		return errGoldMatchFailed
	}
	return nil
}

// errGoldMatchFailed 金标准对拍没过门槛。
//
// 单独一个错误值：命令行层靠它决定退出码，不靠文案判断。
var errGoldMatchFailed = errors.New("金标准对拍没过门槛：产品结论与人工标注对不上，先看误判清单，别改门槛")

// printGoldMatch 打印对拍结果。
func printGoldMatch(rep goldmatch.Report, quiet bool) {
	m := rep.Metrics
	fmt.Printf("金标准: %s（%d 条用例）\n", rep.CasesFile, m.Cases)
	if rep.OverrideFile != "" {
		fmt.Printf("口径覆盖: %s（模拟改了口径后这批人工结论还成不成立）\n", rep.OverrideFile)
	}
	fmt.Printf("逐项全对 %d 条 ／ 有差异 %d 条（负样本 %d 条里全对 %d 条）\n",
		m.Matched, m.Mismatched, m.NegativeTotal, m.NegativeMatched)
	fmt.Printf("\n三个数: precision %.4f（门槛 ≥ %.2f） ／ recall %.4f（门槛 ≥ %.2f） ／ 拒判率 %.4f（门槛 ≤ %.2f，%d 条）\n",
		m.Precision, rep.Thresholds.Precision, m.Recall, rep.Thresholds.Recall,
		m.RejectionRate, rep.Thresholds.MaxRejectionRate, m.RejectionViolations)

	fmt.Println("\n混淆矩阵（行 = 人工认定的结论，列 = 产品算出来的结论）")
	fmt.Printf("%-18s", "人工 \\ 产品")
	for _, l := range rep.Confusion.Labels {
		fmt.Printf("%18s", l)
	}
	fmt.Println()
	for i, l := range rep.Confusion.Labels {
		fmt.Printf("%-18s", l)
		for _, n := range rep.Confusion.Rows[i] {
			fmt.Printf("%18d", n)
		}
		fmt.Println()
	}

	if !quiet {
		mistakes := rep.Mistakes()
		if len(mistakes) > 0 {
			fmt.Printf("\n误判 %d 条:\n", len(mistakes))
			for _, j := range mistakes {
				fmt.Printf("  %s（%s）期望 %s，实际 %s ｜ 条款 %s\n",
					j.CaseID, j.Category, j.Expected, j.Actual, j.ActualClause)
				for _, d := range j.Diffs {
					fmt.Printf("     · %s\n", d.String())
				}
				if j.ExpectedBasis != "" {
					fmt.Printf("     · 人工依据: %s\n", j.ExpectedBasis)
				}
				if j.ActualBasis != "" {
					fmt.Printf("     · 产品依据: %s\n", j.ActualBasis)
				}
			}
		}
	}

	fmt.Println()
	if rep.Passed {
		fmt.Println("结论: 过门槛 —— 产品结论与设备科人工认下的判断一致")
		return
	}
	fmt.Println("结论: 没过门槛 ——")
	for _, f := range rep.FailedChecks {
		fmt.Printf("  · %s\n", f)
	}
	fmt.Println("  先看误判清单回改规则或口径；门槛是设备科定的，不随结果浮动")
}
