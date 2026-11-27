package entity

import (
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// asset 造一台台账设备（二级归并键的对照对象）。
func asset(no, model, regCert, dept, udi string) Asset {
	return Asset{
		AssetNo:   no,
		Name:      no + " 设备",
		Model:     model,
		RegCertNo: regCert,
		DeptCode:  dept,
		UDIDI:     udi,
		Status:    "在用",
	}
}

// dims 造一组厂商侧设备属性。
func dims(model, regCert, dept, udi string) VendorDims {
	return VendorDims{Name: "厂商登记名", Model: model, RegCertNo: regCert, DeptCode: dept, UDIDI: udi}
}

// TestSecondaryTripleUniqueHit 三元组唯一命中：给出一台候选，且不自动合并。
func TestSecondaryTripleUniqueHit(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
		asset("ZC-2023-0417", "DR-500", "国械注准20232060123", "1001", "(69)10814000001234"),
	}
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", "(69)10814000002345"), assets)

	if res.Resolution != ResolutionUnique {
		t.Fatalf("结论形态 = %q, 期望 %q", res.Resolution, ResolutionUnique)
	}
	if res.Ambiguous() {
		t.Error("三元组唯一命中不该判为歧义")
	}
	if len(res.TripleHits) != 1 || res.TripleHits[0].AssetNo != "ZC-2022-0308" {
		t.Fatalf("三元组命中 = %+v, 期望 ZC-2022-0308", res.TripleHits)
	}
	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1", len(res.Candidates))
	}
	c := res.Candidates[0]
	if c.Asset.AssetNo != "ZC-2022-0308" {
		t.Errorf("首选候选 = %q, 期望 ZC-2022-0308", c.Asset.AssetNo)
	}
	if c.Score != 4 {
		t.Errorf("候选得分 = %d, 期望 4（型号/注册人/科室/UDI 全中）", c.Score)
	}
	if !c.UDIConfirmed {
		t.Error("UDI 完全一致时该标 UDIConfirmed")
	}
	// 理由要点名命中的维度
	if !strings.Contains(c.Reason, "型号") || !strings.Contains(c.Reason, "UDI") {
		t.Errorf("候选理由应点名命中维度，实际 %q", c.Reason)
	}
}

// TestSecondaryTripleMultipleHits 三元组命中多台：必须人工裁决，绝不就近合并。
func TestSecondaryTripleMultipleHits(t *testing.T) {
	// 两台同型号同注册人同科室的设备 —— 真实场景里同科室同型号的设备不止一台。
	assets := []Asset{
		asset("ZC-2022-0350", "BA-800", "国械注准20222060733", "1008", "(69)10814000008901"),
		asset("ZC-2020-0051", "BA-800", "国械注准20222060733", "1008", "(69)10814000009123"),
	}
	res := MatchSecondary(dims("BA-800", "国械注准20222060733", "1008", ""), assets)

	if res.Resolution != ResolutionAmbiguous {
		t.Fatalf("结论形态 = %q, 期望 %q", res.Resolution, ResolutionAmbiguous)
	}
	if !res.Ambiguous() {
		t.Error("三元组命中多台应判为歧义")
	}
	if len(res.TripleHits) != 2 {
		t.Fatalf("三元组命中 = %d 台, 期望 2", len(res.TripleHits))
	}
	if len(res.Candidates) != 2 {
		t.Fatalf("候选数 = %d, 期望 2（两台都要给，人来挑）", len(res.Candidates))
	}
	if !strings.Contains(res.Reason, "人工裁决") {
		t.Errorf("结论应写明须人工裁决，实际 %q", res.Reason)
	}
	// 候选按资产编号稳定排序，可复现
	if res.Candidates[0].Asset.AssetNo != "ZC-2020-0051" ||
		res.Candidates[1].Asset.AssetNo != "ZC-2022-0350" {
		t.Errorf("候选排序 = %s / %s, 期望按资产编号稳定排序",
			res.Candidates[0].Asset.AssetNo, res.Candidates[1].Asset.AssetNo)
	}
}

