package store

// 保留期清理的测试。
//
// 这一条守的是「过期分片什么时候能删」的三条纪律：
//
//  1. 过期不等于可删 —— 还得确认水位已经走过这一片。
//  2. 清理不能堵住写入 —— 常驻服务正在收数据时做清理，采集不能停。
//  3. 保底片数 —— 基线要跟上一期比，全清了就没得算了。
//
// 两套后端（SQLite / 纯标准库文件）都要过：内网装不上驱动时走 file
// 后端，清理语义不能因为换后端就变。

import (
	"context"
	"sync"
	"testing"
	"time"
)

// retentionFixture 造一份带日分片与水位的库。
//
// days 天的日分片，每片两行；水位记到「消费到哪天」。
func retentionFixture(t *testing.T, st Store, days int, watermark time.Time) {
	t.Helper()
	ctx := context.Background()
	start := day("2025-01-01")
	for i := 0; i < days; i++ {
		ts := start.AddDate(0, 0, i)
		rows := []Fact{
			fact("ZC-1", "usage_count", ts.Add(8*time.Hour), 3, "vendor_usage.csv", i*10+1),
			fact("ZC-2", "usage_count", ts.Add(9*time.Hour), 5, "vendor_usage.csv", i*10+2),
		}
		if _, err := st.Put(ctx, rows); err != nil {
			t.Fatalf("写入第 %d 天失败: %v", i, err)
		}
	}
	if !watermark.IsZero() {
		if err := st.SaveWatermark(ctx, Watermark{
			Source:  "vendor_usage.csv",
			Kind:    WatermarkKindFile,
			Path:    "usage-inbox/2025-01-01/vendor_usage.csv",
			Line:    days * 10,
			Horizon: watermark,
			At:      watermark,
		}); err != nil {
			t.Fatalf("记水位失败: %v", err)
		}
	}
}

// TestRetentionRequiresWatermarkBeforeDeleting 没记过水位 → 一片都不删。
//
// 来源还没消费过，说不准它是不是还欠着某一天的数据 —— 删了就再也补
// 不回来。这条是「宁可多留，不可删错」的底线。
func TestRetentionRequiresWatermarkBeforeDeleting(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, time.Time{}) // 不记水位

		plan, err := PlanRetention(ctx, st, RetentionPolicy{
			Days: 1, MinKeep: 2, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		})
		if err != nil {
			t.Fatalf("算清理计划失败: %v", err)
		}
		if plan.HasWatermark {
			t.Error("没记水位时 HasWatermark 应当为 false")
		}
		if plan.EligibleCount() != 0 {
			t.Errorf("没记水位时计划删了 %d 片，期望 0 片", plan.EligibleCount())
		}
		if len(plan.Kept) != 10 {
			t.Errorf("保留片数 = %d，期望 10 片", len(plan.Kept))
		}
		for _, k := range plan.Kept {
			if k.Reason != RetentionReasonNoWatermark {
				t.Errorf("分片 %s 保留原因 = %s，期望 %s", k.Shard.Name, k.Reason, RetentionReasonNoWatermark)
			}
		}
	}
}

