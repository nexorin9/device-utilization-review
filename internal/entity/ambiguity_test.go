package entity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// usageRowAt 造一行带指定时间的厂商流水。
func usageRowAt(line int, vendorCode, ts string) ingest.RawRow {
	return ingest.RawRow{
		Source: "vendor_usage.csv",
		Line:   line,
		Fields: map[string]string{
			ingest.ColAssetNo:   vendorCode,
			ingest.ColCheckTime: ts,
			ingest.ColItemCode:  "IMG-DR",
			ingest.ColQuantity:  "6",
		},
		RawLine: vendorCode + "," + ts + ",IMG-DR,6",
	}
}

// aliasLedger 造一台或几台共享同一个厂商别名的台账（用于制造歧义）。
func aliasLedger(alias string, assetNos ...string) *Ledger {
	rows := make([]ingest.RawRow, 0, len(assetNos))
	for i, no := range assetNos {
		rows = append(rows, ingest.RawRow{
			Source: "ledger.csv",
			Line:   i + 1,
			Fields: map[string]string{
				ingest.ColAssetNo:     no,
				ingest.ColName:        "设备" + no,
				ingest.ColDeptCode:    "1001",
				ingest.ColDeviceAlias: alias,
			},
		})
	}
	return LedgerFromRawRows(rows)
}

// TestRejectedRowNotBoundAndCounted 命中 0 条 → 拒收计数 +1，且不并入任何设备。
//
// 这是本任务的第一条硬规则：找不到对应机器的行不进任何设备，但也不能丢 ——
// 它要留在拒收计数里，等信息科补映射。
func TestRejectedRowNotBoundAndCounted(t *testing.T) {
	b := NewBinder(loadLedger(t))
	res := b.BuildFacts([]ingest.RawRow{usageRow(101, "VN-7777")})

	if res.Stats.Unbound != 1 {
		t.Fatalf("拒收行数 = %d, 期望 1", res.Stats.Unbound)
	}
	if res.Rejects.Total() != 1 {
		t.Fatalf("拒收计数 = %d, 期望 1", res.Rejects.Total())
	}
	if res.Rejects.Codes() != 1 {
		t.Fatalf("拒收编号数 = %d, 期望 1", res.Rejects.Codes())
	}
	if len(res.Facts) != 0 {
		t.Fatalf("拒收行不应进入事实行，实际 %d 行", len(res.Facts))
	}
	for _, f := range res.Facts {
		if f.EntityKey == "VN-7777" {
			t.Error("拒收行被并进了设备")
		}
	}
	// 拒收的编号要进待绑定区等人确认，不是凭空消失。
	if res.Stats.PendingCodes != 1 {
		t.Fatalf("待绑定编号数 = %d, 期望 1", res.Stats.PendingCodes)
	}
}

