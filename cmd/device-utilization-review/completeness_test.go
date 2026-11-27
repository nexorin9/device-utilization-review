package main

// 完备度判定（R7）的命令行贯通测试。
//
// 这一组守的是「数据不全的设备真的不会进派单流程」：
//
//	判定清单里它是一条 insufficient_data（这一期判不了）；
//	可派单清单里没有它 —— 不产生工单；
//	原因要具体到能派活（补采集 / 让厂商重导 / 等人裁决）。
//
// 用的是**真实形态的样例**（tests/samples 的厂商投递目录），不是手写的
// JSON：脏行、GB18030 回退、歧义队列都在里面，判定的行为要跟真实批次
// 一致。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// completenessVerdict 读判定清单里某台设备的结论行。
func completenessVerdict(t *testing.T, path, assetNo string) map[string]string {
	t.Helper()
	header, rows := readCSV(t, path)
	for _, r := range rows {
		if len(r) < len(header) {
			continue
		}
		rec := map[string]string{}
		for i, h := range header {
			rec[h] = r[i]
		}
		if rec["asset_no"] == assetNo {
			return rec
		}
	}
	t.Fatalf("判定清单里没有设备 %s", assetNo)
	return nil
}

// TestReportCompletenessOnRealSample 真实样例上的完备度判定。
//
// 样例里有两类不完备：ZC-2025-0601 近期只采到 20 天（采集缺口），
// ZC-2021-0188 挂着一条未裁决的歧义（歧义未决）。两台都不该被判闲置。
func TestReportCompletenessOnRealSample(t *testing.T) {
	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples",
		"--out", out,
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	header, rows := readCSV(t, out)
	if len(rows) != 8 {
		t.Fatalf("判定条数 = %d，期望 8（与 task 1 基线一致）", len(rows))
	}
	for _, col := range []string{"completeness", "incomplete_code", "incomplete_label",
		"incomplete_category", "completeness_version", "gap_summary"} {
		if headerIndex(header, col) < 0 {
			t.Fatalf("判定清单缺列 %q: %v", col, header)
		}
	}

	// 采集缺口：近期只采到 20 天，低于最低覆盖 25 天。
	gap := completenessVerdict(t, out, "ZC-2025-0601")
	if gap["verdict"] != "insufficient_data" {
		t.Errorf("ZC-2025-0601 的结论 = %q，期望 insufficient_data", gap["verdict"])
	}
	if gap["completeness"] != "incomplete" {
		t.Errorf("ZC-2025-0601 的完备度 = %q，期望 incomplete", gap["completeness"])
	}
	if gap["incomplete_code"] != "collection_gap" {
		t.Errorf("ZC-2025-0601 的不完备原因码 = %q，期望 collection_gap", gap["incomplete_code"])
	}
	if gap["incomplete_label"] != "采集缺口" {
		t.Errorf("ZC-2025-0601 的不完备标签 = %q，期望 采集缺口", gap["incomplete_label"])
	}
	if !strings.Contains(gap["reason"], "近 30 天仅 20 天有流水") {
		t.Errorf("ZC-2025-0601 的原因应写清覆盖天数，实际 %q", gap["reason"])
	}
	if gap["basis_rule"] != "R7" {
		t.Errorf("ZC-2025-0601 的依据规则 = %q，期望 R7", gap["basis_rule"])
	}
	if gap["gap_summary"] == "" {
		t.Error("ZC-2025-0601 应记下采集缺口区间")
	}

	// 歧义未决：VN-9100 命中两台候选，裁决前那批行不并入任何设备 ——
	// 候选设备这一期说不准，不出闲置结论。
	amb := completenessVerdict(t, out, "ZC-2021-0188")
	if amb["verdict"] != "insufficient_data" {
		t.Errorf("ZC-2021-0188 的结论 = %q，期望 insufficient_data（歧义未决）", amb["verdict"])
	}
	if amb["incomplete_code"] != "ambiguity_pending" {
		t.Errorf("ZC-2021-0188 的不完备原因码 = %q，期望 ambiguity_pending", amb["incomplete_code"])
	}
	if amb["incomplete_category"] != "歧义未决" {
		t.Errorf("ZC-2021-0188 的不完备归口 = %q，期望 歧义未决", amb["incomplete_category"])
	}
	if !strings.Contains(amb["reason"], "VN-9100") {
		t.Errorf("ZC-2021-0188 的原因应点名歧义厂商编号，实际 %q", amb["reason"])
	}

	// 其余设备数据齐全：完备、无不完备原因。
	ok := completenessVerdict(t, out, "ZC-2022-0308")
	if ok["verdict"] != "idle" {
		t.Errorf("ZC-2022-0308 的结论 = %q，期望 idle", ok["verdict"])
	}
	if ok["completeness"] != "complete" {
		t.Errorf("ZC-2022-0308 的完备度 = %q，期望 complete", ok["completeness"])
	}
	if ok["incomplete_code"] != "" || ok["incomplete_label"] != "" {
		t.Errorf("完备的设备不该带不完备原因: %q / %q", ok["incomplete_code"], ok["incomplete_label"])
	}
	if ok["completeness_version"] == "" {
		t.Error("判定应记下完备度口径版本")
	}
}

