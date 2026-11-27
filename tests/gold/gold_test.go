// Package gold 的测试是**夹具自身的完整性校验**，不是判定内核的替身。
//
// 它做三件事：
//  1. 核对用例集的规模、配额、字段齐全（正 40 / 负 40、负样本 50%）；
//  2. 用一份独立实现，按 tests/gold/README.md 里写明的口径，从 input.daily
//     复算日均 / 基线 / 阈值线 / 连续天数 / 覆盖天数，逐条比对人工标注的 expect；
//  3. 校验 rules/*.yaml 的结构与期望值，并检查其引用的 ref_case 真实存在。
//
// 关键点：这里的复算逻辑是照**标注口径说明**写的，与 internal/rules 下的
// 判定内核互相独立 —— 金标准不会自己给自己判卷。若两者算出不同，
// 是判定内核或标注口径其中之一有问题，需要人来裁定。
package gold

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------- 用例结构

type goldCase struct {
	CaseID        string     `json:"case_id"`
	Category      string     `json:"category"`
	DeviceCode    string     `json:"device_code"`
	AssetNo       string     `json:"asset_no"`
	Window        goldWindow `json:"window"`
	BaselineAlgo  string     `json:"baseline_algorithm"`
	IsNegative    bool       `json:"is_negative"`
	Verdict       string     `json:"expected_verdict"`
	Reason        string     `json:"expected_reason"`
	Basis         string     `json:"expected_basis"`
	Expect        goldExpect `json:"expect"`
	Input         goldInput  `json:"input"`
	Annotator     []string   `json:"annotator"`
	Disagreement  bool       `json:"disagreement"`
	AdjudicatedBy string     `json:"adjudicated_by"`
	Note          string     `json:"note"`
}

type goldWindow struct {
	Days          int    `json:"days"`
	Start         string `json:"start"`
	End           string `json:"end"`
	BaselineStart string `json:"baseline_start"`
	BaselineEnd   string `json:"baseline_end"`
}

type goldExpect struct {
	RecentAvg     float64 `json:"recent_avg"`
	BaselineAvg   float64 `json:"baseline_avg"`
	ThresholdLine float64 `json:"threshold_line"`
	TrailingBelow int     `json:"trailing_below_days"`
	CoverageDays  int     `json:"coverage_days"`
}

type goldInput struct {
	EvalTime        string        `json:"eval_time"`
	Rule            goldRule      `json:"rule"`
	Ledger          goldLedger2   `json:"ledger"`
	Binding         goldBinding   `json:"binding"`
	CandidateLedger []goldLedger2 `json:"candidate_ledger"`
	Daily           goldDaily     `json:"daily"`
	Ingest          goldIngest    `json:"ingest"`
	Peers           []goldPeer    `json:"peers"`
}

type goldRule struct {
	Metric              string  `json:"metric" yaml:"metric"`
	WindowDays          int     `json:"window_days" yaml:"window_days"`
	Threshold           float64 `json:"threshold" yaml:"threshold"`
	ForDays             int     `json:"for_days" yaml:"for_days"`
	BaselineAlgo        string  `json:"baseline_algorithm" yaml:"baseline_algorithm"`
	MinCoverageDays     int     `json:"min_coverage_days" yaml:"min_coverage_days"`
	DirtyRatioThreshold float64 `json:"dirty_ratio_threshold" yaml:"dirty_ratio_threshold"`
	ObservationDays     int     `json:"observation_days" yaml:"observation_days"`
}

type goldLedger2 struct {
	AssetNo      string   `json:"asset_no" yaml:"asset_no"`
	Name         string   `json:"name" yaml:"name"`
	Model        string   `json:"model" yaml:"model"`
	DeptCode     string   `json:"dept_code" yaml:"dept_code"`
	RegCertNo    string   `json:"reg_cert_no" yaml:"reg_cert_no"`
	UDIDI        string   `json:"udi_di" yaml:"udi_di"`
	Status       string   `json:"status" yaml:"status"`
	PurchaseDate string   `json:"purchase_date" yaml:"purchase_date"`
	InstallDate  string   `json:"install_date" yaml:"install_date"`
	Aliases      []string `json:"aliases" yaml:"aliases"`
	Category     string   `json:"category" yaml:"category"`
}

type goldBinding struct {
	Status     string   `json:"status" yaml:"status"`
	Source     string   `json:"source" yaml:"source"`
	Candidates []string `json:"candidates" yaml:"candidates"`
}

type goldDaily struct {
	RecentStart   string     `json:"recent_start" yaml:"recent_start"`
	Recent        []*float64 `json:"recent" yaml:"recent"`
	BaselineStart string     `json:"baseline_start" yaml:"baseline_start"`
	Baseline      []*float64 `json:"baseline" yaml:"baseline"`
}

type goldIngest struct {
	DirtyRows      int `json:"dirty_rows" yaml:"dirty_rows"`
	TotalRows      int `json:"total_rows" yaml:"total_rows"`
	EncodingErrors int `json:"encoding_errors" yaml:"encoding_errors"`
}

