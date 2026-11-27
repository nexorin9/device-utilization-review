package entity

import (
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
)

// 绑定率 —— 本产品的一等指标。
//
// 它回答的不是「服务跑得好不好」，而是「这套判定覆盖了多少设备」。
// 绑定成功率低，意味着闲置结论的覆盖面窄 —— 判定清单看着很干净，其实
// 只覆盖了全院设备的一小半。设备科据此判断这套口径能不能用，也据此决定
// 下一步是补映射还是停用某家厂商的数据。
//
// 两个分母，分开标注，绝不混用：
//
//	设备口径分母 = 台账里仍可被绑定的在册设备数（已注销的不算进来）；
//	行口径分母   = 这一批参与绑定的流水行数。
//
// 「绑定成功率」用设备口径，「歧义率 / 拒收率 / 待绑定率」用行口径。
// 界面上四个数要连分母一起显示 —— 只给一个 92%，读者猜不出说的是 92% 的
// 设备还是 92% 的行。

// 两个分母的说明文案（界面上与数字一起显示）。
const (
	// DenominatorDeviceLabel 设备口径分母的说明。
	DenominatorDeviceLabel = "台账在册且未注销设备数"
	// DenominatorRowLabel 行口径分母的说明。
	DenominatorRowLabel = "参与绑定的流水行数"
)

// BindingClass 一行流水的绑定归属（互斥，每行只属于一类）。
type BindingClass string

const (
	// ClassBound 成功：绑定到唯一一台台账设备。
	ClassBound BindingClass = "bound"
	// ClassAmbiguous 歧义：命中 ≥2 条候选，等人裁决。
	ClassAmbiguous BindingClass = "ambiguous"
	// ClassRejected 拒收：命中 0 条候选，未并入任何设备。
	ClassRejected BindingClass = "rejected"
	// ClassInvalid 无效：命中的设备已注销，映射失效。
	ClassInvalid BindingClass = "invalid"
)

// RowOutcome 一行流水的绑定结局。
//
// 绑定率的时间窗聚合按事实时间算 —— 厂商补传三个月前的流水时，那批数据
// 要落在它发生的那一段，不是落在今天。
type RowOutcome struct {
	// Class 绑定归属。
	Class BindingClass
	// Source 来源标识（厂商文件名或接口标识）。
	Source string
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// AssetNo 权威实体键（仅成功类有值）。
	AssetNo string
	// BindSource 绑定来源（仅成功类有值）：asset_no_exact / device_alias /
	// explicit_mapping / manual_confirm。
	BindSource string
	// TS 流水事实时间。
	TS time.Time
	// RowRef 证据锚点，可点回原始行。
	RowRef ingest.RowRef
}

// ClassCount 一个归属的计数。三个口径分开写，不混用：
//
//	Rows    事实行数（行口径：这批数据里有多少行是这个结局）；
//	Codes   厂商设备编号数（设备键口径：有多少个编号是这个结局）；
//	Devices 本院设备数（只有成功类有值：绑定到了几台台账设备）。
type ClassCount struct {
	Rows    int `json:"rows"`
	Codes   int `json:"codes"`
	Devices int `json:"devices"`
}

// BindingCounts 四类计数（外加无效类）。
//
// 「成功 / 待绑定 / 歧义 / 拒收」这四类里，待绑定与拒收指向**同一批行**：
// 拒收是数据质量视角（按来源 + 编号分组，定位是哪家厂商的编码最乱），
// 待绑定是工作队列视角（按编号聚合并带上候选与证据行，人逐条确认）。
// 两个视角的行数与编号数必然相等 —— 这是不变量，不是两笔重复计数。
type BindingCounts struct {
	// Bound 成功。
	Bound ClassCount `json:"bound"`
	// Pending 待绑定（拒收行的待确认队列视角）。
	Pending ClassCount `json:"pending"`
	// Ambiguous 歧义。
	Ambiguous ClassCount `json:"ambiguous"`
	// Rejected 拒收。
	Rejected ClassCount `json:"rejected"`
	// Invalid 无效（命中的设备已注销）。不计入四类口径，单列。
	Invalid ClassCount `json:"invalid"`
}

