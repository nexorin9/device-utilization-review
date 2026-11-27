package baseline

import (
	"context"
	"math"
	"testing"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// peerAsset 造一条台账记录（测试用）。
type peerAsset struct {
	No    string
	Model string
	Dept  string
}

// peerLedger 按台账造一个设备池索引的来源。
func peerLedger(assets ...peerAsset) *entity.Ledger {
	rows := make([]ingest.RawRow, 0, len(assets))
	for i, a := range assets {
		rows = append(rows, ingest.RawRow{
			Source: "asset_ledger.csv",
			Line:   i + 1,
			Fields: map[string]string{
				ingest.ColAssetNo:  a.No,
				ingest.ColModel:    a.Model,
				ingest.ColDeptCode: a.Dept,
				ingest.ColStatus:   "在用",
			},
		})
	}
	return entity.LedgerFromRawRows(rows)
}

// peerOptions 默认的同类设备同期基线参数（30 天窗口，评估时点 2025-06-30）。
func peerOptions(t *testing.T, ledger *entity.Ledger, excluded map[string]bool) PeerOptions {
	t.Helper()
	opts := DefaultPeerOptions()
	opts.WindowDays = 30
	opts.EvalTime = time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC)
	opts.Threshold = 0.3
	opts.Cohort = NewLedgerCohorts(ledger, excluded)
	return opts
}

// juneDays 近期窗口（2025-06-01 ~ 2025-06-30）的日期列表。
func juneDays() []string {
	return days("2025-06-01", 30)
}

// TestPeerBaselineUsesMedianOfPool 同类设备同期基线 = 池内各设备同期日均的中位数。
//
// 这是本条与自身同期基线最大的不同：参照值来自同侪，取中位数而不是平均
// —— 一台高频设备把平均值抬上去，参照系就跟着漂。
func TestPeerBaselineUsesMedianOfPool(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-3", "M-1", "1001"},
		peerAsset{"ZC-4", "M-2", "1001"}, // 不同型号，不进池
	)
	var facts []ingest.FactRow
	line := 1
	for _, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, line))
		facts = append(facts, fact("ZC-2", d, 20, line))
		facts = append(facts, fact("ZC-3", d, 100, line))
		facts = append(facts, fact("ZC-4", d, 500, line))
		line++
	}

	opts := peerOptions(t, ledger, nil)
	res := ComputePeer(facts, "ZC-1", opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.PeerCount != 2 {
		t.Fatalf("参照设备 %d 台，应为 2（不同型号的 ZC-4 不进池）", res.PeerCount)
	}
	// 池内参照值 = [20, 100] → 中位数 60；平均值会是 60 也不是 43.3，
	// 这里再补一台 40 让均值与中位数拉开。
	facts = facts[:0]
	line = 1
	for _, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, line))
		facts = append(facts, fact("ZC-2", d, 20, line))
		facts = append(facts, fact("ZC-3", d, 40, line))
		facts = append(facts, fact("ZC-4", d, 100, line))
		line++
	}
	res = ComputePeer(facts, "ZC-1", opts)
	if math.Abs(res.BaselineDailyAvg-30) > 1e-9 {
		t.Fatalf("基线 = %v，应为 30（池内 [20,40] 的中位数，不是均值）", res.BaselineDailyAvg)
	}
	if math.Abs(res.ThresholdLine-9) > 1e-9 {
		t.Fatalf("阈值线 = %v，应为 9（基线 30 × 阈值 0.3）", res.ThresholdLine)
	}
	if math.Abs(res.RecentAvg-2) > 1e-9 {
		t.Fatalf("本机近期日均 = %v，应为 2", res.RecentAvg)
	}
	// 本机不并入参照集。
	for _, p := range res.Peers {
		if p.AssetNo == "ZC-1" {
			t.Fatalf("本机不该出现在参照集里：%v", res.Peers)
		}
	}
}

