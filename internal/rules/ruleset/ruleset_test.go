package ruleset

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// validRuleSet 一份完全合法的规则集 YAML。
//
// 这份样例是本包的「金标准正面用例」：它必须能加载成功，且每个字段都
// 取到预期值。任何加载规则的改动都不能把它弄坏。
//
// **两条规则用的是同一种基线**（自身同期）：一份《设备使用情况与闲置
// 设备清单》只能有一种口径 —— 两种基线混在一个规则集里，同一张表上
// 「跟谁比」逐行都不一样，设备科没法逐行复核（加载会被拒，
// RULE_SET_BASELINE_CONFLICT）。别的基线各写各的规则集。
const validRuleSet = `# 医学装备科 · 设备闲置嫌疑判定口径
rule_set_id: "idle-utilization"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
description: "近 N 天日均使用量低于同期基线一定比例，且连续若干天成立，判为闲置嫌疑"
rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions:
      - "调拨在途"
      - "返修停机"
      - "季节性停用"
      - "观察期未满"
    labels:
      severity: "warning"
      category: "闲置嫌疑"
  - rule_id: "R5-idle-strict"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[60d]) * 0.25"
    for: "14d"
    baseline: "self_prev_window"
    threshold: 0.25
    exclusions:
      - "调拨在途"
      - "返修停机"
    labels:
      severity: "info"
      category: "闲置嫌疑（严口径）"
`

// loadValid 加载一份合法规则集；失败直接让测试失败。
func loadValid(t *testing.T) *Set {
	t.Helper()
	set, err := LoadBytes([]byte(validRuleSet), "idle-utilization.yaml")
	if err != nil {
		t.Fatalf("合法规则集加载失败: %v", err)
	}
	return set
}

// TestLoadValidRuleSet 一条完全合法的规则集必须加载成功，且各字段取到预期值。
func TestLoadValidRuleSet(t *testing.T) {
	set := loadValid(t)

	if set.ID != "idle-utilization" {
		t.Errorf("规则集 id = %q, 期望 idle-utilization", set.ID)
	}
	if set.Version != "2026-01-15" {
		t.Errorf("版本号 = %q, 期望 2026-01-15", set.Version)
	}
	want := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	if !set.EffectiveAt.Equal(want) {
		t.Errorf("生效时间 = %v, 期望 %v", set.EffectiveAt, want)
	}
	if set.Description == "" {
		t.Error("说明没读进来")
	}
	if len(set.Rules) != 2 {
		t.Fatalf("规则条数 = %d, 期望 2", len(set.Rules))
	}

	r := set.Rules[0]
	if r.ID != "R5-idle" {
		t.Errorf("rule_id = %q, 期望 R5-idle", r.ID)
	}
	if r.For != "7d" || r.ForDuration != 7*24*time.Hour {
		t.Errorf("for = %q / %v, 期望 7d / 168h0m0s", r.For, r.ForDuration)
	}
	if r.Baseline != "self_prev_window" {
		t.Errorf("baseline = %q, 期望 self_prev_window", r.Baseline)
	}
	if r.BaselineDisplay != "自身同期" {
		t.Errorf("基线中文名 = %q, 期望 自身同期", r.BaselineDisplay)
	}
	if r.Threshold != 0.3 {
		t.Errorf("threshold = %v, 期望 0.3", r.Threshold)
	}
	if len(r.Exclusions) != 4 {
		t.Errorf("排除态 = %d 项, 期望 4 项", len(r.Exclusions))
	}
	if r.Labels["severity"] != "warning" || r.Labels["category"] != "闲置嫌疑" {
		t.Errorf("标签 = %v, 期望 severity=warning 且 category=闲置嫌疑", r.Labels)
	}
	if r.AST == nil {
		t.Error("表达式没解析成语法树")
	}
	if r.Expr == "" {
		t.Error("表达式原文没留下来")
	}

	// rule_id 稳定：按 id 取规则能取到。
	got, ok := set.Rule("R5-idle-strict")
	if !ok {
		t.Fatal("按 rule_id 取规则失败")
	}
	if got.Threshold != 0.25 || got.Baseline != "self_prev_window" {
		t.Errorf("第二条规则取错了: %+v", got)
	}
	if _, ok := set.Rule("R5-idle-不存在"); ok {
		t.Error("不存在的 rule_id 不该取到规则")
	}
}

