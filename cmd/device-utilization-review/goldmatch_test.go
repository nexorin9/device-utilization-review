package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goldmatch 子命令的命令行贯通测试。
//
// 守的是「先证明判得对」这条纪律的**对外契约**：
//
//  1. 随包金标准跑一遍要**退出码 0**（三个数达标），并落三份产物；
//  2. 整版口径改坏后要**退出码非 0**，且误判清单逐条给出用例编号；
//  3. 用例集读不出来要**报错退出** —— 没跑过的对拍不等于通过对拍。
//
// CI 与合入流程靠退出码判断，靠 stdout 里的话判断就等于没有契约。

// shippedGoldCases 随包发布的金标准用例集。
func shippedGoldCases() string {
	return filepath.Join("..", "..", "tests", "gold", "cases.jsonl")
}

// captureGoldMatchStdout 把标准输出重定向到文件，返回读回内容的函数。
func captureGoldMatchStdout(t *testing.T) func() string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("建输出文件失败: %v", err)
	}
	old := os.Stdout
	os.Stdout = f
	return func() string {
		os.Stdout = old
		f.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读输出失败: %v", err)
		}
		return string(data)
	}
}

// TestGoldMatchCommandPassesOnShippedGold 随包金标准要对得上，退出码 0。
func TestGoldMatchCommandPassesOnShippedGold(t *testing.T) {
	dir := t.TempDir()
	restore := captureGoldMatchStdout(t)
	err := runGoldMatch([]string{
		"--cases", shippedGoldCases(),
		"--out", filepath.Join(dir, "gold-matrix.json"),
		"--md", filepath.Join(dir, "gold-matrix.md"),
		"--mistakes", filepath.Join(dir, "gold-mistakes.jsonl"),
	})
	out := restore()
	if err != nil {
		t.Fatalf("随包金标准对拍没过（退出码应为 0）: %v\n%s", err, out)
	}
	for _, s := range []string{"precision", "recall", "拒判率", "混淆矩阵"} {
		if !strings.Contains(out, s) {
			t.Errorf("输出里少了 %q", s)
		}
	}
	// 三份产物都要落盘。
	for _, f := range []string{"gold-matrix.json", "gold-matrix.md", "gold-mistakes.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("产物 %s 没落盘: %v", f, err)
		}
	}
}

// TestGoldMatchCommandFailsOnBrokenCaliber 口径改坏了要退出码非 0。
//
// 这一条是门槛的防线：设备科改完阈值跑对拍，看到的必须是「没过」，
// 而不是一张看着挺漂亮的混淆矩阵。
func TestGoldMatchCommandFailsOnBrokenCaliber(t *testing.T) {
	dir := t.TempDir()
	ovPath := filepath.Join(dir, "broken.yaml")
	body := "defaults:\n  threshold: 0.02\n"
	if err := os.WriteFile(ovPath, []byte(body), 0o644); err != nil {
		t.Fatalf("写口径覆盖文件失败: %v", err)
	}
	mistakesPath := filepath.Join(dir, "gold-mistakes.jsonl")

	restore := captureGoldMatchStdout(t)
	err := runGoldMatch([]string{
		"--cases", shippedGoldCases(),
		"--out", filepath.Join(dir, "gold-matrix.json"),
		"--md", filepath.Join(dir, "gold-matrix.md"),
		"--mistakes", mistakesPath,
		"--override", ovPath,
	})
	out := restore()
	if err == nil {
		t.Fatalf("口径改坏了却退出码 0（应为非 0）\n%s", out)
	}
	if !errors.Is(err, errGoldMatchFailed) {
		t.Errorf("退出原因不是「没过门槛」: %v", err)
	}
	if !strings.Contains(out, "没过门槛") {
		t.Errorf("输出里没有点明没过门槛:\n%s", out)
	}
	// 误判清单要逐条给出用例编号。
	data, rerr := os.ReadFile(mistakesPath)
	if rerr != nil {
		t.Fatalf("读误判清单失败: %v", rerr)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		t.Fatalf("误判清单只有 %d 行，期望有多条", len(lines))
	}
	if !strings.Contains(lines[0], "case_id") {
		t.Errorf("误判清单第一行没有 case_id: %s", lines[0])
	}
}

// TestGoldMatchCommandErrorsOnMissingCases 用例集读不出来要报错退出。
func TestGoldMatchCommandErrorsOnMissingCases(t *testing.T) {
	dir := t.TempDir()
	restore := captureGoldMatchStdout(t)
	err := runGoldMatch([]string{
		"--cases", filepath.Join(dir, "不存在.jsonl"),
		"--out", filepath.Join(dir, "gold-matrix.json"),
		"--md", filepath.Join(dir, "gold-matrix.md"),
		"--mistakes", filepath.Join(dir, "gold-mistakes.jsonl"),
	})
	restore()
	if err == nil {
		t.Fatal("用例集读不出来却退出码 0 —— 没跑过的对拍不等于通过对拍")
	}
	if errors.Is(err, errGoldMatchFailed) {
		t.Errorf("用例集读不出来不该报「没过门槛」: %v", err)
	}
}

// TestGoldMatchCommandRejectsUnknownOverrideCase 覆盖文件点了不存在的用例要报错。
func TestGoldMatchCommandRejectsUnknownOverrideCase(t *testing.T) {
	dir := t.TempDir()
	ovPath := filepath.Join(dir, "ov.yaml")
	if err := os.WriteFile(ovPath, []byte("cases:\n  G999:\n    threshold: 0.5\n"), 0o644); err != nil {
		t.Fatalf("写口径覆盖文件失败: %v", err)
	}
	restore := captureGoldMatchStdout(t)
	err := runGoldMatch([]string{
		"--cases", shippedGoldCases(),
		"--out", filepath.Join(dir, "gold-matrix.json"),
		"--md", filepath.Join(dir, "gold-matrix.md"),
		"--mistakes", filepath.Join(dir, "gold-mistakes.jsonl"),
		"--override", ovPath,
	})
	restore()
	if err == nil {
		t.Fatal("覆盖文件点了不存在的用例却退出码 0")
	}
}
