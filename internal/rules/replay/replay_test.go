package replay

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/rules/ruleset"
	"device-utilization-review/internal/verdict"
)

// 这一组测试守的是「版本与结论的绑定」：
//
//	1. 每条判定都记着产出它的规则集版本；
//	2. 按**同一版**重放，结论逐条一致（历史结论站得住）；
//	3. 按**另一版**重放，差异能被点名（结论为什么变了说得清）。

// 规则集 YAML 模板（两版：只改阈值）。
const ruleSetTmpl = `rule_set_id: "idle-utilization"
version: "%s"
effective_at: "%sT00:00:00Z"
baseline_version: "bv-self-2026-01-15"
description: "重放测试用的规则集"

rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * %s"
    for: "0d"
    baseline: "self_prev_window"
    threshold: %s
    exclusions:
      - "调拨在途"
    labels:
      severity: "warning"
      basis: "R5"
`

// writeRuleSet 写一版规则集到临时目录，返回文件路径。
func writeRuleSet(t *testing.T, dir, version, threshold string) string {
	t.Helper()
	// 每个版本一个子目录：文件名即规则集 id，同名文件不能互相覆盖。
	dir = filepath.Join(dir, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	path := filepath.Join(dir, "idle-utilization.yaml")
	body := sprintfRuleSet(version, version, threshold, threshold)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
	return path
}

// sprintfRuleSet 拼规则集 YAML。
func sprintfRuleSet(version, effectiveAt, exprThreshold, threshold string) string {
	return `rule_set_id: "idle-utilization"
version: "` + version + `"
effective_at: "` + effectiveAt + `T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
description: "重放测试用的规则集"

rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * ` + exprThreshold + `"
    for: "0d"
    baseline: "self_prev_window"
    threshold: ` + threshold + `
    exclusions:
      - "调拨在途"
    labels:
      severity: "warning"
      basis: "R5"
`
}

// facts 造一批事实：前 10 天每天 10 次，后 10 天每天 1 次（近期明显塌了）。
func facts() []ingest.FactRow {
	var out []ingest.FactRow
	start, _ := time.Parse("2006-01-02", "2025-06-01")
	line := 1
	for i := 0; i < 20; i++ {
		v := 10.0
		if i >= 10 {
			v = 1
		}
		out = append(out, ingest.FactRow{
			EntityKey: "ZC-1",
			Metric:    "usage_count",
			TS:        start.AddDate(0, 0, i),
			Value:     v,
			Source:    "vendor_usage.csv",
			RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line},
		})
		line++
	}
	return out
}

// baseOptions 判定参数（窗口 10 天，与测试数据对齐）。
func baseOptions() verdict.Options {
	o := verdict.DefaultOptions()
	o.WindowDays = 10
	o.MinCoverageDays = 8
	o.EvalTime = time.Date(2025, 6, 20, 0, 0, 0, 0, time.UTC)
	return o
}

// TestVerdictCarriesRuleSetVersion 每条判定都记着产出它的版本。
func TestVerdictCarriesRuleSetVersion(t *testing.T) {
	opts := baseOptions()
	opts.RuleSetID = "idle-utilization"
	opts.RuleSetVersion = "2026-01-15"
	opts.RuleID = "R5-idle"
	vs := verdict.Evaluate(facts(), opts)
	if len(vs) == 0 {
		t.Fatal("没有判定出来")
	}
	for _, v := range vs {
		if v.RuleSetID != "idle-utilization" || v.RuleSetVersion != "2026-01-15" {
			t.Errorf("判定 %s 没带版本：规则集 %q 版本 %q", v.AssetNo, v.RuleSetID, v.RuleSetVersion)
		}
		if v.BasisRule != "R5-idle" {
			t.Errorf("判定 %s 的依据规则 = %q，期望 R5-idle", v.AssetNo, v.BasisRule)
		}
	}
}

