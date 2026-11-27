package goldmatch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 金标准对拍器的自测。
//
// 守的是三条纪律：
//
//  1. **随包金标准要对得上**：80 条人工标注逐条跑一遍，结论、理由类别、
//     数值依据都得对得上；precision / recall / 拒判率三个数达标。
//  2. **口径改坏了要被抓出来**：故意把一条规则的阈值改错，误判清单必须
//     抓到那一条，门槛判定必须失败 —— 门槛是设备科定的，不能因为结果
//     不好看就松。
//  3. **用例集坏了要报错**：缺编号、编号重复、结论不认、口径没写全，
//     都要当场报错，不能拿一批坏数据算出一张漂亮的混淆矩阵。

// shippedCases 随包发布的金标准用例集。
func shippedCases(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "tests", "gold", "cases.jsonl")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("找不到随包金标准用例集 %s: %v", p, err)
	}
	return p
}

// loadShipped 读随包金标准。
func loadShipped(t *testing.T) []Case {
	t.Helper()
	cases, err := LoadCases(shippedCases(t))
	if err != nil {
		t.Fatalf("读随包金标准失败: %v", err)
	}
	return cases
}

// TestShippedGoldSetLoads 用例集本身站得住：80 条、负样本占一半、编号连号。
func TestShippedGoldSetLoads(t *testing.T) {
	cases := loadShipped(t)
	if len(cases) != 80 {
		t.Fatalf("金标准用例数 = %d，期望 80", len(cases))
	}
	neg := 0
	for _, c := range cases {
		if c.IsNegative {
			neg++
		}
	}
	if neg != 40 {
		t.Fatalf("负样本数 = %d，期望 40（占比 50%%）", neg)
	}
	// 负样本七族要在册：调拨在途 / 返修停机 / 季节性停用 / 观察期未满 /
	// 绑定歧义 / 缺列脏行编码异常 / 口径不同结论相反。
	want := map[string]int{
		"exclude_transfer": 8, "exclude_repair": 6, "exclude_seasonal": 6,
		"exclude_observation": 4, "binding_ambiguous": 6,
		"dirty_or_missing": 6, "caliber_conflict": 4,
	}
	got := map[string]int{}
	for _, c := range cases {
		got[c.Category]++
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("负样本类别 %s 有 %d 条，期望 %d 条", k, got[k], v)
		}
	}
}

// TestShippedGoldSetFullyMatched 逐条对拍：80 条全部对上。
//
// 这一条是「先证明判得对」的地基。产品判定内核算出来的结论、理由类别、
// 数值依据，要跟设备科人工认下的那批一模一样。
func TestShippedGoldSetFullyMatched(t *testing.T) {
	cases := loadShipped(t)
	rep := Run(cases, Override{})

	if rep.Metrics.Matched != 80 || rep.Metrics.Mismatched != 0 {
		for _, j := range rep.Mistakes() {
			t.Errorf("用例 %s 对不上：%s", j.CaseID, diffsText(j))
		}
		t.Fatalf("逐项全对 %d 条、有差异 %d 条，期望 80 / 0",
			rep.Metrics.Matched, rep.Metrics.Mismatched)
	}
	if !rep.Passed {
		t.Fatalf("没过门槛: %v", rep.FailedChecks)
	}
}

