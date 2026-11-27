package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"

	// SQLite 驱动不在事实库包里引入（见 internal/store/sqlitedriver）：
	// file 后端只用标准库，内网装不上驱动时事实库包照样能编译。
	_ "device-utilization-review/internal/store/sqlitedriver"
)

// newTestStore 开一个临时库。
func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLite(SQLiteOptions{Dir: t.TempDir(), ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// fact 造一条事实行。
func fact(entity, metric string, ts time.Time, value float64, source string, line int) Fact {
	return Fact{
		EntityKey: entity,
		Metric:    metric,
		TS:        ts.UTC(),
		Value:     value,
		Source:    source,
		RowRef:    ingest.RowRef{Source: source, Line: line, RawLine: fmt.Sprintf("%s,%s,%d", entity, metric, line)},
	}
}

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

// TestPutWritesIntoDailyShards 写入按事实时间落到按日分片。
func TestPutWritesIntoDailyShards(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 7, "vendor_a", 12),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	stats, err := s.Put(ctx, rows)
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if stats.Written != 3 || stats.Duplicate != 0 || stats.Shards != 2 {
		t.Fatalf("写入统计 = %+v，期望写入 3 / 去重 0 / 分片 2", stats)
	}

	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 2 {
		t.Fatalf("分片数 = %d，期望 2", len(shards))
	}
	byName := map[string]Shard{}
	for _, sh := range shards {
		byName[sh.Name] = sh
	}
	sh18, ok := byName["facts_20251118"]
	if !ok {
		t.Fatalf("缺分片 facts_20251118，实际有 %v", byName)
	}
	if sh18.Rows != 1 {
		t.Errorf("facts_20251118 行数 = %d，期望 1", sh18.Rows)
	}
	if !sh18.Start.Equal(day("2025-11-18")) || !sh18.End.Equal(day("2025-11-19")) {
		t.Errorf("分片区间 = [%s, %s)，期望 [2025-11-18, 2025-11-19)", sh18.Start, sh18.End)
	}
	sh19, ok := byName["facts_20251119"]
	if !ok {
		t.Fatalf("缺分片 facts_20251119，实际有 %v", byName)
	}
	if sh19.Rows != 2 {
		t.Errorf("facts_20251119 行数 = %d，期望 2", sh19.Rows)
	}
}

// TestPutIsIdempotentOnSameFact 同一批事实重投不会变成两倍数据。
func TestPutIsIdempotentOnSameFact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(9*time.Hour), 4, "vendor_b", 12),
	}
	first, err := s.Put(ctx, rows)
	if err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	if first.Written != 2 {
		t.Fatalf("首次写入 = %d 行，期望 2", first.Written)
	}

	second, err := s.Put(ctx, rows)
	if err != nil {
		t.Fatalf("重投写入失败: %v", err)
	}
	if second.Written != 0 || second.Duplicate != 2 {
		t.Fatalf("重投统计 = %+v，期望写入 0 / 去重 2", second)
	}

	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	total := 0
	for _, sh := range shards {
		total += sh.Rows
	}
	if total != 2 {
		t.Errorf("库里总行数 = %d，期望 2（重投不该翻倍）", total)
	}

	// 量值改了但时间与来源没变 → 仍是同一条事实，不该新增。
	changed := rows[0]
	changed.Value = 999
	third, err := s.Put(ctx, []Fact{changed})
	if err != nil {
		t.Fatalf("改值重投失败: %v", err)
	}
	if third.Written != 0 || third.Duplicate != 1 {
		t.Errorf("改值重投统计 = %+v，期望写入 0 / 去重 1", third)
	}
}

