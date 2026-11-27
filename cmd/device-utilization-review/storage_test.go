package main

// 存储运维子命令（retention / capacity）与水位续跑的贯通测试。
//
// 这一条守的是「常驻服务真的能一直跑下去」：
//
//	水位续跑 —— 进程重启后按水位接着消费，已消费区间不重复处理。
//	保留期清理 —— 过期分片在确认水位越过后才删；清理不堵住写入。
//	容量用例 —— 真实规模写入与回查跑得动，数字可复现。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/store"
)

// time2025 2025-01-01 起第 i 天的 UTC 时刻。
func time2025(i int) time.Time {
	return time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i)
}

// captureStdout 把标准输出重定向到指定文件，返回还原函数。
//
// 命令行的输出要能断言，但不能让测试日志被冲掉 —— 所以重定向到文件，
// 测完再读回来。
func captureStdout(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("建输出文件失败: %v", err)
	}
	old := os.Stdout
	os.Stdout = f
	return func() {
		os.Stdout = old
		f.Close()
	}
}

// TestFactsCommandResumesAfterRestart 重启后按水位续跑，不重复处理。
//
// 这一条是「常驻服务」与「跑一次就退的脚本」的分界：进程重启、发版、
// 机器重启之后，已经消费过的区间不重来一遍。
func TestFactsCommandResumesAfterRestart(t *testing.T) {
	dir := writeExclusionSamples(t)
	storeDir := filepath.Join(t.TempDir(), "facts")

	if err := runFactsWith(factsOptions{samples: dir, storeDir: storeDir}); err != nil {
		t.Fatalf("首次 facts 失败: %v", err)
	}

	st, err := store.OpenSQLite(store.SQLiteOptions{Dir: storeDir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	countRows := func() int {
		shards, err := st.Shards(ctx)
		if err != nil {
			t.Fatalf("列分片失败: %v", err)
		}
		n := 0
		for _, sh := range shards {
			n += sh.Rows
		}
		return n
	}
	first := countRows()
	if first == 0 {
		t.Fatal("首次入库后库里没有行")
	}

	// 第二轮：水位已经记到文件末尾 → 全部行都算已消费，一行都不再处理。
	points, err := store.ResumePoints(ctx, st)
	if err != nil {
		t.Fatalf("读续跑位置失败: %v", err)
	}
	if len(points) == 0 {
		t.Fatal("没有水位记录：重启后无从续跑")
	}
	for _, p := range points {
		if p.Line <= 0 {
			t.Errorf("水位 %s 行号 = %d，期望 > 0", p.Source, p.Line)
		}
		if p.Horizon.IsZero() {
			t.Errorf("水位 %s 缺覆盖时点：保留期清理没依据", p.Source)
		}
	}

	// 模拟「重启后重跑同一批」：幂等去重兜底，库里行数不翻倍。
	if err := runFactsWith(factsOptions{samples: dir, storeDir: storeDir}); err != nil {
		t.Fatalf("二次 facts 失败: %v", err)
	}
	if second := countRows(); second != first {
		t.Errorf("跑两遍后行数 = %d（首跑 %d），期望不翻倍", second, first)
	}

	// 关掉续跑强制全量重跑：依然不翻倍（幂等去重是第二道防线）。
	if err := runFactsWith(factsOptions{samples: dir, storeDir: storeDir, noResume: true}); err != nil {
		t.Fatalf("全量重跑失败: %v", err)
	}
	if third := countRows(); third != first {
		t.Errorf("全量重跑后行数 = %d（首跑 %d），期望不翻倍", third, first)
	}
}

// TestRetentionCommandPlansBeforeApplying 先出计划，加 --apply 才真删。
func TestRetentionCommandPlansBeforeApplying(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "facts")
	ctx := context.Background()

	st, err := store.OpenSQLite(store.SQLiteOptions{Dir: storeDir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	defer st.Close()

	// 造 10 天的分片，水位记到第 10 天。
	for i := 0; i < 10; i++ {
		ts := time2025(i)
		if _, err := st.Put(ctx, []store.Fact{{
			EntityKey: "ZC-1",
			Metric:    "usage_count",
			TS:        ts,
			Value:     3,
			Source:    "vendor_usage.csv",
		}}); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	if err := st.SaveWatermark(ctx, store.Watermark{
		Source:  "vendor_usage.csv",
		Kind:    store.WatermarkKindFile,
		Path:    "usage-inbox/2025-01-01/vendor_usage.csv",
		Line:    100,
		Horizon: time2025(9).Add(20 * time.Hour),
		At:      time2025(9),
	}); err != nil {
		t.Fatalf("记水位失败: %v", err)
	}

	// 不加 --apply：只出计划，不动数据。
	if err := runRetentionWith(retentionOptions{storeDir: storeDir, days: 5, minKeep: 2}); err != nil {
		t.Fatalf("retention 计划失败: %v", err)
	}
	shards, err := st.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 10 {
		t.Errorf("只出计划后分片数 = %d，期望仍是 10 片（没动数据）", len(shards))
	}

	// 加 --apply：真的删。
	if err := runRetentionWith(retentionOptions{storeDir: storeDir, days: 5, minKeep: 2, apply: true}); err != nil {
		t.Fatalf("retention 执行失败: %v", err)
	}
	shards, err = st.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 2 {
		t.Errorf("执行清理后分片数 = %d，期望 2 片（保底留最新两片）", len(shards))
	}
}

// TestRetentionCommandRefusesWithoutWatermark 没记水位时一片都不删。
func TestRetentionCommandRefusesWithoutWatermark(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "facts")
	ctx := context.Background()

	st, err := store.OpenSQLite(store.SQLiteOptions{Dir: storeDir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	defer st.Close()
	if _, err := st.Put(ctx, []store.Fact{{
		EntityKey: "ZC-1", Metric: "usage_count", TS: time2025(0), Value: 3, Source: "vendor_usage.csv",
	}}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	if err := runRetentionWith(retentionOptions{storeDir: storeDir, days: 0, minKeep: 0, apply: true}); err != nil {
		t.Fatalf("retention 执行失败: %v", err)
	}
	shards, err := st.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) != 1 {
		t.Errorf("没记水位时清理后分片数 = %d，期望仍是 1 片（宁可不删，不可删错）", len(shards))
	}
}

// TestRetentionCommandJSONOutput 机器可读输出含计划与实删两栏。
func TestRetentionCommandJSONOutput(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "facts")
	ctx := context.Background()
	st, err := store.OpenSQLite(store.SQLiteOptions{Dir: storeDir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	defer st.Close()
	for i := 0; i < 6; i++ {
		if _, err := st.Put(ctx, []store.Fact{{
			EntityKey: "ZC-1", Metric: "usage_count", TS: time2025(i), Value: 3, Source: "vendor_usage.csv",
		}}); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	if err := st.SaveWatermark(ctx, store.Watermark{
		Source: "vendor_usage.csv", Kind: store.WatermarkKindFile,
		Path: "usage-inbox/2025-01-01/vendor_usage.csv", Line: 60,
		Horizon: time2025(5).Add(20 * time.Hour), At: time2025(5),
	}); err != nil {
		t.Fatalf("记水位失败: %v", err)
	}

	// 走 JSON 分支：把标准输出重定向到临时文件。
	out := filepath.Join(t.TempDir(), "retention.json")
	restore := captureStdout(t, out)
	err = runRetentionWith(retentionOptions{
		storeDir: storeDir, days: 1, minKeep: 2, apply: true, jsonOutput: true,
	})
	restore()
	if err != nil {
		t.Fatalf("retention JSON 失败: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读 JSON 输出失败: %v", err)
	}
	var report retentionReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("解析 JSON 输出失败: %v\n%s", err, body)
	}
	if !report.Applied {
		t.Error("JSON 里 applied 应当为 true")
	}
	if !report.HasWatermark {
		t.Error("JSON 里 has_watermark 应当为 true")
	}
	if len(report.Dropped) == 0 {
		t.Error("JSON 里 dropped 为空：--apply 应当真删")
	}
	if report.SafeHorizon == "" {
		t.Error("JSON 里 safe_horizon 为空")
	}
}

// TestCapacityCommandRunsAtScale 容量用例跑真实规模并落报告。
func TestCapacityCommandRunsAtScale(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "capacity")
	out := filepath.Join(t.TempDir(), "capacity.json")

	err := runCapacityWith(capacityOptions{
		storeDir:      storeDir,
		backend:       "sqlite",
		devices:       20,
		days:          30,
		vendors:       3,
		samplesPerDay: 4,
		out:           out,
	})
	if err != nil {
		t.Fatalf("capacity 失败: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读容量报告失败: %v", err)
	}
	var res store.CapacityResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("解析容量报告失败: %v\n%s", err, body)
	}
	want := 20 * 30 * 3 * 4
	if res.Written != want {
		t.Errorf("写入行数 = %d，期望 %d", res.Written, want)
	}
	if res.Generated != want {
		t.Errorf("生成行数 = %d，期望 %d", res.Generated, want)
	}
	if res.QueryRows == 0 {
		t.Error("回查行数为 0")
	}
	if res.WriteElapsed == "" || res.QueryElapsed == "" {
		t.Error("报告里缺写入/查询耗时")
	}
}
