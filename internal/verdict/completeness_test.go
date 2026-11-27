package verdict

// 完备度判定（R7）的用例。
//
// 这一组测试守的是产品里最该克制的一条：**数据不全时不出闲置结论**。
//
// 每条用例都按「设备科认下的金标准口径」写（tests/gold/cases.jsonl 的
// G071–G076 与 tests/gold/rules/r7_insufficient_data.yaml）：主因标签、
// 数字口径、措辞都对得上 —— 金标准对拍（id 38）要靠这份一致。

import (
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// completenessPolicy 造一份测试口径：14 天窗口、最低覆盖 12 天、坏行上限 25%。
func completenessPolicy() CompletenessPolicy {
	p := DefaultCompletenessPolicy()
	p.Version = "cp-test-2026-01-20"
	p.MinCoverageDays = 12
	p.MinBaselineDays = 0
	p.MaxGapDays = 0
	p.DirtyRatioThreshold = 0.25
	p.RequireAdjudicated = true
	return p
}

// completeWindow 造一个 14 天窗口：近期 2025-05-19~2025-06-01，基线 05-05~05-18。
func completeWindow() Window {
	return Window{
		Start: "2025-05-19", End: "2025-06-01", Days: 14,
		BaselineStart: "2025-05-05", BaselineEnd: "2025-05-18",
	}
}

// fullRecent 造满 14 天有流水的近期窗口（每天一行，值 0）。
func fullRecent() []ingest.FactRow {
	return days("VN-7241", "2025-05-19", "2025-06-01", 0, 1)
}

// fullBaseline 造满 14 天有流水的基线窗口（每天一行，值 10）。
func fullBaseline() []ingest.FactRow {
	return days("VN-7241", "2025-05-05", "2025-05-18", 10, 100)
}

// TestCompletenessCompleteData 数据齐全 → 完备，可以下结论。
func TestCompletenessCompleteData(t *testing.T) {
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Policy:   completenessPolicy(),
	})
	if !c.Complete {
		t.Fatalf("数据齐全却判不完备：%s", c.ReasonText())
	}
	if len(c.Reasons) != 0 {
		t.Errorf("完备时不该有原因，实际 %d 条", len(c.Reasons))
	}
	if c.CoveredDays != 14 || c.BaselineDays != 14 {
		t.Errorf("覆盖天数 = %d/%d，期望 14/14", c.CoveredDays, c.BaselineDays)
	}
	if c.PolicyVersion != "cp-test-2026-01-20" {
		t.Errorf("口径版本 = %q，期望 cp-test-2026-01-20", c.PolicyVersion)
	}
}

// TestCompletenessCollectionGap 采集缺口：近 14 天仅 5 天有流水 → 不完备。
//
// 对齐金标准用例 G071：expected_reason = "采集缺口：近 14 天仅 5 天有流水，低于最低覆盖 12 天"。
func TestCompletenessCollectionGap(t *testing.T) {
	recent := days("VN-7241", "2025-05-19", "2025-05-23", 0, 1)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   recent,
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Policy:   completenessPolicy(),
	})
	if c.Complete {
		t.Fatal("覆盖不够却判完备")
	}
	r, ok := c.Primary()
	if !ok {
		t.Fatal("没有主因")
	}
	if r.Code != ReasonCollectionGap {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonCollectionGap)
	}
	if r.Category != CategoryGap {
		t.Errorf("归口 = %q，期望 %q", r.Category, CategoryGap)
	}
	want := "采集缺口：近 14 天仅 5 天有流水，低于最低覆盖 12 天"
	if got := c.ReasonText(); got != want {
		t.Errorf("原因 = %q，期望 %q", got, want)
	}
}

// TestCompletenessNoRecentData 近期一条流水都没有 → 采集缺口。
//
// 对齐金标准用例 G073：expected_reason = "采集缺口：近 14 天无流水"。
func TestCompletenessNoRecentData(t *testing.T) {
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   nil,
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Policy:   completenessPolicy(),
	})
	if c.Complete {
		t.Fatal("近期无流水却判完备")
	}
	r, _ := c.Primary()
	if r.Code != ReasonCollectionGap {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonCollectionGap)
	}
	want := "采集缺口：近 14 天无流水"
	if got := c.ReasonText(); got != want {
		t.Errorf("原因 = %q，期望 %q", got, want)
	}
}

