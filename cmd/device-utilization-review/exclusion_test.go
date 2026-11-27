package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R6 排除态的命令行贯通测试。
//
// 这一条守的是「排除真的挡住了闲置结论」，而不只是「排除算得出来」：
// 一台返修中的机器如果还出现在判定清单里，前面那套排除逻辑就等于白写。

// writeExclusionSamples 造一份可跑的投递目录：台账 + 厂商流水 + .done 标记。
//
// 三台设备，用量都做成「基线高、近期低」—— 不排除的话三台都会被判闲置：
//
//	ZC-OK      在用，正常参与判定
//	ZC-REPAIR  返修停机 → R6 排除
//	ZC-NEW     新装未满观察期（装入日期 2025-06-01，观察期 60 天）→ R6 排除
//
// ZC-NEW 的装入日期晚于它的实际使用日期：设备科补录台账时日期填晚是常事，
// 观察期要按台账登记的装入日期算 —— 这正是「先排除、让人复核」的意义。
func writeExclusionSamples(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	ledger := "asset_no,name,model,reg_cert_no,udi_di,dept_code,status,purchase_date,install_date,device_alias\n" +
		"ZC-OK,在用设备,M-1,TEST-1,(69)0001,1001,在用,2024-01-01,2024-02-01,VN-OK\n" +
		"ZC-REPAIR,返修设备,M-2,TEST-2,(69)0002,1002,返修,2024-01-01,2024-02-01,VN-REPAIR\n" +
		"ZC-NEW,新装设备,M-3,TEST-3,(69)0003,1003,在用,2025-01-01,2025-06-01,VN-NEW\n"
	if err := os.WriteFile(filepath.Join(dir, "asset_ledger.csv"), []byte(ledger), 0o644); err != nil {
		t.Fatalf("写台账失败: %v", err)
	}

	var usage strings.Builder
	usage.WriteString("asset_no,check_time,item_code,quantity,device_name\n")
	for day := 1; day <= 31; day++ { // 2025-05 基线窗口：每天 10 台次
		for _, code := range []string{"VN-OK", "VN-REPAIR", "VN-NEW"} {
			fmt.Fprintf(&usage, "%s,2025-05-%02dT09:30:00,IMG-X,10,设备\n", code, day)
		}
	}
	for day := 1; day <= 30; day++ { // 2025-06 近期窗口：只有 ZC-OK 用量正常
		fmt.Fprintf(&usage, "VN-OK,2025-06-%02dT09:30:00,IMG-X,10,设备\n", day)
		fmt.Fprintf(&usage, "VN-REPAIR,2025-06-%02dT09:30:00,IMG-X,1,设备\n", day)
		fmt.Fprintf(&usage, "VN-NEW,2025-06-%02dT09:30:00,IMG-X,1,设备\n", day)
	}
	usagePath := filepath.Join(dir, "vendor_usage.csv")
	if err := os.WriteFile(usagePath, []byte(usage.String()), 0o644); err != nil {
		t.Fatalf("写厂商流水失败: %v", err)
	}
	// .done 标记：告诉投递目录读取「这个文件已写完」。
	if err := os.WriteFile(usagePath+".done", []byte(""), 0o644); err != nil {
		t.Fatalf("写 .done 标记失败: %v", err)
	}
	return dir
}

// readCSV 读一张 CSV，返回表头与数据行。
func readCSV(t *testing.T, path string) ([]string, [][]string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("打开 %s 失败: %v", path, err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("读 %s 失败: %v", path, err)
	}
	if len(records) == 0 {
		t.Fatalf("%s 是空文件", path)
	}
	return records[0], records[1:]
}