// TestPeerBaselinePoolEmpty 池为空：同型号同科室一台设备都没有 → 池为空。
//
// 池为空与池不足是两回事：池为空是「没有同类设备可参照」，池不足是
// 「同类设备太少、参照强度不够」。依据里必须分得清。
func TestPeerBaselinePoolEmpty(t *testing.T) {
	ledger := peerLedger(peerAsset{"ZC-1", "M-1", "1001"})
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if res.Usable {
		t.Fatalf("池为空时不应给出基线，实际 %v", res.BaselineDailyAvg)
	}
	if res.ReasonCode != ReasonPeerPoolEmpty {
		t.Fatalf("原因码 = %q，应为 %q", res.ReasonCode, ReasonPeerPoolEmpty)
	}
	if !res.DataIncomplete {
		t.Fatalf("池为空应标为数据不全：%s", res.Reason)
	}
	if res.BaselineDailyAvg != 0 || res.ThresholdLine != 0 {
		t.Fatalf("不可用时基线与阈值线必须清零，实际 %v / %v", res.BaselineDailyAvg, res.ThresholdLine)
	}
}

// TestPeerBaselineDeviceNotPoolable 台账里型号或科室为空 → 归不进任何设备池。
func TestPeerBaselineDeviceNotPoolable(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 20, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if res.Usable {
		t.Fatalf("型号为空不应给出基线")
	}
	if res.ReasonCode != ReasonPeerDeviceNotPoolable {
		t.Fatalf("原因码 = %q，应为 %q", res.ReasonCode, ReasonPeerDeviceNotPoolable)
	}
	if !res.DataIncomplete {
		t.Fatalf("归不进设备池应标为数据不全")
	}
}

// TestPeerBaselinePoolInsufficient 池内参照设备不足下限 → 设备池不足 + 数据不全。
func TestPeerBaselinePoolInsufficient(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 20, i+1))
	}
	opts := peerOptions(t, ledger, nil)
	opts.MinPoolSize = 3 // 设备科书面选定：参照至少 3 台
	res := ComputePeer(facts, "ZC-1", opts)
	if res.Usable {
		t.Fatalf("池不足时不应给出基线，实际 %v", res.BaselineDailyAvg)
	}
	if res.ReasonCode != ReasonPeerPoolInsufficient {
		t.Fatalf("原因码 = %q，应为 %q", res.ReasonCode, ReasonPeerPoolInsufficient)
	}
	if !res.DataIncomplete {
		t.Fatalf("池不足应标为数据不全")
	}
	if res.BaselineDailyAvg != 0 || res.ThresholdLine != 0 {
		t.Fatalf("池不足时基线与阈值线必须清零，实际 %v / %v", res.BaselineDailyAvg, res.ThresholdLine)
	}
}

// TestPeerBaselineExcludedDeviceNotInPool 池内处于 R6 排除态的设备不进参照集。
//
// 返修停机的机器用得少是应该的，把它算进池子会把基线拉低，把同侪里真在
// 用的设备也拖成「闲置」。
func TestPeerBaselineExcludedDeviceNotInPool(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"}, // 返修停机 → R6 排除
		peerAsset{"ZC-3", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 0, i+1))
		facts = append(facts, fact("ZC-3", d, 20, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, map[string]bool{"ZC-2": true}))
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.PeerCount != 1 {
		t.Fatalf("参照设备 %d 台，应为 1（ZC-2 被排除）", res.PeerCount)
	}
	if res.ExcludedCount != 1 {
		t.Fatalf("排除台数 = %d，应为 1", res.ExcludedCount)
	}
	if res.CohortSize != 3 {
		t.Fatalf("同池台数 = %d，应为 3（含被排除的）", res.CohortSize)
	}
	// 被排除的设备量是 0，但它不能把基线拉到 10。
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20（排除设备不进参照集）", res.BaselineDailyAvg)
	}
}

