package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 同类设备同期基线（peer_window）的命令行贯通测试。
//
// 这一条守的是三件事：
//
//  1. **盲区真的被补上了**：一台一直很闲的设备，自身同期基线同样低、比不出
//     闲置；放到同型号同科室的设备池里横向比就比得出来了。ZC-P3 就是这台。
//  2. **排除态真的不进池**：返修停机的机器用得少是应该的，算进池子会把
//     同侪里真在用的设备一起拖成「闲置」。
//  3. **池子不够就说不够**：同型号同科室只有它一台时，报「设备池为空」并
//     标成数据不全 —— 拿一台设备的量当全组的参照系，是把个案当结论。

// peerSamplesDir 同类设备池样例目录。
const peerSamplesDir = "../../tests/samples/peers"

// runPeerBaselineCLI 跑一次 baseline --algorithm peer_window，读回 JSON。
func runPeerBaselineCLI(t *testing.T, samples string, extra ...string) baselineReport {
	t.Helper()
	out := filepath.Join(t.TempDir(), "peer-baseline.json")
	restore := captureStdout(t, out)
	defer restore()

	args := append([]string{"--algorithm", "peer_window", "--samples", samples, "--json"}, extra...)
	if err := runBaseline(args); err != nil {
		t.Fatalf("baseline --algorithm peer_window 失败: %v", err)
	}
	restore()

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出失败: %v", err)
	}
	var rep baselineReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, raw)
	}
	return rep
}

// peerDevice 取某台设备的基线结果。
func peerDevice(t *testing.T, rep baselineReport, asset string) baselineDevice {
	t.Helper()
	for _, d := range rep.Devices {
		if d.AssetNo == asset {
			return d
		}
	}
	t.Fatalf("输出里没有设备 %s", asset)
	return baselineDevice{}
}

// TestPeerBaselineCLI 横向对比：闲置的那台比得出，同侪的量是参照系。
func TestPeerBaselineCLI(t *testing.T) {
	rep := runPeerBaselineCLI(t, peerSamplesDir)

	if rep.Algorithm != "peer_window" {
		t.Fatalf("算法 = %q，应为 peer_window", rep.Algorithm)
	}

	// ZC-P3 每天 1 台次，同池的 ZC-P1 每天 10 台次、ZC-P2 每天 12 台次。
	// 参照值 = 中位数(10, 12) = 11。
	d := peerDevice(t, rep, "ZC-P3")
	if !d.Usable {
		t.Fatalf("ZC-P3 的基线应可用：%s", d.Reason)
	}
	if d.BaselineDailyAvg != 11 {
		t.Fatalf("ZC-P3 的同类设备基线 = %v，应为 11", d.BaselineDailyAvg)
	}
	if d.PeerCount != 2 {
		t.Fatalf("ZC-P3 的参照设备 %d 台，应为 2", d.PeerCount)
	}
	if d.RecentAvg != 1 {
		t.Fatalf("ZC-P3 的近期日均 = %v，应为 1", d.RecentAvg)
	}
	if d.ThresholdLine != 3.3 {
		t.Fatalf("ZC-P3 的阈值线 = %v，应为 3.3（基线 11 × 阈值 0.3）", d.ThresholdLine)
	}
	// 这就是「一直很闲」的机器比得出来的地方：自身同期基线是 1，比不出；
	// 同类设备参照是 11，1 < 3.3 → 闲置嫌疑。
	if !(d.RecentAvg < d.ThresholdLine) {
		t.Fatalf("ZC-P3 的近期日均 %v 应低于阈值线 %v", d.RecentAvg, d.ThresholdLine)
	}
	if d.Cohort != "型号 DR-500 @ 科室 1001" {
		t.Fatalf("ZC-P3 的设备池 = %q", d.Cohort)
	}
	if d.CohortSize != 4 {
		t.Fatalf("ZC-P3 的同池台数 = %d，应为 4", d.CohortSize)
	}
	if d.ExcludedCount != 1 {
		t.Fatalf("ZC-P3 的排除台数 = %d，应为 1（ZC-P4 返修停机）", d.ExcludedCount)
	}

	// 参照明细里不能有本机，也不能有被排除的 ZC-P4。
	for _, p := range d.Peers {
		if p.AssetNo == "ZC-P3" || p.AssetNo == "ZC-P4" {
			t.Fatalf("参照明细里不该出现 %s：%+v", p.AssetNo, d.Peers)
		}
	}
}

