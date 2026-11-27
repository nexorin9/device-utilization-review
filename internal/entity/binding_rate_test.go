package entity

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
)

// 绑定率测试。
//
// 绑定率是设备科判断「这套口径能不能用」的唯一覆盖面指标，因此这里的重点
// 不是「算得出来」，而是「口径别混了」：设备口径与行口径是两个分母，
// 待绑定与拒收是同一批行的两个视角 —— 这几条一旦混了，界面上给出的
// 百分比就是在骗人。

// rateLedger 造一张台账：资产编号 → 台账状态。
func rateLedger(assets map[string]string) *Ledger {
	rows := make([]ingest.RawRow, 0, len(assets))
	line := 0
	for no, status := range assets {
		line++
		rows = append(rows, ingest.RawRow{
			Source: "ledger.csv",
			Line:   line,
			Fields: map[string]string{
				ingest.ColAssetNo:  no,
				ingest.ColName:     "设备" + no,
				ingest.ColDeptCode: "1001",
				ingest.ColStatus:   status,
			},
		})
	}
	return LedgerFromRawRows(rows)
}

// outcome 造一条绑定结局。
func outcome(class BindingClass, source, vendorCode, assetNo, bindSource string, ts time.Time) RowOutcome {
	return RowOutcome{
		Class:      class,
		Source:     source,
		VendorCode: vendorCode,
		AssetNo:    assetNo,
		BindSource: bindSource,
		TS:         ts,
	}
}

var rateTS = time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)

// TestBindingRateFourClassCounts 四类计数聚合正确。
//
// 这一条守的是「成功 / 待绑定 / 歧义 / 拒收」这四类各自的行数与编号数，
// 以及无效类单列不进四类口径。
func TestBindingRateFourClassCounts(t *testing.T) {
	led := rateLedger(map[string]string{
		"ZC-1": "在用",
		"ZC-2": "在用",
		"ZC-3": "在用",
		"ZC-9": "报废",
	})
	outcomes := []RowOutcome{
		// 成功：两个厂商编号都绑到 ZC-1 与 ZC-2（同一台机器可以有多个编号）。
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-2", SourceAssetNoExact, rateTS),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		// 歧义：一个编号命中多台。
		outcome(ClassAmbiguous, "a.csv", "VN-3", "", "", rateTS),
		outcome(ClassAmbiguous, "a.csv", "VN-3", "", "", rateTS),
		// 拒收：命中 0 条。
		outcome(ClassRejected, "a.csv", "VN-4", "", "", rateTS),
		// 无效：命中的设备已注销。
		outcome(ClassInvalid, "a.csv", "VN-9", "ZC-9", SourceDeviceAlias, rateTS),
	}

	rep := BuildBindingRateReport(led, outcomes)
	c := rep.Overall.Counts

	if c.Bound.Rows != 3 || c.Bound.Codes != 2 || c.Bound.Devices != 2 {
		t.Errorf("成功 = 行 %d / 编号 %d / 设备 %d, 期望 3 / 2 / 2",
			c.Bound.Rows, c.Bound.Codes, c.Bound.Devices)
	}
	if c.Ambiguous.Rows != 2 || c.Ambiguous.Codes != 1 {
		t.Errorf("歧义 = 行 %d / 编号 %d, 期望 2 / 1", c.Ambiguous.Rows, c.Ambiguous.Codes)
	}
	if c.Rejected.Rows != 1 || c.Rejected.Codes != 1 {
		t.Errorf("拒收 = 行 %d / 编号 %d, 期望 1 / 1", c.Rejected.Rows, c.Rejected.Codes)
	}
	if c.Invalid.Rows != 1 || c.Invalid.Codes != 1 {
		t.Errorf("无效 = 行 %d / 编号 %d, 期望 1 / 1", c.Invalid.Rows, c.Invalid.Codes)
	}
	// 行口径分母是参与绑定的行数：4 类加起来（无效也算，它同样参与过绑定）。
	if rep.Overall.RowDenominator != len(outcomes) {
		t.Errorf("行口径分母 = %d, 期望 %d", rep.Overall.RowDenominator, len(outcomes))
	}
	// 台账 4 台，其中 1 台已注销 → 设备口径分母 3。
	if rep.LedgerDevices != 4 || rep.RetiredDevices != 1 {
		t.Errorf("台账 %d 台 / 已注销 %d 台, 期望 4 / 1", rep.LedgerDevices, rep.RetiredDevices)
	}
	if rep.Overall.DeviceDenominator != 3 {
		t.Errorf("设备口径分母 = %d, 期望 3", rep.Overall.DeviceDenominator)
	}
}

