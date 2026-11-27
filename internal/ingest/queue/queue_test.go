package queue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
)

// fact 造一条事实行。
func fact(entity string, ts time.Time, v float64) ingest.FactRow {
	return ingest.FactRow{
		EntityKey: entity,
		Metric:    "usage_count",
		TS:        ts,
		Value:     v,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: 7, RawLine: "原始行"},
	}
}

// TestPushAcceptedBelowCapacity 未满时正常受理，条数与统计对得上。
func TestPushAcceptedBelowCapacity(t *testing.T) {
	q, err := New(Options{MaxInMemory: 10})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	rows := []ingest.FactRow{fact("A", base, 1), fact("B", base.Add(time.Hour), 2)}
	if err := q.Push(context.Background(), rows); err != nil {
		t.Fatalf("推入失败: %v", err)
	}
	st := q.Stats()
	if st.Pushed != 2 || st.Resident != 2 || st.InMemory != 2 {
		t.Errorf("统计不对: %+v", st)
	}
	out, err := q.Drain(context.Background())
	if err != nil {
		t.Fatalf("取回失败: %v", err)
	}
	if len(out) != 2 || out[0].EntityKey != "A" || out[1].EntityKey != "B" {
		t.Errorf("取回内容不对: %+v", out)
	}
}

// TestQueueFullReturnsRetryableAndKeepsData 队列满时返回可重试错误，
// 并且这批数据**不受理** —— 调用方手里仍然拿着它，重投不会重复也不会丢。
func TestQueueFullReturnsRetryableAndKeepsData(t *testing.T) {
	q, err := New(Options{MaxInMemory: 2})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	if err := q.Push(context.Background(), []ingest.FactRow{fact("A", base, 1), fact("B", base, 2)}); err != nil {
		t.Fatalf("推入失败: %v", err)
	}
	err = q.Push(context.Background(), []ingest.FactRow{fact("C", base, 3)})
	if err == nil {
		t.Fatal("队列满了应报错")
	}
	if errcode.CodeOf(err) != string(errcode.CodeQueueFull) {
		t.Errorf("错误码 = %q, 期望 QUEUE_FULL", errcode.CodeOf(err))
	}
	if !errcode.RetryableOf(err) {
		t.Error("QUEUE_FULL 应判为可重试")
	}
	if !strings.Contains(err.Error(), "ingest_queue") {
		t.Errorf("错误信息应带阶段名: %q", err.Error())
	}
	st := q.Stats()
	if st.Resident != 2 {
		t.Errorf("被拒的那批不该进队列，Resident = %d, 期望 2", st.Resident)
	}
	if st.RejectedBatches != 1 || st.RejectedRows != 1 {
		t.Errorf("拒收计数不对: %+v", st)
	}
	// 取回时只有先前受理的两条 —— 被拒的那批没有混进来。
	out, err := q.Drain(context.Background())
	if err != nil {
		t.Fatalf("取回失败: %v", err)
	}
	if len(out) != 2 {
		t.Errorf("取回条数 = %d, 期望 2", len(out))
	}
}

// TestSpillToDiskKeepsOrder 内存装不下时落盘兜底，数据不丢且顺序不变。
func TestSpillToDiskKeepsOrder(t *testing.T) {
	dir := t.TempDir()
	q, err := New(Options{MaxInMemory: 2, SpillDir: dir})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	for i, key := range []string{"A", "B", "C", "D", "E"} {
		rows := []ingest.FactRow{fact(key, base.Add(time.Duration(i)*time.Hour), float64(i))}
		if err := q.Push(context.Background(), rows); err != nil {
			t.Fatalf("推入 %s 失败: %v", key, err)
		}
	}
	st := q.Stats()
	if st.Resident != 5 {
		t.Errorf("Resident = %d, 期望 5", st.Resident)
	}
	if st.Spilled != 3 || st.SpillFiles != 3 {
		t.Errorf("落盘统计不对: %+v", st)
	}
	if st.InMemory != 2 {
		t.Errorf("内存条数 = %d, 期望 2", st.InMemory)
	}
	out, err := q.Drain(context.Background())
	if err != nil {
		t.Fatalf("取回失败: %v", err)
	}
	want := []string{"A", "B", "C", "D", "E"}
	if len(out) != len(want) {
		t.Fatalf("取回条数 = %d, 期望 %d", len(out), len(want))
	}
	for i, w := range want {
		if out[i].EntityKey != w {
			t.Errorf("第 %d 条 = %q, 期望 %q（落盘后顺序不能乱）", i, out[i].EntityKey, w)
		}
	}
	// 取回后队列清空，落盘文件被清掉。
	if st := q.Stats(); st.Resident != 0 {
		t.Errorf("取回后 Resident = %d, 期望 0", st.Resident)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读落盘目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("落盘目录应被清空，剩 %d 个文件", len(entries))
	}
}

// TestSpillLeavesNoPartialFile 落盘用「先写临时文件再改名」，
// 目录里不会留下半截文件冒充完整批次。
func TestSpillLeavesNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	q, err := New(Options{MaxInMemory: 1, SpillDir: dir})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	for i, key := range []string{"A", "B"} {
		if err := q.Push(context.Background(), []ingest.FactRow{fact(key, base.Add(time.Duration(i)*time.Hour), 1)}); err != nil {
			t.Fatalf("推入失败: %v", err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读落盘目录失败: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("落盘目录里留下了临时文件 %s", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Errorf("落盘文件数 = %d, 期望 1", len(entries))
	}
	// 落盘文件的内容能读回来。
	if _, err := readSpill(filepath.Join(dir, entries[0].Name())); err != nil {
		t.Errorf("读回落盘文件失败: %v", err)
	}
}

// TestSpillFailureIsRetryable 落盘目录不可写时报可重试错误 ——
// 数据没写进去，但不能假装写进去了。
func TestSpillFailureIsRetryable(t *testing.T) {
	// 用一个不存在的父目录下的路径，故意让它建不出来。
	q, err := New(Options{MaxInMemory: 1, SpillDir: filepath.Join(t.TempDir(), "no", "such", "dir")})
	if err == nil {
		// 建目录失败也可能发生在 New 里；两种都算「拿不到落盘兜底」。
		t.Skip("落盘目录在 New 阶段就被拒了")
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	if err := q.Push(context.Background(), []ingest.FactRow{fact("A", base, 1)}); err != nil {
		t.Fatalf("第一条应进内存: %v", err)
	}
	err = q.Push(context.Background(), []ingest.FactRow{fact("B", base, 2)})
	if err == nil {
		t.Fatal("落盘失败应报错")
	}
	if !errcode.RetryableOf(err) {
		t.Errorf("落盘失败应判为可重试: %v", err)
	}
	if st := q.Stats(); st.Resident != 1 {
		t.Errorf("失败的那批不该进队列，Resident = %d, 期望 1", st.Resident)
	}
}

// TestQueueImplementsFactSink 队列要能直接当采集管线的下游用。
func TestQueueImplementsFactSink(t *testing.T) {
	q, err := New(Options{MaxInMemory: 4})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	var sink ingest.FactSink = q
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	if err := sink.Push(context.Background(), []ingest.FactRow{fact("A", base, 1)}); err != nil {
		t.Fatalf("推入失败: %v", err)
	}
}