// TestPeerBaselineCLIR6ExcludedNotInPool 排除态设备不进参照集。
//
// ZC-P4 每天 0 台次（返修停机）。它要是进了池子，ZC-P1 的参照值会从
// 中位数(1, 12) = 6.5 掉到中位数(0, 1, 12) = 1 —— 同侪里明明在用的机器
// 全被判成闲置。
func TestPeerBaselineCLIR6ExcludedNotInPool(t *testing.T) {
	rep := runPeerBaselineCLI(t, peerSamplesDir)

	d := peerDevice(t, rep, "ZC-P1")
	if !d.Usable {
		t.Fatalf("ZC-P1 的基线应可用：%s", d.Reason)
	}
	if d.BaselineDailyAvg != 6.5 {
		t.Fatalf("ZC-P1 的同类设备基线 = %v，应为 6.5（中位数(1,12)，排除态的 ZC-P4 不进池）", d.BaselineDailyAvg)
	}
	for _, p := range d.Peers {
		if p.AssetNo == "ZC-P4" {
			t.Fatalf("返修停机的 ZC-P4 不该进参照集：%+v", d.Peers)
		}
	}
	// 排除态的设备这一期不判闲置，不出基线。
	for _, dev := range rep.Devices {
		if dev.AssetNo == "ZC-P4" {
			t.Fatalf("ZC-P4 本期不判闲置，不该出现在基线结果里")
		}
	}
}

// TestPeerBaselineCLIPoolEmpty 池为空 → 报「设备池为空」并标成数据不全。
func TestPeerBaselineCLIPoolEmpty(t *testing.T) {
	rep := runPeerBaselineCLI(t, peerSamplesDir)

	d := peerDevice(t, rep, "ZC-P7")
	if d.Usable {
		t.Fatalf("同型号同科室只有它一台时不该出基线")
	}
	if d.ReasonCode != "peer_pool_empty" {
		t.Fatalf("原因码 = %q，应为 peer_pool_empty", d.ReasonCode)
	}
	if !d.DataIncomplete {
		t.Fatalf("池为空应标为数据不全")
	}
	if d.BaselineDailyAvg != 0 || d.ThresholdLine != 0 {
		t.Fatalf("池为空时基线与阈值线必须清零，实际 %v / %v", d.BaselineDailyAvg, d.ThresholdLine)
	}
}

// TestPeerBaselineCLIMinPoolThreshold 参照台数不足下限 → 设备池不足。
func TestPeerBaselineCLIMinPoolThreshold(t *testing.T) {
	rep := runPeerBaselineCLI(t, peerSamplesDir, "--peer-min-pool", "3")

	d := peerDevice(t, rep, "ZC-P3")
	if d.Usable {
		t.Fatalf("参照只有 2 台、下限 3 台时不该出基线")
	}
	if d.ReasonCode != "peer_pool_insufficient" {
		t.Fatalf("原因码 = %q，应为 peer_pool_insufficient", d.ReasonCode)
	}
	if !d.DataIncomplete {
		t.Fatalf("池不足应标为数据不全")
	}
}

// TestPeerBaselineCLIDeterministic 同一份数据两次跑出来逐字段一致。
func TestPeerBaselineCLIDeterministic(t *testing.T) {
	a := runPeerBaselineCLI(t, peerSamplesDir)
	b := runPeerBaselineCLI(t, peerSamplesDir)

	if len(a.Devices) != len(b.Devices) {
		t.Fatalf("两次结果的设备台数不同：%d 与 %d", len(a.Devices), len(b.Devices))
	}
	for i := range a.Devices {
		x, y := a.Devices[i], b.Devices[i]
		if x.AssetNo != y.AssetNo || x.BaselineDailyAvg != y.BaselineDailyAvg ||
			x.ThresholdLine != y.ThresholdLine || x.Basis != y.Basis {
			t.Fatalf("两次结果不一致：%+v 与 %+v", x, y)
		}
	}
}

// TestPeerBaselineCLIPeerWindowLonger 参照窗口可以比近期窗口长。
//
// 规则表达式 `baseline_peer(usage_count[90d])` 里的 90 就是这个参数：
// 拿同侪的长期水平作参照，而不是只比这一段。
func TestPeerBaselineCLIPeerWindowLonger(t *testing.T) {
	rep := runPeerBaselineCLI(t, peerSamplesDir, "--peer-window-days", "61")

	d := peerDevice(t, rep, "ZC-P3")
	if !d.Usable {
		t.Fatalf("ZC-P3 的基线应可用：%s", d.Reason)
	}
	if d.PeerWindow == "" {
		t.Fatalf("输出里应有参照窗口")
	}
	// 61 天参照窗口下，ZC-P1 的日均 = (31×10 + 30×10) / 61 = 10；
	// ZC-P2 = (31×12 + 30×12) / 61 = 12；中位数仍是 11。
	if d.BaselineDailyAvg != 11 {
		t.Fatalf("61 天参照窗口下基线 = %v，应为 11", d.BaselineDailyAvg)
	}
	// 本机窗口仍是 30 天。
	if d.RecentWindow == d.PeerWindow {
		t.Fatalf("本机窗口 %s 与参照窗口 %s 应不是同一段", d.RecentWindow, d.PeerWindow)
	}
}
