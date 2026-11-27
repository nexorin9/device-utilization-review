// Package goldmatch 是金标准对拍器。
//
// 「先证明判得对，再把界面做漂亮」—— 这一层回答的是一个很具体的问题：
// 设备科当初人工认下的那 80 条判断，产品现在算出来的是不是同一批结论。
//
// 对拍的对象是**产品判定内核**（internal/rules/ruleset 的判定复算），
// 不是另写一份算法。同一套判定语义现在有三处校验在用：
//
//	热更新闸门（internal/rules/ruleset/hotreload.go）—— 换口径前复核
//	离线规则单测（internal/rulecheck）—— 逐条 pass / fail
//	金标准对拍（本包）—— 与人工标注逐条对拍，产出混淆矩阵
//
// 三处跑的是同一个内核，口径只有一份。换个地方写一份「差不多」的算法，
// 就是在给自己判卷。
//
// **金标准是人工标的，不是判定引擎自己产的**（tests/gold/README.md 写明
// 了标注人、裁决方式与防泄漏约定）。这一层因此是「产品 → 人工」方向的
// 检查：如果哪天有人拿生成器造一批用例塞进来，这条链就变成自证循环，
// 整套门槛失去意义。
package goldmatch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// 判定结论（与 internal/verdict 的结论同名同义）。
const (
	VerdictIdle             = "idle"              // 闲置嫌疑
	VerdictNotIdle          = "not_idle"          // 使用强度正常
	VerdictExcluded         = "excluded"          // 排除态（这一期不判）
	VerdictAmbiguous        = "ambiguous"         // 绑定歧义，裁决前不并入
	VerdictInsufficientData = "insufficient_data" // 数据不全，不出闲置结论
)

// 人工标注的「不适用」哨兵值。
//
// 金标准里有些数字对某类结论没有意义（歧义用例压根没有日均可比），
// 标注时写 -1 表示「这一栏不适用」，对拍时跳过这几栏，不当成「算错了」。
const NotApplicable = -1

// Case 一条人工标注用例（tests/gold/cases.jsonl 的一行）。
type Case struct {
	// CaseID 用例编号（G001–G080）。
	CaseID string `json:"case_id"`
	// Category 负样本类别（idle_positive / exclude_transfer / …）。
	Category string `json:"category"`
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// Window 判定窗口（近期 + 基线，等长紧邻）。
	Window Window `json:"window"`
	// BaselineAlgorithm 这条用例选定的基线算法。
	BaselineAlgorithm string `json:"baseline_algorithm"`
	// IsNegative 是否负样本（应判不出 / 应拒绝 / 应判错）。
	IsNegative bool `json:"is_negative"`
	// ExpectedVerdict 人工认定的结论。
	ExpectedVerdict string `json:"expected_verdict"`
	// ExpectedReason 人工认定的理由（归类后与产品给的理由对照）。
	ExpectedReason string `json:"expected_reason"`
	// ExpectedBasis 人工认定的依据原文（条款 + 数值 + 口径）。
	ExpectedBasis string `json:"expected_basis"`
	// Expect 人工算出来的数值（独立标注，不来自判定引擎）。
	Expect Expect `json:"expect"`
	// Input 这条用例的全部输入（规则口径 + 台账 + 绑定 + 日序列 + 采集质量）。
	Input Input `json:"input"`
	// Annotator 标注人。
	Annotator []string `json:"annotator"`
	// Disagreement 标注时是否有分歧。
	Disagreement bool `json:"disagreement"`
	// AdjudicatedBy 分歧的裁定人。
	AdjudicatedBy string `json:"adjudicated_by"`
	// Note 标注说明。
	Note string `json:"note"`
}

// Window 一条用例覆盖的窗口。
type Window struct {
	Days          int    `json:"days"`
	Start         string `json:"start"`
	End           string `json:"end"`
	BaselineStart string `json:"baseline_start"`
	BaselineEnd   string `json:"baseline_end"`
}

// Expect 人工算出来的数值。
type Expect struct {
	RecentAvg        float64 `json:"recent_avg"`
	BaselineAvg      float64 `json:"baseline_avg"`
	ThresholdLine    float64 `json:"threshold_line"`
	TrailingBelowDay int     `json:"trailing_below_days"`
	CoverageDays     int     `json:"coverage_days"`
}

// Input 一条用例的全部输入。
type Input struct {
	EvalTime string  `json:"eval_time"`
	Rule     Rule    `json:"rule"`
	Ledger   Ledger  `json:"ledger"`
	Binding  Binding `json:"binding"`
	Daily    Daily   `json:"daily"`
	Ingest   Ingest  `json:"ingest"`
	Peers    []Peer  `json:"peers"`
}

