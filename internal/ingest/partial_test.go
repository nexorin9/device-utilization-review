package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// rowSinkStub 一个会拒收指定行的下游（能逐条给结果）。
type rowSinkStub struct {
	rejectAt map[int]bool
	accepted []FactRow
	rejected []Rejection
	pushErr  error
}

// PushRows 逐条给结果：被标记的行拒收，其余照收。
func (s *rowSinkStub) PushRows(ctx context.Context, facts []FactRow) ([]FactRow, []Rejection, error) {
	if s.pushErr != nil {
		return nil, nil, s.pushErr
	}
	var acc []FactRow
	var rej []Rejection
	for i, f := range facts {
		if s.rejectAt[i] {
			r := Rejection{Row: f, Code: errcode.CodePayloadInvalid, Reason: "下游不收这条"}
			rej = append(rej, r)
			s.rejected = append(s.rejected, r)
			continue
		}
		acc = append(acc, f)
	}
	s.accepted = append(s.accepted, acc...)
	return acc, rej, nil
}

// Push 普通 FactSink 入口（队列类型断言时优先命中 PushRows）。
func (s *rowSinkStub) Push(ctx context.Context, facts []FactRow) error {
	_, _, err := s.PushRows(ctx, facts)
	return err
}

// failSink 整批失败的下游。
type failSink struct{ err error }

func (f failSink) Push(ctx context.Context, facts []FactRow) error { return f.err }

// usageRow 造一条可用的流水原始行。
func usageRow(line int, asset, ts, qty string) RawRow {
	return RawRow{
		Source:  "vendor_usage.csv",
		Line:    line,
		RawLine: asset + "," + ts + "," + qty,
		Fields: map[string]string{
			ColAssetNo:   asset,
			ColCheckTime: ts,
			ColItemCode:  "usage_count",
			ColQuantity:  qty,
			ColDeptCode:  "1001",
		},
	}
}