// TestGoldMetricsMeetThresholds 三个数达标：precision / recall / 拒判率。
//
// 三个数都要**真的算出来**，不是写死的常量 —— 断言它们与混淆矩阵
// 对得上，防止报告里的数与矩阵不一致。
func TestGoldMetricsMeetThresholds(t *testing.T) {
	cases := loadShipped(t)
	rep := Run(cases, Override{})
	m := rep.Metrics

	if m.Precision < DefaultThresholds().Precision {
		t.Errorf("precision = %.4f，低于门槛 %.2f", m.Precision, DefaultThresholds().Precision)
	}
	if m.Recall < DefaultThresholds().Recall {
		t.Errorf("recall = %.4f，低于门槛 %.2f", m.Recall, DefaultThresholds().Recall)
	}
	if m.RejectionRate > DefaultThresholds().MaxRejectionRate {
		t.Errorf("拒判率 = %.4f（%d 条），高于门槛 %.2f",
			m.RejectionRate, m.RejectionViolations, DefaultThresholds().MaxRejectionRate)
	}
	if m.RejectionViolations != 0 {
		t.Errorf("拒判条数 = %d，错把「数据不全」判成「闲置」的条数必须为 0", m.RejectionViolations)
	}

	// 三个数与混淆矩阵必须自洽。
	tp := rep.Confusion.Rows[indexOf(VerdictIdle)][indexOf(VerdictIdle)]
	fp := 0
	for i, l := range rep.Confusion.Labels {
		if l == VerdictIdle {
			continue
		}
		fp += rep.Confusion.Rows[i][indexOf(VerdictIdle)]
	}
	fn := 0
	for i, l := range rep.Confusion.Labels {
		if l == VerdictIdle {
			continue
		}
		fn += rep.Confusion.Rows[indexOf(VerdictIdle)][i]
	}
	if tp != m.TruePositive {
		t.Errorf("矩阵里的真阳性 %d 与指标里的 %d 不一致", tp, m.TruePositive)
	}
	if fp != m.FalsePositive || fn != m.FalseNegative {
		t.Errorf("矩阵推出来的 FP/FN = %d/%d 与指标里的 %d/%d 不一致",
			fp, fn, m.FalsePositive, m.FalseNegative)
	}
	if m.Accuracy != 1.0 {
		t.Errorf("结论完全对上的比例 = %.4f，期望 1", m.Accuracy)
	}
}

// TestBrokenThresholdCaughtByMistakeList 口径改坏了，误判清单要抓到。
//
// 这是对拍器的自检：把一条规则的阈值改错，那些原本该判闲置的用例会翻成
// 「未闲置」（阈值调低 → 门槛线抬高 → 掉得不够多就不算闲置），原本该判
// 未闲置的用例会翻成「闲置」。误判清单必须逐条列出来，门槛判定必须失败。
//
// 判据三条：清单里有这些用例；清单给出期望与实际；结论数从 80 掉下来。
func TestBrokenThresholdCaughtByMistakeList(t *testing.T) {
	cases := loadShipped(t)

	// 场景一：把 G007 的阈值从 0.3 调到 0.05（调低）。
	//
	// G007：近期日均 2.0000、基线 20.0000 —— 掉到基线的 10%。按 0.3 的
	// 口径（阈值线 6.0）判闲置；按 0.05 的口径（阈值线 1.0）就掉得不够多，
	// 结论翻成「未闲置」。
	lowered := 0.05
	ov := Override{Cases: map[string]RuleOverride{
		"G007": {Threshold: &lowered},
	}}
	rep := Run(cases, ov)

	hit := findJudgement(t, rep, "G007")
	if hit.Expected != VerdictIdle {
		t.Errorf("误判清单里 G007 的期望 = %s，期望 %s", hit.Expected, VerdictIdle)
	}
	if hit.Actual != VerdictNotIdle {
		t.Errorf("误判清单里 G007 的实际结论 = %s，期望翻成 %s —— 阈值改错了却没翻，判据没起作用",
			hit.Actual, VerdictNotIdle)
	}
	// 差异要落到字段：不能只说一句「没过」。
	found := false
	for _, d := range hit.Diffs {
		if d.Field == "verdict" {
			found = true
			if d.Expected != VerdictIdle {
				t.Errorf("差异字段里期望值 = %s，期望 %s", d.Expected, VerdictIdle)
			}
		}
	}
	if !found {
		t.Errorf("误判清单里 G007 没有 verdict 字段的差异")
	}

	// 门槛判定：单条用例改坏只影响一条，指标还够门槛 —— 这一档不要求门槛
	// 失败，要求的是**误判清单抓到了它**（上面已断言）。
	if rep.Metrics.Mismatched != 1 {
		t.Errorf("改坏一条阈值后有差异 %d 条，期望 1 条", rep.Metrics.Mismatched)
	}

	// 场景二：把 G078 的阈值从 0.3 调到 1.5（调高）—— 该判未闲置的翻成
	// 闲置。这是最危险的方向：多报一条闲置，就要给科室派一张工单。
	raised := 1.5
	ov2 := Override{Cases: map[string]RuleOverride{
		"G078": {Threshold: &raised},
	}}
	rep2 := Run(cases, ov2)
	hit2 := findJudgement(t, rep2, "G078")
	if hit2.Expected != VerdictNotIdle || hit2.Actual != VerdictIdle {
		t.Errorf("G078：期望 %s 实际 %s，期望翻成 %s", hit2.Expected, hit2.Actual, VerdictIdle)
	}
	if rep2.Metrics.FalsePositive != 1 {
		t.Errorf("假阳性数 = %d，期望 1", rep2.Metrics.FalsePositive)
	}
	if rep2.Metrics.Precision >= 1.0 {
		t.Errorf("精确率 = %.4f，多报一条闲置后它应当掉下来", rep2.Metrics.Precision)
	}
}

