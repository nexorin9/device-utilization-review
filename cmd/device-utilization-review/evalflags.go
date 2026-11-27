// 判定主路径的命令行参数（report / monthly / appendix 共用一套）。
//
// 三个子命令的判定口径必须完全一样：同一份输入，report 说「闲置」的，
// monthly 与 appendix 也得说「闲置」。参数各写一套，迟早有一处忘了改 ——
// 那种偏差在评审会上是致命的：清单说闲置，附页里却找不到对应流水。
//
// 所以：参数只在这里定义一次，各子命令 bind 后转成 evaluationInput。

package main

import "flag"

// evaluationFlags 判定主路径的参数集合。
type evaluationFlags struct {
	Samples          *string
	Ledger           *string
	Roster           *string
	Mapping          *string
	Adjudications    *string
	Adjudicate       *string
	AdjudicatedBy    *string
	AdjudicationNote *string
	WindowDays       *int
	Threshold        *float64
	MinCoverage      *int
	At               *string
	ObservationDays  *int
	RuleSetPath      *string
	RuleID           *string
	IncludeAmbiguous *bool
}

// bindEvaluationFlags 把判定主路径的参数挂到 flag set 上。
func bindEvaluationFlags(fs *flag.FlagSet) *evaluationFlags {
	f := &evaluationFlags{
		Samples:          fs.String("samples", "tests/samples", "样例/投递目录"),
		Ledger:           fs.String("ledger", ledgerFileName, "资产台账导出文件名（相对 --samples）"),
		Roster:           fs.String("roster", rosterFileName, "厂商设备名录文件名（相对 --samples），缺省不启用"),
		Mapping:          fs.String("mapping", "", "显式映射表路径（CSV：厂商设备编号,资产编号），缺省不启用"),
		Adjudications:    fs.String("adjudications", "", "裁决记录文件路径（JSON；读入历史裁决，裁决后写回）"),
		Adjudicate:       fs.String("adjudicate", "", "本次裁决，格式 厂商编号=资产编号（可重复，用逗号分隔多个）"),
		AdjudicatedBy:    fs.String("adjudicated-by", "", "裁决人（用了 --adjudicate 时必填）"),
		AdjudicationNote: fs.String("adjudication-note", "", "裁决理由（可选，写进审计链）"),
		WindowDays:       fs.Int("window-days", 30, "近期窗口天数（基线窗口等长）"),
		Threshold:        fs.Float64("threshold", 0.3, "闲置阈值：近期日均 < 基线 × 阈值"),
		MinCoverage:      fs.Int("min-coverage", 25, "近期窗口最少有效天数，不足判为数据不全"),
		At:               fs.String("at", "", "评估时点（2006-01-02 或 RFC3339），缺省取数据最大时间"),
		ObservationDays:  fs.Int("observation-days", 60, "新装设备观察期天数，未满不判闲置（0 = 不启用观察期过滤）"),
		RuleSetPath:      fs.String("rule-set", "", "规则集文件（可选）：给了就把判定绑定到该规则集的版本上"),
		RuleID:           fs.String("rule-id", "", "规则集里用哪条规则（缺省取唯一一条自身同期基线的规则）"),
		IncludeAmbiguous: fs.Bool("include-ambiguous", false,
			"把待裁决的歧义设备也列进清单（结论为 ambiguous；默认不列）"),
	}
	return f
}

// input 把命令行参数转成判定输入。
func (f *evaluationFlags) input() evaluationInput {
	return evaluationInput{
		Samples:          *f.Samples,
		Ledger:           *f.Ledger,
		Roster:           *f.Roster,
		Mapping:          *f.Mapping,
		Adjudications:    *f.Adjudications,
		Adjudicate:       *f.Adjudicate,
		AdjudicatedBy:    *f.AdjudicatedBy,
		AdjudicationNote: *f.AdjudicationNote,
		WindowDays:       *f.WindowDays,
		Threshold:        *f.Threshold,
		MinCoverage:      *f.MinCoverage,
		At:               *f.At,
		ObservationDays:  *f.ObservationDays,
		RuleSetPath:      *f.RuleSetPath,
		RuleID:           *f.RuleID,
		IncludeAmbiguous: *f.IncludeAmbiguous,
	}
}
