package entity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// fixedNow 固定的「当前时间」，让绑定时点可复现。
var fixedNow = time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

// usageRow 造一行厂商流水（原始行，未绑定）。
func usageRow(line int, vendorCode string) ingest.RawRow {
	return ingest.RawRow{
		Source: "vendor_usage.csv",
		Line:   line,
		Fields: map[string]string{
			ingest.ColAssetNo:   vendorCode,
			ingest.ColCheckTime: "2025-05-02T09:30:00",
			ingest.ColItemCode:  "IMG-DR",
			ingest.ColQuantity:  "6",
		},
		RawLine: vendorCode + ",2025-05-02T09:30:00,IMG-DR,6",
	}
}

// rosterRow 造一行厂商设备名录（厂商侧编号 + 设备属性）。
func rosterRow(vendorCode, model, regCert, dept, udi string) ingest.RawRow {
	return ingest.RawRow{
		Source: "roster.xlsx",
		Line:   1,
		Fields: map[string]string{
			ingest.ColAssetNo:   vendorCode,
			ingest.ColModel:     model,
			ingest.ColRegCertNo: regCert,
			ingest.ColDeptCode:  dept,
			ingest.ColUDIDI:     udi,
		},
	}
}

// TestBindExplicitMappingHit 显式映射表命中 → 绑定来源 explicit_mapping。
func TestBindExplicitMappingHit(t *testing.T) {
	m := MappingFromEntries([]MappingEntry{
		{VendorCode: "VN-7777", AssetNo: "ZC-2022-0308", Note: "2025-06 厂商换号，设备科核对"},
	})
	b := NewBinderWith(loadLedger(t), BinderOptions{Mapping: m, Now: func() time.Time { return fixedNow }})
	got := b.Bind("VN-7777")
	if got.Status != BindResolved {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindResolved)
	}
	if got.AssetNo != "ZC-2022-0308" {
		t.Errorf("绑定到 %q, 期望 ZC-2022-0308", got.AssetNo)
	}
	if got.Source != SourceExplicitMapping {
		t.Errorf("绑定来源 = %q, 期望 %q", got.Source, SourceExplicitMapping)
	}
	if !got.BoundAt.Equal(fixedNow) {
		t.Errorf("绑定时点 = %v, 期望 %v", got.BoundAt, fixedNow)
	}
}

// TestBindExplicitMappingToUnknownAsset 映射表指向台账里没有的资产 → 拒收并说明原因。
func TestBindExplicitMappingToUnknownAsset(t *testing.T) {
	m := MappingFromEntries([]MappingEntry{{VendorCode: "VN-7777", AssetNo: "ZC-9999-9999"}})
	b := NewBinderWith(loadLedger(t), BinderOptions{Mapping: m})
	got := b.Bind("VN-7777")
	if got.Status != BindUnbound {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindUnbound)
	}
	if !strings.Contains(got.Reason, "ZC-9999-9999") {
		t.Errorf("拒收原因应点名映射指向的资产编号，实际 %q", got.Reason)
	}
}

// TestBindExplicitMappingToRetiredDevice 映射指向已注销设备 → 无效绑定。
//
// ZC-2020-0051 在台账里的状态是「报废」：映射还指着它，但机器已经注销，
// 这批流水不能算到它头上 —— 否则会给一台报废设备算出「闲置」。
func TestBindExplicitMappingToRetiredDevice(t *testing.T) {
	m := MappingFromEntries([]MappingEntry{{VendorCode: "VN-7777", AssetNo: "ZC-2020-0051"}})
	b := NewBinderWith(loadLedger(t), BinderOptions{Mapping: m})
	got := b.Bind("VN-7777")
	if got.Status != BindInvalid {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindInvalid)
	}
	if got.AssetNo != "ZC-2020-0051" {
		t.Errorf("无效绑定应保留命中的资产编号，实际 %q", got.AssetNo)
	}
	if !strings.Contains(got.Reason, "报废") {
		t.Errorf("无效绑定原因应说明台账状态，实际 %q", got.Reason)
	}
}

// TestBindRuleMatchNormalizedAlias 规则匹配：编号写法不同也能落到同一台设备。
func TestBindRuleMatchNormalizedAlias(t *testing.T) {
	b := NewBinder(loadLedger(t))
	for _, code := range []string{"md-0032", "MD 0032", "ＭＤ－００３２", "MD_0032"} {
		got := b.Bind(code)
		if got.Status != BindResolved {
			t.Fatalf("%q 绑定状态 = %q, 期望 %q", code, got.Status, BindResolved)
		}
		if got.AssetNo != "ZC-2022-0308" {
			t.Errorf("%q 绑定到 %q, 期望 ZC-2022-0308", code, got.AssetNo)
		}
		if got.Source != SourceDeviceAlias {
			t.Errorf("%q 绑定来源 = %q, 期望 %q", code, got.Source, SourceDeviceAlias)
		}
	}
}

