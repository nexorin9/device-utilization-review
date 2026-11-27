package normalize_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/normalize"
)

// 模板改写的对照测试：用例结构对齐参考实现 lib/promrelabel/graphite_test.go
// 的「模板匹配 + 捕获组替换」两条路径 —— 捕获组命中与不命中各一组。
// 语义相同，用例按设备域的源字段名重写。

// TestMatchTemplateCaptures 捕获组命中的路径。
func TestMatchTemplateCaptures(t *testing.T) {
	cases := []struct {
		tpl     string
		src     string
		matches []string
	}{
		{"test.*.*.counter", "test.foo.bar.counter", []string{"test.foo.bar.counter", "foo", "bar"}},
		{"*.*.*", "a.b.c", []string{"a.b.c", "a", "b", "c"}},
		{"*.*", "a.b", []string{"a.b", "a", "b"}},
		{"*.signup.*.*", "foo.signup.bar.baz", []string{"foo.signup.bar.baz", "foo", "bar", "baz"}},
		{"foo.*", "foo.bar", []string{"foo.bar", "bar"}},
		{"*foo", "barfoo", []string{"barfoo", "bar"}},
		{"foo*", "foobar", []string{"foobar", "bar"}},
		{"foo", "foo", []string{"foo"}},
		{"", "", []string{""}},
	}
	for _, c := range cases {
		t.Run(c.tpl+"~"+c.src, func(t *testing.T) {
			got, ok := normalize.NewMatchTemplate(c.tpl).Match(nil, c.src)
			if !ok {
				t.Fatalf("模板 %q 对 %q 应命中", c.tpl, c.src)
			}
			if !reflect.DeepEqual(got, c.matches) {
				t.Errorf("捕获组 = %q, 期望 %q", got, c.matches)
			}
		})
	}
}

// TestMatchTemplateNotMatched 捕获组不命中的路径。
//
// 通配段抓的是「一段」不是「一整串」：带点的源字段名不会被单段通配吃掉。
func TestMatchTemplateNotMatched(t *testing.T) {
	cases := []struct {
		tpl string
		src string
	}{
		{"", "foobar"},
		{"foo", "foobar"},
		{"foo", ""},
		{"*", "foo.bar"},
		{"foo.*", "foobar"},
		{"foo.*", "foo.bar.baz"},
		{"*.bar", "foo.bar.baz"},
		{"*.*", "a.b.c"},
		{"*.*.*", "a.b"},
	}
	for _, c := range cases {
		t.Run(c.tpl+"~"+c.src, func(t *testing.T) {
			if _, ok := normalize.NewMatchTemplate(c.tpl).Match(nil, c.src); ok {
				t.Errorf("模板 %q 对 %q 不应命中", c.tpl, c.src)
			}
		})
	}
}

// TestReplaceTemplateExpand 捕获组替换：命中路径与取不到组时的字面量保留。
func TestReplaceTemplateExpand(t *testing.T) {
	cases := []struct {
		tpl     string
		matches []string
		want    string
	}{
		{"${2}_total", []string{"test.foo.bar.counter", "foo", "bar"}, "bar_total"},
		{"$1_total", []string{"test.foo.bar.counter", "foo", "bar"}, "foo_total"},
		{"total_$0", []string{"test.foo.bar.counter", "foo", "bar"}, "total_test.foo.bar.counter"},
		{"$3-$2-$1", []string{"test.dispatcher.foo.bar.baz", "foo", "bar", "baz"}, "baz-bar-foo"},
		{"$1-${3}_$2_total", []string{"foo.signup.bar.baz", "foo", "bar", "baz"}, "foo-baz_bar_total"},
		// 取不到的组按字面量原样留着，不替设备科猜值。
		{"$1", nil, "$1"},
		{"${123", nil, "${123"},
		{"${foo}45", nil, "${foo}45"},
		{"$", nil, "$"},
		{"", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.tpl, func(t *testing.T) {
			got := string(normalize.NewReplaceTemplate(c.tpl).Expand(nil, c.matches))
			if got != c.want {
				t.Errorf("展开 %q = %q, 期望 %q", c.tpl, got, c.want)
			}
		})
	}
}