// TestReportExcludesR6States 排除态设备不进判定清单，理由落在排除清单里。
//
// 三台设备的用量都做成「近期低、基线高」，不排除的话三台都会被判闲置 ——
// 所以这条用例能证明排除真的挡住了结论，而不是恰好没赶上。
func TestReportExcludesR6States(t *testing.T) {
	dir := writeExclusionSamples(t)
	outDir := filepath.Join(dir, "reports")
	out := filepath.Join(outDir, "verdicts.csv")

	if err := runReport([]string{
		"--samples", dir, "--out", out, "--at", "2025-06-30",
		"--window-days", "30", "--min-coverage", "25",
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}

	header, rows := readCSV(t, out)
	colAsset := headerIndex(header, "asset_no")
	colVerdict := headerIndex(header, "verdict")
	if colAsset < 0 || colVerdict < 0 {
		t.Fatalf("判定清单缺列: %v", header)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r[colAsset]] = r[colVerdict]
	}

	if v, ok := got["ZC-OK"]; !ok {
		t.Errorf("在用设备 ZC-OK 应出现在判定清单里, 实际 %v", got)
	} else if v == "idle" {
		t.Errorf("ZC-OK 判成 idle, 期望 not_idle")
	}
	if _, ok := got["ZC-REPAIR"]; ok {
		t.Error("返修设备 ZC-REPAIR 不应出现在判定清单里")
	}
	if _, ok := got["ZC-NEW"]; ok {
		t.Error("观察期未满的 ZC-NEW 不应出现在判定清单里")
	}

	// 排除清单：两台设备各带自己的原因。
	exHeader, exRows := readCSV(t, filepath.Join(outDir, "exclusions.csv"))
	exAsset := headerIndex(exHeader, "asset_no")
	exReason := headerIndex(exHeader, "reason")
	exCode := headerIndex(exHeader, "reason_code")
	exDisposition := headerIndex(exHeader, "disposition")
	if exAsset < 0 || exReason < 0 || exCode < 0 || exDisposition < 0 {
		t.Fatalf("排除清单缺列: %v", exHeader)
	}
	reasons := map[string][]string{}
	for _, r := range exRows {
		reasons[r[exAsset]] = []string{r[exDisposition], r[exReason], r[exCode]}
	}

	rep, ok := reasons["ZC-REPAIR"]
	if !ok {
		t.Fatalf("排除清单缺 ZC-REPAIR: %v", reasons)
	}
	if rep[0] != "excluded" || rep[1] != "返修停机" || rep[2] != "repairing" {
		t.Errorf("ZC-REPAIR 排除条目 = %v, 期望 [excluded 返修停机 repairing]", rep)
	}
	newDev, ok := reasons["ZC-NEW"]
	if !ok {
		t.Fatalf("排除清单缺 ZC-NEW: %v", reasons)
	}
	if newDev[0] != "excluded" || newDev[1] != "观察期未满" || newDev[2] != "observation_period" {
		t.Errorf("ZC-NEW 排除条目 = %v, 期望 [excluded 观察期未满 observation_period]", newDev)
	}
	if _, ok := reasons["ZC-OK"]; !ok {
		t.Errorf("排除清单应列出全部台账设备（含正常参与判定的）: %v", reasons)
	}
}

// TestReportObservationDaysFlag 观察期天数由参数给：给 0 时不做观察期过滤。
//
// 规则集没声明观察期就不启用 —— 不替科室选口径。
func TestReportObservationDaysFlag(t *testing.T) {
	dir := writeExclusionSamples(t)
	outDir := filepath.Join(dir, "reports")
	out := filepath.Join(outDir, "verdicts.csv")

	if err := runReport([]string{
		"--samples", dir, "--out", out, "--at", "2025-06-30",
		"--window-days", "30", "--min-coverage", "25", "--observation-days", "0",
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	header, rows := readCSV(t, out)
	colAsset := headerIndex(header, "asset_no")
	found := false
	for _, r := range rows {
		if r[colAsset] == "ZC-NEW" {
			found = true
		}
	}
	if !found {
		t.Error("观察期为 0 时 ZC-NEW 应进入判定清单")
	}
}

// headerIndex 取列名在表头里的下标，找不到返回 -1。
func headerIndex(header []string, name string) int {
	for i, h := range header {
		if h == name {
			return i
		}
	}
	return -1
}
