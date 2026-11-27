package ruleset

// 完备度口径段的用例。
//
// 这一组守的是三件事：
//
//	1. **口径写得对就认**：段里的六项字段逐个解析成判据；
//	2. **口径写坏了要能改**：缺版本、字段名拼错、阈值越界，各给一个能照着
//    改的字段级错误；
//	3. **改了口径要换版本号**：口径变了却沿用旧版本号装上去，闸门挡下来
//    （RULE_SET_COMPLETENESS_VERSION_STALE）—— 否则历史结论说不清是哪
//    一版口径算的。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/verdict"
)

// completenessYAML 造一份带完备度段的规则集。
func completenessYAML(completeness string) string {
	return `rule_set_id: "test-set"
version: "2026-02-01"
effective_at: "2026-02-01T00:00:00Z"
baseline_version: "bv-test-2026-02-01"
description: "测试用规则集"
` + completeness + `
rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions: []
    labels:
      basis: "R5"
`
}

// TestCompletenessBlockParsed 完备度段逐项解析成判据。
func TestCompletenessBlockParsed(t *testing.T) {
	set, err := LoadBytes([]byte(completenessYAML(`
completeness:
  version: "cp-2026-02-01"
  min_coverage_days: 20
  min_baseline_days: 10
  max_gap_days: 5
  dirty_ratio_threshold: 0.1
  require_adjudicated: false
`)), "test-set.yaml")
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	p := set.Completeness
	if p.Version != "cp-2026-02-01" {
		t.Errorf("口径版本 = %q，期望 cp-2026-02-01", p.Version)
	}
	if p.MinCoverageDays != 20 {
		t.Errorf("最低覆盖天数 = %d，期望 20", p.MinCoverageDays)
	}
	if p.MinBaselineDays != 10 {
		t.Errorf("基线最少天数 = %d，期望 10", p.MinBaselineDays)
	}
	if p.MaxGapDays != 5 {
		t.Errorf("最长缺口上限 = %d，期望 5", p.MaxGapDays)
	}
	if p.DirtyRatioThreshold != 0.1 {
		t.Errorf("坏行占比上限 = %g，期望 0.1", p.DirtyRatioThreshold)
	}
	if p.RequireAdjudicated {
		t.Error("require_adjudicated = false 应被解析成不阻断歧义")
	}
}

// TestCompletenessBlockOptional 没写完备度段时用默认口径。
func TestCompletenessBlockOptional(t *testing.T) {
	set, err := LoadBytes([]byte(completenessYAML("")), "test-set.yaml")
	if err != nil {
		t.Fatalf("装载失败: %v", err)
	}
	if !set.Completeness.Equal(verdict.DefaultCompletenessPolicy()) {
		t.Errorf("没写完备度段时应取默认口径，实际 %s", set.Completeness.Describe())
	}
}

// TestCompletenessBlockErrors 完备度段写坏时的字段级错误。
func TestCompletenessBlockErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		code string
	}{
		{
			name: "缺版本号",
			body: "completeness:\n  min_coverage_days: 20\n",
			code: string(CodeFieldMissing),
		},
		{
			name: "字段名拼错",
			body: "completeness:\n  version: \"cp-1\"\n  min_coverage_day: 20\n",
			code: string(CodeFieldUnknown),
		},
		{
			name: "坏行上限越界",
			body: "completeness:\n  version: \"cp-1\"\n  dirty_ratio_threshold: 1.5\n",
			code: string(CodeThresholdOutOfRange),
		},
		{
			name: "坏行上限为 0",
			body: "completeness:\n  version: \"cp-1\"\n  dirty_ratio_threshold: 0\n",
			code: string(CodeThresholdOutOfRange),
		},
		{
			name: "覆盖天数写成小数",
			body: "completeness:\n  version: \"cp-1\"\n  min_coverage_days: 2.5\n",
			code: string(CodeFieldTypeInvalid),
		},
		{
			name: "版本号不合法",
			body: "completeness:\n  version: \"cp 1\"\n",
			code: string(CodeVersionInvalid),
		},
		{
			name: "歧义开关写成文本",
			body: "completeness:\n  version: \"cp-1\"\n  require_adjudicated: \"是\"\n",
			code: string(CodeFieldTypeInvalid),
		},
	}
	for _, c := range cases {
		_, err := LoadBytes([]byte(completenessYAML(c.body)), "test-set.yaml")
		if err == nil {
			t.Errorf("%s: 该报错却没报", c.name)
			continue
		}
		if got := CodeOf(err); got != c.code {
			t.Errorf("%s: 错误码 = %q，期望 %q（错误：%v）", c.name, got, c.code, err)
		}
	}
}

// TestCompletenessVersionRequiredOnChange 口径变了却沿用旧版本号 → 闸门挡下。
//
// 这是「换了口径要换版本号」这条纪律的执行点：历史结论按版本回放，
// 换了阈值不换版本号，回放出来的结论就不是当初那一版。
func TestCompletenessVersionRequiredOnChange(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)

	archive := NewArchive("")
	reloader := NewHotReloader(archive, shippedCasesDir)
	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	// 只改完备度口径（阈值从 25% 调到 10%），版本号不动。
	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.1")
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	if second.Version != first.Version {
		t.Fatalf("测试前提不成立：版本号应保持不变")
	}
	_, err = reloader.Reload(second, "设备科 李工", "把坏行上限调严", time.Now())
	if err == nil {
		t.Fatal("换了完备度口径却沿用旧版本号，不该被放行")
	}
	if got := CodeOf(err); got != string(CodeCompletenessVersionStale) {
		t.Fatalf("错误码 = %q，期望 %q（错误：%v）", got, CodeCompletenessVersionStale, err)
	}
	// 在跑的旧版本原样不动。
	if v := reloader.ActiveVersion(first.ID); v != first.Version {
		t.Errorf("在跑的版本 = %q，期望 %q", v, first.Version)
	}
}

