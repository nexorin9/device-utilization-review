package store

// 水位续跑的测试。
//
// 这一条守的是「常驻服务重启后不重复处理已消费的区间」：
//
//	水位 —— 已消费到的位置（文件型记行号、游标型记游标）。主防线。
//	幂等 —— 事实行幂等键（实体键 + 指标 + 事实时间 + 来源）。兜底。
//
// 两道防线缺一不可：只靠水位，水位记错或没记就会重复消费；只靠幂等，
// 重投十万行就是白扫一遍。

import (
	"context"
	"path/filepath"
	"testing"

	"device-utilization-review/internal/ingest"
)

// storeDirOf 取后端的存储目录（重开同一个库时要用）。
func storeDirOf(t *testing.T, st Store) string {
	t.Helper()
	switch v := st.(type) {
	case *SQLiteStore:
		return filepath.Dir(v.path)
	case *FileStore:
		return v.dir
	default:
		t.Fatalf("不认识的后端类型 %T", st)
		return ""
	}
}

// resumeRow 造一条带来源与行号的原始行。
func resumeRow(source string, line int) ingest.RawRow {
	return ingest.RawRow{
		Source:  source,
		Line:    line,
		Fields:  map[string]string{"asset_no": "ZC-1"},
		RawLine: "行内容",
	}
}

// TestResumeSkipsAlreadyConsumedRows 水位之后的行才处理。
func TestResumeSkipsAlreadyConsumedRows(t *testing.T) {
	points := []ResumePoint{{
		Source: "vendor_usage.csv",
		Kind:   WatermarkKindFile,
		Path:   "usage-inbox/2025-01-01/vendor_usage.csv",
		Line:   100,
	}}
	rows := []ingest.RawRow{
		resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 99),
		resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 100),
		resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 101),
		resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 102),
	}
	kept, skipped := FilterResumedRows(points, rows)
	if skipped != 2 {
		t.Errorf("跳过行数 = %d，期望 2 行（第 99、100 行已消费）", skipped)
	}
	if len(kept) != 2 {
		t.Fatalf("留下行数 = %d，期望 2 行", len(kept))
	}
	if kept[0].Line != 101 || kept[1].Line != 102 {
		t.Errorf("留下的行号 = %d / %d，期望 101 / 102", kept[0].Line, kept[1].Line)
	}
}

// TestResumeKeepsRowsFromUnknownSource 认不出来源的行一律留下。
//
// 宁可多处理一次（幂等去重兜底），也不能因为认不出来源就把新数据丢了。
func TestResumeKeepsRowsFromUnknownSource(t *testing.T) {
	points := []ResumePoint{{
		Source: "vendor_usage.csv",
		Kind:   WatermarkKindFile,
		Path:   "usage-inbox/2025-01-01/vendor_usage.csv",
		Line:   100,
	}}
	rows := []ingest.RawRow{
		resumeRow("usage-inbox/2025-01-02/vendor_other.csv", 5),
		resumeRow("device_gateway", 7),
	}
	kept, skipped := FilterResumedRows(points, rows)
	if skipped != 0 {
		t.Errorf("未知来源的行被跳过了 %d 行，期望 0 行", skipped)
	}
	if len(kept) != 2 {
		t.Errorf("留下行数 = %d，期望 2 行", len(kept))
	}
}

// TestResumeRestartDoesNotReprocess 重启后按水位续跑，不重复处理。
//
// 这一条是「常驻服务」与「跑一次就退的脚本」的分界：进程重启、发版、
// 机器重启之后，已经消费过的区间不重来一遍。
func TestResumeRestartDoesNotReprocess(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()

	for _, st := range []Store{sq, fl} {
		dir := storeDirOf(t, st)
		rows := []Fact{
			fact("ZC-1", "usage_count", day("2025-01-01"), 3, "vendor_usage.csv", 1),
			fact("ZC-1", "usage_count", day("2025-01-02"), 4, "vendor_usage.csv", 2),
			fact("ZC-2", "usage_count", day("2025-01-02"), 5, "vendor_usage.csv", 3),
		}
		if _, err := st.Put(ctx, rows); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
		if err := st.SaveWatermark(ctx, Watermark{
			Source:  "vendor_usage.csv",
			Kind:    WatermarkKindFile,
			Path:    "usage-inbox/2025-01-01/vendor_usage.csv",
			Line:    3,
			Horizon: day("2025-01-02"),
			At:      day("2025-01-02"),
		}); err != nil {
			t.Fatalf("记水位失败: %v", err)
		}

		// 「重启」：关掉再打开同一个库。
		if err := st.Close(); err != nil {
			t.Fatalf("关库失败: %v", err)
		}
		reopened, err := Open(BackendName(st), Options{Dir: dir, ShardDays: 1})
		if err != nil {
			t.Fatalf("重开库失败: %v", err)
		}
		defer reopened.Close()

		points, err := ResumePoints(ctx, reopened)
		if err != nil {
			t.Fatalf("读续跑位置失败: %v", err)
		}
		if len(points) != 1 {
			t.Fatalf("续跑位置条数 = %d，期望 1 条", len(points))
		}
		if points[0].Line != 3 {
			t.Errorf("水位行号 = %d，期望 3", points[0].Line)
		}

		// 重启后重读同一份文件：全部行都消费过了，一行都不该再处理。
		raw := []ingest.RawRow{
			resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 1),
			resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 2),
			resumeRow("usage-inbox/2025-01-01/vendor_usage.csv", 3),
		}
		kept, skipped := FilterResumedRows(points, raw)
		if skipped != 3 {
			t.Errorf("重启后跳过行数 = %d，期望 3 行", skipped)
		}
		if len(kept) != 0 {
			t.Errorf("重启后仍要处理 %d 行，期望 0 行（已消费区间不重复处理）", len(kept))
		}

		// 兜底防线：就算水位没命中（换了来源名），幂等去重也不让数据翻倍。
		stats, err := reopened.Put(ctx, rows)
		if err != nil {
			t.Fatalf("重投失败: %v", err)
		}
		if stats.Written != 0 {
			t.Errorf("重投写入行数 = %d，期望 0 行", stats.Written)
		}
		if stats.Duplicate != len(rows) {
			t.Errorf("重投幂等去重行数 = %d，期望 %d 行", stats.Duplicate, len(rows))
		}
	}
}

