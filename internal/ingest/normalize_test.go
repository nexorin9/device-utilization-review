package ingest_test

import (
	"context"
	"testing"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/normalize"
)

// 归一层的口径隔离测试：规则声明了什么口径，接入层就只交什么口径；
// 其余的单独列出，不静默丢。

// normRow 造一行归一前的原始行。
func normRow(source string, line int, asset, ts, item, qty string) ingest.RawRow {
	return ingest.RawRow{
		Source:  source,
		Line:    line,
		RawLine: source + ":" + asset + "," + ts + "," + item + "," + qty,
		Fields: map[string]string{
			ingest.ColAssetNo:   asset,
			ingest.ColCheckTime: ts,
			ingest.ColItemCode:  item,
			ingest.ColQuantity:  qty,
		},
	}
}

// TestFactRowPartition 事实行的口径分区键。
func TestFactRowPartition(t *testing.T) {
	f := ingest.FactRow{Metric: "usage_count", Source: "vendor_usage.csv"}
	p := f.Partition()
	if p.Metric != "usage_count" || p.Source != "vendor_usage.csv" {
		t.Errorf("分区 = %+v, 期望 usage_count|vendor_usage.csv", p)
	}
	if p.String() != "usage_count|vendor_usage.csv" {
		t.Errorf("分区串 = %q", p.String())
	}
}

// TestNormalizeRowsPartitionsByMetricAndSource 事实行按 (指标名, 来源) 分区。
func TestNormalizeRowsPartitionsByMetricAndSource(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "IMG-DR", "6"),
		normRow("device_gateway/VN-8821", 1, "VN-8821", "2025-05-02T09:30:00Z", "usage_count", "6"),
		normRow("vendor_usage.csv", 3, "VN-8821", "2025-05-03T08:00:00Z", "on_time_minutes", "120"),
	}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{})
	if len(res.Facts) != 4 {
		t.Fatalf("事实行 = %d, 期望 4", len(res.Facts))
	}
	if len(res.Partitions) != 3 {
		t.Fatalf("分区数 = %d, 期望 3（同名不同来源各算一个）", len(res.Partitions))
	}
	want := map[normalize.Partition]int{
		{Metric: "usage_count", Source: "vendor_usage.csv"}:       2,
		{Metric: "usage_count", Source: "device_gateway/VN-8821"}: 1,
		{Metric: "on_time_minutes", Source: "vendor_usage.csv"}:   1,
	}
	for p, n := range want {
		if res.Partitions[p] != n {
			t.Errorf("分区 %s 计数 = %d, 期望 %d", p, res.Partitions[p], n)
		}
	}
}

// TestNormalizeRowsScopeIsolation 规则声明了口径时只交该分区的行。
func TestNormalizeRowsScopeIsolation(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "on_time_minutes", "120"),
		normRow("device_gateway/VN-8821", 1, "VN-8821", "2025-05-02T09:30:00Z", "usage_count", "6"),
	}
	scope := normalize.Scope{Metric: "usage_count", Source: "vendor_usage.csv"}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{Scope: scope})
	if len(res.Facts) != 1 {
		t.Fatalf("口径内事实行 = %d, 期望 1", len(res.Facts))
	}
	if res.Facts[0].Metric != "usage_count" || res.Facts[0].Source != "vendor_usage.csv" {
		t.Errorf("留下的事实行 = %+v, 期望 vendor_usage.csv 的 usage_count", res.Facts[0])
	}
	if len(res.Excluded) != 2 {
		t.Fatalf("被排除的事实行 = %d, 期望 2（单独列出，不静默丢弃）", len(res.Excluded))
	}
	for _, f := range res.Excluded {
		if f.Partition() == scope.Partition() {
			t.Errorf("被排除的行不该在声明口径内: %+v", f)
		}
	}
}

// TestNormalizeRowsNoScopeKeepsEverything 未声明口径时不隔离（接入层只管收数）。
func TestNormalizeRowsNoScopeKeepsEverything(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "on_time_minutes", "120"),
	}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{})
	if len(res.Facts) != 2 || len(res.Excluded) != 0 {
		t.Errorf("事实行 = %d, 排除 = %d, 期望 2 与 0", len(res.Facts), len(res.Excluded))
	}
}

// TestNormalizeRowsUnregisteredMetricCounted 未登记指标名不进算子并单独计数。
func TestNormalizeRowsUnregisteredMetricCounted(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "XX-UNKNOWN", "3"),
		normRow("vendor_usage.csv", 3, "VN-8821", "2025-05-04T08:00:00Z", "XX-UNKNOWN", "3"),
	}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{})
	if len(res.Facts) != 1 {
		t.Fatalf("事实行 = %d, 期望 1", len(res.Facts))
	}
	if len(res.Skipped) != 2 {
		t.Fatalf("跳过行 = %d, 期望 2", len(res.Skipped))
	}
	for _, sk := range res.Skipped {
		if sk.Kind != ingest.SkipUnmappedMetric {
			t.Errorf("跳过原因 = %q, 期望未登记指标码", sk.Kind)
		}
		if sk.Row.RawLine == "" {
			t.Error("跳过的行应保留原始行文本，便于回查")
		}
	}
	if res.Metrics.Unmapped != 2 {
		t.Errorf("未登记计数 = %d, 期望 2", res.Metrics.Unmapped)
	}
	if res.Metrics.UnmappedByName["XX-UNKNOWN"] != 2 {
		t.Errorf("未登记分组计数 = %v, 期望 XX-UNKNOWN 2 次", res.Metrics.UnmappedByName)
	}
}