// TestLoadDoesNotEvaluate 加载阶段不执行任何规则。
//
// 这条是「加载 ≠ 求值」的看门狗：加载完的规则集里不该出现任何判定结果
// 字段，也就不可能在加载阶段悄悄出结论。
func TestLoadDoesNotEvaluate(t *testing.T) {
	set := loadValid(t)

	for _, typ := range []reflect.Type{reflect.TypeOf(Set{}), reflect.TypeOf(Rule{})} {
		for i := 0; i < typ.NumField(); i++ {
			name := strings.ToLower(typ.Field(i).Name)
			for _, banned := range []string{"verdict", "alert", "firing", "result", "hit"} {
				if strings.Contains(name, banned) {
					t.Errorf("%s 里有判定类字段 %q：加载阶段不许出结论",
						typ.Name(), typ.Field(i).Name)
				}
			}
		}
	}
	// 规则集是只读的：标签表交出去的是副本，改副本不改原对象。
	r := set.Rules[0]
	labels := r.LabelsCopy()
	labels["severity"] = "改过了"
	if set.Rules[0].Labels["severity"] != "warning" {
		t.Error("标签表没做隔离：改副本把原对象也改了")
	}
}

// TestLoadMultipleRulesAndSets 一个规则集内多条规则；一个目录下多个规则集。
func TestLoadMultipleRulesAndSets(t *testing.T) {
	dir := t.TempDir()

	// 两个规则集各一个文件；文件名即规则集 id。
	first := strings.Replace(validRuleSet, `rule_set_id: "idle-utilization"`, `rule_set_id: "idle-utilization"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "idle-utilization.yaml"), []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	second := strings.Replace(validPeerRuleSet,
		`rule_set_id: "idle-utilization-peer"`, `rule_set_id: "idle-utilization-peer"`, 1)
	second = strings.Replace(second, `version: "2026-01-15"`, `version: "2026-02-01"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "idle-utilization-peer.yaml"), []byte(second), 0o644); err != nil {
		t.Fatal(err)
	}
	// 非 YAML 文件不参与加载。
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# 说明"), 0o644); err != nil {
		t.Fatal(err)
	}

	sets, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("加载目录失败: %v", err)
	}
	if len(sets) != 2 {
		t.Fatalf("加载到 %d 个规则集, 期望 2 个", len(sets))
	}
	// 按文件名排序加载：版本回放要能靠顺序找版本。
	// "idle-utilization-peer.yaml" 排在 "idle-utilization.yaml" 前面（'-' < '.'）。
	if sets[0].ID != "idle-utilization-peer" || sets[1].ID != "idle-utilization" {
		t.Errorf("规则集顺序 = %s / %s, 期望按文件名排序", sets[0].ID, sets[1].ID)
	}
	// 每个规则集各一种基线：自身同期那套 2 条，同类设备同期那套 1 条。
	wantRules := map[string]int{"idle-utilization": 2, "idle-utilization-peer": 1}
	for _, s := range sets {
		if len(s.Rules) != wantRules[s.ID] {
			t.Errorf("规则集 %s 有 %d 条规则, 期望 %d 条", s.ID, len(s.Rules), wantRules[s.ID])
		}
	}
}

