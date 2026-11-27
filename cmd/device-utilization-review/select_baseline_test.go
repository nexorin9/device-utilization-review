package main

// 基线口径选定（select-baseline）与滚动中位数基线的命令行贯通测试。
//
// 这一条守的是「口径不替科室选」这件事在命令行上真的成立：
//
//  1. **没选定就没有参照系**：不写算法、不给档案，直接报「口径未选定」，
//     闲置规则不启用 —— 不悄悄按一种算法跑起来。
//  2. **谁在什么时候定的**：登记与生效都留痕，换算法要能看出从哪种改成哪种。
//  3. **滚动中位数能单独跑**：第三种基线算法在命令行上可用，输出可核对。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runSelectBaselineCLI 跑一次 select-baseline，读回终端输出。
func runSelectBaselineCLI(t *testing.T, args ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "select-baseline.txt")
	restore := captureStdout(t, out)
	defer restore()
	if err := runSelectBaseline(args); err != nil {
		restore()
		t.Fatalf("select-baseline 失败: %v", err)
	}
	restore()
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出失败: %v", err)
	}
	return string(raw)
}

// TestSelectBaselineRequiresAlgorithm 没写算法 → 报「口径未选定」。
func TestSelectBaselineRequiresAlgorithm(t *testing.T) {
	err := runSelectBaseline([]string{"--archive", t.TempDir(), "--by", "设备科 李工"})
	if err == nil {
		t.Fatal("没写基线算法却登记成功了：口径不替科室选")
	}
	if !strings.Contains(err.Error(), "BASELINE_NOT_SELECTED") {
		t.Fatalf("错误码不对: %v", err)
	}
	if !strings.Contains(err.Error(), "self_prev_window") {
		t.Fatalf("错误信息没列出在册的算法名: %v", err)
	}
}

// TestSelectBaselineRequiresSelectedBy 没写选定人 → 拒收。
func TestSelectBaselineRequiresSelectedBy(t *testing.T) {
	err := runSelectBaseline([]string{"--archive", t.TempDir(), "--algorithm", "self_prev_window"})
	if err == nil {
		t.Fatal("没写选定人却登记成功了：口径要有人署名")
	}
	if !strings.Contains(err.Error(), "BASELINE_NOT_SELECTED") {
		t.Fatalf("错误码不对: %v", err)
	}
}

// TestSelectBaselineUnknownAlgorithm 未登记的算法 → 拒收。
func TestSelectBaselineUnknownAlgorithm(t *testing.T) {
	err := runSelectBaseline([]string{
		"--archive", t.TempDir(),
		"--algorithm", "last_year",
		"--by", "设备科 李工",
	})
	if err == nil {
		t.Fatal("未登记的基线算法却登记成功了")
	}
	if !strings.Contains(err.Error(), "RULE_SET_BASELINE_UNKNOWN") {
		t.Fatalf("错误码不对: %v", err)
	}
}

// TestSelectBaselineRejectsThresholdOutOfRange 阈值不合法 → 拒收。
func TestSelectBaselineRejectsThresholdOutOfRange(t *testing.T) {
	for _, bad := range []string{"0", "-0.2", "1.5"} {
		err := runSelectBaseline([]string{
			"--archive", t.TempDir(),
			"--algorithm", "self_prev_window",
			"--by", "设备科 李工",
			"--threshold", bad,
		})
		if err == nil {
			t.Fatalf("阈值 %s 不合法却登记成功了", bad)
		}
	}
}