// TestCollectPartialSuccessKeepsAcceptedAndCountsRejected 一批里部分被拒时，
// 成功的照常入库，被拒的单独计数并留在 Rejected 里 —— 不改数据、不整批报废。
func TestCollectPartialSuccessKeepsAcceptedAndCountsRejected(t *testing.T) {
	rows := []RawRow{
		usageRow(2, "VN-8821", "2025-05-02T09:30:00Z", "6"),
		usageRow(3, "VN-8821", "2025-05-03T08:00:00Z", "7"),
		usageRow(4, "VN-8821", "2025-05-04T08:00:00Z", "5"),
	}
	sink := &rowSinkStub{rejectAt: map[int]bool{1: true}}
	col, err := Collect(context.Background(), stubSource{rows: rows}, sink, Window{}, CollectOptions{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if len(col.Facts) != 2 {
		t.Errorf("成功入库 %d 条, 期望 2 条", len(col.Facts))
	}
	if len(col.Rejected) != 1 {
		t.Fatalf("被拒 %d 条, 期望 1 条", len(col.Rejected))
	}
	if col.Stats.Rejected != 1 {
		t.Errorf("拒收计数 = %d, 期望 1", col.Stats.Rejected)
	}
	if col.Status != StatusPartial || !col.Partial() {
		t.Errorf("状态 = %q, 期望 %q", col.Status, StatusPartial)
	}
	if col.Rejected[0].Row.EntityKey != "VN-8821" {
		t.Errorf("被拒行的实体键 = %q", col.Rejected[0].Row.EntityKey)
	}
	if col.Rejected[0].Code != errcode.CodePayloadInvalid {
		t.Errorf("被拒原因码 = %q", col.Rejected[0].Code)
	}
	// 成功的两行确实是没被拒的那两行（不被静默改数据）。
	if col.Facts[0].Value != 6 || col.Facts[1].Value != 5 {
		t.Errorf("成功入库的值不对: %v / %v", col.Facts[0].Value, col.Facts[1].Value)
	}
}

// TestCollectWholeBatchFailurePropagates 整批失败仍然报错 ——
// 只有能逐条给结果的下游才谈「部分成功」。
func TestCollectWholeBatchFailurePropagates(t *testing.T) {
	rows := []RawRow{usageRow(2, "VN-8821", "2025-05-02T09:30:00Z", "6")}
	col, err := Collect(context.Background(), stubSource{rows: rows}, failSink{err: errors.New("下游写不进去")}, Window{}, CollectOptions{})
	if err == nil {
		t.Fatal("整批失败应报错")
	}
	if col != nil {
		t.Error("整批失败不应返回半截产出")
	}
}

// TestCollectRowSinkWholeBatchErrorPropagates 逐条下游整批报错时同样报错。
func TestCollectRowSinkWholeBatchErrorPropagates(t *testing.T) {
	rows := []RawRow{usageRow(2, "VN-8821", "2025-05-02T09:30:00Z", "6")}
	sink := &rowSinkStub{pushErr: errors.New("下游写不进去")}
	if _, err := Collect(context.Background(), stubSource{rows: rows}, sink, Window{}, CollectOptions{}); err == nil {
		t.Fatal("整批失败应报错")
	}
}

// TestCollectStatusOkWhenNothingRejected 没有被拒时状态是 ok。
func TestCollectStatusOkWhenNothingRejected(t *testing.T) {
	rows := []RawRow{usageRow(2, "VN-8821", "2025-05-02T09:30:00Z", "6")}
	col, err := Collect(context.Background(), stubSource{rows: rows}, &rowSinkStub{}, Window{}, CollectOptions{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Status != StatusOk || col.Partial() {
		t.Errorf("状态 = %q, 期望 %q", col.Status, StatusOk)
	}
	if len(col.Facts) != 1 || col.Stats.Facts != 1 {
		t.Errorf("事实行不对: %d / %d", len(col.Facts), col.Stats.Facts)
	}
}

// TestReplayFileRoundTrip 被拒的事实行写进重放文件后能原样读回来：
// 实体键、时间、量值与证据锚点都在，重放时不用回原始文件重新解析。
func TestReplayFileRoundTrip(t *testing.T) {
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	rejected := []Rejection{
		{
			Row: FactRow{
				EntityKey: "VN-8821",
				Metric:    "usage_count",
				TS:        base,
				Value:     6,
				Source:    "vendor_usage.csv",
				RowRef:    RowRef{Source: "vendor_usage.csv", Line: 42, RawLine: "VN-8821,2025-05-02 09:30:00,6"},
			},
			Code:   errcode.CodePayloadInvalid,
			Reason: "下游不收这条",
		},
	}
	path := filepath.Join(t.TempDir(), "replay.jsonl")
	if err := WriteReplayFile(path, rejected); err != nil {
		t.Fatalf("写重放文件失败: %v", err)
	}
	back, err := ReadReplayFile(path)
	if err != nil {
		t.Fatalf("读重放文件失败: %v", err)
	}
	if len(back) != 1 {
		t.Fatalf("读回 %d 条, 期望 1 条", len(back))
	}
	got := back[0]
	if got.Row.EntityKey != "VN-8821" || got.Row.Metric != "usage_count" || got.Row.Value != 6 {
		t.Errorf("读回的事实行不对: %+v", got.Row)
	}
	if !got.Row.TS.Equal(base) {
		t.Errorf("读回的时间 = %v, 期望 %v", got.Row.TS, base)
	}
	if got.Row.RowRef.Line != 42 || got.Row.RowRef.RawLine == "" {
		t.Errorf("证据锚点没带回来: %+v", got.Row.RowRef)
	}
	if got.Code != errcode.CodePayloadInvalid || got.Reason != "下游不收这条" {
		t.Errorf("拒收原因没带回来: %+v", got)
	}
}

// TestReplayFileEmptyRejected 空的拒收清单也要能写出文件（不报错）。
func TestReplayFileEmptyRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.jsonl")
	if err := WriteReplayFile(path, nil); err != nil {
		t.Fatalf("写空重放文件失败: %v", err)
	}
	back, err := ReadReplayFile(path)
	if err != nil {
		t.Fatalf("读空重放文件失败: %v", err)
	}
	if len(back) != 0 {
		t.Errorf("读回 %d 条, 期望 0 条", len(back))
	}
}

// TestReplayFileCorruptedGivesStructuredError 重放文件被损坏时给结构化错误码。
func TestReplayFileCorruptedGivesStructuredError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.jsonl")
	if err := WriteReplayFile(path, []Rejection{{Row: FactRow{EntityKey: "A"}}}); err != nil {
		t.Fatalf("写重放文件失败: %v", err)
	}
	if err := appendFile(path, "{不是合法 JSON}\n"); err != nil {
		t.Fatalf("追加损坏行失败: %v", err)
	}
	_, err := ReadReplayFile(path)
	if err == nil {
		t.Fatal("损坏的重放文件应报错")
	}
	if errcode.CodeOf(err) != string(errcode.CodePayloadInvalid) {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID", errcode.CodeOf(err))
	}
}

// appendFile 往文件尾部追加内容（测试用）。
func appendFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(content)
	return err
}
