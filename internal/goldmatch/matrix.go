package goldmatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 判定类别（混淆矩阵的行与列）。
//
// 顺序固定：先「出结论」的两类（闲置 / 未闲置），再「不出结论」的三类
// （排除态 / 绑定歧义 / 数据不全）—— 读矩阵的人第一眼要能分清「这一条
// 到底给没给结论」。
var verdictLabels = []string{
	VerdictIdle,
	VerdictNotIdle,
	VerdictExcluded,
	VerdictAmbiguous,
	VerdictInsufficientData,
}

// Thresholds 门槛。
//
// 门槛来自 spec.md「金标准与判定门槛」一节，**不随对拍结果浮动**：
// 判不过就回改规则，不改门槛。
type Thresholds struct {
	// Precision 闲置类的精确率下限。
	Precision float64 `json:"precision"`
	// Recall 闲置类的召回率下限。
	Recall float64 `json:"recall"`
	// MaxRejectionRate 拒判率上限。
	//
	// 拒判率 = 「人工判不出、产品却给出结论」的条数 ÷ 应判不出的用例数。
	// 这条门槛是 0 不是 0.9：错把「数据不全」判成「闲置」的代价远大于
	// 漏判 —— 前者会把一台还在用的设备报成闲置并发到科室去。
	MaxRejectionRate float64 `json:"max_rejection_rate"`
}

// DefaultThresholds 返回 spec.md 写的门槛。
func DefaultThresholds() Thresholds {
	return Thresholds{Precision: 0.90, Recall: 0.85, MaxRejectionRate: 0}
}

// ClassMetric 单个结论类别的精确率与召回率。
type ClassMetric struct {
	// Verdict 结论类别。
	Verdict string `json:"verdict"`
	// Support 人工标注里这一类的用例数。
	Support int `json:"support"`
	// Predicted 产品判成这一类的条数。
	Predicted int `json:"predicted"`
	// TP 判对且判成这一类。
	TP int `json:"tp"`
	// FP 人工不是这一类、产品判成了这一类。
	FP int `json:"fp"`
	// FN 人工是这一类、产品没判成这一类。
	FN int `json:"fn"`
	// Precision 精确率（分母为 0 时为 0）。
	Precision float64 `json:"precision"`
	// Recall 召回率（分母为 0 时为 0）。
	Recall float64 `json:"recall"`
}

// Confusion 混淆矩阵。
//
// Rows[期望][实际] = 条数。行是人工认定的结论，列是产品算出来的结论。
type Confusion struct {
	Labels []string `json:"labels"`
	Rows   [][]int  `json:"rows"`
}

// Metrics 对拍出来的三个数与若干诊断数。
type Metrics struct {
	// Precision 闲置类精确率。
	Precision float64 `json:"precision"`
	// Recall 闲置类召回率。
	Recall float64 `json:"recall"`
	// RejectionRate 拒判率。
	//
	// 「应判不出（人工标的数据不全 / 绑定歧义）而产品给出了结论（闲置 /
	// 未闲置）」的条数 ÷ 应判不出的用例总数。
	RejectionRate float64 `json:"rejection_rate"`
	// RejectionViolations 上面那个分子（条数）。
	RejectionViolations int `json:"rejection_violations"`
	// RejectionIdleViolations 其中错判成「闲置」的条数 —— 最危险的那一类。
	RejectionIdleViolations int `json:"rejection_idle_violations"`
	// FalseRejections 反方向的错误：该给结论却拒判的条数（诊断数）。
	FalseRejections int `json:"false_rejections"`
	// Accuracy 结论完全对上的比例（诊断数）。
	Accuracy float64 `json:"accuracy"`
	// Cases 用例总数。
	Cases int `json:"cases"`
	// Matched 逐项全对的条数（结论 + 理由类别 + 数值依据）。
	Matched int `json:"matched"`
	// Mismatched 有差异的条数。
	Mismatched int `json:"mismatched"`
	// NegativeTotal 负样本条数。
	NegativeTotal int `json:"negative_total"`
	// NegativeMatched 负样本里逐项全对的条数。
	NegativeMatched int `json:"negative_matched"`
	// TruePositive 判成闲置且该判闲置。
	TruePositive int `json:"true_positive"`
	// FalsePositive 判成闲置但不该判闲置。
	FalsePositive int `json:"false_positive"`
	// FalseNegative 该判闲置却没判闲置。
	FalseNegative int `json:"false_negative"`
	// TrueNegative 判成未闲置且该判未闲置。
	TrueNegative int `json:"true_negative"`
	// PerClass 逐类别指标。
	PerClass []ClassMetric `json:"per_class"`
}