// TestSecondaryModelEmpty 型号为空：降级到注册人 + 科室，理由注明型号未参与判定。
func TestSecondaryModelEmpty(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	res := MatchSecondary(dims("", "国械注准20222050456", "1002", ""), assets)

	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1（型号缺失不该把候选全否掉）", len(res.Candidates))
	}
	c := res.Candidates[0]
	if c.Score != 2 {
		t.Errorf("候选得分 = %d, 期望 2（注册人 + 科室）", c.Score)
	}
	if !contains(c.UnavailableDims, DimModel) {
		t.Errorf("型号应记为未参与判定，实际 %+v", c.UnavailableDims)
	}
	if contains(c.MatchedDims, DimModel) {
		t.Error("型号为空时不该记为命中")
	}
	if !strings.Contains(c.Reason, "未参与判定") || !strings.Contains(c.Reason, "型号") {
		t.Errorf("理由应写明型号未参与判定，实际 %q", c.Reason)
	}
	// 三元组不成立（型号没命中）
	if res.Resolution == ResolutionUnique {
		t.Error("型号缺失时不该称三元组唯一命中")
	}
}

// TestSecondaryRegCertFormatDrift 注册人格式漂移：归一后一致，且归一动作要留痕。
func TestSecondaryRegCertFormatDrift(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	// 厂商名录写成「（国械注准）20222050456」：括号 + 前缀两处漂移
	res := MatchSecondary(dims("US-9", "（国械注准）20222050456", "1002", "(69)10814000002345"), assets)

	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1（归一后应判为同一台）", len(res.Candidates))
	}
	c := res.Candidates[0]
	if !contains(c.MatchedDims, DimRegCertNo) {
		t.Errorf("注册人应判为命中，实际命中维度 %+v", c.MatchedDims)
	}
	if !contains(c.Normalizations, NormBracket) {
		t.Errorf("归一动作应含 %q，实际 %+v", NormBracket, c.Normalizations)
	}
	if !contains(c.Normalizations, NormRegPrefix) {
		t.Errorf("归一动作应含 %q，实际 %+v", NormRegPrefix, c.Normalizations)
	}
	if !strings.Contains(c.Reason, NormBracket) {
		t.Errorf("理由里要点明用了哪种归一，实际 %q", c.Reason)
	}
}

// TestSecondaryRegCertVersionSuffix 注册人带版本后缀：归一后一致。
func TestSecondaryRegCertVersionSuffix(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	res := MatchSecondary(dims("US-9", "国械注准20222050456-1", "1002", "(69)10814000002345"), assets)
	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1", len(res.Candidates))
	}
	if !contains(res.Candidates[0].Normalizations, NormRegSuffix) {
		t.Errorf("归一动作应含 %q，实际 %+v", NormRegSuffix, res.Candidates[0].Normalizations)
	}
}

// TestSecondaryDeptEnumInconsistent 科室枚举不一致：前导零与括号两种形态都要认。
func TestSecondaryDeptEnumInconsistent(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	// 前导零
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "01002", "(69)10814000002345"), assets)
	if len(res.Candidates) != 1 {
		t.Fatalf("前导零形态候选数 = %d, 期望 1", len(res.Candidates))
	}
	if !contains(res.Candidates[0].Normalizations, NormDeptZero) {
		t.Errorf("归一动作应含 %q，实际 %+v", NormDeptZero, res.Candidates[0].Normalizations)
	}
	// 括号里带编码
	res2 := MatchSecondary(dims("US-9", "国械注准20222050456", "放射科(1002)", "(69)10814000002345"), assets)
	if len(res2.Candidates) != 1 {
		t.Fatalf("括号形态候选数 = %d, 期望 1", len(res2.Candidates))
	}
	if !contains(res2.Candidates[0].Normalizations, NormDeptParen) {
		t.Errorf("归一动作应含 %q，实际 %+v", NormDeptParen, res2.Candidates[0].Normalizations)
	}
	// 前缀形态
	res3 := MatchSecondary(dims("US-9", "国械注准20222050456", "dept-1002", "(69)10814000002345"), assets)
	if len(res3.Candidates) != 1 {
		t.Fatalf("前缀形态候选数 = %d, 期望 1", len(res3.Candidates))
	}
}

// TestSecondaryDeptTextFallback 科室只写名称时按文本名比对。
func TestSecondaryDeptTextFallback(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "放射科", "(69)10814000002345"),
	}
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "放射科", "(69)10814000002345"), assets)
	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1（文本名形态应可比）", len(res.Candidates))
	}
}

