package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"device-utilization-review/internal/benchmark"
)

// genBenchmarkCorpus 在临时目录里生成一份基准集，返回目录。
func genBenchmarkCorpus(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := benchmark.GenerateCorpus(dir); err != nil {
		t.Fatalf("生成基准集失败: %v", err)
	}
	return dir
}

// TestBenchmarkProductPathMatchesMainPath benchmark 里跑的判定主路径必须与
// CLI 主路径（evaluate）判出同一批结论 —— 测出来的耗时要是另一条路径的，
// 那这个数字就跟产品实际表现对不上。
func TestBenchmarkProductPathMatchesMainPath(t *testing.T) {
	dir := genBenchmarkCorpus(t)

	opts := benchmark.DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	product, err := benchmark.RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}

	main, err := evaluate(evaluationInput{
		Samples:         dir,
		Ledger:          ledgerFileName,
		WindowDays:      opts.WindowDays,
		Threshold:       opts.Threshold,
		MinCoverage:     opts.MinCoverageDays,
		ObservationDays: opts.ObservationDays,
	})
	if err != nil {
		t.Fatalf("跑 CLI 主路径失败: %v", err)
	}

	if len(product.Verdicts) != len(main.Verdicts) {
		t.Fatalf("benchmark 判了 %d 台，CLI 主路径判了 %d 台，两条路径对不上",
			len(product.Verdicts), len(main.Verdicts))
	}
	for i := range product.Verdicts {
		a, b := product.Verdicts[i], main.Verdicts[i]
		if a.AssetNo != b.AssetNo || a.Verdict != b.Verdict {
			t.Errorf("第 %d 条判定不一致：benchmark %s/%s，CLI %s/%s",
				i, a.AssetNo, a.Verdict, b.AssetNo, b.Verdict)
		}
	}
}

// TestBenchmarkCommandProducesReportAndDiff 跑一遍 benchmark 子命令，产物
// 要齐全，报告里要有三种耗时与逐台差异清单。
func TestBenchmarkCommandProducesReportAndDiff(t *testing.T) {
	dir := genBenchmarkCorpus(t)
	out := t.TempDir()

	if err := runBenchmark([]string{"--samples", dir, "--out-dir", out}); err != nil {
		t.Fatalf("跑 benchmark 子命令失败: %v", err)
	}

	reportPath := filepath.Join(out, "benchmark.md")
	body, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("读报告失败: %v", err)
	}
	text := string(body)
	for _, want := range []string{
		"# 设备使用强度判定 · 人工拼表 vs 本产品 对照报告",
		"人工拼表（现有做法）",
		"本产品首次判定",
		"人工口径变更后重做",
		"本产品改阈值后重算",
		"本产品换基线算法后重算",
		"压缩倍数",
		"误报与漏报清单",
		"逐台差异",
		"敏感度分析",
		"复现方式",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里少了「%s」", want)
		}
	}

	diffPath := filepath.Join(out, "benchmark-diff.csv")
	raw, err := os.ReadFile(diffPath)
	if err != nil {
		t.Fatalf("读差异表失败: %v", err)
	}
	if !bytes.Contains(raw, []byte("vendor_code,asset_no,truth,manual_verdict,product_verdict")) {
		t.Error("差异表表头不对")
	}
	if !bytes.Contains(raw, []byte("manual_false_positive")) {
		t.Error("差异表里没有人工误报的分类")
	}
}

// TestBenchmarkDiffCSVIsByteIdentical 差异表要逐字节可复现 —— 它是评审材料，
// 两份不一样的文件说不清哪份算数。
func TestBenchmarkDiffCSVIsByteIdentical(t *testing.T) {
	dir := genBenchmarkCorpus(t)
	outA, outB := t.TempDir(), t.TempDir()
	if err := runBenchmark([]string{"--samples", dir, "--out-dir", outA}); err != nil {
		t.Fatalf("跑 benchmark 子命令失败: %v", err)
	}
	if err := runBenchmark([]string{"--samples", dir, "--out-dir", outB}); err != nil {
		t.Fatalf("跑 benchmark 子命令失败: %v", err)
	}
	a, err := os.ReadFile(filepath.Join(outA, "benchmark-diff.csv"))
	if err != nil {
		t.Fatalf("读差异表失败: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(outB, "benchmark-diff.csv"))
	if err != nil {
		t.Fatalf("读差异表失败: %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Error("两次跑出来的差异表不一致")
	}
}

// TestBenchmarkGenIsDeterministic 基准集生成必须确定性 —— 数字要能复现。
func TestBenchmarkGenIsDeterministic(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	if err := runBenchmarkGen([]string{"--out", a}); err != nil {
		t.Fatalf("生成基准集失败: %v", err)
	}
	if err := runBenchmarkGen([]string{"--out", b}); err != nil {
		t.Fatalf("生成基准集失败: %v", err)
	}
	for _, name := range []string{benchmark.UsageFileName, benchmark.LedgerFileName, benchmark.TruthFileName} {
		ra, err := os.ReadFile(filepath.Join(a, name))
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		rb, err := os.ReadFile(filepath.Join(b, name))
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		if !bytes.Equal(ra, rb) {
			t.Errorf("%s 两次生成不一致", name)
		}
	}
}

// TestBenchmarkRespectsManualCostParameters 改人工耗时参数，报告里的数字
// 要跟着变 —— 报告里的每个数字都随这组参数走。
func TestBenchmarkRespectsManualCostParameters(t *testing.T) {
	dir := genBenchmarkCorpus(t)
	fast, slow := t.TempDir(), t.TempDir()

	if err := runBenchmark([]string{"--samples", dir, "--out-dir", fast,
		"--manual-seconds-per-device", "10", "--manual-seconds-per-row", "0.2"}); err != nil {
		t.Fatalf("跑 benchmark 子命令失败: %v", err)
	}
	if err := runBenchmark([]string{"--samples", dir, "--out-dir", slow,
		"--manual-seconds-per-device", "90", "--manual-seconds-per-row", "1.5"}); err != nil {
		t.Fatalf("跑 benchmark 子命令失败: %v", err)
	}

	fastBody, err := os.ReadFile(filepath.Join(fast, "benchmark.md"))
	if err != nil {
		t.Fatalf("读报告失败: %v", err)
	}
	slowBody, err := os.ReadFile(filepath.Join(slow, "benchmark.md"))
	if err != nil {
		t.Fatalf("读报告失败: %v", err)
	}
	if bytes.Equal(fastBody, slowBody) {
		t.Error("改了人工耗时参数，两份报告却一模一样")
	}
	if !strings.Contains(string(fastBody), "| 每台设备固定开销 | 10 秒 |") {
		t.Error("报告里的耗时模型参数没跟着命令行参数变")
	}
	if !strings.Contains(string(slowBody), "| 每台设备固定开销 | 90 秒 |") {
		t.Error("报告里的耗时模型参数没跟着命令行参数变")
	}
}