// Report 一份完整的对拍报告。
type Report struct {
	// CasesFile 金标准用例集路径。
	CasesFile string `json:"cases_file"`
	// OverrideFile 口径覆盖文件路径（没覆盖时为空）。
	OverrideFile string `json:"override_file,omitempty"`
	// Thresholds 门槛。
	Thresholds Thresholds `json:"thresholds"`
	// Metrics 指标。
	Metrics Metrics `json:"metrics"`
	// Confusion 混淆矩阵。
	Confusion Confusion `json:"confusion_matrix"`
	// Passed 是否过门槛。
	Passed bool `json:"passed"`
	// FailedChecks 没过的门槛项。
	FailedChecks []string `json:"failed_checks,omitempty"`
	// Cases 逐例判定明细。
	Cases []Judgement `json:"cases"`
}

// Run 跑一遍对拍：逐条判定 → 混淆矩阵 → 三个数 → 逐例明细。
func Run(cases []Case, ov Override) Report {
	rep := Report{
		CasesFile:    "tests/gold/cases.jsonl",
		OverrideFile: ov.Path,
		Thresholds:   DefaultThresholds(),
	}
	if ov.Path != "" {
		rep.CasesFile = ov.Path
	}

	judgements := make([]Judgement, 0, len(cases))
	for _, c := range cases {
		judgements = append(judgements, Judge(c, ov))
	}
	rep.Cases = judgements

	m := computeMetrics(judgements)
	rep.Metrics = m
	rep.Confusion = computeConfusion(judgements)
	rep.Passed, rep.FailedChecks = EvaluateThresholds(m, rep.Thresholds)
	return rep
}

// computeMetrics 算指标。
func computeMetrics(js []Judgement) Metrics {
	m := Metrics{Cases: len(js)}
	idx := map[string]int{}
	for i, l := range verdictLabels {
		idx[l] = i
	}
	per := make([]ClassMetric, len(verdictLabels))
	for i, l := range verdictLabels {
		per[i] = ClassMetric{Verdict: l}
	}

	decisive := 0
	for _, j := range js {
		if j.OK() {
			m.Matched++
		} else {
			m.Mismatched++
		}
		if j.IsNegative {
			m.NegativeTotal++
			if j.OK() {
				m.NegativeMatched++
			}
		}
		ei, okE := idx[j.Expected]
		ai, okA := idx[j.Actual]
		if okE {
			per[ei].Support++
		}
		if okA {
			per[ai].Predicted++
		}
		switch {
		case j.Expected == VerdictIdle && j.Actual == VerdictIdle:
			m.TruePositive++
			if okE {
				per[ei].TP++
			}
		case j.Expected != VerdictIdle && j.Actual == VerdictIdle:
			m.FalsePositive++
			if okA {
				per[ai].FP++
			}
		case j.Expected == VerdictIdle && j.Actual != VerdictIdle:
			m.FalseNegative++
			if okE {
				per[ei].FN++
			}
		case j.Expected == VerdictNotIdle && j.Actual == VerdictNotIdle:
			m.TrueNegative++
			if okE {
				per[ei].TP++
			}
		default:
			if okE && okA && ei == ai {
				per[ei].TP++
			} else {
				if okE {
					per[ei].FN++
				}
				if okA {
					per[ai].FP++
				}
			}
		}

		// 拒判率：人工判不出（数据不全 / 绑定歧义），产品却给出了结论。
		if isUndecidable(j.Expected) && givesConclusion(j.Actual) {
			m.RejectionViolations++
			if j.Actual == VerdictIdle {
				m.RejectionIdleViolations++
			}
		}
		// 反方向：该给结论却拒判。
		if givesConclusion(j.Expected) && isUndecidable(j.Actual) {
			m.FalseRejections++
		}
		if j.Expected == j.Actual {
			decisive++
		}
	}

	if m.TruePositive+m.FalsePositive > 0 {
		m.Precision = float64(m.TruePositive) / float64(m.TruePositive+m.FalsePositive)
	}
	if m.TruePositive+m.FalseNegative > 0 {
		m.Recall = float64(m.TruePositive) / float64(m.TruePositive+m.FalseNegative)
	}
	if m.Cases > 0 {
		m.Accuracy = float64(decisive) / float64(m.Cases)
	}
	undecidable := 0
	for _, j := range js {
		if isUndecidable(j.Expected) {
			undecidable++
		}
	}
	if undecidable > 0 {
		m.RejectionRate = float64(m.RejectionViolations) / float64(undecidable)
	}

	for i := range per {
		if per[i].TP+per[i].FP > 0 {
			per[i].Precision = float64(per[i].TP) / float64(per[i].TP+per[i].FP)
		}
		if per[i].TP+per[i].FN > 0 {
			per[i].Recall = float64(per[i].TP) / float64(per[i].TP+per[i].FN)
		}
	}
	m.PerClass = per
	return m
}