// TestRejectCounterGroupedBySourceAndKey 拒收计数按来源与设备键分组。
//
// 两个口径分开：按行计与按编号计说的不是一回事；同一编号从两个来源进来
// 也要分开算 —— 一家厂商的编号错位不该牵连另一家。
func TestRejectCounterGroupedBySourceAndKey(t *testing.T) {
	c := NewRejectCounter()
	ts := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	c.Add("vendor_usage.csv", "VN-7777", ts, "台账别名与显式映射表里都没有这个厂商编号")
	c.Add("vendor_usage.csv", "VN-7777", ts, "台账别名与显式映射表里都没有这个厂商编号")
	c.Add("vendor_usage.csv", "VN-8888", ts, "台账别名与显式映射表里都没有这个厂商编号")
	c.Add("device_gateway", "VN-7777", ts, "台账别名与显式映射表里都没有这个厂商编号")

	if got := c.Total(); got != 4 {
		t.Errorf("拒收行数 = %d, 期望 4", got)
	}
	if got := c.Codes(); got != 3 {
		t.Errorf("拒收分组数 = %d, 期望 3（来源 × 设备键）", got)
	}
	groups := c.Groups()
	if len(groups) != 3 {
		t.Fatalf("分组数 = %d, 期望 3", len(groups))
	}
	// 排序确定：先按来源，再按设备键。
	if groups[0].Source != "device_gateway" || groups[0].EntityKey != "VN-7777" {
		t.Errorf("第 1 组 = %s/%s, 期望 device_gateway/VN-7777", groups[0].Source, groups[0].EntityKey)
	}
	if groups[1].Source != "vendor_usage.csv" || groups[1].EntityKey != "VN-7777" {
		t.Errorf("第 2 组 = %s/%s, 期望 vendor_usage.csv/VN-7777", groups[1].Source, groups[1].EntityKey)
	}
	if groups[1].Rows != 2 {
		t.Errorf("VN-7777 拒收行数 = %d, 期望 2", groups[1].Rows)
	}
	// 原因去重：同一原因不重复列。
	if len(groups[1].Reasons) != 1 {
		t.Errorf("原因条数 = %d, 期望 1（去重）", len(groups[1].Reasons))
	}
	bySource := c.BySource()
	if len(bySource) != 2 {
		t.Fatalf("按来源聚合 = %d 组, 期望 2", len(bySource))
	}
	if bySource[0].Source != "device_gateway" || bySource[0].Rows != 1 || bySource[0].Codes != 1 {
		t.Errorf("device_gateway 聚合 = %+v", bySource[0])
	}
	if bySource[1].Source != "vendor_usage.csv" || bySource[1].Rows != 3 || bySource[1].Codes != 2 {
		t.Errorf("vendor_usage.csv 聚合 = %+v", bySource[1])
	}
}

// TestRejectCounterWindowAggregation 拒收计数可按时间窗聚合。
//
// 时间窗按流水的事实时间算，不是按处理时刻：厂商补传三个月前的流水时，
// 窗口要落在流水发生的那一段。
func TestRejectCounterWindowAggregation(t *testing.T) {
	c := NewRejectCounter()
	may := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	jun := time.Date(2025, 6, 10, 9, 30, 0, 0, time.UTC)
	c.Add("vendor_usage.csv", "VN-7777", may, "对不上台账")
	c.Add("vendor_usage.csv", "VN-7777", jun, "对不上台账")

	win := c.Window(may, jun)
	if len(win) != 1 {
		t.Fatalf("窗内分组数 = %d, 期望 1", len(win))
	}
	if win[0].Rows != 2 {
		t.Errorf("窗内行数 = %d, 期望 2", win[0].Rows)
	}
	if !win[0].FirstTS.Equal(may) || !win[0].LastTS.Equal(jun) {
		t.Errorf("窗内时间范围 = %v ~ %v, 期望 %v ~ %v", win[0].FirstTS, win[0].LastTS, may, jun)
	}
	// 只覆盖 5 月的窗口：6 月那行不算在内。
	only := c.Window(may, may.Add(24*time.Hour))
	if len(only) != 1 {
		t.Fatalf("窄窗分组数 = %d, 期望 1", len(only))
	}
	if only[0].Rows != 1 {
		t.Errorf("窄窗行数 = %d, 期望 1", only[0].Rows)
	}
	if got := c.WindowTotal(jun, jun.Add(24*time.Hour)); got != 1 {
		t.Errorf("6 月窗内行数 = %d, 期望 1", got)
	}
	// 空窗口没有分组。
	if got := c.Window(may.AddDate(1, 0, 0), may.AddDate(1, 0, 0).Add(24*time.Hour)); len(got) != 0 {
		t.Errorf("空窗分组数 = %d, 期望 0", len(got))
	}
}

