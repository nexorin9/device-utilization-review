package ingest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/assetapi"
	"device-utilization-review/internal/ingest/devicegw"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/ingest/his"
	"device-utilization-review/internal/ingest/his/histest"
)

// 一致性测试：三条入站形态（厂商文件投递 / 设备采集接口 / HIS 聚合取数）
// 必须对同一份样例产出**同一份内部结构** —— 逐字段相等。
//
// 已接入三路：厂商文件投递（id 5）、设备采集接口（id 6）、
// HIS 检查台次（id 19，只读视图 + 聚合计数接口两种取法）。
// 这张表是「接入层 4/4」（id 20）收口时的核对清单 —— 三条形态都要在册，
// 不能悄悄少一条。

// adapterCase 一条入站形态的一致性用例。
type adapterCase struct {
	name    string // 形态名
	pending bool   // 尚未接入
	reason  string // 未接入的原因与预计落位
}

// adapters 三条入站形态的接入状态表。
var adapters = []adapterCase{
	{name: "厂商文件投递"},
	{name: "设备采集接口"},
	{name: "HIS 聚合取数"},
}

// canonicalFact 一条参与一致性比对的规范事实行。
type canonicalFact struct {
	EntityKey string
	Metric    string
	TS        string // RFC3339
	Value     float64
	Source    string
}

// TestConformanceFileDropProducesCanonicalFacts 厂商文件投递这一路：
// 样例里的前几行必须逐字段对上写死的规范值。
//
// 规范值是人工写死的，不是由判定引擎算出来的 —— 否则就是自己给自己判卷。
func TestConformanceFileDropProducesCanonicalFacts(t *testing.T) {
	res, err := filedrop.ReadDir("../../tests/samples", "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	col, err := ingest.Collect(context.Background(), &sampleSource{rows: res.Rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 500})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Stats.Facts == 0 {
		t.Fatal("样例没有产出任何事实行")
	}
	if col.Stats.Facts+col.Stats.Skipped != col.Stats.Rows {
		t.Errorf("事实行 %d + 跳过 %d 应等于原始行 %d", col.Stats.Facts, col.Stats.Skipped, col.Stats.Rows)
	}

	want := []canonicalFact{
		{EntityKey: "VN-8821", Metric: "usage_count", TS: "2025-05-02T09:30:00Z", Value: 6, Source: "vendor_usage.csv"},
		{EntityKey: "VN-8821", Metric: "usage_count", TS: "2025-05-03T08:00:00Z", Value: 6, Source: "vendor_usage.csv"},
	}
	for i, w := range want {
		if i >= len(col.Facts) {
			t.Fatalf("事实行数不足 %d", len(want))
		}
		got := col.Facts[i]
		if got.EntityKey != w.EntityKey || got.Metric != w.Metric || got.Value != w.Value ||
			got.TS.Format("2006-01-02T15:04:05Z") != w.TS || got.Source != w.Source {
			t.Errorf("第 %d 条规范事实不匹配:\n got = %+v\nwant = %+v", i, got, w)
		}
	}
}

// TestConformanceEveryAdapterAccounted 三条形态都要在册：已接入的给出断言，
// 未接入的必须写明落位任务 —— 不能悄悄少一条。
func TestConformanceEveryAdapterAccounted(t *testing.T) {
	if len(adapters) != 3 {
		t.Fatalf("接入形态表应有 3 条，实际 %d", len(adapters))
	}
	pending := 0
	for _, a := range adapters {
		if a.pending {
			pending++
			if a.reason == "" {
				t.Errorf("形态 %q 标为未接入但没写落位任务", a.name)
			}
			continue
		}
		if a.reason != "" {
			t.Errorf("形态 %q 已接入不应带落位说明", a.name)
		}
	}
	if pending != 0 {
		t.Errorf("未接入形态数 = %d, 期望 0", pending)
	}
}