// TestBrokenCaliberBreaksGate 口径整体改坏，门槛判定必须失败。
//
// 单条用例改坏只让一条结论翻，指标还够门槛 —— 这是对的，改一条阈值本来
// 就该只影响一条。真正要把门槛拉下来的是**整版口径**改坏：设备科把阈值
// 从 0.3 调到 0.02（一台设备要掉到基线的 2% 才算闲置），一批闲置结论就
// 翻成了「未闲置」。这时候对拍器必须判失败，不能因为「精确率还是 1.0」
// 就放行 —— 漏判同样是错。
func TestBrokenCaliberBreaksGate(t *testing.T) {
	cases := loadShipped(t)

	broken := 0.02
	rep := Run(cases, Override{Defaults: RuleOverride{Threshold: &broken}})

	if rep.Passed {
		t.Fatalf("整版阈值改坏了却判过门槛（precision %.4f / recall %.4f）",
			rep.Metrics.Precision, rep.Metrics.Recall)
	}
	if rep.Metrics.Recall >= DefaultThresholds().Recall {
		t.Errorf("召回率 = %.4f，整版阈值改坏后它应当掉到门槛 %.2f 以下",
			rep.Metrics.Recall, DefaultThresholds().Recall)
	}
	if len(rep.FailedChecks) == 0 {
		t.Fatal("没过门槛但没给出没过哪一项的说明")
	}
	if len(rep.Mistakes()) == 0 {
		t.Fatal("没过门槛却一条误判都没列出来")
	}
	// 误判清单里的每一条都要能直接指导回改：给出用例编号与差异字段。
	for _, j := range rep.Mistakes() {
		if j.CaseID == "" {
			t.Error("误判清单里有一条没有用例编号")
		}
		if len(j.Diffs) == 0 {
			t.Errorf("误判清单里的 %s 没有差异字段", j.CaseID)
		}
	}
}

// findJudgement 在误判清单里找一条用例。
func findJudgement(t *testing.T, rep Report, caseID string) Judgement {
	t.Helper()
	for _, j := range rep.Mistakes() {
		if j.CaseID == caseID {
			return j
		}
	}
	t.Fatalf("误判清单里没有用例 %s", caseID)
	return Judgement{}
}

// TestRejectionRateCountsFalseIdleOnIncomplete 拒判率只认「该判不出却给了结论」。
//
// 拒判率的口径要钉死：人工标的数据不全 / 绑定歧义（应判不出）而产品给
// 出了闲置或未闲置（给了结论），才算违规。反方向（该给结论却拒判）另
// 计，不混进同一个数。
func TestRejectionRateCountsFalseIdleOnIncomplete(t *testing.T) {
	js := []Judgement{
		{Expected: VerdictInsufficientData, Actual: VerdictIdle, CaseID: "X1"},
		{Expected: VerdictAmbiguous, Actual: VerdictNotIdle, CaseID: "X2"},
		{Expected: VerdictInsufficientData, Actual: VerdictInsufficientData, CaseID: "X3"},
		{Expected: VerdictAmbiguous, Actual: VerdictAmbiguous, CaseID: "X4"},
		{Expected: VerdictIdle, Actual: VerdictInsufficientData, CaseID: "X5"},
		{Expected: VerdictIdle, Actual: VerdictIdle, CaseID: "X6"},
	}
	m := computeMetrics(js)
	if m.RejectionViolations != 2 {
		t.Errorf("拒判条数 = %d，期望 2", m.RejectionViolations)
	}
	if m.RejectionIdleViolations != 1 {
		t.Errorf("错判成闲置的条数 = %d，期望 1", m.RejectionIdleViolations)
	}
	if m.FalseRejections != 1 {
		t.Errorf("该给结论却拒判的条数 = %d，期望 1", m.FalseRejections)
	}
	// 分母 = 应判不出的用例数（X1–X4 共 4 条）。
	if want := 0.5; m.RejectionRate != want {
		t.Errorf("拒判率 = %.4f，期望 %.4f", m.RejectionRate, want)
	}
}