// TestBindAliasBucketNotAmbiguous 同一台设备登记两个归一后相同的别名，不算歧义。
func TestBindAliasBucketNotAmbiguous(t *testing.T) {
	rows := []ingest.RawRow{{
		Source: "ledger.csv",
		Line:   2,
		Fields: map[string]string{
			ingest.ColAssetNo:     "ZC-2022-0308",
			ingest.ColModel:       "US-9",
			ingest.ColDeviceAlias: "MD-0032;MD 0032",
		},
	}}
	b := NewBinder(LedgerFromRawRows(rows))
	got := b.Bind("MD0032")
	if got.Status != BindResolved {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindResolved)
	}
	if got.AssetNo != "ZC-2022-0308" {
		t.Errorf("绑定到 %q", got.AssetNo)
	}
}

// TestPendingAreaKeepsRowsAndCandidates 映射缺失 → 进待绑定区，带原始行引用与候选。
func TestPendingAreaKeepsRowsAndCandidates(t *testing.T) {
	catalog := CatalogFromRows([]ingest.RawRow{
		rosterRow("VN-7777", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	})
	b := NewBinderWith(loadLedger(t), BinderOptions{
		Catalog: catalog,
		Now:     func() time.Time { return fixedNow },
	})
	res := b.BuildFacts([]ingest.RawRow{
		usageRow(11, "VN-7777"),
		usageRow(12, "VN-7777"),
		usageRow(13, "VN-7777"),
	})
	if res.Stats.Unbound != 3 {
		t.Fatalf("拒收行 = %d, 期望 3", res.Stats.Unbound)
	}
	if len(res.Pending) != 1 {
		t.Fatalf("待绑定条目 = %d, 期望 1", len(res.Pending))
	}
	entry := res.Pending[0]
	if entry.VendorCode != "VN-7777" {
		t.Errorf("待绑定厂商编号 = %q", entry.VendorCode)
	}
	if entry.RowCount != 3 {
		t.Errorf("待绑定行数 = %d, 期望 3", entry.RowCount)
	}
	if len(entry.RowRefs) != 3 {
		t.Fatalf("待绑定行引用 = %d, 期望 3", len(entry.RowRefs))
	}
	// 证据锚点要能点回原始流水行号
	for i, ref := range entry.RowRefs {
		if ref.Line != 11+i || ref.Source != "vendor_usage.csv" {
			t.Errorf("行引用 = %+v, 期望第 %d 行", ref, 11+i)
		}
	}
	if len(entry.Candidates) == 0 {
		t.Fatal("待绑定条目没有候选设备")
	}
	top := entry.Candidates[0]
	if top.Asset.AssetNo != "ZC-2022-0308" {
		t.Errorf("首选候选 = %q, 期望 ZC-2022-0308", top.Asset.AssetNo)
	}
	if top.Score != 4 {
		t.Errorf("首选候选匹配度 = %d, 期望 4（型号/注册人/科室/UDI 全中）", top.Score)
	}
	// 候选按匹配度排序：分高的在前
	for i := 1; i < len(entry.Candidates); i++ {
		if entry.Candidates[i-1].Score < entry.Candidates[i].Score {
			t.Fatalf("候选未按匹配度排序：%d 在 %d 之前", entry.Candidates[i-1].Score, entry.Candidates[i].Score)
		}
	}
	// 未绑上的行不并入任何设备
	if len(res.Facts) != 0 {
		t.Errorf("待绑定的行不该进事实行，实际 %d 行", len(res.Facts))
	}
}

// TestPendingCandidatesSortedByMatchDegree 候选按匹配度排序，不按台账顺序。
func TestPendingCandidatesSortedByMatchDegree(t *testing.T) {
	// VN-8888 的属性只与两台设备各中一维：应按分数排序，不按资产编号。
	catalog := CatalogFromRows([]ingest.RawRow{
		rosterRow("VN-8888", "BA-800", "", "1008", ""),
	})
	b := NewBinderWith(loadLedger(t), BinderOptions{Catalog: catalog})
	res := b.BuildFacts([]ingest.RawRow{usageRow(21, "VN-8888")})
	if len(res.Pending) != 1 {
		t.Fatalf("待绑定条目 = %d, 期望 1", len(res.Pending))
	}
	cands := res.Pending[0].Candidates
	if len(cands) == 0 {
		t.Fatal("待绑定条目没有候选设备")
	}
	// 型号 BA-800 + 科室 1008 全中的那台分最高
	if cands[0].Asset.AssetNo != "ZC-2022-0350" {
		t.Errorf("首选候选 = %q, 期望 ZC-2022-0350", cands[0].Asset.AssetNo)
	}
	if cands[0].Score < 2 {
		t.Errorf("首选候选匹配度 = %d, 期望 ≥2", cands[0].Score)
	}
	for i := 1; i < len(cands); i++ {
		if cands[i-1].Score < cands[i].Score {
			t.Fatalf("候选未按匹配度排序")
		}
	}
}

// TestConfirmBindingManualSource 人工确认 → 绑定来源 manual_confirm，之后按它绑定。
func TestConfirmBindingManualSource(t *testing.T) {
	b := NewBinderWith(loadLedger(t), BinderOptions{Now: func() time.Time { return fixedNow }})
	got, err := b.ConfirmBinding("VN-7777", "ZC-2022-0308", "设备科 王工")
	if err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	if got.Source != SourceManual {
		t.Errorf("绑定来源 = %q, 期望 %q", got.Source, SourceManual)
	}
	if got.BoundAt != fixedNow {
		t.Errorf("确认时点 = %v, 期望 %v", got.BoundAt, fixedNow)
	}
	// 确认之后，同一编号的流水按人工确认的设备绑定
	res := b.BuildFacts([]ingest.RawRow{usageRow(31, "VN-7777")})
	if len(res.Facts) != 1 {
		t.Fatalf("事实行 = %d, 期望 1", len(res.Facts))
	}
	if res.Facts[0].EntityKey != "ZC-2022-0308" {
		t.Errorf("权威实体键 = %q, 期望 ZC-2022-0308", res.Facts[0].EntityKey)
	}
	if len(res.Bindings) != 1 || res.Bindings[0].Source != SourceManual {
		t.Fatalf("绑定来源记录 = %+v", res.Bindings)
	}
	if res.Bindings[0].RowRef.Line != 31 {
		t.Errorf("绑定记录缺证据锚点: %+v", res.Bindings[0])
	}
	if len(res.Pending) != 0 {
		t.Errorf("人工确认后不该再进待绑定区，实际 %d 条", len(res.Pending))
	}
	// 人工确认记录要能取出来进审计链
	manuals := b.ManualConfirmations()
	if len(manuals) != 1 || manuals[0].By != "设备科 王工" || !manuals[0].At.Equal(fixedNow) {
		t.Errorf("人工确认记录 = %+v", manuals)
	}
}

// TestConfirmBindingRejectsRetiredTarget 人工确认不能绑到已注销设备上。
func TestConfirmBindingRejectsRetiredTarget(t *testing.T) {
	b := NewBinder(loadLedger(t))
	if _, err := b.ConfirmBinding("VN-7777", "ZC-2020-0051", "设备科 王工"); err == nil {
		t.Fatal("确认到已注销设备应当报错")
	}
	if _, err := b.ConfirmBinding("VN-7777", "ZC-9999-9999", "设备科 王工"); err == nil {
		t.Fatal("确认到台账里没有的资产应当报错")
	}
}

// TestBindingRecordCarriesSourceAndTime 每条事实行都带绑定来源与绑定时点。
func TestBindingRecordCarriesSourceAndTime(t *testing.T) {
	b := NewBinderWith(loadLedger(t), BinderOptions{Now: func() time.Time { return fixedNow }})
	res := b.BuildFacts([]ingest.RawRow{
		usageRow(41, "ZC-2021-0188"), // 台账 asset_no 完全一致
		usageRow(42, "MD-0032"),      // 台账别名
	})
	if len(res.Bindings) != 2 {
		t.Fatalf("绑定记录 = %d, 期望 2", len(res.Bindings))
	}
	if res.Bindings[0].Source != SourceAssetNoExact {
		t.Errorf("第一条绑定来源 = %q, 期望 %q", res.Bindings[0].Source, SourceAssetNoExact)
	}
	if res.Bindings[1].Source != SourceDeviceAlias {
		t.Errorf("第二条绑定来源 = %q, 期望 %q", res.Bindings[1].Source, SourceDeviceAlias)
	}
	for _, br := range res.Bindings {
		if br.BoundAt.IsZero() {
			t.Errorf("绑定记录缺绑定时点: %+v", br)
		}
		if br.AssetNo == "" || br.VendorCode == "" {
			t.Errorf("绑定记录缺实体键: %+v", br)
		}
	}
}

// TestLoadMapping 显式映射表读取：表头别名、注释行、空行、空列行。
func TestLoadMapping(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "entity_mapping.csv")
	content := "\ufeff厂商设备编号,资产编号,备注\n" +
		"# 2025-06 设备科维护\n" +
		"VN-7777,ZC-2022-0308,厂商换号\n" +
		"\n" +
		"VN-8888,ZC-2023-0417,\n" +
		"VN-9999,ZC-9999-9999,台账里查无此机\n" +
		",ZC-2021-0188,缺厂商编号的行\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写映射表失败: %v", err)
	}
	m, err := LoadMapping(path)
	if err != nil {
		t.Fatalf("读映射表失败: %v", err)
	}
	if m.Len() != 3 {
		t.Fatalf("映射条目 = %d, 期望 3", m.Len())
	}
	e, ok := m.Lookup("VN-7777")
	if !ok || e.AssetNo != "ZC-2022-0308" || e.Note != "厂商换号" {
		t.Errorf("映射条目 = %+v", e)
	}
	// 指向台账里没有的资产要能被查出来
	missing := m.MissingAssets(loadLedger(t))
	if len(missing) != 1 || missing[0].AssetNo != "ZC-9999-9999" {
		t.Errorf("缺失资产 = %+v, 期望 ZC-9999-9999", missing)
	}
}