// TestAmbiguousTwoCandidatesQueuedNotBound 命中 2 条 → 进歧义队列，且不并入任何设备。
//
// VN-9100 同时是 ZC-2021-0188（在用）与 ZC-2020-0051（报废）的台账别名。
// 确认之前，这批流水既不属于前者也不属于后者。
func TestAmbiguousTwoCandidatesQueuedNotBound(t *testing.T) {
	b := NewBinder(loadLedger(t))
	res := b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100"), usageRow(202, "VN-9100")})

	if res.Stats.Ambiguous != 2 {
		t.Fatalf("歧义行数 = %d, 期望 2", res.Stats.Ambiguous)
	}
	if len(res.Facts) != 0 {
		t.Fatalf("歧义行不应进入事实行，实际 %d 行", len(res.Facts))
	}
	if res.Queue.Codes() != 1 {
		t.Fatalf("歧义队列编号数 = %d, 期望 1", res.Queue.Codes())
	}
	if res.Queue.Rows() != 2 {
		t.Fatalf("歧义队列行数 = %d, 期望 2", res.Queue.Rows())
	}
	entry, ok := res.Queue.Entry("VN-9100")
	if !ok {
		t.Fatal("歧义队列里找不到 VN-9100")
	}
	if len(entry.Candidates) != 2 {
		t.Fatalf("候选数 = %d, 期望 2", len(entry.Candidates))
	}
	if entry.RowCount != 2 {
		t.Errorf("条目行数 = %d, 期望 2", entry.RowCount)
	}
	if len(entry.RowRefs) != 2 {
		t.Fatalf("证据行数 = %d, 期望 2", len(entry.RowRefs))
	}
	if entry.RowRefs[0].Line != 201 || entry.RowRefs[1].Line != 202 {
		t.Errorf("证据行号 = %d/%d, 期望 201/202", entry.RowRefs[0].Line, entry.RowRefs[1].Line)
	}
	// 队列条目带全部候选与候选理由 —— 裁决的人要看得懂为什么是这几台。
	for _, c := range entry.Candidates {
		if c.Reason == "" {
			t.Errorf("候选 %s 缺候选理由", c.Asset.AssetNo)
		}
		if c.MatchedBy != MatchAlias {
			t.Errorf("候选 %s 命中路径 = %q, 期望 %q", c.Asset.AssetNo, c.MatchedBy, MatchAlias)
		}
		if !strings.Contains(c.Reason, "VN-9100") {
			t.Errorf("候选 %s 理由应点名命中的别名，实际 %q", c.Asset.AssetNo, c.Reason)
		}
	}
	// 已注销的候选不剔除 —— 「一个编号对两台机器，其中一台已报废」本身
	// 就是歧义的重要信号。
	var found bool
	for _, c := range entry.Candidates {
		if c.Asset.AssetNo == "ZC-2020-0051" {
			found = true
		}
	}
	if !found {
		t.Error("已注销设备应留在候选里，不替人做决定")
	}
}

// TestAmbiguousThreeCandidatesQueuedNotBound 命中 3 条 → 同样进歧义队列，不并入。
func TestAmbiguousThreeCandidatesQueuedNotBound(t *testing.T) {
	b := NewBinder(aliasLedger("VN-3333", "ZC-A1", "ZC-A2", "ZC-A3"))
	res := b.BuildFacts([]ingest.RawRow{usageRow(301, "VN-3333")})

	if res.Stats.Ambiguous != 1 {
		t.Fatalf("歧义行数 = %d, 期望 1", res.Stats.Ambiguous)
	}
	if len(res.Facts) != 0 {
		t.Fatalf("歧义行不应进入事实行，实际 %d 行", len(res.Facts))
	}
	entry, ok := res.Queue.Entry("VN-3333")
	if !ok {
		t.Fatal("歧义队列里找不到 VN-3333")
	}
	if len(entry.Candidates) != 3 {
		t.Fatalf("候选数 = %d, 期望 3", len(entry.Candidates))
	}
	if entry.Reason == "" {
		t.Error("歧义条目应说明为什么进队列")
	}
	if !strings.Contains(entry.Reason, "人工裁决") {
		t.Errorf("歧义原因应点名人工裁决，实际 %q", entry.Reason)
	}
}

