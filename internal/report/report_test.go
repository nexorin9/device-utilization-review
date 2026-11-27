package report

import (
	"bytes"
	"encoding/csv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/verdict"
)

// fakeLedger 假台账：按资产编号返回设备属性。
type fakeLedger map[string]entity.Asset

func (f fakeLedger) Asset(assetNo string) (entity.Asset, bool) {
	a, ok := f[assetNo]
	return a, ok
}

// idleVerdict 造一条闲置嫌疑判定。
func idleVerdict(asset, device, rule string, avg, base float64) verdict.Verdict {
	return verdict.Verdict{
		DeviceCode:      device,
		AssetNo:         asset,
		DeptCode:        "1001",
		Metric:          "usage_count",
		Verdict:         verdict.VerdictIdle,
		BasisRule:       rule,
		BasisThreshold:  0.3,
		BaselineAlgo:    verdict.BaselineSelfPrevWindow,
		BaselineValue:   base,
		RecentAvg:       avg,
		Window:          verdict.Window{Start: "2025-06-01", End: "2025-06-30", Days: 30, BaselineStart: "2025-05-02", BaselineEnd: "2025-05-31"},
		EvidenceRowRefs: []string{"vendor_usage.csv:101", "vendor_usage.csv:102"},
		RuleSetID:       "idle-utilization",
		RuleSetVersion:  "v2026-06",
		BaselineVersion: "baseline-v1",
		Completeness:    "complete",
	}
}

// keyOf 按判定算出幂等键（与派单、驳回用的是同一把钥匙）。
func keyOf(t *testing.T, v verdict.Verdict) string {
	t.Helper()
	k, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  v.DeviceCode,
		RuleID:      v.BasisRule,
		WindowStart: v.Window.Start,
		WindowEnd:   v.Window.End,
	})
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	return k
}

// readCSV 读回导出的 CSV（去掉 BOM 后逐行读）。
func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte(UTF8BOM))))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("清单不是合法 CSV: %v", err)
	}
	return records
}

// TestEmptyResultExportsHeaderOnly 空结果：表头齐全、数据行为空、文件仍可被 Excel 打开。
func TestEmptyResultExportsHeaderOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.csv")

	rows := Build(nil, fakeLedger{}, Options{Period: "2025-06"})
	if len(rows) != 0 {
		t.Fatalf("空判定的清单应为空行，实际 %d 行", len(rows))
	}
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写空清单失败: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读空清单失败: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte(UTF8BOM)) {
		t.Fatalf("空清单缺 UTF-8 BOM 头")
	}
	records := readCSV(t, path)
	if len(records) != 1 {
		t.Fatalf("空清单应只有表头一行，实际 %d 行", len(records))
	}
	if len(records[0]) != len(Header) {
		t.Fatalf("表头列数不对：期望 %d，实际 %d", len(Header), len(records[0]))
	}
	for i, col := range Header {
		if records[0][i] != col {
			t.Fatalf("表头第 %d 列不对：期望 %q，实际 %q", i, col, records[0][i])
		}
	}
	if !bytes.Contains(raw, []byte("\r\n")) {
		t.Fatalf("清单应使用 CRLF 行尾（Excel 兼容）")
	}
}

// TestAllNotIdleRowsExported 全否结果：每一行都判「使用强度正常」，清单照样逐行列出。
func TestAllNotIdleRowsExported(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "all-ok.csv")

	v1 := idleVerdict("ZC-0001", "VN-1", "R5-idle", 8.5, 7.0)
	v1.Verdict = verdict.VerdictNotIdle
	v2 := idleVerdict("ZC-0002", "VN-2", "R5-idle", 9.0, 7.0)
	v2.Verdict = verdict.VerdictNotIdle

	rows := Build([]verdict.Verdict{v1, v2}, fakeLedger{}, Options{Period: "2025-06"})
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	records := readCSV(t, path)
	if len(records) != 3 {
		t.Fatalf("应有两行数据 + 一行表头，实际 %d 行", len(records))
	}
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	for _, rec := range records[1:] {
		if rec[idx["verdict"]] != verdict.VerdictNotIdle {
			t.Fatalf("结论列不对：%q", rec[idx["verdict"]])
		}
		if rec[idx["verdict_label"]] != "使用强度正常" {
			t.Fatalf("结论中文列不对：%q", rec[idx["verdict_label"]])
		}
	}
}

