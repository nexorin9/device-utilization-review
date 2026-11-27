package ingest

import (
	"context"
	"errors"
	"testing"
	"time"
)

// stubSource 固定返回一批原始行的取数源。
type stubSource struct {
	rows []RawRow
	err  error
}

func (s stubSource) Name() string { return "stub" }

func (s stubSource) Fetch(ctx context.Context, w Window) ([]RawRow, error) {
	return s.rows, s.err
}

// failingSink 推入时固定失败。
type failingSink struct{ err error }

func (s failingSink) Push(ctx context.Context, facts []FactRow) error { return s.err }

func rawRow(source string, line int, asset, ts, item, qty string) RawRow {
	return RawRow{
		Source: source,
		Line:   line,
		Fields: map[string]string{
			ColAssetNo:   asset,
			ColCheckTime: ts,
			ColItemCode:  item,
			ColQuantity:  qty,
		},
	}
}

// TestParseFactRowSkipsBadRows 单行解析失败要给出明确原因分类。
func TestParseFactRowSkipsBadRows(t *testing.T) {
	cases := []struct {
		name string
		row  RawRow
		kind SkipKind
	}{
		{"指标码未登记", rawRow("a.csv", 1, "VN-1", "2025-06-01", "XX-UNKNOWN", "3"), SkipUnmappedMetric},
		{"时间非法", rawRow("a.csv", 2, "VN-1", "2025-13-45 99:00", "IMG-DR", "3"), SkipBadTime},
		{"数量非数字", rawRow("a.csv", 3, "VN-1", "2025-06-01", "IMG-DR", "两台"), SkipBadQuantity},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fact, skip := ParseFactRow(c.row)
			if skip == nil {
				t.Fatalf("期望解析失败，实际得到事实行 %+v", fact)
			}
			if skip.Kind != c.kind {
				t.Errorf("跳过原因 = %q, 期望 %q", skip.Kind, c.kind)
			}
			if skip.Reason == "" {
				t.Error("跳过原因不能为空")
			}
			if skip.Row.Line != c.row.Line {
				t.Errorf("跳过记录未带原始行号: %+v", skip.Row)
			}
		})
	}
}

// TestBuildFactRowsKeepsGoodRows 单行坏掉不影响整批：好行照样成事实行。
func TestBuildFactRowsKeepsGoodRows(t *testing.T) {
	rows := []RawRow{
		rawRow("a.csv", 1, "VN-1", "2025-06-01", "IMG-DR", "3"),
		rawRow("a.csv", 2, "VN-2", "2025-13-45 99:00", "IMG-DR", "3"),
		rawRow("a.csv", 3, "VN-3", "2025-06-02", "IMG-DR", "5"),
	}
	res := BuildFactRows(rows)
	if len(res.Facts) != 2 {
		t.Fatalf("事实行 = %d, 期望 2", len(res.Facts))
	}
	if len(res.Skipped) != 1 {
		t.Fatalf("跳过行 = %d, 期望 1", len(res.Skipped))
	}
	if res.Facts[0].EntityKey != "VN-1" || res.Facts[1].EntityKey != "VN-3" {
		t.Errorf("事实行实体键 = %q / %q", res.Facts[0].EntityKey, res.Facts[1].EntityKey)
	}
	if res.Facts[0].Metric != "usage_count" {
		t.Errorf("指标名 = %q", res.Facts[0].Metric)
	}
	if res.Facts[0].Value != 3 {
		t.Errorf("量值 = %v", res.Facts[0].Value)
	}
	if res.Facts[0].RowRef.Source != "a.csv" || res.Facts[0].RowRef.Line != 1 {
		t.Errorf("证据锚点 = %+v", res.Facts[0].RowRef)
	}
}

// TestCollectBatchesRows 批量推入：行按批切分，推入批次数可数。
func TestCollectBatchesRows(t *testing.T) {
	var rows []RawRow
	for i := 1; i <= 25; i++ {
		rows = append(rows, rawRow("a.csv", i, "VN-1", "2025-06-01", "IMG-DR", "1"))
	}
	sink := &MemorySink{}
	col, err := Collect(context.Background(), stubSource{rows: rows}, sink, Window{}, CollectOptions{BatchSize: 10})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Stats.Rows != 25 || col.Stats.Facts != 25 {
		t.Errorf("统计 = %+v", col.Stats)
	}
	if col.Stats.Batches != 3 {
		t.Errorf("批次数 = %d, 期望 3", col.Stats.Batches)
	}
	if sink.Batches() != 3 {
		t.Errorf("推入批次数 = %d, 期望 3", sink.Batches())
	}
	if len(sink.Facts()) != 25 {
		t.Errorf("推入事实行 = %d, 期望 25", len(sink.Facts()))
	}
}

// TestCollectSingleRowFailureDoesNotAbortBatch 一批里坏一行不废整批。
func TestCollectSingleRowFailureDoesNotAbortBatch(t *testing.T) {
	rows := []RawRow{
		rawRow("a.csv", 1, "VN-1", "2025-06-01", "IMG-DR", "3"),
		rawRow("a.csv", 2, "VN-2", "坏时间", "IMG-DR", "3"),
		rawRow("a.csv", 3, "VN-3", "2025-06-02", "IMG-DR", "4"),
	}
	sink := &MemorySink{}
	col, err := Collect(context.Background(), stubSource{rows: rows}, sink, Window{}, CollectOptions{BatchSize: 10})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Stats.Facts != 2 || col.Stats.Skipped != 1 {
		t.Errorf("统计 = %+v", col.Stats)
	}
	if col.Stats.BadTime != 1 {
		t.Errorf("时间非法计数 = %d, 期望 1", col.Stats.BadTime)
	}
	if len(sink.Facts()) != 2 {
		t.Errorf("推入事实行 = %d, 期望 2（坏行不推入，好行照推）", len(sink.Facts()))
	}
}

// TestCollectSinkFailureIsReported 整批推入失败要报错，不能静默丢数据。
func TestCollectSinkFailureIsReported(t *testing.T) {
	rows := []RawRow{rawRow("a.csv", 1, "VN-1", "2025-06-01", "IMG-DR", "3")}
	boom := errors.New("存储不可写")
	_, err := Collect(context.Background(), stubSource{rows: rows}, failingSink{err: boom}, Window{}, CollectOptions{BatchSize: 10})
	if err == nil {
		t.Fatal("推入失败应当返回错误")
	}
	if !errors.Is(err, boom) {
		t.Errorf("错误未透传原始原因: %v", err)
	}
}

// TestCollectFetchFailureIsReported 取数失败要报错。
func TestCollectFetchFailureIsReported(t *testing.T) {
	boom := errors.New("目录不可读")
	_, err := Collect(context.Background(), stubSource{err: boom}, &MemorySink{}, Window{}, CollectOptions{})
	if err == nil {
		t.Fatal("取数失败应当返回错误")
	}
	if !errors.Is(err, boom) {
		t.Errorf("错误未透传原始原因: %v", err)
	}
}

// TestWindowContains 时间窗边界。
func TestWindowContains(t *testing.T) {
	var empty Window
	if !empty.Empty() {
		t.Error("零值窗口应为空窗口")
	}
	if !empty.Contains(time.Time{}) {
		t.Error("空窗口应包含任意时刻")
	}
}