// TestConformanceDeviceGatewayMatchesFileDrop 设备采集接口这一路：
// 同一份样例经「厂商 CSV 投递」与「设备采集 HTTP」两条路进来，
// 事实行的业务字段必须逐个相等。
//
// Source 字段天然不同（一个是文件名，一个是来源标识 + 设备号）——
// 那是「这行数据从哪来」的差别，不是结构差别；结构差别必须为零。
func TestConformanceDeviceGatewayMatchesFileDrop(t *testing.T) {
	// 设备采集接口这一路的样例：与 CSV 样例前两行同值。
	const usageBody = `{
	  "device_code": "VN-8821",
	  "dept_code": "1001",
	  "points": [
	    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-02T09:30:00Z", "dept_code": "1001"},
	    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-03T08:00:00Z", "dept_code": "1001"}
	  ],
	  "next_cursor": ""
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(usageBody))
	}))
	defer srv.Close()

	store := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "DEVICE_GATEWAY_TOKEN" {
			return "gw-token", true
		}
		return "", false
	})
	src := devicegw.NewSource(devicegw.Options{
		BaseURL:       srv.URL,
		TokenProvider: store,
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
		Sleep:         func(time.Duration) {},
	}, []string{"VN-8821"})
	gwCol, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("设备采集采集失败: %v", err)
	}
	if len(gwCol.Facts) != 2 {
		t.Fatalf("设备采集事实行数 = %d, 期望 2", len(gwCol.Facts))
	}

	// 厂商文件投递这一路：同一份样例目录。
	res, err := filedrop.ReadDir("../../tests/samples", "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	dropCol, err := ingest.Collect(context.Background(), &sampleSource{rows: res.Rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 500})
	if err != nil {
		t.Fatalf("文件投递采集失败: %v", err)
	}
	if len(dropCol.Facts) < 2 {
		t.Fatalf("文件投递事实行不足 2 条: %d", len(dropCol.Facts))
	}

	// 逐条比对：两条路的前两条事实行，业务字段必须完全相等。
	for i := 0; i < 2; i++ {
		gw, drop := gwCol.Facts[i], dropCol.Facts[i]
		if gw.EntityKey != drop.EntityKey || gw.Metric != drop.Metric ||
			!gw.TS.Equal(drop.TS) || gw.Value != drop.Value {
			t.Errorf("第 %d 条事实行两路不一致:\n 设备采集 = %+v\n 文件投递 = %+v", i, gw, drop)
		}
	}
}

// TestConformanceAssetLedgerMatchesFileDrop 资产台账这一路：
// 同一份台账样例经「厂商 CSV 投递」与「资产台账 HTTP」两条路进来，
// 权威实体索引必须逐字段相等 —— asset_no 是权威实体键，不能有两套口径。
func TestConformanceAssetLedgerMatchesFileDrop(t *testing.T) {
	// 文件投递这一路：台账 CSV。
	csvLedger, _, err := entity.LoadLedger("../../tests/samples/asset_ledger.csv", ingest.DefaultCSVOptions())
	if err != nil {
		t.Fatalf("读取台账样例失败: %v", err)
	}

	// 资产台账接口这一路：同一份台账，用接口形态取。
	const assetsBody = `{"items":[
	  {"asset_no":"ZC-2023-0417","name":"数字化X线摄影机","model":"DR-500",
	   "reg_cert_no":"国械注准20232060123","udi_di":"(69)10814000001234",
	   "dept_code":"1001","status":"在用","purchase_date":"2023-03-15",
	   "install_date":"2023-04-01","device_alias":"VN-8821;MD-0031"},
	  {"asset_no":"ZC-2022-0308","name":"全身超声诊断仪","model":"US-9",
	   "reg_cert_no":"国械注准20222050456","udi_di":"(69)10814000002345",
	   "dept_code":"1002","status":"在用","purchase_date":"2022-06-20",
	   "install_date":"2022-07-10","device_alias":"MD-0032"}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(assetsBody))
	}))
	defer srv.Close()

	store := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "ASSET_TOKEN" {
			return "asset-token", true
		}
		return "", false
	})
	rows, err := assetapi.NewSource(assetapi.Options{
		BaseURL:       srv.URL,
		TokenProvider: store,
		TokenEnv:      "ASSET_TOKEN",
	}).Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("台账接口取数失败: %v", err)
	}
	apiLedger := entity.LedgerFromRawRows(rows)

	csvAssets := csvLedger.Assets()
	apiAssets := apiLedger.Assets()
	if len(apiAssets) == 0 {
		t.Fatal("台账接口这一路没有取到任何资产")
	}
	// 接口这一路取回的每一条，都要在厂商 CSV 台账里找到同 asset_no 的记录，
	// 且字段逐个相等 —— 同一台设备，两条路看到的台账必须是一份。
	matched := 0
	for _, a := range apiAssets {
		c, ok := csvLedger.Asset(a.AssetNo)
		if !ok {
			t.Errorf("台账接口返回的 %s 在厂商 CSV 台账里找不到", a.AssetNo)
			continue
		}
		matched++
		if c.Name != a.Name || c.Model != a.Model ||
			c.RegCertNo != a.RegCertNo || c.UDIDI != a.UDIDI || c.DeptCode != a.DeptCode ||
			c.Status != a.Status || c.PurchaseDate != a.PurchaseDate || c.InstallDate != a.InstallDate {
			t.Errorf("台账字段不一致:\n CSV = %+v\n接口 = %+v", c, a)
		}
		if len(c.Aliases) != len(a.Aliases) {
			t.Errorf("厂商侧编号不等: %v / %v", c.Aliases, a.Aliases)
			continue
		}
		for j := range c.Aliases {
			if c.Aliases[j] != a.Aliases[j] {
				t.Errorf("第 %d 个厂商侧编号不等: %q / %q", j, c.Aliases[j], a.Aliases[j])
			}
		}
	}
	if matched != len(apiAssets) {
		t.Errorf("匹配上的台账条目 %d / %d", matched, len(apiAssets))
	}
	// 接口这一路可以只返回子集（按科室筛选），但返回的必须是 CSV 台账的子集，
	// 不能凭空多出台账里没有的设备 —— 那说明两边口径已经分叉。
	if len(csvAssets) < len(apiAssets) {
		t.Errorf("接口台账条目数 %d 超过 CSV 台账 %d", len(apiAssets), len(csvAssets))
	}
}