type goldPeer struct {
	AssetNo   string  `json:"asset_no" yaml:"asset_no"`
	Model     string  `json:"model" yaml:"model"`
	DeptCode  string  `json:"dept_code" yaml:"dept_code"`
	RecentAvg float64 `json:"recent_avg" yaml:"recent_avg"`
}

// 规则用例集（YAML）结构
type ruleFile struct {
	RuleSet string     `yaml:"rule_set"`
	Cases   []ruleCase `yaml:"cases"`
}

type ruleCase struct {
	CaseID     string       `yaml:"case_id"`
	EvalTime   string       `yaml:"eval_time"`
	GroupName  string       `yaml:"group_name"`
	AlertName  string       `yaml:"alertname"`
	DeviceCode string       `yaml:"device_code"`
	Metric     string       `yaml:"metric"`
	Rule       goldRule     `yaml:"rule"`
	Window     *ruleWindow  `yaml:"window"`
	Ledger     goldLedger2  `yaml:"ledger"`
	Binding    *goldBinding `yaml:"binding"`
	Peers      []goldPeer   `yaml:"peers"`
	Daily      goldDaily    `yaml:"daily"`
	Ingest     *goldIngest  `yaml:"ingest"`
	ExpAlerts  []ruleAlert  `yaml:"exp_alerts"`
	ExpBasis   *ruleBasis   `yaml:"exp_basis"`
	ExpAnnots  ruleAnnots   `yaml:"exp_annotations"`
	// MustNotConclude 列出该结论**不得**出现的字样（R4 口径边界专用）。
	MustNotConclude []string `yaml:"must_not_conclude"`
}

// ruleWindow 是一条规则用例所覆盖的近期窗口与基线窗口。
type ruleWindow struct {
	Days          int    `yaml:"days"`
	Start         string `yaml:"start"`
	End           string `yaml:"end"`
	BaselineStart string `yaml:"baseline_start"`
	BaselineEnd   string `yaml:"baseline_end"`
}

// ruleBasis 是「期望依据」的结构化形态：比 exp_annotations 更适合机器比对。
type ruleBasis struct {
	RuleID            string  `yaml:"rule_id"`
	Metric            string  `yaml:"metric"`
	BaselineAlgorithm string  `yaml:"baseline_algorithm"`
	Threshold         float64 `yaml:"threshold"`
	ThresholdLine     float64 `yaml:"threshold_line"`
	TrailingBelowDays int     `yaml:"trailing_below_days"`
	Basis             string  `yaml:"basis"`
}

type ruleAlert struct {
	Verdict         string  `yaml:"verdict"`
	BasisRule       string  `yaml:"basis_rule"`
	ExclusionReason string  `yaml:"exclusion_reason"`
	Reason          string  `yaml:"reason"`
	RecentAvg       float64 `yaml:"recent_avg"`
	BaselineAvg     float64 `yaml:"baseline_avg"`
	ThresholdLine   float64 `yaml:"threshold_line"`
}

type ruleAnnots struct {
	Basis   string `yaml:"basis"`
	RefCase string `yaml:"ref_case"`
}

// ---------------------------------------------------------------- 常量

// 负样本配额：与 spec.md「金标准与判定门槛」逐条对齐。
var negativeQuota = map[string]int{
	"exclude_transfer":    8,
	"exclude_repair":      6,
	"exclude_seasonal":    6,
	"exclude_observation": 4,
	"binding_ambiguous":   6,
	"dirty_or_missing":    6,
	"caliber_conflict":    4,
}

// R6 排除态：台账状态枚举与院内叫法的映射（厂商各写各的）。
var exclusionStatuses = map[string]bool{
	"调拨": true, "调拨在途": true, "transfer": true, "transferring": true,
	"返修": true, "维修中": true, "repairing": true,
	"季节性停用": true, "季节性停机": true, "seasonal": true,
}

var validVerdicts = map[string]bool{
	"idle": true, "not_idle": true, "insufficient_data": true,
	"ambiguous": true, "excluded": true, "rejected": true,
}

// ---------------------------------------------------------------- 载入

func loadCases(t *testing.T) []goldCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("cases.jsonl"))
	if err != nil {
		t.Fatalf("读 cases.jsonl 失败：%v", err)
	}
	var cases []goldCase
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var c goldCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("cases.jsonl 第 %d 行不是合法 JSON：%v", i+1, err)
		}
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		t.Fatal("cases.jsonl 是空的")
	}
	return cases
}

// ---------------------------------------------------------------- 用例集规模与配额

