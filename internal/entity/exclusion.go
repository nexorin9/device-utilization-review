package entity

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// R6 排除态 —— 闲置判定的**范围**排除。
//
// 「这台机器用得少」有两种完全不同的含义：一种是真的没人用，另一种是它现在
// 根本不该用（正在调拨、返修停机、季节性停用、刚装上还没观察够）。混在一起
// 出清单，误报的头号来源就在这里：设备科收到一条「闲置」的机器，回一句
// 「这台上周刚返修完」，整张清单的可信度就没了。
//
// 排除是「这一期不判」，不是「这台机器废了」：被排除的设备仍出现在排除
// 清单里，带具体原因，设备科看得见它为什么没被判闲置。
//
// 本文件是 R6 的**实体侧**：台账状态与观察期都在实体层判定，不在规则层
// 重复一遍 —— 规则层（internal/rules）拿到的已经是「该不该进入算子」的
// 结论，两边各判一次必然漂移。

// ExclusionReason 排除原因分类。
type ExclusionReason string

const (
	// ReasonTransferInTransit 调拨在途：设备在科室之间流转，尚未到新的科室。
	ReasonTransferInTransit ExclusionReason = "调拨在途"
	// ReasonRepairing 返修停机：设备送修或故障停机中。
	ReasonRepairing ExclusionReason = "返修停机"
	// ReasonSeasonal 季节性停用：台账登记的季节性停用状态。
	ReasonSeasonal ExclusionReason = "季节性停用"
	// ReasonObservationPeriod 观察期未满：新装设备观察期未满，使用量还没意义。
	ReasonObservationPeriod ExclusionReason = "观察期未满"
)

// 排除原因的机器可读标识（进 CSV 与后续接口）。
const (
	CodeTransferInTransit  = "transfer_in_transit"
	CodeRepairing          = "repairing"
	CodeSeasonal           = "seasonal_out_of_service"
	CodeObservationPeriod  = "observation_period"
	CodeObservationUnknown = "observation_unknown"
	CodeStatusUnrecognized = "status_unrecognized"
	CodeRetired            = "retired"
)

// Disposition 一台设备在本期判定里的处置。
type Disposition string

const (
	// DispositionExcluded 被 R6 排除，这一期不判闲置。
	DispositionExcluded Disposition = "excluded"
	// DispositionJudged 正常进入本期判定（未被排除）。
	DispositionJudged Disposition = "judged"
	// DispositionObservationUnknown 观察期判不了（台账缺安装与购入日期）。
	//
	// 这类设备**不排除**：排除是「明确不该判」，判不了是「不知道该不该判」。
	// 两者混为一谈会让台账缺日期的设备凭空消失；但它们也不该被直接判闲置 ——
	// 这一条留给 R7 的数据完备度判定（后续任务）落成「数据不全」。
	DispositionObservationUnknown Disposition = "observation_unknown"
	// DispositionStatusUnrecognized 台账状态写法认不出来。
	DispositionStatusUnrecognized Disposition = "status_unrecognized"
	// DispositionRetired 已注销设备：本来就不进判定，也不属 R6 排除。
	DispositionRetired Disposition = "retired"
)

// ObservationPolicy 观察期口径。
//
// 观察期天数由规则集声明（规则 YAML 的 observation_days 字段）；规则集落地
// 前先由配置项 / 命令行参数给同一个值。谁给的都写进 Source —— 排除原因里
// 要能看出这期的观察期是按哪份口径算的，出了误报才查得到。
type ObservationPolicy struct {
	// Days 观察期天数；<=0 表示不启用观察期过滤。
	Days int `json:"days"`
	// Source 口径来源（规则集版本号 / 配置项名）。
	Source string `json:"source"`
}