// TestRewriteSplitsDeviceDimensions 模板改写把点分源字段名拆成设备维度。
func TestRewriteSplitsDeviceDimensions(t *testing.T) {
	rule := normalize.NewRewriteRule("*.*.*", map[string]string{
		normalize.DimVendor:   "${1}",
		normalize.DimCategory: "${2}",
		normalize.DimMetric:   "${3}",
	})
	dims, ok := rule.Rewrite("medimg.ct.usage_count")
	if !ok {
		t.Fatal("模板 *.*.* 对 medimg.ct.usage_count 应命中")
	}
	want := map[string]string{"vendor": "medimg", "category": "ct", "metric": "usage_count"}
	got := map[string]string{}
	for _, d := range dims {
		got[d.Name] = d.Value
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("维度 = %v, 期望 %v", got, want)
	}
	if v := normalize.DimensionValue(dims, normalize.DimVendor); v != "medimg" {
		t.Errorf("厂商维度 = %q, 期望 medimg", v)
	}
}

// TestRewriteNotMatched 模板不命中时不出维度。
func TestRewriteNotMatched(t *testing.T) {
	rule := normalize.NewRewriteRule("*.*.*", map[string]string{normalize.DimMetric: "${3}"})
	if dims, ok := rule.Rewrite("IMG-DR"); ok {
		t.Errorf("扁平指标码不应命中点分模板，出了维度 %v", dims)
	}
}

// TestMetricAliasNormalization 指标名归一表：同一件事的不同叫法归到同一口径。
func TestMetricAliasNormalization(t *testing.T) {
	cases := []struct {
		code string
		want string
		ok   bool
	}{
		{"usage_count", "usage_count", true},
		{"check_count", "usage_count", true},
		{"study_count", "usage_count", true},
		{"exam_count", "usage_count", true},
		{"USAGE_COUNT", "usage_count", true},
		{"on_time_minutes", "on_time_minutes", true},
		{"IMG-DR", "usage_count", true},
		{"LAB-BIO", "usage_count", true},
		{"XX-UNKNOWN", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			got, ok := normalize.MetricName(c.code)
			if ok != c.ok {
				t.Fatalf("指标码 %q 归一 ok = %v, 期望 %v", c.code, ok, c.ok)
			}
			if got != c.want {
				t.Errorf("指标码 %q 归一 = %q, 期望 %q", c.code, got, c.want)
			}
		})
	}
}

// TestResolverTemplateAndStats 未登记指标名不进规则算子，单独计数。
func TestResolverTemplateAndStats(t *testing.T) {
	r := normalize.NewResolver()

	// 点分源字段名：模板拆出厂商与类别维度，指标段走别名表。
	metric, dims, ok := r.Resolve("medimg.ct.study_count")
	if !ok || metric != "usage_count" {
		t.Fatalf("点分指标码归一 = (%q, %v), 期望 (usage_count, true)", metric, ok)
	}
	if v := normalize.DimensionValue(dims, normalize.DimVendor); v != "medimg" {
		t.Errorf("厂商维度 = %q, 期望 medimg", v)
	}
	if v := normalize.DimensionValue(dims, normalize.DimCategory); v != "ct" {
		t.Errorf("类别维度 = %q, 期望 ct", v)
	}

	// 未登记指标名：不归一，单独计数并按名字分组。
	if _, _, ok := r.Resolve("XX-UNKNOWN"); ok {
		t.Error("未登记指标码不应归一成功")
	}
	if _, _, ok := r.Resolve("XX-OTHER"); ok {
		t.Error("未登记指标码不应归一成功")
	}

	stats := r.Stats()
	if stats.Total != 3 {
		t.Errorf("归一请求总数 = %d, 期望 3", stats.Total)
	}
	if stats.Mapped != 1 {
		t.Errorf("归一成功数 = %d, 期望 1", stats.Mapped)
	}
	if stats.Template != 1 {
		t.Errorf("模板命中数 = %d, 期望 1", stats.Template)
	}
	if stats.Unmapped != 2 {
		t.Errorf("未登记数 = %d, 期望 2", stats.Unmapped)
	}
	if stats.UnmappedByName["XX-UNKNOWN"] != 1 || stats.UnmappedByName["XX-OTHER"] != 1 {
		t.Errorf("未登记分组计数 = %v, 期望两个名字各 1", stats.UnmappedByName)
	}
	if names := r.UnmappedNames(); !reflect.DeepEqual(names, []string{"XX-OTHER", "XX-UNKNOWN"}) {
		t.Errorf("未登记名字列表 = %v, 期望排序后的两个名字", names)
	}
}

