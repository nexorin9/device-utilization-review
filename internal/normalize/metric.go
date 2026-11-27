// 指标名归一：厂商各写各的指标码，归一到本院口径。
//
// 一张归一表（metricAliases）负责「同一件事的不同叫法」，一张前缀表
// （metricPrefixes）负责「带厂商前缀的编码」。两级都认不出的指标码判为
// **未登记**：不进规则算子，单独计数 —— 口径不认识的东西宁可不算，
// 也不能当成 0 使用量混进基线。
package normalize

import (
	"sort"
	"strings"
)

// 本院指标名。
const (
	// MetricUsageCount 使用量（检查台次 / 使用次数）。
	MetricUsageCount = "usage_count"
	// MetricOnTimeMinutes 开机时长（分钟）。
	MetricOnTimeMinutes = "on_time_minutes"
)

// metricAliases 厂商指标名 → 本院指标名。
//
// 同一件事各院各写各的：有人叫 usage_count、有人叫 check_count、有人叫
// study_count、有人叫 exam_count，归一后一律是 usage_count；开机时长统一
// 叫 on_time_minutes。
//
// 这张表就是「口径」本身 —— 改它等于改判定口径，须走规则集热更新闸门
// （先过离线规则单测再切换），不能在常驻服务里随手改。
var metricAliases = map[string]string{
	"usage_count":      MetricUsageCount,
	"check_count":      MetricUsageCount,
	"study_count":      MetricUsageCount,
	"exam_count":       MetricUsageCount,
	"use_count":        MetricUsageCount,
	"on_time_minutes":  MetricOnTimeMinutes,
	"runtime_minutes":  MetricOnTimeMinutes,
	"open_minutes":     MetricOnTimeMinutes,
	"device_use_count": MetricUsageCount,
}

// metricPrefixes 厂商前缀 → 本院指标名。
//
// 厂商导出文件里最常见的是带前缀的编码（IMG-DR / CT- …），前缀本身就是
// 「这是使用量」的信号，按前缀认比按后缀猜稳。
var metricPrefixes = []struct {
	Prefixes []string
	Metric   string
}{
	{Prefixes: []string{"IMG-", "HEM-", "LAB-", "US-", "CT-", "DR-", "RT-", "EC-", "MD-", "MRI-", "XR-"}, Metric: MetricUsageCount},
	{Prefixes: []string{"ON-", "TIME-", "MIN-"}, Metric: MetricOnTimeMinutes},
}

// metricByPrefix 按厂商前缀认指标名；认不出返回 ok=false。
func metricByPrefix(code string) (string, bool) {
	upper := strings.ToUpper(code)
	for _, rule := range metricPrefixes {
		for _, p := range rule.Prefixes {
			if strings.HasPrefix(upper, p) {
				return rule.Metric, true
			}
		}
	}
	return "", false
}

// MetricName 把厂商指标码归一到本院指标名；未登记返回 ok=false。
//
// 这是无状态版本（不带计数），供热路径逐行调用；要统计未登记指标名的
// 分布请用 Resolver。
//
// 三步顺序不能反：① 先按本院指标名（小写）认 —— 设备采集接口那一路直接
// 返回本院指标名；② 再按厂商前缀（大写）认 —— 厂商文件投递那一路带前缀；
// ③ 最后才轮到点分源字段名的模板拆解（见 Resolver.Resolve）。
func MetricName(itemCode string) (string, bool) {
	raw := strings.TrimSpace(itemCode)
	if raw == "" {
		return "", false
	}
	if m, ok := metricAliases[strings.ToLower(raw)]; ok {
		return m, true
	}
	return metricByPrefix(raw)
}

// MetricStats 指标归一的计数口径。
type MetricStats struct {
	Total          int            // 归一请求总数
	Mapped         int            // 归一成功
	Template       int            // 其中靠模板规则拆维度后认出的
	Unmapped       int            // 未登记（不进规则算子）
	UnmappedByName map[string]int // 未登记指标名分组计数
}

// Resolver 指标名归一器：别名表 → 模板规则 → 厂商前缀表。
//
// 带计数，可用于「这批流水里有多少行指标口径不认识」这类回答 —
// 未登记指标名按名字分组统计，因为不同厂商的怪名字往往来自同一家。
type Resolver struct {
	rules []RewriteRule
	stats MetricStats
}

// NewResolver 建立归一器；不传规则时用本院默认规则。
func NewResolver(rules ...RewriteRule) *Resolver {
	if len(rules) == 0 {
		rules = DefaultRules()
	}
	return &Resolver{rules: rules}
}

// DefaultRules 本院默认的模板规则。
//
// 厂商把指标写成点分路径时（`medimg.ct.usage_count`），拆出厂商与类别维度；
// 指标段仍走别名表归一。点分段数不同写两套规则，命中哪套由实际字段名决定。
func DefaultRules() []RewriteRule {
	return []RewriteRule{
		NewRewriteRule("*.*.*", map[string]string{
			DimVendor:   "${1}",
			DimCategory: "${2}",
			DimMetric:   "${3}",
		}),
		NewRewriteRule("*.*", map[string]string{
			DimVendor: "${1}",
			DimMetric: "${2}",
		}),
	}
}

// Resolve 把厂商指标码归一到本院指标名。
//
// 返回的维度是模板拆出来的设备维度（厂商 / 类别 / 指标口径），
// 没有模板命中时维度为空。
func (r *Resolver) Resolve(itemCode string) (string, []Dimension, bool) {
	raw := strings.TrimSpace(itemCode)
	r.stats.Total++
	if raw == "" {
		r.countUnmapped(raw)
		return "", nil, false
	}
	if m, ok := metricAliases[strings.ToLower(raw)]; ok {
		r.stats.Mapped++
		return m, nil, true
	}
	for _, rule := range r.rules {
		dims, ok := rule.Rewrite(raw)
		if !ok {
			continue
		}
		candidate := DimensionValue(dims, DimMetric)
		if candidate == "" {
			continue
		}
		if m, ok := metricAliases[strings.ToLower(candidate)]; ok {
			r.stats.Mapped++
			r.stats.Template++
			return m, dims, true
		}
		// 模板命中但指标段不在别名表里：这一段取不到本院口径。
		// 厂商前缀表可能仍认得（例如 medimg.ct.IMG-DR）。
		if m, ok := metricByPrefix(candidate); ok {
			r.stats.Mapped++
			r.stats.Template++
			return m, dims, true
		}
	}
	if m, ok := metricByPrefix(raw); ok {
		r.stats.Mapped++
		return m, nil, true
	}
	r.countUnmapped(raw)
	return "", nil, false
}

// countUnmapped 记一次未登记；按原始名分组，方便定位是哪家厂商的怪名字。
func (r *Resolver) countUnmapped(name string) {
	r.stats.Unmapped++
	if r.stats.UnmappedByName == nil {
		r.stats.UnmappedByName = map[string]int{}
	}
	r.stats.UnmappedByName[name]++
}

// Stats 取当前计数快照。
func (r *Resolver) Stats() MetricStats {
	out := r.stats
	out.UnmappedByName = make(map[string]int, len(r.stats.UnmappedByName))
	for k, v := range r.stats.UnmappedByName {
		out.UnmappedByName[k] = v
	}
	return out
}

// UnmappedNames 返回未登记指标名分组计数（按名字排序，输出稳定）。
func (r *Resolver) UnmappedNames() []string {
	names := make([]string, 0, len(r.stats.UnmappedByName))
	for name := range r.stats.UnmappedByName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
