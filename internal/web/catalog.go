// Package web 的设备目录三级浏览：科室 → 类别 → 设备。
//
// 界面的主屏是设备目录。设备科打开这一屏要同时回答三个问题：
//
//	哪些设备在跑、哪些数据没进来、这台设备的结论是什么
//
// 所以目录视图不是一张平铺的表，而是**三级浏览**：先看科室（哪个科室的
// 设备在闲置），再看类别（这个科室里哪一类设备在闲置），最后才落到设备。
// 层级关系全部来自资产台账 —— 台账怎么登记，界面就怎么分，不另造一套。
//
// 两条纪律：
//
//  1. **绑定率给的是设备口径，行口径另算**：一组设备里「绑上流水台数 ÷
//     在册未注销台数」。设备科问的是「这台设备有没有数据」，不是「这一批
//     流水里多少行没绑上」——后者在歧义率/拒收率里已经单独报过了。
//  2. **采集状态只说数据进不进来，不说设备用没用**：一台很少被使用的
//     设备和一台采集器坏了的设备，看起来是一样的。所以采集状态只影响
//     「这一期能不能下结论」（R7），不参与「判不判闲置」。
package web

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// 采集状态四态。
const (
	// IngestStatusReporting 正常上报：评估时点前还有新流水进来。
	IngestStatusReporting = "reporting"
	// IngestStatusInterrupted 采集中断：报过，但最近一次流水之后一直没数据。
	IngestStatusInterrupted = "interrupted"
	// IngestStatusSilent 从未上报：这一期一条流水都没绑上这台设备。
	IngestStatusSilent = "silent"
	// IngestStatusExcluded 本期排除：R6 排除态（调拨在途 / 返修停机 /
	// 季节性停用 / 观察期未满），本期不参与闲置判定。
	IngestStatusExcluded = "excluded"
)

// 绑定状态两态。
const (
	// BindingBound 这一期至少绑上一行流水。
	BindingBound = "bound"
	// BindingUnbound 这一期一条流水都没绑上。
	BindingUnbound = "unbound"
)

// DefaultInterruptAfterDays 连续多少天没进新流水算「采集中断」。
//
// 3 天是拍出来的经验值，不是任何文件里的规定 —— 所以它是一个**可配的
// 默认值**而不是写死的口径：设备科按本院采集频率改这个数即可，改完口
// 径变了要重跑，结论也跟着变。
const DefaultInterruptAfterDays = 3

// 设备类别的兜底名：台账里没登记类别的设备归到这里。
const CategoryUnclassified = "未分类"

// CatalogTree 三级浏览树。
type CatalogTree struct {
	// Depts 科室层（按科室编码升序）。
	Depts []CatalogDept `json:"depts"`
	// Stats 这一期的统计口径（与设备目录接口给的是同一份）。
	Stats *Stats `json:"stats,omitempty"`
}

// CatalogDept 科室层节点。
type CatalogDept struct {
	// DeptCode 科室编码。
	DeptCode string `json:"dept_code"`
	// DeptName 科室名称（没有字典时为空）。
	DeptName string `json:"dept_name"`
	// Devices 该科室台账在册设备总数（含报废）。
	Devices int `json:"devices"`
	// ScopedDevices 计入绑定率分母的设备数（在册且未注销）。
	ScopedDevices int `json:"scoped_devices"`
	// BoundDevices 其中绑上了流水的台数。
	BoundDevices int `json:"bound_devices"`
	// BindRate 绑定成功率（设备口径，0–1）。
	BindRate float64 `json:"bind_rate"`
	// Categories 类别层节点。
	Categories []CatalogCategory `json:"categories"`
}

// CatalogCategory 类别层节点。
type CatalogCategory struct {
	// Category 设备类别（台账里没登记时为「未分类」）。
	Category string `json:"category"`
	// Devices 该类别设备总数（含报废）。
	Devices int `json:"devices"`
	// ScopedDevices 计入绑定率分母的设备数（在册且未注销）。
	ScopedDevices int `json:"scoped_devices"`
	// BoundDevices 其中绑上了流水的台数。
	BoundDevices int `json:"bound_devices"`
	// BindRate 绑定成功率（设备口径，0–1）。
	BindRate float64 `json:"bind_rate"`
	// DevicesList 设备层节点。
	DevicesList []CatalogDevice `json:"devices_list"`
}

// CatalogDevice 设备层节点。
type CatalogDevice struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// Name 设备名称。
	Name string `json:"name"`
	// Status 规范化后的台账状态。
	Status string `json:"status"`
	// Verdict 这一期的结论。
	Verdict string `json:"verdict"`
	// IngestStatus 采集状态。
	IngestStatus string `json:"ingest_status"`
	// LastUsedAt 最近一次使用时间。
	LastUsedAt string `json:"last_used_at"`
}