// TestBindingRatePendingAndRejectAreSameRows 待绑定与拒收是同一批行的两个视角。
//
// 这是不变量，不是两笔重复计数：拒收按（来源, 编号）分组用于定位是哪家
// 厂商的编码最乱，待绑定按编号聚合并带候选与证据行用于人逐条确认。
// 两者若不相等，说明其中一个视角漏了行 —— 那是要出事的。
func TestBindingRatePendingAndRejectAreSameRows(t *testing.T) {
	led := rateLedger(map[string]string{"ZC-1": "在用"})
	outcomes := []RowOutcome{
		outcome(ClassRejected, "a.csv", "VN-1", "", "", rateTS),
		outcome(ClassRejected, "a.csv", "VN-2", "", "", rateTS),
		outcome(ClassBound, "a.csv", "VN-3", "ZC-1", SourceDeviceAlias, rateTS),
	}
	c := BuildBindingRateReport(led, outcomes).Overall.Counts
	if c.Pending.Rows != c.Rejected.Rows {
		t.Errorf("待绑定行 %d ≠ 拒收行 %d", c.Pending.Rows, c.Rejected.Rows)
	}
	if c.Pending.Codes != c.Rejected.Codes {
		t.Errorf("待绑定编号 %d ≠ 拒收编号 %d", c.Pending.Codes, c.Rejected.Codes)
	}
}

// TestBindingRateTwoDenominatorsNotMixed 两个分母不混用。
//
// 这一条是本任务最要紧的断言：绑定成功率按**设备**算，歧义率 / 拒收率按
// **行**算。分母一旦混了，界面上那个百分比就在骗人 —— 而设备科会照着
// 这个数决定要不要停用某家厂商的数据。
func TestBindingRateTwoDenominatorsNotMixed(t *testing.T) {
	led := rateLedger(map[string]string{
		"ZC-1": "在用", "ZC-2": "在用", "ZC-3": "在用",
	})
	outcomes := []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-2", SourceDeviceAlias, rateTS),
		outcome(ClassRejected, "a.csv", "VN-3", "", "", rateTS),
		outcome(ClassRejected, "a.csv", "VN-4", "", "", rateTS),
		outcome(ClassAmbiguous, "a.csv", "VN-5", "", "", rateTS),
	}
	rate := BuildBindingRateReport(led, outcomes).Overall

	// 分母故意不一样（3 台设备 vs 5 行），这样混用会立刻显形。
	if rate.DeviceDenominator == rate.RowDenominator {
		t.Fatalf("测试前提失效：两个分母相同（%d），混用看不出来", rate.RowDenominator)
	}
	if rate.DeviceDenominator != 3 || rate.RowDenominator != 5 {
		t.Fatalf("分母 = 设备 %d / 行 %d, 期望 3 / 5", rate.DeviceDenominator, rate.RowDenominator)
	}

	// 绑定成功率 = 已绑定设备数 / 设备口径分母 = 2/3。
	if want := 2.0 / 3.0; rate.BindRate != want {
		t.Errorf("绑定成功率 = %v, 期望 %v（2 台设备 / 3 台在册）", rate.BindRate, want)
	}
	// 歧义率 = 歧义行数 / 行口径分母 = 1/5。
	if want := 0.2; rate.AmbiguousRate != want {
		t.Errorf("歧义率 = %v, 期望 %v（1 行 / 5 行）", rate.AmbiguousRate, want)
	}
	// 拒收率 = 拒收行数 / 行口径分母 = 2/5。
	if want := 0.4; rate.RejectRate != want {
		t.Errorf("拒收率 = %v, 期望 %v（2 行 / 5 行）", rate.RejectRate, want)
	}
	// 待绑定率与拒收率同源（同一批行）。
	if rate.PendingRate != rate.RejectRate {
		t.Errorf("待绑定率 %v ≠ 拒收率 %v", rate.PendingRate, rate.RejectRate)
	}
}

