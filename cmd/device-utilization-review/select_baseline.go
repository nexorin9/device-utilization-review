package main

// select-baseline 子命令：登记并选定一版基线口径。
//
// 为什么要有这条命令：基线口径（跟谁比、窗口多长、分母怎么算、阈值几成）
// 是**设备科的口径**，不是程序员的实现细节。口径不能由程序默认一个悄悄跑
// 起来 —— 「这台设备比掉三成」这句话里的「三成」和「跟谁比」都得有人签字。
//
// 一次只让一种基线生效：档案里只有一个「当前生效」的口径版本。换算法就是
// 换版本，换版本要留痕 —— 谁、什么时候、从哪种改成哪种、哪些参数动了，
// 全部落进追加式审计链（只增不改，哈希链可校验）。
//
// 命令示例：
//
//	# 设备科选定「同类设备同期」，登记并让它生效
//	go run ./cmd/device-utilization-review select-baseline \
//	  --algorithm peer_window --by "设备科 李工" --threshold 0.25 \
//	  --summary "改用同型号同科室设备池作参照"
//
//	# 只看当前生效的口径与历史版本，不改任何东西
//	go run ./cmd/device-utilization-review select-baseline --list

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/errcode"
)

// runSelectBaseline 登记并选定一版基线口径。
func runSelectBaseline(args []string) error {
	fs := flag.NewFlagSet("select-baseline", flag.ContinueOnError)
	algorithm := fs.String("algorithm", "",
		"基线算法：self_prev_window（自身同期）| peer_window（同类设备同期）| rolling_median（滚动中位数）")
	by := fs.String("by", "", "选定人（口径由设备科书面选定，署谁的名）")
	version := fs.String("version", "", "口径版本号（留空按生效日期自动生成）")
	effectiveAt := fs.String("effective-at", "", "生效时间（RFC3339 或 2006-01-02；留空取当前时间）")
	windowDays := fs.Int("window-days", 30, "近期窗口天数；基线窗口与之等长")
	windowCount := fs.Int("window-count", baseline.DefaultRollingWindowCount, "滚动中位数取近几段等长窗口")
	denominator := fs.String("denominator", "valid_days",
		"日均分母口径：valid_days（缺采样不进分母）| natural_days（缺采样按 0 计入）")
	alignment := fs.String("alignment", "weekday",
		"基线窗口对齐方式：weekday（同一星期几）| adjacent（紧邻上一段等长窗口）")
	threshold := fs.Float64("threshold", 0.3, "闲置阈值比例：近期日均 < 基线 × 阈值")
	minSampleDays := fs.Int("min-sample-days", 0, "基线最少有效采样日（0 = 不设下限）")
	maxGapDays := fs.Int("max-gap-days", 7, "基线允许的最长连续采集缺口天数（0 = 不限制）")
	summary := fs.String("summary", "", "一句话说明（写进变更留痕）")
	archiveDir := fs.String("archive", "data/baseline-selections", "口径档案目录（登记、留痕、当前生效版本都落在这里）")
	list := fs.Bool("list", false, "只列出已登记的口径版本与当前生效版本，不做任何改动")
	if err := fs.Parse(args); err != nil {
		return err
	}

	arch := baseline.NewSelectionArchive(strings.TrimSpace(*archiveDir))
	if err := arch.Load(); err != nil {
		return err
	}

	if *list {
		printSelectionArchive(arch)
		return nil
	}

	algo := strings.TrimSpace(*algorithm)
	if algo == "" {
		return errcode.New(errcode.CodeBaselineNotSelected, "baseline", "",
			"没写基线算法：口径不替科室选，须设备科书面选定（--algorithm self_prev_window | peer_window | rolling_median）")
	}
	if !baseline.IsAlgorithm(algo) {
		return errcode.New(errcode.CodeRuleSetBaselineUnknown, "baseline", "",
			fmt.Sprintf("基线算法 %q 未登记；登记在册的是：%s",
				algo, strings.Join(baseline.AlgorithmNames(), " / ")))
	}
	selectedBy := strings.TrimSpace(*by)
	if selectedBy == "" {
		return errcode.New(errcode.CodeBaselineNotSelected, "baseline", "",
			"没写选定人：口径由设备科书面选定，得署谁的名（--by \"设备科 李工\"）")
	}

	denom, err := parseDenominator(*denominator)
	if err != nil {
		return errcode.New(errcode.CodeConfigInvalidValue, "baseline", "", err.Error())
	}
	align, err := parseAlignment(*alignment)
	if err != nil {
		return errcode.New(errcode.CodeConfigInvalidValue, "baseline", "", err.Error())
	}
	if *threshold <= 0 || *threshold > 1 {
		return errcode.New(errcode.CodeRuleSetThresholdOutOfRange, "baseline", "",
			fmt.Sprintf("阈值 %g 不在合法区间（须 0 < 阈值 ≤ 1）", *threshold))
	}

	at := time.Now().UTC()
	if strings.TrimSpace(*effectiveAt) != "" {
		t, err := parseEvalTime(*effectiveAt)
		if err != nil {
			return errcode.New(errcode.CodeRuleSetEffectiveAtInvalid, "baseline", "",
				fmt.Sprintf("生效时间 %q 写法不对（RFC3339 或 2006-01-02）", *effectiveAt))
		}
		at = t
	}

	ver := strings.TrimSpace(*version)
	if ver == "" {
		// 版本号只允许字母、数字、点、短横线 —— 算法名里的下划线要换成短横线，
		// 否则自动生成的版本号自己就过不了版本号的校验。
		ver = fmt.Sprintf("bv-%s-%s", strings.ReplaceAll(algo, "_", "-"), at.Format("2006-01-02"))
	}
	if err := baseline.ValidateVersion(ver); err != nil {
		return errcode.New(errcode.CodeRuleSetBaselineVersionInvalid, "baseline", "", err.Error())
	}

	sel := &baseline.Selection{
		Algorithm:   algo,
		Version:     ver,
		EffectiveAt: at,
		SelectedBy:  selectedBy,
		Summary:     strings.TrimSpace(*summary),
		Params: baseline.SelectionParams{
			WindowDays:    *windowDays,
			WindowCount:   *windowCount,
			Denominator:   denom,
			Alignment:     align,
			Threshold:     *threshold,
			MinSampleDays: *minSampleDays,
			MaxGapDays:    *maxGapDays,
		},
	}

	if _, err := arch.Register(sel); err != nil {
		return baselineSelectionError(ver, err)
	}
	activated, err := arch.Activate(ver, selectedBy, at)
	if err != nil {
		return errcode.New(errcode.CodeBaselineNotSelected, "baseline", "", err.Error())
	}

	fmt.Printf("基线口径已登记并生效\n")
	fmt.Printf("  版本: %s ｜ 算法: %s（%s）\n", activated.Version, activated.Algorithm, activated.AlgorithmDisplay)
	fmt.Printf("  生效时间: %s ｜ 选定人: %s\n", activated.EffectiveAt.Format("2006-01-02 15:04"), activated.SelectedBy)
	fmt.Printf("  口径参数: %s\n", activated.ParamsSummary())
	if activated.Change != nil && activated.Change.FromAlgorithm != "" {
		fmt.Printf("  变更留痕: %s（%s）→ %s（%s）",
			activated.Change.FromAlgorithm, activated.Change.FromVersion,
			activated.Change.ToAlgorithm, activated.Change.ToVersion)
		if len(activated.Change.Fields) > 0 {
			fmt.Printf("，改动参数: %s", strings.Join(activated.Change.Fields, " / "))
		}
		fmt.Printf("\n")
	} else if activated.Change != nil {
		fmt.Printf("  变更留痕: 首次选定这一版口径（此前没有生效版本）\n")
	}
	if activated.Summary != "" {
		fmt.Printf("  说明: %s\n", activated.Summary)
	}
	fmt.Printf("  审计链: %s（%d 条，可校验）\n", arch.Audit().Path(), arch.Audit().Len())
	return nil
}

