package baseline

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
)

// compareFact 造一条使用量事实行（测试用）。
func compareFact(asset, day string, value float64, line int) ingest.FactRow {
	return fact(asset, day, value, line)
}

// compareOptionsFor 三基线横向对比的缺省参数（30 天窗口，评估时点 2025-06-30）。
func compareOptionsFor(t *testing.T, ledger *entity.Ledger, excluded map[string]bool) CompareOptions {
	t.Helper()
	opts := DefaultCompareOptions()
	opts.Self.WindowDays = 30
	opts.Self.EvalTime = time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC)
	opts.Self.Threshold = 0.3
	opts.Peer.Options = opts.Self
	opts.Peer.Cohort = NewLedgerCohorts(ledger, excluded)
	opts.Peer.MinPoolSize = DefaultPeerMinPool
	opts.Rolling.Options = opts.Self
	opts.Rolling.WindowCount = DefaultRollingWindowCount
	opts.MinCoverageDays = 25
	return opts
}

// compareByAsset 按资产编号取一台设备的对照结果。
func compareByAsset(t *testing.T, devs []CompareDevice, asset string) CompareDevice {
	t.Helper()
	for _, d := range devs {
		if d.AssetNo == asset {
			return d
		}
	}
	t.Fatalf("对照结果里没有设备 %s", asset)
	return CompareDevice{}
}

// TestCompareDetectsOppositeConclusions 横向参照比纵向参照更狠的那一类分歧。
//
// 场景：同型号同科室三台机器，P1/P2 天天满负荷（20 台次 / 天），P3 只有
// 1 台次 / 天且一直如此。
//
// 自身同期基线：P3 拿自己的上一段比，基线也是 1 → 阈值线 0.3 → 比不出来，
// 判「不闲置」。
// 同类设备同期基线：参照值 = 中位数(20, 20) = 20 → 阈值线 6 → 1 < 6 → 判闲置。
//
// 同一台机器两个结论，这就是设备科争不出结果的那类分歧。
func TestCompareDetectsOppositeConclusions(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{{"ZC-P1", 20}, {"ZC-P2", 20}, {"ZC-P3", 1}} {
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}

	devs := CompareAll(facts, opts)
	p3 := compareByAsset(t, devs, "ZC-P3")
	if p3.Self.Conclusion != CompareConclusionNotIdle {
		t.Fatalf("P3 自身同期基线应判不闲置，实际 %s", p3.Self.Conclusion)
	}
	if p3.Peer.Conclusion != CompareConclusionIdle {
		t.Fatalf("P3 同类设备同期基线应判闲置，实际 %s", p3.Peer.Conclusion)
	}
	if !p3.Opposite {
		t.Fatalf("P3 的两种基线结论相反，对照表必须标出来")
	}
	if len(p3.OppositePairs) != 1 {
		t.Fatalf("P3 应恰有一对相反算法对，实际 %d", len(p3.OppositePairs))
	}
	pair := p3.OppositePairs[0]
	if pair.From != AlgorithmSelfPrevWindow || pair.To != AlgorithmPeerWindow {
		t.Fatalf("相反算法对应为 self↔peer，实际 %s↔%s", pair.From, pair.To)
	}
	// 规范顺序里 self 在前：self 判不闲置、peer 判闲置 → 「该不该用」。
	if pair.Type != OppositeTypeShouldNotIdle {
		t.Fatalf("相反类型应为 %s，实际 %s", OppositeTypeShouldNotIdle, pair.Type)
	}
	// 参照值：中位数(20, 20) = 20。
	if p3.Peer.BaselineDailyAvg != 20 {
		t.Fatalf("P3 同类设备基线日均应为 20，实际 %v", p3.Peer.BaselineDailyAvg)
	}
	if p3.Peer.ThresholdLine != 6 {
		t.Fatalf("P3 阈值线应为 6，实际 %v", p3.Peer.ThresholdLine)
	}

	// 同池里天天在用的那台：两种口径结论一致，不算相反。
	p1 := compareByAsset(t, devs, "ZC-P1")
	if p1.Opposite {
		t.Fatalf("P1 两种口径结论一致，不该标成相反")
	}
}