// TestSecondaryUDIMissingDegrade UDI 缺失：降级为三元组判定，理由注明 UDI 未参与。
func TestSecondaryUDIMissingDegrade(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", ""), assets)

	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1（UDI 缺失不该否掉候选）", len(res.Candidates))
	}
	c := res.Candidates[0]
	if c.UDIContributed {
		t.Error("UDI 缺失时不该记为参与判定")
	}
	if c.UDIConfirmed {
		t.Error("UDI 缺失时不该记为一致")
	}
	if !contains(c.UnavailableDims, DimUDIDI) {
		t.Errorf("UDI 应记为未参与判定，实际 %+v", c.UnavailableDims)
	}
	if !strings.Contains(c.Reason, "UDI 未参与判定") {
		t.Errorf("理由应写明 UDI 未参与判定，实际 %q", c.Reason)
	}
	if c.Score != 3 {
		t.Errorf("候选得分 = %d, 期望 3（型号/注册人/科室）", c.Score)
	}
	// 台账侧没有 UDI 时同样降级
	res2 := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
		[]Asset{asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "")})
	if len(res2.Candidates) != 1 {
		t.Fatalf("台账无 UDI 时候选数 = %d, 期望 1", len(res2.Candidates))
	}
	if !strings.Contains(res2.Candidates[0].Reason, "台账未登记 UDI") {
		t.Errorf("理由应写明台账未登记 UDI，实际 %q", res2.Candidates[0].Reason)
	}
}

// TestSecondaryUDIConflictExcludes UDI 与台账不是同一产品：排除该候选并留原因。
func TestSecondaryUDIConflictExcludes(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	// 厂商名录的 UDI 厂商代码段与台账不同 —— 不是同一产品
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", "(69)99999000002345"), assets)

	if len(res.Candidates) != 0 {
		t.Fatalf("UDI 不符时不该给候选，实际 %d 台", len(res.Candidates))
	}
	if len(res.Excluded) != 1 {
		t.Fatalf("排除记录 = %d 条, 期望 1（排除要留痕，不能静默丢）", len(res.Excluded))
	}
	if !strings.Contains(res.Excluded[0].Reason, "厂商代码段") {
		t.Errorf("排除原因应点名厂商代码段不同，实际 %q", res.Excluded[0].Reason)
	}
	if !strings.Contains(res.Excluded[0].Reason, "已排除该候选") {
		t.Errorf("排除原因应写明已排除，实际 %q", res.Excluded[0].Reason)
	}
}

// TestSecondaryUDISeriesKeepsCandidate 同厂商同型号不同序列号：不排除，但标出来。
func TestSecondaryUDISeriesKeepsCandidate(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", "(69)10814000009999"), assets)
	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1（同厂商同型号不应被直接排除）", len(res.Candidates))
	}
	c := res.Candidates[0]
	if !c.UDIContributed {
		t.Error("UDI 参与了判定，UDIContributed 应为 true")
	}
	if c.UDIConfirmed {
		t.Error("序列号不同，不该记为 UDI 一致")
	}
	if !strings.Contains(c.Reason, "同厂商同型号不同序列号") {
		t.Errorf("理由应写明同厂商同型号不同序列号，实际 %q", c.Reason)
	}
}

// TestSecondaryUDISameVendorDifferentSpec 同一厂商但型号段不同：不排除，标给人核对。
func TestSecondaryUDISameVendorDifferentSpec(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
	}
	// 厂商代码段相同（108140），规格型号段不同（0001 / 0000）
	res := MatchSecondary(dims("US-9", "国械注准20222050456", "1002", "(69)10814000010234"), assets)

	if len(res.Excluded) != 0 {
		t.Fatalf("同厂商不同型号段不该排除候选，实际排除 %d 条", len(res.Excluded))
	}
	if len(res.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1", len(res.Candidates))
	}
	c := res.Candidates[0]
	if !strings.Contains(c.Reason, "规格型号段") {
		t.Errorf("理由应写明规格型号段差异，实际 %q", c.Reason)
	}
	if c.UDIConfirmed {
		t.Error("UDI 不同，不该记为一致")
	}
}

