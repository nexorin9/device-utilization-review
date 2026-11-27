package ruleset

// 完备度口径离线复核闸门的用例。
//
// 这一组守的是一句承诺：**改完备度阈值之前，先过离线规则用例集。**
//
// 关键在于 R7 那几条「数据不全」的用例不被任何闲置规则认领 —— 在规则
// 认领那道闸门里它们全是「未认领」，不计入失败。所以必须有一道独立的
// 复核，否则「把最低覆盖天数从 25 天放宽到 5 天」这种改动会一路畅通，
// 无人拦阻。
//
// 四条断言：
//
//	1. 随包口径下 R7 用例逐条复核通过；
//	2. 放宽阈值导致结论翻转时，热更新被拒且旧版本原样不动；
//	3. 收紧阈值不改变结论时，正常放行；
//	4. 没写 completeness_policy 的用例不受完备度口径约束。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// completenessCases 读随包离线用例集。
func completenessCases(t *testing.T) []*CaseFile {
	t.Helper()
	files, err := LoadCaseDir(shippedCasesDir)
	if err != nil {
		t.Fatalf("读离线用例集失败：%v", err)
	}
	return files
}

// r7CaseIDs 列出用例集里受完备度口径约束的用例 id。
func r7CaseIDs(outcomes []CompletenessOutcome) []string {
	var out []string
	for _, o := range outcomes {
		out = append(out, o.CaseID)
	}
	return out
}

// TestCompletenessPolicyConformanceOnShippedPolicy 随包口径下 R7 用例逐条复核通过。
func TestCompletenessPolicyConformanceOnShippedPolicy(t *testing.T) {
	set := loadShipped(t)
	outcomes := CheckCompletenessPolicy(completenessCases(t), set)
	if len(outcomes) == 0 {
		t.Fatal("一条受完备度口径约束的用例都没有：复核形同虚设")
	}
	// R7 那七条都要在册。
	want := []string{"R7-01", "R7-02", "R7-03", "R7-04", "R7-05", "R7-06", "R7-07"}
	got := r7CaseIDs(outcomes)
	for _, w := range want {
		found := false
		for _, g := range got {
			if g == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("用例 %s 没进完备度复核", w)
		}
	}
	for _, o := range outcomes {
		if o.Conflict || o.Failed {
			t.Errorf("用例 %s 复核没过：期望 %s，实际 %s（%s）", o.CaseID, o.Expected, o.Actual, o.Detail)
		}
		if o.CandidatePolicy != set.Completeness.Version {
			t.Errorf("用例 %s 的候选口径版本 = %q，期望 %q", o.CaseID, o.CandidatePolicy, set.Completeness.Version)
		}
		if o.WrittenPolicy == "" {
			t.Errorf("用例 %s 没写它照的是哪一版口径", o.CaseID)
		}
	}
	if conflicts := CompletenessConflicts(outcomes); len(conflicts) != 0 {
		t.Fatalf("随包口径下不该有冲突，实际 %d 条", len(conflicts))
	}
}

// TestCompletenessPolicyLooseningFlipsCaseAndBlocksReload 放宽阈值导致结论翻转 → 拒收。
//
// 这条是本条任务的核心承诺：把「坏行占比上限」从 25% 放宽到 50%，
// R7-02 那台设备就从「数据不全」翻成「闲置嫌疑」—— 当初设备科认下的
// 判断被推翻了，热更新必须被挡下来。
func TestCompletenessPolicyLooseningFlipsCaseAndBlocksReload(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)

	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	// 放宽坏行占比上限（25% → 50%），并按规矩换版本号。
	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.5")
	patchRuleSet(t, path, `version: "2026-01-20"`, `version: "2026-03-01"`)
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}

	_, err = reloader.Reload(second, "设备科 李工", "把坏行上限调宽", time.Now())
	if err == nil {
		t.Fatal("完备度口径改了之后结论翻了，热更新不该被放行")
	}
	if got := CodeOf(err); got != string(CodeCompletenessPolicyConflict) {
		t.Fatalf("错误码 = %q，期望 %q（错误：%v）", got, CodeCompletenessPolicyConflict, err)
	}
	if !strings.Contains(err.Error(), "R7-02") {
		t.Errorf("错误信息应点名翻转的用例，实际 %q", err.Error())
	}
	// 在跑的旧版本原样不动，被拒的口径既不归档也不生效。
	if v := reloader.ActiveVersion(first.ID); v != first.Version {
		t.Errorf("在跑的版本 = %q，期望 %q", v, first.Version)
	}
	if _, err := archive.Version(first.ID, "2026-03-01"); err == nil {
		t.Error("被拒的口径不该进版本档案")
	}
}