// TestMissingField 六类字段各缺一条，都报「缺必填字段」。
func TestMissingField(t *testing.T) {
	cases := []struct {
		name  string
		drop  string
		field string
	}{
		{"缺 expr", `    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"` + "\n", "rules[0].expr"},
		{"缺 for", `    for: "7d"` + "\n", "rules[0].for"},
		{"缺 baseline", `    baseline: "self_prev_window"` + "\n", "rules[0].baseline"},
		{"缺 threshold", `    threshold: 0.3` + "\n", "rules[0].threshold"},
		{"缺 exclusions", "    exclusions:\n      - \"调拨在途\"\n      - \"返修停机\"\n      - \"季节性停用\"\n      - \"观察期未满\"\n", "rules[0].exclusions"},
		{"缺 labels", "    labels:\n      severity: \"warning\"\n      category: \"闲置嫌疑\"\n", "rules[0].labels"},
		{"缺 rule_set_id", `rule_set_id: "idle-utilization"` + "\n", "rule_set_id"},
		{"缺 version", `version: "2026-01-15"` + "\n", "version"},
		{"缺 effective_at", `effective_at: "2026-01-15T00:00:00Z"` + "\n", "effective_at"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			yaml := strings.Replace(validRuleSet, c.drop, "", 1)
			if yaml == validRuleSet {
				t.Fatalf("测试样例没改到东西")
			}
			_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatal("缺字段却加载成功了")
			}
			if got := CodeOf(err); got != string(CodeFieldMissing) {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldMissing, err)
			}
			if !strings.Contains(err.Error(), c.field) {
				t.Errorf("错误信息里没有字段路径 %q: %v", c.field, err)
			}
		})
	}
}

// TestMissingRuleID 少写 rule_id 报「缺必填字段」。
//
// rule_id 写在列表项的第一行（`- rule_id: ...`），删掉整行会让 YAML
// 结构也坏掉，所以这一条单独用一份最小规则集。
func TestMissingRuleID(t *testing.T) {
	yaml := `rule_set_id: "idle-utilization"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
rules:
  - expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions: []
    labels: {}
`
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("缺 rule_id 却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFieldMissing) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldMissing, err)
	}
	if !strings.Contains(err.Error(), "rules[0].rule_id") {
		t.Errorf("错误信息里没有字段路径: %v", err)
	}
}

// TestFieldWithEmptyValueIsMissing 「键在、值空」按缺字段处理。
//
// YAML 里 `threshold:` 后面什么都不写，值是空 —— 它不是「阈值 = 0」，
// 而是「阈值没填」。当成 0 会让规则永远不命中，静默失效。
func TestFieldWithEmptyValueIsMissing(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `    threshold: 0.3`, "    threshold:", 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("空值阈值却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFieldMissing) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldMissing, err)
	}
	if !strings.Contains(err.Error(), "rules[0].threshold") {
		t.Errorf("错误信息里没有字段路径: %v", err)
	}
}

// TestWrongType 六类字段各一条类型错，都报「字段类型不对」。
func TestWrongType(t *testing.T) {
	cases := []struct {
		name  string
		old   string
		new   string
		field string
	}{
		{"expr 写成列表", `    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"`,
			"    expr:\n      - avg_over_time", "rules[0].expr"},
		{"for 写成数字", `    for: "7d"`, "    for: 7", "rules[0].for"},
		{"baseline 写成列表", `    baseline: "self_prev_window"`,
			"    baseline:\n      - self_prev_window", "rules[0].baseline"},
		{"threshold 写成文本", `    threshold: 0.3`, `    threshold: "0.3"`, "rules[0].threshold"},
		{"exclusions 写成文本", "    exclusions:\n      - \"调拨在途\"\n      - \"返修停机\"\n      - \"季节性停用\"\n      - \"观察期未满\"",
			"    exclusions: \"调拨在途\"", "rules[0].exclusions"},
		{"labels 写成列表", "    labels:\n      severity: \"warning\"\n      category: \"闲置嫌疑\"",
			"    labels:\n      - severity=warning", "rules[0].labels"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			yaml := strings.Replace(validRuleSet, c.old, c.new, 1)
			if yaml == validRuleSet {
				t.Fatalf("测试样例没改到东西")
			}
			_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatal("类型错却加载成功了")
			}
			if got := CodeOf(err); got != string(CodeFieldTypeInvalid) {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldTypeInvalid, err)
			}
			if c.field != "" && !strings.Contains(err.Error(), c.field) {
				t.Errorf("错误信息里没有字段路径 %q: %v", c.field, err)
			}
		})
	}
}