// TestDismissedItemCarriesDispositionAndReason 驳回项：清单上要看得见「谁驳回的、为什么」。
func TestDismissedItemCarriesDispositionAndReason(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dismissed.csv")

	v := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.5, 7.0)
	rec := dispatch.WriteRecord{
		IdempotencyKey: keyOf(t, v),
		DeviceCode:     "VN-1",
		AssetNo:        "ZC-0001",
		RuleID:         "R5-idle",
		State:          dispatch.WriteStateDismissed,
		ConfirmedBy:    "设备科 李工",
		DismissReason:  "科室已报修计划，本期不纳入闲置判定",
	}
	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{
		Period:      "2025-06",
		WriteStates: []dispatch.WriteRecord{rec},
	})
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	records := readCSV(t, path)
	if len(records) != 2 {
		t.Fatalf("应有 1 行数据 + 表头，实际 %d 行", len(records))
	}
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	row := records[1]
	if row[idx["verdict"]] != verdict.VerdictIdle {
		t.Fatalf("驳回不改变判定结论：期望 idle，实际 %q", row[idx["verdict"]])
	}
	if row[idx["write_state"]] != dispatch.WriteStateDismissed {
		t.Fatalf("处置状态列不对：期望 dismissed，实际 %q", row[idx["write_state"]])
	}
	if row[idx["disposition"]] != DispositionDismissed {
		t.Fatalf("处置列不对：期望 %q，实际 %q", DispositionDismissed, row[idx["disposition"]])
	}
	if row[idx["confirmed_by"]] != "设备科 李工" {
		t.Fatalf("确认人列不对：%q", row[idx["confirmed_by"]])
	}
	if !strings.Contains(row[idx["dismiss_reason"]], "报修计划") {
		t.Fatalf("驳回原因列不对：%q", row[idx["dismiss_reason"]])
	}
	if row[idx["ticket_no"]] != "" {
		t.Fatalf("驳回项不该有工单号：%q", row[idx["ticket_no"]])
	}
}

// TestInsufficientDataItemExported 数据不全项：进清单，标着「数据不全」，不伪装成闲置。
func TestInsufficientDataItemExported(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "insufficient.csv")

	v := idleVerdict("ZC-0009", "VN-9", "R7", 0, 0)
	v.Verdict = verdict.VerdictInsufficientData
	v.Reason = "近期窗口 30 天里只有 6 天有流水，低于最低有效天数 25 天"
	v.Completeness = verdict.CompletenessIncomplete
	v.IncompleteLabel = "采集缺口"
	v.IncompleteCode = "coverage_gap"

	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{Period: "2025-06"})
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	records := readCSV(t, path)
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	row := records[1]
	if row[idx["verdict"]] != verdict.VerdictInsufficientData {
		t.Fatalf("结论列不对：%q", row[idx["verdict"]])
	}
	if row[idx["verdict_label"]] != "数据不全（不出闲置结论）" {
		t.Fatalf("结论中文列不对：%q", row[idx["verdict_label"]])
	}
	if row[idx["completeness"]] != verdict.CompletenessIncomplete {
		t.Fatalf("完备度列不对：%q", row[idx["completeness"]])
	}
	if row[idx["incomplete_label"]] != "采集缺口" {
		t.Fatalf("不完备原因列不对：%q", row[idx["incomplete_label"]])
	}
	if !strings.Contains(row[idx["reason"]], "最低有效天数") {
		t.Fatalf("结论说明列不对：%q", row[idx["reason"]])
	}
	// 数据不全的设备仍要带证据行：评审会上要问「为什么说数据不全」。
	if row[idx["evidence_count"]] != "2" {
		t.Fatalf("证据行数列不对：%q", row[idx["evidence_count"]])
	}
}