// TestCompletenessDirtyRatio 脏行超阈：覆盖够但坏行占比高 → 仍判不完备。
//
// 对齐金标准用例 G072：expected_reason =
// "脏行超阈：脏行占比 29.17%（7/24）超过阈值 25.00%"。
func TestCompletenessDirtyRatio(t *testing.T) {
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Sources: []SourceQuality{{
			Source: "vendor_usage.csv", TotalRows: 24, DirtyRows: 7,
		}},
		Policy: completenessPolicy(),
	})
	if c.Complete {
		t.Fatal("坏行超阈却判完备")
	}
	r, _ := c.Primary()
	if r.Code != ReasonDirtyRatio {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonDirtyRatio)
	}
	if r.Category != CategoryDirty {
		t.Errorf("归口 = %q，期望 %q", r.Category, CategoryDirty)
	}
	want := "脏行超阈：坏行占比 29.17%（7/24）超过阈值 25.00%"
	if got := c.ReasonText(); got != want {
		t.Errorf("原因 = %q，期望 %q", got, want)
	}
}

// TestCompletenessDirtyRatioUnderThresholdNotTriggered 坏行没超阈 → 不触发，
// 但要记一笔观察（补采集与让厂商重导是两条路）。
//
// 对齐金标准用例 G076 的写法：主因仍是采集缺口，脏行在依据里注明未超阈。
func TestCompletenessDirtyRatioUnderThresholdNotTriggered(t *testing.T) {
	recent := days("VN-7241", "2025-05-19", "2025-05-22", 0, 1)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   recent,
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Sources: []SourceQuality{{
			Source: "vendor_usage.csv", TotalRows: 22, DirtyRows: 5,
		}},
		Policy: completenessPolicy(),
	})
	r, _ := c.Primary()
	if r.Code != ReasonCollectionGap {
		t.Errorf("主因码 = %q，期望 %q（覆盖不足优先于未超阈的坏行）", r.Code, ReasonCollectionGap)
	}
	got := c.ReasonText()
	if !strings.Contains(got, "本期另有 5 行坏行（22.73%，未超阈）") {
		t.Errorf("原因里应注明未超阈的坏行，实际 %q", got)
	}
}

// TestCompletenessEncodingError 编码异常：两种编码都解不出来的行 → 主因记编码异常。
//
// 对齐金标准用例 G074（设备科主管裁定的主因口径）：编码异常与脏行超阈
// 同时成立时，主因记编码异常，坏行占比在依据里一并注明。
func TestCompletenessEncodingError(t *testing.T) {
	recent := days("VN-7241", "2025-05-19", "2025-05-21", 0, 1)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   recent,
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Sources: []SourceQuality{{
			Source: "vendor_usage.csv", TotalRows: 24, DirtyRows: 8, UndecodableRows: 8,
		}},
		Policy: completenessPolicy(),
	})
	r, _ := c.Primary()
	if r.Code != ReasonEncodingError {
		t.Errorf("主因码 = %q，期望 %q（编码异常优先于采集缺口）", r.Code, ReasonEncodingError)
	}
	if r.Category != CategoryDirty {
		t.Errorf("归口 = %q，期望 %q", r.Category, CategoryDirty)
	}
	got := c.ReasonText()
	for _, want := range []string{"8 行未能解码", "占比 33.33%", "超过阈值 25.00%", "剩余覆盖 3/14 天"} {
		if !strings.Contains(got, want) {
			t.Errorf("原因里缺 %q，实际 %q", want, got)
		}
	}
}

// TestCompletenessAmbiguityPending 歧义未决 → 候选设备判数据不全。
//
// 那批流水在裁决前不并入任何设备，但它可能就是候选设备自己的 ——
// 判它闲置有可能把一台还在用的设备报成闲置。
func TestCompletenessAmbiguityPending(t *testing.T) {
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-2021-0188",
		Recent:   fullRecent(),
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Ambiguity: []AmbiguityHit{{
			VendorCode: "VN-7301",
			Candidates: []string{"ZC-2013-2201", "ZC-2014-2202"},
		}},
		Policy: completenessPolicy(),
	})
	if c.Complete {
		t.Fatal("歧义未决却判完备")
	}
	r, _ := c.Primary()
	if r.Code != ReasonAmbiguityPending {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonAmbiguityPending)
	}
	if r.Category != CategoryAmbiguity {
		t.Errorf("归口 = %q，期望 %q", r.Category, CategoryAmbiguity)
	}
	got := c.ReasonText()
	for _, want := range []string{"VN-7301", "2 条候选", "ZC-2013-2201 / ZC-2014-2202"} {
		if !strings.Contains(got, want) {
			t.Errorf("原因里缺 %q，实际 %q", want, got)
		}
	}
}