func TestCaseSetSizeAndQuota(t *testing.T) {
	cases := loadCases(t)
	if len(cases) != 80 {
		t.Fatalf("用例总数应为 80，实际 %d", len(cases))
	}

	negatives := 0
	byCategory := map[string]int{}
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.CaseID] {
			t.Errorf("用例 id 重复：%s", c.CaseID)
		}
		seen[c.CaseID] = true
		byCategory[c.Category]++
		if c.IsNegative {
			negatives++
		}
	}
	if negatives != 40 {
		t.Errorf("负样本应为 40 条，实际 %d 条（负样本占比须为 50%%）", negatives)
	}
	for cat, want := range negativeQuota {
		if got := byCategory[cat]; got != want {
			t.Errorf("用例族 %s 应有 %d 条，实际 %d 条", cat, want, got)
		}
	}
	if got := byCategory["idle_positive"]; got != 40 {
		t.Errorf("正样本（idle_positive）应有 40 条，实际 %d 条", got)
	}

	// id 连续 G001..G080
	for i, c := range cases {
		want := fmt.Sprintf("G%03d", i+1)
		if c.CaseID != want {
			t.Errorf("第 %d 条用例 id 应为 %s，实际 %s", i+1, want, c.CaseID)
		}
	}
}

func TestCaseFieldsComplete(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases {
		if c.DeviceCode == "" || c.AssetNo == "" {
			t.Errorf("%s 缺 device_code / asset_no", c.CaseID)
		}
		if !validVerdicts[c.Verdict] {
			t.Errorf("%s 的 expected_verdict 非法：%q", c.CaseID, c.Verdict)
		}
		if c.Basis == "" {
			t.Errorf("%s 缺 expected_basis（依据条款与阈值）", c.CaseID)
		}
		if c.Note == "" {
			t.Errorf("%s 缺 note（这条例外在防什么坑）", c.CaseID)
		}
		if len(c.Annotator) != 4 {
			t.Errorf("%s 的标注人应为主标 2 人 + 临床裁决 1 人 + 数据复核 1 人，实际 %d 人", c.CaseID, len(c.Annotator))
		}
		if c.Disagreement && c.AdjudicatedBy == "" {
			t.Errorf("%s 标记了分歧但没写裁定人", c.CaseID)
		}
		if c.AdjudicatedBy != "" && c.AdjudicatedBy != "设备科主管" {
			t.Errorf("%s 的裁定人应为设备科主管，实际 %q", c.CaseID, c.AdjudicatedBy)
		}
		// 判定结论与负样本标记必须一致：idle ⟺ 非负样本。
		if (c.Verdict == "idle") == c.IsNegative {
			t.Errorf("%s 的 expected_verdict=%q 与 is_negative=%v 互相矛盾", c.CaseID, c.Verdict, c.IsNegative)
		}
		// 排除态与不完备必须写清原因，便于界面分组显示。
		if c.Verdict == "excluded" && c.Reason == "" {
			t.Errorf("%s 判为 excluded 但没写排除原因", c.CaseID)
		}
		if c.Verdict == "insufficient_data" && c.Reason == "" {
			t.Errorf("%s 判为 insufficient_data 但没写不完备原因", c.CaseID)
		}
	}
}

// ---------------------------------------------------------------- 标注算术复算

// recompute 按 README 里写明的口径，从日用量复算判定数值。
type computed struct {
	RecentAvg     float64
	BaselineAvg   float64
	ThresholdLine float64
	TrailingBelow int
	CoverageDays  int
	HasRecent     bool
	// TrailingGap 尾部中断天数：贴着窗口末端的连续缺采样天数。
	//
	// 与 TrailingBelow 不是一回事：TrailingBelow 数的是「有数据但低于阈值线」
	// 的连续天数，TrailingGap 数的是「**没有数据**」的连续天数 —— 后者才
	// 说明采集侧停了。
	TrailingGap int
}

// tailGapLimitDays 尾部中断上限（与 internal/verdict 的 TailGapLimitDays
// 同一口径）。
//
// 这里刻意**不 import 判定内核**：金标准夹具要能独立复算，阈值口径写在
// 旁边是为了让两条实现互相对照，而不是让一条抄另一条。
const tailGapLimitDays = 3