// TestChineseAndRareCharDeviceNames 中文与生僻字设备名：导出后逐字一致，不乱码。
func TestChineseAndRareCharDeviceNames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chinese.csv")

	led := fakeLedger{
		"ZC-0001": {AssetNo: "ZC-0001", Name: "数字化X线摄影机", Model: "DR-500", DeptCode: "1001"},
		"ZC-0002": {AssetNo: "ZC-0002", Name: "𰻝𰻝超声诊断仪·壹型", Model: "US-9", DeptCode: "1002"},
		"ZC-0003": {AssetNo: "ZC-0003", Name: "全自动生化分析仪（急诊专用）", Model: "AU-680", DeptCode: "1003"},
	}
	v1 := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	v2 := idleVerdict("ZC-0002", "VN-2", "R5-idle", 0.1, 6.0)
	v3 := idleVerdict("ZC-0003", "VN-3", "R5-idle", 0.3, 6.0)

	rows := Build([]verdict.Verdict{v1, v2, v3}, led, Options{
		Period:    "2025-06",
		DeptNames: map[string]string{"1001": "放射科", "1002": "超声科", "1003": "检验科（急诊）"},
	})
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	records := readCSV(t, path)
	if len(records) != 4 {
		t.Fatalf("应有 3 行数据 + 表头，实际 %d 行", len(records))
	}
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	want := map[string]string{
		"ZC-0001": "数字化X线摄影机",
		"ZC-0002": "𰻝𰻝超声诊断仪·壹型",
		"ZC-0003": "全自动生化分析仪（急诊专用）",
	}
	for _, rec := range records[1:] {
		asset := rec[idx["asset_no"]]
		if rec[idx["device_name"]] != want[asset] {
			t.Fatalf("设备名 %s 导出后不一致：期望 %q，实际 %q", asset, want[asset], rec[idx["device_name"]])
		}
	}
	if records[1][idx["dept_name"]] != "放射科" {
		t.Fatalf("科室名列不对：%q", records[1][idx["dept_name"]])
	}
	if records[2][idx["dept_name"]] != "超声科" {
		t.Fatalf("科室名列不对：%q", records[2][idx["dept_name"]])
	}
	// 原始字节里必须还是 UTF-8 的中文字节（不能是转义或问号）。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	if !bytes.Contains(raw, []byte("数字化X线摄影机")) {
		t.Fatalf("清单里找不到中文设备名的 UTF-8 字节")
	}
	if !bytes.Contains(raw, []byte("𰻝𰻝超声诊断仪·壹型")) {
		t.Fatalf("清单里找不到生僻字设备名的 UTF-8 字节")
	}
}

// TestOverlongFieldsAreCapped 超长字段：单元格不超过 Excel 上限，被裁的条数要记账。
func TestOverlongFieldsAreCapped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "long.csv")

	// 一条超长的依据出处（约 6.6 万字符，超过 Excel 的 32767 上限）+ 一大串证据引用。
	longCitation := strings.Repeat("依据《医疗保障基金使用监督管理条例》国务院令第735号；", 2000)
	refs := make([]string, 0, 3000)
	for i := 0; i < 3000; i++ {
		refs = append(refs, "vendor_usage.csv:"+strings.Repeat("9", 5))
	}
	v := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	v.Basis = verdict.BasisClause{ID: "R1", Source: verdict.SourceCorpus, Citation: longCitation}
	v.EvidenceRowRefs = refs

	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{Period: "2025-06"})
	if err := WriteCSV(path, rows); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	records := readCSV(t, path)
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	row := records[1]

	// 单元格长度不得超过 Excel 上限。
	for i, cell := range row {
		if len([]rune(cell)) > DefaultMaxCellRunes {
			t.Fatalf("第 %d 列（%s）超长：%d 字符", i, Header[i], len([]rune(cell)))
		}
	}
	// 依据出处是自由文本：超长时截断并留尾标。
	if !strings.HasSuffix(row[idx["basis_citation"]], TruncationMarker) {
		t.Fatalf("超长依据出处应被截断并留尾标，实际结尾：%q", tail(row[idx["basis_citation"]], 40))
	}
	// 证据引用按条裁：被裁的条数要记在 evidence_omitted，证据总数不变。
	omitted, err := strconv.Atoi(row[idx["evidence_omitted"]])
	if err != nil {
		t.Fatalf("evidence_omitted 不是数字: %v", err)
	}
	if omitted <= 0 {
		t.Fatalf("超长证据引用应被裁掉若干条，实际 omitted=%d", omitted)
	}
	count, err := strconv.Atoi(row[idx["evidence_count"]])
	if err != nil {
		t.Fatalf("evidence_count 不是数字: %v", err)
	}
	kept := len(strings.Fields(row[idx["evidence_refs"]]))
	if kept+omitted != count {
		t.Fatalf("列出的 %d 条 + 裁掉的 %d 条 != 证据总数 %d", kept, omitted, count)
	}
	// 裁剪不能切坏一条引用：每条都得是「文件名:行号」。
	for _, ref := range strings.Fields(row[idx["evidence_refs"]]) {
		if !strings.Contains(ref, ":") {
			t.Fatalf("证据引用被切坏了: %q", ref)
		}
	}
}