// TestCompletenessAmbiguityNotBlockingWhenDisabled 口径显式关闭歧义阻断时，
// 歧义不阻断判定（口径是设备科选的，产品不替他选）。
func TestCompletenessAmbiguityNotBlockingWhenDisabled(t *testing.T) {
	p := completenessPolicy()
	p.RequireAdjudicated = false
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Ambiguity: []AmbiguityHit{{
			VendorCode: "VN-7301", Candidates: []string{"ZC-1", "ZC-2"},
		}},
		Policy: p,
	})
	if !c.Complete {
		t.Fatalf("口径关了歧义阻断却仍判不完备：%s", c.ReasonText())
	}
}

// TestCompletenessNoBaseline 样本不足：基线窗口无流水 → 没有可比基线。
//
// 对齐金标准用例 G075：expected_reason =
// "基线无有效使用量：同期基线窗口无流水，基线 0.0000"。
func TestCompletenessNoBaseline(t *testing.T) {
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: nil,
		Window:   completeWindow(),
		Policy:   completenessPolicy(),
	})
	if c.Complete {
		t.Fatal("没有基线却判完备")
	}
	r, _ := c.Primary()
	if r.Code != ReasonNoBaseline {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonNoBaseline)
	}
	if r.Category != CategorySample {
		t.Errorf("归口 = %q，期望 %q", r.Category, CategorySample)
	}
	want := "基线无有效使用量：同期基线窗口无流水，基线 0.0000"
	if got := c.ReasonText(); got != want {
		t.Errorf("原因 = %q，期望 %q", got, want)
	}
}

// TestCompletenessBaselineSumZero 基线有流水但合计为 0 → 同样没有可比基线。
func TestCompletenessBaselineSumZero(t *testing.T) {
	baseline := days("VN-7241", "2025-05-05", "2025-05-18", 0, 100)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: baseline,
		Window:   completeWindow(),
		Policy:   completenessPolicy(),
	})
	r, _ := c.Primary()
	if r.Code != ReasonNoBaseline {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonNoBaseline)
	}
	if !strings.Contains(c.ReasonText(), "有流水但合计为 0") {
		t.Errorf("原因应说明基线合计为 0，实际 %q", c.ReasonText())
	}
}

// TestCompletenessMinBaselineDays 基线有效天数不足 → 样本不足。
func TestCompletenessMinBaselineDays(t *testing.T) {
	p := completenessPolicy()
	p.MinBaselineDays = 10
	baseline := days("VN-7241", "2025-05-05", "2025-05-10", 10, 100)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   fullRecent(),
		Baseline: baseline,
		Window:   completeWindow(),
		Policy:   p,
	})
	r, _ := c.Primary()
	if r.Code != ReasonNoBaseline {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonNoBaseline)
	}
	if !strings.Contains(c.ReasonText(), "低于最低 10 天") {
		t.Errorf("原因应说明基线天数不足，实际 %q", c.ReasonText())
	}
}

// TestCompletenessMaxGapDays 连续采集缺口超过上限 → 采集缺口。
func TestCompletenessMaxGapDays(t *testing.T) {
	p := completenessPolicy()
	p.MinCoverageDays = 0 // 只看缺口
	p.MaxGapDays = 3
	// 14 天里只有前 5 天与最后 2 天有流水，中间断了 7 天。
	recent := append(days("VN-7241", "2025-05-19", "2025-05-23", 0, 1),
		days("VN-7241", "2025-05-31", "2025-06-01", 0, 50)...)
	c := AssessCompleteness(CompletenessInput{
		AssetNo:  "ZC-1",
		Recent:   recent,
		Baseline: fullBaseline(),
		Window:   completeWindow(),
		Policy:   p,
	})
	if c.Complete {
		t.Fatal("断了 7 天却判完备")
	}
	r, _ := c.Primary()
	if r.Code != ReasonCollectionGap {
		t.Errorf("原因码 = %q，期望 %q", r.Code, ReasonCollectionGap)
	}
	if !strings.Contains(c.ReasonText(), "最长连续缺口 7 天") {
		t.Errorf("原因应说明连续缺口天数，实际 %q", c.ReasonText())
	}
}