// TestNormalizeRowsBadTimeKeepsRawValue 时间认不出时计脏行并保留原始值。
func TestNormalizeRowsBadTimeKeepsRawValue(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 7, "VN-8821", "2025-13-45 99:00", "IMG-DR", "6"),
	}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{})
	if len(res.Facts) != 0 {
		t.Fatalf("事实行 = %d, 期望 0", len(res.Facts))
	}
	if len(res.Skipped) != 1 {
		t.Fatalf("跳过行 = %d, 期望 1", len(res.Skipped))
	}
	sk := res.Skipped[0]
	if sk.Kind != ingest.SkipBadTime {
		t.Errorf("跳过原因 = %q, 期望时间非法", sk.Kind)
	}
	if sk.Row.Fields[ingest.ColCheckTime] != "2025-13-45 99:00" {
		t.Errorf("原始值未保留: %q", sk.Row.Fields[ingest.ColCheckTime])
	}
	if sk.Row.Line != 7 {
		t.Errorf("原始行号 = %d, 期望 7", sk.Row.Line)
	}
}

// TestNormalizeRowsCarriesTemplateDimensions 点分源字段名拆出的维度随事实行带走。
func TestNormalizeRowsCarriesTemplateDimensions(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "medimg.ct.study_count", "6"),
	}
	res := ingest.NormalizeRows(rows, ingest.NormalizeOptions{})
	if len(res.Facts) != 1 {
		t.Fatalf("事实行 = %d, 期望 1", len(res.Facts))
	}
	f := res.Facts[0]
	if f.Metric != "usage_count" {
		t.Errorf("指标名 = %q, 期望 usage_count", f.Metric)
	}
	if f.Dims[normalize.DimVendor] != "medimg" || f.Dims[normalize.DimCategory] != "ct" {
		t.Errorf("维度 = %v, 期望 vendor=medimg category=ct", f.Dims)
	}
	if res.Metrics.Template != 1 {
		t.Errorf("模板命中数 = %d, 期望 1", res.Metrics.Template)
	}
}

// TestCollectAppliesDeclaredScope 主路径（Collect）按规则声明的口径隔离。
//
// 口径隔离不是只在归一函数里可用 —— 采集主路径走的是同一个归一器，
// 规则声明了口径时，别的口径的行不会混进来，也不会被静默丢掉。
func TestCollectAppliesDeclaredScope(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "on_time_minutes", "120"),
		normRow("device_gateway/VN-8821", 1, "VN-8821", "2025-05-02T09:30:00Z", "usage_count", "6"),
	}
	scope := normalize.Scope{Metric: "usage_count", Source: "vendor_usage.csv"}
	col, err := ingest.Collect(context.Background(), &sampleSource{rows: rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 10, Scope: scope})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if len(col.Facts) != 1 {
		t.Fatalf("口径内事实行 = %d, 期望 1", len(col.Facts))
	}
	if col.Stats.Excluded != 2 {
		t.Errorf("被排除计数 = %d, 期望 2", col.Stats.Excluded)
	}
	if len(col.Excluded) != 2 {
		t.Errorf("被排除的事实行 = %d, 期望 2（单独列出，不静默丢弃）", len(col.Excluded))
	}
	if col.Stats.Facts+col.Stats.Skipped+col.Stats.Excluded != col.Stats.Rows {
		t.Errorf("事实行 %d + 跳过 %d + 排除 %d 应等于原始行 %d",
			col.Stats.Facts, col.Stats.Skipped, col.Stats.Excluded, col.Stats.Rows)
	}
}

// TestCollectWithoutScopeKeepsAllPartitions 未声明口径时各分区都进事实行。
func TestCollectWithoutScopeKeepsAllPartitions(t *testing.T) {
	rows := []ingest.RawRow{
		normRow("vendor_usage.csv", 1, "VN-8821", "2025-05-02T09:30:00Z", "IMG-DR", "6"),
		normRow("vendor_usage.csv", 2, "VN-8821", "2025-05-03T08:00:00Z", "on_time_minutes", "120"),
	}
	col, err := ingest.Collect(context.Background(), &sampleSource{rows: rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 10})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if len(col.Facts) != 2 || col.Stats.Excluded != 0 {
		t.Errorf("事实行 = %d, 排除 = %d, 期望 2 与 0", len(col.Facts), col.Stats.Excluded)
	}
}