// TestEvaluateThresholdsGate 门槛判定：三条各自不过都要被抓出来。
func TestEvaluateThresholdsGate(t *testing.T) {
	th := DefaultThresholds()
	ok, failed := EvaluateThresholds(Metrics{
		Precision: 0.95, Recall: 0.90, RejectionRate: 0,
	}, th)
	if !ok || len(failed) != 0 {
		t.Fatalf("三条都达标却判没过: %v", failed)
	}

	ok, failed = EvaluateThresholds(Metrics{Precision: 0.50, Recall: 0.90, RejectionRate: 0}, th)
	if ok || len(failed) != 1 {
		t.Fatalf("精确率不达标却判过了: %v", failed)
	}
	if !strings.Contains(failed[0], "精确率") {
		t.Errorf("没过说明没点名精确率: %s", failed[0])
	}

	ok, failed = EvaluateThresholds(Metrics{Precision: 0.95, Recall: 0.10, RejectionRate: 0}, th)
	if ok || len(failed) != 1 {
		t.Fatalf("召回率不达标却判过了: %v", failed)
	}

	ok, failed = EvaluateThresholds(Metrics{Precision: 0.95, Recall: 0.90, RejectionRate: 0.25}, th)
	if ok || len(failed) != 1 {
		t.Fatalf("拒判率不达标却判过了: %v", failed)
	}
	if !strings.Contains(failed[0], "拒判率") {
		t.Errorf("没过说明没点名拒判率: %s", failed[0])
	}
}