// TestDetectGapsPerSource 缺口按来源比对时间连续性。
func TestDetectGapsPerSource(t *testing.T) {
	a := days("VN-1", "2025-05-19", "2025-05-23", 0, 1)
	b := days("VN-1", "2025-05-28", "2025-06-01", 0, 100)
	for i := range b {
		b[i].Source = "vendor_b.csv"
	}
	gaps := DetectGaps(append(a, b...), completeWindow(), 1)
	var combined, fromA []Gap
	for _, g := range gaps {
		switch g.Source {
		case GapSourceCombined:
			combined = append(combined, g)
		case "vendor_usage.csv":
			fromA = append(fromA, g)
		}
	}
	if len(combined) != 1 || combined[0].Days != 4 {
		t.Fatalf("合计缺口应有一段 4 天，实际 %+v", combined)
	}
	if combined[0].Start != "2025-05-24" || combined[0].End != "2025-05-27" {
		t.Errorf("合计缺口的起止 = %s~%s，期望 2025-05-24~2025-05-27", combined[0].Start, combined[0].End)
	}
	if len(fromA) != 1 || fromA[0].Days != 9 {
		t.Fatalf("vendor_usage.csv 应有 9 天缺口（05-24~06-01），实际 %+v", fromA)
	}
}

// TestDetectGapsMinGapDays 缺口短于下限的不列（避免把每天的小抖动都当缺口）。
func TestDetectGapsMinGapDays(t *testing.T) {
	recent := days("VN-1", "2025-05-19", "2025-05-20", 0, 1)
	recent = append(recent, days("VN-1", "2025-05-23", "2025-06-01", 0, 50)...)
	gaps := DetectGaps(recent, completeWindow(), 3)
	for _, g := range gaps {
		if g.Source == GapSourceCombined && g.Days < 3 {
			t.Errorf("短于下限的缺口不该列出：%+v", g)
		}
	}
}

