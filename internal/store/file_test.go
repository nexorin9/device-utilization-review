package store

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
)

// newFileStore 开一个临时文件库。
func newFileStore(t *testing.T) *FileStore {
	t.Helper()
	s, err := OpenFile(FileOptions{Dir: t.TempDir(), ShardDays: 1})
	if err != nil {
		t.Fatalf("开文件库失败: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestFilePutWritesIntoDailyShards 写入按事实时间落到按日分片。
func TestFilePutWritesIntoDailyShards(t *testing.T) {
	s := newFileStore(t)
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

// TestFilePutIsIdempotentOnSameFact 同一批事实重投不会变成两倍数据。
func TestFilePutIsIdempotentOnSameFact(t *testing.T) {
	s := newFileStore(t)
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
		t.Fatalf("库里总行数 = %d，期望 2（重投不翻倍）", total)
	}
}

// TestFilePutRejectsInvalidBatchAtomically 一批里有一条不合法，整批都不落。
func TestFilePutRejectsInvalidBatchAtomically(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
		{EntityKey: "", Metric: "usage_count", TS: day("2025-11-19"), Value: 1, Source: "vendor_a"},
	}
	stats, err := s.Put(ctx, rows)
	if err == nil {
		t.Fatalf("整批居然写成功了，统计 = %+v", stats)
	}
	if stats.Written != 0 || stats.Duplicate != 0 {
		t.Errorf("被拒的一批统计 = %+v，期望写入 0 / 去重 0", stats)
	}
	var se *errcode.Error
	if !asStoreError(err, &se) || se.Code != errcode.CodeStoreBatchRejected {
		t.Fatalf("错误 = %v，期望 STORE_BATCH_REJECTED", err)
	}
	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 0 {
		t.Fatalf("被拒的一批不该建出分片，实际有 %v", shards)
	}
}

// TestFileQueryFiltersByDeviceMetricWindow 查询按设备 / 指标 / 时间窗过滤。
func TestFileQueryFiltersByDeviceMetricWindow(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 7, "vendor_a", 12),
		fact("ZC-2022-0308", "on_time_minutes", day("2025-11-19").Add(9*time.Hour), 90, "vendor_a", 13),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 14),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	got, err := s.Query(ctx, Query{EntityKey: "ZC-2022-0308"})
	if err != nil {
		t.Fatalf("查设备失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("设备 ZC-2022-0308 查到 %d 行，期望 3", len(got))
	}

	got, err = s.Query(ctx, Query{EntityKey: "ZC-2022-0308", Metric: "usage_count"})
	if err != nil {
		t.Fatalf("查指标失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("按指标查得到 %d 行，期望 2", len(got))
	}

	got, err = s.Query(ctx, Query{
		EntityKey: "ZC-2022-0308",
		From:      day("2025-11-19"),
		To:        day("2025-11-19").Add(23*time.Hour + 59*time.Minute),
	})
	if err != nil {
		t.Fatalf("查时间窗失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("11-19 当天查到 %d 行，期望 2", len(got))
	}
	// 证据行要能点回原始文件行号。
	if got[0].RowRef.Source != "vendor_a" || got[0].RowRef.Line == 0 {
		t.Errorf("证据锚点 = %+v，期望带上来源文件名与行号", got[0].RowRef)
	}
}

// TestFileQueryKeepsDims 设备维度要原样存回来。
func TestFileQueryKeepsDims(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{{
		EntityKey: "ZC-2022-0308",
		Metric:    "usage_count",
		TS:        day("2025-11-19").Add(9 * time.Hour),
		Value:     12.5,
		Source:    "vendor_a",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: 11, RawLine: "ZC-2022-0308,12"},
		Dims:      map[string]string{"vendor": "a", "category": "影像"},
	}}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	got, err := s.Query(ctx, Query{EntityKey: "ZC-2022-0308"})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("查到 %d 行，期望 1", len(got))
	}
	if got[0].Dims["vendor"] != "a" || got[0].Dims["category"] != "影像" {
		t.Errorf("维度 = %v，期望原样存回", got[0].Dims)
	}
	if got[0].Value != 12.5 {
		t.Errorf("量值 = %v，期望 12.5", got[0].Value)
	}
	if got[0].RowRef.RawLine != "ZC-2022-0308,12" {
		t.Errorf("原始行文本 = %q，期望原样存回", got[0].RowRef.RawLine)
	}
}

// TestFileLatestUsage 最近一次使用取最新的那条。
func TestFileLatestUsage(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 7, "vendor_a", 12),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	latest, ok, err := s.LatestUsage(ctx, "ZC-2022-0308")
	if err != nil {
		t.Fatalf("查最近一次使用失败: %v", err)
	}
	if !ok {
		t.Fatalf("查不到最近一次使用")
	}
	if !latest.TS.Equal(day("2025-11-19").Add(9 * time.Hour)) {
		t.Errorf("最近一次使用 = %s，期望 2025-11-19 09:00", latest.TS)
	}
	if latest.RowRef.Line != 12 {
		t.Errorf("证据行号 = %d，期望 12", latest.RowRef.Line)
	}
	if _, ok, err := s.LatestUsage(ctx, "ZC-9999-9999"); err != nil || ok {
		t.Errorf("库里没有的设备应当查不到，ok = %v，err = %v", ok, err)
	}
}

