package entity

import (
	"sort"
	"strings"
	"unicode"
)

// 台账状态归一 —— 院内五态，外加 R6 要单列的季节性停用。
//
// 台账里的 status 字段是典型的「多套叫法并存」：设备科系统里写「在用」，
// 厂商台账写「in_use」，有的还带空格与全角（「在 用」「ＩＮＵＳＥ」）。
// 判定口径要拿它做范围过滤，认不出来的取值必须能被看见 —— 静默当成「在用」，
// 就等于把一台返修中的机器算成闲置。
//
// 归一只有一份实现：绑定判定（什么算已注销）、R6 排除（什么算这一期不判）
// 与绑定率分母都从这里取值，三处口径不能各写一套。

// CanonicalStatus 台账状态的规范态。
type CanonicalStatus string

const (
	// StatusInUse 在用：设备正常在科室使用。
	StatusInUse CanonicalStatus = "在用"
	// StatusIdle 闲置：台账已把设备标为闲置。
	StatusIdle CanonicalStatus = "闲置"
	// StatusTransfer 调拨：设备在科室之间流转，尚未到新的科室。
	StatusTransfer CanonicalStatus = "调拨"
	// StatusRepairing 返修：设备返修停机中。
	StatusRepairing CanonicalStatus = "返修"
	// StatusRetired 报废：设备已注销，不再产生使用事实。
	StatusRetired CanonicalStatus = "报废"
	// StatusSeasonal 季节性停用：台账登记的季节性停用状态。
	//
	// 这一态不在院内五态之内，但 R6 明确要排除，单列一态以免与「闲置」混在
	// 一起 —— 两者的处置不同：闲置是判定结论，季节性停用是台账登记的现状，
	// 说明这台机器「现在不该用」而不是「用得少」。
	StatusSeasonal CanonicalStatus = "季节性停用"
)

// statusTable 台账状态取值 → 规范态。键是归一后的写法。
//
// 只登记**确认过**的叫法：宁可认不出来（进未识别集合让人补），也不猜 —
// 把「待报废」猜成「报废」，会让一台还在用的机器从绑定率分母里消失。
var statusTable = map[string]CanonicalStatus{
	// 在用
	"在用":          StatusInUse,
	"使用中":         StatusInUse,
	"正常在用":        StatusInUse,
	"在役":          StatusInUse,
	"在运行":         StatusInUse,
	"正常运行":        StatusInUse,
	"正常":          StatusInUse,
	"INUSE":       StatusInUse,
	"ACTIVE":      StatusInUse,
	"RUNNING":     StatusInUse,
	"INSERVICE":   StatusInUse,
	"INOPERATION": StatusInUse,
	"OPERATIONAL": StatusInUse,
	"NORMAL":      StatusInUse,

	// 闲置
	"闲置":       StatusIdle,
	"未使用":      StatusIdle,
	"空闲":       StatusIdle,
	"未启用":      StatusIdle,
	"IDLE":     StatusIdle,
	"UNUSED":   StatusIdle,
	"NOTINUSE": StatusIdle,
	"IDLING":   StatusIdle,

	// 调拨
	"调拨":           StatusTransfer,
	"调拨中":          StatusTransfer,
	"调拨在途":         StatusTransfer,
	"调拨待发":         StatusTransfer,
	"迁出":           StatusTransfer,
	"TRANSFER":     StatusTransfer,
	"TRANSFERRING": StatusTransfer,
	"INTRANSFER":   StatusTransfer,
	"TRANSFERRED":  StatusTransfer,
	"MOVING":       StatusTransfer,

	// 返修
	"返修":          StatusRepairing,
	"返修中":         StatusRepairing,
	"维修":          StatusRepairing,
	"维修中":         StatusRepairing,
	"待修":          StatusRepairing,
	"故障":          StatusRepairing,
	"故障停机":        StatusRepairing,
	"停机维修":        StatusRepairing,
	"检修":          StatusRepairing,
	"REPAIR":      StatusRepairing,
	"REPAIRING":   StatusRepairing,
	"UNDERREPAIR": StatusRepairing,
	"INREPAIR":    StatusRepairing,
	"MAINTENANCE": StatusRepairing,

	// 报废
	"报废":             StatusRetired,
	"已报废":            StatusRetired,
	"注销":             StatusRetired,
	"已注销":            StatusRetired,
	"退网":             StatusRetired,
	"已退网":            StatusRetired,
	"停止使用":           StatusRetired,
	"RETIRED":        StatusRetired,
	"SCRAPPED":       StatusRetired,
	"DECOMMISSIONED": StatusRetired,
	"DECOMMISSION":   StatusRetired,
	"DISPOSED":       StatusRetired,

	// 季节性停用
	"季节性停用":                StatusSeasonal,
	"季节停用":                 StatusSeasonal,
	"季节性闲置":                StatusSeasonal,
	"季节性停机":                StatusSeasonal,
	"SEASONAL":             StatusSeasonal,
	"SEASONALLYIDLE":       StatusSeasonal,
	"SEASONALIDLE":         StatusSeasonal,
	"SEASONALOUTOFSERVICE": StatusSeasonal,
}