// BindingRate 绑定率结果：两个分母，分开标注。
type BindingRate struct {
	Counts BindingCounts `json:"counts"`
	// DeviceDenominator 设备口径分母：台账里仍可被绑定的在册设备数。
	DeviceDenominator int `json:"device_denominator"`
	// RowDenominator 行口径分母：参与绑定的行数。
	//
	// 解析不出来的脏行（时间解析不了、数量不是数字）不计入 —— 它们不是
	// 绑定问题，混进来会把「绑不上」的比例算低。
	RowDenominator int `json:"row_denominator"`
	// BindRate 绑定成功率（设备口径）= 已绑定设备数 / DeviceDenominator。
	BindRate float64 `json:"bind_rate"`
	// AmbiguousRate 歧义率（行口径）= 歧义行数 / RowDenominator。
	AmbiguousRate float64 `json:"ambiguous_rate"`
	// RejectRate 拒收率（行口径）= 拒收行数 / RowDenominator。
	RejectRate float64 `json:"reject_rate"`
	// PendingRate 待绑定率（行口径）= 待绑定行数 / RowDenominator。
	PendingRate float64 `json:"pending_rate"`
}

// SourceBindingRate 某个来源的绑定率拆分。
//
// 用来定位「是哪家厂商的编码最乱」—— 同一台设备可能被多个来源命中，所以
// 各来源的设备数**不可相加**当成全院覆盖数；设备口径的分母只在总体上给。
type SourceBindingRate struct {
	// Source 来源标识。
	Source string `json:"source"`
	// Counts 该来源的四类计数。
	Counts BindingCounts `json:"counts"`
	// RowDenominator 行口径分母：该来源参与绑定的行数。
	RowDenominator int `json:"row_denominator"`
	// AmbiguousRate 歧义率（行口径）。
	AmbiguousRate float64 `json:"ambiguous_rate"`
	// RejectRate 拒收率（行口径）。
	RejectRate float64 `json:"reject_rate"`
	// PendingRate 待绑定率（行口径）。
	PendingRate float64 `json:"pending_rate"`
	// BoundDevices 该来源绑定到的台账设备数。
	BoundDevices int `json:"bound_devices"`
}

// DeviceBindingCount 按权威实体键（台账资产编号）的绑定计数。
type DeviceBindingCount struct {
	// AssetNo 台账资产编号。
	AssetNo string `json:"asset_no"`
	// VendorCodes 命中它的厂商侧设备编号（可能多个：厂商换号 / 一机多号）。
	VendorCodes []string `json:"vendor_codes"`
	// Sources 绑定来源（asset_no_exact / device_alias / explicit_mapping / manual_confirm）。
	Sources []string `json:"sources"`
	// Rows 绑定到它的流水行数。0 = 这台设备一条流水都没绑上（覆盖缺口）。
	Rows int `json:"rows"`
	// FirstTS / LastTS 绑上它的流水时间范围。
	FirstTS time.Time `json:"first_ts"`
	LastTS  time.Time `json:"last_ts"`
	// Retired 这台设备已注销（报废 / 退网）—— 不计入绑定率分母。
	Retired bool `json:"retired"`
}

// BindingRateReport 绑定率报告：总体口径 + 按来源拆分 + 按设备键拆分。
type BindingRateReport struct {
	// Overall 总体口径。
	Overall BindingRate `json:"overall"`
	// BySource 按来源拆分。
	BySource []SourceBindingRate `json:"by_source"`
	// ByDeviceKey 按台账资产编号拆分（含一条流水都没绑上的设备）。
	ByDeviceKey []DeviceBindingCount `json:"by_device_key"`
	// LedgerDevices 台账在册设备总数。
	LedgerDevices int `json:"ledger_devices"`
	// RetiredDevices 其中已注销（报废 / 退网）的台数。
	RetiredDevices int `json:"retired_devices"`

	// ledger 保留下来给窗口口径重算用（窗口聚合要重新数一遍分母）。
	ledger *Ledger
	// outcomes 本批绑定结局（未导出），窗口聚合从这里过滤。
	outcomes []RowOutcome
}