// TestPeerBaselineTrimsOutlier 池内高频离群设备按分位数截尾，不抬高参照值。
//
// 池子够大时（≥ 5 台参照）才截尾：台数太少时分位数落在两个观测值之间，
// 截尾会把正常的那台改成平均值 —— 参照池越小越要原样保留。
func TestPeerBaselineTrimsOutlier(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-3", "M-1", "1001"},
		peerAsset{"ZC-4", "M-1", "1001"},
		peerAsset{"ZC-5", "M-1", "1001"},
		peerAsset{"ZC-6", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	values := map[string]float64{"ZC-2": 10, "ZC-3": 12, "ZC-4": 14, "ZC-5": 16, "ZC-6": 500}
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		for asset, v := range values {
			facts = append(facts, fact(asset, d, v, i+1))
		}
	}

	opts := peerOptions(t, ledger, nil)
	opts.TrimQuantile = 0.9
	res := ComputePeer(facts, "ZC-1", opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.TrimmedCount != 1 {
		t.Fatalf("被截尾的设备 %d 台，应为 1", res.TrimmedCount)
	}
	// 池内 [10,12,14,16,500] → 0.9 分位数 = 16 + 0.6×484 = 306.4；
	// 高频那台被压到 306.4，参照值（中位数）仍是 14。
	if math.Abs(res.BaselineDailyAvg-14) > 1e-9 {
		t.Fatalf("基线 = %v，应为 14（一台高频设备不抬高参照值）", res.BaselineDailyAvg)
	}
	var outlier *PeerDevice
	for i := range res.Peers {
		if res.Peers[i].AssetNo == "ZC-6" {
			outlier = &res.Peers[i]
		}
	}
	if outlier == nil {
		t.Fatalf("参照明细里没有 ZC-6：%v", res.Peers)
	}
	if !outlier.Trimmed {
		t.Fatalf("ZC-6 应被截尾：%+v", outlier)
	}
	if math.Abs(outlier.TrimmedTo-306.4) > 1e-6 {
		t.Fatalf("截尾值 = %v，应为 306.4", outlier.TrimmedTo)
	}
	if outlier.RawDailyAvg != 500 {
		t.Fatalf("原始日均 = %v，应为 500（原始值要留着，不能被截尾改掉）", outlier.RawDailyAvg)
	}
	// 关掉截尾 → 高频那台原样保留。
	opts.TrimQuantile = 0
	res = ComputePeer(facts, "ZC-1", opts)
	if res.TrimmedCount != 0 {
		t.Fatalf("不截尾时被截尾台数 = %d，应为 0", res.TrimmedCount)
	}
	if res.TrimSkipped == "" {
		t.Fatalf("不截尾时应写明原因")
	}
	for _, p := range res.Peers {
		if p.AssetNo == "ZC-6" && p.DailyAvg != 500 {
			t.Fatalf("不截尾时 ZC-6 的取值 = %v，应为 500", p.DailyAvg)
		}
	}
}

// TestPeerBaselineSmallPoolNotTrimmed 参照设备太少时不做截尾。
//
// 两台设备的 0.9 分位数落在两台**之间**，截尾等于把正常值改成两台的平均
// —— 池子越参照越乱。这种池子宁可原样保留，并在依据里写明没截尾。
func TestPeerBaselineSmallPoolNotTrimmed(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 20, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.TrimmedCount != 0 {
		t.Fatalf("小池不应截尾，被截尾 %d 台", res.TrimmedCount)
	}
	if res.TrimSkipped == "" {
		t.Fatalf("小池未截尾应写明原因")
	}
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20", res.BaselineDailyAvg)
	}
}

// TestPeerBaselineOutlierDoesNotLiftMedian 三台参照时，高频那台不抬高中位数。
//
// 中位数本身抗离群：池内 [10,20,500] 的中位数是 20，不是 176.7。池子只有
// 三台、不到截尾门槛，值原样保留 —— 依据里写明没截尾。
func TestPeerBaselineOutlierDoesNotLiftMedian(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-3", "M-1", "1001"},
		peerAsset{"ZC-4", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 10, i+1))
		facts = append(facts, fact("ZC-3", d, 20, i+1))
		facts = append(facts, fact("ZC-4", d, 500, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20（池内 [10,20,500] 的中位数，不是均值）", res.BaselineDailyAvg)
	}
	if res.TrimmedCount != 0 {
		t.Fatalf("三台参照未到截尾门槛，被截尾 %d 台", res.TrimmedCount)
	}
	if res.TrimSkipped == "" {
		t.Fatalf("未截尾应写明原因")
	}
}