// TestFileWatermarksRoundTrip 水位按来源覆盖写，读回按来源排序。
func TestFileWatermarksRoundTrip(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	at := day("2025-11-19")
	if err := s.SaveWatermark(ctx, Watermark{
		Source: "vendor_usage.csv", Kind: WatermarkKindFile,
		Path: "usage-inbox/2025-11-19/vendor_usage.csv", Line: 477, At: at,
	}); err != nil {
		t.Fatalf("记水位失败: %v", err)
	}
	if err := s.SaveWatermark(ctx, Watermark{
		Source: "device_gateway", Kind: WatermarkKindCursor, Cursor: "cur-42", At: at,
	}); err != nil {
		t.Fatalf("记游标水位失败: %v", err)
	}
	// 同一来源覆盖写。
	if err := s.SaveWatermark(ctx, Watermark{
		Source: "vendor_usage.csv", Kind: WatermarkKindFile,
		Path: "usage-inbox/2025-11-19/vendor_usage.csv", Line: 512, At: at.Add(time.Hour),
	}); err != nil {
		t.Fatalf("覆盖水位失败: %v", err)
	}

	wms, err := s.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(wms) != 2 {
		t.Fatalf("水位条数 = %d，期望 2", len(wms))
	}
	if wms[0].Source != "device_gateway" || wms[1].Source != "vendor_usage.csv" {
		t.Errorf("水位顺序 = %q, %q，期望按来源排序", wms[0].Source, wms[1].Source)
	}
	if wms[1].Line != 512 {
		t.Errorf("水位行号 = %d，期望覆盖写后的 512", wms[1].Line)
	}
	if wms[0].Cursor != "cur-42" {
		t.Errorf("游标 = %q，期望 cur-42", wms[0].Cursor)
	}
	// 水位不合法要给结构化错误。
	if err := s.SaveWatermark(ctx, Watermark{Source: "", Kind: WatermarkKindFile}); err == nil {
		t.Errorf("空来源的水位不该被接受")
	}
}

// TestFileDropShards 删除起点早于给定时刻的分片。
func TestFileDropShards(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	dropped, err := s.DropShards(ctx, day("2025-11-19"))
	if err != nil {
		t.Fatalf("删分片失败: %v", err)
	}
	if len(dropped) != 1 || dropped[0].Name != "facts_20251118" {
		t.Fatalf("删掉的分片 = %v，期望只有 facts_20251118", dropped)
	}
	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 1 || shards[0].Name != "facts_20251119" {
		t.Fatalf("剩下的分片 = %v，期望只有 facts_20251119", shards)
	}
	if _, err := os.Stat(filepath.Join(s.Path(), "facts_20251118.jsonl")); !os.IsNotExist(err) {
		t.Errorf("被删分片的数据文件还在")
	}
}

// TestFileCorruptShardIsSkippedAndCounted 分片数据坏了：跳过并报警，其余分片照常可读。
func TestFileCorruptShardIsSkippedAndCounted(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	// 往 11-18 那片里塞一行坏数据（模拟磁盘损坏 / 半截写入）。
	bad := filepath.Join(s.Path(), "facts_20251118.jsonl")
	f, err := os.OpenFile(bad, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("打开分片失败: %v", err)
	}
	if _, err := f.WriteString("{这不是一行合法 JSON\n"); err != nil {
		t.Fatalf("写坏行失败: %v", err)
	}
	f.Close()

	got, err := s.Query(ctx, Query{})
	if err == nil {
		t.Fatalf("坏分片不该静默通过，期望报错")
	}
	var se *errcode.Error
	if !asStoreError(err, &se) || se.Code != errcode.CodeStoreShardCorrupt {
		t.Fatalf("错误 = %v，期望 STORE_SHARD_CORRUPT", err)
	}
	if !strings.Contains(se.Message, "facts_20251118") {
		t.Errorf("错误信息 = %q，期望点名坏分片", se.Message)
	}
	// 好分片的数据照常返回。
	if len(got) != 1 || got[0].EntityKey != "ZC-2021-0188" {
		t.Fatalf("好分片的数据 = %v，期望只剩 ZC-2021-0188 一条", got)
	}
	corrupt, err := s.CorruptShards(ctx)
	if err != nil {
		t.Fatalf("读坏分片清单失败: %v", err)
	}
	if len(corrupt) != 1 || corrupt[0].Name != "facts_20251118" {
		t.Fatalf("坏分片清单 = %v，期望 facts_20251118 一条", corrupt)
	}
}