// TestBindingRateDenominatorsDifferWhenRowsOutnumberDevices 分母不相同时也不能串。
//
// 真实数据里行数远多于设备数（多天流水）。这时若绑定成功率误用行口径，
// 数字会小到离谱而不容易被发现 —— 所以专门造一个行数远大于设备数的例子。
func TestBindingRateDenominatorsDifferWhenRowsOutNumberDevices(t *testing.T) {
	led := rateLedger(map[string]string{"ZC-1": "在用", "ZC-2": "在用"})
	outcomes := []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-2", SourceDeviceAlias, rateTS),
	}
	rate := BuildBindingRateReport(led, outcomes).Overall
	if rate.RowDenominator != 5 || rate.DeviceDenominator != 2 {
		t.Fatalf("分母 = 设备 %d / 行 %d, 期望 2 / 5", rate.DeviceDenominator, rate.RowDenominator)
	}
	// 2/2 = 100%（设备口径），不是 2/5 = 40%（行口径）。
	if rate.BindRate != 1 {
		t.Errorf("绑定成功率 = %v, 期望 1（2 台设备 / 2 台在册设备）", rate.BindRate)
	}
}

// TestBindingRateBySource 按来源拆分：定位是哪家厂商的编码最乱。
func TestBindingRateBySource(t *testing.T) {
	led := rateLedger(map[string]string{"ZC-1": "在用", "ZC-2": "在用"})
	outcomes := []RowOutcome{
		outcome(ClassBound, "vendor_a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "vendor_a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassRejected, "vendor_b.csv", "VN-77", "", "", rateTS),
		outcome(ClassAmbiguous, "vendor_b.csv", "VN-78", "", "", rateTS),
		outcome(ClassAmbiguous, "vendor_b.csv", "VN-78", "", "", rateTS),
	}
	rep := BuildBindingRateReport(led, outcomes)
	if len(rep.BySource) != 2 {
		t.Fatalf("按来源拆分 = %d 个来源, 期望 2", len(rep.BySource))
	}
	// 排序确定：vendor_a 在前。
	a := rep.BySource[0]
	b := rep.BySource[1]
	if a.Source != "vendor_a.csv" || b.Source != "vendor_b.csv" {
		t.Fatalf("来源顺序 = %s / %s", a.Source, b.Source)
	}
	if a.RowDenominator != 2 || a.Counts.Bound.Rows != 2 || a.BoundDevices != 1 {
		t.Errorf("来源 a = 行 %d / 成功 %d / 设备 %d, 期望 2 / 2 / 1",
			a.RowDenominator, a.Counts.Bound.Rows, a.BoundDevices)
	}
	if a.RejectRate != 0 {
		t.Errorf("来源 a 拒收率 = %v, 期望 0", a.RejectRate)
	}
	if b.RowDenominator != 3 || b.Counts.Rejected.Rows != 1 || b.Counts.Ambiguous.Rows != 2 {
		t.Errorf("来源 b = 行 %d / 拒收 %d / 歧义 %d, 期望 3 / 1 / 2",
			b.RowDenominator, b.Counts.Rejected.Rows, b.Counts.Ambiguous.Rows)
	}
	if want := 1.0 / 3.0; b.RejectRate != want {
		t.Errorf("来源 b 拒收率 = %v, 期望 %v", b.RejectRate, want)
	}
	if want := 2.0 / 3.0; b.AmbiguousRate != want {
		t.Errorf("来源 b 歧义率 = %v, 期望 %v", b.AmbiguousRate, want)
	}
}

// TestBindingRateByDeviceKey 按台账资产编号拆分，含一条流水都没绑上的设备。
//
// 覆盖缺口是设备科最想看的一段：哪些设备这批数据完全没覆盖到。
func TestBindingRateByDeviceKey(t *testing.T) {
	led := rateLedger(map[string]string{
		"ZC-1": "在用", "ZC-2": "在用", "ZC-3": "在用", "ZC-9": "报废",
	})
	outcomes := []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-1", SourceManual, rateTS.Add(time.Hour)),
	}
	rep := BuildBindingRateReport(led, outcomes)
	if len(rep.ByDeviceKey) != 4 {
		t.Fatalf("按设备拆分 = %d 台, 期望 4（台账全部列出）", len(rep.ByDeviceKey))
	}
	d1 := rep.ByDeviceKey[0]
	if d1.AssetNo != "ZC-1" || d1.Rows != 2 {
		t.Errorf("ZC-1 = %s / %d 行, 期望 ZC-1 / 2 行", d1.AssetNo, d1.Rows)
	}
	if len(d1.VendorCodes) != 2 || d1.VendorCodes[0] != "VN-1" || d1.VendorCodes[1] != "VN-2" {
		t.Errorf("ZC-1 的厂商编号 = %v, 期望 [VN-1 VN-2]", d1.VendorCodes)
	}
	if len(d1.Sources) != 2 {
		t.Errorf("ZC-1 的绑定来源 = %v, 期望 2 个", d1.Sources)
	}
	// 时间范围。
	if !d1.FirstTS.Equal(rateTS) || !d1.LastTS.Equal(rateTS.Add(time.Hour)) {
		t.Errorf("ZC-1 时间范围 = %s ~ %s", d1.FirstTS, d1.LastTS)
	}

	uncovered := rep.UncoveredDevices()
	if len(uncovered) != 2 {
		t.Fatalf("覆盖缺口 = %d 台, 期望 2（ZC-2 与 ZC-3）", len(uncovered))
	}
	for _, d := range uncovered {
		if d.AssetNo == "ZC-9" {
			t.Error("已注销设备不该算覆盖缺口")
		}
	}
}

