// appendix 子命令：导出《设备使用情况与闲置设备清单》的证据附页。
//
// 清单是结论（一行一台设备），附页是结论背后的原始流水行（每条命中一段）。
// 评审会上被追问「这台凭什么说它闲置」时，翻开附页就能逐行对回厂商投递
// 的原始记录 —— 不必再去翻 CSV 找行号。
//
// 附页与清单是**两份文件**：评审时先念清单，有人追问再翻附页。一次甩一个
// 几十兆的附页过去，评审会就变成看表会了。

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"device-utilization-review/internal/report"
)

// appendixFilePrefix 附页文件名前缀（后面接期次）。
const appendixFilePrefix = "设备使用强度证据附页"

// runAppendix 导出证据附页。
func runAppendix(args []string) error {
	fs := flag.NewFlagSet("appendix", flag.ContinueOnError)
	ev := bindEvaluationFlags(fs)
	outDir := fs.String("out-dir", "reports", "导出目录")
	out := fs.String("out", "", "附页输出路径（缺省按期次生成：<期次>-"+appendixFilePrefix+".xlsx）")
	period := fs.String("period", "", "期次（YYYY-MM，缺省按判定窗口结束日推导）")
	writeLog := fs.String("write-log", defaultWriteLogPath,
		"写回台账路径（用来并上确认人 / 工单号 / 处置状态；文件不存在时全列为「无人处理」）")
	deptNames := fs.String("dept-names", "", "科室代码→名称映射文件（CSV：dept_code,dept_name），可选")
	maxRowsPerHit := fs.Int("max-rows-per-hit", 0,
		"每段最多展开多少行原始流水（0 = 不限；超出的条数会记进附页的「未列出」）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 判定：与 report / monthly 同一批（同一套装配、同一套口径）。
	res, err := evaluate(ev.input())
	if err != nil {
		return err
	}

	// 处置状态：把写回台账里的确认人 / 工单号 / 驳回原因并到附页上。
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

	// 附页只摊开**本次判定实际用到**的事实行 —— 换了集合，附页里的行就
	// 跟清单里的结论对不上。
	ap := report.BuildAppendix(rows, res.Facts, report.AppendixOptions{
		SourceEncoding: sourceEncodings(res),
		MaxRowsPerHit:  *maxRowsPerHit,
	})

	target := strings.TrimSpace(*out)
	if target == "" {
		tag := "未定期次"
		if ap.Period != "" {
			tag = ap.Period
		}
		target = filepath.Join(*outDir, tag+"-"+appendixFilePrefix+".xlsx")
	}

	start := time.Now()
	if err := report.WriteAppendixXLSX(target, ap); err != nil {
		return err
	}
	elapsed := time.Since(start)

	summary := report.SummarizeAppendix(ap)
	fmt.Printf("证据附页: %s\n", target)
	fmt.Printf("%s\n", summary.String())
	if summary.Omitted > 0 {
		fmt.Printf("提示: 有 %d 行因每段行数上限未展开（--max-rows-per-hit 调大可全展开）\n",
			summary.Omitted)
	}
	size := fileSize(target)
	fmt.Printf("工作表 %d 张（索引 1 + 命中 %d）｜导出耗时 %s｜文件大小 %s\n",
		summary.Sheets, summary.Hits, elapsed.Round(time.Millisecond), size)
	fmt.Printf("每条命中带命中 id 与清单行号，原始行文本保真不改写\n")
	return nil
}

// sourceEncodings 取各投递文件的原始编码标签（来源文件 → 编码）。
//
// 附页要能回答「这行原文当初是怎么解出来的」：厂商同一份文件里 UTF-8 与
// GB18030 混编是常事，标签写清楚，看的人才知道原文有没有被改写过的可能。
func sourceEncodings(res *evaluationResult) map[string]string {
	if res == nil || res.FileDrop == nil {
		return nil
	}
	out := map[string]string{}
	for _, f := range res.FileDrop.PerFile {
		if f.Encoding == "" {
			continue
		}
		out[f.Path] = f.Encoding
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// fileSize 取文件大小（给人看；取不到就写「未知」）。
func fileSize(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "未知"
	}
	size := float64(st.Size())
	switch {
	case size >= 1024*1024:
		return fmt.Sprintf("%.1f MB", size/1024/1024)
	case size >= 1024:
		return fmt.Sprintf("%.1f KB", size/1024)
	default:
		return fmt.Sprintf("%d 字节", st.Size())
	}
}
