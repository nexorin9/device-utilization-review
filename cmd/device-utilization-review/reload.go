package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/rules/ruleset"
)

// runReloadRules 热更新规则集：先过离线规则用例集，全绿才换口径。
//
// 这是设备科改口径的入口。改完 YAML 先跑一次（--dry-run 只看闸门结果），
// 确认能过再真换。真换会做四件事：
//
//  1. 校验规则集本身（字段级错误当场报，不换）；
//  2. 跑离线规则用例集（不过就落 RULE_SET_TEST_FAILED，不换）；
//  3. 归档这一版（记谁改的、改了哪些字段）并设为生效版本；
//  4. 切换生效口径（一次替换，没有中间态）。
//
// 换不过来的三种情形，**在跑的旧版本都保持不动**。
func runReloadRules(args []string) error {
	fs := flag.NewFlagSet("reload-rules", flag.ContinueOnError)
	rulesPath := fs.String("rules", "config/rules/idle-utilization.yaml", "规则集文件（文件名即规则集 id）")
	casesDir := fs.String("cases", "tests/gold/rules", "离线规则用例集目录（闸门用例来源）")
	versionsDir := fs.String("versions", "data/rule-versions", "规则集版本档案目录")
	archiveDir := fs.String("baseline-archive", "",
		"基线口径档案目录（给了就核对规则集引用的 baseline_version 是否登记过、算法对不对得上）")
	by := fs.String("by", "", "换口径的人（必填：口径要有人署名，出争议时要找得到人）")
	summary := fs.String("summary", "", "一句话说明这次改了什么（进变更留痕）")
	dryRun := fs.Bool("dry-run", false, "只跑闸门不换口径（干跑）")
	asJSON := fs.Bool("json", false, "以 JSON 输出结果")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// 署名只在真换时必填：干跑不归档、不生效，没什么东西要署名。
	if strings.TrimSpace(*by) == "" && !*dryRun {
		return errors.New("换口径必须给 --by：口径是设备科书面选定的，署谁的名要写进变更留痕")
	}

	set, err := ruleset.Load(*rulesPath)
	if err != nil {
		return fmt.Errorf("装载规则集 %s 失败: %w", *rulesPath, err)
	}
	// 口径版本核对：规则集引用的基线口径版本必须在档案里登记过，且那一版的
	// 算法与规则里写的基线对得上。
	//
	// **给了档案目录就必核对**（不放过）：规则集写着「用滚动中位数」、
	// 引用的却是上一版「自身同期」的版本号时，规则集照样能加载，跑出来的
	// 结论却不是声明的那种参照系 —— 这类错只有对着档案核才看得出来。
	if err := checkBaselineVersionAgainstArchive(set, *archiveDir); err != nil {
		return err
	}
	archive := ruleset.NewArchive(*versionsDir)
	if err := archive.Load(); err != nil {
		return fmt.Errorf("读规则集版本档案失败: %w", err)
	}
	hr := ruleset.NewHotReloader(archive, *casesDir)
	if err := hr.Restore(); err != nil {
		return fmt.Errorf("恢复当前生效口径失败: %w", err)
	}

	now := time.Now().UTC()
	if *dryRun {
		report, err := hr.Check(set)
		if err != nil {
			return printGateFailure(err, report, *asJSON)
		}
		return printGateOK(set, report, *asJSON, true)
	}

	res, err := hr.Reload(set, *by, *summary, now)
	if err != nil {
		var ge *ruleset.GateError
		if errors.As(err, &ge) {
			return printGateFailure(err, ge.Report, *asJSON)
		}
		return err
	}
	if *asJSON {
		data, merr := json.MarshalIndent(res, "", "  ")
		if merr != nil {
			return fmt.Errorf("输出 JSON 失败: %w", merr)
		}
		fmt.Println(string(data))
		return nil
	}
	fmt.Printf("规则集 %s：%s → %s\n", res.SetID, orNone(res.FromVersion), res.ToVersion)
	fmt.Printf("换口径人: %s\n", res.By)
	if res.Summary != "" {
		fmt.Printf("说明: %s\n", res.Summary)
	}
	fmt.Printf("闸门: %s\n", ruleset.SummarizeGate(res.Report))
	for _, line := range res.Change.Describe() {
		fmt.Printf("  · %s\n", line)
	}
	return nil
}