// TestExportIsReproducibleByteIdentical 可复现：同一份输入两次导出逐字节一致。
func TestExportIsReproducibleByteIdentical(t *testing.T) {
	dir := t.TempDir()
	led := fakeLedger{
		"ZC-0001": {AssetNo: "ZC-0001", Name: "数字化X线摄影机", Model: "DR-500", DeptCode: "1001"},
		"ZC-0002": {AssetNo: "ZC-0002", Name: "全身超声诊断仪", Model: "US-9", DeptCode: "1002"},
	}
	v1 := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	v2 := idleVerdict("ZC-0002", "VN-2", "R5-idle", 0.9, 6.0)
	rec := dispatch.WriteRecord{
		IdempotencyKey: keyOf(t, v1),
		DeviceCode:     "VN-1",
		AssetNo:        "ZC-0001",
		RuleID:         "R5-idle",
		State:          dispatch.WriteStateDispatched,
		ConfirmedBy:    "设备科 王工",
		TicketNo:       "ITSM-20250601-0001",
	}
	opts := Options{Period: "2025-06", WriteStates: []dispatch.WriteRecord{rec}}

	// 输入顺序打乱：导出结果必须一样（排序确定，不吃输入顺序）。
	in1 := []verdict.Verdict{v1, v2}
	in2 := []verdict.Verdict{v2, v1}

	p1 := filepath.Join(dir, "a.csv")
	p2 := filepath.Join(dir, "b.csv")
	if err := WriteCSV(p1, Build(in1, led, opts)); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	if err := WriteCSV(p2, Build(in2, led, opts)); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	b1, err := os.ReadFile(p1)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	b2, err := os.ReadFile(p2)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("同一份输入两次导出不一致：\n--- 第一次 ---\n%s\n--- 第二次 ---\n%s", b1, b2)
	}
	// 再导一次同一份输入，仍然逐字节一致（不含运行时刻等易变字段）。
	p3 := filepath.Join(dir, "c.csv")
	if err := WriteCSV(p3, Build(in1, led, opts)); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	b3, err := os.ReadFile(p3)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	if !bytes.Equal(b1, b3) {
		t.Fatalf("两次导出不一致")
	}
	// 工单号与确认人确实并上了（否则「可复现」只是「都一样地空」）。
	records := readCSV(t, p1)
	idx := map[string]int{}
	for i, col := range Header {
		idx[col] = i
	}
	if records[1][idx["ticket_no"]] != "ITSM-20250601-0001" {
		t.Fatalf("工单号没并上：%q", records[1][idx["ticket_no"]])
	}
	if records[1][idx["confirmed_by"]] != "设备科 王工" {
		t.Fatalf("确认人没并上：%q", records[1][idx["confirmed_by"]])
	}
	if records[1][idx["disposition"]] != DispositionDispatched {
		t.Fatalf("处置列不对：%q", records[1][idx["disposition"]])
	}
}

// TestPeriodDerivedFromWindowEnd 期次：没给就按窗口结束日推导（YYYY-MM）。
func TestPeriodDerivedFromWindowEnd(t *testing.T) {
	v := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{})
	if len(rows) != 1 {
		t.Fatalf("应有 1 行，实际 %d 行", len(rows))
	}
	if rows[0].Period != "2025-06" {
		t.Fatalf("期次应按窗口结束日推导出 2025-06，实际 %q", rows[0].Period)
	}
}

// TestUnmatchedVerdictHasNoDisposition 没登记过写回台账的判定：处置列是「无人处理」，
// 不是空串 —— 清单上要一眼看出「这一行还没人看过」。
func TestUnmatchedVerdictHasNoDisposition(t *testing.T) {
	v := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{Period: "2025-06"})
	if rows[0].Disposition != DispositionNone {
		t.Fatalf("未处理项的处置列应为 %q，实际 %q", DispositionNone, rows[0].Disposition)
	}
	if rows[0].WriteState != "" {
		t.Fatalf("未处理项不该有写回状态，实际 %q", rows[0].WriteState)
	}
	if rows[0].ConfirmedBy != "" || rows[0].TicketNo != "" {
		t.Fatalf("未处理项不该有确认人或工单号")
	}
}