// TestAdjudicateMergesRowsAndRecordsAdjudicator 裁决后并入，且记录裁决人与裁决时间。
func TestAdjudicateMergesRowsAndRecordsAdjudicator(t *testing.T) {
	at := fixedNow.Add(2 * time.Hour)
	b := NewBinderWith(loadLedger(t), BinderOptions{Now: func() time.Time { return at }})
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100"), usageRow(202, "VN-9100")})

	adj, facts, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 李工", "现场核对铭牌")
	if err != nil {
		t.Fatalf("裁决失败: %v", err)
	}
	if adj.AssetNo != "ZC-2021-0188" {
		t.Errorf("裁决到 %q, 期望 ZC-2021-0188", adj.AssetNo)
	}
	if adj.By != "设备科 李工" {
		t.Errorf("裁决人 = %q, 期望 设备科 李工", adj.By)
	}
	if !adj.At.Equal(at) {
		t.Errorf("裁决时间 = %v, 期望 %v", adj.At, at)
	}
	if adj.Note != "现场核对铭牌" {
		t.Errorf("裁决理由 = %q", adj.Note)
	}
	if adj.MergedRows != 2 {
		t.Errorf("并入行数 = %d, 期望 2", adj.MergedRows)
	}
	if len(facts) != 2 {
		t.Fatalf("并入的事实行 = %d, 期望 2", len(facts))
	}
	for _, f := range facts {
		if f.EntityKey != "ZC-2021-0188" {
			t.Errorf("并入后实体键 = %q, 期望 ZC-2021-0188", f.EntityKey)
		}
	}
	if len(adj.RowRefs) != 2 {
		t.Fatalf("裁决证据行 = %d, 期望 2", len(adj.RowRefs))
	}
	// 裁决记录进审计链（绑定器对外暴露全部裁决记录）。
	ads := b.Adjudications()
	if len(ads) != 1 {
		t.Fatalf("裁决记录数 = %d, 期望 1", len(ads))
	}
	if ads[0].By != "设备科 李工" || ads[0].AssetNo != "ZC-2021-0188" {
		t.Errorf("审计链里的裁决记录 = %+v", ads[0])
	}
}

// TestAdjudicateIdempotent 同一条歧义行被重复裁决只生效一次。
//
// 界面上连点两下、或者两个人同时点 —— 都不能并两次。
func TestAdjudicateIdempotent(t *testing.T) {
	b := NewBinder(loadLedger(t))
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100"), usageRow(202, "VN-9100")})

	first, facts1, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 李工", "")
	if err != nil {
		t.Fatalf("首次裁决失败: %v", err)
	}
	if first.MergedRows != 2 || len(facts1) != 2 {
		t.Fatalf("首次裁决并入 %d 行 / %d 事实行, 期望 2/2", first.MergedRows, len(facts1))
	}

	second, facts2, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 王工", "")
	if err != nil {
		t.Fatalf("重复裁决应幂等返回，不该报错: %v", err)
	}
	if len(facts2) != 0 {
		t.Errorf("重复裁决返回 %d 条事实行, 期望 0（只生效一次）", len(facts2))
	}
	if !second.AlreadyApplied {
		t.Error("重复裁决应标出 AlreadyApplied（本次没有重复并入）")
	}
	if second.AssetNo != "ZC-2021-0188" {
		t.Errorf("重复裁决应返回既有裁决记录，期望 ZC-2021-0188，实际 %q", second.AssetNo)
	}
	if second.By != "设备科 李工" {
		t.Errorf("重复裁决应返回原裁决人，实际 %q", second.By)
	}
	if len(b.Adjudications()) != 1 {
		t.Errorf("裁决记录数 = %d, 期望 1（重复裁决不新增记录）", len(b.Adjudications()))
	}
	// 审计链里留的仍是首次裁决（并入 2 行）。
	if b.Adjudications()[0].MergedRows != 2 {
		t.Errorf("审计链里的并入行数 = %d, 期望 2", b.Adjudications()[0].MergedRows)
	}
}

// TestAdjudicateConflictToOtherAsset 裁决到别的设备被拒 —— 改判要走显式流程。
func TestAdjudicateConflictToOtherAsset(t *testing.T) {
	b := NewBinder(loadLedger(t))
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100")})
	if _, _, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 李工", ""); err != nil {
		t.Fatalf("首次裁决失败: %v", err)
	}
	_, _, err := b.Adjudicate("VN-9100", "ZC-2022-0350", "设备科 王工", "")
	if !errors.Is(err, ErrAdjudicationConflict) {
		t.Fatalf("裁决到别的设备应报冲突，实际错误 = %v", err)
	}
	if !strings.Contains(err.Error(), "ZC-2021-0188") {
		t.Errorf("冲突错误应点名原裁决目标，实际 %q", err.Error())
	}
}