// TestFileIndexInconsistentIsRebuilt 索引与数据不一致：以数据为准，重建索引。
func TestFileIndexInconsistentIsRebuilt(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	// 索引文件写成垃圾：头也读不出来。
	idx := filepath.Join(s.Path(), "facts_20251119.idx")
	if err := os.WriteFile(idx, []byte("这不是索引\n"), 0o644); err != nil {
		t.Fatalf("写坏索引失败: %v", err)
	}

	got, err := s.Query(ctx, Query{})
	if err != nil {
		t.Fatalf("索引坏了不该让查询失败（应重建索引）: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("重建索引后查到 %d 行，期望 2", len(got))
	}
	rebuilt := s.RebuiltShards(ctx)
	if len(rebuilt) != 1 || rebuilt[0] != "facts_20251119" {
		t.Fatalf("重建过的分片 = %v，期望 facts_20251119", rebuilt)
	}
}

// TestFileIndexTruncatedIsRebuilt 索引少了几条（头还在）：也要重建，不能少给数据。
func TestFileIndexTruncatedIsRebuilt(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	rows := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, rows); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	// 索引只留头 + 第一条：头里的行数与实际条目数对不上 → 重建。
	idx := filepath.Join(s.Path(), "facts_20251119.idx")
	b, err := os.ReadFile(idx)
	if err != nil {
		t.Fatalf("读索引失败: %v", err)
	}
	firstLine := b[:indexHeaderSize]
	rest := b[indexHeaderSize:]
	nl := strings.IndexByte(string(rest), '\n')
	if err := os.WriteFile(idx, append(append([]byte{}, firstLine...), rest[:nl+1]...), 0o644); err != nil {
		t.Fatalf("截断索引失败: %v", err)
	}

	got, err := s.Query(ctx, Query{})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("索引截断后查到 %d 行，期望重建后拿到 2 条", len(got))
	}
}

// TestFileWriteFailureRollsBackBatch 提交中途写失败：整批一条都不留。
func TestFileWriteFailureRollsBackBatch(t *testing.T) {
	s := newFileStore(t)
	ctx := context.Background()

	// 先给两个分片各写一条，确立基线。
	base := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(10*time.Hour), 3, "vendor_b", 13),
	}
	if _, err := s.Put(ctx, base); err != nil {
		t.Fatalf("基线写入失败: %v", err)
	}
	before := shardFileSizes(t, s.Path())

	// 把 11-19 那片的数据文件换成一个目录：追加写必然失败。
	// 用目录而不是 chmod，是为了让「写不进去」这件事与运行用户无关。
	victim := filepath.Join(s.Path(), "facts_20251119.jsonl")
	if err := os.Remove(victim); err != nil {
		t.Fatalf("移除分片失败: %v", err)
	}
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}

	batch := []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-18").Add(11*time.Hour), 99, "vendor_a", 21),
		fact("ZC-2021-0188", "usage_count", day("2025-11-19").Add(11*time.Hour), 88, "vendor_b", 22),
	}
	stats, err := s.Put(ctx, batch)
	if err == nil {
		t.Fatalf("写失败的一批居然成功了，统计 = %+v", stats)
	}
	if stats.Written != 0 {
		t.Errorf("失败的一批统计 = %+v，期望写入 0", stats)
	}
	var se *errcode.Error
	if !asStoreError(err, &se) || se.Code != errcode.CodeStoreWriteFailed {
		t.Fatalf("错误 = %v，期望 STORE_WRITE_FAILED", err)
	}

	// 11-18 那片先写成功、后被回滚：行数必须回到基线。
	shards, err := s.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	for _, sh := range shards {
		if sh.Name == "facts_20251118" && sh.Rows != 1 {
			t.Errorf("回滚后 facts_20251118 行数 = %d，期望回到 1", sh.Rows)
		}
	}
	if got := shardFileSizes(t, s.Path()); got["facts_20251118.jsonl"] != before["facts_20251118.jsonl"] {
		t.Errorf("回滚后 11-18 分片大小 = %d，期望回到 %d",
			got["facts_20251118.jsonl"], before["facts_20251118.jsonl"])
	}
}

