package ingest

import "device-utilization-review/internal/normalize"

// SkipKind 一行被跳过时的原因分类。
type SkipKind string

const (
	// SkipUnmappedMetric 指标码未登记：不进规则算子，单独计数。
	SkipUnmappedMetric SkipKind = "unmapped_metric"
	// SkipBadTime 时间无法解析。
	SkipBadTime SkipKind = "bad_time"
	// SkipBadQuantity 数量不是数字。
	SkipBadQuantity SkipKind = "bad_quantity"
)

// Skip 一条被跳过的行：保留原始行引用，便于回查「这行为什么没进事实」。
type Skip struct {
	Row    RawRow
	Kind   SkipKind
	Reason string
}

// FactBuildResult 原始行 → 事实行的归一结果。
type FactBuildResult struct {
	Facts   []FactRow
	Skipped []Skip
}

// ParseFactRow 把一行原始行解析成事实行。
//
// 失败时返回 nil 与跳过原因（指标码未登记 / 时间无法解析 / 数量不是数字）。
// 单行失败不影响其他行 —— 这是「一批里坏一行不废整批」的基础。
//
// EntityKey 取来源侧的设备编号；权威实体键（台账 asset_no）在实体键绑定
// 阶段替换，见 internal/entity。
func ParseFactRow(row RawRow) (FactRow, *Skip) {
	metric, ok := normalize.MetricName(row.Fields[ColItemCode])
	if !ok {
		return FactRow{}, &Skip{
			Row:    row,
			Kind:   SkipUnmappedMetric,
			Reason: "指标码未登记: " + row.Fields[ColItemCode],
		}
	}
	return buildFactRow(row, metric)
}

// buildFactRow 用已归一的指标名构造事实行。
//
// 时间与数量解析不了就跳这一行并记原因，原始行文本随 Skip 带出去 ——
// 「这行为什么没进事实」必须能回查，不能只留一个计数。
func buildFactRow(row RawRow, metric string) (FactRow, *Skip) {
	ts, err := normalize.ParseTimestamp(row.Fields[ColCheckTime])
	if err != nil {
		return FactRow{}, &Skip{Row: row, Kind: SkipBadTime, Reason: err.Error()}
	}
	value, err := normalize.ParseQuantity(row.Fields[ColQuantity])
	if err != nil {
		return FactRow{}, &Skip{Row: row, Kind: SkipBadQuantity, Reason: err.Error()}
	}
	return FactRow{
		EntityKey: row.Fields[ColAssetNo],
		Metric:    metric,
		TS:        ts,
		Value:     value,
		Source:    row.Source,
		RowRef:    RowRef{Source: row.Source, Line: row.Line, RawLine: row.RawLine},
	}, nil
}

// BuildFactRows 把原始行批量转成统一事实行。
//
// 单行失败只跳过该行并记录原因，不中断整批。这是无状态版本（不统计
// 未登记指标名的分布），要计数与口径隔离用 NormalizeRows —— 归一口径
// 只有一份实现，两条路径不会各认各的。
func BuildFactRows(rows []RawRow) FactBuildResult {
	res := NormalizeRows(rows, NormalizeOptions{})
	return FactBuildResult{Facts: res.Facts, Skipped: res.Skipped}
}