// TestAdjudicateRejectsRetiredAsset 裁决到已注销设备被拒。
func TestAdjudicateRejectsRetiredAsset(t *testing.T) {
	b := NewBinder(loadLedger(t))
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100")})
	_, _, err := b.Adjudicate("VN-9100", "ZC-2020-0051", "设备科 李工", "")
	if err == nil {
		t.Fatal("裁决到已注销设备应被拒")
	}
	if !strings.Contains(err.Error(), "报废") {
		t.Errorf("错误应说明台账状态，实际 %q", err.Error())
	}
}

// TestAdjudicateUnknownVendorCode 裁决一个不在歧义队列里的编号要报错。
func TestAdjudicateUnknownVendorCode(t *testing.T) {
	b := NewBinder(loadLedger(t))
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100")})
	_, _, err := b.Adjudicate("VN-9999", "ZC-2021-0188", "设备科 李工", "")
	if !errors.Is(err, ErrAdjudicationUnknown) {
		t.Fatalf("裁决不存在的编号应报 ErrAdjudicationUnknown，实际 %v", err)
	}
}

// TestAdjudicateRequiresAdjudicator 裁决人不能空 —— 裁决必须能追到人。
func TestAdjudicateRequiresAdjudicator(t *testing.T) {
	b := NewBinder(loadLedger(t))
	b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100")})
	if _, _, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "  ", ""); err == nil {
		t.Fatal("空裁决人应被拒")
	}
}

// TestAdjudicationTraceableAfterRecompute 裁决后重新计算的判定结果可回溯。
//
// 裁决之后重算一遍：这批流水已经在那台设备名下了（绑定来源 manual_confirm），
// 而「为什么它在那台设备名下」由裁决记录回答。
func TestAdjudicationTraceableAfterRecompute(t *testing.T) {
	b := NewBinder(loadLedger(t))
	rows := []ingest.RawRow{usageRow(201, "VN-9100"), usageRow(202, "VN-9100")}

	before := b.BuildFacts(rows)
	if before.Queue.Codes() != 1 {
		t.Fatalf("裁决前歧义队列编号数 = %d, 期望 1", before.Queue.Codes())
	}
	if len(before.Facts) != 0 {
		t.Fatalf("裁决前不应有事实行，实际 %d 行", len(before.Facts))
	}

	adj, _, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 李工", "现场核对铭牌")
	if err != nil {
		t.Fatalf("裁决失败: %v", err)
	}

	after := b.BuildFacts(rows)
	if after.Queue.Codes() != 0 {
		t.Errorf("裁决后歧义队列编号数 = %d, 期望 0", after.Queue.Codes())
	}
	if len(after.Facts) != 2 {
		t.Fatalf("裁决后事实行 = %d, 期望 2", len(after.Facts))
	}
	for _, f := range after.Facts {
		if f.EntityKey != "ZC-2021-0188" {
			t.Errorf("裁决后实体键 = %q, 期望 ZC-2021-0188", f.EntityKey)
		}
	}
	// 绑定来源记成人工确认 —— 结论可回溯到裁决人。
	var manual int
	for _, r := range after.Bindings {
		if r.Source == SourceManual {
			manual++
			if r.AssetNo != "ZC-2021-0188" {
				t.Errorf("人工绑定落到 %q", r.AssetNo)
			}
		}
	}
	if manual != 2 {
		t.Errorf("人工确认来源的行数 = %d, 期望 2", manual)
	}
	// 裁决记录可查：谁裁的、裁到哪台、什么时候。
	ads := b.Adjudications()
	if len(ads) != 1 || ads[0].By != "设备科 李工" || ads[0].AssetNo != "ZC-2021-0188" {
		t.Fatalf("裁决记录 = %+v", ads)
	}
	if ads[0].VendorCode != adj.VendorCode {
		t.Errorf("裁决记录编号 = %q, 期望 %q", ads[0].VendorCode, adj.VendorCode)
	}
}