// TestUnknownField 出现不认识的字段时报错，并点名那个字段。
func TestUnknownField(t *testing.T) {
	cases := []struct {
		name  string
		yaml  string
		field string
	}{
		{"顶层多一个字段", strings.Replace(validRuleSet,
			`description: "近 N 天日均使用量低于同期基线一定比例，且连续若干天成立，判为闲置嫌疑"`,
			`description: "样例"`+"\n"+`owner: "设备科"`, 1), "owner"},
		{"规则层多一个字段", strings.Replace(validRuleSet,
			`    threshold: 0.3`, "    threshold: 0.3\n    window_days: 30", 1), "window_days"},
		{"阈值拼错", strings.Replace(validRuleSet, `    threshold: 0.3`, "    threshhold: 0.3", 1), "threshhold"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadBytes([]byte(c.yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatal("有未知字段却加载成功了")
			}
			if got := CodeOf(err); got != string(CodeFieldUnknown) {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldUnknown, err)
			}
			if !strings.Contains(err.Error(), c.field) {
				t.Errorf("错误信息里没有点名 %q: %v", c.field, err)
			}
		})
	}
}

// TestThresholdOutOfRange 阈值不在 (0, 1] 区间时报专门的码。
func TestThresholdOutOfRange(t *testing.T) {
	for _, v := range []string{"0", "-0.3", "1.5", "2"} {
		t.Run(v, func(t *testing.T) {
			yaml := strings.Replace(validRuleSet, `    threshold: 0.3`, "    threshold: "+v, 1)
			_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatalf("阈值 %s 却加载成功了", v)
			}
			if got := CodeOf(err); got != string(CodeThresholdOutOfRange) {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeThresholdOutOfRange, err)
			}
			if !strings.Contains(err.Error(), "rules[0].threshold") {
				t.Errorf("错误信息里没有字段路径: %v", err)
			}
		})
	}
	// 边界：1 合法（低于基线即算闲置），0.0001 合法。
	for _, v := range []string{"1", "0.0001"} {
		yaml := strings.Replace(validRuleSet, `    threshold: 0.3`, "    threshold: "+v, 1)
		if _, err := LoadBytes([]byte(yaml), "idle-utilization.yaml"); err != nil {
			t.Errorf("阈值 %s 应合法: %v", v, err)
		}
	}
}

// TestBaselineUnknown 基线算法名未登记时报专门的码，并把在册的名字列出来。
func TestBaselineUnknown(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `    baseline: "self_prev_window"`, `    baseline: "last_year"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("基线算法名未登记却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeBaselineUnknown) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeBaselineUnknown, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "self_prev_window") {
		t.Errorf("错误信息里没列出登记在册的基线算法: %v", err)
	}
	if !strings.Contains(msg, "rules[0].baseline") {
		t.Errorf("错误信息里没有字段路径: %v", err)
	}
}

// TestExclusionUnknown 排除态未登记时报专门的码。
func TestExclusionUnknown(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `      - "观察期未满"`, `      - "报废待处理"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("排除态未登记却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeExclusionUnknown) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeExclusionUnknown, err)
	}
	if !strings.Contains(err.Error(), "调拨在途") {
		t.Errorf("错误信息里没列出登记在册的排除态: %v", err)
	}
}