// TestRetentionDropsExpiredShardsAfterWatermarkPassed 水位走过 + 过了保留期 → 删。
func TestRetentionDropsExpiredShardsAfterWatermarkPassed(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))

		policy := RetentionPolicy{
			Days: 5, MinKeep: 2, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		}
		plan, err := PlanRetention(ctx, st, policy)
		if err != nil {
			t.Fatalf("算清理计划失败: %v", err)
		}
		if !plan.HasWatermark {
			t.Fatal("记过水位后 HasWatermark 应当为 true")
		}
		// 10 片、保底留 2 片 → 计划删 8 片。
		if plan.EligibleCount() != 8 {
			t.Errorf("计划删 %d 片，期望 8 片", plan.EligibleCount())
		}
		// 保底的两片是最新的。
		if len(plan.Kept) != 2 {
			t.Fatalf("保留片数 = %d，期望 2 片", len(plan.Kept))
		}
		// 保留原因要说得清「谁拦着它」：
		//   第 9 片 —— 水位已经走过，是保底片数拦住的；
		//   第 10 片 —— 水位还没走到这一片（水位线停在第 10 天 20 点，
		//              这一片要跨到第 11 天），是水位拦住的。
		wantReason := map[string]string{
			"facts_20250109": RetentionReasonMinKeep,
			"facts_20250110": RetentionReasonWatermark,
		}
		for _, k := range plan.Kept {
			if want, ok := wantReason[k.Shard.Name]; !ok {
				t.Errorf("保留下来的分片 = %s，期望是最新两片之一", k.Shard.Name)
			} else if k.Reason != want {
				t.Errorf("分片 %s 保留原因 = %s，期望 %s", k.Shard.Name, k.Reason, want)
			}
		}

		_, dropped, err := ApplyRetention(ctx, st, policy)
		if err != nil {
			t.Fatalf("执行清理失败: %v", err)
		}
		if len(dropped) != 8 {
			t.Errorf("实际删了 %d 片，期望 8 片", len(dropped))
		}
		shards, err := st.Shards(ctx)
		if err != nil {
			t.Fatalf("列分片失败: %v", err)
		}
		if len(shards) != 2 {
			t.Errorf("清理后剩 %d 片，期望 2 片", len(shards))
		}
	}
}

// TestRetentionBlocksWhenOneSourceLags 有一个来源落后 → 落后点之后的片一律留。
//
// 水位取各来源里最落后的那个：还有来源没消费到这一天的数据，删了就补
// 不回来。
func TestRetentionBlocksWhenOneSourceLags(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))
		// 第二个来源只消费到第 3 天。
		if err := st.SaveWatermark(ctx, Watermark{
			Source:  "vendor_b.csv",
			Kind:    WatermarkKindFile,
			Path:    "usage-inbox/2025-01-01/vendor_b.csv",
			Line:    30,
			Horizon: day("2025-01-03").Add(20 * time.Hour),
			At:      day("2025-01-03").Add(20 * time.Hour),
		}); err != nil {
			t.Fatalf("记水位失败: %v", err)
		}

		plan, err := PlanRetention(ctx, st, RetentionPolicy{
			Days: 1, MinKeep: 0, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		})
		if err != nil {
			t.Fatalf("算清理计划失败: %v", err)
		}
		if plan.BlockedBy != "vendor_b.csv" {
			t.Errorf("挡住清理的来源 = %s，期望 vendor_b.csv", plan.BlockedBy)
		}
		// 安全水位线 = 两个来源里最落后的那个（第 3 天）。
		want := day("2025-01-03").Add(20 * time.Hour)
		if !plan.SafeHorizon.Equal(want) {
			t.Errorf("安全水位线 = %s，期望 %s", plan.SafeHorizon, want)
		}
		// 只有第 1、2 天两片落在水位线之前。
		if plan.EligibleCount() != 2 {
			t.Errorf("计划删 %d 片，期望 2 片（只有水位线之前的片可删）", plan.EligibleCount())
		}
		for _, k := range plan.Kept {
			if k.Reason != RetentionReasonWatermark {
				t.Errorf("分片 %s 保留原因 = %s，期望 %s", k.Shard.Name, k.Reason, RetentionReasonWatermark)
			}
			if k.Detail == "" {
				t.Errorf("分片 %s 保留原因没有说明", k.Shard.Name)
			}
		}
	}
}

// TestRetentionDaysZeroUsesWatermarkOnly 不按时间卡时，只看水位。
func TestRetentionDaysZeroUsesWatermarkOnly(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))

		plan, err := PlanRetention(ctx, st, RetentionPolicy{
			Days: 0, MinKeep: 1, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		})
		if err != nil {
			t.Fatalf("算清理计划失败: %v", err)
		}
		// 水位走过第 10 天 → 前 9 片可删（片尾在水位线之前的都算走过），
		// 保底留最新 1 片。
		if plan.EligibleCount() != 9 {
			t.Errorf("只按水位卡时计划删 %d 片，期望 9 片", plan.EligibleCount())
		}
	}
}