// statusMarkers 未直接登记、但能从词形识别的标记。
//
// 复合写法（「在用（待维修）」「调拨中」写成别的词）靠这张表兜底。顺序有意义：
// 先认「季节」，再认注销类，最后才认调拨与返修。
//
// 兜底一律往**保守**方向走：带「维修」「调拨」的写法按排除态处理 ——
// 宁可先排除、让人复核，也不要给一台返修中的机器算出闲置结论。
var statusMarkers = []struct {
	marker string
	status CanonicalStatus
}{
	{"季节", StatusSeasonal},
	{"报废", StatusRetired},
	{"注销", StatusRetired},
	{"退网", StatusRetired},
	{"调拨", StatusTransfer},
	{"返修", StatusRepairing},
	{"维修", StatusRepairing},
}

// normalizeStatusKey 台账状态取值的归一：去空白与分隔符、全角转半角、字母转大写。
//
// 分隔符（- _ / . , : 括号）一并去掉，是为了让「in_use」「in-use」「IN USE」
// 三种写法落到同一个键上。
func normalizeStatusKey(s string) string {
	var b strings.Builder
	for _, r := range toHalfWidth(strings.TrimSpace(s)) {
		switch {
		case unicode.IsSpace(r), r == '-', r == '_', r == '/', r == '\\', r == '.',
			r == ',', r == ':', r == '(', r == ')', r == ';':
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// NormalizeStatus 归一单个台账状态取值。
//
// 认不出来时返回 ("", false) —— 调用方必须把它记进未识别集合，不能当成
// 「在用」悄悄放过。
func NormalizeStatus(raw string) (CanonicalStatus, bool) {
	key := normalizeStatusKey(raw)
	if key == "" {
		return "", false
	}
	if st, ok := statusTable[key]; ok {
		return st, true
	}
	for _, m := range statusMarkers {
		if strings.Contains(key, m.marker) {
			return m.status, true
		}
	}
	return "", false
}

// UnrecognizedStatus 一个未识别的台账状态取值及其台数。
type UnrecognizedStatus struct {
	// Value 台账里的原始写法。
	Value string `json:"value"`
	// Count 用这个写法的设备台数。
	Count int `json:"count"`
}

// StatusResolver 台账状态归一器。
//
// 认识的取值给规范态并计数；不认识的收进未识别集合并计数 —— 设备科据此
// 补映射表。计数不是可选的：认不出来的状态如果只是被忽略，设备科永远
// 不知道自己漏登了什么。
type StatusResolver struct {
	recognized   map[CanonicalStatus]int
	unrecognized map[string]int
	// devices 未识别状态涉及的设备（资产编号），便于定位到具体机器。
	devices map[string][]string
}

// NewStatusResolver 建一个空的状态归一器。
func NewStatusResolver() *StatusResolver {
	return &StatusResolver{
		recognized:   map[CanonicalStatus]int{},
		unrecognized: map[string]int{},
		devices:      map[string][]string{},
	}
}

// Resolve 归一一个台账状态取值并记账。
//
// assetNo 传空串即可只记取值不记设备。
func (r *StatusResolver) Resolve(raw, assetNo string) (CanonicalStatus, bool) {
	key := normalizeStatusKey(raw)
	if key == "" {
		r.unrecognized[raw]++
		if assetNo != "" {
			r.devices[assetNo] = append(r.devices[assetNo], raw)
		}
		return "", false
	}
	if st, ok := statusTable[key]; ok {
		r.recognized[st]++
		return st, true
	}
	for _, m := range statusMarkers {
		if strings.Contains(key, m.marker) {
			r.recognized[m.status]++
			return m.status, true
		}
	}
	r.unrecognized[raw]++
	if assetNo != "" {
		r.devices[assetNo] = append(r.devices[assetNo], raw)
	}
	return "", false
}

// RecognizedCounts 各规范态的设备台数。
func (r *StatusResolver) RecognizedCounts() map[CanonicalStatus]int {
	out := make(map[CanonicalStatus]int, len(r.recognized))
	for k, v := range r.recognized {
		out[k] = v
	}
	return out
}

// Unrecognized 未识别的状态取值，按台数从多到少、同台数按写法排序。
func (r *StatusResolver) Unrecognized() []UnrecognizedStatus {
	out := make([]UnrecognizedStatus, 0, len(r.unrecognized))
	for v, c := range r.unrecognized {
		out = append(out, UnrecognizedStatus{Value: v, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// UnrecognizedTotal 未识别取值涉及的设备台数。
func (r *StatusResolver) UnrecognizedTotal() int {
	total := 0
	for _, c := range r.unrecognized {
		total += c
	}
	return total
}

// UnrecognizedDevices 未识别状态涉及的设备（资产编号 → 原始写法），按编号排序。
func (r *StatusResolver) UnrecognizedDevices() map[string][]string {
	out := map[string][]string{}
	for k, v := range r.devices {
		out[k] = append([]string(nil), v...)
	}
	return out
}
