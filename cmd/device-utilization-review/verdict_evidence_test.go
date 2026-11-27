package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// M6 判定与证据的命令行贯通测试。
//
// 这一条守的是「判定清单上的证据真能点回原始流水行」：清单里写的
// 「vendor_usage.csv:337」，打开那个文件第 337 行就得是这台设备的数。
// 点不回去的证据行等于没有 —— 结论发到科室那边就只是「设备科说它闲置」。

// sampleVendorPath 样例厂商流水（脱敏，真实形态）。
const sampleVendorPath = "../../tests/samples/vendor_usage.csv"

// TestReportEvidenceRowsPointBackToFile 清单里的每条证据行都能对回原始文件。
func TestReportEvidenceRowsPointBackToFile(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "verdicts.csv")

	if err := runReport([]string{
		"--samples", "../../tests/samples", "--out", out,
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}

	lines := readVendorFileLines(t)
	header, rows := readCSV(t, out)
	colDevice := headerIndex(header, "device_code")
	colVerdict := headerIndex(header, "verdict")
	colRefs := headerIndex(header, "evidence_row_refs")
	colClause := headerIndex(header, "basis_clause_id")
	colSource := headerIndex(header, "basis_source")
	colExpr := headerIndex(header, "basis_expr")
	for _, c := range []int{colDevice, colVerdict, colRefs, colClause, colSource, colExpr} {
		if c < 0 {
			t.Fatalf("判定清单缺列: %v", header)
		}
	}

	idle := 0
	checked := 0
	for _, r := range rows {
		if r[colVerdict] != "idle" {
			continue
		}
		idle++
		if r[colClause] == "" || r[colSource] == "" || r[colExpr] == "" {
			t.Errorf("闲置判定缺依据: clause=%q source=%q expr=%q",
				r[colClause], r[colSource], r[colExpr])
		}
		for _, ref := range strings.Fields(r[colRefs]) {
			i := strings.LastIndex(ref, ":")
			if i < 0 {
				t.Fatalf("证据引用 %q 格式不对", ref)
			}
			src := ref[:i]
			n, err := strconv.Atoi(ref[i+1:])
			if err != nil {
				t.Fatalf("证据引用 %q 行号解析失败: %v", ref, err)
			}
			if src != "vendor_usage.csv" {
				t.Fatalf("证据引用来源 = %q, 期望 vendor_usage.csv", src)
			}
			if n < 1 || n > len(lines) {
				t.Fatalf("证据行号 %d 超出原文件行数 %d", n, len(lines))
			}
			// 原文件那一行必须是这台设备的数据 —— 点回去要能对上。
			if !strings.HasPrefix(lines[n-1], r[colDevice]+",") {
				t.Errorf("第 %d 行不是设备 %s 的数据: %s", n, r[colDevice], lines[n-1])
			}
			checked++
		}
	}
	if idle == 0 {
		t.Fatal("样例里应至少有一条闲置判定")
	}
	if checked == 0 {
		t.Fatal("闲置判定一条证据行都没查")
	}
	t.Logf("核对 %d 条闲置判定、共 %d 条证据行，逐条对回原文件", idle, checked)
}

// TestReportIncludeAmbiguous 加 --include-ambiguous 才把待裁决的列进清单。
//
// 歧义设备在裁决前不并入任何设备，也就没有「用没在用」这回事 —— 但它得
// 在清单上看得见，否则月底才发现时，闲置结论的覆盖面已经缺了一块。
func TestReportIncludeAmbiguous(t *testing.T) {
	dir := t.TempDir()

	// 默认：不列。
	outDefault := filepath.Join(dir, "verdicts.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples", "--out", outDefault,
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	if n := countVerdict(t, outDefault, "ambiguous"); n != 0 {
		t.Errorf("默认清单不该有 ambiguous 行, 实际 %d 行", n)
	}

	// 加上开关：列出待裁决的设备，结论为 ambiguous。
	outWith := filepath.Join(dir, "verdicts-with-ambiguous.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples", "--out", outWith, "--include-ambiguous",
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	header, rows := readCSV(t, outWith)
	colDevice := headerIndex(header, "device_code")
	colVerdict := headerIndex(header, "verdict")
	colReason := headerIndex(header, "reason")
	colClause := headerIndex(header, "basis_clause_id")
	colRefs := headerIndex(header, "evidence_row_refs")
	found := false
	for _, r := range rows {
		if r[colVerdict] != "ambiguous" {
			continue
		}
		found = true
		if r[colDevice] != "VN-9100" {
			t.Errorf("待裁决设备 = %q, 期望 VN-9100", r[colDevice])
		}
		if !strings.Contains(r[colReason], "候选") {
			t.Errorf("歧义原因应点名候选设备: %s", r[colReason])
		}
		if r[colClause] != "R3" {
			t.Errorf("歧义判定的依据条款 = %q, 期望 R3", r[colClause])
		}
		if strings.TrimSpace(r[colRefs]) == "" {
			t.Error("歧义判定应带证据行（原始流水行号）")
		}
	}
	if !found {
		t.Fatal("加 --include-ambiguous 后清单里应出现 ambiguous 行")
	}
}

// TestReportWithRuleSetCarriesBasis 绑了规则集，判定就带着规则集的
// 表达式原文、依据条款与基线口径版本。
func TestReportWithRuleSetCarriesBasis(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "verdicts.csv")

	if err := runReport([]string{
		"--samples", "../../tests/samples", "--out", out,
		"--rule-set", "../../config/rules/idle-utilization.yaml",
	}); err != nil {
		t.Fatalf("report 失败: %v", err)
	}
	header, rows := readCSV(t, out)
	colRule := headerIndex(header, "basis_rule")
	colExpr := headerIndex(header, "basis_expr")
	colClause := headerIndex(header, "basis_clause_id")
	colBaseVer := headerIndex(header, "baseline_version")
	for _, c := range []int{colRule, colExpr, colClause, colBaseVer} {
		if c < 0 {
			t.Fatalf("判定清单缺列: %v", header)
		}
	}
	if len(rows) == 0 {
		t.Fatal("判定清单是空的")
	}
	r := rows[0]
	if r[colRule] != "R5-idle" {
		t.Errorf("basis_rule = %q, 期望 R5-idle", r[colRule])
	}
	if !strings.Contains(r[colExpr], "avg_over_time") {
		t.Errorf("basis_expr = %q, 期望规则集里的表达式原文", r[colExpr])
	}
	if r[colClause] != "R5" {
		t.Errorf("basis_clause_id = %q, 期望 R5", r[colClause])
	}
	if r[colBaseVer] != "bv-self-2026-01-15" {
		t.Errorf("baseline_version = %q, 期望规则集引用的口径版本", r[colBaseVer])
	}
}

// countVerdict 数清单里某个结论的行数。
func countVerdict(t *testing.T, path, verdict string) int {
	t.Helper()
	header, rows := readCSV(t, path)
	col := headerIndex(header, "verdict")
	if col < 0 {
		t.Fatalf("判定清单缺 verdict 列: %v", header)
	}
	n := 0
	for _, r := range rows {
		if r[col] == verdict {
			n++
		}
	}
	return n
}

// readVendorFileLines 读样例厂商流水的全部行。
func readVendorFileLines(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(sampleVendorPath)
	if err != nil {
		t.Fatalf("打开样例流水 %s 失败: %v", sampleVendorPath, err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