func recompute(days int, threshold float64, algo string, recent, baseline []*float64, peers []goldPeer) computed {
	var c computed
	sum := 0.0
	observed := 0
	for _, v := range recent {
		if v == nil {
			continue
		}
		sum += *v
		observed++
	}
	c.CoverageDays = observed
	c.HasRecent = observed > 0
	if observed > 0 {
		c.RecentAvg = sum / float64(days)
	}
	if algo == "peer_median" {
		vals := make([]float64, 0, len(peers))
		for _, p := range peers {
			vals = append(vals, p.RecentAvg)
		}
		sort.Float64s(vals)
		if len(vals) > 0 {
			c.BaselineAvg = median(vals)
		}
	} else {
		bsum := 0.0
		bcount := 0
		for _, v := range baseline {
			if v == nil {
				continue
			}
			bsum += *v
			bcount++
		}
		if bcount > 0 {
			c.BaselineAvg = bsum / float64(days)
		}
	}
	c.ThresholdLine = c.BaselineAvg * threshold
	// 连续段：从窗口最后一天往前数，遇到缺采样或回到阈值线以上即中止。
	for i := len(recent) - 1; i >= 0; i-- {
		v := recent[i]
		if v == nil || *v >= c.ThresholdLine {
			break
		}
		c.TrailingBelow++
	}
	// 尾部中断：窗口末端连续多少天没有采样（缺采样 = 那天没有数据）。
	for i := len(recent) - 1; i >= 0; i-- {
		if recent[i] != nil {
			break
		}
		c.TrailingGap++
	}
	return c
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func closeEnough(a, b float64) bool { return math.Abs(a-b) <= 1e-4 }

func TestAnnotatedNumbersMatchData(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases {
		in := c.Input
		d := in.Daily
		if len(d.Recent) != in.Rule.WindowDays {
			t.Errorf("%s 的 recent 长度 %d 与窗口 %d 不符", c.CaseID, len(d.Recent), in.Rule.WindowDays)
			continue
		}
		if len(d.Baseline) != 0 && len(d.Baseline) != in.Rule.WindowDays {
			t.Errorf("%s 的 baseline 长度 %d 既不是 0 也不是窗口 %d", c.CaseID, len(d.Baseline), in.Rule.WindowDays)
			continue
		}
		got := recompute(in.Rule.WindowDays, in.Rule.Threshold, in.Rule.BaselineAlgo,
			d.Recent, d.Baseline, in.Peers)

		e := c.Expect
		if e.RecentAvg == -1 {
			// 结论下该数值不适用，只校验覆盖天数。
			if got.CoverageDays != e.CoverageDays {
				t.Errorf("%s 覆盖天数标注 %d，复算 %d", c.CaseID, e.CoverageDays, got.CoverageDays)
			}
			continue
		}
		if !closeEnough(got.RecentAvg, e.RecentAvg) {
			t.Errorf("%s 日均标注 %.4f，复算 %.4f（数据 %v）", c.CaseID, e.RecentAvg, got.RecentAvg, d.Recent)
		}
		if !closeEnough(got.BaselineAvg, e.BaselineAvg) {
			t.Errorf("%s 基线标注 %.4f，复算 %.4f", c.CaseID, e.BaselineAvg, got.BaselineAvg)
		}
		if !closeEnough(got.ThresholdLine, e.ThresholdLine) {
			t.Errorf("%s 阈值线标注 %.4f，复算 %.4f", c.CaseID, e.ThresholdLine, got.ThresholdLine)
		}
		if got.CoverageDays != e.CoverageDays {
			t.Errorf("%s 覆盖天数标注 %d，复算 %d", c.CaseID, e.CoverageDays, got.CoverageDays)
		}
		if e.TrailingBelow >= 0 && got.TrailingBelow != e.TrailingBelow {
			t.Errorf("%s 连续低于阈值线天数标注 %d，复算 %d（数据 %v）", c.CaseID, e.TrailingBelow, got.TrailingBelow, d.Recent)
		}
	}
}

func TestWindowFieldsMatchRule(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases {
		in := c.Input
		evalDay := mustDate(t, c.CaseID, in.EvalTime)
		if c.Window.Days != in.Rule.WindowDays {
			t.Errorf("%s 的 window.days=%d 与 rule.window_days=%d 不符", c.CaseID, c.Window.Days, in.Rule.WindowDays)
		}
		if c.Window.Start != in.Daily.RecentStart {
			t.Errorf("%s 的 window.start=%s 与 daily.recent_start=%s 不符", c.CaseID, c.Window.Start, in.Daily.RecentStart)
		}
		if c.Window.End != evalDay.Format("2006-01-02") {
			t.Errorf("%s 的 window.end=%s 与评估日 %s 不符", c.CaseID, c.Window.End, evalDay.Format("2006-01-02"))
		}
		wantBaselineEnd := evalDay.AddDate(0, 0, -in.Rule.WindowDays)
		wantBaselineStart := wantBaselineEnd.AddDate(0, 0, -(in.Rule.WindowDays - 1))
		if c.Window.BaselineEnd != wantBaselineEnd.Format("2006-01-02") ||
			c.Window.BaselineStart != wantBaselineStart.Format("2006-01-02") {
			t.Errorf("%s 的基线窗口标注 %s~%s，应为 %s~%s", c.CaseID,
				c.Window.BaselineStart, c.Window.BaselineEnd,
				wantBaselineStart.Format("2006-01-02"), wantBaselineEnd.Format("2006-01-02"))
		}
		if c.BaselineAlgo != in.Rule.BaselineAlgo {
			t.Errorf("%s 的 baseline_algorithm=%s 与 rule 里写的 %s 不符", c.CaseID, c.BaselineAlgo, in.Rule.BaselineAlgo)
		}
		if in.Rule.BaselineAlgo == "peer_median" && len(in.Peers) < 3 {
			t.Errorf("%s 用了同类基线但设备池只有 %d 台（池内不足时不得出基线）", c.CaseID, len(in.Peers))
		}
	}
}

// ---------------------------------------------------------------- 结论与数据自洽

func TestVerdictConsistentWithData(t *testing.T) {
	cases := loadCases(t)
	for _, c := range cases {
		in := c.Input
		rule := in.Rule
		got := recompute(rule.WindowDays, rule.Threshold, rule.BaselineAlgo,
			in.Daily.Recent, in.Daily.Baseline, in.Peers)
		excluded, exclReason := isExcluded(in.Ledger.Status, in.Ledger.InstallDate, in.EvalTime, rule.ObservationDays)
		dirtyRatio := 0.0
		if in.Ingest.TotalRows > 0 {
			dirtyRatio = float64(in.Ingest.DirtyRows) / float64(in.Ingest.TotalRows)
		}
		naiveIdle := got.HasRecent && got.RecentAvg < got.ThresholdLine &&
			(rule.ForDays == 0 || got.TrailingBelow >= rule.ForDays)

		switch c.Verdict {
		case "idle":
			if !naiveIdle {
				t.Errorf("%s 标为 idle，但按口径不成立（日均 %.4f 阈值线 %.4f 连续 %d 天 for=%d）",
					c.CaseID, got.RecentAvg, got.ThresholdLine, got.TrailingBelow, rule.ForDays)
			}
			if excluded {
				t.Errorf("%s 标为 idle，但落在 R6 排除态（%s）", c.CaseID, exclReason)
			}
			if in.Binding.Status != "resolved" {
				t.Errorf("%s 标为 idle，但绑定状态是 %s", c.CaseID, in.Binding.Status)
			}
			if got.CoverageDays < rule.MinCoverageDays {
				t.Errorf("%s 标为 idle，但覆盖天数 %d < 最低 %d", c.CaseID, got.CoverageDays, rule.MinCoverageDays)
			}
		case "not_idle":
			if naiveIdle {
				t.Errorf("%s 标为 not_idle，但按口径应成立 idle（日均 %.4f < 阈值线 %.4f，连续 %d 天 for=%d）",
					c.CaseID, got.RecentAvg, got.ThresholdLine, got.TrailingBelow, rule.ForDays)
			}
		case "excluded":
			if !excluded {
				t.Errorf("%s 标为 excluded，但状态 %s 不属排除态、观察期也够了", c.CaseID, in.Ledger.Status)
			}
			if c.Reason != exclReason {
				t.Errorf("%s 的排除原因标注 %q，复算为 %q", c.CaseID, c.Reason, exclReason)
			}
		case "ambiguous":
			if in.Binding.Status != "ambiguous" || len(in.Binding.Candidates) < 2 {
				t.Errorf("%s 标为 ambiguous，但绑定状态 %s、候选 %d 条", c.CaseID, in.Binding.Status, len(in.Binding.Candidates))
			}
		case "insufficient_data":
			insufficient := got.CoverageDays < rule.MinCoverageDays ||
				dirtyRatio > rule.DirtyRatioThreshold ||
				got.BaselineAvg == 0 ||
				in.Ingest.EncodingErrors > 0
			if !insufficient {
				t.Errorf("%s 标为 insufficient_data，但覆盖 %d/%d、脏行占比 %.4f、基线 %.4f、编码错误 %d 都不触发不完备",
					c.CaseID, got.CoverageDays, rule.MinCoverageDays, dirtyRatio, got.BaselineAvg, in.Ingest.EncodingErrors)
			}
		case "rejected":
			if in.Binding.Status != "unbound" {
				t.Errorf("%s 标为 rejected，但绑定状态是 %s", c.CaseID, in.Binding.Status)
			}
		default:
			t.Errorf("%s 的结论枚举未覆盖：%s", c.CaseID, c.Verdict)
		}
	}
}

// isExcluded 判断设备是否落在 R6 排除态，并给出排除原因。
func isExcluded(status, installDate, evalTime string, observationDays int) (bool, string) {
	if exclusionStatuses[status] {
		return true, exclusionReason(status)
	}
	inst := parseDate(installDate)
	eval := parseDate(evalTime)
	if !inst.IsZero() && !eval.IsZero() && observationDays > 0 {
		if eval.Sub(inst).Hours()/24 < float64(observationDays) {
			return true, "观察期未满"
		}
	}
	return false, ""
}

func exclusionReason(status string) string {
	switch status {
	case "调拨", "调拨在途", "transfer", "transferring":
		return "调拨在途"
	case "返修", "维修中", "repairing":
		return "返修停机"
	case "季节性停用", "季节性停机", "seasonal":
		return "季节性停用"
	}
	return status
}

func parseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		s = s[:10]
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func mustDate(t *testing.T, id, s string) time.Time {
	t.Helper()
	d := parseDate(s)
	if d.IsZero() {
		t.Fatalf("%s 的时间 %q 解析失败", id, s)
	}
	return d
}

// ---------------------------------------------------------------- 规则用例集

func TestRuleCaseSets(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("rules", "*.yaml"))
	if err != nil {
		t.Fatalf("读 rules 目录失败：%v", err)
	}
	// 四份规则用例集：R5 / R6 / R7 三类边界 + R1 / R2 / R4 口径边界。
	wantFiles := []string{
		"r1_r2_r4_scope.yaml",
		"r5_for_duration.yaml",
		"r6_exclusions.yaml",
		"r7_insufficient_data.yaml",
	}
	if len(files) != len(wantFiles) {
		t.Fatalf("规则用例集应有 %d 份（%v），实际 %d 份", len(wantFiles), wantFiles, len(files))
	}
	for _, want := range wantFiles {
		found := false
		for _, f := range files {
			if filepath.Base(f) == want {
				found = true
			}
		}
		if !found {
			t.Errorf("缺规则用例集文件：%s", want)
		}
	}
	cases := loadCases(t)
	known := map[string]bool{}
	for _, c := range cases {
		known[c.CaseID] = true
	}

	seen := map[string]bool{}
	total := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", f, err)
		}
		var rf ruleFile
		if err := yaml.Unmarshal(raw, &rf); err != nil {
			t.Fatalf("%s 不是合法 YAML：%v", f, err)
		}
		if rf.RuleSet == "" {
			t.Errorf("%s 缺 rule_set 声明", f)
		}
		if len(rf.Cases) < 6 {
			t.Errorf("%s 的用例数 %d 少于 6 条", f, len(rf.Cases))
		}
		for _, rc := range rf.Cases {
			total++
			if seen[rc.CaseID] {
				t.Errorf("规则用例 id 重复：%s", rc.CaseID)
			}
			seen[rc.CaseID] = true
			if rc.CaseID == "" || rc.EvalTime == "" || rc.GroupName == "" || rc.AlertName == "" || rc.DeviceCode == "" {
				t.Errorf("%s 的规则用例缺必填字段：case_id/eval_time/group_name/alertname/device_code", rc.CaseID)
			}
			if len(rc.ExpAlerts) == 0 {
				t.Errorf("%s 的规则用例缺 exp_alerts", rc.CaseID)
				continue
			}
			if rc.ExpAnnots.Basis == "" {
				t.Errorf("%s 的规则用例缺 exp_annotations.basis", rc.CaseID)
			}
			if rc.ExpAnnots.RefCase != "" && !known[rc.ExpAnnots.RefCase] {
				t.Errorf("%s 引用的 ref_case %s 在 cases.jsonl 里不存在", rc.CaseID, rc.ExpAnnots.RefCase)
			}
			checkRuleCase(t, rc)
		}
	}
	if total < 18 {
		t.Errorf("规则用例集合计 %d 条，少于 18 条", total)
	}
}

