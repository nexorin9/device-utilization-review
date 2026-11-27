package entity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// R6 排除态测试。
//
// 排除判错有两个方向，后果都不轻：把返修中的机器放进来，会给出一条错结论
// 并派出错工单；把在用的机器排掉，闲置清单就少了真问题。所以这几条用例
// 把两个方向都钉住。

// exclusionAsset 造一台台账设备。
type exclusionAsset struct {
	No           string
	Status       string
	InstallDate  string
	PurchaseDate string
}

// exclusionLedger 造一张台账。
func exclusionLedger(assets []exclusionAsset) *Ledger {
	rows := make([]ingest.RawRow, 0, len(assets))
	for i, a := range assets {
		rows = append(rows, ingest.RawRow{
			Source: "ledger.csv",
			Line:   i + 1,
			Fields: map[string]string{
				ingest.ColAssetNo:      a.No,
				ingest.ColName:         "设备" + a.No,
				ingest.ColDeptCode:     "1001",
				ingest.ColStatus:       a.Status,
				ingest.ColInstallDate:  a.InstallDate,
				ingest.ColPurchaseDate: a.PurchaseDate,
			},
		})
	}
	return LedgerFromRawRows(rows)
}

// 排除评估的固定时点。
var exclEvalTime = time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)

// exclOptions 默认排除参数：观察期 60 天。
func exclOptions() ExclusionOptions {
	return ExclusionOptions{
		Observation: ObservationPolicy{Days: 60, Source: "测试"},
		EvalTime:    exclEvalTime,
	}
}

// findEntry 取某台设备的处置条目。
func findEntry(t *testing.T, rep ExclusionReport, assetNo string) Exclusion {
	t.Helper()
	for _, e := range rep.Entries {
		if e.AssetNo == assetNo {
			return e
		}
	}
	t.Fatalf("台账里没有 %s 的处置条目", assetNo)
	return Exclusion{}
}

// TestExcludeThreeStatusStates 三类排除态各一条：调拨在途 / 返修停机 / 季节性停用。
//
// 这三种状态下的设备「用得少」是正常的，不是闲置 —— 判成闲置会让设备科
// 收到一条完全站不住的结论。
func TestExcludeThreeStatusStates(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-TRANSFER", Status: "调拨中", InstallDate: "2020-01-01"},
		{No: "ZC-REPAIR", Status: "维修中", InstallDate: "2020-01-01"},
		{No: "ZC-SEASON", Status: "季节性停用", InstallDate: "2020-01-01"},
		{No: "ZC-OK", Status: "在用", InstallDate: "2020-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	cases := []struct {
		asset  string
		reason ExclusionReason
		code   string
	}{
		{"ZC-TRANSFER", ReasonTransferInTransit, CodeTransferInTransit},
		{"ZC-REPAIR", ReasonRepairing, CodeRepairing},
		{"ZC-SEASON", ReasonSeasonal, CodeSeasonal},
	}
	for _, c := range cases {
		e := findEntry(t, rep, c.asset)
		if e.Disposition != DispositionExcluded {
			t.Errorf("%s 处置 = %q, 期望被排除", c.asset, e.Disposition)
		}
		if e.Reason != c.reason {
			t.Errorf("%s 排除原因 = %q, 期望 %q", c.asset, e.Reason, c.reason)
		}
		if e.ReasonCode != c.code {
			t.Errorf("%s 原因码 = %q, 期望 %q", c.asset, e.ReasonCode, c.code)
		}
		if strings.TrimSpace(e.Detail) == "" {
			t.Errorf("%s 排除条目缺具体说明", c.asset)
		}
	}
	// 在用的机器不能被排除。
	ok := findEntry(t, rep, "ZC-OK")
	if ok.Disposition == DispositionExcluded {
		t.Error("在用设备不应被排除")
	}
	if rep.ExcludedCount() != 3 {
		t.Errorf("排除台数 = %d, 期望 3", rep.ExcludedCount())
	}
	if rep.ByReason[ReasonTransferInTransit] != 1 ||
		rep.ByReason[ReasonRepairing] != 1 ||
		rep.ByReason[ReasonSeasonal] != 1 {
		t.Errorf("各原因计数 = %v, 期望 三类各 1", rep.ByReason)
	}
}