// TestFileRecoversJournalAfterCrash 进程死在提交中途：下次启动按回滚日志恢复。
func TestFileRecoversJournalAfterCrash(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFile(FileOptions{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开文件库失败: %v", err)
	}
	ctx := context.Background()
	if _, err := s.Put(ctx, []Fact{
		fact("ZC-2022-0308", "usage_count", day("2025-11-19").Add(9*time.Hour), 12, "vendor_a", 11),
	}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	before := shardFileSizes(t, dir)
	s.Close()

	// 模拟「提交写了一半进程就没了」：手工造一份回滚日志 + 半截数据。
	shard := filepath.Join(dir, "facts_20251119.jsonl")
	f, err := os.OpenFile(shard, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("打开分片失败: %v", err)
	}
	f.WriteString("{\"entity_key\":\"半截\n")
	f.Close()
	journal := `{"batch_id":"batch-x","shards":[{"name":"facts_20251119","data_size":` +
		strconv.FormatInt(before["facts_20251119.jsonl"], 10) + `,"idx_size":0,"header":"","data_exists":true,"idx_exists":false}]}`
	if err := os.MkdirAll(filepath.Join(dir, fileTmpDir), 0o755); err != nil {
		t.Fatalf("建临时目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileTmpDir, fileJournalName), []byte(journal), 0o644); err != nil {
		t.Fatalf("写回滚日志失败: %v", err)
	}

	s2, err := OpenFile(FileOptions{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("重启开库失败: %v", err)
	}
	defer s2.Close()
	after := shardFileSizes(t, dir)
	if after["facts_20251119.jsonl"] != before["facts_20251119.jsonl"] {
		t.Errorf("恢复后分片大小 = %d，期望回到 %d",
			after["facts_20251119.jsonl"], before["facts_20251119.jsonl"])
	}
	if _, err := os.Stat(filepath.Join(dir, fileTmpDir, fileJournalName)); !os.IsNotExist(err) {
		t.Errorf("恢复后回滚日志应被清掉")
	}
}

// TestFileIndexHeaderIsFixedWidth 索引头必须定长，才能原地覆写。
func TestFileIndexHeaderIsFixedWidth(t *testing.T) {
	h1 := encodeIndexHeader(0, 0)
	h2 := encodeIndexHeader(1234567890123, 987654)
	if len(h1) != indexHeaderSize || len(h2) != indexHeaderSize {
		t.Fatalf("索引头长度 = %d / %d，期望都是 %d", len(h1), len(h2), indexHeaderSize)
	}
	dataSize, rows, ok := decodeIndexHeader(h2)
	if !ok {
		t.Fatalf("索引头解不出来")
	}
	if dataSize != 1234567890123 || rows != 987654 {
		t.Errorf("索引头 = (%d, %d)，期望 (1234567890123, 987654)", dataSize, rows)
	}
	if _, _, ok := decodeIndexHeader([]byte("短")); ok {
		t.Errorf("太短的头不该解得出来")
	}
}

// TestFileBackendHasNoSQLiteDependency 事实库包本身不依赖 SQLite 驱动。
//
// 这是「内网装不上驱动时也要能编译」这条承诺的机械保证：file 后端只用
// 标准库，驱动单独放在 internal/store/sqlitedriver 里。
func TestFileBackendHasNoSQLiteDependency(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读包目录失败: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("读 %s 失败: %v", e.Name(), err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "import") && !strings.HasPrefix(line, "\"") && !strings.HasPrefix(line, "_ \"") {
				continue
			}
			if strings.Contains(line, "modernc.org/sqlite") {
				t.Errorf("%s 里引了 SQLite 驱动（%s）；驱动应单独放在 internal/store/sqlitedriver", e.Name(), line)
			}
		}
	}
}

// shardFileSizes 数一个目录下各分片文件的大小。
func shardFileSizes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), shardPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out[e.Name()] = info.Size()
	}
	return out
}

// asStoreError 把错误断言成存储层的结构化错误。
func asStoreError(err error, target **errcode.Error) bool {
	if err == nil {
		return false
	}
	se, ok := err.(*errcode.Error)
	if !ok {
		return false
	}
	*target = se
	return true
}