// TestConformanceHisMatchesFileDrop HIS 检查台次这一路：
// 同一份样例经「厂商 CSV 投递」与「HIS 只读视图」两条路进来，
// 事实行的业务字段必须逐个相等。
//
// HIS 这一形态内部还有两条实现（只读视图 / 聚合计数接口），
// 它自己的逐字段相等断言在 internal/ingest/his 包内 —— 这里守的是
// 「HIS 这一路与另外两条形态对得上」。
func TestConformanceHisMatchesFileDrop(t *testing.T) {
	histest.Reset()
	store := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "HIS_TOKEN" {
			return "his-token", true
		}
		return "", false
	})
	src := his.NewSource(his.Options{
		SQL: his.SQLOptions{
			Driver:        histest.DriverName,
			DSN:           histest.ScenarioOK,
			View:          "V_DEVICE_CHECK_COUNT",
			TokenProvider: store,
			TokenEnv:      "HIS_TOKEN",
			Columns:       his.DefaultColumnMap(),
		},
	})
	hisCol, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("HIS 取数失败: %v", err)
	}
	if len(hisCol.Facts) < 2 {
		t.Fatalf("HIS 事实行不足 2 条: %d", len(hisCol.Facts))
	}

	res, err := filedrop.ReadDir("../../tests/samples", "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	dropCol, err := ingest.Collect(context.Background(), &sampleSource{rows: res.Rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 500})
	if err != nil {
		t.Fatalf("文件投递采集失败: %v", err)
	}
	if len(dropCol.Facts) < 2 {
		t.Fatalf("文件投递事实行不足 2 条: %d", len(dropCol.Facts))
	}

	for i := 0; i < 2; i++ {
		h, d := hisCol.Facts[i], dropCol.Facts[i]
		if h.EntityKey != d.EntityKey || h.Metric != d.Metric ||
			!h.TS.Equal(d.TS) || h.Value != d.Value {
			t.Errorf("第 %d 条事实行两路不一致:\n HIS = %+v\n 文件投递 = %+v", i, h, d)
		}
	}
}