// TestPeerBaselineUsesSameWindowAsTarget 参照与本机取同一段近期窗口。
//
// 参照值算的是参照设备**本机这一段窗口**里的日均 —— 不是它自己上一段
// 同期窗口。取各设备自己的上一段，会把「全院这段时间都在停采」当成
// 「这一台掉得厉害」。
func TestPeerBaselineUsesSameWindowAsTarget(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	line := 1
	// ZC-2 五月每天 100 次、六月每天 20 次。
	for _, d := range days("2025-05-01", 31) {
		facts = append(facts, fact("ZC-2", d, 100, line))
		line++
	}
	for _, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, line))
		facts = append(facts, fact("ZC-2", d, 20, line))
		line++
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20（六月这一段的日均，不是五月那段的 100）", res.BaselineDailyAvg)
	}
	if res.Recent.Window.Start.Format(DateLayout) != "2025-06-01" {
		t.Fatalf("参照窗口起点 = %s，应为 2025-06-01", res.Recent.Window.Start.Format(DateLayout))
	}
}

// TestPeerBaselineSeparatePeerWindow 参照窗口可以比近期窗口长（设备科选定）。
//
// 规则表达式 `baseline_peer(usage_count[90d])` 里的 90 就是这个参数：拿
// 同侪的长期水平作参照，还是拿同侪这一段的水平作参照，由设备科书面选定。
func TestPeerBaselineSeparatePeerWindow(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	line := 1
	// ZC-2 五月每天 100 次、六月每天 20 次。
	for _, d := range days("2025-05-01", 31) {
		facts = append(facts, fact("ZC-2", d, 100, line))
		line++
	}
	for _, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, line))
		facts = append(facts, fact("ZC-2", d, 20, line))
		line++
	}

	// 缺省：参照与本机取同一段（30 天）→ 参照值 20。
	opts := peerOptions(t, ledger, nil)
	res := ComputePeer(facts, "ZC-1", opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20（同段横向对比）", res.BaselineDailyAvg)
	}
	if res.PeerWindow != res.Recent.Window {
		t.Fatalf("缺省参照窗口应与近期窗口同段：%s 与 %s", res.PeerWindow, res.Recent.Window)
	}

	// 参照窗口取 61 天（5 月 1 日起）：(31×100 + 30×20) / 61 = 60.6557…
	opts.PeerWindowDays = 61
	res = ComputePeer(facts, "ZC-1", opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	want := (31*100.0 + 30*20.0) / 61.0
	if math.Abs(res.BaselineDailyAvg-want) > 1e-9 {
		t.Fatalf("基线 = %v，应为 %v（61 天参照窗口）", res.BaselineDailyAvg, want)
	}
	if res.PeerWindow.Days() != 61 {
		t.Fatalf("参照窗口 %d 天，应为 61", res.PeerWindow.Days())
	}
	if res.Recent.Window.Days() != 30 {
		t.Fatalf("本机近期窗口 %d 天，应为 30", res.Recent.Window.Days())
	}
}

// TestPeerBaselineNoSamplesInPool 池内参照设备全都没采样 → 参照值算不出来。
func TestPeerBaselineNoSamplesInPool(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if res.Usable {
		t.Fatalf("参照设备没采样时不应给出基线")
	}
	if res.ReasonCode != ReasonPeerNoSamples {
		t.Fatalf("原因码 = %q，应为 %q", res.ReasonCode, ReasonPeerNoSamples)
	}
	if !res.DataIncomplete {
		t.Fatalf("参照没采样应标为数据不全")
	}
}

