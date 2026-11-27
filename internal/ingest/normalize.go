package ingest

import (
	"device-utilization-review/internal/normalize"
)

// NormalizeOptions 归一参数。
type NormalizeOptions struct {
	// Resolver 指标名归一器；为空时用本院默认归一器。
	Resolver *normalize.Resolver
	// Scope 规则显式声明的口径。留空表示接入层不做口径隔离 ——
	// 接入层只负责把数据收齐并归一，「用哪个指标、哪个来源」由规则层声明。
	Scope normalize.Scope
}

// NormalizeResult 归一结果。
type NormalizeResult struct {
	// Facts 归一成功的事实行。
	Facts []FactRow
	// Skipped 被跳过的原始行（指标未登记 / 时间非法 / 数量非法）。
	Skipped []Skip
	// Excluded 因口径隔离被排除的事实行 —— 单独列出，不静默丢弃。
	Excluded []FactRow
	// Partitions 各口径分区的事实行计数。
	Partitions map[normalize.Partition]int
	// Metrics 指标归一的计数口径（未登记指标名按名字分组）。
	Metrics normalize.MetricStats
}

// NormalizeRows 把原始行归一成事实行，并按口径分区。
//
// 与 BuildFactRows 的差别有三处：
//  1. 指标名走带计数的归一器，未登记指标名按名字分组统计；
//  2. 事实行按 (指标名, 来源) 分区，规则声明了口径时只保留该分区，
//     其余单独列出（口径隔离在接入层就落地，不留到算子层再防）；
//  3. 时间统一成 UTC 毫秒，认不出的行按脏行计并保留原始行文本。
func NormalizeRows(rows []RawRow, opts NormalizeOptions) NormalizeResult {
	res := NormalizeResult{Partitions: map[normalize.Partition]int{}}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = normalize.NewResolver()
	}
	for _, row := range rows {
		fact, skip := ParseFactRowResolved(row, resolver)
		if skip != nil {
			res.Skipped = append(res.Skipped, *skip)
			continue
		}
		res.Facts = append(res.Facts, fact)
		res.Partitions[fact.Partition()]++
	}
	res.Metrics = resolver.Stats()
	if !opts.Scope.Empty() {
		kept, excluded := ScopeFilter(res.Facts, opts.Scope)
		res.Facts = kept
		res.Excluded = excluded
	}
	return res
}

// ParseFactRowResolved 用带计数的归一器解析一行原始行。
//
// 模板命中时拆出的设备维度随事实行一起带走（维度基数视图要按这些取值
// 统计），没命中时维度为空。
func ParseFactRowResolved(row RawRow, r *normalize.Resolver) (FactRow, *Skip) {
	metric, dims, ok := r.Resolve(row.Fields[ColItemCode])
	if !ok {
		return FactRow{}, &Skip{
			Row:    row,
			Kind:   SkipUnmappedMetric,
			Reason: "指标码未登记: " + row.Fields[ColItemCode],
		}
	}
	fact, skip := buildFactRow(row, metric)
	if skip != nil {
		return FactRow{}, skip
	}
	if len(dims) > 0 {
		fact.Dims = make(map[string]string, len(dims))
		for _, d := range dims {
			fact.Dims[d.Name] = d.Value
		}
	}
	return fact, nil
}

// ScopeFilter 按规则声明的口径过滤事实行。
//
// 被排除的行单独返回 —— 口径隔离是产品承诺：一条规则只看它声明的那一个
// (指标名, 来源) 分区，别处的行不是「看不见」，而是被明确排除并可查。
func ScopeFilter(facts []FactRow, scope normalize.Scope) (kept []FactRow, excluded []FactRow) {
	want := scope.Partition()
	for _, f := range facts {
		if f.Partition() == want {
			kept = append(kept, f)
			continue
		}
		excluded = append(excluded, f)
	}
	return kept, excluded
}