// TestReportIncompleteProducesNoDispatch 数据不全的设备不产生工单。
//
// 「不产生工单」由代码保证（Dispatchable），不靠调用方自觉。
func TestReportIncompleteProducesNoDispatch(t *testing.T) {
	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples",
		"--out", out,
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	header, rows := readCSV(t, out)
	colAsset := headerIndex(header, "asset_no")
	colVerdict := headerIndex(header, "verdict")
	colCompleteness := headerIndex(header, "completeness")

	dispatchable := 0
	incomplete := 0
	for _, r := range rows {
		switch r[colVerdict] {
		case "idle":
			if r[colCompleteness] != "complete" {
				t.Errorf("%s 判闲置但完备度 = %q，数据不全不该判闲置", r[colAsset], r[colCompleteness])
			}
			dispatchable++
		case "insufficient_data":
			incomplete++
			if r[colCompleteness] != "incomplete" {
				t.Errorf("%s 判数据不全但完备度 = %q", r[colAsset], r[colCompleteness])
			}
		}
	}
	if incomplete == 0 {
		t.Fatal("样例里应至少有一台判数据不全")
	}
	// 3 条闲置 + 3 条未闲置 + 2 条数据不全 = 8 条。
	if dispatchable != 3 {
		t.Errorf("闲置判定 = %d 条，期望 3 条", dispatchable)
	}
}