// buildCatalogTree 按科室 → 类别 → 设备装配三级浏览树。
//
// 绑定率的口径与全局绑定率一致：分母是**在册且未注销**的设备数，分子是
// 这一期至少绑上一行流水的设备数。报废设备照样出现在树上（设备科要看
// 到台账全貌），但不计入分母 —— 台账上写「报废」的设备，本来就不该有
// 流水。
func buildCatalogTree(devices []DeviceRow, stats *Stats) CatalogTree {
	tree := CatalogTree{Stats: stats}

	byDept := map[string]*CatalogDept{}
	var deptOrder []string
	byCategory := map[string]map[string]*CatalogCategory{}
	var catOrder = map[string][]string{}

	for _, d := range devices {
		deptCode := d.DeptCode
		if deptCode == "" {
			deptCode = "未分配科室"
		}
		dept, ok := byDept[deptCode]
		if !ok {
			dept = &CatalogDept{DeptCode: deptCode, DeptName: d.DeptName}
			byDept[deptCode] = dept
			deptOrder = append(deptOrder, deptCode)
			byCategory[deptCode] = map[string]*CatalogCategory{}
		}
		if dept.DeptName == "" {
			dept.DeptName = d.DeptName
		}
		dept.Devices++

		category := d.Category
		if strings.TrimSpace(category) == "" {
			category = CategoryUnclassified
		}
		cat, ok := byCategory[deptCode][category]
		if !ok {
			cat = &CatalogCategory{Category: category}
			byCategory[deptCode][category] = cat
			catOrder[deptCode] = append(catOrder[deptCode], category)
		}
		cat.Devices++

		// 绑定率分母：在册且未注销。
		if !isRetiredStatus(d.Status) {
			dept.ScopedDevices++
			cat.ScopedDevices++
			if d.Binding == BindingBound {
				dept.BoundDevices++
				cat.BoundDevices++
			}
		}

		cat.DevicesList = append(cat.DevicesList, CatalogDevice{
			AssetNo:      d.AssetNo,
			Name:         d.Name,
			Status:       d.Status,
			Verdict:      d.Verdict,
			IngestStatus: d.IngestStatus,
			LastUsedAt:   d.LastUsedAt,
		})
	}

	sort.Strings(deptOrder)
	for _, code := range deptOrder {
		dept := byDept[code]
		dept.BindRate = bindRate(dept.BoundDevices, dept.ScopedDevices)
		cats := catOrder[code]
		sort.Strings(cats)
		for _, name := range cats {
			cat := byCategory[code][name]
			cat.BindRate = bindRate(cat.BoundDevices, cat.ScopedDevices)
			sort.SliceStable(cat.DevicesList, func(i, j int) bool {
				return cat.DevicesList[i].AssetNo < cat.DevicesList[j].AssetNo
			})
			dept.Categories = append(dept.Categories, *cat)
		}
		tree.Depts = append(tree.Depts, *dept)
	}
	return tree
}

// bindRate 绑定成功率。分母为 0 时给 0（而不是 NaN）。
func bindRate(bound, scoped int) float64 {
	if scoped <= 0 {
		return 0
	}
	return float64(bound) / float64(scoped)
}

// isRetiredStatus 判断规范化台账状态是不是「报废」。
func isRetiredStatus(status string) bool {
	return status == "报废"
}

// ingestStatusInput 采集状态的判定输入。
type ingestStatusInput struct {
	// EvalDay 评估时点（自然日）。
	EvalDay time.Time
	// AfterDays 连续多少天没进新流水算采集中断。
	AfterDays int
}

// ingestStatusOf 判一台设备的采集状态。
//
// facts 是这台设备这一期绑上的全部流水（未做 R6 排除过滤 —— 排除态设备
// 由调用方单独判成 excluded）。
func ingestStatusOf(facts []ingest.FactRow, in ingestStatusInput) (status, detail, lastDataDay string, idleDays int) {
	if len(facts) == 0 {
		return IngestStatusSilent,
			"这一期没有绑上任何流水：要么厂商侧还没报这台设备，要么流水里的编号没绑上台账（见待绑定区）",
			"", 0
	}
	var lastTS time.Time
	for _, f := range facts {
		if f.TS.After(lastTS) {
			lastTS = f.TS
		}
	}
	lastDay := dayKey(lastTS)
	evalDay := dayKey(in.EvalDay)
	idle := daysBetween(lastDay, evalDay)
	after := in.AfterDays
	if after <= 0 {
		after = DefaultInterruptAfterDays
	}
	if idle >= after {
		return IngestStatusInterrupted,
			fmt.Sprintf("最近一次流水 %s，此后 %d 天没有新数据进来", lastDay, idle),
			lastDay, idle
	}
	return IngestStatusReporting,
		fmt.Sprintf("最近一次流水 %s，采集正常", lastDay),
		lastDay, idle
}

// dayKey 取自然日键（YYYY-MM-DD，UTC）。
func dayKey(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// daysBetween 两个自然日键之间相差几天（b − a，负数表示 b 在 a 之前）。
func daysBetween(a, b string) int {
	ta, err := time.Parse("2006-01-02", a)
	if err != nil {
		return 0
	}
	tb, err := time.Parse("2006-01-02", b)
	if err != nil {
		return 0
	}
	return int(tb.Sub(ta).Hours() / 24)
}