// TestCompareDetectsShouldIdleDirection 纵向参照比横向参照更狠的那一类分歧。
//
// 场景：P1 上一段满负荷（100 台次 / 天）、最近掉到 1；同池的 P2 / P3 一直
// 只有 1 台次 / 天。
//
// 自身同期基线：基线 100 → 阈值线 30 → 近期 1 < 30 → 判闲置。
// 同类设备同期基线：参照值 = 中位数(1, 1) = 1 → 阈值线 0.3 → 1 > 0.3 → 判不闲置。
func TestCompareDetectsShouldIdleDirection(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{{"ZC-P1", 1}, {"ZC-P2", 1}, {"ZC-P3", 1}} {
			// P1 在 6 月之前满负荷。
			if a.asset == "ZC-P1" && d < "2025-06-01" {
				a.value = 100
			}
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}

	devs := CompareAll(facts, opts)
	p1 := compareByAsset(t, devs, "ZC-P1")
	if p1.Self.Conclusion != CompareConclusionIdle {
		t.Fatalf("P1 自身同期基线应判闲置，实际 %s", p1.Self.Conclusion)
	}
	if p1.Peer.Conclusion != CompareConclusionNotIdle {
		t.Fatalf("P1 同类设备同期基线应判不闲置，实际 %s", p1.Peer.Conclusion)
	}
	if len(p1.OppositePairs) != 1 {
		t.Fatalf("P1 应恰有一对相反算法对，实际 %d", len(p1.OppositePairs))
	}
	if p1.OppositePairs[0].Type != OppositeTypeShouldIdle {
		t.Fatalf("相反类型应为 %s，实际 %s", OppositeTypeShouldIdle, p1.OppositePairs[0].Type)
	}
}

// TestCompareInsufficientDataIsNotOpposite 「数据不全」不参与相反判定。
//
// 拿不出参照系与算出了不同的答案不是一回事：把「池为空」当成口径分歧，
// 主管会以为参照系选错了，其实是没数据。
func TestCompareInsufficientDataIsNotOpposite(t *testing.T) {
	ledger := peerLedger(peerAsset{No: "ZC-P1", Model: "US-9", Dept: "1002"})
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	for i, d := range days("2025-06-01", 30) {
		facts = append(facts, compareFact("ZC-P1", d, 5, i+1))
	}
	devs := CompareAll(facts, opts)
	p1 := compareByAsset(t, devs, "ZC-P1")
	if p1.Peer.Conclusion != CompareConclusionInsufficientData {
		t.Fatalf("独占一池时同类设备基线应判数据不全，实际 %s", p1.Peer.Conclusion)
	}
	if p1.Opposite {
		t.Fatalf("数据不全不参与相反判定")
	}
	if p1.Peer.Reason == "" {
		t.Fatalf("数据不全必须带原因说明")
	}
}

// TestCompareCoverageGapIsInsufficientData 近期窗口采集不足 → 数据不全。
func TestCompareCoverageGapIsInsufficientData(t *testing.T) {
	ledger := peerLedger(peerAsset{No: "ZC-P1", Model: "US-9", Dept: "1002"})
	opts := compareOptionsFor(t, ledger, nil)
	opts.MinCoverageDays = 25

	var facts []ingest.FactRow
	for i, d := range days("2025-06-01", 10) {
		facts = append(facts, compareFact("ZC-P1", d, 5, i+1))
	}
	devs := CompareAll(facts, opts)
	p1 := compareByAsset(t, devs, "ZC-P1")
	if p1.Self.Conclusion != CompareConclusionInsufficientData {
		t.Fatalf("采集不足时自身同期基线应判数据不全，实际 %s", p1.Self.Conclusion)
	}
	if p1.Self.Usable {
		t.Fatalf("采集不足时基线应标成不可用")
	}
}