// TestReportDirtyRatioTriggersIncomplete 坏行占比超阈 → 判数据不全。
//
// 这一条用一份**坏行占多数**的投递文件：覆盖度是够的（每天都有一行能
// 解析），但坏行太多，剩下的数字不可信 —— 覆盖度与可信度分开判。
func TestReportDirtyRatioTriggersIncomplete(t *testing.T) {
	dir := t.TempDir()

	ledger := "asset_no,name,model,reg_cert_no,udi_di,dept_code,status,purchase_date,install_date,device_alias\n" +
		"ZC-DIRTY,脏数据设备,M-1,TEST-1,(69)0001,1001,在用,2024-01-01,2024-02-01,VN-DIRTY\n"
	if err := os.WriteFile(filepath.Join(dir, "asset_ledger.csv"), []byte(ledger), 0o644); err != nil {
		t.Fatalf("写台账失败: %v", err)
	}

	var usage strings.Builder
	usage.WriteString("asset_no,check_time,item_code,quantity,device_name\n")
	// 基线窗口 2025-05 每天 10 台次（干净行）。
	for day := 1; day <= 31; day++ {
		fmt.Fprintf(&usage, "VN-DIRTY,2025-05-%02dT09:30:00,IMG-X,10,设备\n", day)
	}
	// 近期窗口 2025-06：每天 1 行干净的 + 4 行脏的（数量不是数字）。
	for day := 1; day <= 30; day++ {
		fmt.Fprintf(&usage, "VN-DIRTY,2025-06-%02dT09:30:00,IMG-X,1,设备\n", day)
		for k := 0; k < 4; k++ {
			fmt.Fprintf(&usage, "VN-DIRTY,2025-06-%02dT09:30:00,IMG-X,不是数字,设备\n", day)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor_usage.csv"), []byte(usage.String()), 0o644); err != nil {
		t.Fatalf("写厂商流水失败: %v", err)
	}

	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{"--samples", dir, "--out", out}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	rec := completenessVerdict(t, out, "ZC-DIRTY")
	if rec["verdict"] != "insufficient_data" {
		t.Fatalf("坏行超阈却判 %q，期望 insufficient_data", rec["verdict"])
	}
	if rec["incomplete_code"] != "dirty_ratio" {
		t.Errorf("不完备原因码 = %q，期望 dirty_ratio", rec["incomplete_code"])
	}
	if rec["incomplete_category"] != "脏行超阈" {
		t.Errorf("不完备归口 = %q，期望 脏行超阈", rec["incomplete_category"])
	}
	if !strings.Contains(rec["reason"], "坏行占比") {
		t.Errorf("原因应写清坏行占比，实际 %q", rec["reason"])
	}
}

// TestReportCompletenessFollowsRuleSet 完备度口径跟着规则集走。
//
// 规则集里写了 completeness 段，判定就按那版口径算，并把口径版本记进
// 判定清单 —— 历史结论要能说清是哪一版口径算的。
func TestReportCompletenessFollowsRuleSet(t *testing.T) {
	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples",
		"--out", out,
		"--rule-set", "../../config/rules/idle-utilization.yaml",
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	rec := completenessVerdict(t, out, "ZC-2025-0601")
	if rec["completeness_version"] != "cp-2026-01-20" {
		t.Errorf("完备度口径版本 = %q，期望规则集里的 cp-2026-01-20", rec["completeness_version"])
	}
}

// TestReportNoBaselineProducesInsufficientData 样本不足：同期基线窗口无流水。
//
// 这一类与前三种都不同：数据**采到了**（覆盖度够、坏行不多、绑定也唯一），
// 但没有可比的参照系 —— 没有同期基线就无从判断「用得少不少」。
// 拿 0 当基线去比，等于「没采到数」和「真的一台没用」都判成闲置。
func TestReportNoBaselineProducesInsufficientData(t *testing.T) {
	dir := t.TempDir()

	ledger := "asset_no,name,model,reg_cert_no,udi_di,dept_code,status,purchase_date,install_date,device_alias\n" +
		"ZC-NOBASE,刚装设备,M-1,TEST-1,(69)0002,1001,在用,2024-01-01,2024-02-01,VN-NOBASE\n"
	if err := os.WriteFile(filepath.Join(dir, "asset_ledger.csv"), []byte(ledger), 0o644); err != nil {
		t.Fatalf("写台账失败: %v", err)
	}

	// 只有近期窗口（2025-06）的流水，基线窗口（2025-05）一行都没有。
	var usage strings.Builder
	usage.WriteString("asset_no,check_time,item_code,quantity,device_name\n")
	for day := 1; day <= 30; day++ {
		fmt.Fprintf(&usage, "VN-NOBASE,2025-06-%02dT09:30:00,IMG-X,1,设备\n", day)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor_usage.csv"), []byte(usage.String()), 0o644); err != nil {
		t.Fatalf("写厂商流水失败: %v", err)
	}

	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{"--samples", dir, "--out", out}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	rec := completenessVerdict(t, out, "ZC-NOBASE")
	if rec["verdict"] != "insufficient_data" {
		t.Fatalf("没有基线却判 %q，期望 insufficient_data", rec["verdict"])
	}
	if rec["incomplete_code"] != "no_baseline" {
		t.Errorf("不完备原因码 = %q，期望 no_baseline", rec["incomplete_code"])
	}
	if rec["incomplete_category"] != "样本不足" {
		t.Errorf("不完备归口 = %q，期望 样本不足", rec["incomplete_category"])
	}
	if rec["incomplete_label"] != "基线无有效使用量" {
		t.Errorf("不完备标签 = %q，期望 基线无有效使用量", rec["incomplete_label"])
	}
	if !strings.Contains(rec["reason"], "基线") {
		t.Errorf("原因应写清是基线的问题，实际 %q", rec["reason"])
	}
}

// TestReloadRulesRejectsCompletenessPolicyFlip 完备度口径改了导致结论翻转 → 拒收。
//
// 这一条守的是「改口径要先过离线用例集」：R7 那几条「数据不全」的用例
// 不被任何闲置规则认领，改完备度阈值时它们在规则认领那道闸门里是
// 「未认领」—— 没人拦。这道专门的复核把它们逐条重算一遍，结论翻了的
// 挡下来。
func TestReloadRulesRejectsCompletenessPolicyFlip(t *testing.T) {
	dir := t.TempDir()
	versions := t.TempDir()

	data, err := os.ReadFile(shippedRuleSet)
	if err != nil {
		t.Fatalf("读随包规则集失败: %v", err)
	}
	loosened := filepath.Join(dir, "idle-utilization.yaml")
	out := strings.Replace(string(data), "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.5", 1)
	out = strings.Replace(out, `version: "2026-01-20"`, `version: "2026-03-01"`, 1)
	out = strings.Replace(out, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`, 1)
	if out == string(data) {
		t.Fatal("没能在规则集里定位到完备度阈值")
	}
	if err := os.WriteFile(loosened, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败: %v", err)
	}

	err = runReloadRules([]string{
		"--rules", loosened,
		"--cases", shippedCases,
		"--versions", versions,
		"--by", "设备科 李工",
		"--summary", "把坏行上限调宽",
	})
	if err == nil {
		t.Fatal("完备度口径改了导致用例结论翻转，不该被放行")
	}
	if !strings.Contains(err.Error(), "RULE_SET_COMPLETENESS_POLICY_CONFLICT") {
		t.Fatalf("错误里没有完备度口径冲突这个码：%v", err)
	}
	if !strings.Contains(err.Error(), "R7-02") {
		t.Errorf("错误应点名翻转的用例 R7-02：%v", err)
	}
	// 被拒的口径不进档案，在跑的旧版本原样不动。
	entries, err := os.ReadDir(versions)
	if err != nil {
		t.Fatalf("读版本档案目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("被拒的口径不该进档案，目录里有 %d 个文件", len(entries))
	}
}

// TestRuleCheckReportsCompletenessSection 离线单测 CLI 单独报完备度复核。
//
// 设备科改完完备度口径先跑离线单测 —— 这一步就能看出「哪条用例的结论
// 翻了」，不用等到热更新被拒。
func TestRuleCheckReportsCompletenessSection(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile(shippedRuleSet)
	if err != nil {
		t.Fatalf("读随包规则集失败: %v", err)
	}
	loosened := filepath.Join(dir, "idle-utilization.yaml")
	out := strings.Replace(string(data), "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.5", 1)
	out = strings.Replace(out, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`, 1)
	if err := os.WriteFile(loosened, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败: %v", err)
	}

	restore := captureRuleCheckStdout(t)
	err = runRuleCheck([]string{
		"--files", shippedCases,
		"--rules", loosened,
	})
	output := restore()
	if err == nil {
		t.Fatal("完备度口径翻转后离线单测不该全绿")
	}
	// 报告里要看得见「哪条用例翻了」：只说「没过」等于让人自己再查一遍。
	for _, want := range []string{"完备度口径复核", "R7-02", "insufficient_data", "idle"} {
		if !strings.Contains(output, want) {
			t.Errorf("离线单测输出里没有 %q：\n%s", want, output)
		}
	}
}