// TestSelectBaselineRegistersAndActivates 登记并生效一版口径。
func TestSelectBaselineRegistersAndActivates(t *testing.T) {
	archive := t.TempDir()
	text := runSelectBaselineCLI(t,
		"--archive", archive,
		"--algorithm", "self_prev_window",
		"--by", "设备科 李工",
		"--window-days", "30",
		"--threshold", "0.3",
		"--effective-at", "2026-01-15",
		"--summary", "首版口径：跟这台机器自己比",
	)
	if !strings.Contains(text, "基线口径已登记并生效") {
		t.Fatalf("输出没说明登记并生效: %s", text)
	}
	if !strings.Contains(text, "设备科 李工") {
		t.Fatalf("输出里没有选定人: %s", text)
	}
	if !strings.Contains(text, "窗口 30 天") {
		t.Fatalf("输出里没有口径参数: %s", text)
	}

	// 档案落盘：版本档案 + 审计链。
	if _, err := os.Stat(filepath.Join(archive, "selections.json")); err != nil {
		t.Fatalf("口径档案没落盘: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archive, "audit-chain.jsonl")); err != nil {
		t.Fatalf("口径变更审计链没落盘: %v", err)
	}

	// --list 看得到当前生效版本。
	listText := runSelectBaselineCLI(t, "--archive", archive, "--list")
	if !strings.Contains(listText, "当前生效口径") {
		t.Fatalf("--list 没打印当前生效口径: %s", listText)
	}
	if !strings.Contains(listText, "自身同期") {
		t.Fatalf("--list 里没有当前生效的基线算法: %s", listText)
	}
	if !strings.Contains(listText, "口径变更留痕: 1 条") {
		t.Fatalf("--list 里留痕条数不对: %s", listText)
	}
}

// TestSelectBaselineChangeTrailRecorded 换算法 → 留痕记清从哪种改成哪种。
func TestSelectBaselineChangeTrailRecorded(t *testing.T) {
	archive := t.TempDir()
	runSelectBaselineCLI(t,
		"--archive", archive,
		"--algorithm", "self_prev_window",
		"--by", "设备科 李工",
		"--effective-at", "2026-01-15",
	)
	text := runSelectBaselineCLI(t,
		"--archive", archive,
		"--algorithm", "peer_window",
		"--by", "设备科 王工",
		"--effective-at", "2026-02-01",
		"--summary", "改用同型号同科室设备池作参照",
	)
	if !strings.Contains(text, "变更留痕") {
		t.Fatalf("输出里没有变更留痕: %s", text)
	}
	if !strings.Contains(text, "self_prev_window") || !strings.Contains(text, "peer_window") {
		t.Fatalf("变更留痕没写清从哪种改成哪种: %s", text)
	}

	// 审计链落盘两条：首次选定 + 换算法。
	raw, err := os.ReadFile(filepath.Join(archive, "audit-chain.jsonl"))
	if err != nil {
		t.Fatalf("读审计链失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("审计链 %d 条，期望 2 条", len(lines))
	}
	if !strings.Contains(lines[1], `"from_algorithm":"self_prev_window"`) {
		t.Fatalf("第二条留痕没记变更前的算法: %s", lines[1])
	}
	if !strings.Contains(lines[1], `"to_algorithm":"peer_window"`) {
		t.Fatalf("第二条留痕没记变更后的算法: %s", lines[1])
	}
}

// TestSelectBaselineListWithoutAnySelection 档案里一版都没登记 → 明说未启用。
func TestSelectBaselineListWithoutAnySelection(t *testing.T) {
	text := runSelectBaselineCLI(t, "--archive", t.TempDir(), "--list")
	if !strings.Contains(text, "闲置规则未启用") {
		t.Fatalf("没登记过口径时该明说闲置规则未启用: %s", text)
	}
}

// TestBaselineWithoutSelectedAlgorithmRefuses 没选定口径 → 报「口径未选定」。
//
// 这是「缺省不启用」在运行时的落点：不写 --algorithm、口径档案里也没有
// 生效版本时，baseline 子命令直接拒绝 —— 不悄悄按一种算法跑起来。
func TestBaselineWithoutSelectedAlgorithmRefuses(t *testing.T) {
	// 不给 --algorithm、不给 --archive、也没有配置文件（走内置缺省，
	// 内置缺省里 baseline_algorithm 是空的）→ 口径未选定。
	err := runBaseline([]string{"--samples", "../../tests/samples"})
	if err == nil {
		t.Fatal("没选定口径却算出了基线：闲置规则不该默默启用")
	}
	if !strings.Contains(err.Error(), "BASELINE_NOT_SELECTED") {
		t.Fatalf("错误码不对: %v", err)
	}
	if !strings.Contains(err.Error(), "闲置规则不启用") {
		t.Fatalf("错误信息没点明闲置规则不启用: %v", err)
	}
}

// TestBaselineRollingMedianCLI 滚动中位数基线：命令行能跑，输出可核对。
func TestBaselineRollingMedianCLI(t *testing.T) {
	out := filepath.Join(t.TempDir(), "rolling.json")
	restore := captureStdout(t, out)
	err := runBaseline([]string{
		"--algorithm", "rolling_median",
		"--samples", "../../tests/samples",
		"--window-days", "30",
		"--window-count", "3",
		"--json",
	})
	restore()
	if err != nil {
		t.Fatalf("baseline --algorithm rolling_median 失败: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出失败: %v", err)
	}
	var rep rollingReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, raw)
	}
	if rep.Algorithm != "rolling_median" {
		t.Fatalf("算法 = %q，期望 rolling_median", rep.Algorithm)
	}
	if rep.WindowCount != 3 {
		t.Fatalf("窗口段数 = %d，期望 3", rep.WindowCount)
	}
	if len(rep.Devices) == 0 {
		t.Fatal("一台设备都没算出来")
	}
	for _, d := range rep.Devices {
		if d.AssetNo == "" {
			t.Fatal("结果里没有资产编号")
		}
		if !d.Usable {
			// 不可用也要给得出原因：设备科看得懂为什么这台没算出来。
			if d.Reason == "" {
				t.Fatalf("设备 %s 基线不可用却没给原因", d.AssetNo)
			}
			continue
		}
		if d.Basis == "" {
			t.Fatalf("设备 %s 的依据句是空的", d.AssetNo)
		}
		if !strings.Contains(d.Basis, "滚动中位数基线") {
			t.Fatalf("设备 %s 的依据句没点明是滚动中位数: %s", d.AssetNo, d.Basis)
		}
		if d.UsedWindows < 2 {
			t.Fatalf("设备 %s 参与中位数的窗口只有 %d 段，不该出基线", d.AssetNo, d.UsedWindows)
		}
	}
}