// TestCompletenessVersionBumpAllowed 换了口径也换了版本号 → 放行。
func TestCompletenessVersionBumpAllowed(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)

	archive := NewArchive("")
	reloader := NewHotReloader(archive, shippedCasesDir)
	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.1")
	patchRuleSet(t, path, `version: "2026-01-20"`, `version: "2026-03-01"`)
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	res, err := reloader.Reload(second, "设备科 李工", "把坏行上限调严", time.Now())
	if err != nil {
		t.Fatalf("换了版本号的口径不该被挡：%v", err)
	}
	if res.ToVersion != "2026-03-01" {
		t.Errorf("换上的版本 = %q，期望 2026-03-01", res.ToVersion)
	}
}

// TestCompletenessArchivedWithVersion 完备度口径跟着版本一起归档。
//
// 归档的是**口径本身**：三个月后回放历史结论时，得以知道当时用的是
// 哪一版完备度阈值。
func TestCompletenessArchivedWithVersion(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)

	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)
	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.1")
	patchRuleSet(t, path, `version: "2026-01-20"`, `version: "2026-03-01"`)
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	if _, err := reloader.Reload(second, "设备科 李工", "把坏行上限调严", time.Now()); err != nil {
		t.Fatalf("换了版本号的口径不该被挡：%v", err)
	}

	rec, ok := archive.Current(first.ID)
	if !ok {
		t.Fatal("档案里没有当前生效版本")
	}
	if rec.Completeness.DirtyRatioThreshold != 0.1 {
		t.Errorf("归档的坏行上限 = %g，期望 0.1", rec.Completeness.DirtyRatioThreshold)
	}
	if rec.Completeness.Version != "cp-2026-03-01" {
		t.Errorf("归档的完备度版本 = %q，期望 cp-2026-03-01", rec.Completeness.Version)
	}
	// 变更留痕里要看得见改了完备度口径的哪个字段。
	if rec.Change == nil {
		t.Fatal("变更留痕为空")
	}
	found := false
	for _, ch := range rec.Change.Changes {
		if ch.RuleID == "completeness" {
			found = true
			if !strings.Contains(strings.Join(ch.Fields, ","), "dirty_ratio_threshold") {
				t.Errorf("完备度变更留痕的字段 = %v，期望含 dirty_ratio_threshold", ch.Fields)
			}
		}
	}
	if !found {
		t.Errorf("变更留痕里没有完备度口径的变更：%+v", rec.Change.Changes)
	}

	// 旧版本回放：口径仍是旧版那一套。
	old, err := archive.Version(first.ID, "2026-01-20")
	if err != nil {
		t.Fatalf("回看旧版本失败：%v", err)
	}
	if old.Completeness.DirtyRatioThreshold != 0.25 {
		t.Errorf("旧版本的坏行上限 = %g，期望 0.25", old.Completeness.DirtyRatioThreshold)
	}
	restored, err := old.Set()
	if err != nil {
		t.Fatalf("旧版本还原失败：%v", err)
	}
	if restored.Completeness.DirtyRatioThreshold != 0.25 {
		t.Errorf("还原后的坏行上限 = %g，期望 0.25", restored.Completeness.DirtyRatioThreshold)
	}
}

// TestCompletenessArchivedFileKeepsPolicy 归档文件里有完备度口径。
func TestCompletenessArchivedFileKeepsPolicy(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)
	set, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(set, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "versions", "idle-utilization.json"))
	if err != nil {
		t.Fatalf("读归档文件失败：%v", err)
	}
	for _, want := range []string{"cp-2026-01-20", "dirty_ratio_threshold", "min_coverage_days"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("归档文件里没有 %q：\n%s", want, body)
		}
	}
}

// TestDiffCompleteness 完备度口径的变更留痕逐字段列出。
func TestDiffCompleteness(t *testing.T) {
	a := verdict.DefaultCompletenessPolicy()
	b := a
	b.MinCoverageDays = 20
	b.DirtyRatioThreshold = 0.1
	changes := DiffCompleteness(a, b)
	if len(changes) != 1 {
		t.Fatalf("变更条数 = %d，期望 1", len(changes))
	}
	fields := strings.Join(changes[0].Fields, ",")
	for _, want := range []string{"min_coverage_days", "dirty_ratio_threshold"} {
		if !strings.Contains(fields, want) {
			t.Errorf("变更字段 = %v，期望含 %s", changes[0].Fields, want)
		}
	}
	if changes[0].RuleID != "completeness" {
		t.Errorf("变更条目 id = %q，期望 completeness", changes[0].RuleID)
	}
	// 口径没变 → 没有变更留痕。
	if got := DiffCompleteness(a, a); len(got) != 0 {
		t.Errorf("口径没变却报出 %d 条变更", len(got))
	}
}