// TestRuleCaseWindowAndBasis 校验每条规则用例的 window 与 exp_basis 两段字段：
// 窗口起止必须与 daily / eval_time 自洽，依据里的阈值线与连续天数必须能被独立复算出来。
func TestRuleCaseWindowAndBasis(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("rules", "*.yaml"))
	if err != nil {
		t.Fatalf("读 rules 目录失败：%v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", f, err)
		}
		var rf ruleFile
		if err := yaml.Unmarshal(raw, &rf); err != nil {
			t.Fatalf("%s 不是合法 YAML：%v", f, err)
		}
		for _, rc := range rf.Cases {
			if rc.Window == nil {
				t.Errorf("%s 缺 window 字段", rc.CaseID)
				continue
			}
			evalDay := mustDate(t, rc.CaseID, rc.EvalTime)
			if rc.Window.Days != rc.Rule.WindowDays {
				t.Errorf("%s 的 window.days=%d 与 rule.window_days=%d 不符", rc.CaseID, rc.Window.Days, rc.Rule.WindowDays)
			}
			if rc.Window.Start != rc.Daily.RecentStart {
				t.Errorf("%s 的 window.start=%s 与 daily.recent_start=%s 不符", rc.CaseID, rc.Window.Start, rc.Daily.RecentStart)
			}
			if rc.Window.End != evalDay.Format("2006-01-02") {
				t.Errorf("%s 的 window.end=%s 与评估日 %s 不符", rc.CaseID, rc.Window.End, evalDay.Format("2006-01-02"))
			}
			if rc.Window.BaselineStart != rc.Daily.BaselineStart {
				t.Errorf("%s 的 window.baseline_start=%s 与 daily.baseline_start=%s 不符", rc.CaseID, rc.Window.BaselineStart, rc.Daily.BaselineStart)
			}
			wantBaseEnd := evalDay.AddDate(0, 0, -rc.Rule.WindowDays)
			if rc.Window.BaselineEnd != wantBaseEnd.Format("2006-01-02") {
				t.Errorf("%s 的 window.baseline_end=%s，应为 %s", rc.CaseID, rc.Window.BaselineEnd, wantBaseEnd.Format("2006-01-02"))
			}

			if rc.ExpBasis == nil {
				t.Errorf("%s 缺 exp_basis 字段", rc.CaseID)
				continue
			}
			if rc.ExpBasis.Basis == "" {
				t.Errorf("%s 的 exp_basis.basis 为空", rc.CaseID)
			}
			if rc.ExpBasis.RuleID != rc.ExpAlerts[0].BasisRule {
				t.Errorf("%s 的 exp_basis.rule_id=%q 与 exp_alerts[0].basis_rule=%q 不符", rc.CaseID, rc.ExpBasis.RuleID, rc.ExpAlerts[0].BasisRule)
			}
			if rc.ExpBasis.Metric != rc.Metric {
				t.Errorf("%s 的 exp_basis.metric=%q 与用例 metric=%q 不符", rc.CaseID, rc.ExpBasis.Metric, rc.Metric)
			}
			if rc.ExpBasis.BaselineAlgorithm != rc.Rule.BaselineAlgo {
				t.Errorf("%s 的 exp_basis.baseline_algorithm=%q 与 rule 里写的 %q 不符", rc.CaseID, rc.ExpBasis.BaselineAlgorithm, rc.Rule.BaselineAlgo)
			}
			if !closeEnough(rc.ExpBasis.Threshold, rc.Rule.Threshold) {
				t.Errorf("%s 的 exp_basis.threshold=%v 与 rule.threshold=%v 不符", rc.CaseID, rc.ExpBasis.Threshold, rc.Rule.Threshold)
			}
			// 依据里的阈值线与连续天数必须能被独立复算出来 —— 这是「依据可核对」的地基。
			got := recompute(rc.Rule.WindowDays, rc.Rule.Threshold, rc.Rule.BaselineAlgo,
				rc.Daily.Recent, rc.Daily.Baseline, rc.Peers)
			if !closeEnough(rc.ExpBasis.ThresholdLine, got.ThresholdLine) {
				t.Errorf("%s 的 exp_basis.threshold_line=%v，复算 %v", rc.CaseID, rc.ExpBasis.ThresholdLine, got.ThresholdLine)
			}
			if rc.ExpBasis.TrailingBelowDays != got.TrailingBelow {
				t.Errorf("%s 的 exp_basis.trailing_below_days=%d，复算 %d", rc.CaseID, rc.ExpBasis.TrailingBelowDays, got.TrailingBelow)
			}
			// 依据文本必须与 exp_annotations 的说明一致，避免两处口径各写各的。
			if rc.ExpBasis.Basis != rc.ExpAnnots.Basis {
				t.Errorf("%s 的 exp_basis.basis 与 exp_annotations.basis 不一致", rc.CaseID)
			}
		}
	}
}