// TestForInvalid 持续时长写坏了时报专门的码。
func TestForInvalid(t *testing.T) {
	cases := []string{`"7"`, `"7天"`, `"7dd"`, `"d7"`, `"-7d"`, `"400d"`}
	for _, v := range cases {
		t.Run(v, func(t *testing.T) {
			yaml := strings.Replace(validRuleSet, `    for: "7d"`, "    for: "+v, 1)
			_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatalf("for = %s 却加载成功了", v)
			}
			if got := CodeOf(err); got != string(CodeForInvalid) {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeForInvalid, err)
			}
		})
	}
	// 空串按「时长写坏了」报：键在但没法用，与「键整个没有」分开。
	yaml := strings.Replace(validRuleSet, `    for: "7d"`, `    for: ""`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("for 为空却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeForInvalid) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeForInvalid, err)
	}
	// 0d 合法：命中即刻成立（与源产品 for:0 的语义一致）。
	yaml = strings.Replace(validRuleSet, `    for: "7d"`, `    for: "0d"`, 1)
	set, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err != nil {
		t.Fatalf("for = 0d 应合法: %v", err)
	}
	if set.Rules[0].ForDuration != 0 {
		t.Errorf("for = 0d 解析成 %v, 期望 0", set.Rules[0].ForDuration)
	}
	// 1w 与 72h 等价。
	yaml = strings.Replace(validRuleSet, `    for: "7d"`, `    for: "1w"`, 1)
	set, err = LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err != nil {
		t.Fatalf("for = 1w 应合法: %v", err)
	}
	if set.Rules[0].ForDuration != 7*24*time.Hour {
		t.Errorf("for = 1w 解析成 %v, 期望 168h", set.Rules[0].ForDuration)
	}
}

// TestExprParseError 表达式写坏了时保留词法 / 语法各自的错误码，并指到字段。
func TestExprParseError(t *testing.T) {
	cases := []struct {
		name string
		expr string
		code string
	}{
		{"词法错：字符串没闭合", `usage_count{dept_code="放射科`, "RULE_LEX_ERROR"},
		{"语法错：括号没闭合", `avg_over_time(usage_count[30d] < baseline_self(usage_count[90d])`, "RULE_SYNTAX_ERROR"},
		{"语法错：常量比常量", `1 < 2`, "RULE_SYNTAX_ERROR"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			old := `    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"`
			yaml := strings.Replace(validRuleSet, old, "    expr: "+c.expr, 1)
			_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
			if err == nil {
				t.Fatal("表达式写坏了却加载成功了")
			}
			if got := CodeOf(err); got != c.code {
				t.Errorf("错误码 = %q, 期望 %q（%v）", got, c.code, err)
			}
			if !strings.Contains(err.Error(), "rules[0].expr") {
				t.Errorf("错误信息里没有字段路径: %v", err)
			}
		})
	}
}

// TestInvalidYAML 文件不是合法 YAML 时报专门的码。
func TestInvalidYAML(t *testing.T) {
	_, err := LoadBytes([]byte("rule_set_id: \"x\"\n  bad indent: [\n"), "broken.yaml")
	if err == nil {
		t.Fatal("非法 YAML 却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeInvalidYAML) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeInvalidYAML, err)
	}
}

// TestEmptyFile 空文件报错，不当成「空规则集」。
func TestEmptyFile(t *testing.T) {
	_, err := LoadBytes([]byte(""), "empty.yaml")
	if err == nil {
		t.Fatal("空文件却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeInvalidYAML) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeInvalidYAML, err)
	}
}

// TestFileNotFound 文件不存在时报专门的码。
func TestFileNotFound(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "没这个.yaml"))
	if err == nil {
		t.Fatal("文件不存在却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFileNotFound) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFileNotFound, err)
	}
}

// TestRuleSetIDMismatch 规则集 id 与文件名对不上时报专门的码。
func TestRuleSetIDMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "idle-v2.yaml")
	if err := os.WriteFile(path, []byte(validRuleSet), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("id 与文件名对不上却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeIDMismatch) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeIDMismatch, err)
	}
}