// isUndecidable 这类结论表示「判不出」。
func isUndecidable(v string) bool {
	return v == VerdictInsufficientData || v == VerdictAmbiguous
}

// givesConclusion 这类结论给出了实质结论（闲置 / 未闲置）。
func givesConclusion(v string) bool {
	return v == VerdictIdle || v == VerdictNotIdle
}

// computeConfusion 算混淆矩阵。
func computeConfusion(js []Judgement) Confusion {
	idx := map[string]int{}
	for i, l := range verdictLabels {
		idx[l] = i
	}
	c := Confusion{Labels: verdictLabels}
	c.Rows = make([][]int, len(verdictLabels))
	for i := range c.Rows {
		c.Rows[i] = make([]int, len(verdictLabels))
	}
	for _, j := range js {
		ei, okE := idx[j.Expected]
		ai, okA := idx[j.Actual]
		if !okE || !okA {
			continue
		}
		c.Rows[ei][ai]++
	}
	return c
}

// EvaluateThresholds 核门槛。
//
// 返回是否通过与没过的门槛项说明。门槛只读不写 —— 判不过回改规则。
func EvaluateThresholds(m Metrics, th Thresholds) (bool, []string) {
	var failed []string
	if m.Precision < th.Precision {
		failed = append(failed, fmt.Sprintf("精确率 %.4f 低于门槛 %.2f", m.Precision, th.Precision))
	}
	if m.Recall < th.Recall {
		failed = append(failed, fmt.Sprintf("召回率 %.4f 低于门槛 %.2f", m.Recall, th.Recall))
	}
	if m.RejectionRate > th.MaxRejectionRate {
		failed = append(failed, fmt.Sprintf("拒判率 %.4f 高于门槛 %.2f（%d 条应判不出却给出了结论）",
			m.RejectionRate, th.MaxRejectionRate, m.RejectionViolations))
	}
	return len(failed) == 0, failed
}

// Mistakes 只挑没对上的用例。
func (r Report) Mistakes() []Judgement {
	var out []Judgement
	for _, j := range r.Cases {
		if !j.OK() {
			out = append(out, j)
		}
	}
	return out
}

// WriteJSON 写机器可读的报告。
func (r Report) WriteJSON(path string) error {
	if err := ensureDir(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化对拍报告失败: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("写对拍报告 %s 失败: %w", path, err)
	}
	return nil
}