// TestPutRejectsInvalidRowAndWritesNothing 字段不合法时整批拒收。
func TestPutRejectsInvalidRowAndWritesNothing(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	bad := fact("", "usage_count", day("2025-11-19"), 1, "vendor_a", 1)
	good := fact("ZC-2022-0308", "usage_count", day("2025-11-19"), 1, "vendor_a", 2)

	stats, err := s.Put(ctx, []Fact{good, bad})
	if err == nil {
		t.Fatal("不合法的事实行应当整批拒收")
	}
	if errcode.CodeOf(err) != string(errcode.CodeStoreBatchRejected) {
		t.Errorf("错误码 = %s，期望 %s", errcode.CodeOf(err), errcode.CodeStoreBatchRejected)
	}
	if stats.Written != 0 {
		t.Errorf("拒收时统计写入 = %d，期望 0", stats.Written)
	}
	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	for _, sh := range shards {
		if sh.Rows != 0 {
			t.Errorf("分片 %s 有 %d 行，期望 0（整批拒收不能留半批）", sh.Name, sh.Rows)
		}
	}
}

// TestPutRollsBackWholeBatchWhenShardCorrupt 事务中途失败不留半批数据。
//
// 一批事实跨两个分片，后一个分片结构坏了：整批必须回滚，先写进去的
// 那几行也不能留下 —— 库里要么是整批，要么什么都没有。
func TestPutRollsBackWholeBatchWhenShardCorrupt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 造一个结构不对的分片：缺列。
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE facts_20251119 (wrong_col TEXT)`); err != nil {
		t.Fatalf("造坏分片失败: %v", err)
	}

	good := fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11)
	corrupt := fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(9*time.Hour), 3, "vendor_b", 12)

	_, err := s.Put(ctx, []Fact{good, corrupt})
	if err == nil {
		t.Fatal("写进坏分片应当报错")
	}
	if errcode.CodeOf(err) != string(errcode.CodeStoreShardCorrupt) {
		t.Errorf("错误码 = %s，期望 %s", errcode.CodeOf(err), errcode.CodeStoreShardCorrupt)
	}
	if !strings.Contains(err.Error(), "facts_20251119") {
		t.Errorf("错误信息应点名坏分片，实际: %v", err)
	}

	// 回滚后好分片里一行都不能有（分片表本身也随事务一起回滚）。
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM facts_20251118`).Scan(&n)
	if err != nil {
		if !strings.Contains(err.Error(), "no such table") {
			t.Fatalf("数好分片行数失败: %v", err)
		}
		n = 0
	}
	if n != 0 {
		t.Errorf("好分片留了 %d 行，期望 0（事务必须整批回滚）", n)
	}
	// 水位表是事务外建的，不该受这次回滚影响。
	var wmCount int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM watermarks`).Scan(&wmCount); err != nil {
		t.Fatalf("数水位条数失败: %v", err)
	}
	if wmCount != 0 {
		t.Errorf("水位条数 = %d，期望 0", wmCount)
	}
}

// TestQueryByDeviceAndWindow 按设备 + 时间窗取数。
func TestQueryByDeviceAndWindow(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-17").Add(9*time.Hour), 10, "vendor_a", 1),
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 11, "vendor_a", 2),
		fact("ZC-2022-0308", "on_time_minutes", day("2025-11-18").Add(10*time.Hour), 42, "vendor_a", 3),
		fact("ZC-2021-0188", "usage_count", day("2025-11-18").Add(11*time.Hour), 5, "vendor_b", 4),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	got, err := s.Query(ctx, Query{
		EntityKey: "ZC-2022-0308",
		From:      day("2025-11-18"),
		To:        day("2025-11-18").Add(23*time.Hour + 59*time.Minute),
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("按设备 + 窗口查到 %d 行，期望 2", len(got))
	}
	for _, f := range got {
		if f.EntityKey != "ZC-2022-0308" {
			t.Errorf("查到了别的设备 %s", f.EntityKey)
		}
		if f.TS.Before(day("2025-11-18")) || f.TS.After(day("2025-11-18").Add(24*time.Hour)) {
			t.Errorf("查到窗口外的事实 %s", f.TS)
		}
	}
	// 证据行与量值要能对回去 —— 判定与派单文案都指着它。
	if got[0].Value != 11 || got[0].RowRef.Line != 2 {
		t.Errorf("第一条 = %+v，期望量值 11 / 行号 2", got[0])
	}

	// 指标过滤。
	only, err := s.Query(ctx, Query{EntityKey: "ZC-2022-0308", Metric: "on_time_minutes"})
	if err != nil {
		t.Fatalf("按指标查询失败: %v", err)
	}
	if len(only) != 1 || only[0].Metric != "on_time_minutes" {
		t.Fatalf("按指标查询 = %d 行，期望 1 行 on_time_minutes", len(only))
	}

	// 查别的设备不该串行。
	other, err := s.Query(ctx, Query{EntityKey: "ZC-2020-0091"})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(other) != 0 {
		t.Errorf("查不存在的设备返回 %d 行，期望 0", len(other))
	}
}

// TestQueryUsesEntityTsIndex 查询走 (entity_key, ts) 索引，不是全表扫。
func TestQueryUsesEntityTsIndex(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.Put(ctx, []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 1, "vendor_a", 1),
	}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`EXPLAIN QUERY PLAN SELECT ts FROM facts_20251119 WHERE entity_key = ? AND ts >= ? AND ts <= ?`,
		"ZC-2022-0308", 0, 1<<40)
	if err != nil {
		t.Fatalf("读执行计划失败: %v", err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("读执行计划失败: %v", err)
		}
		plan = append(plan, detail)
	}
	joined := strings.ToUpper(strings.Join(plan, " | "))
	if !strings.Contains(joined, "INDEX") || !strings.Contains(joined, "ENTITY_KEY") {
		t.Errorf("执行计划未走 (entity_key, ts) 索引: %s", joined)
	}
	if strings.Contains(joined, "SCAN FACTS_20251119") {
		t.Errorf("执行计划走了全表扫: %s", joined)
	}
}

// TestLatestUsageReturnsMostRecent 取某台设备最近一条事实。
func TestLatestUsageReturnsMostRecent(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.Put(ctx, []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-17").Add(9*time.Hour), 10, "vendor_a", 1),
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 11, "vendor_a", 2),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 5, "vendor_b", 3),
	}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	latest, ok, err := s.LatestUsage(ctx, "ZC-2022-0308")
	if err != nil {
		t.Fatalf("查最近使用失败: %v", err)
	}
	if !ok {
		t.Fatal("应当查到最近一次使用")
	}
	if !latest.TS.Equal(day("2025-11-19").Add(9*time.Hour)) || latest.Value != 11 {
		t.Errorf("最近一次使用 = %s / %v，期望 2025-11-19 09:00 / 11", latest.TS, latest.Value)
	}

	_, ok, err = s.LatestUsage(ctx, "ZC-2020-0091")
	if err != nil {
		t.Fatalf("查最近使用失败: %v", err)
	}
	if ok {
		t.Error("没有流水的设备不该报有最近一次使用")
	}
}

// TestWatermarkRoundTrip 水位写入与读回。
func TestWatermarkRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	at := day("2025-11-19").Add(12 * time.Hour)
	wm := Watermark{
		Source: "vendor_usage.csv",
		Kind:   WatermarkKindFile,
		Path:   "/var/spool/usage-inbox/2025-11-19/vendor_usage.csv",
		Line:   477,
		At:     at,
	}
	if err := s.SaveWatermark(ctx, wm); err != nil {
		t.Fatalf("写水位失败: %v", err)
	}

	ws, err := s.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(ws) != 1 {
		t.Fatalf("水位条数 = %d，期望 1", len(ws))
	}
	got := ws[0]
	if got.Source != wm.Source || got.Kind != WatermarkKindFile || got.Path != wm.Path ||
		got.Line != 477 || !got.At.Equal(at) {
		t.Errorf("读回水位 = %+v，期望 %+v", got, wm)
	}

	// 同一来源再记一次 → 覆盖，不追加。
	wm.Line = 500
	wm.At = at.Add(time.Hour)
	if err := s.SaveWatermark(ctx, wm); err != nil {
		t.Fatalf("覆盖水位失败: %v", err)
	}
	ws, err = s.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(ws) != 1 || ws[0].Line != 500 {
		t.Errorf("覆盖后水位 = %+v，期望 1 条且行号 500", ws)
	}

	// 游标型水位。
	cur := Watermark{Source: "device_gateway", Kind: WatermarkKindCursor, Cursor: "cur-2025-11-19-88", At: at}
	if err := s.SaveWatermark(ctx, cur); err != nil {
		t.Fatalf("写游标水位失败: %v", err)
	}
	ws, err = s.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(ws) != 2 {
		t.Fatalf("水位条数 = %d，期望 2", len(ws))
	}
	// 按来源排序，device_gateway 在前。
	if ws[0].Source != "device_gateway" || ws[0].Cursor != "cur-2025-11-19-88" {
		t.Errorf("游标水位 = %+v", ws[0])
	}
}

// TestWatermarkInvalidRejected 水位不合法当场报错，不写库。
func TestWatermarkInvalidRejected(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	cases := []struct {
		name string
		wm   Watermark
	}{
		{"来源为空", Watermark{Kind: WatermarkKindFile, Path: "/tmp/a.csv", Line: 1}},
		{"文件型缺路径", Watermark{Source: "a.csv", Kind: WatermarkKindFile, Line: 1}},
		{"游标型缺游标", Watermark{Source: "device_gateway", Kind: WatermarkKindCursor}},
		{"类型不认识", Watermark{Source: "a.csv", Kind: "telepathy"}},
	}
	for _, c := range cases {
		err := s.SaveWatermark(ctx, c.wm)
		if err == nil {
			t.Errorf("%s：应当报错", c.name)
			continue
		}
		if errcode.CodeOf(err) != string(errcode.CodeStoreWatermarkInvalid) {
			t.Errorf("%s：错误码 = %s，期望 %s", c.name, errcode.CodeOf(err), errcode.CodeStoreWatermarkInvalid)
		}
	}
	ws, err := s.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(ws) != 0 {
		t.Errorf("非法水位不该落库，实际有 %d 条", len(ws))
	}
}

// TestConcurrentWritesSameShard 并发写同一分片不丢不重。
func TestConcurrentWritesSameShard(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	const workers = 8
	const perWorker = 40

	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	start := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			rows := make([]Fact, 0, perWorker)
			for i := 0; i < perWorker; i++ {
				rows = append(rows, fact(
					fmt.Sprintf("ZC-2022-%04d", w),
					"usage_count",
					day("2025-11-19").Add(time.Duration(i)*time.Minute),
					float64(i),
					"vendor_a",
					w*100+i,
				))
			}
			if _, err := s.Put(ctx, rows); err != nil {
				errCh <- err
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发写失败: %v", err)
	}

	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	total := 0
	for _, sh := range shards {
		total += sh.Rows
	}
	if total != workers*perWorker {
		t.Errorf("并发写后总行数 = %d，期望 %d", total, workers*perWorker)
	}
}

// TestWriteFailsWhenDiskFull 磁盘写失败时报结构化错误码，且不静默改数据。
func TestWriteFailsWhenDiskFull(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.Put(ctx, []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 1, "vendor_a", 1),
	}); err != nil {
		t.Fatalf("预置写入失败: %v", err)
	}

	// 把库的空间上限压到当前页数 + 1：再写就写不进去了（真·磁盘满）。
	var pages int
	if err := s.db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatalf("读页数失败: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", pages+1)); err != nil {
		t.Fatalf("设页数上限失败: %v", err)
	}

	rows := make([]Fact, 0, 2000)
	for i := 0; i < 2000; i++ {
		rows = append(rows, fact(
			fmt.Sprintf("ZC-2022-%04d", i),
			"usage_count",
			day("2025-11-19").Add(time.Duration(i)*time.Minute),
			float64(i),
			"vendor_a",
			i,
		))
	}
	_, err := s.Put(ctx, rows)
	if err == nil {
		t.Fatal("磁盘写满时应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeStoreWriteFailed) && code != string(errcode.CodeStoreBatchRejected) {
		t.Errorf("错误码 = %s，期望 %s / %s", code, errcode.CodeStoreWriteFailed, errcode.CodeStoreBatchRejected)
	}

	// 放开上限后库还能用 —— 写失败不能把库写坏。
	if _, err := s.db.ExecContext(ctx, "PRAGMA max_page_count = 1000000"); err != nil {
		t.Fatalf("放开页数上限失败: %v", err)
	}
	ok, err := s.Put(ctx, []Fact{
		fact("ZC-2023-0001", "usage_count", day("2025-11-20").Add(9*time.Hour), 3, "vendor_a", 1),
	})
	if err != nil {
		t.Fatalf("写失败后库应仍可用: %v", err)
	}
	if ok.Written != 1 {
		t.Errorf("写失败后补写 = %+v，期望写入 1", ok)
	}
}

// TestDropShardsBeforeDate 保留期清理只删过期分片。
func TestDropShardsBeforeDate(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.Put(ctx, []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-15").Add(9*time.Hour), 1, "vendor_a", 1),
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 2, "vendor_a", 2),
	}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	dropped, err := s.DropShards(ctx, day("2025-11-18"))
	if err != nil {
		t.Fatalf("清理分片失败: %v", err)
	}
	if len(dropped) != 1 || dropped[0].Name != "facts_20251115" {
		t.Fatalf("清理结果 = %+v，期望只删 facts_20251115", dropped)
	}
	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 1 || shards[0].Name != "facts_20251119" {
		t.Errorf("清理后分片 = %+v，期望只剩 facts_20251119", shards)
	}
}

// TestFactKeyDistinguishesFacts 幂等键按 (实体键, 指标, 时间, 来源) 区分。
func TestFactKeyDistinguishesFacts(t *testing.T) {
	base := fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 7, "vendor_a", 11)
	k1 := FactKey(base)
	if k1 != FactKey(base) {
		t.Error("同一条事实的幂等键应当稳定")
	}
	other := base
	other.TS = base.TS.Add(time.Minute)
	if FactKey(other) == k1 {
		t.Error("时间不同应当是不同事实")
	}
	other = base
	other.Source = "vendor_b"
	if FactKey(other) == k1 {
		t.Error("来源不同应当是不同事实")
	}
	other = base
	other.Metric = "on_time_minutes"
	if FactKey(other) == k1 {
		t.Error("指标不同应当是不同事实")
	}
	other = base
	other.EntityKey = "ZC-2021-0188"
	if FactKey(other) == k1 {
		t.Error("实体键不同应当是不同事实")
	}
}

// TestShardNamingRoundTrip 分片名与起点互转。
func TestShardNamingRoundTrip(t *testing.T) {
	start := day("2025-11-19")
	name := ShardName(start)
	if name != "facts_20251119" {
		t.Errorf("分片名 = %s，期望 facts_20251119", name)
	}
	back, ok := ParseShardName(name)
	if !ok || !back.Equal(start) {
		t.Errorf("分片名反解 = %s / %v，期望 2025-11-19", back, ok)
	}
	if _, ok := ParseShardName("watermarks"); ok {
		t.Error("非分片名不该被认成分片")
	}
	if _, ok := ParseShardName("facts_20251399"); ok {
		t.Error("非法日期不该被认成分片")
	}
}

// TestShardDaysBucketing 分片粒度大于一天时按整档分片。
//
// 档位按 Unix 天数整除分档 —— 与具体日期无关，重启重算得到同一个分片，
// 不会出现「昨天算的分片名今天变了」。
func TestShardDaysBucketing(t *testing.T) {
	a := ShardStart(day("2025-11-19").Add(13*time.Hour), 3)
	b := ShardStart(day("2025-11-19").Add(23*time.Hour), 3)
	if !a.Equal(b) {
		t.Errorf("同一天内的两个时刻落到了不同分片: %s / %s", a, b)
	}
	if !a.Equal(ShardStart(a, 3)) {
		t.Errorf("分片起点自身再算一遍应当不变: %s", a)
	}
	if end := ShardEnd(a, 3); !end.Equal(a.Add(72 * time.Hour)) {
		t.Errorf("档长 = %s，期望 72 小时", end.Sub(a))
	}
	// 跨档后必须落到新分片。
	next := ShardStart(a.Add(72*time.Hour), 3)
	if next.Equal(a) {
		t.Errorf("跨档后仍在同一分片: %s", next)
	}
}