// TestBaselineRollingMedianUsesSelectionArchive 口径档案里生效的版本决定算法。
//
// 命令行没写 --algorithm 时，用档案里当前生效的那一版 —— 设备科书面选定
// 什么，就按什么算。
func TestBaselineRollingMedianUsesSelectionArchive(t *testing.T) {
	archive := t.TempDir()
	runSelectBaselineCLI(t,
		"--archive", archive,
		"--algorithm", "rolling_median",
		"--by", "设备科 李工",
		"--window-days", "30",
		"--window-count", "3",
		"--threshold", "0.3",
	)
	out := filepath.Join(t.TempDir(), "rolling-archive.json")
	restore := captureStdout(t, out)
	err := runBaseline([]string{
		"--archive", archive,
		"--samples", "../../tests/samples",
		"--json",
	})
	restore()
	if err != nil {
		t.Fatalf("按档案里的口径算基线失败: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出失败: %v", err)
	}
	var rep rollingReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, raw)
	}
	if rep.Algorithm != "rolling_median" {
		t.Fatalf("算法 = %q，期望 rolling_median（应取自口径档案）", rep.Algorithm)
	}
	if rep.WindowCount != 3 {
		t.Fatalf("窗口段数 = %d，期望 3（应取自口径档案）", rep.WindowCount)
	}
}

// TestBaselineArchiveWithoutActiveVersionRefuses 档案里一版都没生效 → 拒绝。
func TestBaselineArchiveWithoutActiveVersionRefuses(t *testing.T) {
	err := runBaseline([]string{
		"--archive", t.TempDir(),
		"--samples", "../../tests/samples",
	})
	if err == nil {
		t.Fatal("档案里没有生效版本却算出了基线")
	}
	if !strings.Contains(err.Error(), "BASELINE_NOT_SELECTED") {
		t.Fatalf("错误码不对: %v", err)
	}
}
