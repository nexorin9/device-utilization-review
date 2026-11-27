package store

// 容量用例的测试。
//
// 这一条回答的是「跑不跑得动」，不回答「判得准不准」（后者由金标准
// 夹具回答）。规模按现场口径给：200 台设备 × 90 天 × 3 家厂商字段名
// 变体，每天每台每厂商 4 个采样点 —— 二十一万行上下。
//
// 断言只有两类：写进去的行数与查回来的行数必须对得上（数据没丢），
// 以及同一个种子两次生成必须逐行一致（数字可复现、可进评审材料）。

import (
	"context"
	"testing"
	"time"
)

// TestCapacityWriteAndQueryAtScale 真实规模写入 + 按设备与窗口回查。
//
// SQLite 后端跑全量（200 × 90 × 3 × 4 = 二十一万行）；文件后端跑缩小
// 规模 —— 它的窗口查询是逐分片读索引再读数据，比 SQLite 慢一个量级，
// 全量跑一次要二十几秒，测试里不值当。两套后端的口径一致由
// internal/store/conformance_test.go 守着。
func TestCapacityWriteAndQueryAtScale(t *testing.T) {
	sq, fl := openBoth(t)
	ctx := context.Background()

	cases := []struct {
		name    string
		st      Store
		opts    CapacityOptions
		wantGen int
	}{
		{
			name: "sqlite 全量",
			st:   sq,
			opts: CapacityOptions{
				Devices:       CapacityDevices,
				Days:          CapacityDays,
				Vendors:       CapacityVendors,
				SamplesPerDay: CapacitySamplesPerDay,
			},
			wantGen: CapacityDevices * CapacityDays * CapacityVendors * CapacitySamplesPerDay,
		},
		{
			name: "file 缩小规模",
			st:   fl,
			opts: CapacityOptions{
				Devices:       40,
				Days:          30,
				Vendors:       CapacityVendors,
				SamplesPerDay: CapacitySamplesPerDay,
			},
			wantGen: 40 * 30 * CapacityVendors * CapacitySamplesPerDay,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := RunCapacity(ctx, c.st, c.opts)
			if err != nil {
				t.Fatalf("跑容量用例失败: %v", err)
			}

			// 行数：生成的、写入的、查回来的三笔账要对得上。
			if res.Generated != c.wantGen {
				t.Errorf("生成行数 = %d，期望 %d", res.Generated, c.wantGen)
			}
			if res.Written != c.wantGen {
				t.Errorf("写入行数 = %d，期望 %d", res.Written, c.wantGen)
			}
			if res.Shards != c.opts.Days {
				t.Errorf("日分片数 = %d，期望 %d", res.Shards, c.opts.Days)
			}

			// 回查：每台设备 30 天窗口 × 每天 3 家厂商 × 每天 4 个采样点。
			wantPerDevice := CapacityVendors * CapacitySamplesPerDay * 30
			wantTotal := c.opts.Devices * wantPerDevice
			if res.QueryRows != wantTotal {
				t.Errorf("回查行数 = %d，期望 %d", res.QueryRows, wantTotal)
			}
			if res.QueryWindows != c.opts.Devices {
				t.Errorf("回查窗口数 = %d，期望 %d", res.QueryWindows, c.opts.Devices)
			}

			t.Logf("容量用例（%s 后端）：写入 %d 行 / %d 个日分片，耗时 %s（%.0f 行/秒）；"+
				"回查 %d 个窗口取回 %d 行，耗时 %s（%.0f 行/秒）",
				BackendName(c.st), res.Written, res.Shards, res.WriteElapsed, res.WriteRowsPerSec,
				res.QueryWindows, res.QueryRows, res.QueryElapsed, res.QueryRowsPerSec)
		})
	}
}

// TestCapacityDatasetIsDeterministic 同一个种子两次生成逐行一致。
//
// 容量数字要能进评审材料，就必须可复现 —— 换台机器跑一遍得出另一个数，
// 评审时没人认。
func TestCapacityDatasetIsDeterministic(t *testing.T) {
	opts := CapacityOptions{Devices: 5, Days: 3, Vendors: 3, SamplesPerDay: 2, Seed: 42}
	a := GenerateCapacityFacts(opts)
	b := GenerateCapacityFacts(opts)
	if len(a) != len(b) {
		t.Fatalf("两次生成行数不等：%d / %d", len(a), len(b))
	}
	for i := range a {
		if a[i].EntityKey != b[i].EntityKey || a[i].TS != b[i].TS ||
			a[i].Value != b[i].Value || a[i].Source != b[i].Source || a[i].Metric != b[i].Metric {
			t.Fatalf("第 %d 行两次生成不一致: %+v / %+v", i, a[i], b[i])
		}
	}
	// 换种子 → 数据不同（否则「固定种子」等于「没随机」）。
	c := GenerateCapacityFacts(CapacityOptions{
		Devices: 5, Days: 3, Vendors: 3, SamplesPerDay: 2, Seed: 43,
	})
	same := true
	for i := range a {
		if a[i].Value != c[i].Value {
			same = false
			break
		}
	}
	if same {
		t.Error("换种子后数据仍然相同：量值没真的随机")
	}
}

// TestCapacityCoversThreeVendorSources 三家厂商的来源都在，量值互不混算。
func TestCapacityCoversThreeVendorSources(t *testing.T) {
	facts := GenerateCapacityFacts(CapacityOptions{
		Devices: 2, Days: 2, Vendors: 3, SamplesPerDay: 2,
	})
	sources := map[string]int{}
	for _, f := range facts {
		sources[f.Source]++
	}
	if len(sources) != 3 {
		t.Errorf("来源数 = %d，期望 3 家厂商", len(sources))
	}
	for _, want := range []string{"vendor_a", "vendor_b", "vendor_c"} {
		if sources[want] == 0 {
			t.Errorf("来源 %s 没有行", want)
		}
	}
	// 每台设备每个采样点都该有三条（一家厂商一条）。
	if len(facts) != 2*2*3*2 {
		t.Errorf("生成行数 = %d，期望 %d", len(facts), 2*2*3*2)
	}
}

// TestCapacityQueryIsWindowed 按窗口取数不会把窗口外的行带出来。
func TestCapacityQueryIsWindowed(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	opts := CapacityOptions{Devices: 3, Days: 10, Vendors: 3, SamplesPerDay: 2}
	if _, err := RunCapacity(ctx, st, opts); err != nil {
		t.Fatalf("跑容量用例失败: %v", err)
	}
	from := opts.normalized().Start.AddDate(0, 0, 5)
	to := opts.normalized().Start.AddDate(0, 0, 7)
	rows, err := st.Query(ctx, Query{
		EntityKey: CapacityDeviceKey(0),
		From:      from,
		To:        to.AddDate(0, 0, 1).Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("按窗口取数失败: %v", err)
	}
	// 3 天 × 3 家厂商 × 每天 2 个采样点。
	if len(rows) != 18 {
		t.Errorf("窗口内行数 = %d，期望 18 行", len(rows))
	}
	for _, r := range rows {
		if r.TS.Before(from) {
			t.Errorf("窗口外的事实被带出来了: %s", r.TS)
		}
	}
}
