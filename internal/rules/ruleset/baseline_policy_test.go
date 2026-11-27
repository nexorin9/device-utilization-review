package ruleset

// 基线口径的三条纪律在规则集层的守卫：
//
//  1. **显式**：规则与规则集都必须写明用哪种基线、引用哪一版口径。
//     缺省不启用 —— 没有选定就没有参照系，闲置规则不跑。
//  2. **一次一种**：一个规则集里只允许一种基线算法。两种混在一张清单上，
//     设备科没法逐行复核「这一行跟谁比」。
//  3. **版本化**：规则集引用的口径版本必须在口径档案里登记过，且那一版的
//     算法与规则里写的基线对得上。

import (
	"strings"
	"testing"
)

// validPeerRuleSet 一份合法的同类设备同期规则集（另一个规则集）。
const validPeerRuleSet = `# 医学装备科 · 设备闲置嫌疑判定口径（同型号同科室设备池）
rule_set_id: "idle-utilization-peer"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-peer-2026-01-15"
description: "近 N 天日均使用量低于同型号同科室设备池同期水平一定比例，判为闲置嫌疑"
rules:
  - rule_id: "R5-idle-peer"
    expr: "avg_over_time(usage_count[30d]) < baseline_peer(usage_count[90d]) * 0.25"
    for: "14d"
    baseline: "peer_window"
    threshold: 0.25
    exclusions:
      - "调拨在途"
      - "返修停机"
    labels:
      severity: "info"
      category: "同类设备参照"
`

// validRollingRuleSet 一份合法的滚动中位数规则集（第三个规则集）。
const validRollingRuleSet = `# 医学装备科 · 设备闲置嫌疑判定口径（滚动中位数）
rule_set_id: "idle-utilization-rolling"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-rolling-2026-01-15"
description: "近 N 天日均使用量低于本机历史滚动窗口中位数一定比例，判为闲置嫌疑"
rules:
  - rule_id: "R5-idle-rolling"
    expr: "avg_over_time(usage_count[30d]) < baseline_median(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "rolling_median"
    threshold: 0.3
    exclusions:
      - "调拨在途"
      - "返修停机"
    labels:
      severity: "warning"
      category: "闲置嫌疑（滚动中位数口径）"
`

// stubResolver 假的口径版本解析器（测试用）。
type stubResolver map[string]string

// BaselineAlgorithmOf 实现 BaselineVersionResolver。
func (s stubResolver) BaselineAlgorithmOf(version string) (string, bool) {
	alg, ok := s[version]
	return alg, ok
}

// TestMixedBaselineAlgorithmsRejected 一个规则集里两种基线 → 加载被拒。
//
// 这是「一次只让一种口径生效」在规则集层的落点：同一张清单上「跟谁比」
// 逐行都不一样，设备科没法逐行复核，只能拆成两个规则集分别出清单。
func TestMixedBaselineAlgorithmsRejected(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `    baseline: "self_prev_window"`+"\n"+
		`    threshold: 0.25`, `    baseline: "peer_window"`+"\n"+
		`    threshold: 0.25`, 1)
	if yaml == validRuleSet {
		t.Fatal("测试样例没改到东西")
	}
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("两种基线混在一个规则集里却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeBaselineConflict) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeBaselineConflict, err)
	}
	// 错误信息要点名两种算法与各自的规则：改法要说清楚。
	for _, want := range []string{"self_prev_window", "peer_window", "R5-idle", "R5-idle-strict"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息里没有 %q: %v", want, err)
		}
	}
}

// TestMixedBaselineRejectedOnReload 已加载的规则集被改出第二种基线 → 校验不过。
func TestMixedBaselineRejectedOnReload(t *testing.T) {
	set := loadValid(t)
	set.Rules[1].Baseline = "peer_window"
	err := set.Validate()
	if err == nil {
		t.Fatal("规则集里出现第二种基线却校验通过了")
	}
	if got := CodeOf(err); got != string(CodeBaselineConflict) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeBaselineConflict, err)
	}
}

// TestRuleSetMustReferenceBaselineVersion 规则集必须引用一版口径。
//
// 只写算法名不够：哪天窗口从 30 天改成 60 天，规则集还是原来那条，
// 历史结论就再也解释不清。口径要落到具体版本上。
func TestRuleSetMustReferenceBaselineVersion(t *testing.T) {
	yaml := strings.Replace(validRuleSet,
		`baseline_version: "bv-self-2026-01-15"`+"\n", "", 1)
	if yaml == validRuleSet {
		t.Fatal("测试样例没改到东西")
	}
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("没引用基线口径版本却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeBaselineVersionInvalid) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeBaselineVersionInvalid, err)
	}
	if !strings.Contains(err.Error(), "baseline_version") {
		t.Errorf("错误信息里没有字段路径 baseline_version: %v", err)
	}
}