// TestDuplicateRuleID 同一个规则集里规则 id 重复时报专门的码。
func TestDuplicateRuleID(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `  - rule_id: "R5-idle-strict"`, `  - rule_id: "R5-idle"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("规则 id 重复却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeIDDuplicate) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeIDDuplicate, err)
	}
}

// TestVersionAndEffectiveAtInvalid 版本号与生效时间写坏了各给一个码。
func TestVersionAndEffectiveAtInvalid(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `version: "2026-01-15"`, `version: ""`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("空版本号却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeVersionInvalid) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeVersionInvalid, err)
	}

	yaml = strings.Replace(validRuleSet, `effective_at: "2026-01-15T00:00:00Z"`, `effective_at: "2026-01-15"`, 1)
	_, err = LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("非 RFC3339 的生效时间却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeEffectiveAtInvalid) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeEffectiveAtInvalid, err)
	}
}

// TestInvalidID 规则 id 与规则集 id 写坏了时报专门的码。
func TestInvalidID(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `rule_set_id: "idle-utilization"`, `rule_set_id: "闲置 判定"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("非法规则集 id 却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeIDInvalid) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeIDInvalid, err)
	}
}

// TestLabelsValidation 标签名与取值都要合法。
func TestLabelsValidation(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `      severity: "warning"`, `      Severity: "warning"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("大写标签名却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFieldTypeInvalid) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldTypeInvalid, err)
	}

	yaml = strings.Replace(validRuleSet, `      severity: "warning"`, `      severity: ""`, 1)
	_, err = LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("空标签取值却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFieldMissing) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeFieldMissing, err)
	}
}

// TestValidateRejectsMutatedSet 已加载的规则集被改坏后，Validate 要能查出来。
func TestValidateRejectsMutatedSet(t *testing.T) {
	set := loadValid(t)
	if err := set.Validate(); err != nil {
		t.Fatalf("刚加载的规则集不该校验失败: %v", err)
	}

	set.Rules[0].Threshold = 5
	err := set.Validate()
	if err == nil {
		t.Fatal("阈值改成 5 却校验通过了")
	}
	if got := CodeOf(err); got != string(CodeThresholdOutOfRange) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeThresholdOutOfRange, err)
	}

	set.Rules[0].Threshold = 0.3
	set.Rules[1].Baseline = "没登记的算法"
	err = set.Validate()
	if err == nil {
		t.Fatal("基线名改成未登记的却校验通过了")
	}
	if got := CodeOf(err); got != string(CodeBaselineUnknown) {
		t.Errorf("错误码 = %q, 期望 %q（%v）", got, CodeBaselineUnknown, err)
	}
}

// TestRegistries 登记表内容与实体层一致。
func TestRegistries(t *testing.T) {
	algs := BaselineAlgorithms()
	if len(algs) != 3 {
		t.Fatalf("基线算法 %d 个, 期望 3 个", len(algs))
	}
	for _, a := range algs {
		if a.Func == "" || a.DisplayName == "" || a.Description == "" {
			t.Errorf("基线算法 %q 登记不全: %+v", a.Name, a)
		}
		if _, ok := LookupBaseline(a.Name); !ok {
			t.Errorf("查不到登记在册的基线算法 %q", a.Name)
		}
	}
	if _, ok := LookupBaseline("没登记的"); ok {
		t.Error("查到了没登记的基线算法")
	}

	reasons := ExclusionReasons()
	want := []string{"调拨在途", "返修停机", "季节性停用", "观察期未满"}
	if len(reasons) != len(want) {
		t.Fatalf("排除态 %d 个, 期望 %d 个", len(reasons), len(want))
	}
	for i, r := range want {
		if reasons[i] != r {
			t.Errorf("排除态[%d] = %q, 期望 %q", i, reasons[i], r)
		}
	}
}

// TestErrorMessageIsActionable 错误信息要能照着改：字段路径 + 怎么改。
func TestErrorMessageIsActionable(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `    baseline: "self_prev_window"`, `    baseline: "last_year"`, 1)
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("应当报错")
	}
	msg := err.Error()
	for _, want := range []string{"RULE_SET_BASELINE_UNKNOWN", "rules[0].baseline", "self_prev_window"} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误信息里缺 %q: %v", want, err)
		}
	}
}