// TestPeerBaselineDropsPeerWithTooFewSamples 采样天数太少的参照设备不进参照集。
func TestPeerBaselineDropsPeerWithTooFewSamples(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-3", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	line := 1
	for _, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, line))
		facts = append(facts, fact("ZC-3", d, 20, line))
		line++
	}
	// ZC-2 只有三天流水。
	for _, d := range juneDays()[:3] {
		facts = append(facts, fact("ZC-2", d, 999, line))
		line++
	}
	opts := peerOptions(t, ledger, nil)
	opts.PeerMinValidDays = 5
	res := ComputePeer(facts, "ZC-1", opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.DroppedCount != 1 {
		t.Fatalf("因采样不足被剔除的设备 %d 台，应为 1", res.DroppedCount)
	}
	if res.PeerCount != 1 {
		t.Fatalf("参照设备 %d 台，应为 1", res.PeerCount)
	}
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("基线 = %v，应为 20（采样不足的设备不进参照集）", res.BaselineDailyAvg)
	}
}

// TestPeerCohortKeyNormalization 型号 / 科室写法不同但归一后相同 → 同一个池。
func TestPeerCohortKeyNormalization(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "DR-500", "1001"},
		peerAsset{"ZC-2", "dr-500", "１００１"},
		peerAsset{"ZC-3", " DR-500 ", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 20, i+1))
		facts = append(facts, fact("ZC-3", d, 30, i+1))
	}
	res := ComputePeer(facts, "ZC-1", peerOptions(t, ledger, nil))
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.PeerCount != 2 {
		t.Fatalf("参照设备 %d 台，应为 2（型号科室写法不同但归一后相同）", res.PeerCount)
	}
	if res.Cohort.Model != "DR-500" || res.Cohort.DeptCode != "1001" {
		t.Fatalf("分组键 = %+v，应为 DR-500 / 1001", res.Cohort)
	}
}

// TestPeerBaselineDeterministic 同一份输入两次算出来逐字段一致。
func TestPeerBaselineDeterministic(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-3", "M-1", "1001"},
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2.5, i+1))
		facts = append(facts, fact("ZC-2", d, 20.1, i+1))
		facts = append(facts, fact("ZC-3", d, 33.3, i+1))
	}
	opts := peerOptions(t, ledger, nil)
	a := ComputePeer(facts, "ZC-1", opts)
	b := ComputePeer(facts, "ZC-1", opts)
	if a.BaselineDailyAvg != b.BaselineDailyAvg || a.ThresholdLine != b.ThresholdLine {
		t.Fatalf("两次计算不一致：%v/%v 与 %v/%v", a.BaselineDailyAvg, a.ThresholdLine, b.BaselineDailyAvg, b.ThresholdLine)
	}
	if a.Basis() != b.Basis() {
		t.Fatalf("两次依据句不一致：%q 与 %q", a.Basis(), b.Basis())
	}
	if len(a.Peers) != len(b.Peers) {
		t.Fatalf("参照设备台数不一致：%d 与 %d", len(a.Peers), len(b.Peers))
	}
	for i := range a.Peers {
		if a.Peers[i] != b.Peers[i] {
			t.Fatalf("参照设备 %d 不一致：%+v 与 %+v", i, a.Peers[i], b.Peers[i])
		}
	}
}

// TestComputePeerAll 每台设备各按自己的池算。
func TestComputePeerAll(t *testing.T) {
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
		peerAsset{"ZC-9", "M-9", "1009"}, // 独占一个池
	)
	var facts []ingest.FactRow
	for i, d := range juneDays() {
		facts = append(facts, fact("ZC-1", d, 2, i+1))
		facts = append(facts, fact("ZC-2", d, 20, i+1))
		facts = append(facts, fact("ZC-9", d, 3, i+1))
	}
	res := ComputePeerAll(facts, peerOptions(t, ledger, nil))
	if len(res) != 3 {
		t.Fatalf("结果 %d 条，应为 3", len(res))
	}
	if res[0].AssetNo != "ZC-1" || res[1].AssetNo != "ZC-2" || res[2].AssetNo != "ZC-9" {
		t.Fatalf("结果未按资产编号排序：%s %s %s", res[0].AssetNo, res[1].AssetNo, res[2].AssetNo)
	}
	// ZC-9 独占一池 → 池为空。
	if res[2].Usable || res[2].ReasonCode != ReasonPeerPoolEmpty {
		t.Fatalf("ZC-9 独占一池应报池为空，实际 %q", res[2].ReasonCode)
	}
	// ZC-2 的参照是 ZC-1（日均 2）。
	if !res[1].Usable || math.Abs(res[1].BaselineDailyAvg-2) > 1e-9 {
		t.Fatalf("ZC-2 的基线 = %v，应为 2", res[1].BaselineDailyAvg)
	}
}