// printSelectionArchive 打印口径档案（当前生效版本 + 历史版本 + 留痕）。
func printSelectionArchive(arch *baseline.SelectionArchive) {
	cur, ok := arch.Current()
	fmt.Printf("口径档案: %s\n", arch.Audit().Path())
	if !ok {
		fmt.Printf("当前生效口径: 无 —— 闲置规则未启用（口径不替科室选）\n")
	} else {
		fmt.Printf("当前生效口径: %s ｜ %s（%s）｜ 生效 %s ｜ 选定人 %s\n",
			cur.Version, cur.Algorithm, cur.AlgorithmDisplay,
			cur.EffectiveAt.Format("2006-01-02"), cur.SelectedBy)
		fmt.Printf("  口径参数: %s\n", cur.ParamsSummary())
	}
	history := arch.History()
	fmt.Printf("已登记版本: %d 个\n", len(history))
	for _, s := range history {
		mark := " "
		if s.Version == arch.ActiveVersion() {
			mark = "*"
		}
		fmt.Printf("  %s %s ｜ %s ｜ 生效 %s ｜ 选定人 %s\n",
			mark, s.Version, s.Algorithm, s.EffectiveAt.Format("2006-01-02"), s.SelectedBy)
	}
	entries := arch.Audit().Entries()
	fmt.Printf("口径变更留痕: %d 条\n", len(entries))
	for _, e := range entries {
		from := e.FromAlgorithm
		if from == "" {
			from = "（无）"
		}
		fmt.Printf("  #%d %s ｜ %s ｜ %s（%s）→ %s（%s）｜ %s\n",
			e.Seq, e.At.Format("2006-01-02 15:04"), e.By, e.Event,
			from, e.ToAlgorithm, e.ToVersion, e.Summary)
	}
}

// errBaselineNotSelected 造一个「口径未选定」的结构化错误。
func errBaselineNotSelected(detail string) error {
	return errcode.New(errcode.CodeBaselineNotSelected, "baseline", "", detail)
}

// baselineSelectionError 把口径登记失败映射成对应的错误码。
//
// 「版本号重复」与「版本号写法不合法」改法完全不同：前者换一个版本号，
// 后者改写法。按失败原因给码，设备科照着码就能改。
func baselineSelectionError(version string, err error) error {
	switch {
	case errors.Is(err, baseline.ErrVersionDuplicate):
		return errcode.New(errcode.CodeRuleSetVersionDuplicate, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	case errors.Is(err, baseline.ErrVersionInvalid):
		return errcode.New(errcode.CodeRuleSetBaselineVersionInvalid, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	case errors.Is(err, baseline.ErrAlgorithmUnknown):
		return errcode.New(errcode.CodeRuleSetBaselineUnknown, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	case errors.Is(err, baseline.ErrSelectedByMissing):
		return errcode.New(errcode.CodeBaselineNotSelected, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	case errors.Is(err, baseline.ErrEffectiveAtMissing):
		return errcode.New(errcode.CodeRuleSetEffectiveAtInvalid, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	default:
		return errcode.New(errcode.CodeRuleSetVersionDuplicate, "baseline", "",
			fmt.Sprintf("口径版本 %s 登记失败: %v", version, err))
	}
}