// Exclusion 一台设备在本期判定里的处置条目。
type Exclusion struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DeviceCode 厂商侧设备编号（台账别名里取一个，没有则为空）。
	DeviceCode string `json:"device_code"`
	// Disposition 本期处置。
	Disposition Disposition `json:"disposition"`
	// Reason 排除原因（仅 DispositionExcluded 有值）。
	Reason ExclusionReason `json:"reason"`
	// ReasonCode 排除原因的机器可读标识。
	ReasonCode string `json:"reason_code"`
	// Detail 人话说明：为什么是这条处置。
	Detail string `json:"detail"`
	// StatusRaw 台账里的原始状态写法。
	StatusRaw string `json:"status_raw"`
	// Status 归一后的状态（认不出来时为空）。
	Status CanonicalStatus `json:"status"`
	// ObservedDays 已观察天数（装到评估时点）。
	ObservedDays int `json:"observed_days"`
	// ObservationDays 本期观察期天数。
	ObservationDays int `json:"observation_days"`
}

// ExclusionOptions R6 排除态评估参数。
type ExclusionOptions struct {
	// Observation 观察期口径。
	Observation ObservationPolicy
	// EvalTime 评估时点。观察期按它算 —— 必填：时点不明确时「已观察天数」
	// 算不出来，设备只能落进「观察期判不了」。
	EvalTime time.Time
	// DeviceCodes 权威实体键 → 厂商侧设备编号（用于回显设备编号）。
	DeviceCodes map[string][]string
}

// ExclusionReport R6 排除态评估结果。
type ExclusionReport struct {
	// Entries 全部处置条目（按资产编号排序）。
	Entries []Exclusion `json:"entries"`
	// ByReason 各排除原因计数（只数被排除的）。
	ByReason map[ExclusionReason]int `json:"by_reason"`
	// Unrecognized 台账状态认不出来的取值（原始写法 → 台数）。
	Unrecognized []UnrecognizedStatus `json:"unrecognized_statuses"`
	// UnrecognizedTotal 未识别取值涉及的设备台数。
	UnrecognizedTotal int `json:"unrecognized_total"`
	// Considered 参与评估的台账设备台数。
	Considered int `json:"considered"`
	// Retired 已注销设备台数（不进判定，也不属 R6 排除）。
	Retired int `json:"retired"`
	// EvaluationTime 本次评估时点。
	EvaluationTime time.Time `json:"evaluation_time"`
	// Observation 本期观察期口径。
	Observation ObservationPolicy `json:"observation"`
}

// ExcludedCount 被排除的设备台数。
func (r ExclusionReport) ExcludedCount() int {
	n := 0
	for _, e := range r.Entries {
		if e.Disposition == DispositionExcluded {
			n++
		}
	}
	return n
}

// CountByDisposition 按处置分类数台数。
func (r ExclusionReport) CountByDisposition() map[Disposition]int {
	out := map[Disposition]int{}
	for _, e := range r.Entries {
		out[e.Disposition]++
	}
	return out
}

// ExcludedAssets 被排除的设备（权威实体键集合）。
func (r ExclusionReport) ExcludedAssets() map[string]bool {
	out := map[string]bool{}
	for _, e := range r.Entries {
		if e.Disposition == DispositionExcluded {
			out[e.AssetNo] = true
		}
	}
	return out
}

