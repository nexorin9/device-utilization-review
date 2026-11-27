// Package ingest 定义三条入站形态（厂商文件投递 / 设备采集接口 / 资产台账接口）
// 归一后的统一结构。三条 adapter 必须产出同一 FactRow，字段逐个相等。
package ingest

import (
	"time"

	"device-utilization-review/internal/normalize"
)

// RowRef 指向原始流水行或接口片段，是判定证据「可点回」的唯一锚点。
// 界面与导出都以它指回原始数据，审计链同样引用它。
type RowRef struct {
	Source  string // 来源标识，通常是文件名，如 "vendor_usage.csv"
	Line    int    // 原始文件行号（1 起）
	RawLine string // 原始行文本，保真不改写，供证据附页人工核对
}

// String 渲染成 "文件名:行号"，可直接贴进工单文案与清单。
func (r RowRef) String() string {
	return r.Source + ":" + itoa(r.Line)
}

// RawRow 归一前的原始行：厂商各自的字段名，缺失列补空。
type RawRow struct {
	Source  string            // 来源文件或接口标识
	Line    int               // 原始行号
	Fields  map[string]string // 规范化列名 → 原始取值
	RawLine string            // 原始行文本
}

// FactRow 归一后的统一事实行：一次设备使用事实。
type FactRow struct {
	EntityKey string    // 权威实体键（资产台账 asset_no）
	Metric    string    // 归一后的指标名，如 usage_count
	TS        time.Time // 事实发生时间（UTC 毫秒）
	Value     float64   // 事实量值
	Source    string    // 来源标识
	RowRef    RowRef    // 证据锚点
	// Dims 模板改写拆出的设备维度（厂商 / 类别等），键值对。
	// 没有模板命中时为空 —— 扁平指标码（IMG-DR、usage_count）拆不出维度。
	Dims map[string]string
}

// Partition 该事实行所属的口径分区：(归一指标名, 来源)。
//
// 分区键决定这条事实行能不能和别的行相加 —— 同指标不同来源仍是两回事。
func (f FactRow) Partition() normalize.Partition {
	return normalize.Partition{Metric: f.Metric, Source: f.Source}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
