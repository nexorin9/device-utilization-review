package entity

import (
	"testing"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
)

const sampleDir = "../../tests/samples"

func loadLedger(t *testing.T) *Ledger {
	t.Helper()
	l, _, err := LoadLedger(sampleDir+"/asset_ledger.csv", ingest.DefaultCSVOptions())
	if err != nil {
		t.Fatalf("读取台账失败: %v", err)
	}
	return l
}

// TestLedgerLoaded 台账是权威实体源：10 台设备，别名索引建起来。
func TestLedgerLoaded(t *testing.T) {
	l := loadLedger(t)
	if got := len(l.Assets()); got != 10 {
		t.Fatalf("台账设备数 = %d, 期望 10", got)
	}
	a, ok := l.Asset("ZC-2023-0417")
	if !ok {
		t.Fatal("台账里找不到 ZC-2023-0417")
	}
	if a.Name != "数字化X线摄影机" {
		t.Errorf("设备名 = %q", a.Name)
	}
	if a.DeptCode != "1001" {
		t.Errorf("科室代码 = %q, 期望 1001", a.DeptCode)
	}
}

// TestBindExactAssetNo 厂商编号与台账 asset_no 一致时直接命中。
func TestBindExactAssetNo(t *testing.T) {
	b := NewBinder(loadLedger(t))
	got := b.Bind("ZC-2021-0188")
	if got.Status != BindResolved || got.AssetNo != "ZC-2021-0188" {
		t.Fatalf("绑定结果 = %+v", got)
	}
	if got.Source != SourceAssetNoExact {
		t.Errorf("绑定来源 = %q, 期望 %q", got.Source, SourceAssetNoExact)
	}
}

// TestBindByAlias 厂商编号命中台账登记的别名时绑定到唯一设备。
func TestBindByAlias(t *testing.T) {
	b := NewBinder(loadLedger(t))
	got := b.Bind("MD-0032")
	if got.Status != BindResolved || got.AssetNo != "ZC-2022-0308" {
		t.Fatalf("绑定结果 = %+v", got)
	}
	if got.Source != SourceDeviceAlias {
		t.Errorf("绑定来源 = %q, 期望 %q", got.Source, SourceDeviceAlias)
	}
}

// TestBindUnbound 命中 0 条 → 拒收，不并入任何设备。
func TestBindUnbound(t *testing.T) {
	b := NewBinder(loadLedger(t))
	got := b.Bind("VN-7777")
	if got.Status != BindUnbound {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindUnbound)
	}
	if got.AssetNo != "" {
		t.Errorf("拒收行不应带 asset_no，实际 %q", got.AssetNo)
	}
}

// TestBindAmbiguous 命中 ≥2 条 → 歧义队列，确认前不并入任何设备。
func TestBindAmbiguous(t *testing.T) {
	b := NewBinder(loadLedger(t))
	got := b.Bind("VN-9100")
	if got.Status != BindAmbiguous {
		t.Fatalf("绑定状态 = %q, 期望 %q", got.Status, BindAmbiguous)
	}
	if len(got.Candidates) != 2 {
		t.Fatalf("候选数 = %d, 期望 2", len(got.Candidates))
	}
	if got.AssetNo != "" {
		t.Errorf("歧义不应给出 asset_no，实际 %q", got.AssetNo)
	}
}

// TestBuildFacts 事实行构建：歧义与拒收的行都不进事实行。
func TestBuildFacts(t *testing.T) {
	l := loadLedger(t)
	fd, err := filedrop.ReadDir(sampleDir, "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	res := NewBinder(l).BuildFacts(fd.Rows)
	if res.Stats.Unbound != 2 {
		t.Errorf("拒收行 = %d, 期望 2", res.Stats.Unbound)
	}
	if res.Stats.Ambiguous != 4 {
		t.Errorf("歧义行 = %d, 期望 4", res.Stats.Ambiguous)
	}
	if res.Stats.Bound != len(res.Facts) {
		t.Errorf("绑定行 %d 与事实行 %d 不一致", res.Stats.Bound, len(res.Facts))
	}
	if res.Stats.BoundDevices != 8 {
		t.Errorf("绑定设备 = %d, 期望 8", res.Stats.BoundDevices)
	}
	for _, f := range res.Facts {
		if f.EntityKey == "" {
			t.Fatalf("事实行缺权威实体键: %+v", f)
		}
		if f.RowRef.Line <= 0 || f.RowRef.Source == "" {
			t.Fatalf("事实行缺证据锚点: %+v", f)
		}
		if f.Metric != "usage_count" {
			t.Fatalf("事实行指标名 = %q", f.Metric)
		}
	}
	// 歧义行的两个候选设备都不能拿到这些流水
	if len(res.Ambiguous) != 4 {
		t.Fatalf("歧义队列条目 = %d, 期望 4", len(res.Ambiguous))
	}
	for _, amb := range res.Ambiguous {
		if amb.Binding.VendorCode != "VN-9100" {
			t.Errorf("歧义设备编号 = %q", amb.Binding.VendorCode)
		}
	}
}