// BuildBindingRateReport 从一批绑定结局算绑定率报告。
func BuildBindingRateReport(l *Ledger, outcomes []RowOutcome) BindingRateReport {
	rep := BindingRateReport{
		ledger:   l,
		outcomes: outcomes,
	}
	if l != nil {
		rep.LedgerDevices = len(l.Assets())
		for _, a := range l.Assets() {
			if retiredAsset(a) {
				rep.RetiredDevices++
			}
		}
	}
	rep.Overall = computeRate(l, outcomes)
	rep.BySource = computeBySource(outcomes)
	rep.ByDeviceKey = computeByDeviceKey(l, outcomes)
	return rep
}

// Window 时间窗口径的绑定率：只统计事实时间落在 [from, to] 区间内的行。
//
// 区间两端都含。设备口径分母不随窗口变化 —— 台账在册设备数是存量，窗口
// 变的是这批数据覆盖了其中多少台。
func (r BindingRateReport) Window(from, to time.Time) BindingRate {
	return computeRate(r.ledger, outcomesInWindow(r.outcomes, from, to))
}

// UncoveredDevices 返回一条流水都没绑上的在册设备（覆盖缺口）。
//
// 这是设备科最想看的一段：哪些设备这批数据完全没覆盖到 —— 它们既没被判
// 闲置，也没被判未闲置，就是压根没进判定。
func (r BindingRateReport) UncoveredDevices() []DeviceBindingCount {
	out := make([]DeviceBindingCount, 0)
	for _, d := range r.ByDeviceKey {
		if d.Rows == 0 && !d.Retired {
			out = append(out, d)
		}
	}
	return out
}

// computeRate 算一个口径的绑定率。
func computeRate(l *Ledger, outcomes []RowOutcome) BindingRate {
	rate := BindingRate{RowDenominator: len(outcomes)}
	rate.Counts = countOutcomes(outcomes)

	// 设备口径分母：台账里仍可被绑定的在册设备数。已注销的设备不再产生
	// 使用流水，把它们算进分母等于拿一个永远达不到的数当基准。
	deviceDenominator := 0
	if l != nil {
		for _, a := range l.Assets() {
			if !retiredAsset(a) {
				deviceDenominator++
			}
		}
	}
	rate.DeviceDenominator = deviceDenominator

	rate.BindRate = ratio(float64(rate.Counts.Bound.Devices), float64(deviceDenominator))
	rate.AmbiguousRate = ratio(float64(rate.Counts.Ambiguous.Rows), float64(rate.RowDenominator))
	rate.RejectRate = ratio(float64(rate.Counts.Rejected.Rows), float64(rate.RowDenominator))
	rate.PendingRate = ratio(float64(rate.Counts.Pending.Rows), float64(rate.RowDenominator))
	return rate
}

// countOutcomes 数四类归属。
func countOutcomes(outcomes []RowOutcome) BindingCounts {
	var c BindingCounts
	boundCodes := map[string]bool{}
	boundAssets := map[string]bool{}
	ambCodes := map[string]bool{}
	rejCodes := map[string]bool{}
	invCodes := map[string]bool{}

	for _, o := range outcomes {
		switch o.Class {
		case ClassBound:
			c.Bound.Rows++
			boundCodes[o.VendorCode] = true
			boundAssets[o.AssetNo] = true
		case ClassAmbiguous:
			c.Ambiguous.Rows++
			ambCodes[o.VendorCode] = true
		case ClassRejected:
			c.Rejected.Rows++
			rejCodes[o.VendorCode] = true
		case ClassInvalid:
			c.Invalid.Rows++
			invCodes[o.VendorCode] = true
		}
	}
	c.Bound.Codes = len(boundCodes)
	c.Bound.Devices = len(boundAssets)
	c.Ambiguous.Codes = len(ambCodes)
	c.Rejected.Codes = len(rejCodes)
	c.Invalid.Codes = len(invCodes)
	// 待绑定 = 拒收行的待确认队列视角：同一批行，两个视角。
	c.Pending = c.Rejected
	return c
}