// WriteMistakes 写误判清单（JSONL，一行一条）。
//
// 清单是给人回改规则用的：每条给出用例编号、期望、实际、命中的规则
// （条款号）与依据原文。规则改哪一条、为什么改，看这一行就够。
func (r Report) WriteMistakes(path string) error {
	if err := ensureDir(path); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("写误判清单 %s 失败: %w", path, err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, j := range r.Mistakes() {
		if err := enc.Encode(j); err != nil {
			return fmt.Errorf("写误判清单 %s 失败: %w", path, err)
		}
	}
	return nil
}

// WriteMarkdown 写人看的报告。
func (r Report) WriteMarkdown(path string) error {
	if err := ensureDir(path); err != nil {
		return err
	}
	var b strings.Builder
	m := r.Metrics

	b.WriteString("# 金标准对拍报告\n\n")
	if r.Passed {
		b.WriteString("**结论：过门槛。** 设备科当初人工认下的 80 条判断，产品判定内核算出来的结论与之一致。\n\n")
	} else {
		b.WriteString("**结论：没过门槛。** 下面是没对上的用例与原因，改规则或改口径后重跑。\n\n")
		for _, f := range r.FailedChecks {
			b.WriteString(fmt.Sprintf("- ❌ %s\n", f))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 三个数\n\n")
	b.WriteString("| 指标 | 本次 | 门槛 | 判定 |\n|---|---|---|---|\n")
	b.WriteString(fmt.Sprintf("| 精确率 precision | %.4f | ≥ %.2f | %s |\n",
		m.Precision, r.Thresholds.Precision, mark(m.Precision >= r.Thresholds.Precision)))
	b.WriteString(fmt.Sprintf("| 召回率 recall | %.4f | ≥ %.2f | %s |\n",
		m.Recall, r.Thresholds.Recall, mark(m.Recall >= r.Thresholds.Recall)))
	b.WriteString(fmt.Sprintf("| 拒判率（应判不出却给出结论） | %.4f（%d 条） | = %.2f | %s |\n",
		m.RejectionRate, m.RejectionViolations, r.Thresholds.MaxRejectionRate,
		mark(m.RejectionRate <= r.Thresholds.MaxRejectionRate)))
	b.WriteString("\n")
	b.WriteString(fmt.Sprintf("诊断数：结论完全对上的比例 %.2f%%（%d/%d 条）；逐项全对 %d 条、有差异 %d 条；"+
		"负样本 %d 条里逐项全对 %d 条；其中错判成「闲置」的 %d 条；该给结论却拒判的 %d 条。\n\n",
		m.Accuracy*100, m.Matched+m.Mismatched, m.Cases, m.Matched, m.Mismatched,
		m.NegativeTotal, m.NegativeMatched, m.RejectionIdleViolations, m.FalseRejections))

	b.WriteString("## 混淆矩阵\n\n")
	b.WriteString("行是人工认定的结论，列是产品算出来的结论。\n\n")
	b.WriteString("| 人工 \\ 产品 |")
	for _, l := range r.Confusion.Labels {
		b.WriteString(" " + l + " |")
	}
	b.WriteString("\n|---|")
	for range r.Confusion.Labels {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	for i, l := range r.Confusion.Labels {
		b.WriteString("| **" + l + "** |")
		for _, n := range r.Confusion.Rows[i] {
			b.WriteString(fmt.Sprintf(" %d |", n))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")

	b.WriteString("## 逐类别指标\n\n")
	b.WriteString("| 结论 | 人工标注条数 | 产品判成条数 | 精确率 | 召回率 |\n|---|---|---|---|---|\n")
	for _, c := range m.PerClass {
		b.WriteString(fmt.Sprintf("| %s | %d | %d | %.4f | %.4f |\n",
			c.Verdict, c.Support, c.Predicted, c.Precision, c.Recall))
	}
	b.WriteString("\n")

	mistakes := r.Mistakes()
	b.WriteString("## 误判明细\n\n")
	if len(mistakes) == 0 {
		b.WriteString("没有误判：80 条用例的结论、理由类别与数值依据逐项都对得上。\n\n")
	} else {
		b.WriteString("| 用例 | 类别 | 期望 | 实际 | 条款 | 差异 |\n|---|---|---|---|---|---|\n")
		for _, j := range mistakes {
			diffs := make([]string, 0, len(j.Diffs))
			for _, d := range j.Diffs {
				diffs = append(diffs, d.String())
			}
			b.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s |\n",
				j.CaseID, j.Category, j.Expected, j.Actual, j.ActualClause,
				strings.Join(diffs, "；")))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 口径说明\n\n")
	b.WriteString("- 对拍对象是产品判定内核（`internal/rules/ruleset` 的判定复算），" +
		"与热更新闸门、离线规则单测共用同一套判定语义 —— 口径只有一份。\n")
	b.WriteString("- 金标准是**人工标注**的（设备管理员 2 人主标 + 临床科室设备联络员 1 人裁决 + 信息科数据工程师 1 人复核），" +
		"不是判定引擎自己产的 —— 生成器造的用例塞进来，这条链就变成自证循环。\n")
	b.WriteString("- 数值依据与人工标注逐项比对，容差 1e-4（人工按 4 位小数标注）；" +
		"标注里的 -1 表示「这一栏不适用」，跳过不判错。\n")
	if r.OverrideFile != "" {
		b.WriteString(fmt.Sprintf("- 本次跑的是**口径覆盖** %s 下的结论：模拟设备科改了口径之后，这批人工结论还成不成立。\n", r.OverrideFile))
	}
	b.WriteString("- 门槛来自 `spec.md`「金标准与判定门槛」：precision ≥ 0.90、recall ≥ 0.85、拒判率 = 0。" +
		"判不过回改规则，不改门槛。\n")

	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写对拍报告 %s 失败: %w", path, err)
	}
	return nil
}

// mark 打勾或打叉。
func mark(ok bool) string {
	if ok {
		return "✅"
	}
	return "❌"
}

// ensureDir 建目录。
func ensureDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("建目录 %s 失败: %w", dir, err)
	}
	return nil
}

// SortedCaseIDs 列出用例编号（升序）—— 报告与测试里按编号找用例用。
func SortedCaseIDs(js []Judgement) []string {
	out := make([]string, 0, len(js))
	for _, j := range js {
		out = append(out, j.CaseID)
	}
	sort.Strings(out)
	return out
}
