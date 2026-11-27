// monthly 子命令：导出月度《设备使用情况与闲置设备清单》。
//
// 这是设备科每月要交的那份材料：评审会上拿着它逐行讲「这台设备为什么判
// 闲置」。因此每行都必须带证据引用（点得回原始流水行），且导出必须可复现
// （同一份输入两次导出逐字节一致）—— 清单要归档、要签字，两份不一样的
// 文件说不清哪份算数。
//
// 判定不在这里算：判定由 evaluate 跑一次（与 report 同一批），本命令只做
// 排版。两边的口径不能漂 —— 清单上写「闲置」而判定明细里写「使用强度
// 正常」，评审会上没人说得清。

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/report"
)

// monthlyFilePrefix 月度清单文件名前缀（后面接期次）。
const monthlyFilePrefix = "设备使用情况与闲置设备清单"

// runMonthly 导出月度清单。
func runMonthly(args []string) error {
	fs := flag.NewFlagSet("monthly", flag.ContinueOnError)
	ev := bindEvaluationFlags(fs)
	outDir := fs.String("out-dir", "reports", "导出目录")
	out := fs.String("out", "", "清单输出路径（缺省按期次生成：<期次>-"+monthlyFilePrefix+".csv）")
	period := fs.String("period", "", "期次（YYYY-MM，缺省按判定窗口结束日推导）")
	writeLog := fs.String("write-log", defaultWriteLogPath,
		"写回台账路径（用来并上确认人 / 工单号 / 处置状态；文件不存在时全列为「无人处理」）")
	deptNames := fs.String("dept-names", "", "科室代码→名称映射文件（CSV：dept_code,dept_name），可选")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 判定：与 report 同一批（同一套装配、同一套口径）。
	res, err := evaluate(ev.input())
	if err != nil {
		return err
	}

	// 处置状态：把写回台账里的确认人 / 工单号 / 驳回原因并到清单上。
	//
	// 写回台账读不出来时**直接失败**：台账里存着「工单派出去了没有、谁确认
	// 的」。读不出来却照常导出，清单上会出现「已派单」的设备显示「无人处理」
	// —— 这比导出失败更坏。
	states, err := loadWriteStates(*writeLog)
	if err != nil {
		return err
	}

	// 科室名称映射（可选）。
	names := map[string]string{}
	if strings.TrimSpace(*deptNames) != "" {
		names, err = report.LoadDeptNames(*deptNames)
		if err != nil {
			return err
		}
	}

	rows := report.Build(res.Verdicts, res.Ledger, report.Options{
		Period:      *period,
		DeptNames:   names,
		WriteStates: states,
	})

	// 输出路径：没给 --out 就按期次命名，文件名叫《设备使用情况与闲置设备
	// 清单》，归档时一眼看得出是哪一期。
	target := strings.TrimSpace(*out)
	if target == "" {
		tag := "未定期次"
		if len(rows) > 0 && rows[0].Period != "" {
			tag = rows[0].Period
		}
		target = filepath.Join(*outDir, tag+"-"+monthlyFilePrefix+".csv")
	}
	if err := report.WriteCSV(target, rows); err != nil {
		return err
	}

	summary := report.Summarize(rows)
	fmt.Printf("月度清单: %s\n", target)
	fmt.Printf("%s\n", summary.String())
	fmt.Printf("表头 %d 列｜证据引用逐行可点回原始流水行｜同一份输入两次导出逐字节一致\n",
		len(report.Header))
	return nil
}

// loadWriteStates 读写回台账里的全部记录。
//
// 文件不存在不算错：还没回写过，清单上全部显示「无人处理」，这是实情。
// 文件在但读不出来则报错 —— 那说明台账坏了，导出「看起来正常」的清单
// 比报错危险得多。
func loadWriteStates(path string) ([]dispatch.WriteRecord, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读写回台账 %s: %w", path, err)
	}
	store := dispatch.NewFileWriteLogStore(path)
	recs, err := store.List(context.Background())
	if err != nil {
		return nil, fmt.Errorf("读写回台账 %s 失败（台账里存着「工单派出去了没有」，读不出来不能照常导出）: %w", path, err)
	}
	return recs, nil
}