// TestCompletenessPolicyTighteningStillPasses 收紧阈值不改变结论 → 放行。
//
// 收紧（把坏行上限从 25% 调到 10%）只会让更多设备判数据不全，R7 那七条
// 用例的结论一条都不翻 —— 这种改动本来就该放行，不能把闸门做成「一律
// 拒绝」。
func TestCompletenessPolicyTighteningStillPasses(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)

	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.1")
	patchRuleSet(t, path, `version: "2026-01-20"`, `version: "2026-03-01"`)
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	res, err := reloader.Reload(second, "设备科 李工", "把坏行上限调严", time.Now())
	if err != nil {
		t.Fatalf("收紧完备度口径不该被挡：%v", err)
	}
	if res.ToVersion != "2026-03-01" {
		t.Errorf("换上的版本 = %q，期望 2026-03-01", res.ToVersion)
	}
}

// TestCompletenessCoverageLooseningFlipsCase 放宽覆盖天数同样被挡。
//
// 覆盖天数从 25 天放宽到 0 天，R7-08 那台「近 14 天只采到 3 天、采集在
// 中间断过但末尾仍在报」的设备就不再算采集缺口，会被判成闲置嫌疑 ——
// 结论翻了就得挡住。
//
// （R7-01 那类「尾部停摆」的用例放宽覆盖天数翻不了：尾部中断那条产品级
// 安全底线兜着 —— 采集停了就是停了，不是设备闲了。）
func TestCompletenessCoverageLooseningFlipsCase(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)

	first, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(first, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}

	patchRuleSet(t, path, "min_coverage_days: 25", "min_coverage_days: 0")
	patchRuleSet(t, path, `version: "2026-01-20"`, `version: "2026-03-01"`)
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	second, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	_, err = reloader.Reload(second, "设备科 李工", "取消最低覆盖天数", time.Now())
	if err == nil {
		t.Fatal("取消最低覆盖天数导致结论翻转，热更新不该被放行")
	}
	if got := CodeOf(err); got != string(CodeCompletenessPolicyConflict) {
		t.Fatalf("错误码 = %q，期望 %q（错误：%v）", got, CodeCompletenessPolicyConflict, err)
	}
	if !strings.Contains(err.Error(), "R7-08") {
		t.Errorf("错误信息应点名翻转的用例 R7-08，实际 %q", err.Error())
	}
}

// TestCaseWithoutCompletenessPolicyIsNotChecked 没写口径版本的用例不受约束。
//
// R1 / R2 / R4 那几条考的是规则集之外的口径约束，跟完备度无关 ——
// 它们不该被完备度口径的改动牵连。
func TestCaseWithoutCompletenessPolicyIsNotChecked(t *testing.T) {
	set := loadShipped(t)
	files := completenessCases(t)
	outcomes := CheckCompletenessPolicy(files, set)
	for _, o := range outcomes {
		if strings.HasPrefix(o.CaseID, "R1-") || strings.HasPrefix(o.CaseID, "R2-") ||
			strings.HasPrefix(o.CaseID, "R4-") || strings.HasPrefix(o.CaseID, "R5-") ||
			strings.HasPrefix(o.CaseID, "R6-") {
			t.Errorf("用例 %s 没写 completeness_policy，不该进完备度复核", o.CaseID)
		}
	}
}