// TestBindingRateWindowAggregation 时间窗口径：窗外流水不计入。
func TestBindingRateWindowAggregation(t *testing.T) {
	led := rateLedger(map[string]string{"ZC-1": "在用"})
	may := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	june := time.Date(2025, 6, 2, 9, 30, 0, 0, time.UTC)
	outcomes := []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, may),
		outcome(ClassRejected, "a.csv", "VN-2", "", "", may),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, june),
	}
	rep := BuildBindingRateReport(led, outcomes)

	full := rep.Overall
	if full.RowDenominator != 3 || full.Counts.Rejected.Rows != 1 {
		t.Errorf("全量 = 行 %d / 拒收 %d, 期望 3 / 1", full.RowDenominator, full.Counts.Rejected.Rows)
	}

	// 只看 5 月窗。
	w := rep.Window(may.Add(-time.Hour), may.Add(time.Hour))
	if w.RowDenominator != 2 {
		t.Errorf("5 月窗行数 = %d, 期望 2", w.RowDenominator)
	}
	if w.Counts.Bound.Rows != 1 || w.Counts.Rejected.Rows != 1 {
		t.Errorf("5 月窗 = 成功 %d / 拒收 %d, 期望 1 / 1", w.Counts.Bound.Rows, w.Counts.Rejected.Rows)
	}
	if w.RejectRate != 0.5 {
		t.Errorf("5 月窗拒收率 = %v, 期望 0.5", w.RejectRate)
	}
	// 设备口径分母不随窗口变化 —— 台账在册设备数是存量。
	if w.DeviceDenominator != full.DeviceDenominator {
		t.Errorf("窗口口径的设备分母 = %d, 期望与全量一致 %d", w.DeviceDenominator, full.DeviceDenominator)
	}

	// 窗外窗口：什么都没有，分母为 0 时比率给 0 而不是 NaN。
	empty := rep.Window(may.Add(100*24*time.Hour), may.Add(200*24*time.Hour))
	if empty.RowDenominator != 0 {
		t.Errorf("空窗行数 = %d, 期望 0", empty.RowDenominator)
	}
	if empty.BindRate != 0 || empty.RejectRate != 0 {
		t.Errorf("空窗比率 = %v / %v, 期望 0 / 0（不是 NaN）", empty.BindRate, empty.RejectRate)
	}
}

// TestBindingRateDeterministic 同一份输入两次算，结果一致。
func TestBindingRateDeterministic(t *testing.T) {
	led := rateLedger(map[string]string{"ZC-1": "在用", "ZC-2": "在用"})
	outcomes := []RowOutcome{
		outcome(ClassBound, "b.csv", "VN-2", "ZC-2", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassRejected, "a.csv", "VN-9", "", "", rateTS),
	}
	first := BuildBindingRateReport(led, outcomes)
	second := BuildBindingRateReport(led, outcomes)
	if first.Overall != second.Overall {
		t.Errorf("两次计算的总体口径不一致:\n%+v\n%+v", first.Overall, second.Overall)
	}
	if len(first.BySource) != len(second.BySource) {
		t.Fatalf("两次的来源拆分条数不同: %d / %d", len(first.BySource), len(second.BySource))
	}
	for i := range first.BySource {
		if first.BySource[i] != second.BySource[i] {
			t.Errorf("来源 %d 两次结果不同: %+v / %+v", i, first.BySource[i], second.BySource[i])
		}
	}
	for i := range first.ByDeviceKey {
		if first.ByDeviceKey[i].AssetNo != second.ByDeviceKey[i].AssetNo ||
			first.ByDeviceKey[i].Rows != second.ByDeviceKey[i].Rows {
			t.Errorf("设备 %d 两次结果不同", i)
		}
	}
}

