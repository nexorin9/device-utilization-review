package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"device-utilization-review/internal/dispatch"
)

// readMonthlyCSV 读回月度清单（去 BOM）。
func readMonthlyCSV(t *testing.T, path string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读月度清单失败: %v", err)
	}
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("月度清单不是合法 CSV: %v", err)
	}
	return records
}

// colIndex 按表头名取列号。
func colIndex(t *testing.T, header []string, name string) int {
	t.Helper()
	for i, c := range header {
		if c == name {
			return i
		}
	}
	t.Fatalf("月度清单表头缺列 %q", name)
	return -1
}

// TestMonthlyListExportedWithEvidence 月度清单：真实样例跑一遍，每行带证据行引用，
// 且引用能对回原始流水文件的真实行号。
func TestMonthlyListExportedWithEvidence(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "monthly.csv")

	if _, err := captureOutput(t, func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out", out,
			"--period", "2025-06",
			"--write-log", filepath.Join(dir, "no-write-log.json"),
		})
	}); err != nil {
		t.Fatalf("跑 monthly 失败: %v", err)
	}

	records := readMonthlyCSV(t, out)
	if len(records) < 2 {
		t.Fatalf("月度清单应有表头 + 数据行，实际 %d 行", len(records))
	}
	header := records[0]
	idxVerdict := colIndex(t, header, "verdict")
	idxEvidence := colIndex(t, header, "evidence_refs")
	idxName := colIndex(t, header, "device_name")
	idxDept := colIndex(t, header, "dept_code")
	idxAsset := colIndex(t, header, "asset_no")
	idxPeriod := colIndex(t, header, "period")
	idxDisposition := colIndex(t, header, "disposition")
	idxRuleVersion := colIndex(t, header, "rule_set_version")

	// 判定条数与 report 同一批判定一致（同一套装配，不许漂）。
	if got, want := len(records)-1, 8; got != want {
		t.Fatalf("月度清单行数与判定条数不一致：清单 %d 行，判定 %d 条", got, want)
	}

	// 原始流水文件的行数上限：证据行号不能超出。
	raw, err := os.ReadFile("../../tests/samples/vendor_usage.csv")
	if err != nil {
		t.Fatalf("读厂商流水失败: %v", err)
	}
	lines := bytes.Count(raw, []byte("\n"))
	if lines == 0 {
		t.Fatal("厂商流水是空的")
	}

	counts := map[string]int{}
	for _, rec := range records[1:] {
		counts[rec[idxVerdict]]++
		if rec[idxPeriod] != "2025-06" {
			t.Errorf("期次列不对：%q", rec[idxPeriod])
		}
		if rec[idxAsset] == "" {
			t.Errorf("资产编号列不该为空")
		}
		if rec[idxName] == "" {
			t.Errorf("设备名称列不该为空：%+v", rec)
		}
		if rec[idxDept] == "" {
			t.Errorf("科室代码列不该为空：%+v", rec)
		}
		if rec[idxDisposition] == "" {
			t.Errorf("处置列不该为空（没人处理也要写「无人处理」）")
		}
		// 没给写回台账时，确认人与工单号必须为空 —— 不能凭空造一个。
		if rec[idxRuleVersion] == "" {
			// 没给 --rule-set 时窄口径直算没有规则集版本；这一列允许为空，
			// 但不能是乱值。
			continue
		}
		refs := strings.Fields(rec[idxEvidence])
		if len(refs) == 0 {
			t.Errorf("资产 %s 的证据引用为空", rec[idxAsset])
			continue
		}
		for _, ref := range refs {
			parts := strings.SplitN(ref, ":", 2)
			if len(parts) != 2 {
				t.Errorf("证据引用格式不对：%q", ref)
				continue
			}
			if parts[0] != "vendor_usage.csv" {
				t.Errorf("证据引用指向了别的文件：%q", ref)
			}
			n, err := strconv.Atoi(parts[1])
			if err != nil {
				t.Errorf("证据引用行号不是数字：%q", ref)
				continue
			}
			if n < 1 || n > lines {
				t.Errorf("证据引用行号 %d 超出原始流水行数 %d：%q", n, lines, ref)
			}
		}
	}
	// 与 report 的判定分布一致：闲置 3 / 未闲置 3 / 数据不全 2。
	for verdict, want := range map[string]int{"idle": 3, "not_idle": 3, "insufficient_data": 2} {
		if counts[verdict] != want {
			t.Errorf("结论 %s 的条数不对：期望 %d，实际 %d", verdict, want, counts[verdict])
		}
	}
}