// runRulesHistory 回看规则集的历史版本与变更留痕。
//
// 「上个月那批结论是按哪版口径算的」—— 这个问题要有答案可查。
func runRulesHistory(args []string) error {
	fs := flag.NewFlagSet("rules-history", flag.ContinueOnError)
	versionsDir := fs.String("versions", "data/rule-versions", "规则集版本档案目录")
	setID := fs.String("set", "", "只看某一个规则集 id（缺省列全部）")
	asJSON := fs.Bool("json", false, "以 JSON 输出")
	if err := fs.Parse(args); err != nil {
		return err
	}
	archive := ruleset.NewArchive(*versionsDir)
	if err := archive.Load(); err != nil {
		return fmt.Errorf("读规则集版本档案失败: %w", err)
	}
	ids := archive.SetIDs()
	if *setID != "" {
		ids = []string{*setID}
	}
	if len(ids) == 0 {
		fmt.Printf("规则集版本档案: %s（还没有归档过任何版本）\n", *versionsDir)
		return nil
	}
	if *asJSON {
		type versionJSON struct {
			RuleSetID   string             `json:"rule_set_id"`
			Version     string             `json:"version"`
			EffectiveAt string             `json:"effective_at"`
			LoadedAt    string             `json:"loaded_at"`
			LoadedBy    string             `json:"loaded_by"`
			Summary     string             `json:"summary"`
			Active      bool               `json:"active"`
			Change      *ruleset.ChangeLog `json:"change,omitempty"`
		}
		out := make([]versionJSON, 0, len(ids))
		for _, id := range ids {
			active := archive.ActiveVersion(id)
			for _, rec := range archive.History(id) {
				out = append(out, versionJSON{
					RuleSetID:   rec.SetID,
					Version:     rec.Version,
					EffectiveAt: rec.EffectiveAt.Format(time.RFC3339),
					LoadedAt:    rec.LoadedAt.Format(time.RFC3339),
					LoadedBy:    rec.LoadedBy,
					Summary:     rec.Summary,
					Active:      rec.Version == active,
					Change:      rec.Change,
				})
			}
		}
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fmt.Errorf("输出 JSON 失败: %w", err)
		}
		fmt.Println(string(data))
		return nil
	}

	fmt.Printf("规则集版本档案: %s\n", *versionsDir)
	for _, id := range ids {
		active := archive.ActiveVersion(id)
		fmt.Printf("\n规则集 %s（当前生效: %s）\n", id, orNone(active))
		for _, rec := range archive.History(id) {
			mark := "  "
			if rec.Version == active {
				mark = "→ "
			}
			fmt.Printf("%s版本 %s ｜ 生效 %s ｜ 装入 %s ｜ %s\n",
				mark, rec.Version,
				rec.EffectiveAt.Format("2006-01-02 15:04"),
				rec.LoadedAt.Format("2006-01-02 15:04"),
				orNone(rec.LoadedBy))
			if rec.Summary != "" {
				fmt.Printf("    说明: %s\n", rec.Summary)
			}
			for _, line := range rec.Change.Describe() {
				fmt.Printf("    · %s\n", line)
			}
		}
	}
	return nil
}

// printGateFailure 打印闸门拒绝的详情。
func printGateFailure(err error, report *ruleset.GateReport, asJSON bool) error {
	if asJSON {
		payload := map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"code":   ruleset.CodeOf(err),
			"report": report,
		}
		data, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			return fmt.Errorf("输出 JSON 失败: %w", merr)
		}
		fmt.Println(string(data))
		return err
	}
	fmt.Fprintln(os.Stderr, "热更新被拒绝：")
	for _, line := range ruleset.DescribeGateReport(report) {
		fmt.Fprintln(os.Stderr, line)
	}
	return err
}

// printGateOK 打印闸门放行的结果。
func printGateOK(set *ruleset.Set, report *ruleset.GateReport, asJSON, dryRun bool) error {
	if asJSON {
		payload := map[string]any{
			"ok":          true,
			"dry_run":     dryRun,
			"rule_set_id": set.ID,
			"version":     set.Version,
			"report":      report,
		}
		data, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return fmt.Errorf("输出 JSON 失败: %w", err)
		}
		fmt.Println(string(data))
		return nil
	}
	verb := "闸门放行"
	if dryRun {
		verb = "闸门放行（干跑：没有换口径）"
	}
	fmt.Printf("%s：规则集 %s 版本 %s\n", verb, set.ID, set.Version)
	for _, line := range ruleset.DescribeGateReport(report) {
		fmt.Printf("  %s\n", line)
	}
	return nil
}

// orNone 空串给个说明而不是空着。
func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}