// computeBySource 按来源拆分绑定率。
func computeBySource(outcomes []RowOutcome) []SourceBindingRate {
	bySource := map[string][]RowOutcome{}
	for _, o := range outcomes {
		bySource[o.Source] = append(bySource[o.Source], o)
	}
	out := make([]SourceBindingRate, 0, len(bySource))
	for src, rows := range bySource {
		counts := countOutcomes(rows)
		sr := SourceBindingRate{
			Source:         src,
			Counts:         counts,
			RowDenominator: len(rows),
			BoundDevices:   counts.Bound.Devices,
		}
		sr.AmbiguousRate = ratio(float64(counts.Ambiguous.Rows), float64(len(rows)))
		sr.RejectRate = ratio(float64(counts.Rejected.Rows), float64(len(rows)))
		sr.PendingRate = ratio(float64(counts.Pending.Rows), float64(len(rows)))
		out = append(out, sr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

// computeByDeviceKey 按台账资产编号拆分绑定计数。
//
// 台账里每台设备都列出来 —— 一条流水都没绑上的设备行数为 0，那就是覆盖
// 缺口，设备科要看的就是这一段。
func computeByDeviceKey(l *Ledger, outcomes []RowOutcome) []DeviceBindingCount {
	byAsset := map[string]*DeviceBindingCount{}
	if l != nil {
		for _, a := range l.Assets() {
			byAsset[a.AssetNo] = &DeviceBindingCount{
				AssetNo: a.AssetNo,
				Retired: retiredAsset(a),
			}
		}
	}
	for _, o := range outcomes {
		if o.Class != ClassBound || o.AssetNo == "" {
			continue
		}
		d, ok := byAsset[o.AssetNo]
		if !ok {
			// 绑到台账之外的资产编号理论上不可能出现；真出现了照样列出来，
			// 不静默丢掉。
			d = &DeviceBindingCount{AssetNo: o.AssetNo}
			byAsset[o.AssetNo] = d
		}
		d.Rows++
		if !containsString(d.VendorCodes, o.VendorCode) {
			d.VendorCodes = append(d.VendorCodes, o.VendorCode)
		}
		if o.BindSource != "" && !containsString(d.Sources, o.BindSource) {
			d.Sources = append(d.Sources, o.BindSource)
		}
		if d.FirstTS.IsZero() || o.TS.Before(d.FirstTS) {
			d.FirstTS = o.TS
		}
		if d.LastTS.IsZero() || o.TS.After(d.LastTS) {
			d.LastTS = o.TS
		}
	}
	out := make([]DeviceBindingCount, 0, len(byAsset))
	for _, d := range byAsset {
		sort.Strings(d.VendorCodes)
		sort.Strings(d.Sources)
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AssetNo < out[j].AssetNo })
	return out
}

// outcomesInWindow 取事实时间落在 [from, to] 区间内的结局。
func outcomesInWindow(outcomes []RowOutcome, from, to time.Time) []RowOutcome {
	out := make([]RowOutcome, 0, len(outcomes))
	for _, o := range outcomes {
		if o.TS.Before(from) || o.TS.After(to) {
			continue
		}
		out = append(out, o)
	}
	return out
}

// ratio 比率。分母为 0 时返回 0 —— 不返回 NaN 也不返回 +Inf，界面上一个
// 「NaN%」比「0%」更让人以为程序坏了。
func ratio(num, den float64) float64 {
	if den == 0 {
		return 0
	}
	return num / den
}

// retiredAsset 这台设备是否已注销（报废 / 退网）。
//
// 与 Binder.retired 同一份口径 —— 绑定率的分母不能跟绑定判定用两套
// 「什么算已注销」的判断，否则「命中了已注销设备」与「不计入分母」对不上。
//
// 「什么算已注销」由台账状态归一表给出（internal/entity/status.go）：那一份
// 映射表同时供 R6 排除态使用，两边口径同源。
func retiredAsset(a Asset) bool {
	status, ok := NormalizeStatus(a.Status)
	return ok && status == StatusRetired
}