// TestExcludeIdleStatusIsNotExcluded 台账标「闲置」的设备不排除。
//
// 台账标了闲置的设备正是这套判定要找的对象，不是要躲开的对象 —— 排除它
// 等于把要找的答案先扔掉。
func TestExcludeIdleStatusIsNotExcluded(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-IDLE", Status: "闲置", InstallDate: "2020-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())
	e := findEntry(t, rep, "ZC-IDLE")
	if e.Disposition == DispositionExcluded {
		t.Error("台账标闲置的设备不应被 R6 排除")
	}
	if rep.ExcludedCount() != 0 {
		t.Errorf("排除台数 = %d, 期望 0", rep.ExcludedCount())
	}
}

// TestObservationPeriodBoundary 观察期边界日：恰满不排除，差一天排除。
//
// 差一天就排除，是「宁可漏一条也不给错一条」：新装机器的使用量本来就还没
// 成形，差一天的观察期不值得为它冒险。
func TestObservationPeriodBoundary(t *testing.T) {
	// 评估时点 2025-06-30。
	// 装于 2025-05-01 → 已观察 60 天（5/1..6/30）→ 恰满。
	// 装于 2025-05-02 → 已观察 59 天 → 差一天。
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-EXACT", Status: "在用", InstallDate: "2025-05-01"},
		{No: "ZC-ONE-DAY-SHORT", Status: "在用", InstallDate: "2025-05-02"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	exact := findEntry(t, rep, "ZC-EXACT")
	if exact.ObservedDays != 60 {
		t.Errorf("ZC-EXACT 已观察 %d 天, 期望 60", exact.ObservedDays)
	}
	if exact.Disposition == DispositionExcluded {
		t.Error("恰满观察期（60/60）不应被排除")
	}

	short := findEntry(t, rep, "ZC-ONE-DAY-SHORT")
	if short.ObservedDays != 59 {
		t.Errorf("ZC-ONE-DAY-SHORT 已观察 %d 天, 期望 59", short.ObservedDays)
	}
	if short.Disposition != DispositionExcluded {
		t.Errorf("差一天（59/60）应被排除, 实际处置 %q", short.Disposition)
	}
	if short.Reason != ReasonObservationPeriod {
		t.Errorf("排除原因 = %q, 期望 %q", short.Reason, ReasonObservationPeriod)
	}
	if !strings.Contains(short.Detail, "59") || !strings.Contains(short.Detail, "60") {
		t.Errorf("排除说明应带已观察天数与观察期天数, 实际 %q", short.Detail)
	}
	if rep.ByReason[ReasonObservationPeriod] != 1 {
		t.Errorf("观察期未满计数 = %d, 期望 1", rep.ByReason[ReasonObservationPeriod])
	}
}

// TestObservationPeriodDisabled 观察期天数为 0 时不做观察期过滤。
//
// 规则集没声明观察期就不启用 —— 不替科室选口径。
func TestObservationPeriodDisabled(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-NEW", Status: "在用", InstallDate: "2025-06-29"},
	})
	opts := exclOptions()
	opts.Observation.Days = 0
	rep := EvaluateExclusions(led, opts)
	e := findEntry(t, rep, "ZC-NEW")
	if e.Disposition == DispositionExcluded {
		t.Error("观察期未启用时不应排除")
	}
}