// TestRuleCoveragePerRule 每条规则 R1–R7 至少被两条用例覆盖，覆盖不足的必须列出来。
// 覆盖口径：案例集 cases.jsonl 的 expected_basis 开头规则号 + 规则用例集的 exp_basis.rule_id。
func TestRuleCoveragePerRule(t *testing.T) {
	ruleIDs := []string{"R1", "R2", "R3", "R4", "R5", "R6", "R7"}
	covered := map[string]int{}
	for _, rid := range ruleIDs {
		covered[rid] = 0
	}
	for _, c := range loadCases(t) {
		rid := leadingRuleID(c.Basis)
		if rid == "" {
			t.Errorf("%s 的 expected_basis 没写清规则号（前缀须是 R1–R7）", c.CaseID)
			continue
		}
		covered[rid]++
	}
	files, err := filepath.Glob(filepath.Join("rules", "*.yaml"))
	if err != nil {
		t.Fatalf("读 rules 目录失败：%v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", f, err)
		}
		var rf ruleFile
		if err := yaml.Unmarshal(raw, &rf); err != nil {
			t.Fatalf("%s 不是合法 YAML：%v", f, err)
		}
		for _, rc := range rf.Cases {
			rid := ""
			if rc.ExpBasis != nil {
				rid = rc.ExpBasis.RuleID
			}
			if rid == "" {
				t.Errorf("%s 的 exp_basis.rule_id 为空", rc.CaseID)
				continue
			}
			covered[rid]++
		}
	}
	var uncovered []string
	for _, rid := range ruleIDs {
		if covered[rid] < 2 {
			uncovered = append(uncovered, fmt.Sprintf("%s（仅 %d 条）", rid, covered[rid]))
		}
	}
	if len(uncovered) > 0 {
		t.Errorf("以下规则覆盖不足 2 条：%s", strings.Join(uncovered, "、"))
	}
}