// TestResolverTemplateSegmentNotRegistered 模板命中但指标段未登记时仍判未登记。
func TestResolverTemplateSegmentNotRegistered(t *testing.T) {
	r := normalize.NewResolver()
	if _, _, ok := r.Resolve("medimg.ct.XX-UNKNOWN"); ok {
		t.Error("指标段未登记时不应归一成功")
	}
	if stats := r.Stats(); stats.Unmapped != 1 {
		t.Errorf("未登记数 = %d, 期望 1", stats.Unmapped)
	}
}

// TestTimestampMixedUnits 秒、毫秒、字符串三种写法归一到同一量纲。
func TestTimestampMixedUnits(t *testing.T) {
	const want = int64(1746178200000) // 2025-05-02T09:30:00Z
	cases := []string{
		"1746178200",           // Unix 秒
		"1746178200000",        // Unix 毫秒
		"2025-05-02T09:30:00Z", // RFC3339
		"2025-05-02 09:30:00",  // 无时区按 UTC
		"2025-05-02 09:30",     // 省略秒
	}
	for _, c := range cases {
		t.Run(c, func(t *testing.T) {
			ms, err := normalize.ParseTimestampMillis(c)
			if err != nil {
				t.Fatalf("解析 %q 失败: %v", c, err)
			}
			if ms != want {
				t.Errorf("解析 %q = %d, 期望 %d", c, ms, want)
			}
			ts, err := normalize.ParseTimestamp(c)
			if err != nil {
				t.Fatalf("解析 %q 失败: %v", c, err)
			}
			if ts.Location() != time.UTC {
				t.Errorf("时区 = %v, 期望 UTC", ts.Location())
			}
			if ts.UnixMilli() != want {
				t.Errorf("解析 %q = %d, 期望 %d", c, ts.UnixMilli(), want)
			}
		})
	}
}

// TestTimestampTooSmall 数值过小判不了单位时报错并带上原始值。
func TestTimestampTooSmall(t *testing.T) {
	_, err := normalize.ParseTimestampMillis("20250502")
	if err == nil {
		t.Fatal("过小的数值时间戳应报错")
	}
	if !strings.Contains(err.Error(), "20250502") {
		t.Errorf("错误信息应保留原始值，实际 = %q", err.Error())
	}
}

// TestTimestampUnparsable 无法解析时报错并带上原始值（原始行文本另存）。
func TestTimestampUnparsable(t *testing.T) {
	_, err := normalize.ParseTimestamp("2025-13-45 99:00")
	if err == nil {
		t.Fatal("非法时间应报错")
	}
	if !strings.Contains(err.Error(), "2025-13-45 99:00") {
		t.Errorf("错误信息应保留原始值，实际 = %q", err.Error())
	}
}

// scopedFact 带口径的事实行，用于跨分区断言。
type scopedFact struct {
	metric string
	source string
}

func (f scopedFact) partition() normalize.Partition {
	return normalize.Partition{Metric: f.metric, Source: f.source}
}

