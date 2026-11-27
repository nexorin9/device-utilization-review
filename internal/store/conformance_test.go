package store

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// 双后端一致性：同一批事实写进 SQLite 与纯标准库文件后端，
// 逐条查回来字段逐个相等。
//
// 比较器不依赖排序顺序 —— 两套后端各自按 (事实时间, 实体键) 排序，
// 但断言不能建立在这个顺序上：顺序变了就误判成「数据不一样」。
// 所以这里按「实体键 | 指标 | 事实时间 | 来源 | 证据行号」建字典比较。

// conformanceRows 造一批跨设备、跨指标、跨日期、带维度的样例。
func conformanceRows() []Fact {
	base := day("2025-11-18")
	rows := []Fact{
		{
			EntityKey: "ZC-2022-0308", Metric: "usage_count",
			TS: base.Add(9 * time.Hour), Value: 12.5, Source: "vendor_a",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 11, RawLine: "ZC-2022-0308,IMG-DR,12.5"},
			Dims:   map[string]string{"vendor": "a"},
		},
		{
			EntityKey: "ZC-2022-0308", Metric: "usage_count",
			TS: base.Add(21 * time.Hour), Value: 0, Source: "vendor_a",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 12, RawLine: "ZC-2022-0308,IMG-DR,0"},
		},
		{
			EntityKey: "ZC-2022-0308", Metric: "on_time_minutes",
			TS: base.Add(9 * time.Hour), Value: 90, Source: "vendor_a",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 13, RawLine: "ZC-2022-0308,ON-TIME,90"},
		},
		{
			EntityKey: "ZC-2021-0188", Metric: "usage_count",
			TS: base.Add(10 * time.Hour), Value: 3, Source: "vendor_b",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 21, RawLine: "ZC-2021-0188,IMG-CT,3"},
			Dims:   map[string]string{"vendor": "b", "category": "影像"},
		},
		{
			EntityKey: "ZC-2021-0188", Metric: "usage_count",
			TS: base.AddDate(0, 0, 1).Add(10 * time.Hour), Value: 8, Source: "vendor_b",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 22, RawLine: "ZC-2021-0188,IMG-CT,8"},
		},
		{
			EntityKey: "ZC-2020-0091", Metric: "usage_count",
			TS: base.AddDate(0, 0, 2).Add(8 * time.Hour), Value: 1.25, Source: "vendor_c",
			RowRef: ingest.RowRef{Source: "vendor_usage.csv", Line: 31, RawLine: "ZC-2020-0091,USG,1.25"},
		},
	}
	return rows
}

// conformanceKey 一条事实行的比较键。
func conformanceKey(f Fact) string {
	return fmt.Sprintf("%s|%s|%d|%s|%s:%d",
		f.EntityKey, f.Metric, f.TS.UTC().UnixMilli(), f.Source, f.RowRef.Source, f.RowRef.Line)
}

// conformanceMap 把事实行按比较键装进字典（重复键直接判失败）。
func conformanceMap(t *testing.T, rows []Fact) map[string]Fact {
	t.Helper()
	out := map[string]Fact{}
	for _, f := range rows {
		k := conformanceKey(f)
		if _, dup := out[k]; dup {
			t.Fatalf("样例里有两条一样的比较键 %s —— 比较器会丢行", k)
		}
		out[k] = f
	}
	return out
}

// assertSameFacts 两批事实逐字段相等（顺序无关）。
func assertSameFacts(t *testing.T, a, b []Fact) {
	t.Helper()
	ma := conformanceMap(t, a)
	mb := conformanceMap(t, b)
	if len(ma) != len(mb) {
		t.Fatalf("行数不等：sqlite %d 条，file %d 条", len(ma), len(mb))
	}
	keys := make([]string, 0, len(ma))
	for k := range ma {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fa, ok := mb[k]
		if !ok {
			t.Errorf("file 后端缺这条：%s", k)
			continue
		}
		if fa.EntityKey != ma[k].EntityKey {
			t.Errorf("%s 实体键 = %q / %q", k, ma[k].EntityKey, fa.EntityKey)
		}
		if fa.Metric != ma[k].Metric {
			t.Errorf("%s 指标名 = %q / %q", k, ma[k].Metric, fa.Metric)
		}
		if !fa.TS.Equal(ma[k].TS) {
			t.Errorf("%s 事实时间 = %s / %s", k, ma[k].TS, fa.TS)
		}
		if fa.Value != ma[k].Value {
			t.Errorf("%s 量值 = %v / %v", k, ma[k].Value, fa.Value)
		}
		if fa.Source != ma[k].Source {
			t.Errorf("%s 来源 = %q / %q", k, ma[k].Source, fa.Source)
		}
		if fa.RowRef.Source != ma[k].RowRef.Source {
			t.Errorf("%s 证据来源 = %q / %q", k, ma[k].RowRef.Source, fa.RowRef.Source)
		}
		if fa.RowRef.Line != ma[k].RowRef.Line {
			t.Errorf("%s 证据行号 = %d / %d", k, ma[k].RowRef.Line, fa.RowRef.Line)
		}
		if fa.RowRef.RawLine != ma[k].RowRef.RawLine {
			t.Errorf("%s 原始行文本 = %q / %q", k, ma[k].RowRef.RawLine, fa.RowRef.RawLine)
		}
		if len(ma[k].Dims) != len(fa.Dims) {
			t.Errorf("%s 维度条数 = %d / %d", k, len(ma[k].Dims), len(fa.Dims))
			continue
		}
		for dk, dv := range ma[k].Dims {
			if fa.Dims[dk] != dv {
				t.Errorf("%s 维度 %s = %q / %q", k, dk, dv, fa.Dims[dk])
			}
		}
	}
}

