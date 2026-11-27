package main

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"device-utilization-review/internal/baseline"
)

// 三基线横向对比的命令行贯通测试。
//
// 这一条守的是三件事：
//
//  1. **对比表真的落盘**：CSV 与 JSON 两份，行是设备、列是三种基线，
//     每行带结论与相反标记 —— 主管裁定口径时看的就是这张表。
//  2. **相反的设备真的被标出来**：同类设备池样例里 ZC-P3（一直很闲）与
//     ZC-P6（比不过同池那台）两种口径结论相反，表里必须点名。
//  3. **可复现**：同一份输入两次跑，文件逐字节一致 —— 这张表要进评审材料，
//     两次导出对不上就引不动。

// compareSamplesDir 同类设备池样例目录（三种参照系在这里才拉得开）。
const compareSamplesDir = "../../tests/samples/peers"

// mainSamplesDir 主竖切样例目录（一个型号一台机器的常态）。
const mainSamplesDir = "../../tests/samples"

// runBaselineCompareCLI 跑一次 baseline-compare，返回 CSV 与 JSON 的路径。
func runBaselineCompareCLI(t *testing.T, samples, outPath string, extra ...string) (string, string) {
	t.Helper()
	restore := captureStdout(t, filepath.Join(t.TempDir(), "stdout.txt"))
	args := append([]string{"--samples", samples, "--out", outPath}, extra...)
	err := runBaselineCompare(args)
	restore()
	if err != nil {
		t.Fatalf("baseline-compare 失败: %v", err)
	}
	jsonPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".json"
	return outPath, jsonPath
}

// TestBaselineCompareCLIWritesTable 对比表落盘：列齐、行齐、相反的点名。
func TestBaselineCompareCLIWritesTable(t *testing.T) {
	dir := t.TempDir()
	csvPath, jsonPath := runBaselineCompareCLI(t, compareSamplesDir, filepath.Join(dir, "baseline-compare.csv"))

	// CSV：表头 + 每台设备一行。
	f, err := os.Open(csvPath)
	if err != nil {
		t.Fatalf("打开对比表失败: %v", err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("读对比表失败: %v", err)
	}
	if len(rows) < 2 {
		t.Fatalf("对比表至少应有表头 + 1 行数据，实际 %d 行", len(rows))
	}
	for i, want := range baseline.CompareCSVHeader {
		if rows[0][i] != want {
			t.Fatalf("第 %d 列表头 = %q，应为 %q", i, rows[0][i], want)
		}
	}

	// JSON：机器可读版本带统计。
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("读 JSON 失败: %v", err)
	}
	var summary baseline.CompareSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	if summary.Stats.Devices != len(rows)-1 {
		t.Fatalf("统计里的设备台数 %d 与 CSV 行数 %d 不一致", summary.Stats.Devices, len(rows)-1)
	}
	if len(summary.Algorithms) != 3 {
		t.Fatalf("算法清单应为 3 种，实际 %d", len(summary.Algorithms))
	}

	// 相反的设备：ZC-P3 与 ZC-P6 两种口径结论相反。
	if summary.Stats.OppositeDevices != 2 {
		t.Fatalf("结论相反的设备应为 2 台，实际 %d", summary.Stats.OppositeDevices)
	}
	opposite := map[string]bool{}
	for _, d := range summary.Devices {
		if d.Opposite {
			opposite[d.AssetNo] = true
		}
	}
	for _, want := range []string{"ZC-P3", "ZC-P6"} {
		if !opposite[want] {
			t.Fatalf("设备 %s 两种口径结论相反，对比表里必须点名", want)
		}
	}
	// ZC-P3 的方向：自身同期判不闲置、同类设备同期判闲置。
	for _, d := range summary.Devices {
		if d.AssetNo != "ZC-P3" {
			continue
		}
		if d.Self.Conclusion != baseline.CompareConclusionNotIdle {
			t.Fatalf("ZC-P3 自身同期结论 = %s，应为 not_idle", d.Self.Conclusion)
		}
		if d.Peer.Conclusion != baseline.CompareConclusionIdle {
			t.Fatalf("ZC-P3 同类设备同期结论 = %s，应为 idle", d.Peer.Conclusion)
		}
		if len(d.OppositePairs) != 1 || d.OppositePairs[0].Type != baseline.OppositeTypeShouldNotIdle {
			t.Fatalf("ZC-P3 的相反类型应为 %s，实际 %+v", baseline.OppositeTypeShouldNotIdle, d.OppositePairs)
		}
	}
}

