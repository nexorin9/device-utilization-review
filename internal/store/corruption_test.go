package store

// 坏分片的测试。
//
// 这一条守的是「单个分片损坏时，其余分片照常可读，坏分片被标记并计入
// 报警计数」。
//
// 为什么不能默默少算：库里某个日分片读不出来时，如果悄悄少算几台设备，
// 那几台会被当成「没使用过」—— 直接产出一条错误的闲置结论。正确做法是
// 跳过这一片、把其余数据照常返回、同时把「这一期不完整」这个事实报出去，
// 让判定层把结论标成「数据不全，不出闲置结论」（R7）。
//
// 两套后端的坏法不一样（SQLite 是表结构缺列，文件后端是分片里混进
// 一行坏 JSON），但对外口径必须一致。

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// TestCorruptShardOthersStillReadable 单片损坏，其余照常读；坏片进报警。
func TestCorruptShardOthersStillReadable(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()

	for _, st := range []Store{sq, fl} {
		rows := []Fact{
			fact("ZC-OK-1", "usage_count", day("2025-11-18").Add(9*time.Hour), 12, "vendor_a", 11),
			fact("ZC-OK-2", "usage_count", day("2025-11-20").Add(10*time.Hour), 3, "vendor_b", 13),
		}
		if _, err := st.Put(ctx, rows); err != nil {
			t.Fatalf("写入失败: %v", err)
		}

		// 弄坏 11-19 那片（当前不存在 —— 先造一片出来再弄坏）。
		if _, err := st.Put(ctx, []Fact{
			fact("ZC-BAD", "usage_count", day("2025-11-19").Add(8*time.Hour), 7, "vendor_a", 12),
		}); err != nil {
			t.Fatalf("写入待损坏分片失败: %v", err)
		}
		corruptShard(t, st, "facts_20251119")

		got, err := st.Query(ctx, Query{})
		if err == nil {
			t.Fatal("坏分片不该静默通过，期望报错")
		}
		var se *errcode.Error
		if !asStoreError(err, &se) || se.Code != errcode.CodeStoreShardCorrupt {
			t.Fatalf("错误 = %v，期望 STORE_SHARD_CORRUPT", err)
		}
		if len(got) != 2 {
			t.Errorf("好分片返回 %d 行，期望 2 行（坏片之外的两片照常）", len(got))
		}
		for _, r := range got {
			if r.EntityKey == "ZC-BAD" {
				t.Error("坏分片里的行被当成有效事实返回了")
			}
		}

		// 坏分片被标记。
		cr, ok := st.(CorruptReporter)
		if !ok {
			t.Fatalf("%s 后端没有实现 CorruptReporter", BackendName(st))
		}
		corrupt, err := cr.CorruptShards(ctx)
		if err != nil {
			t.Fatalf("读坏分片清单失败: %v", err)
		}
		if len(corrupt) != 1 || corrupt[0].Name != "facts_20251119" {
			t.Fatalf("坏分片清单 = %v，期望 facts_20251119 一条", corrupt)
		}

		// 报警计数：坏片进了报警流水，且同一片只算一次。
		alarms := AlarmsOf(st)
		if len(alarms) == 0 {
			t.Fatal("坏分片没有进报警流水")
		}
		found := false
		for _, a := range alarms {
			if a.Shard == "facts_20251119" {
				found = true
			}
		}
		if !found {
			t.Errorf("报警流水里没有 facts_20251119: %+v", alarms)
		}
		counts := CountAlarms(alarms)
		if counts.Shards != 1 {
			t.Errorf("报警分片数 = %d，期望 1", counts.Shards)
		}
		if counts.Total != len(alarms) {
			t.Errorf("报警条数 = %d，期望 %d", counts.Total, len(alarms))
		}

		// 再查一次：同一片还是只算一次（重复查询不该把报警刷上去）。
		if _, err := st.Query(ctx, Query{}); err == nil {
			t.Fatal("坏分片不该静默通过，期望报错")
		}
		after := CountAlarms(AlarmsOf(st))
		if after.Shards != counts.Shards {
			t.Errorf("重复查询后报警分片数 = %d，期望仍是 %d", after.Shards, counts.Shards)
		}
	}
}

// corruptShard 把一个分片弄坏（按后端各自的坏法）。
func corruptShard(t *testing.T, st Store, name string) {
	t.Helper()
	switch v := st.(type) {
	case *SQLiteStore:
		// 造一张结构不对的表（缺列）顶替原分片。
		if _, err := v.db.ExecContext(context.Background(),
			`DROP TABLE IF EXISTS `+name); err != nil {
			t.Fatalf("删掉原分片失败: %v", err)
		}
		if _, err := v.db.ExecContext(context.Background(),
			`CREATE TABLE `+name+` (wrong_col TEXT)`); err != nil {
			t.Fatalf("造坏分片失败: %v", err)
		}
	case *FileStore:
		// 往分片文件里塞一行坏 JSON（模拟磁盘损坏 / 半截写入）。
		path := filepath.Join(v.Path(), name+".jsonl")
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("打开分片文件失败: %v", err)
		}
		defer f.Close()
		if _, err := f.WriteString("{这不是一行合法 JSON\n"); err != nil {
			t.Fatalf("写坏行失败: %v", err)
		}
	default:
		t.Fatalf("不认识的后端类型 %T", st)
	}
}