// openBoth 开两套后端（各一个临时目录）。
func openBoth(t *testing.T) (*SQLiteStore, *FileStore) {
	t.Helper()
	sq, err := OpenSQLite(SQLiteOptions{Dir: t.TempDir(), ShardDays: 1})
	if err != nil {
		t.Fatalf("开 SQLite 库失败: %v", err)
	}
	t.Cleanup(func() { sq.Close() })
	fl, err := OpenFile(FileOptions{Dir: t.TempDir(), ShardDays: 1})
	if err != nil {
		t.Fatalf("开文件库失败: %v", err)
	}
	t.Cleanup(func() { fl.Close() })
	return sq, fl
}

// TestConformanceBothBackendsProduceEqualFacts 同一批事实写两套后端，查回来逐字段相等。
func TestConformanceBothBackendsProduceEqualFacts(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	rows := conformanceRows()

	sqStats, err := sq.Put(ctx, rows)
	if err != nil {
		t.Fatalf("SQLite 写入失败: %v", err)
	}
	flStats, err := fl.Put(ctx, rows)
	if err != nil {
		t.Fatalf("文件后端写入失败: %v", err)
	}
	if sqStats != flStats {
		t.Fatalf("写入统计不等：sqlite %+v / file %+v", sqStats, flStats)
	}
	if sqStats.Written != len(rows) || sqStats.Duplicate != 0 {
		t.Fatalf("写入统计 = %+v，期望写入 %d / 去重 0", sqStats, len(rows))
	}

	sqRows, err := sq.Query(ctx, Query{})
	if err != nil {
		t.Fatalf("SQLite 查询失败: %v", err)
	}
	flRows, err := fl.Query(ctx, Query{})
	if err != nil {
		t.Fatalf("文件后端查询失败: %v", err)
	}
	assertSameFacts(t, sqRows, flRows)
	if len(sqRows) != len(rows) {
		t.Fatalf("查回 %d 行，期望 %d", len(sqRows), len(rows))
	}
}

// TestConformanceBothBackendsSameQueryFiltering 查询条件（设备 / 指标 / 时间窗 / 条数上限）两套一致。
func TestConformanceBothBackendsSameQueryFiltering(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	rows := conformanceRows()
	if _, err := sq.Put(ctx, rows); err != nil {
		t.Fatalf("SQLite 写入失败: %v", err)
	}
	if _, err := fl.Put(ctx, rows); err != nil {
		t.Fatalf("文件后端写入失败: %v", err)
	}

	cases := []Query{
		{},
		{EntityKey: "ZC-2022-0308"},
		{EntityKey: "ZC-2022-0308", Metric: "usage_count"},
		{Metric: "usage_count"},
		{From: day("2025-11-19"), To: day("2025-11-19").Add(23 * time.Hour)},
		{EntityKey: "ZC-2021-0188", From: day("2025-11-18"), To: day("2025-11-20")},
		{Limit: 2},
		{EntityKey: "查无此机"},
	}
	for i, q := range cases {
		sqRows, err := sq.Query(ctx, q)
		if err != nil {
			t.Fatalf("第 %d 个查询 SQLite 失败: %v", i, err)
		}
		flRows, err := fl.Query(ctx, q)
		if err != nil {
			t.Fatalf("第 %d 个查询文件后端失败: %v", i, err)
		}
		assertSameFacts(t, sqRows, flRows)
	}
}