// TestBaselineCompareCLIIsReproducible 同一份输入两次跑，文件逐字节一致。
func TestBaselineCompareCLIIsReproducible(t *testing.T) {
	dir := t.TempDir()
	csvA, jsonA := runBaselineCompareCLI(t, compareSamplesDir, filepath.Join(dir, "a.csv"))
	csvB, jsonB := runBaselineCompareCLI(t, compareSamplesDir, filepath.Join(dir, "b.csv"))

	for _, pair := range [][2]string{{csvA, csvB}, {jsonA, jsonB}} {
		b1, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatalf("读 %s 失败: %v", pair[0], err)
		}
		b2, err := os.ReadFile(pair[1])
		if err != nil {
			t.Fatalf("读 %s 失败: %v", pair[1], err)
		}
		if string(b1) != string(b2) {
			t.Fatalf("两次跑出来的 %s 不是逐字节一致", pair[0])
		}
	}
}

// TestBaselineCompareCLIPeerColumnInsufficientOnMainSamples 主样例里每个型号
// 只有一台机器，同类设备参照用不了 —— 必须报「数据不全」，不能假装有结论。
//
// 这一条守的是「拿不出参照系时不出闲置结论」：主样例 8 台设备的同类设备
// 那一列全是数据不全，因此结论相反设备数为 0。
func TestBaselineCompareCLIPeerColumnInsufficientOnMainSamples(t *testing.T) {
	dir := t.TempDir()
	csvPath, jsonPath := runBaselineCompareCLI(t, mainSamplesDir, filepath.Join(dir, "baseline-compare.csv"))

	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("读 JSON 失败: %v", err)
	}
	var summary baseline.CompareSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	if summary.Stats.Devices == 0 {
		t.Fatalf("主样例应有参与对比的设备")
	}
	peer := summary.Stats.ConclusionByAlgorithm[baseline.AlgorithmPeerWindow]
	if peer[baseline.CompareConclusionInsufficientData] != summary.Stats.Devices {
		t.Fatalf("主样例每个型号只有一台机器，同类设备那一列应全是数据不全，实际 %+v", peer)
	}
	if summary.Stats.OppositeDevices != 0 {
		t.Fatalf("主样例的同类设备列全不可用，结论相反设备数应为 0，实际 %d", summary.Stats.OppositeDevices)
	}
	// 自身同期那一列在主样例上是有结论的（4 台闲置嫌疑）。
	self := summary.Stats.ConclusionByAlgorithm[baseline.AlgorithmSelfPrevWindow]
	if self[baseline.CompareConclusionIdle] == 0 {
		t.Fatalf("主样例的自身同期列应有闲置嫌疑设备，实际 %+v", self)
	}
	if _, err := os.Stat(csvPath); err != nil {
		t.Fatalf("对比表未落盘: %v", err)
	}
}

// TestBaselineCompareCLIJSONStdout --json 把结果打到标准输出。
func TestBaselineCompareCLIJSONStdout(t *testing.T) {
	out := filepath.Join(t.TempDir(), "stdout.json")
	restore := captureStdout(t, out)
	// 对比表也落到临时目录：不给 --out 时默认写 reports/，会把运行期产物
	// 落进源码树（发布前清理后一跑测试又冒出来）。
	compareOut := filepath.Join(t.TempDir(), "baseline-compare.csv")
	err := runBaselineCompare([]string{"--samples", compareSamplesDir, "--out", compareOut, "--json"})
	restore()
	if err != nil {
		t.Fatalf("baseline-compare --json 失败: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出失败: %v", err)
	}
	var summary baseline.CompareSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, raw)
	}
	if summary.Stats.OppositeDevices != 2 {
		t.Fatalf("标准输出里的结论相反设备数应为 2，实际 %d", summary.Stats.OppositeDevices)
	}
}
