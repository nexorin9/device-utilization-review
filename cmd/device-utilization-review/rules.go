package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/rules/ruleset"
)

// runCheckRules 加载并校验规则集目录，打印口径体检表后退出。
//
// 这是设备科改完 YAML 之后的第一道关：**只加载、只校验，不求值**。
// 规则写坏了在这里就该看见 —— 半夜跑批时才发现，比这时候晚得多。
//
// 加载器**一个文件坏了整目录不装**：热更新时宁可保持旧规则集不动，
// 也不要半新半旧 —— 两版口径混着跑，出来的结论没法回放。
func runCheckRules(args []string) error {
	fs := flag.NewFlagSet("check-rules", flag.ContinueOnError)
	rulesDir := fs.String("rules", "config/rules", "规则集目录")
	archiveDir := fs.String("baseline-archive", "",
		"基线口径档案目录（给了就核对每个规则集引用的 baseline_version 是否登记过、算法对不对得上）")
	asJSON := fs.Bool("json", false, "以 JSON 输出体检结果（供其他程序读取）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sets, err := ruleset.LoadDir(*rulesDir)
	if err != nil {
		return fmt.Errorf("装载规则集目录 %s 失败: %w", *rulesDir, err)
	}
	// 口径版本核对（给了档案目录才核）：规则集引用的基线口径版本必须在档案里
	// 登记过，且那一版的算法与规则里写的基线对得上。
	for _, s := range sets {
		if err := checkBaselineVersionAgainstArchive(s, *archiveDir); err != nil {
			return err
		}
	}
	if len(sets) == 0 {
		fmt.Printf("规则集目录: %s（没有 *.yaml 规则集文件）\n", *rulesDir)
		return nil
	}

	if *asJSON {
		return printRulesJSON(sets)
	}

	fmt.Printf("规则集目录: %s\n", *rulesDir)
	fmt.Printf("规则集: %d 个 / 规则 %d 条\n", len(sets), totalRules(sets))
	for _, s := range sets {
		fmt.Printf("\n规则集 %s\n", s.ID)
		fmt.Printf("  版本: %s ｜ 生效时间: %s ｜ 文件: %s\n",
			s.Version, s.EffectiveAt.Format("2006-01-02 15:04"), s.SourcePath)
		if s.Description != "" {
			fmt.Printf("  说明: %s\n", s.Description)
		}
		// 完备度口径单列一行：它是「这一期哪些设备不下结论」的判据，
		// 跟闲置阈值一样是设备科的口径，体检表里漏了它就等于漏了一半。
		fmt.Printf("  完备度口径: %s\n", s.Completeness.Describe())
		for _, r := range s.Rules {
			fmt.Printf("  规则 %s\n", r.ID)
			fmt.Printf("    判定式: %s\n", r.Expr)
			fmt.Printf("    基线: %s（%s）｜ 阈值: %.2f ｜ 持续: %s\n",
				r.Baseline, r.BaselineDisplay, r.Threshold, r.For)
			fmt.Printf("    排除态: %s\n", joinOrNone(r.Exclusions))
			fmt.Printf("    标签: %s\n", joinLabels(r.Labels))
		}
	}
	return nil
}

// loadShippedRuleSet 加载随包发布的规则集样例。
//
// 路径相对仓库根：测试的工作目录是 cmd/device-utilization-review/。
func loadShippedRuleSet() (*ruleset.Set, error) {
	return ruleset.Load(filepath.Join("..", "..", "config", "rules", "idle-utilization.yaml"))
}

// totalRules 规则总数。
func totalRules(sets []*ruleset.Set) int {
	n := 0
	for _, s := range sets {
		n += len(s.Rules)
	}
	return n
}

// joinOrNone 把列表拼成一行；空列表给个说明而不是空串。
func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "（无）"
	}
	return strings.Join(items, " / ")
}

// joinLabels 把标签拼成一行，按键排序。
func joinLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return "（无）"
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, labels[k]))
	}
	return strings.Join(parts, " / ")
}

// printRulesJSON 以 JSON 输出体检结果。
func printRulesJSON(sets []*ruleset.Set) error {
	type ruleJSON struct {
		RuleID     string            `json:"rule_id"`
		Expr       string            `json:"expr"`
		For        string            `json:"for"`
		Baseline   string            `json:"baseline"`
		Threshold  float64           `json:"threshold"`
		Exclusions []string          `json:"exclusions"`
		Labels     map[string]string `json:"labels"`
	}
	type setJSON struct {
		RuleSetID   string     `json:"rule_set_id"`
		Version     string     `json:"version"`
		EffectiveAt string     `json:"effective_at"`
		Description string     `json:"description"`
		SourcePath  string     `json:"source_path"`
		Rules       []ruleJSON `json:"rules"`
	}
	out := make([]setJSON, 0, len(sets))
	for _, s := range sets {
		item := setJSON{
			RuleSetID:   s.ID,
			Version:     s.Version,
			EffectiveAt: s.EffectiveAt.Format(time.RFC3339),
			Description: s.Description,
			SourcePath:  s.SourcePath,
		}
		for _, r := range s.Rules {
			item.Rules = append(item.Rules, ruleJSON{
				RuleID:     r.ID,
				Expr:       r.Expr,
				For:        r.For,
				Baseline:   r.Baseline,
				Threshold:  r.Threshold,
				Exclusions: r.Exclusions,
				Labels:     r.Labels,
			})
		}
		out = append(out, item)
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("输出 JSON 失败: %w", err)
	}
	fmt.Println(string(data))
	return nil
}