// TestBindingRateFromRealSample 真实样例数据跑出来的绑定率口径。
//
// 这是把上面的口径与真实投递目录里的数据对起来：471 行绑定成功、2 行拒收、
// 4 行歧义，台账 10 台里 1 台已注销不计入设备口径分母。
func TestBindingRateFromRealSample(t *testing.T) {
	led := loadLedger(t)
	fd, err := filedrop.ReadDir(sampleDir, "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	b := NewBinder(led)
	built := b.BuildFacts(fd.Rows)

	rep := BuildBindingRateReport(led, built.Outcomes)
	rate := rep.Overall

	if rate.RowDenominator != built.Stats.Bound+built.Stats.Unbound+built.Stats.Ambiguous+built.Stats.Invalid {
		t.Errorf("行口径分母 = %d, 与绑定统计逐项相加 %d 不一致", rate.RowDenominator,
			built.Stats.Bound+built.Stats.Unbound+built.Stats.Ambiguous+built.Stats.Invalid)
	}
	if rate.Counts.Bound.Rows != built.Stats.Bound {
		t.Errorf("成功行数 = %d, 期望 %d", rate.Counts.Bound.Rows, built.Stats.Bound)
	}
	if rate.Counts.Rejected.Rows != built.Stats.Unbound {
		t.Errorf("拒收行数 = %d, 期望 %d", rate.Counts.Rejected.Rows, built.Stats.Unbound)
	}
	if rate.Counts.Ambiguous.Rows != built.Stats.Ambiguous {
		t.Errorf("歧义行数 = %d, 期望 %d", rate.Counts.Ambiguous.Rows, built.Stats.Ambiguous)
	}
	if rate.Counts.Bound.Devices != built.Stats.BoundDevices {
		t.Errorf("已绑定设备数 = %d, 期望 %d", rate.Counts.Bound.Devices, built.Stats.BoundDevices)
	}
	// 台账 10 台，其中报废 1 台 → 设备口径分母 9。
	if rep.LedgerDevices != 10 || rep.RetiredDevices != 1 || rate.DeviceDenominator != 9 {
		t.Errorf("台账 %d 台 / 已注销 %d 台 / 设备分母 %d, 期望 10 / 1 / 9",
			rep.LedgerDevices, rep.RetiredDevices, rate.DeviceDenominator)
	}
	// 待绑定与拒收是同一批行：真实数据上也必须相等。
	if rate.Counts.Pending.Rows != rate.Counts.Rejected.Rows ||
		rate.Counts.Pending.Codes != rate.Counts.Rejected.Codes {
		t.Errorf("待绑定（%d 行 / %d 编号）与拒收（%d 行 / %d 编号）不是同一批行",
			rate.Counts.Pending.Rows, rate.Counts.Pending.Codes,
			rate.Counts.Rejected.Rows, rate.Counts.Rejected.Codes)
	}
	// 待绑定区真实条目数也要对得上。
	if rate.Counts.Pending.Codes != built.Stats.PendingCodes {
		t.Errorf("待绑定编号数 = %d, 期望 %d", rate.Counts.Pending.Codes, built.Stats.PendingCodes)
	}
	// 按来源拆分：真实数据只有一个来源。
	if len(rep.BySource) != 1 {
		t.Fatalf("来源拆分 = %d 条, 期望 1", len(rep.BySource))
	}
	if rep.BySource[0].RowDenominator != rate.RowDenominator {
		t.Errorf("来源行数 = %d, 期望与总体一致 %d", rep.BySource[0].RowDenominator, rate.RowDenominator)
	}
}

// TestSnapshotStoreSaveLoadList 日快照落库与列出。
func TestSnapshotStoreSaveLoadList(t *testing.T) {
	dir := t.TempDir()
	store := NewSnapshotStore(dir)

	led := rateLedger(map[string]string{"ZC-1": "在用"})
	rep := BuildBindingRateReport(led, []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
	})
	snap := SnapshotOf(rep, "2025-05-02", rateTS)
	if err := store.Save(snap); err != nil {
		t.Fatalf("落快照失败: %v", err)
	}
	if _, err := os.Stat(store.Path("2025-05-02")); err != nil {
		t.Fatalf("快照文件没落盘: %v", err)
	}
	// 同日再落一次是覆盖，不留半截文件。
	if err := store.Save(snap); err != nil {
		t.Fatalf("同日覆盖失败: %v", err)
	}
	if _, err := os.Stat(store.Path("2025-05-02") + ".tmp"); err == nil {
		t.Error("留下了 .tmp 半截文件")
	}

	loaded, err := store.Load("2025-05-02")
	if err != nil {
		t.Fatalf("读快照失败: %v", err)
	}
	if loaded.Date != "2025-05-02" || loaded.Rate.Counts.Bound.Devices != 1 {
		t.Errorf("读回的快照 = %+v", loaded)
	}

	dates, err := store.List()
	if err != nil {
		t.Fatalf("列快照失败: %v", err)
	}
	if len(dates) != 1 || dates[0] != "2025-05-02" {
		t.Errorf("快照日期列表 = %v, 期望 [2025-05-02]", dates)
	}
}