// TestRetentionApplyIsIdempotent 清理跑两遍，第二遍不再删。
func TestRetentionApplyIsIdempotent(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))
		policy := RetentionPolicy{
			Days: 5, MinKeep: 2, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		}
		if _, dropped, err := ApplyRetention(ctx, st, policy); err != nil {
			t.Fatalf("首次清理失败: %v", err)
		} else if len(dropped) != 8 {
			t.Fatalf("首次删了 %d 片，期望 8 片", len(dropped))
		}
		_, dropped, err := ApplyRetention(ctx, st, policy)
		if err != nil {
			t.Fatalf("二次清理失败: %v", err)
		}
		if len(dropped) != 0 {
			t.Errorf("二次清理又删了 %d 片，期望 0 片", len(dropped))
		}
	}
}

// TestRetentionDoesNotBlockConcurrentWrites 清理期间写入照常成功。
//
// 常驻服务正在收数据时做清理，不能让采集停下来等磁盘。写同一片的请求
// 等一小会儿（不写就白写了，反正要被删掉），写别片的请求完全不受影响。
func TestRetentionDoesNotBlockConcurrentWrites(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))

		var wg sync.WaitGroup
		writeErr := make(chan error, 64)
		// 清理的同时往最新的分片（不会被删的那两片）里写。
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ts := day("2025-01-10").Add(2 * time.Hour).Add(time.Duration(i) * time.Minute)
				_, err := st.Put(ctx, []Fact{
					fact("ZC-CONCURRENT", "usage_count", ts, float64(i+1), "vendor_usage.csv", 900+i),
				})
				if err != nil {
					writeErr <- err
				}
			}(i)
		}
		policy := RetentionPolicy{
			Days: 5, MinKeep: 2, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		}
		if _, _, err := ApplyRetention(ctx, st, policy); err != nil {
			t.Fatalf("清理失败: %v", err)
		}
		wg.Wait()
		close(writeErr)
		for err := range writeErr {
			t.Errorf("清理期间写入失败: %v", err)
		}

		// 清理之后写入的行还在库里 —— 没被顺手删掉。
		rows, err := st.Query(ctx, Query{EntityKey: "ZC-CONCURRENT"})
		if err != nil {
			t.Fatalf("查并发写入的事实失败: %v", err)
		}
		if len(rows) != 16 {
			t.Errorf("并发写入的行数 = %d，期望 16 行", len(rows))
		}
	}
}

// TestRetentionDecisionsExplainEveryShard 每一片都有明确的删/留与原因。
func TestRetentionDecisionsExplainEveryShard(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()
	for _, st := range []Store{sq, fl} {
		retentionFixture(t, st, 10, day("2025-01-10").Add(20*time.Hour))
		plan, err := PlanRetention(ctx, st, RetentionPolicy{
			Days: 5, MinKeep: 2, ShardDays: 1,
			Now: func() time.Time { return day("2025-02-01") },
		})
		if err != nil {
			t.Fatalf("算清理计划失败: %v", err)
		}
		decisions := plan.Decisions()
		if len(decisions) != 10 {
			t.Errorf("决定条数 = %d，期望 10 条（每片一条）", len(decisions))
		}
		deleted := 0
		for _, d := range decisions {
			if d.Reason == "" {
				t.Errorf("分片 %s 没有原因码", d.Shard.Name)
			}
			if d.Detail == "" {
				t.Errorf("分片 %s 没有原因说明", d.Shard.Name)
			}
			if d.Delete {
				deleted++
			}
		}
		if deleted != 8 {
			t.Errorf("决定里要删的片数 = %d，期望 8 片", deleted)
		}
	}
}