// TestAdjudicationHistorySurvivesRestart 历史裁决在新一轮评估里仍然生效。
//
// 人工拍过板的事实在重启后仍然生效 —— 否则每次重启都要把同样的歧义
// 再裁决一遍。
func TestAdjudicationHistorySurvivesRestart(t *testing.T) {
	history := []Adjudication{{
		VendorCode: "VN-9100",
		AssetNo:    "ZC-2021-0188",
		By:         "设备科 李工",
		At:         fixedNow,
		Note:       "现场核对铭牌",
	}}
	b := NewBinderWith(loadLedger(t), BinderOptions{Adjudications: history})
	res := b.BuildFacts([]ingest.RawRow{usageRow(201, "VN-9100")})

	if res.Stats.Ambiguous != 0 {
		t.Errorf("历史裁决后歧义行数 = %d, 期望 0", res.Stats.Ambiguous)
	}
	if len(res.Facts) != 1 || res.Facts[0].EntityKey != "ZC-2021-0188" {
		t.Fatalf("历史裁决后事实行 = %+v", res.Facts)
	}
	if res.Bindings[0].Source != SourceManual {
		t.Errorf("绑定来源 = %q, 期望 %q", res.Bindings[0].Source, SourceManual)
	}
	// 再裁决同一个编号：幂等返回既有记录。
	adj, facts, err := b.Adjudicate("VN-9100", "ZC-2021-0188", "设备科 王工", "")
	if err != nil {
		t.Fatalf("重复裁决应幂等: %v", err)
	}
	if adj.By != "设备科 李工" {
		t.Errorf("幂等返回的裁决人 = %q, 期望原裁决人 设备科 李工", adj.By)
	}
	if len(facts) != 0 || adj.MergedRows != 0 {
		t.Errorf("幂等裁决不应再并行: %d 行", adj.MergedRows)
	}
}

// TestAdjudicationStoreRoundTrip 裁决记录落盘往返。
func TestAdjudicationStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "adjudications.json")

	ads := []Adjudication{
		{VendorCode: "VN-9100", AssetNo: "ZC-2021-0188", AssetName: "64排螺旋CT",
			By: "设备科 李工", At: fixedNow, Note: "现场核对铭牌", MergedRows: 4},
		{VendorCode: "VN-7777", AssetNo: "ZC-2022-0308", By: "设备科 王工", At: fixedNow.Add(time.Hour)},
	}
	if err := SaveAdjudications(path, ads); err != nil {
		t.Fatalf("写裁决文件失败: %v", err)
	}
	got, err := LoadAdjudications(path)
	if err != nil {
		t.Fatalf("读裁决文件失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("读回 %d 条, 期望 2", len(got))
	}
	// 按厂商编号排序写入，读回来顺序稳定。
	if got[0].VendorCode != "VN-7777" || got[1].VendorCode != "VN-9100" {
		t.Errorf("读回顺序 = %s, %s", got[0].VendorCode, got[1].VendorCode)
	}
	if got[1].By != "设备科 李工" || got[1].Note != "现场核对铭牌" || got[1].MergedRows != 4 {
		t.Errorf("读回记录 = %+v", got[1])
	}
	if !got[1].At.Equal(fixedNow) {
		t.Errorf("裁决时间 = %v, 期望 %v", got[1].At, fixedNow)
	}
	// 同一份裁决集合两次写出的文件逐字节一致。
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件失败: %v", err)
	}
	if err := SaveAdjudications(path, ads); err != nil {
		t.Fatalf("二次写裁决文件失败: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件失败: %v", err)
	}
	if string(first) != string(second) {
		t.Error("同一份裁决集合两次写出的文件不一致")
	}
	// 文件不存在不算错误。
	missing, err := LoadAdjudications(filepath.Join(dir, "nope.json"))
	if err != nil {
		t.Errorf("裁决文件不存在应返回空列表，实际错误 = %v", err)
	}
	if len(missing) != 0 {
		t.Errorf("缺失文件读回 %d 条, 期望 0", len(missing))
	}
}