// TestLoadMappingMissingHeader 映射表表头不对时给明确错误，不静默按空表处理。
func TestLoadMappingMissingHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.csv")
	if err := os.WriteFile(path, []byte("foo,bar\n1,2\n"), 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	if _, err := LoadMapping(path); err == nil {
		t.Fatal("表头不对时应当报错")
	} else if !strings.Contains(err.Error(), "vendor_code") {
		t.Errorf("错误信息应点名需要的列，实际 %q", err)
	}
}

// TestLoadCatalogFromFile 名录读取：CSV 与 xlsx 都走同一套归一列名。
func TestLoadCatalogFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vendor_roster.csv")
	content := "asset_no,device_name,model,reg_cert_no,udi_di,dept_code\n" +
		"VN-7777,全身超声诊断仪,US-9,国械注准20222050456,(69)10814000002345,1002\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写名录失败: %v", err)
	}
	c, err := LoadCatalog(path)
	if err != nil {
		t.Fatalf("读名录失败: %v", err)
	}
	if c.Len() != 1 {
		t.Fatalf("名录设备数 = %d, 期望 1", c.Len())
	}
	dev, ok := c.Lookup("VN-7777")
	if !ok {
		t.Fatal("名录里找不到 VN-7777")
	}
	if dev.Dims.Model != "US-9" || dev.Dims.DeptCode != "1002" || dev.Dims.UDIDI != "(69)10814000002345" {
		t.Errorf("名录维度 = %+v", dev.Dims)
	}
}

