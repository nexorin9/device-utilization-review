// Package web 的维度基数视图：各维度取值数与异常暴涨提示。
//
// 这一屏回答的是设备科盯数据时最常问的一句话：**「今天的数怎么比昨天多了
// 这么多？」** 判定结论本身不会因为「多了一个科室」而变，但基数暴涨往往
// 意味着接入侧出了问题 —— 某家厂商突然换了一套设备编号写法、某个科室把
// 设备挪了窝、某个指标码被错报成了另一个名字。
//
// 借鉴的是时序库诊断面板的老一套做法（维度基数 + 活跃查询两个视角）：
// 一个看**标签空间**有没有突然膨胀，一个看**采集流**有没有停。改写到设备
// 域就是这两屏：维度基数与采集中断。
//
// 三条纪律：
//
//  1. **口径只算一次**：基数统计在服务端算，界面只显示。界面上再数一遍
//     就会和导出的清单对不上。
//  2. **「较前一日」是同长窗口整体前移一日**，不是「昨天这一天」：
//     当前窗口 30 天，基线窗口就是它前面紧挨着的 30 天（也就是判定用的
//     同期基线窗口）。拿 30 天比 1 天，涨的是窗口长度不是数据。
//  3. **暴涨不是告警，是提示**：基数涨了不等于数据错了。所以这里给的是
//     「相对前一日多了几个取值」的提示与原因，不给结论 —— 结论归判定层。
package web

import (
	"fmt"
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/verdict"
)

// 维度标识（机读）。
const (
	// DimensionDept 科室维度。
	DimensionDept = "dept"
	// DimensionCategory 设备类别维度。
	DimensionCategory = "category"
	// DimensionVendor 厂商标识维度。
	DimensionVendor = "vendor"
	// DimensionMetric 指标名维度。
	DimensionMetric = "metric"
)

// 基数暴涨的判定门槛。
const (
	// CardinalitySurgeMinDelta 暴涨的最小绝对增量（多出这么多个取值才算）。
	CardinalitySurgeMinDelta = 2
	// CardinalitySurgeMinRatio 暴涨的最小相对增幅（50%）。
	CardinalitySurgeMinRatio = 0.5
)

// CardinalityReport 维度基数报告。
type CardinalityReport struct {
	// EvalAt 评估时点。
	EvalAt string `json:"eval_at"`
	// CurrentWindow 当前窗口（判定的近期窗口）。
	CurrentWindow WindowSpan `json:"current_window"`
	// BaselineWindow 基线窗口（当前窗口整体前移一日，判定的同期基线窗口）。
	BaselineWindow WindowSpan `json:"baseline_window"`
	// Dimensions 各维度的取值数（按展示顺序排）。
	Dimensions []DimensionCardinality `json:"dimensions"`
	// SurgeCount 有暴涨提示的维度数。
	SurgeCount int `json:"surge_count"`
}

// WindowSpan 一个窗口的起止与天数。
type WindowSpan struct {
	// Start 起始日（YYYY-MM-DD）。
	Start string `json:"start"`
	// End 结束日（YYYY-MM-DD）。
	End string `json:"end"`
	// Days 天数。
	Days int `json:"days"`
}

// DimensionCardinality 一个维度的取值数与暴涨提示。
type DimensionCardinality struct {
	// Dimension 维度标识（dept / category / vendor / metric）。
	Dimension string `json:"dimension"`
	// Label 维度中文名。
	Label string `json:"label"`
	// Current 当前窗口的取值数。
	Current int `json:"current"`
	// Baseline 基线窗口（整体前移一日）的取值数。
	Baseline int `json:"baseline"`
	// Delta 相对基线的增量（负数 = 取值变少了）。
	Delta int `json:"delta"`
	// Surge 是否异常暴涨。
	Surge bool `json:"surge"`
	// SurgeReason 暴涨原因（人话）。
	SurgeReason string `json:"surge_reason"`
	// Values 各取值（按行数降序、同数按取值升序）。
	Values []CardinalityValue `json:"values"`
}

// CardinalityValue 一个维度取值。
type CardinalityValue struct {
	// Value 取值本身（筛选用的值：科室编码、类别名、厂商编号、指标名）。
	Value string `json:"value"`
	// Display 给人看的名字（科室给名称，其余与 Value 相同）。
	Display string `json:"display"`
	// Rows 当前窗口里带这个取值的事实行数。
	Rows int `json:"rows"`
	// Devices 当前窗口里带这个取值的设备台数。
	Devices int `json:"devices"`
	// BaselineRows 基线窗口里带这个取值的事实行数。
	BaselineRows int `json:"baseline_rows"`
	// IsNew 这个取值在基线窗口里没有（凭空多出来的）。
	//
	// 「厂商标识突然多出几种」盯的就是这一列：新出现的厂商编号通常不是
	// 新设备，而是某家厂商改了编号写法 —— 接着就该看绑定率掉没掉。
	IsNew bool `json:"is_new"`
	// FilterKey 点这个取值跳设备目录时，用哪个查询参数筛。
	FilterKey string `json:"filter_key"`
}