// leadingRuleID 取依据文本开头的规则号（R1–R7）。
func leadingRuleID(basis string) string {
	for _, rid := range []string{"R1", "R2", "R3", "R4", "R5", "R6", "R7"} {
		if strings.HasPrefix(basis, rid) {
			return rid
		}
	}
	return ""
}

// TestStressSetIsolatedFromGold 压力集与金标准**物理分开**，且压力集明写不参与通过判定。
// 这是「不许自证循环」的最后一道闸：金标准用例不得从压力集取数，压力集也不得带标签。
func TestStressSetIsolatedFromGold(t *testing.T) {
	stressReadme := filepath.Join("..", "stress", "README.md")
	raw, err := os.ReadFile(stressReadme)
	if err != nil {
		t.Fatalf("读 %s 失败：%v", stressReadme, err)
	}
	text := string(raw)
	if !strings.Contains(text, "不参与通过判定") {
		t.Errorf("%s 须明写「压力集不参与通过判定」", stressReadme)
	}
	// 金标准目录里不得出现指向压力集的引用（反向依赖会把压力集变成金标准的派生物）。
	err = filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.Contains(path, "..") {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(body), "stress/data") {
			t.Errorf("%s 引用了压力集数据目录：金标准不得从压力集取数", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历金标准目录失败：%v", err)
	}
}

// TestRuleCaseNoOverConclusion R4 口径边界：结论文本不得出现配置面 / 问责字样。
func TestRuleCaseNoOverConclusion(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("rules", "*.yaml"))
	if err != nil {
		t.Fatalf("读 rules 目录失败：%v", err)
	}
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", f, err)
		}
		var rf ruleFile
		if err := yaml.Unmarshal(raw, &rf); err != nil {
			t.Fatalf("%s 不是合法 YAML：%v", f, err)
		}
		for _, rc := range rf.Cases {
			if len(rc.MustNotConclude) == 0 {
				continue
			}
			checked++
			text := rc.ExpAnnots.Basis
			if rc.ExpBasis != nil {
				text += "\n" + rc.ExpBasis.Basis
			}
			for _, banned := range rc.MustNotConclude {
				if strings.Contains(text, banned) {
					t.Errorf("%s 的结论文本出现了禁用字样 %q", rc.CaseID, banned)
				}
			}
		}
	}
	if checked == 0 {
		t.Error("没有用例声明 must_not_conclude —— R4 口径边界没被钉住")
	}
}