// TestCompareThreeAlgorithmsShareSameWindow 三种基线共用同一段近期窗口。
//
// 窗口不一样时对比出来的差异就不是「参照系分歧」，而是「窗口分歧」，
// 两件事混在一张表里就裁定不了。
func TestCompareThreeAlgorithmsShareSameWindow(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	for i, d := range days("2025-06-01", 30) {
		facts = append(facts, compareFact("ZC-P1", d, 10, i+1))
		facts = append(facts, compareFact("ZC-P2", d, 10, i+30))
	}
	devs := CompareAll(facts, opts)
	p1 := compareByAsset(t, devs, "ZC-P1")
	if p1.WindowStart != "2025-06-01" || p1.WindowEnd != "2025-06-30" {
		t.Fatalf("近期窗口应为 2025-06-01~2025-06-30，实际 %s~%s", p1.WindowStart, p1.WindowEnd)
	}
	if p1.Self.RecentAvg != p1.Peer.RecentAvg || p1.Self.RecentAvg != p1.Rolling.RecentAvg {
		t.Fatalf("三种基线的近期日均应一致，实际 %v / %v / %v",
			p1.Self.RecentAvg, p1.Peer.RecentAvg, p1.Rolling.RecentAvg)
	}
}

// TestCompareDeterministic 同一份输入两次算出来的结果逐字段一致。
//
// 输入顺序打乱也不能改变结果 —— 浮点加法不满足结合律，排序固定了，
// 累加顺序才固定。
func TestCompareDeterministic(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{{"ZC-P1", 20}, {"ZC-P2", 20}, {"ZC-P3", 1}} {
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}

	first := CompareAll(facts, opts)
	second := CompareAll(facts, opts)
	assertCompareEqual(t, first, second)

	// 打乱输入顺序：结果必须一模一样。
	shuffled := append([]ingest.FactRow(nil), facts...)
	for i := len(shuffled) - 1; i > 0; i-- {
		j := (i * 7) % (i + 1)
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	third := CompareAll(shuffled, opts)
	assertCompareEqual(t, first, third)
}

// assertCompareEqual 断言两份对照结果逐字段相等。
func assertCompareEqual(t *testing.T, a, b []CompareDevice) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("对照结果台数不同：%d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].AssetNo != b[i].AssetNo {
			t.Fatalf("第 %d 行资产编号不同：%s vs %s", i, a[i].AssetNo, b[i].AssetNo)
		}
		if a[i].Opposite != b[i].Opposite {
			t.Fatalf("%s 相反标记不同", a[i].AssetNo)
		}
		if a[i].Self != b[i].Self || a[i].Peer != b[i].Peer || a[i].Rolling != b[i].Rolling {
			t.Fatalf("%s 三列数值或结论不同", a[i].AssetNo)
		}
		if len(a[i].OppositePairs) != len(b[i].OppositePairs) {
			t.Fatalf("%s 相反算法对条数不同", a[i].AssetNo)
		}
	}
}