// TestPendingRowRefsTruncated 行引用超过上限时截断并打标，不静默丢。
func TestPendingRowRefsTruncated(t *testing.T) {
	b := NewBinderWith(loadLedger(t), BinderOptions{MaxPendingRowRefs: 2})
	var rows []ingest.RawRow
	for i := 0; i < 5; i++ {
		rows = append(rows, usageRow(100+i, "VN-7777"))
	}
	res := b.BuildFacts(rows)
	if len(res.Pending) != 1 {
		t.Fatalf("待绑定条目 = %d, 期望 1", len(res.Pending))
	}
	entry := res.Pending[0]
	if entry.RowCount != 5 {
		t.Errorf("待绑定总行数 = %d, 期望 5", entry.RowCount)
	}
	if len(entry.RowRefs) != 2 {
		t.Errorf("保留的行引用 = %d, 期望 2", len(entry.RowRefs))
	}
	if !entry.RowRefsTruncated {
		t.Error("行引用被截断时应打标")
	}
}

// TestRetiredStatusNotRepairing 返修 / 调拨不算注销：它们是 R6 排除态，不是无效绑定。
func TestRetiredStatusNotRepairing(t *testing.T) {
	b := NewBinder(loadLedger(t))
	// ZC-2020-0091 状态是「返修」，别名 MD-0035 唯一命中 → 正常绑定
	got := b.Bind("MD-0035")
	if got.Status != BindResolved {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindResolved)
	}
	if got.AssetNo != "ZC-2020-0091" {
		t.Errorf("绑定到 %q", got.AssetNo)
	}
}
