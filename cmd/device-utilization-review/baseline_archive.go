package main

// 基线口径档案与规则集的核对。
//
// 为什么要有这道核对：规则集里写着两样东西 —— `baseline`（跟谁比）与
// `baseline_version`（用的是哪一版口径）。这两样可能对不上：
// 规则集写着「用滚动中位数」，引用的却是上一版「自身同期」的版本号。
// 这种规则集**照样能加载**，跑出来的结论却不是声明的那种参照系 ——
// 清单上每行都标着「滚动中位数」，实际算的是自身同期，三个月后没人查得出来。
//
// 所以：给了口径档案目录，就必须核对；没给就不核对（档案可能还没建）。
// 核对的是两件事：
//
//  1. 这一版口径登记过没有（没登记 = 口径没被设备科书面选定过）；
//  2. 这一版的算法与规则里写的基线算法对不对得上。

import (
	"fmt"
	"strings"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/rules/ruleset"
)

// checkBaselineVersionAgainstArchive 拿规则集去口径档案里核一遍。
//
// archiveDir 为空 → 不核对（返回 nil）。
// archiveDir 给了但档案里一版都没登记 → 判错：既然指名要核，就不能核个寂寞
// —— 规则集引用的版本号无从核对，这本身就是要拦下来的事。
func checkBaselineVersionAgainstArchive(set *ruleset.Set, archiveDir string) error {
	dir := strings.TrimSpace(archiveDir)
	if dir == "" {
		return nil
	}
	arch := baseline.NewSelectionArchive(dir)
	if err := arch.Load(); err != nil {
		return fmt.Errorf("读基线口径档案 %s 失败: %w", dir, err)
	}
	if len(arch.History()) == 0 {
		return fmt.Errorf("基线口径档案 %s 里一版口径都没登记：规则集引用的 baseline_version 无从核对 —— "+
			"先用 select-baseline 登记并生效一版口径", dir)
	}
	if err := ruleset.CheckBaselineVersion(set, arch); err != nil {
		return fmt.Errorf("规则集 %s 的基线口径版本核对不过: %w", set.ID, err)
	}
	return nil
}