// TestObservationUsesInstallDateBeforePurchaseDate 装入日期优先于购入日期。
//
// 新机到货不等于到装：用购入日期会把在途的机器算成「已观察很久」。
func TestObservationUsesInstallDateBeforePurchaseDate(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		// 2024-12-01 购入、2025-06-01 装入 → 按装入日期算，已观察 29 天。
		{No: "ZC-BOTH", Status: "在用", PurchaseDate: "2024-12-01", InstallDate: "2025-06-01"},
		// 没有装入日期 → 退回购入日期：2024-01-01 购入 → 已观察 546 天。
		{No: "ZC-PURCHASE-ONLY", Status: "在用", PurchaseDate: "2024-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	both := findEntry(t, rep, "ZC-BOTH")
	if both.ObservedDays != 29 {
		t.Errorf("ZC-BOTH 已观察 %d 天, 期望 29（按装入日期）", both.ObservedDays)
	}
	if both.Disposition != DispositionExcluded {
		t.Errorf("ZC-BOTH 应因观察期未满被排除, 实际 %q", both.Disposition)
	}
	only := findEntry(t, rep, "ZC-PURCHASE-ONLY")
	if only.ObservedDays != 546 {
		t.Errorf("ZC-PURCHASE-ONLY 已观察 %d 天, 期望 546（按购入日期）", only.ObservedDays)
	}
	if only.Disposition == DispositionExcluded {
		t.Error("已观察够久的设备不应被排除")
	}
}

// TestObservationUnknownNotExcluded 台账缺日期 → 观察期判不了，不排除。
//
// 「判不了」不等于「该排除」：排除是明确结论，判不了是缺信息。两者混起来
// 会让台账没填日期的设备凭空消失；但这类设备也不能直接判闲置 —— 那一条
// 留给 R7 的数据完备度判定。
func TestObservationUnknownNotExcluded(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-NO-DATE", Status: "在用"},
		{No: "ZC-BAD-DATE", Status: "在用", InstallDate: "去年某天"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	for _, no := range []string{"ZC-NO-DATE", "ZC-BAD-DATE"} {
		e := findEntry(t, rep, no)
		if e.Disposition != DispositionObservationUnknown {
			t.Errorf("%s 处置 = %q, 期望 %q", no, e.Disposition, DispositionObservationUnknown)
		}
		if e.ReasonCode != CodeObservationUnknown {
			t.Errorf("%s 原因码 = %q, 期望 %q", no, e.ReasonCode, CodeObservationUnknown)
		}
	}
	if rep.ExcludedCount() != 0 {
		t.Errorf("排除台数 = %d, 期望 0（判不了不等于排除）", rep.ExcludedCount())
	}
}

// TestUnrecognizedStatusNotExcludedButCounted 状态认不出来：不排除，但要计数。
//
// 认不出来时我们没有证据说它该排除；但也不能当没这回事 —— 计数与定位让
// 设备科去补状态映射表。
func TestUnrecognizedStatusNotExcludedButCounted(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-ODD-1", Status: "待处置", InstallDate: "2020-01-01"},
		{No: "ZC-ODD-2", Status: "待处置", InstallDate: "2020-01-01"},
		{No: "ZC-OK", Status: "在用", InstallDate: "2020-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	for _, no := range []string{"ZC-ODD-1", "ZC-ODD-2"} {
		e := findEntry(t, rep, no)
		if e.Disposition != DispositionStatusUnrecognized {
			t.Errorf("%s 处置 = %q, 期望 %q", no, e.Disposition, DispositionStatusUnrecognized)
		}
		if e.Disposition == DispositionExcluded {
			t.Errorf("%s 不该被排除", no)
		}
	}
	if rep.UnrecognizedTotal != 2 {
		t.Errorf("未识别台数 = %d, 期望 2", rep.UnrecognizedTotal)
	}
	if len(rep.Unrecognized) != 1 || rep.Unrecognized[0].Value != "待处置" || rep.Unrecognized[0].Count != 2 {
		t.Errorf("未识别集合 = %+v, 期望 待处置×2", rep.Unrecognized)
	}
}

// TestRetiredDeviceIsNotR6Exclusion 已注销设备不是 R6 排除态。
//
// 已注销的设备在绑定层就被拒了（不进任何设备），它不属「这一期不判」的
// 排除态 —— 两者的处置路径不同，不能混在一个计数里。
func TestRetiredDeviceIsNotR6Exclusion(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-DEAD", Status: "报废", InstallDate: "2019-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())
	e := findEntry(t, rep, "ZC-DEAD")
	if e.Disposition != DispositionRetired {
		t.Errorf("处置 = %q, 期望 %q", e.Disposition, DispositionRetired)
	}
	if rep.ExcludedCount() != 0 {
		t.Errorf("排除台数 = %d, 期望 0", rep.ExcludedCount())
	}
	if rep.Retired != 1 {
		t.Errorf("已注销台数 = %d, 期望 1", rep.Retired)
	}
}

// TestStatusExclusionBeatsObservationPeriod 状态已排除时不再走观察期。
//
// 一台返修中的机器装了两天，排除它的理由是「返修停机」而不是「观察期未满」
// —— 理由要准确，设备科才知道该找谁。
func TestStatusExclusionBeatsObservationPeriod(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-NEW-REPAIR", Status: "返修", InstallDate: "2025-06-28"},
	})
	rep := EvaluateExclusions(led, exclOptions())
	e := findEntry(t, rep, "ZC-NEW-REPAIR")
	if e.Reason != ReasonRepairing {
		t.Errorf("排除原因 = %q, 期望 %q", e.Reason, ReasonRepairing)
	}
	if e.ObservedDays != 0 {
		t.Errorf("已观察天数 = %d, 期望 0（状态已排除，不走观察期）", e.ObservedDays)
	}
}