// TestReplaySameVersionSameConclusion 按同一版重放，结论逐条一致。
func TestReplaySameVersionSameConclusion(t *testing.T) {
	dir := t.TempDir()
	archive := ruleset.NewArchive("")
	set, err := ruleset.Load(writeRuleSet(t, dir, "2026-01-15", "0.3"))
	if err != nil {
		t.Fatalf("装载规则集失败：%v", err)
	}
	if _, err := archive.Register(set, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("归档失败：%v", err)
	}
	if err := archive.Activate("idle-utilization", "2026-01-15"); err != nil {
		t.Fatalf("设生效版本失败：%v", err)
	}

	// 历史结论：按 v1 口径算出来，并打上版本号。
	opts := baseOptions()
	opts.Threshold = 0.3
	opts.RuleSetID = "idle-utilization"
	opts.RuleSetVersion = "2026-01-15"
	opts.RuleID = "R5-idle"
	hist := verdict.Evaluate(facts(), opts)
	if len(hist) != 1 || hist[0].Verdict != verdict.VerdictIdle {
		t.Fatalf("历史结论 = %+v，期望 1 条 idle", hist)
	}

	// 按 v1 重放。
	res, err := Replay(archive, "idle-utilization", "2026-01-15", "R5-idle", facts(), baseOptions())
	if err != nil {
		t.Fatalf("重放失败：%v", err)
	}
	if res.Version != "2026-01-15" || res.Threshold != 0.3 {
		t.Fatalf("重放用的版本 / 阈值 = %q / %v，期望 2026-01-15 / 0.3", res.Version, res.Threshold)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Verdict != verdict.VerdictIdle {
		t.Fatalf("重放结论 = %+v，期望 1 条 idle", res.Verdicts)
	}
	if diffs := Compare(hist, res.Verdicts); len(diffs) != 0 {
		t.Fatalf("按同一版重放却对不上历史结论：%+v", diffs)
	}
}

// TestReplayDifferentVersionExplainsChange 按另一版重放，差异说得清。
//
// 这是「结论为什么变了」的可核对答案：不是「阈值好像改了」，而是
// 「按 2026-04-01 那版重放，这台设备的结论从闲置变成不闲置」。
func TestReplayDifferentVersionExplainsChange(t *testing.T) {
	dir := t.TempDir()
	archive := ruleset.NewArchive("")
	for _, v := range []struct {
		version   string
		threshold string
	}{
		{"2026-01-15", "0.3"},
		{"2026-04-01", "0.1"},
	} {
		set, err := ruleset.Load(writeRuleSet(t, dir, v.version, v.threshold))
		if err != nil {
			t.Fatalf("装载规则集失败：%v", err)
		}
		if _, err := archive.Register(set, "设备科 李工", "口径调整", time.Now()); err != nil {
			t.Fatalf("归档失败：%v", err)
		}
	}
	if err := archive.Activate("idle-utilization", "2026-04-01"); err != nil {
		t.Fatalf("设生效版本失败：%v", err)
	}

	// 历史结论：按 v1（阈值 0.3）算的。
	opts := baseOptions()
	opts.Threshold = 0.3
	opts.RuleSetID = "idle-utilization"
	opts.RuleSetVersion = "2026-01-15"
	opts.RuleID = "R5-idle"
	hist := verdict.Evaluate(facts(), opts)
	if len(hist) != 1 || hist[0].Verdict != verdict.VerdictIdle {
		t.Fatalf("历史结论 = %+v，期望 1 条 idle", hist)
	}

	// 按 v2（阈值 0.9）重放：同一批事实，结论应当翻转。
	res, err := Replay(archive, "idle-utilization", "2026-04-01", "R5-idle", facts(), baseOptions())
	if err != nil {
		t.Fatalf("重放失败：%v", err)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Verdict != verdict.VerdictNotIdle {
		t.Fatalf("按新口径重放的结论 = %+v，期望 1 条 not_idle", res.Verdicts)
	}
	diffs := Compare(hist, res.Verdicts)
	if len(diffs) == 0 {
		t.Fatal("两版口径结论不同，重放却报没差异")
	}
	joined := ""
	for _, d := range diffs {
		joined += d.AssetNo + " " + d.Field + " " + d.Historical + " → " + d.Replayed + "\n"
	}
	if !contains(joined, "结论") || !contains(joined, "idle") || !contains(joined, "not_idle") {
		t.Errorf("差异没点名结论怎么变的：\n%s", joined)
	}
	// 版本差异也要报到 —— 结论变了是因为口径变了。
	if !contains(joined, "规则集版本") {
		t.Errorf("差异没报到规则集版本：\n%s", joined)
	}
}

// TestReplayUnknownVersion 查一个没归档过的版本 → 明确报错。
func TestReplayUnknownVersion(t *testing.T) {
	archive := ruleset.NewArchive("")
	_, err := Replay(archive, "idle-utilization", "2099-01-01", "", facts(), baseOptions())
	if err == nil {
		t.Fatal("没归档过的版本不该重放出结论")
	}
	if code := ruleset.CodeOf(err); code != string(ruleset.CodeVersionUnknown) {
		t.Fatalf("错误码 = %q，期望 %q（错误信息：%v）", code, ruleset.CodeVersionUnknown, err)
	}
}

// contains 判断字符串里有没有这一段。
func contains(s, want string) bool {
	return len(want) == 0 || (len(s) >= len(want) && indexOf(s, want) >= 0)
}

// indexOf 找子串位置。
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