// dimensionSource 一个维度的取值来源。
type dimensionSource struct {
	// Dimension 维度标识。
	Dimension string
	// Label 维度中文名。
	Label string
	// FilterKey 跳设备目录时用的查询参数。
	FilterKey string
	// Values 取这台设备在这个维度上的取值（可能多个：厂商编号就可能有多个）。
	Values func(asset string) []string
	// Display 取值的显示名（默认与取值相同）。
	Display func(value string) string
}

// cardinalityInput 算基数要的输入。
type cardinalityInput struct {
	// Facts 绑定后的事实行。
	Facts []ingest.FactRow
	// Win 判定窗口（当前窗口 + 基线窗口）。
	Win verdict.Window
	// EvalAt 评估时点。
	EvalAt time.Time
	// Sources 各维度的取值来源。
	Sources []dimensionSource
}

// buildCardinality 算各维度的取值数与暴涨提示。
func buildCardinality(in cardinalityInput) CardinalityReport {
	rep := CardinalityReport{
		EvalAt:        formatTime(in.EvalAt),
		CurrentWindow: WindowSpan{Start: in.Win.Start, End: in.Win.End, Days: in.Win.Days},
		BaselineWindow: WindowSpan{
			Start: in.Win.BaselineStart,
			End:   in.Win.BaselineEnd,
			Days:  in.Win.Days,
		},
	}

	// 每个维度两份计数：当前窗口与基线窗口。
	type counter struct {
		rows    map[string]int
		devices map[string]map[string]bool
	}
	current := map[string]*counter{}
	baseline := map[string]*counter{}
	for _, src := range in.Sources {
		current[src.Dimension] = &counter{rows: map[string]int{}, devices: map[string]map[string]bool{}}
		baseline[src.Dimension] = &counter{rows: map[string]int{}, devices: map[string]map[string]bool{}}
	}

	for _, f := range in.Facts {
		day := f.TS.UTC().Format("2006-01-02")
		var target map[string]*counter
		switch {
		case in.Win.Start != "" && day >= in.Win.Start && day <= in.Win.End:
			target = current
		case in.Win.BaselineStart != "" && day >= in.Win.BaselineStart && day <= in.Win.BaselineEnd:
			target = baseline
		default:
			continue
		}
		for _, src := range in.Sources {
			c := target[src.Dimension]
			if c == nil {
				continue
			}
			for _, v := range src.Values(f.EntityKey) {
				if v == "" {
					continue
				}
				c.rows[v]++
				if c.devices[v] == nil {
					c.devices[v] = map[string]bool{}
				}
				c.devices[v][f.EntityKey] = true
			}
		}
	}

	for _, src := range in.Sources {
		dim := DimensionCardinality{
			Dimension: src.Dimension,
			Label:     src.Label,
			Baseline:  len(baseline[src.Dimension].rows),
		}
		cur := current[src.Dimension]
		dim.Current = len(cur.rows)
		dim.Delta = dim.Current - dim.Baseline
		for v, n := range cur.rows {
			display := v
			if src.Display != nil {
				display = src.Display(v)
			}
			baseRows := baseline[src.Dimension].rows[v]
			dim.Values = append(dim.Values, CardinalityValue{
				Value:        v,
				Display:      display,
				Rows:         n,
				Devices:      len(cur.devices[v]),
				BaselineRows: baseRows,
				IsNew:        baseRows == 0,
				FilterKey:    src.FilterKey,
			})
		}
		sort.SliceStable(dim.Values, func(i, j int) bool {
			if dim.Values[i].Rows != dim.Values[j].Rows {
				return dim.Values[i].Rows > dim.Values[j].Rows
			}
			return dim.Values[i].Value < dim.Values[j].Value
		})
		dim.Surge, dim.SurgeReason = surgeOf(dim.Current, dim.Baseline)
		if dim.Surge {
			rep.SurgeCount++
		}
		rep.Dimensions = append(rep.Dimensions, dim)
	}
	return rep
}

// surgeOf 判基数是否异常暴涨，并给一句人话。
//
// 门槛：相对增幅 ≥ 50% **且** 绝对增量 ≥ 2 个取值。
//
// 为什么两个门槛都要：只比增幅的话，基线 1 个取值涨到 2 个就是「+100%」，
// 那不是异常；只看绝对增量的话，基线 60 个取值涨到 62 个会被当成暴涨，
// 那只是正常波动。
func surgeOf(current, baseline int) (bool, string) {
	delta := current - baseline
	if delta < CardinalitySurgeMinDelta {
		return false, ""
	}
	if baseline == 0 {
		return true, fmt.Sprintf("前一日没有取值，这一段凭空多出 %d 个", delta)
	}
	ratio := float64(delta) / float64(baseline)
	if ratio < CardinalitySurgeMinRatio {
		return false, ""
	}
	return true, fmt.Sprintf("较前一日多出 %d 个取值（+%d%%）", delta, int(ratio*100))
}