// TestPartitionIsolation 跨口径混算被挡住。
func TestPartitionIsolation(t *testing.T) {
	facts := []scopedFact{
		{"usage_count", "vendor_usage.csv"},
		{"usage_count", "vendor_usage.csv"},
	}
	p, err := normalize.SinglePartition(facts, scopedFact.partition)
	if err != nil {
		t.Fatalf("同分区不应报错: %v", err)
	}
	if p.Metric != "usage_count" || p.Source != "vendor_usage.csv" {
		t.Errorf("分区 = %+v, 期望 usage_count|vendor_usage.csv", p)
	}

	// 同指标不同来源：仍是两个分区，不能混算。
	mixed := append(facts, scopedFact{"usage_count", "device_gateway/VN-8821"})
	if _, err := normalize.SinglePartition(mixed, scopedFact.partition); !errors.Is(err, normalize.ErrMixedPartition) {
		t.Errorf("跨来源混算应报 ErrMixedPartition，实际 = %v", err)
	}

	// 不同指标：更不能混算。
	other := append(facts, scopedFact{"on_time_minutes", "vendor_usage.csv"})
	if _, err := normalize.SinglePartition(other, scopedFact.partition); !errors.Is(err, normalize.ErrMixedPartition) {
		t.Errorf("跨指标混算应报 ErrMixedPartition，实际 = %v", err)
	}
}

// TestScopeMustBeDeclared 口径必须显式声明，不给缺省值。
func TestScopeMustBeDeclared(t *testing.T) {
	if err := (normalize.Scope{Metric: "usage_count"}).Validate(); !errors.Is(err, normalize.ErrScopeUndeclared) {
		t.Errorf("缺 source 应报 ErrScopeUndeclared，实际 = %v", err)
	}
	if err := (normalize.Scope{Source: "vendor_usage.csv"}).Validate(); !errors.Is(err, normalize.ErrScopeUndeclared) {
		t.Errorf("缺 metric 应报 ErrScopeUndeclared，实际 = %v", err)
	}
	sc := normalize.Scope{Metric: "usage_count", Source: "vendor_usage.csv"}
	if err := sc.Validate(); err != nil {
		t.Errorf("完整口径不应报错: %v", err)
	}
	if p := sc.Partition(); p.Metric != "usage_count" || p.Source != "vendor_usage.csv" {
		t.Errorf("分区 = %+v, 期望 usage_count|vendor_usage.csv", p)
	}
}

// TestScopeSet 口径声明集合：去重、查在否、排序稳定。
func TestScopeSet(t *testing.T) {
	var set normalize.ScopeSet
	if err := set.Add(normalize.Scope{Metric: "usage_count", Source: "vendor_usage.csv"}); err != nil {
		t.Fatalf("追加口径失败: %v", err)
	}
	if err := set.Add(normalize.Scope{Metric: "usage_count", Source: "vendor_usage.csv"}); err != nil {
		t.Fatalf("重复追加应被接受: %v", err)
	}
	if set.Len() != 1 {
		t.Errorf("口径条数 = %d, 期望 1", set.Len())
	}
	if err := set.Add(normalize.Scope{Metric: "usage_count"}); !errors.Is(err, normalize.ErrScopeUndeclared) {
		t.Errorf("未声明完整的口径应报错，实际 = %v", err)
	}
	if !set.Contains(normalize.Partition{Metric: "usage_count", Source: "vendor_usage.csv"}) {
		t.Error("已声明的分区应查得到")
	}
	if set.Contains(normalize.Partition{Metric: "on_time_minutes", Source: "vendor_usage.csv"}) {
		t.Error("未声明的分区不应查得到")
	}
}

// TestPartitionFacts 按分区分组。
func TestPartitionFacts(t *testing.T) {
	facts := []scopedFact{
		{"usage_count", "a.csv"},
		{"usage_count", "b.csv"},
		{"on_time_minutes", "a.csv"},
	}
	groups := normalize.PartitionFacts(facts, scopedFact.partition)
	if len(groups) != 3 {
		t.Fatalf("分区数 = %d, 期望 3", len(groups))
	}
	if len(groups[normalize.Partition{Metric: "usage_count", Source: "a.csv"}]) != 1 {
		t.Errorf("分区计数不对: %v", groups)
	}
}