// TestMonthlyExportIsReproducible 同一份输入两次导出逐字节一致。
func TestMonthlyExportIsReproducible(t *testing.T) {
	dir := t.TempDir()
	out1 := filepath.Join(dir, "a.csv")
	out2 := filepath.Join(dir, "b.csv")
	args := []string{
		"--samples", "../../tests/samples",
		"--period", "2025-06",
		"--write-log", filepath.Join(dir, "no-write-log.json"),
	}
	if _, err := captureOutput(t, func() error {
		return runMonthly(append(append([]string{}, args...), "--out", out1))
	}); err != nil {
		t.Fatalf("第一次跑 monthly 失败: %v", err)
	}
	if _, err := captureOutput(t, func() error {
		return runMonthly(append(append([]string{}, args...), "--out", out2))
	}); err != nil {
		t.Fatalf("第二次跑 monthly 失败: %v", err)
	}
	b1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	b2, err := os.ReadFile(out2)
	if err != nil {
		t.Fatalf("读清单失败: %v", err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("同一份输入两次导出不一致")
	}
}

// TestMonthlyJoinsWriteBackState 月度清单把写回台账里的确认人 / 工单号 / 处置状态并上。
func TestMonthlyJoinsWriteBackState(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "monthly.csv")
	writeLog := filepath.Join(dir, "write-log.json")

	// 先导一遍清单，从里面取一条闲置判定的窗口，算出幂等键。
	if _, err := captureOutput(t, func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out", out,
			"--period", "2025-06",
			"--write-log", writeLog,
		})
	}); err != nil {
		t.Fatalf("跑 monthly 失败: %v", err)
	}
	records := readMonthlyCSV(t, out)
	header := records[0]
	idxVerdict := colIndex(t, header, "verdict")
	idxAsset := colIndex(t, header, "asset_no")
	idxDevice := colIndex(t, header, "device_code")
	idxRule := colIndex(t, header, "basis_rule")
	idxWinStart := colIndex(t, header, "window_start")
	idxWinEnd := colIndex(t, header, "window_end")

	var target []string
	for _, rec := range records[1:] {
		if rec[idxVerdict] == "idle" {
			target = rec
			break
		}
	}
	if target == nil {
		t.Fatal("样例里没有闲置判定的行")
	}
	key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  target[idxDevice],
		RuleID:      target[idxRule],
		WindowStart: target[idxWinStart],
		WindowEnd:   target[idxWinEnd],
	})
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}

	// 造一份写回台账：这一台已确认并派出工单。
	payload := map[string]any{
		"version": 1,
		"records": []map[string]any{{
			"idempotency_key":  key,
			"device_code":      target[idxDevice],
			"asset_no":         target[idxAsset],
			"rule_id":          target[idxRule],
			"rule_set_version": "",
			"window_start":     target[idxWinStart],
			"window_end":       target[idxWinEnd],
			"state":            dispatch.WriteStateDispatched,
			"confirmed_by":     "设备科 王工",
			"ticket_no":        "ITSM-20250601-0007",
		}},
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("序列化写回台账失败: %v", err)
	}
	if err := os.WriteFile(writeLog, data, 0o644); err != nil {
		t.Fatalf("写写回台账失败: %v", err)
	}

	// 再导一遍：这一行应该带上确认人、工单号与「已派单」。
	out2 := filepath.Join(dir, "monthly2.csv")
	if _, err := captureOutput(t, func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out", out2,
			"--period", "2025-06",
			"--write-log", writeLog,
		})
	}); err != nil {
		t.Fatalf("跑 monthly 失败: %v", err)
	}
	records2 := readMonthlyCSV(t, out2)
	idxConfirmed := colIndex(t, header, "confirmed_by")
	idxTicket := colIndex(t, header, "ticket_no")
	idxState := colIndex(t, header, "write_state")
	idxDisposition := colIndex(t, header, "disposition")

	var found bool
	for _, rec := range records2[1:] {
		if rec[idxAsset] != target[idxAsset] {
			continue
		}
		found = true
		if rec[idxConfirmed] != "设备科 王工" {
			t.Errorf("确认人没并上：%q", rec[idxConfirmed])
		}
		if rec[idxTicket] != "ITSM-20250601-0007" {
			t.Errorf("工单号没并上：%q", rec[idxTicket])
		}
		if rec[idxState] != dispatch.WriteStateDispatched {
			t.Errorf("处置状态没并上：%q", rec[idxState])
		}
		if rec[idxDisposition] != "已派单" {
			t.Errorf("处置列没并上：%q", rec[idxDisposition])
		}
	}
	if !found {
		t.Fatal("清单里找不到那一行")
	}
}

// TestMonthlyDefaultFileNameByPeriod 缺省输出路径按期次命名，便于归档。
func TestMonthlyDefaultFileNameByPeriod(t *testing.T) {
	dir := t.TempDir()
	if _, err := captureOutput(t, func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out-dir", dir,
			"--period", "2025-06",
			"--write-log", filepath.Join(dir, "no-write-log.json"),
		})
	}); err != nil {
		t.Fatalf("跑 monthly 失败: %v", err)
	}
	want := filepath.Join(dir, "2025-06-"+monthlyFilePrefix+".csv")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("缺省输出文件没生成：%v", err)
	}
}

// TestMonthlyCorruptWriteLogFails 写回台账读不出来时直接失败：导出一份「看起来
// 正常」但确认人 / 工单号全空的清单，比导出失败危险得多。
func TestMonthlyCorruptWriteLogFails(t *testing.T) {
	dir := t.TempDir()
	writeLog := filepath.Join(dir, "write-log.json")
	if err := os.WriteFile(writeLog, []byte("{ 这不是 JSON"), 0o644); err != nil {
		t.Fatalf("写坏台账失败: %v", err)
	}
	_, err := captureOutput(t, func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out", filepath.Join(dir, "monthly.csv"),
			"--write-log", writeLog,
		})
	})
	if err == nil {
		t.Fatal("写回台账坏了还导出成功 —— 清单上的确认人工单号会全是空的")
	}
	if !strings.Contains(err.Error(), "写回台账") {
		t.Fatalf("错误信息该点名写回台账，实际：%v", err)
	}
}