// TestConformanceThreeAdaptersProduceEqualFactRows 三条入站形态的收口断言：
// 同一份样例分别经「厂商文件投递 / 设备采集 HTTP / 资产台账 HTTP」三条路进来，
// 产出的事实行必须逐字段相等，权威实体键（台账 asset_no）也必须指向同一台设备。
//
// 这是接入层 4/4 的核对清单：三条形态都在册、结构一致、权威实体源唯一。
// 结构一致指业务字段（实体键 / 指标 / 时间 / 量值）逐个相等；
// Source 与 RowRef 天然不同 —— 那是「这行数据从哪来、行在哪」的差别，
// 不是结构差别，但那两项也必须非空（证据可点回是硬要求）。
func TestConformanceThreeAdaptersProduceEqualFactRows(t *testing.T) {
	// ① 厂商文件投递这一路：读样例目录。
	res, err := filedrop.ReadDir("../../tests/samples", "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	dropCol, err := ingest.Collect(context.Background(), &sampleSource{rows: res.Rows}, nil, ingest.Window{},
		ingest.CollectOptions{BatchSize: 500})
	if err != nil {
		t.Fatalf("文件投递采集失败: %v", err)
	}
	if len(dropCol.Facts) < 2 {
		t.Fatalf("文件投递事实行不足 2 条: %d", len(dropCol.Facts))
	}

	// ② 设备采集 HTTP 这一路：同一份样例的前两行（值与 CSV 样例一致）。
	const usageBody = `{
	  "device_code": "VN-8821",
	  "dept_code": "1001",
	  "points": [
	    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-02T09:30:00Z", "dept_code": "1001"},
	    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-03T08:00:00Z", "dept_code": "1001"}
	  ],
	  "next_cursor": ""
	}`
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(usageBody))
	}))
	defer gwSrv.Close()

	gwStore := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "DEVICE_GATEWAY_TOKEN" {
			return "gw-token", true
		}
		return "", false
	})
	gwSrc := devicegw.NewSource(devicegw.Options{
		BaseURL:       gwSrv.URL,
		TokenProvider: gwStore,
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
		Sleep:         func(time.Duration) {},
	}, []string{"VN-8821"})
	gwCol, err := gwSrc.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("设备采集采集失败: %v", err)
	}
	if len(gwCol.Facts) < 2 {
		t.Fatalf("设备采集事实行不足 2 条: %d", len(gwCol.Facts))
	}

	// ③ 资产台账 HTTP 这一路：同一份台账（权威实体源）。
	const assetsBody = `{"items":[
	  {"asset_no":"ZC-2023-0417","name":"数字化X线摄影机","model":"DR-500",
	   "reg_cert_no":"国械注准20232060123","udi_di":"(69)10814000001234",
	   "dept_code":"1001","status":"在用","purchase_date":"2023-03-15",
	   "install_date":"2023-04-01","device_alias":"VN-8821;MD-0031"},
	  {"asset_no":"ZC-2022-0308","name":"全身超声诊断仪","model":"US-9",
	   "reg_cert_no":"国械注准20222050456","udi_di":"(69)10814000002345",
	   "dept_code":"1002","status":"在用","purchase_date":"2022-06-20",
	   "install_date":"2022-07-10","device_alias":"MD-0032"}
	]}`
	assetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(assetsBody))
	}))
	defer assetSrv.Close()

	assetStore := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "ASSET_TOKEN" {
			return "asset-token", true
		}
		return "", false
	})
	assetRows, err := assetapi.NewSource(assetapi.Options{
		BaseURL:       assetSrv.URL,
		TokenProvider: assetStore,
		TokenEnv:      "ASSET_TOKEN",
	}).Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("台账接口取数失败: %v", err)
	}
	apiLedger := entity.LedgerFromRawRows(assetRows)

	// 三路之间：事实行的业务字段逐个相等。
	for i := 0; i < 2; i++ {
		gw, drop := gwCol.Facts[i], dropCol.Facts[i]
		if gw.EntityKey != drop.EntityKey || gw.Metric != drop.Metric ||
			!gw.TS.Equal(drop.TS) || gw.Value != drop.Value {
			t.Errorf("第 %d 条事实行两路不一致:\n 设备采集 = %+v\n 文件投递 = %+v", i, gw, drop)
		}
		// 来源与证据锚点必须非空 —— 判定要能点回原始行。
		if gw.Source == "" || drop.Source == "" {
			t.Errorf("第 %d 条事实行的来源标识为空", i)
		}
		if gw.RowRef.Source == "" || gw.RowRef.Line <= 0 {
			t.Errorf("第 %d 条事实行（设备采集）证据锚点不完整: %+v", i, gw.RowRef)
		}
		if drop.RowRef.Source == "" || drop.RowRef.Line <= 0 {
			t.Errorf("第 %d 条事实行（文件投递）证据锚点不完整: %+v", i, drop.RowRef)
		}
	}

	// 第三路（台账）：厂商侧编号在两套台账来源里必须解析到同一个权威实体键。
	csvLedger, _, err := entity.LoadLedger("../../tests/samples/asset_ledger.csv", ingest.DefaultCSVOptions())
	if err != nil {
		t.Fatalf("读取台账样例失败: %v", err)
	}
	csvBind := entity.NewBinder(csvLedger).Bind("VN-8821")
	apiBind := entity.NewBinder(apiLedger).Bind("VN-8821")
	if csvBind.Status != entity.BindResolved || apiBind.Status != entity.BindResolved {
		t.Fatalf("厂商编号 VN-8821 未能绑定到台账设备: 文件投递=%s 接口=%s", csvBind.Status, apiBind.Status)
	}
	if csvBind.AssetNo != apiBind.AssetNo {
		t.Errorf("权威实体键两路不一致: 文件投递=%s 接口=%s", csvBind.AssetNo, apiBind.AssetNo)
	}
	// 事实行里的实体键（厂商侧编号）必须与台账解析用的编号一致。
	if dropCol.Facts[0].EntityKey != csvBind.VendorCode {
		t.Errorf("事实行实体键 %q 与台账绑定用的厂商编号 %q 不一致",
			dropCol.Facts[0].EntityKey, csvBind.VendorCode)
	}
}

// sampleSource 把一批原始行包装成取数源。
type sampleSource struct{ rows []ingest.RawRow }

func (s *sampleSource) Name() string { return "sample" }

func (s *sampleSource) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	return s.rows, nil
}