// TestCompletenessConflictDetailsAreActionable 冲突要能照着改。
//
// 「结论翻了」不是可行动的结论 —— 得说清是哪条用例、从什么翻成什么、
// 现在用的是哪一版口径。
func TestCompletenessConflictDetailsAreActionable(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	patchRuleSet(t, path, "dirty_ratio_threshold: 0.25", "dirty_ratio_threshold: 0.5")
	patchRuleSet(t, path, `version: "cp-2026-01-20"`, `version: "cp-2026-03-01"`)
	set, err := Load(path)
	if err != nil {
		t.Fatalf("装载改过的规则集失败：%v", err)
	}
	conflicts := CompletenessConflicts(CheckCompletenessPolicy(completenessCases(t), set))
	if len(conflicts) == 0 {
		t.Fatal("放宽坏行占比后应有冲突")
	}
	c := conflicts[0]
	if c.CaseID != "R7-02" {
		t.Errorf("冲突用例 = %q，期望 R7-02", c.CaseID)
	}
	if c.Expected != "insufficient_data" || c.Actual != "idle" {
		t.Errorf("冲突的期望/实际 = %q / %q，期望 insufficient_data / idle", c.Expected, c.Actual)
	}
	for _, want := range []string{"R7-02", "insufficient_data", "idle", "cp-2026-03-01"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("冲突说明里没有 %q：%s", want, c.Detail)
		}
	}
	line := DescribeCompletenessOutcome(c)
	if !strings.Contains(line, "R7-02") || !strings.Contains(line, "口径冲突") {
		t.Errorf("渲染出来的一行看不懂：%s", line)
	}
}

// TestArchivedCompletenessPolicyKeepsSnakeCaseKeys 归档文件里的口径键名与 YAML 一致。
//
// 归档的是三个月后回放历史结论时要看的凭据 —— 键名得跟规则集文件里写的
// 一样（min_coverage_days），不能是 Go 字段名（MinCoverageDays）。
func TestArchivedCompletenessPolicyKeepsSnakeCaseKeys(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	archive := NewArchive(filepath.Join(dir, "versions"))
	reloader := NewHotReloader(archive, shippedCasesDir)
	set, err := Load(path)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	if _, err := reloader.Reload(set, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被挡：%v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "versions", "idle-utilization.json"))
	if err != nil {
		t.Fatalf("读归档文件失败：%v", err)
	}
	for _, want := range []string{
		"cp-2026-01-20", "min_coverage_days", "dirty_ratio_threshold",
		"require_adjudicated", "max_gap_days", "min_baseline_days",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("归档文件里没有 %q：\n%s", want, body)
		}
	}
	for _, unwanted := range []string{"MinCoverageDays", "DirtyRatioThreshold", "RequireAdjudicated"} {
		if strings.Contains(string(body), unwanted) {
			t.Errorf("归档文件里不该出现 Go 字段名 %q：\n%s", unwanted, body)
		}
	}
}

// TestAmbiguousBindingCaseVerdict 用例里的绑定歧义判成 ambiguous 而不是数据不全。
//
// 两件事要办的人不一样：歧义等设备科裁决，缺口等厂商补采集。混成一句
// 「数据不全」，临床科室不知道该找谁。
func TestAmbiguousBindingCaseVerdict(t *testing.T) {
	files := completenessCases(t)
	var found *RuleCase
	for _, f := range files {
		for i := range f.Cases {
			if f.Cases[i].CaseID == "R7-06" {
				found = &f.Cases[i]
			}
		}
	}
	if found == nil {
		t.Fatal("用例集里没有 R7-06")
	}
	if !found.BindingAmbiguous() {
		t.Fatalf("R7-06 的绑定状态 = %q，期望 ambiguous", found.Binding.Status)
	}
	if len(found.Binding.Candidates) < 2 {
		t.Errorf("R7-06 的候选设备 = %d 条，期望 ≥2 条", len(found.Binding.Candidates))
	}
	got, err := EvaluateCase(*found)
	if err != nil {
		t.Fatalf("复算失败：%v", err)
	}
	if got.Verdict != "ambiguous" {
		t.Errorf("R7-06 的结论 = %q，期望 ambiguous", got.Verdict)
	}
}