// TestConformanceBothBackendsSameIdempotency 两套后端的幂等去重口径一致。
func TestConformanceBothBackendsSameIdempotency(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	rows := conformanceRows()

	for _, s := range []Store{sq, fl} {
		if _, err := s.Put(ctx, rows); err != nil {
			t.Fatalf("首次写入失败: %v", err)
		}
	}
	sqAgain, err := sq.Put(ctx, rows)
	if err != nil {
		t.Fatalf("SQLite 重投失败: %v", err)
	}
	flAgain, err := fl.Put(ctx, rows)
	if err != nil {
		t.Fatalf("文件后端重投失败: %v", err)
	}
	if sqAgain != flAgain {
		t.Fatalf("重投统计不等：sqlite %+v / file %+v", sqAgain, flAgain)
	}
	if sqAgain.Written != 0 || sqAgain.Duplicate != len(rows) {
		t.Fatalf("重投统计 = %+v，期望写入 0 / 去重 %d", sqAgain, len(rows))
	}
}

// TestConformanceBothBackendsSameShards 分片清单与行数两套一致。
func TestConformanceBothBackendsSameShards(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	if _, err := sq.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("SQLite 写入失败: %v", err)
	}
	if _, err := fl.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("文件后端写入失败: %v", err)
	}
	sqShards, err := sq.Shards(ctx)
	if err != nil {
		t.Fatalf("SQLite 列分片失败: %v", err)
	}
	flShards, err := fl.Shards(ctx)
	if err != nil {
		t.Fatalf("文件后端列分片失败: %v", err)
	}
	if len(sqShards) != len(flShards) {
		t.Fatalf("分片数不等：sqlite %d / file %d", len(sqShards), len(flShards))
	}
	for i := range sqShards {
		if sqShards[i].Name != flShards[i].Name {
			t.Errorf("第 %d 个分片名 = %q / %q", i, sqShards[i].Name, flShards[i].Name)
		}
		if sqShards[i].Rows != flShards[i].Rows {
			t.Errorf("分片 %s 行数 = %d / %d", sqShards[i].Name, sqShards[i].Rows, flShards[i].Rows)
		}
		if !sqShards[i].Start.Equal(flShards[i].Start) || !sqShards[i].End.Equal(flShards[i].End) {
			t.Errorf("分片 %s 区间 = [%s,%s) / [%s,%s)",
				sqShards[i].Name, sqShards[i].Start, sqShards[i].End, flShards[i].Start, flShards[i].End)
		}
	}
}

// TestConformanceBothBackendsSameLatestUsage 最近一次使用两套一致。
func TestConformanceBothBackendsSameLatestUsage(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	if _, err := sq.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("SQLite 写入失败: %v", err)
	}
	if _, err := fl.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("文件后端写入失败: %v", err)
	}
	for _, key := range []string{"ZC-2022-0308", "ZC-2021-0188", "ZC-2020-0091", "ZC-9999-9999"} {
		sqFact, sqOK, err := sq.LatestUsage(ctx, key)
		if err != nil {
			t.Fatalf("SQLite 查最近一次使用失败: %v", err)
		}
		flFact, flOK, err := fl.LatestUsage(ctx, key)
		if err != nil {
			t.Fatalf("文件后端查最近一次使用失败: %v", err)
		}
		if sqOK != flOK {
			t.Errorf("设备 %s 的命中与否 = %v / %v", key, sqOK, flOK)
			continue
		}
		if !sqOK {
			continue
		}
		assertSameFacts(t, []Fact{sqFact}, []Fact{flFact})
	}
}

// TestConformanceBothBackendsSameWatermarks 水位往返两套一致。
func TestConformanceBothBackendsSameWatermarks(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	at := day("2025-11-19")
	wms := []Watermark{
		{Source: "vendor_usage.csv", Kind: WatermarkKindFile, Path: "usage-inbox/vendor_usage.csv", Line: 477, At: at},
		{Source: "device_gateway", Kind: WatermarkKindCursor, Cursor: "cur-42", At: at.Add(time.Hour)},
	}
	for _, w := range wms {
		if err := sq.SaveWatermark(ctx, w); err != nil {
			t.Fatalf("SQLite 记水位失败: %v", err)
		}
		if err := fl.SaveWatermark(ctx, w); err != nil {
			t.Fatalf("文件后端记水位失败: %v", err)
		}
	}
	sqWms, err := sq.Watermarks(ctx)
	if err != nil {
		t.Fatalf("SQLite 读水位失败: %v", err)
	}
	flWms, err := fl.Watermarks(ctx)
	if err != nil {
		t.Fatalf("文件后端读水位失败: %v", err)
	}
	if len(sqWms) != len(flWms) {
		t.Fatalf("水位条数不等：sqlite %d / file %d", len(sqWms), len(flWms))
	}
	for i := range sqWms {
		if sqWms[i].Source != flWms[i].Source || sqWms[i].Kind != flWms[i].Kind ||
			sqWms[i].Path != flWms[i].Path || sqWms[i].Line != flWms[i].Line ||
			sqWms[i].Cursor != flWms[i].Cursor || !sqWms[i].At.Equal(flWms[i].At) {
			t.Errorf("第 %d 条水位不等：%+v / %+v", i, sqWms[i], flWms[i])
		}
	}
}