// checkRuleCase 用同一套口径复算规则用例的期望值。
func checkRuleCase(t *testing.T, rc ruleCase) {
	t.Helper()
	rule := rc.Rule
	if rule.WindowDays <= 0 {
		t.Errorf("%s 缺 rule.window_days", rc.CaseID)
		return
	}
	got := recompute(rule.WindowDays, rule.Threshold, rule.BaselineAlgo,
		rc.Daily.Recent, rc.Daily.Baseline, rc.Peers)
	exp := rc.ExpAlerts[0]

	if exp.ThresholdLine != 0 && !closeEnough(got.ThresholdLine, exp.ThresholdLine) {
		t.Errorf("%s 阈值线期望 %.4f，复算 %.4f", rc.CaseID, exp.ThresholdLine, got.ThresholdLine)
	}
	if exp.BaselineAvg != 0 && !closeEnough(got.BaselineAvg, exp.BaselineAvg) {
		t.Errorf("%s 基线期望 %.4f，复算 %.4f", rc.CaseID, exp.BaselineAvg, got.BaselineAvg)
	}
	if exp.RecentAvg != 0 && !closeEnough(got.RecentAvg, exp.RecentAvg) {
		t.Errorf("%s 日均期望 %.4f，复算 %.4f", rc.CaseID, exp.RecentAvg, got.RecentAvg)
	}
	switch exp.Verdict {
	case "idle":
		if !(got.HasRecent && got.RecentAvg < got.ThresholdLine &&
			(rule.ForDays == 0 || got.TrailingBelow >= rule.ForDays)) {
			t.Errorf("%s 期望 idle，复算不成立（日均 %.4f 阈值线 %.4f 连续 %d 天 for=%d）",
				rc.CaseID, got.RecentAvg, got.ThresholdLine, got.TrailingBelow, rule.ForDays)
		}
	case "not_idle":
		if got.HasRecent && got.RecentAvg < got.ThresholdLine &&
			(rule.ForDays == 0 || got.TrailingBelow >= rule.ForDays) {
			t.Errorf("%s 期望 not_idle，复算却成立 idle", rc.CaseID)
		}
	case "excluded":
		excluded, _ := isExcluded(rc.Ledger.Status, rc.Ledger.InstallDate, rc.EvalTime, rule.ObservationDays)
		if !excluded {
			t.Errorf("%s 期望 excluded，但状态 %s 与观察期都不构成排除", rc.CaseID, rc.Ledger.Status)
		}
	case "insufficient_data":
		dirty := 0.0
		if rc.Ingest != nil && rc.Ingest.TotalRows > 0 {
			dirty = float64(rc.Ingest.DirtyRows) / float64(rc.Ingest.TotalRows)
		}
		// 触发条件有四条：覆盖不足 / 坏行超阈 / 基线为空 / 编码异常，
		// 外加「尾部中断」——采集停了就不是设备闲了，这一期判不了。
		if got.CoverageDays >= rule.MinCoverageDays && dirty <= rule.DirtyRatioThreshold &&
			got.BaselineAvg != 0 && (rc.Ingest == nil || rc.Ingest.EncodingErrors == 0) &&
			got.TrailingGap < tailGapLimitDays {
			t.Errorf("%s 期望 insufficient_data，但复算各条件都不触发", rc.CaseID)
		}
	case "ambiguous":
		if rc.Binding == nil || rc.Binding.Status != "ambiguous" || len(rc.Binding.Candidates) < 2 {
			t.Errorf("%s 期望 ambiguous，但绑定状态与候选数不符", rc.CaseID)
		}
	}
}