// TestCategoryMapping 理由归类：人工措辞与产品措辞归到同一类。
func TestCategoryMapping(t *testing.T) {
	cases := []struct{ in, want string }{
		{"采集缺口：近 14 天仅 5 天有流水，低于最低覆盖 12 天", CategoryGap},
		{"采集缺口：近 14 天仅 5 天有流水（覆盖 5/14 < 最低覆盖 12 天）", CategoryGap},
		{"脏行超阈：脏行占比 29.17%（7/24）超过阈值 25.00%", CategoryDirty},
		{"脏行占比 0.2917 超过上限 0.2500，数据不全", CategoryDirty},
		{"编码异常：GB18030 非法字节导致 8 行未解码", CategoryEncoding},
		{"编码错误 8 条，数据不全", CategoryEncoding},
		{"基线无有效使用量：同期基线窗口无流水，基线 0.0000", CategoryNoBaseline},
		{"基线无有效使用量", CategoryNoBaseline},
		{"绑定歧义未决：命中 2 条候选", CategoryAmbiguous},
		{"绑定歧义未决：厂商编号命中 2 条台账候选（ZC-1 / ZC-2），裁决前不并入任何设备", CategoryAmbiguous},
		{"调拨在途", CategoryTransfer},
		{"返修停机", CategoryRepairing},
		{"季节性停用", CategorySeasonal},
		{"观察期未满", CategoryObservation},
		{"", CategoryUnclassified},
		{"for=7 未满足：截止评估时点连续低于阈值线 6 天 < 7 天", CategoryUnclassified},
	}
	for _, c := range cases {
		if got := CategoryOf(c.in); got != c.want {
			t.Errorf("CategoryOf(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestClauseMapping 条款号：人工依据与产品结论归到同一个 R 号。
func TestClauseMapping(t *testing.T) {
	if got := ClauseOfBasis("R5 闲置判定：近14天日均 0.0000 < …"); got != "R5" {
		t.Errorf("从依据原文取条款号 = %q，期望 R5", got)
	}
	if got := ClauseOfBasis("R6 排除态：台账 status=调拨…"); got != "R6" {
		t.Errorf("从依据原文取条款号 = %q，期望 R6", got)
	}
	if got := ClauseOf(VerdictIdle); got != "R5" {
		t.Errorf("闲置结论的条款号 = %q，期望 R5", got)
	}
	if got := ClauseOf(VerdictExcluded); got != "R6" {
		t.Errorf("排除态的条款号 = %q，期望 R6", got)
	}
	if got := ClauseOf(VerdictAmbiguous); got != "R3" {
		t.Errorf("歧义的条款号 = %q，期望 R3", got)
	}
	if got := ClauseOf(VerdictInsufficientData); got != "R7" {
		t.Errorf("数据不全的条款号 = %q，期望 R7", got)
	}
}

// TestOverrideApplies 口径覆盖：默认值与单条覆盖都要生效。
func TestOverrideApplies(t *testing.T) {
	c := Case{CaseID: "G001"}
	c.Input.Rule.Threshold = 0.3
	c.Input.Rule.ForDays = 7
	c.Input.Rule.MinCoverageDays = 12

	thr := 0.5
	fd := 3
	ov := Override{
		Defaults: RuleOverride{Threshold: &thr},
		Cases:    map[string]RuleOverride{"G001": {ForDays: &fd}},
	}
	got := ov.Apply(c)
	if got.Input.Rule.Threshold != 0.5 {
		t.Errorf("默认覆盖没生效：阈值 = %v", got.Input.Rule.Threshold)
	}
	if got.Input.Rule.ForDays != 3 {
		t.Errorf("单条覆盖没生效：持续天数 = %d", got.Input.Rule.ForDays)
	}
	if got.Input.Rule.MinCoverageDays != 12 {
		t.Errorf("没被覆盖的字段被改了：最低覆盖天数 = %d", got.Input.Rule.MinCoverageDays)
	}
}

// TestLoadCasesRejectsBrokenSets 用例集坏了要报错。
func TestLoadCasesRejectsBrokenSets(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("写 %s 失败: %v", name, err)
		}
		return p
	}
	good := `{"case_id":"G001","expected_verdict":"idle","input":{"rule":{"window_days":14,"threshold":0.3,"baseline_algorithm":"self_prev_window"}}}`

	if _, err := LoadCases(write("a.jsonl", good+"\n"+good)); err == nil {
		t.Error("用例编号重复却没报错")
	}
	if _, err := LoadCases(write("b.jsonl", `{"expected_verdict":"idle","input":{"rule":{"window_days":14,"threshold":0.3,"baseline_algorithm":"x"}}}`)); err == nil {
		t.Error("缺 case_id 却没报错")
	}
	if _, err := LoadCases(write("c.jsonl", `{"case_id":"G1","expected_verdict":"瞎写","input":{"rule":{"window_days":14,"threshold":0.3,"baseline_algorithm":"x"}}}`)); err == nil {
		t.Error("期望结论不认却没报错")
	}
	if _, err := LoadCases(write("d.jsonl", `{"case_id":"G1","expected_verdict":"idle","input":{"rule":{"threshold":0.3,"baseline_algorithm":"x"}}}`)); err == nil {
		t.Error("没写窗口天数却没报错")
	}
	if _, err := LoadCases(write("e.jsonl", `{"case_id":"G1","expected_verdict":"idle","input":{"rule":{"window_days":14,"threshold":2,"baseline_algorithm":"x"}}}`)); err == nil {
		t.Error("阈值越界却没报错")
	}
	if _, err := LoadCases(write("f.jsonl", "not json\n")); err == nil {
		t.Error("非法 JSON 却没报错")
	}
	if _, err := LoadCases(write("g.jsonl", "\n\n")); err == nil {
		t.Error("空用例集却没报错")
	}
	if _, err := LoadCases(filepath.Join(dir, "不存在.jsonl")); err == nil {
		t.Error("文件不存在却没报错")
	}
}

// TestOverrideUnknownCaseRejected 覆盖文件点了不存在的用例要报错。
func TestOverrideUnknownCaseRejected(t *testing.T) {
	cases := loadShipped(t)
	ov := Override{Path: "ov.yaml", Cases: map[string]RuleOverride{"G999": {}}}
	if err := ov.CheckCaseIDs(cases); err == nil {
		t.Error("点了不存在的用例却没报错")
	}
}

// TestLoadOverride 读口径覆盖文件。
func TestLoadOverride(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ov.yaml")
	body := "defaults:\n  threshold: 0.35\ncases:\n  G001:\n    for_days: 3\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("写覆盖文件失败: %v", err)
	}
	ov, err := LoadOverride(p)
	if err != nil {
		t.Fatalf("读覆盖文件失败: %v", err)
	}
	if ov.Defaults.Threshold == nil || *ov.Defaults.Threshold != 0.35 {
		t.Errorf("默认阈值覆盖没读出来: %v", ov.Defaults.Threshold)
	}
	if c, ok := ov.Cases["G001"]; !ok || c.ForDays == nil || *c.ForDays != 3 {
		t.Errorf("单条覆盖没读出来: %v", ov.Cases)
	}
	if ov.Path != p {
		t.Errorf("覆盖文件路径没留痕: %q", ov.Path)
	}
}

// TestReportsWritten 三个产物都落盘，且误判清单逐条给全字段。
func TestReportsWritten(t *testing.T) {
	cases := loadShipped(t)
	dir := t.TempDir()
	rep := Run(cases, Override{})

	jsonPath := filepath.Join(dir, "gold-matrix.json")
	mdPath := filepath.Join(dir, "gold-matrix.md")
	mistakePath := filepath.Join(dir, "gold-mistakes.jsonl")

	if err := rep.WriteJSON(jsonPath); err != nil {
		t.Fatalf("写 JSON 报告失败: %v", err)
	}
	if err := rep.WriteMarkdown(mdPath); err != nil {
		t.Fatalf("写 Markdown 报告失败: %v", err)
	}
	if err := rep.WriteMistakes(mistakePath); err != nil {
		t.Fatalf("写误判清单失败: %v", err)
	}

	// JSON 报告里要有三个数与混淆矩阵。
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("读 JSON 报告失败: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("JSON 报告不合法: %v", err)
	}
	metrics, ok := payload["metrics"].(map[string]any)
	if !ok {
		t.Fatal("JSON 报告里没有 metrics 段")
	}
	for _, k := range []string{"precision", "recall", "rejection_rate"} {
		if _, ok := metrics[k]; !ok {
			t.Errorf("JSON 报告的 metrics 里没有 %s", k)
		}
	}
	if _, ok := payload["confusion_matrix"]; !ok {
		t.Error("JSON 报告里没有混淆矩阵")
	}

	// Markdown 报告要有人读得懂的三段。
	md, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("读 Markdown 报告失败: %v", err)
	}
	for _, s := range []string{"## 三个数", "## 混淆矩阵", "precision", "recall", "拒判率"} {
		if !strings.Contains(string(md), s) {
			t.Errorf("Markdown 报告里少了 %q", s)
		}
	}

	// 误判清单：改坏一条阈值后要有一行，且字段齐全。
	broken := 0.9
	ov := Override{Cases: map[string]RuleOverride{"G001": {Threshold: &broken}}}
	rep2 := Run(cases, ov)
	if err := rep2.WriteMistakes(mistakePath); err != nil {
		t.Fatalf("写误判清单失败: %v", err)
	}
	raw, err := os.ReadFile(mistakePath)
	if err != nil {
		t.Fatalf("读误判清单失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatal("误判清单是空的")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("误判清单第一行不合法: %v", err)
	}
	for _, k := range []string{"case_id", "expected", "actual", "rule_id", "expected_basis", "actual_basis", "diffs"} {
		if _, ok := m[k]; !ok {
			t.Errorf("误判清单里少了 %q 字段", k)
		}
	}
}

// diffsText 把差异拼成一行（报错时看）。
func diffsText(j Judgement) string {
	parts := make([]string, 0, len(j.Diffs))
	for _, d := range j.Diffs {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, "；")
}

// indexOf 取结论在混淆矩阵里的列号。
func indexOf(verdict string) int {
	for i, l := range verdictLabels {
		if l == verdict {
			return i
		}
	}
	return -1
}