// TestRuleWithoutBaselineRejected 规则不写基线 → 缺字段（缺省不启用）。
//
// 「缺省不启用」在规则集层的落点：规则必须显式写用哪种基线，不写就加载不过。
// 程序不替科室挑一种算法默默跑起来。
func TestRuleWithoutBaselineRejected(t *testing.T) {
	yaml := strings.Replace(validRuleSet, `    baseline: "self_prev_window"`+"\n", "", 1)
	if yaml == validRuleSet {
		t.Fatal("测试样例没改到东西")
	}
	_, err := LoadBytes([]byte(yaml), "idle-utilization.yaml")
	if err == nil {
		t.Fatal("规则没写基线却加载成功了")
	}
	if got := CodeOf(err); got != string(CodeFieldMissing) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeFieldMissing, err)
	}
	if !strings.Contains(err.Error(), "rules[0].baseline") {
		t.Errorf("错误信息里没有字段路径 rules[0].baseline: %v", err)
	}
}

// TestCheckBaselineVersionUnknown 引用的口径版本没登记过 → 判错。
func TestCheckBaselineVersionUnknown(t *testing.T) {
	set := loadValid(t)
	err := CheckBaselineVersion(set, stubResolver{})
	if err == nil {
		t.Fatal("引用的口径版本没登记过却核对通过了")
	}
	if got := CodeOf(err); got != string(CodeBaselineVersionUnknown) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeBaselineVersionUnknown, err)
	}
	if !strings.Contains(err.Error(), "bv-self-2026-01-15") {
		t.Errorf("错误信息里没有点名那个版本号: %v", err)
	}
}

// TestCheckBaselineVersionAlgorithmMismatch 引用版本的算法与规则写的对不上 → 判错。
//
// 这条最容易出事：规则集写着「用滚动中位数」，引用的却是上一版「自身同期」
// 的版本号 —— 规则集照样能加载，跑出来的结论却不是声明的那种参照系。
func TestCheckBaselineVersionAlgorithmMismatch(t *testing.T) {
	set := loadValid(t)
	err := CheckBaselineVersion(set, stubResolver{"bv-self-2026-01-15": "rolling_median"})
	if err == nil {
		t.Fatal("口径版本与规则写的基线对不上却核对通过了")
	}
	if got := CodeOf(err); got != string(CodeBaselineConflict) {
		t.Fatalf("错误码 = %q，期望 %q（%v）", got, CodeBaselineConflict, err)
	}
	for _, want := range []string{"rolling_median", "self_prev_window", "R5-idle"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息里没有 %q: %v", want, err)
		}
	}
}

// TestCheckBaselineVersionAccepted 版本登记过且算法对得上 → 核对通过。
func TestCheckBaselineVersionAccepted(t *testing.T) {
	set := loadValid(t)
	resolver := stubResolver{"bv-self-2026-01-15": "self_prev_window"}
	if err := CheckBaselineVersion(set, resolver); err != nil {
		t.Fatalf("登记过的口径版本却核对不过: %v", err)
	}
}

// TestThreeBaselinesLoadIndependently 三种基线各写各的规则集，都能加载。
//
// 「一次一种」不是「只许一种」：三种基线都能用，只是不能混在一个规则集里。
func TestThreeBaselinesLoadIndependently(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		alg  string
	}{
		{"自身同期", validRuleSet, "self_prev_window"},
		{"同类设备同期", validPeerRuleSet, "peer_window"},
		{"滚动中位数", validRollingRuleSet, "rolling_median"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			set, err := LoadBytes([]byte(c.yaml), c.name+".yaml")
			if err != nil {
				t.Fatalf("加载失败: %v", err)
			}
			if len(set.Rules) == 0 {
				t.Fatal("规则条数为 0")
			}
			for _, r := range set.Rules {
				if r.Baseline != c.alg {
					t.Errorf("规则 %s 的基线 = %q，期望 %q", r.ID, r.Baseline, c.alg)
				}
				if r.BaselineDisplay == "" {
					t.Errorf("规则 %s 没取到基线中文名", r.ID)
				}
			}
		})
	}
}
