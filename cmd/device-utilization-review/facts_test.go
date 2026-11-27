package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"device-utilization-review/internal/store"
)

// facts 子命令的贯通测试。
//
// 这一条守的是「存储层接在真实取数后面」：厂商投递目录里的真实形态流水
// 落进真实库文件，库里有行、水位有记录、同一批再跑一次不会翻倍。

// TestFactsCommandStoresRealInboxFacts 真实投递目录 → 事实库 → 水位。
func TestFactsCommandStoresRealInboxFacts(t *testing.T) {
	dir := writeExclusionSamples(t)
	storeDir := filepath.Join(t.TempDir(), "facts")

	opts := factsOptions{samples: dir, storeDir: storeDir, windowDays: 30}
	if err := runFactsWith(opts); err != nil {
		t.Fatalf("facts 子命令失败: %v", err)
	}

	st, err := store.OpenSQLite(store.SQLiteOptions{Dir: storeDir, ShardDays: 1})
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	shards, err := st.Shards(ctx)
	if err != nil {
		t.Fatalf("列分片失败: %v", err)
	}
	if len(shards) == 0 {
		t.Fatal("库里没有日分片：厂商流水没落进事实库")
	}
	total := 0
	for _, sh := range shards {
		total += sh.Rows
	}
	if total == 0 {
		t.Fatal("库里没有事实行")
	}

	// 水位：每个投递文件一条，记到读到第几行。
	wms, err := st.Watermarks(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if len(wms) == 0 {
		t.Fatal("没有水位记录：重启后无从续跑")
	}
	for _, w := range wms {
		if w.Kind != store.WatermarkKindFile {
			t.Errorf("水位类型 = %s，期望 file", w.Kind)
		}
		if w.Path == "" {
			t.Errorf("水位 %s 缺路径", w.Source)
		}
		if w.Line <= 0 {
			t.Errorf("水位 %s 行号 = %d，期望 > 0", w.Source, w.Line)
		}
	}

	// 单设备回查：样例里的 ZC-OK 在库里有事实，且能点回证据行。
	if err := runFactsWith(factsOptions{samples: dir, storeDir: storeDir, device: "ZC-OK", windowDays: 90}); err != nil {
		t.Fatalf("按设备回查失败: %v", err)
	}
	rows, err := st.Query(ctx, store.Query{EntityKey: "ZC-OK"})
	if err != nil {
		t.Fatalf("查设备事实失败: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("库里查不到 ZC-OK 的事实")
	}
	for _, r := range rows {
		if r.RowRef.Source == "" || r.RowRef.Line <= 0 {
			t.Errorf("事实行缺证据锚点: %+v", r)
			break
		}
	}
}

// TestFactsCommandIsIdempotentAcrossRuns 同一批流水跑两遍，库里不翻倍。
func TestFactsCommandIsIdempotentAcrossRuns(t *testing.T) {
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

	if err := runFactsWith(factsOptions{samples: dir, storeDir: storeDir}); err != nil {
		t.Fatalf("二次 facts 失败: %v", err)
	}
	second := countRows()
	if second != first {
		t.Errorf("跑两遍后行数 = %d（首跑 %d），期望不翻倍", second, first)
	}
}

// TestFactsCommandRejectsMissingSamples 投递目录读不出来时报错，不静默空跑。
func TestFactsCommandRejectsMissingSamples(t *testing.T) {
	empty := t.TempDir()
	err := runFactsWith(factsOptions{samples: empty, storeDir: filepath.Join(t.TempDir(), "facts")})
	if err == nil {
		t.Fatal("投递目录里没有厂商流水时应当报错")
	}
	if _, statErr := os.Stat(empty); statErr != nil {
		t.Fatalf("样例目录不该被改动: %v", statErr)
	}
}