// TestSecondaryEvidenceThreshold 只命中一维的不作候选。
func TestSecondaryEvidenceThreshold(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
		asset("ZC-2022-0350", "BA-800", "国械注准20222060733", "1002", "(69)10814000008901"),
	}
	// 只命中科室一维
	res := MatchSecondary(dims("ZZ-1", "国械注准99999999999", "1002", ""), assets)
	if len(res.Candidates) != 0 {
		t.Fatalf("只命中一维不该给候选，实际 %d 台", len(res.Candidates))
	}
	if res.BelowEvidence != 2 {
		t.Errorf("证据不足台数 = %d, 期望 2", res.BelowEvidence)
	}
	if res.Resolution != ResolutionInsufficient {
		t.Errorf("结论形态 = %q, 期望 %q", res.Resolution, ResolutionInsufficient)
	}
}

// TestSecondaryEmptyDims 厂商名录没登记属性：给不出候选，说清原因。
func TestSecondaryEmptyDims(t *testing.T) {
	assets := []Asset{asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345")}
	res := MatchSecondary(VendorDims{}, assets)
	if res.Resolution != ResolutionInsufficient {
		t.Errorf("结论形态 = %q, 期望 %q", res.Resolution, ResolutionInsufficient)
	}
	if len(res.Candidates) != 0 {
		t.Errorf("属性全空时不该给候选，实际 %d 台", len(res.Candidates))
	}
	if !strings.Contains(res.Reason, "未登记设备属性") {
		t.Errorf("原因应说明名录没登记属性，实际 %q", res.Reason)
	}
}

// TestSecondaryDeterministic 同一份输入两次归并结果逐字段一致。
func TestSecondaryDeterministic(t *testing.T) {
	assets := []Asset{
		asset("ZC-2022-0308", "US-9", "国械注准20222050456", "1002", "(69)10814000002345"),
		asset("ZC-2022-0350", "BA-800", "国械注准20222060733", "1008", "(69)10814000008901"),
	}
	d := dims("US-9", "（国械注准）20222050456", "01002", "(69)10814000002345")
	a := MatchSecondary(d, assets)
	b := MatchSecondary(d, assets)
	if a.Resolution != b.Resolution || a.Reason != b.Reason {
		t.Fatalf("两次归并结论不一致: %+v vs %+v", a, b)
	}
	if len(a.Candidates) != len(b.Candidates) {
		t.Fatalf("两次候选数不一致: %d vs %d", len(a.Candidates), len(b.Candidates))
	}
	for i := range a.Candidates {
		if a.Candidates[i].Asset.AssetNo != b.Candidates[i].Asset.AssetNo ||
			a.Candidates[i].Score != b.Candidates[i].Score ||
			a.Candidates[i].Reason != b.Candidates[i].Reason {
			t.Fatalf("第 %d 个候选两次不一致: %+v vs %+v", i, a.Candidates[i], b.Candidates[i])
		}
	}
}

// TestPendingAreaCarriesSecondaryResult 待绑定区条目带上二级归并结论与排除记录。
func TestPendingAreaCarriesSecondaryResult(t *testing.T) {
	catalog := CatalogFromRows([]ingest.RawRow{
		rosterRow("VN-7777", "US-9", "（国械注准）20222050456", "01002", "(69)10814000002345"),
	})
	b := NewBinderWith(loadLedger(t), BinderOptions{Catalog: catalog, Now: func() time.Time { return fixedNow }})
	res := b.BuildFacts([]ingest.RawRow{usageRow(11, "VN-7777")})

	if len(res.Pending) != 1 {
		t.Fatalf("待绑定条目 = %d, 期望 1", len(res.Pending))
	}
	entry := res.Pending[0]
	if entry.Resolution != ResolutionUnique {
		t.Errorf("待绑定条目结论形态 = %q, 期望 %q", entry.Resolution, ResolutionUnique)
	}
	if entry.ResolutionReason == "" {
		t.Error("待绑定条目应带结论说明")
	}
	if len(entry.TripleHits) != 1 || entry.TripleHits[0] != "ZC-2022-0308" {
		t.Errorf("三元组命中 = %+v, 期望 [ZC-2022-0308]", entry.TripleHits)
	}
	if len(entry.Candidates) != 1 {
		t.Fatalf("候选数 = %d, 期望 1", len(entry.Candidates))
	}
	cand := entry.Candidates[0]
	if cand.Reason == "" {
		t.Error("候选应带人话理由")
	}
	if len(cand.MatchedDims) == 0 || len(cand.Normalizations) == 0 {
		t.Errorf("候选应带命中维度与归一留痕: %+v", cand)
	}
	if cand.UDIConfirmed != true {
		t.Error("UDI 完全一致时该标 UDIConfirmed")
	}
}