// TestConformanceBothBackendsSameDropShards 删分片两套一致。
func TestConformanceBothBackendsSameDropShards(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	if _, err := sq.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("SQLite 写入失败: %v", err)
	}
	if _, err := fl.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("文件后端写入失败: %v", err)
	}
	before := day("2025-11-20")
	sqDropped, err := sq.DropShards(ctx, before)
	if err != nil {
		t.Fatalf("SQLite 删分片失败: %v", err)
	}
	flDropped, err := fl.DropShards(ctx, before)
	if err != nil {
		t.Fatalf("文件后端删分片失败: %v", err)
	}
	if len(sqDropped) != len(flDropped) {
		t.Fatalf("删掉的分片数不等：sqlite %d / file %d", len(sqDropped), len(flDropped))
	}
	for i := range sqDropped {
		if sqDropped[i].Name != flDropped[i].Name {
			t.Errorf("第 %d 个被删分片 = %q / %q", i, sqDropped[i].Name, flDropped[i].Name)
		}
	}
	sqShards, _ := sq.Shards(ctx)
	flShards, _ := fl.Shards(ctx)
	if len(sqShards) != len(flShards) {
		t.Fatalf("删完剩下的分片数不等：sqlite %d / file %d", len(sqShards), len(flShards))
	}
	sqRows, _ := sq.Query(ctx, Query{})
	flRows, _ := fl.Query(ctx, Query{})
	assertSameFacts(t, sqRows, flRows)
}

// TestConformanceBothBackendsRejectSameBadBatch 两套后端对坏批的处置一致。
func TestConformanceBothBackendsRejectSameBadBatch(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	bad := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
		{EntityKey: "ZC-2022-0308", Metric: "", TS: day("2025-11-19"), Value: 1, Source: "vendor_a"},
	}
	sqStats, sqErr := sq.Put(ctx, bad)
	flStats, flErr := fl.Put(ctx, bad)
	if sqErr == nil || flErr == nil {
		t.Fatalf("坏批不该被接受：sqlite err = %v，file err = %v", sqErr, flErr)
	}
	if sqStats.Written != flStats.Written || sqStats.Duplicate != flStats.Duplicate {
		t.Errorf("坏批统计不等：sqlite %+v / file %+v", sqStats, flStats)
	}
	// 两套都不能留下半批数据。
	sqRows, _ := sq.Query(ctx, Query{})
	flRows, _ := fl.Query(ctx, Query{})
	if len(sqRows) != 0 || len(flRows) != 0 {
		t.Errorf("坏批之后库里有残留：sqlite %d 条 / file %d 条", len(sqRows), len(flRows))
	}
}

// TestOpenDispatchesBackend 后端开关：按名字开对应后端，不认识就报错。
func TestOpenDispatchesBackend(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(BackendFile, Options{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开文件后端失败: %v", err)
	}
	defer s.Close()
	if BackendName(s) != BackendFile {
		t.Errorf("后端名 = %q，期望 file", BackendName(s))
	}
	if _, err := s.Put(ctx, conformanceRows()); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	rows, err := s.Query(ctx, Query{})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(rows) != len(conformanceRows()) {
		t.Fatalf("查到 %d 行，期望 %d", len(rows), len(conformanceRows()))
	}

	sq, err := Open(BackendSQLite, Options{Dir: t.TempDir(), ShardDays: 1})
	if err != nil {
		t.Fatalf("开 SQLite 后端失败: %v", err)
	}
	defer sq.Close()
	if BackendName(sq) != BackendSQLite {
		t.Errorf("后端名 = %q，期望 sqlite", BackendName(sq))
	}

	if _, err := Open("mysql", Options{Dir: t.TempDir()}); err == nil {
		t.Errorf("不认识的后端名不该被接受")
	}
}