// Rule 这条用例选定的判定口径。
type Rule struct {
	Metric            string  `json:"metric"`
	WindowDays        int     `json:"window_days"`
	Threshold         float64 `json:"threshold"`
	ForDays           int     `json:"for_days"`
	BaselineAlgorithm string  `json:"baseline_algorithm"`
	MinCoverageDays   int     `json:"min_coverage_days"`
	DirtyRatioThresh  float64 `json:"dirty_ratio_threshold"`
	ObservationDays   int     `json:"observation_days"`
}

// Ledger 用例里的台账快照。
type Ledger struct {
	AssetNo      string   `json:"asset_no"`
	Name         string   `json:"name"`
	Model        string   `json:"model"`
	DeptCode     string   `json:"dept_code"`
	Status       string   `json:"status"`
	PurchaseDate string   `json:"purchase_date"`
	InstallDate  string   `json:"install_date"`
	Aliases      []string `json:"aliases"`
}

// Binding 用例里的实体绑定快照。
type Binding struct {
	Status     string   `json:"status"`
	Source     string   `json:"source"`
	Candidates []string `json:"candidates"`
}

// Daily 用例里的日用量序列（null = 那天没有流水）。
type Daily struct {
	RecentStart   string     `json:"recent_start"`
	Recent        []*float64 `json:"recent"`
	BaselineStart string     `json:"baseline_start"`
	Baseline      []*float64 `json:"baseline"`
}

// Ingest 用例里的采集质量。
type Ingest struct {
	DirtyRows      int `json:"dirty_rows"`
	TotalRows      int `json:"total_rows"`
	EncodingErrors int `json:"encoding_errors"`
}

// Peer 用例里的同类设备池参照设备。
type Peer struct {
	AssetNo   string  `json:"asset_no"`
	Model     string  `json:"model"`
	DeptCode  string  `json:"dept_code"`
	RecentAvg float64 `json:"recent_avg"`
}

// LoadCases 读金标准用例集（JSONL，一行一条）。
//
// 读的时候当场做几项硬校验 —— 用例集本身坏了，后面的混淆矩阵就是在给
// 一批坏数据算漂亮数字：
//
//	用例编号不能为空、不能重复
//	期望结论必须在已知结论集合里
//	规则口径必须写全（窗口天数、阈值、基线算法）
func LoadCases(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读金标准用例集 %s 失败: %w", path, err)
	}
	defer f.Close()

	var cases []Case
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<22)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var c Case
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			return nil, fmt.Errorf("金标准用例集 %s 第 %d 行不是合法 JSON: %w", path, line, err)
		}
		if err := validateCase(c, path, line); err != nil {
			return nil, err
		}
		if seen[c.CaseID] {
			return nil, fmt.Errorf("金标准用例集 %s 第 %d 行的用例编号 %s 重复", path, line, c.CaseID)
		}
		seen[c.CaseID] = true
		cases = append(cases, c)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读金标准用例集 %s 失败: %w", path, err)
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("金标准用例集 %s 里一条用例都没有", path)
	}
	return cases, nil
}

// validateCase 校验一条用例本身是否站得住。
func validateCase(c Case, path string, line int) error {
	where := fmt.Sprintf("%s 第 %d 行", path, line)
	if strings.TrimSpace(c.CaseID) == "" {
		return fmt.Errorf("%s 的用例缺 case_id：对拍报告要能点名是哪一条用例没过", where)
	}
	switch c.ExpectedVerdict {
	case VerdictIdle, VerdictNotIdle, VerdictExcluded, VerdictAmbiguous, VerdictInsufficientData:
	default:
		return fmt.Errorf("%s 的用例 %s 的期望结论 %q 不在已知结论集合里", where, c.CaseID, c.ExpectedVerdict)
	}
	if c.Input.Rule.WindowDays <= 0 {
		return fmt.Errorf("%s 的用例 %s 没写窗口天数", where, c.CaseID)
	}
	if c.Input.Rule.Threshold <= 0 || c.Input.Rule.Threshold > 1 {
		return fmt.Errorf("%s 的用例 %s 的阈值 %v 不在 (0,1] 区间", where, c.CaseID, c.Input.Rule.Threshold)
	}
	if strings.TrimSpace(c.Input.Rule.BaselineAlgorithm) == "" {
		return fmt.Errorf("%s 的用例 %s 没写基线算法", where, c.CaseID)
	}
	return nil
}