// EvaluateExclusions 按 R6 评估台账设备，给出这一期该不该判闲置。
//
// 判定顺序：先看台账状态（调拨 / 返修 / 季节性停用直接排除），再看观察期
// （新装未满排除）。状态已经排除的设备不再走观察期 —— 一台返修中的机器
// 装了两天，观察期没满也不是它被排除的原因，理由要准确。
func EvaluateExclusions(l *Ledger, opts ExclusionOptions) ExclusionReport {
	rep := ExclusionReport{
		ByReason:       map[ExclusionReason]int{},
		EvaluationTime: opts.EvalTime,
		Observation:    opts.Observation,
	}
	if l == nil {
		return rep
	}
	resolver := NewStatusResolver()
	for _, a := range l.Assets() {
		rep.Considered++
		status, known := resolver.Resolve(a.Status, a.AssetNo)
		entry := Exclusion{
			AssetNo:         a.AssetNo,
			DeviceCode:      deviceCodeOf(a, opts.DeviceCodes),
			StatusRaw:       a.Status,
			Status:          status,
			ObservationDays: opts.Observation.Days,
		}
		switch {
		case !known:
			// 状态认不出来：不排除（没证据说它该排除），但要让人看见。
			entry.Disposition = DispositionStatusUnrecognized
			entry.ReasonCode = CodeStatusUnrecognized
			entry.Detail = "台账状态写法「" + strings.TrimSpace(a.Status) +
				"」未登记，未排除；请补状态映射表，否则无法判断这台机器该不该进闲置清单"
			rep.Entries = append(rep.Entries, entry)
			continue
		case status == StatusRetired:
			entry.Disposition = DispositionRetired
			entry.ReasonCode = CodeRetired
			entry.Detail = "台账状态 报废（已注销）：本来就不进闲置判定，也不属 R6 排除"
			rep.Retired++
			rep.Entries = append(rep.Entries, entry)
			continue
		}
		if reason, code, detail, ok := statusExclusion(status, a.Status); ok {
			entry.Disposition = DispositionExcluded
			entry.Reason = reason
			entry.ReasonCode = code
			entry.Detail = detail
			rep.ByReason[reason]++
			rep.Entries = append(rep.Entries, entry)
			continue
		}
		// 观察期：新装设备还没观察够，使用量说明不了问题。
		if opts.Observation.Days > 0 {
			days, ok := observedDays(a, opts.EvalTime)
			if !ok {
				entry.Disposition = DispositionObservationUnknown
				entry.ReasonCode = CodeObservationUnknown
				entry.Detail = "台账缺安装与购入日期（或日期写不出来），观察期判不了；未排除"
				rep.Entries = append(rep.Entries, entry)
				continue
			}
			entry.ObservedDays = days
			if days < opts.Observation.Days {
				entry.Disposition = DispositionExcluded
				entry.Reason = ReasonObservationPeriod
				entry.ReasonCode = CodeObservationPeriod
				entry.Detail = "已观察 " + strconv.Itoa(days) + " 天 / 本期观察期 " +
					strconv.Itoa(opts.Observation.Days) + " 天，未满不判闲置"
				rep.ByReason[ReasonObservationPeriod]++
			} else {
				entry.Disposition = DispositionJudged
				entry.Detail = "台账状态 " + strings.TrimSpace(a.Status) + "，已观察 " +
					strconv.Itoa(days) + " 天，正常参与本期判定"
			}
		} else {
			entry.Disposition = DispositionJudged
			entry.Detail = "台账状态 " + strings.TrimSpace(a.Status) + "，正常参与本期判定"
		}
		rep.Entries = append(rep.Entries, entry)
	}
	sort.Slice(rep.Entries, func(i, j int) bool { return rep.Entries[i].AssetNo < rep.Entries[j].AssetNo })
	rep.Unrecognized = resolver.Unrecognized()
	rep.UnrecognizedTotal = resolver.UnrecognizedTotal()
	return rep
}

// statusExclusion 台账状态是否构成 R6 排除态。
//
// 只有三类状态排除：调拨在途、返修停机、季节性停用。「闲置」不排除 ——
// 台账标了闲置的设备正是这套判定要找的对象，不是要躲开的对象。
func statusExclusion(status CanonicalStatus, raw string) (ExclusionReason, string, string, bool) {
	switch status {
	case StatusTransfer:
		return ReasonTransferInTransit, CodeTransferInTransit,
			"台账状态 " + strings.TrimSpace(raw) + "（调拨在途）：设备在科室之间流转，这一期不判闲置", true
	case StatusRepairing:
		return ReasonRepairing, CodeRepairing,
			"台账状态 " + strings.TrimSpace(raw) + "（返修停机）：设备送修或故障停机中，这一期不判闲置", true
	case StatusSeasonal:
		return ReasonSeasonal, CodeSeasonal,
			"台账状态 " + strings.TrimSpace(raw) + "（季节性停用）：现在不该用，不属使用强度问题", true
	}
	return "", "", "", false
}