// TestCompareWriteCSVIsByteIdentical 同一份输入两次写出来的 CSV 逐字节一致。
//
// 这张表要进评审材料 —— 两次导出对不上，材料就引不动。
func TestCompareWriteCSVIsByteIdentical(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{{"ZC-P1", 20}, {"ZC-P2", 20}, {"ZC-P3", 1}} {
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}
	devs := CompareAll(facts, opts)

	dir := t.TempDir()
	p1 := filepath.Join(dir, "a.csv")
	p2 := filepath.Join(dir, "b.csv")
	if err := WriteCompareCSV(p1, devs); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	if err := WriteCompareCSV(p2, devs); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	b1, err := os.ReadFile(p1)
	if err != nil {
		t.Fatalf("读 CSV: %v", err)
	}
	b2, err := os.ReadFile(p2)
	if err != nil {
		t.Fatalf("读 CSV: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("两次导出的 CSV 不是逐字节一致")
	}
}

// TestCompareCSVColumns 对比表的列与行内容。
func TestCompareCSVColumns(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{{"ZC-P1", 20}, {"ZC-P2", 20}, {"ZC-P3", 1}} {
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}
	devs := CompareAll(facts, opts)

	path := filepath.Join(t.TempDir(), "compare.csv")
	if err := WriteCompareCSV(path, devs); err != nil {
		t.Fatalf("写 CSV: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("打开 CSV: %v", err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("读 CSV: %v", err)
	}
	if len(rows) != len(devs)+1 {
		t.Fatalf("CSV 行数应为 %d（表头 + 每台一行），实际 %d", len(devs)+1, len(rows))
	}
	header := rows[0]
	for i, want := range CompareCSVHeader {
		if header[i] != want {
			t.Fatalf("第 %d 列表头应为 %s，实际 %s", i, want, header[i])
		}
	}
	// 行序按资产编号升序。
	for i := 2; i < len(rows); i++ {
		if rows[i][1] <= rows[i-1][1] {
			t.Fatalf("第 %d 行资产编号未升序：%s <= %s", i, rows[i][1], rows[i-1][1])
		}
	}
	// P3 那一行必须带相反标记与算法对。
	var p3 []string
	for _, r := range rows[1:] {
		if r[1] == "ZC-P3" {
			p3 = r
		}
	}
	if p3 == nil {
		t.Fatalf("CSV 里没有 ZC-P3 那一行")
	}
	if p3[17] != "true" {
		t.Fatalf("ZC-P3 的 conclusions_opposite 应为 true，实际 %s", p3[17])
	}
	if p3[18] != AlgorithmSelfPrevWindow+"↔"+AlgorithmPeerWindow {
		t.Fatalf("ZC-P3 的 opposite_pairs 应为 self↔peer，实际 %s", p3[18])
	}
	if p3[19] != OppositeTypeShouldNotIdle {
		t.Fatalf("ZC-P3 的 opposite_types 应为 %s，实际 %s", OppositeTypeShouldNotIdle, p3[19])
	}
}

// TestCompareWriteJSONIsByteIdenticalAndCarriesNoWallClock JSON 版本逐字节一致，
// 且不带生成时间 —— 墙钟时间戳会让「可复现」失效。
func TestCompareWriteJSONIsByteIdenticalAndCarriesNoWallClock(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	for i, d := range days("2025-06-01", 30) {
		facts = append(facts, compareFact("ZC-P1", d, 10, i+1))
		facts = append(facts, compareFact("ZC-P2", d, 12, i+30))
	}
	devs := CompareAll(facts, opts)
	summary := BuildCompareSummary(devs, opts, time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC))

	dir := t.TempDir()
	p1 := filepath.Join(dir, "a.json")
	p2 := filepath.Join(dir, "b.json")
	if err := WriteCompareJSON(p1, summary); err != nil {
		t.Fatalf("写 JSON: %v", err)
	}
	if err := WriteCompareJSON(p2, summary); err != nil {
		t.Fatalf("写 JSON: %v", err)
	}
	b1, _ := os.ReadFile(p1)
	b2, _ := os.ReadFile(p2)
	if string(b1) != string(b2) {
		t.Fatalf("两次写出的 JSON 不是逐字节一致")
	}

	var decoded CompareSummary
	if err := json.Unmarshal(b1, &decoded); err != nil {
		t.Fatalf("解析 JSON: %v", err)
	}
	if decoded.EvalTime != "2025-06-30T12:00:00Z" {
		t.Fatalf("评估时点应原样落盘，实际 %s", decoded.EvalTime)
	}
	if decoded.Stats.Devices != len(devs) {
		t.Fatalf("统计里的设备台数应为 %d，实际 %d", len(devs), decoded.Stats.Devices)
	}
	// 不允许出现墙钟时间字段。
	for _, banned := range []string{"generated_at", "created_at", "timestamp"} {
		if strings.Contains(string(b1), banned) {
			t.Fatalf("JSON 里出现了生成时间字段 %s —— 落盘必须可复现", banned)
		}
	}
}

// TestSummarizeCompareCounts 相反统计：设备台数、按算法对、按相反类型。
//
// 造两个设备池，各自造出一种相反方向：
// 池 A（DR-500@1001）：P1 五月满负荷、六月掉到 1，同池 P2/P3 一直 1
//
//	→ P1 自身同期判闲置、同类设备同期判不闲置（「该用不该」）。
//
// 池 B（CT-64@1003）：P4 一直 1，同池 P5/P6 一直 20
//
//	→ P4 自身同期判不闲置、同类设备同期判闲置（「不该该用」）。
func TestSummarizeCompareCounts(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-P1", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P2", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P3", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-P4", Model: "CT-64", Dept: "1003"},
		peerAsset{No: "ZC-P5", Model: "CT-64", Dept: "1003"},
		peerAsset{No: "ZC-P6", Model: "CT-64", Dept: "1003"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-05-01", 61) {
		for _, a := range []struct {
			asset string
			value float64
		}{
			{"ZC-P1", 1}, {"ZC-P2", 1}, {"ZC-P3", 1},
			{"ZC-P4", 1}, {"ZC-P5", 20}, {"ZC-P6", 20},
		} {
			// P1 五月满负荷，六月掉到 1。
			if a.asset == "ZC-P1" && d < "2025-06-01" {
				a.value = 100
			}
			line++
			facts = append(facts, compareFact(a.asset, d, a.value, line))
		}
	}

	devs := CompareAll(facts, opts)
	stats := SummarizeCompare(devs)
	if stats.Devices != 6 {
		t.Fatalf("参与对比的设备应为 6 台，实际 %d", stats.Devices)
	}
	if stats.OppositeDevices != 2 {
		t.Fatalf("结论相反的设备应为 2 台，实际 %d", stats.OppositeDevices)
	}
	if stats.OppositeByPair[AlgorithmSelfPrevWindow+"↔"+AlgorithmPeerWindow] != 2 {
		t.Fatalf("self↔peer 相反的设备应为 2 台，实际 %d",
			stats.OppositeByPair[AlgorithmSelfPrevWindow+"↔"+AlgorithmPeerWindow])
	}
	if stats.OppositeDevicesByType[OppositeTypeShouldIdle] != 1 {
		t.Fatalf("「该用不该」应有 1 台，实际 %d", stats.OppositeDevicesByType[OppositeTypeShouldIdle])
	}
	if stats.OppositeDevicesByType[OppositeTypeShouldNotIdle] != 1 {
		t.Fatalf("「该不该用」应有 1 台，实际 %d", stats.OppositeDevicesByType[OppositeTypeShouldNotIdle])
	}
	// 每种算法的三种结论计数之和 = 设备总数。
	for algo, counts := range stats.ConclusionByAlgorithm {
		sum := counts[CompareConclusionIdle] + counts[CompareConclusionNotIdle] + counts[CompareConclusionInsufficientData]
		if sum != stats.Devices {
			t.Fatalf("%s 的结论计数之和 %d != 设备总数 %d", algo, sum, stats.Devices)
		}
	}
}

// TestCompareAllDevicesSorted 结果按资产编号升序。
func TestCompareAllDevicesSorted(t *testing.T) {
	ledger := peerLedger(
		peerAsset{No: "ZC-C", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-A", Model: "DR-500", Dept: "1001"},
		peerAsset{No: "ZC-B", Model: "DR-500", Dept: "1001"},
	)
	opts := compareOptionsFor(t, ledger, nil)

	var facts []ingest.FactRow
	line := 0
	for _, d := range days("2025-06-01", 30) {
		for _, a := range []string{"ZC-C", "ZC-A", "ZC-B"} {
			line++
			facts = append(facts, compareFact(a, d, 10, line))
		}
	}
	devs := CompareAll(facts, opts)
	for i := 1; i < len(devs); i++ {
		if devs[i-1].AssetNo >= devs[i].AssetNo {
			t.Fatalf("结果未按资产编号升序：%s >= %s", devs[i-1].AssetNo, devs[i].AssetNo)
		}
	}
}