// TestSummaryCounts 摘要计数：闲置 / 数据不全 / 已派单 / 已驳回各计各的。
func TestSummaryCounts(t *testing.T) {
	v1 := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	v2 := idleVerdict("ZC-0002", "VN-2", "R5-idle", 0.2, 6.0)
	v3 := idleVerdict("ZC-0003", "VN-3", "R7", 0, 0)
	v3.Verdict = verdict.VerdictInsufficientData

	dismissed := dispatch.WriteRecord{
		IdempotencyKey: keyOf(t, v1),
		State:          dispatch.WriteStateDismissed,
		ConfirmedBy:    "设备科 李工",
		DismissReason:  "已报修",
	}
	dispatched := dispatch.WriteRecord{
		IdempotencyKey: keyOf(t, v2),
		State:          dispatch.WriteStateDispatched,
		ConfirmedBy:    "设备科 王工",
		TicketNo:       "ITSM-1",
	}
	rows := Build([]verdict.Verdict{v1, v2, v3}, fakeLedger{}, Options{
		Period:      "2025-06",
		WriteStates: []dispatch.WriteRecord{dismissed, dispatched},
	})
	s := Summarize(rows)
	if s.Rows != 3 {
		t.Fatalf("总行数不对：%d", s.Rows)
	}
	if s.Idle != 2 {
		t.Fatalf("闲置嫌疑数不对：%d", s.Idle)
	}
	if s.InsufficientData != 1 {
		t.Fatalf("数据不全数不对：%d", s.InsufficientData)
	}
	if s.Dismissed != 1 {
		t.Fatalf("已驳回数不对：%d", s.Dismissed)
	}
	if s.Dispatched != 1 {
		t.Fatalf("已派单数不对：%d", s.Dispatched)
	}
	if s.EvidenceTotal != 6 {
		t.Fatalf("证据引用总数不对：%d", s.EvidenceTotal)
	}
	if s.ByVerdict[verdict.VerdictIdle] != 2 {
		t.Fatalf("按结论统计不对：%v", s.ByVerdict)
	}
	if s.ByDisposition[DispositionDismissed] != 1 {
		t.Fatalf("按处置统计不对：%v", s.ByDisposition)
	}
	if !strings.Contains(s.String(), "清单 3 行") {
		t.Fatalf("摘要文本不对：%q", s.String())
	}
}

// TestEvidenceAccountingIsBalanced 证据条数的账要平：列出的 + 没列出的 = 总数。
//
// 两处截断都算「没列出」：判定引擎按条数上限截掉的、导出时按单元格长度上限
// 裁掉的。看的人看 evidence_count 与 evidence_omitted 两列就知道表上还差
// 多少 —— 账不平就等于藏了东西。
func TestEvidenceAccountingIsBalanced(t *testing.T) {
	v := idleVerdict("ZC-0001", "VN-1", "R5-idle", 0.2, 6.0)
	v.EvidenceRowRefs = []string{"vendor_usage.csv:1", "vendor_usage.csv:2", "vendor_usage.csv:3"}
	v.EvidenceTruncated = 57 // 判定引擎按上限截掉的

	rows := Build([]verdict.Verdict{v}, fakeLedger{}, Options{Period: "2025-06"})
	if len(rows) != 1 {
		t.Fatalf("应有 1 行，实际 %d 行", len(rows))
	}
	r := rows[0]
	if r.EvidenceCount != 60 {
		t.Fatalf("证据总数不对：期望 60，实际 %d", r.EvidenceCount)
	}
	if r.EvidenceOmitted != 57 {
		t.Fatalf("没列出的条数不对：期望 57，实际 %d", r.EvidenceOmitted)
	}
	if len(r.EvidenceRefs) != 3 {
		t.Fatalf("列出的条数不对：期望 3，实际 %d", len(r.EvidenceRefs))
	}
	if len(r.EvidenceRefs)+r.EvidenceOmitted != r.EvidenceCount {
		t.Fatalf("账不平：列出 %d + 没列出 %d != 总数 %d",
			len(r.EvidenceRefs), r.EvidenceOmitted, r.EvidenceCount)
	}
}

// TestHeaderCoversRequiredColumns 表头必须盖住任务要求的每一列。
func TestHeaderCoversRequiredColumns(t *testing.T) {
	need := []string{
		"device_code", "device_name", "dept_code", "model", "recent_avg",
		"baseline_value", "threshold", "verdict", "evidence_refs",
		"confirmed_by", "ticket_no", "rule_set_version",
	}
	have := map[string]bool{}
	for _, c := range Header {
		have[c] = true
	}
	for _, c := range need {
		if !have[c] {
			t.Fatalf("表头缺列 %q", c)
		}
	}
	// 列名不许重复：重复列会让 CSV 读回来对不上号。
	seen := map[string]bool{}
	for _, c := range Header {
		if seen[c] {
			t.Fatalf("表头列名重复: %q", c)
		}
		seen[c] = true
	}
}

// tail 取字符串末尾 n 个字符（截断提示用）。
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