// TestResumeNextWatermarkOnlyMovesForward 新水位只前进不后退。
func TestResumeNextWatermarkOnlyMovesForward(t *testing.T) {
	points := []ResumePoint{{
		Source:  "vendor_usage.csv",
		Kind:    WatermarkKindFile,
		Path:    "usage-inbox/2025-01-01/vendor_usage.csv",
		Line:    100,
		Horizon: day("2025-01-05"),
		At:      day("2025-01-05"),
	}}
	// 这一轮消费到的行比上一轮少（不该发生，但水位不能因此倒退）。
	w := NextWatermark(points, "vendor_usage.csv", "usage-inbox/2025-01-01/vendor_usage.csv",
		50, day("2025-01-04"), day("2025-01-06"))
	if w.Line != 100 {
		t.Errorf("水位行号 = %d，期望 100（只前进不后退）", w.Line)
	}
	if !w.Horizon.Equal(day("2025-01-05")) {
		t.Errorf("覆盖时点 = %s，期望 2025-01-05（只前进不后退）", w.Horizon.Format("2006-01-02"))
	}

	// 这一轮消费得更多：行号与覆盖时点都往前走。
	w2 := NextWatermark(points, "vendor_usage.csv", "usage-inbox/2025-01-01/vendor_usage.csv",
		150, day("2025-01-06"), day("2025-01-07"))
	if w2.Line != 150 {
		t.Errorf("水位行号 = %d，期望 150", w2.Line)
	}
	if !w2.Horizon.Equal(day("2025-01-06")) {
		t.Errorf("覆盖时点 = %s，期望 2025-01-06", w2.Horizon.Format("2006-01-02"))
	}
}

// TestResumeSkipMapTakesMaxPerSource 同一来源多条水位时取最大的行号。
func TestResumeSkipMapTakesMaxPerSource(t *testing.T) {
	points := []ResumePoint{
		{Source: "vendor_usage.csv", Kind: WatermarkKindFile, Path: "a/vendor_usage.csv", Line: 50},
		{Source: "vendor_usage.csv", Kind: WatermarkKindFile, Path: "b/vendor_usage.csv", Line: 120},
		{Source: "vendor_b.csv", Kind: WatermarkKindFile, Path: "c/vendor_b.csv", Line: 7},
		{Source: "device_gateway", Kind: WatermarkKindCursor, Cursor: "cur-1"},
	}
	m := SkipMap(points)
	if m["vendor_usage.csv"] != 120 {
		t.Errorf("vendor_usage.csv 跳过行数 = %d，期望 120（取最大）", m["vendor_usage.csv"])
	}
	if m["vendor_b.csv"] != 7 {
		t.Errorf("vendor_b.csv 跳过行数 = %d，期望 7", m["vendor_b.csv"])
	}
	if _, ok := m["device_gateway"]; ok {
		t.Error("游标型水位不该出现在文件跳过表里")
	}
}

// TestResumeHorizonFallsBackToRecordTime 没记覆盖时点时按记录时点算。
//
// 宁可晚删，不可删错 —— 没有覆盖时点就用记录时点兜底。
func TestResumeHorizonFallsBackToRecordTime(t *testing.T) {
	points := []ResumePoint{
		{Source: "a", Kind: WatermarkKindFile, At: day("2025-01-03")},
		{Source: "b", Kind: WatermarkKindFile, Horizon: day("2025-01-01")},
	}
	horizon, ok := ResumeHorizon(points)
	if !ok {
		t.Fatal("应当算出安全水位线")
	}
	if !horizon.Equal(day("2025-01-01")) {
		t.Errorf("安全水位线 = %s，期望 2025-01-01（取最落后的）", horizon.Format("2006-01-02"))
	}

	if _, ok := ResumeHorizon(nil); ok {
		t.Error("没有任何水位记录时应当返回 ok=false")
	}
}

// TestResumeSummaryCountsSources 续跑摘要的三个数。
func TestResumeSummaryCountsSources(t *testing.T) {
	points := []ResumePoint{
		{Source: "a", Kind: WatermarkKindFile, Line: 10},
		{Source: "b", Kind: WatermarkKindFile, Line: 20},
	}
	s := SummarizeResume(points, 30, 70)
	if s.Sources != 2 {
		t.Errorf("来源数 = %d，期望 2", s.Sources)
	}
	if s.SkippedRows != 70 || s.KeptRows != 30 {
		t.Errorf("摘要 = %+v，期望跳过 70 / 留下 30", s)
	}
}