// TestSnapshotStoreCompare 两个快照对比：这周有没有上来。
func TestSnapshotStoreCompare(t *testing.T) {
	dir := t.TempDir()
	store := NewSnapshotStore(dir)

	led := rateLedger(map[string]string{"ZC-1": "在用", "ZC-2": "在用", "ZC-3": "在用", "ZC-4": "在用"})
	// 上周：两台绑上、两台没绑上 → 成功率 50%。
	lastWeek := BuildBindingRateReport(led, []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-2", SourceDeviceAlias, rateTS),
		outcome(ClassRejected, "a.csv", "VN-9", "", "", rateTS),
	})
	// 这周：补完映射后三台绑上、还剩一台 → 成功率 75%。
	thisWeek := BuildBindingRateReport(led, []RowOutcome{
		outcome(ClassBound, "a.csv", "VN-1", "ZC-1", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-2", "ZC-2", SourceDeviceAlias, rateTS),
		outcome(ClassBound, "a.csv", "VN-3", "ZC-3", SourceManual, rateTS),
	})
	if err := store.Save(SnapshotOf(lastWeek, "2025-05-02", rateTS)); err != nil {
		t.Fatalf("落上周快照失败: %v", err)
	}
	if err := store.Save(SnapshotOf(thisWeek, "2025-05-09", rateTS.Add(7*24*time.Hour))); err != nil {
		t.Fatalf("落本周快照失败: %v", err)
	}

	delta, err := store.Compare("2025-05-02", "2025-05-09")
	if err != nil {
		t.Fatalf("对比失败: %v", err)
	}
	if want := 0.25; delta.BindRateDelta != want {
		t.Errorf("绑定成功率变化 = %v, 期望 %v（50%% → 75%%）", delta.BindRateDelta, want)
	}
	if delta.BoundDevicesDelta != 1 {
		t.Errorf("已绑定设备数变化 = %d, 期望 1", delta.BoundDevicesDelta)
	}
	if delta.RejectedCodesDelta != -1 {
		t.Errorf("拒收编号数变化 = %d, 期望 -1", delta.RejectedCodesDelta)
	}
	if delta.From != "2025-05-02" || delta.To != "2025-05-09" {
		t.Errorf("对比区间 = %s → %s", delta.From, delta.To)
	}
}

// TestSnapshotStoreErrors 快照的失败路径：日期不对、文件不存在、文件损坏。
func TestSnapshotStoreErrors(t *testing.T) {
	dir := t.TempDir()
	store := NewSnapshotStore(dir)

	// 日期格式不对。
	if err := store.Save(BindingRateSnapshot{Date: "05/02/2025"}); err == nil {
		t.Error("非法日期应报错")
	}
	// 日期为空。
	if err := store.Save(BindingRateSnapshot{}); err == nil {
		t.Error("空日期应报错")
	}
	// 读不存在的日期。
	if _, err := store.Load("2025-05-02"); err == nil {
		t.Error("读不存在的快照应报错")
	}
	// 文件损坏。
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "binding-rate-2025-05-02.json"),
		[]byte("{ 这不是 JSON"), 0o644); err != nil {
		t.Fatalf("写坏文件失败: %v", err)
	}
	if _, err := store.Load("2025-05-02"); err == nil {
		t.Error("文件损坏应报错")
	}
	// 目录还不存在时 List 不算错误。
	if _, err := NewSnapshotStore(filepath.Join(dir, "none")).List(); err != nil {
		t.Errorf("目录不存在时 List 应返回空列表而非错误: %v", err)
	}
}

// TestRatioZeroDenominator 分母为 0 时给 0，不给 NaN。
func TestRatioZeroDenominator(t *testing.T) {
	if got := ratio(1, 0); got != 0 {
		t.Errorf("ratio(1,0) = %v, 期望 0", got)
	}
	if got := ratio(0, 0); got != 0 {
		t.Errorf("ratio(0,0) = %v, 期望 0", got)
	}
}