// observedDays 设备已经观察了多少天：优先安装日期，其次购入日期。
//
// 装入日期比购入日期晚 —— 新机到货不等于到装，用购入日期会把在途的机器
// 算成「已观察很久」。
func observedDays(a Asset, evalTime time.Time) (int, bool) {
	if evalTime.IsZero() {
		return 0, false
	}
	for _, raw := range []string{a.InstallDate, a.PurchaseDate} {
		d, ok := parseLedgerDate(raw)
		if !ok {
			continue
		}
		days := int(truncateDay(evalTime).Sub(d).Hours() / 24)
		if days < 0 {
			// 台账日期写到未来：当作 0 天（等于刚装），不猜。
			days = 0
		}
		return days, true
	}
	return 0, false
}

// ledgerDateLayouts 台账日期的常见写法。
//
// 台账导出的日期列没有统一格式：设备科系统写「2023-04-01」，厂商系统写
// 「2023/04/01」，有的带时分秒。认不出来就不认 —— 观察期判不了总比按错的
// 日期把一台老机器当新机器排除掉要好。
var ledgerDateLayouts = []string{
	"2006-01-02",
	"2006/01/02",
	"2006.01.02",
	"2006-01-02 15:04:05",
	"2006/01/02 15:04:05",
	time.RFC3339,
}

// parseLedgerDate 解析台账日期。
func parseLedgerDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(toHalfWidth(raw))
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range ledgerDateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return truncateDay(t), true
		}
	}
	return time.Time{}, false
}

// truncateDay 取 UTC 自然日。
func truncateDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// primaryCode 取该台设备出现过的厂商侧编号里字典序最小的一个。
func primaryCode(assetNo string, codes map[string][]string) string {
	list := codes[assetNo]
	if len(list) == 0 {
		return ""
	}
	sorted := append([]string(nil), list...)
	sort.Strings(sorted)
	return sorted[0]
}

// deviceCodeOf 取该台设备的厂商侧编号。
//
// 优先用这批流水里实际出现过的编号；这台设备一条流水都没绑上时（覆盖缺口）
// 退回台账登记的别名 —— 排除清单里只给一个资产编号，设备科还得自己去翻
// 台账才知道是哪台机器。
func deviceCodeOf(a Asset, codes map[string][]string) string {
	if c := primaryCode(a.AssetNo, codes); c != "" {
		return c
	}
	if len(a.Aliases) > 0 {
		sorted := append([]string(nil), a.Aliases...)
		sort.Strings(sorted)
		return sorted[0]
	}
	return ""
}

// FilterExcludedFacts 把被 R6 排除设备的事实行滤掉，返回留下的行与被滤掉的行数。
//
// 排除是「这一期不判闲置」，所以这些设备的流水不进判定算子 —— 让它进，
// 就会给一台返修中的机器算出闲置嫌疑。被滤掉的行数要报出来：滤掉多少行
// 决定了这期结论覆盖了多少设备，设备科要拿这个数对照绑定率。
func FilterExcludedFacts(facts []ingest.FactRow, rep ExclusionReport) ([]ingest.FactRow, int) {
	excluded := rep.ExcludedAssets()
	if len(excluded) == 0 {
		return facts, 0
	}
	out := make([]ingest.FactRow, 0, len(facts))
	dropped := 0
	for _, f := range facts {
		if excluded[f.EntityKey] {
			dropped++
			continue
		}
		out = append(out, f)
	}
	return out, dropped
}

// ExclusionCSVHeader 排除清单的表头。
var ExclusionCSVHeader = []string{
	"asset_no", "device_code", "disposition", "reason", "reason_code",
	"status", "status_raw", "observed_days", "observation_days", "detail",
}

// WriteExclusionCSV 把处置清单写成 CSV。
//
// 一份文件涵盖四种处置（排除 / 观察期判不了 / 状态未识别 / 已注销），
// 不只是被排除的那些 —— 「这期为什么没判这台机器」要能一次查全。
func WriteExclusionCSV(path string, rep ExclusionReport) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(ExclusionCSVHeader); err != nil {
		return err
	}
	for _, e := range rep.Entries {
		rec := []string{
			e.AssetNo, e.DeviceCode, string(e.Disposition), string(e.Reason), e.ReasonCode,
			string(e.Status), e.StatusRaw,
			strconv.Itoa(e.ObservedDays), strconv.Itoa(e.ObservationDays), e.Detail,
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}