// TestCompletenessPolicyValidate 口径取值写坏时给一句能照着改的话。
func TestCompletenessPolicyValidate(t *testing.T) {
	cases := []struct {
		name string
		p    CompletenessPolicy
		want string
	}{
		{"版本为空", CompletenessPolicy{}, "版本号不能为空"},
		{"覆盖天数为负", CompletenessPolicy{Version: "v", MinCoverageDays: -1}, "不能是负数"},
		{"坏行上限为 0", CompletenessPolicy{Version: "v", DirtyRatioThreshold: 0}, "(0, 1]"},
		{"坏行上限大于 1", CompletenessPolicy{Version: "v", DirtyRatioThreshold: 1.5}, "(0, 1]"},
	}
	for _, c := range cases {
		err := c.p.Validate()
		if err == nil {
			t.Errorf("%s: 该报错却没报", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 错误信息里没有 %q，实际 %v", c.name, c.want, err)
		}
	}
}

// TestCompletenessPolicyEqual 口径是否相同（含版本号）。
func TestCompletenessPolicyEqual(t *testing.T) {
	a := completenessPolicy()
	b := completenessPolicy()
	if !a.Equal(b) {
		t.Error("两份一样的口径应判相同")
	}
	b.MinCoverageDays = 20
	if a.Equal(b) {
		t.Error("最低覆盖天数不同却判相同")
	}
	b = completenessPolicy()
	b.Version = "cp-test-2026-02-01"
	if a.Equal(b) {
		t.Error("版本号不同却判相同")
	}
}

// TestCompletenessPolicyDescribe 口径摘要写给人看。
func TestCompletenessPolicyDescribe(t *testing.T) {
	got := completenessPolicy().Describe()
	for _, want := range []string{"cp-test-2026-01-20", "最低覆盖 12 天", "坏行占比上限 25.00%", "歧义未决判数据不全"} {
		if !strings.Contains(got, want) {
			t.Errorf("口径摘要里缺 %q，实际 %q", want, got)
		}
	}
}

// TestEvaluateIncompleteDataProducesNoIdle 数据不全的设备不得判成闲置。
//
// 这一条是 R7 的核心承诺：宁可这一期不下结论，也不给一条错结论。
func TestEvaluateIncompleteDataProducesNoIdle(t *testing.T) {
	opts := baseOptions()
	opts.MinCoverageDays = 8
	opts.WindowDays = 10
	opts.EvalTime = time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)

	// ZC-1 数据齐全（近期 10 天全有流水，基线 10 天也有）→ 判闲置。
	full := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	// ZC-2 近期只采到 3 天（基线窗口是满的）→ 采集缺口。
	// 少了这几天，它近期日均看着很低 —— 正是最容易被误判成闲置的那种。
	thin := append(days("ZC-2", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-2", "2025-06-21", "2025-06-23", 1, 200)...)

	vs := Evaluate(append(full, thin...), opts)
	byAsset := map[string]Verdict{}
	for _, v := range vs {
		byAsset[v.AssetNo] = v
	}
	if v, ok := byAsset["ZC-1"]; !ok || v.Verdict != VerdictIdle {
		t.Fatalf("ZC-1 应判闲置，实际 %+v", v)
	}
	v, ok := byAsset["ZC-2"]
	if !ok {
		t.Fatal("ZC-2 没有判定")
	}
	if v.Verdict != VerdictInsufficientData {
		t.Fatalf("ZC-2 应判数据不全，实际 %s", v.Verdict)
	}
	if v.BasisRule != "R7" {
		t.Errorf("ZC-2 的依据规则 = %q，期望 R7", v.BasisRule)
	}
	if v.Completeness != CompletenessIncomplete {
		t.Errorf("ZC-2 的完备度 = %q，期望 %q", v.Completeness, CompletenessIncomplete)
	}
	if v.IncompleteCode != ReasonCollectionGap {
		t.Errorf("ZC-2 的不完备原因码 = %q，期望 %q", v.IncompleteCode, ReasonCollectionGap)
	}
	if v.IncompleteLabel != LabelCollectionGap {
		t.Errorf("ZC-2 的不完备标签 = %q，期望 %q", v.IncompleteLabel, LabelCollectionGap)
	}
	if v.IncompleteCategory != CategoryGap {
		t.Errorf("ZC-2 的不完备归口 = %q，期望 %q", v.IncompleteCategory, CategoryGap)
	}
	if v.CompletenessVersion == "" {
		t.Error("ZC-2 缺完备度口径版本")
	}
}

// TestEvaluateAmbiguityBlocksIdle 候选设备挂着未裁决的歧义 → 不出闲置结论。
func TestEvaluateAmbiguityBlocksIdle(t *testing.T) {
	opts := baseOptions()
	opts.MinCoverageDays = 8
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	opts.AmbiguityHits = map[string][]AmbiguityHit{
		"ZC-1": {{VendorCode: "VN-9001", Candidates: []string{"ZC-1", "ZC-2"}}},
	}
	vs := Evaluate(facts, opts)
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d，期望 1", len(vs))
	}
	v := vs[0]
	if v.Verdict != VerdictInsufficientData {
		t.Fatalf("歧义未决时不该判闲置，实际 %s", v.Verdict)
	}
	if v.IncompleteCode != ReasonAmbiguityPending {
		t.Errorf("原因码 = %q，期望 %q", v.IncompleteCode, ReasonAmbiguityPending)
	}
}

// TestDispatchableExcludesIncomplete 数据不全与歧义的条目不进派单流程。
//
// 「不产生工单」由代码保证，不靠调用方自觉。
func TestDispatchableExcludesIncomplete(t *testing.T) {
	opts := baseOptions()
	opts.MinCoverageDays = 8
	full := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	thin := append(days("ZC-2", "2025-06-11", "2025-06-13", 10, 1),
		days("ZC-2", "2025-06-21", "2025-06-30", 1, 200)...)
	vs := Evaluate(append(full, thin...), opts)

	dispatch := Dispatchable(vs)
	if len(dispatch) != 1 {
		t.Fatalf("可派单条目 = %d 条，期望 1 条", len(dispatch))
	}
	if dispatch[0].AssetNo != "ZC-1" {
		t.Errorf("可派单的是 %s，期望 ZC-1", dispatch[0].AssetNo)
	}
	// 数据不全的条目一个都不许进派单。
	for _, v := range vs {
		if v.Verdict == VerdictInsufficientData {
			for _, d := range dispatch {
				if d.AssetNo == v.AssetNo {
					t.Errorf("%s 判数据不全却进了派单清单", v.AssetNo)
				}
			}
		}
	}
}

// TestDispatchableIgnoresAmbiguousVerdict 歧义条目（ambiguous）也不进派单。
func TestDispatchableIgnoresAmbiguousVerdict(t *testing.T) {
	vs := []Verdict{
		{AssetNo: "ZC-1", Verdict: VerdictIdle, Completeness: CompletenessComplete},
		{AssetNo: "ZC-2", Verdict: VerdictAmbiguous, Completeness: CompletenessIncomplete},
		{AssetNo: "ZC-3", Verdict: VerdictNotIdle, Completeness: CompletenessComplete},
		{AssetNo: "ZC-4", Verdict: VerdictIdle, Completeness: CompletenessIncomplete},
	}
	d := Dispatchable(vs)
	if len(d) != 1 || d[0].AssetNo != "ZC-1" {
		t.Fatalf("可派单条目 = %+v，期望只有 ZC-1", d)
	}
}

// TestCompletenessColumnsInCSV 判定清单带完备度四组列。
func TestCompletenessColumnsInCSV(t *testing.T) {
	for _, col := range []string{"completeness", "incomplete_code", "incomplete_label",
		"incomplete_category", "completeness_version", "gap_summary"} {
		found := false
		for _, h := range CSVHeader {
			if h == col {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("判定清单缺列 %q", col)
		}
	}
}