// TestFilterExcludedFacts 被排除设备的事实行不进判定算子。
//
// 让它进，就会给一台返修中的机器算出闲置嫌疑。
func TestFilterExcludedFacts(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-REPAIR", Status: "返修", InstallDate: "2020-01-01"},
		{No: "ZC-OK", Status: "在用", InstallDate: "2020-01-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())

	facts := []ingest.FactRow{
		{EntityKey: "ZC-REPAIR", Metric: "usage_count", TS: exclEvalTime, Value: 0},
		{EntityKey: "ZC-REPAIR", Metric: "usage_count", TS: exclEvalTime, Value: 0},
		{EntityKey: "ZC-OK", Metric: "usage_count", TS: exclEvalTime, Value: 3},
	}
	left, dropped := FilterExcludedFacts(facts, rep)
	if dropped != 2 {
		t.Errorf("滤掉行数 = %d, 期望 2", dropped)
	}
	if len(left) != 1 {
		t.Fatalf("留下行数 = %d, 期望 1", len(left))
	}
	if left[0].EntityKey != "ZC-OK" {
		t.Errorf("留下的行是 %q, 期望 ZC-OK", left[0].EntityKey)
	}
}

// TestFilterExcludedFactsNoExclusion 无排除时原样返回。
func TestFilterExcludedFactsNoExclusion(t *testing.T) {
	facts := []ingest.FactRow{
		{EntityKey: "ZC-1", Metric: "usage_count"},
		{EntityKey: "ZC-2", Metric: "usage_count"},
	}
	left, dropped := FilterExcludedFacts(facts, ExclusionReport{})
	if dropped != 0 || len(left) != 2 {
		t.Errorf("无排除时行数 = %d / 滤掉 %d, 期望 2 / 0", len(left), dropped)
	}
}

// TestExclusionReportDeterministic 同一份台账两次评估结果一致。
func TestExclusionReportDeterministic(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-B", Status: "调拨", InstallDate: "2020-01-01"},
		{No: "ZC-A", Status: "返修", InstallDate: "2020-01-01"},
		{No: "ZC-C", Status: "在用", InstallDate: "2025-06-01"},
	})
	first := EvaluateExclusions(led, exclOptions())
	second := EvaluateExclusions(led, exclOptions())
	if len(first.Entries) != len(second.Entries) {
		t.Fatalf("两次条目数不同: %d / %d", len(first.Entries), len(second.Entries))
	}
	for i := range first.Entries {
		if first.Entries[i] != second.Entries[i] {
			t.Errorf("第 %d 条两次不一致: %+v / %+v", i, first.Entries[i], second.Entries[i])
		}
	}
	// 条目按资产编号排序。
	for i := 1; i < len(first.Entries); i++ {
		if first.Entries[i-1].AssetNo > first.Entries[i].AssetNo {
			t.Errorf("条目未按资产编号排序: %s 在 %s 之前", first.Entries[i-1].AssetNo, first.Entries[i].AssetNo)
		}
	}
}

// TestWriteExclusionCSV 排除清单落盘：每行带处置、原因与说明。
func TestWriteExclusionCSV(t *testing.T) {
	led := exclusionLedger([]exclusionAsset{
		{No: "ZC-REPAIR", Status: "返修", InstallDate: "2020-01-01"},
		{No: "ZC-NEW", Status: "在用", InstallDate: "2025-06-01"},
	})
	rep := EvaluateExclusions(led, exclOptions())
	path := filepath.Join(t.TempDir(), "reports", "exclusions.csv")
	if err := WriteExclusionCSV(path, rep); err != nil {
		t.Fatalf("写排除清单失败: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读排除清单失败: %v", err)
	}
	content := string(data)
	for _, want := range []string{
		"asset_no", "reason_code", "ZC-REPAIR", "repairing", "ZC-NEW", "observation_period",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("排除清单缺 %q:\n%s", want, content)
		}
	}
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) != 3 {
		t.Errorf("排除清单行数 = %d, 期望 3（表头 + 2 台）", len(lines))
	}
}