// TestPeerBaselineFromStore 从事实库取数算同侪参照。
func TestPeerBaselineFromStore(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(store.BackendFile, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("打开文件后端: %v", err)
	}
	defer st.Close()

	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)
	var rows []ingest.FactRow
	line := 1
	for _, d := range juneDays() {
		rows = append(rows, fact("ZC-1", d, 2, line))
		rows = append(rows, fact("ZC-2", d, 20, line))
		line++
	}
	ctx := context.Background()
	if _, err := st.Put(ctx, rows); err != nil {
		t.Fatalf("写事实行: %v", err)
	}

	res, err := PeerBaseline(ctx, st, PeerRequest{
		Request: Request{
			EntityKey:   "ZC-1",
			WindowDays:  30,
			Denominator: DenominatorValidDays,
			Alignment:   AlignmentWeekday,
			Threshold:   0.3,
			EvalTime:    time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC),
		},
		Ledger:         ledger,
		ExcludedAssets: map[string]bool{},
	})
	if err != nil {
		t.Fatalf("PeerBaseline: %v", err)
	}
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if math.Abs(res.BaselineDailyAvg-20) > 1e-9 {
		t.Fatalf("库取数算出的基线 = %v，应为 20", res.BaselineDailyAvg)
	}
	if res.AssetNo != "ZC-1" {
		t.Fatalf("资产编号 = %q，应为 ZC-1", res.AssetNo)
	}
}

// TestMedianAndQuantile 中位数与分位数的口径。
func TestMedianAndQuantile(t *testing.T) {
	cases := []struct {
		values []float64
		want   float64
	}{
		{nil, 0},
		{[]float64{7}, 7},
		{[]float64{1, 3}, 2},
		{[]float64{3, 1, 2}, 2},
		{[]float64{1, 2, 3, 4}, 2.5},
	}
	for _, c := range cases {
		if got := median(c.values); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("median(%v) = %v，应为 %v", c.values, got, c.want)
		}
	}
	if got := quantile([]float64{10, 20, 30}, 0.5); math.Abs(got-20) > 1e-9 {
		t.Errorf("quantile = %v，应为 20", got)
	}
	if got := quantile([]float64{10, 500}, 0.9); math.Abs(got-451) > 1e-9 {
		t.Errorf("quantile = %v，应为 451", got)
	}
	if got := quantile([]float64{}, 0.9); got != 0 {
		t.Errorf("空集合分位数 = %v，应为 0", got)
	}
}

// TestSummarizePeer 汇总各类不可用原因。
func TestSummarizePeer(t *testing.T) {
	st := SummarizePeer([]PeerResult{
		{Usable: true, Cohort: CohortKey{Model: "M-1", DeptCode: "1001"}},
		{Usable: true, Cohort: CohortKey{Model: "M-1", DeptCode: "1001"}},
		{ReasonCode: ReasonPeerPoolInsufficient},
		{ReasonCode: ReasonPeerPoolEmpty},
		{ReasonCode: ReasonPeerNoSamples},
		{ReasonCode: ReasonPeerDeviceNotPoolable},
	})
	if st.Devices != 6 {
		t.Fatalf("设备台数 = %d，应为 6", st.Devices)
	}
	if st.Usable != 2 {
		t.Fatalf("可用台数 = %d，应为 2", st.Usable)
	}
	if st.PoolInsufficient != 1 || st.PoolEmpty != 1 || st.NoSamples != 1 || st.NotPoolable != 1 {
		t.Fatalf("分类计数不对：%+v", st)
	}
	if st.Cohorts != 1 {
		t.Fatalf("设备池个数 = %d，应为 1", st.Cohorts)
	}
}
