package ruleset

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// 这一组测试守的是热更新闸门的四条纪律：
//
//	1. 离线用例集不全绿 → 拒绝换口径，落 RULE_SET_TEST_FAILED；
//	2. 拒绝时**在跑的旧版本原样不动**；
//	3. 换成的版本进了档案，旧版本可回看、可重放；
//	4. 切换要么整体成功要么不动，不留半新半旧的规则状态。

// 随包规则集与离线用例集的路径（测试的工作目录是本包目录）。
const (
	shippedRuleSetPath = "../../../config/rules/idle-utilization.yaml"
	shippedCasesDir    = "../../../tests/gold/rules"
)

// copyShippedRuleSet 把随包规则集复制到临时目录，返回新路径。
//
// 复制而不是改原件：测试要「故意改坏一条规则」，改的是副本。
func copyShippedRuleSet(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(shippedRuleSetPath)
	if err != nil {
		t.Fatalf("读随包规则集失败：%v", err)
	}
	path := filepath.Join(dir, "idle-utilization.yaml")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写临时规则集失败：%v", err)
	}
	return path
}

// patchRuleSet 在规则集副本上做一次字符串替换。
func patchRuleSet(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读规则集失败：%v", err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("规则集里找不到待替换的片段 %q", old)
	}
	out := strings.Replace(string(data), old, new, 1)
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
}

// loadShipped 装载随包规则集。
func loadShipped(t *testing.T) *Set {
	t.Helper()
	set, err := Load(shippedRuleSetPath)
	if err != nil {
		t.Fatalf("装载随包规则集失败：%v", err)
	}
	return set
}

// TestShippedRuleSetPassesGate 随包规则集能过闸门。
//
// 这条是闸门自己的体检：随包发的这份样例口径要是过不了自己的闸门，
// 说明闸门写错了（而不是口径写错了）。
func TestShippedRuleSetPassesGate(t *testing.T) {
	set := loadShipped(t)
	files, err := LoadCaseDir(shippedCasesDir)
	if err != nil {
		t.Fatalf("读离线用例集失败：%v", err)
	}
	rep := RunCaseSuite(files, set)
	if rep.Failed != 0 {
		for _, o := range rep.FailedOutcomes() {
			t.Errorf("用例 %s 没过：%s %v", o.CaseID, o.Reason, o.Details)
		}
		t.Fatalf("随包规则集没过闸门（%d 条没过）", rep.Failed)
	}
	if rep.Total == 0 {
		t.Fatal("离线用例集一条都没有，闸门等于没闸门")
	}
	if rep.Bound == 0 {
		t.Fatal("没有一条离线用例认领随包规则集")
	}
	if !rep.OK() {
		t.Fatalf("闸门报告不该判不放行：%+v", rep)
	}
	t.Logf("离线用例 %d 条：通过 %d ／ 没过 %d ／ 未认领 %d ／ 已认领 %d",
		rep.Total, rep.Passed, rep.Failed, rep.Skipped, rep.Bound)
}

// TestBrokenRuleRejectedWithCode 改坏一条规则 → 热加载被拒 + 错误码正确。
//
// 改的是阈值（0.3 → 0.25）：这是设备科真会做的改动，也正是最该被闸门
// 拦下来的改动 —— 阈值一动，一批设备的结论就跟着动。
func TestBrokenRuleRejectedWithCode(t *testing.T) {
	dir := t.TempDir()
	broken := copyShippedRuleSet(t, dir)
	patchRuleSet(t, broken, "threshold: 0.3", "threshold: 0.25")

	set, err := Load(broken)
	if err != nil {
		t.Fatalf("装载改坏的规则集失败：%v", err)
	}
	hr := NewHotReloader(NewArchive(""), shippedCasesDir)
	_, err = hr.Reload(set, "设备科 李工", "把闲置阈值调严", time.Now())
	if err == nil {
		t.Fatal("改坏的规则集不该被放行")
	}
	if code := CodeOf(err); code != string(CodeTestFailed) {
		t.Fatalf("错误码 = %q，期望 %q（错误信息：%v）", code, CodeTestFailed, err)
	}
	var ge *GateError
	if !errors.As(err, &ge) {
		t.Fatalf("错误不是闸门错误：%T", err)
	}
	if ge.Report == nil || ge.Report.Failed == 0 {
		t.Fatal("闸门错误里没有没过用例的明细")
	}
	// 报告要能点名是哪条用例、为什么。
	joined := ""
	for _, o := range ge.Report.Outcomes {
		joined += o.CaseID + " " + o.Reason + " " + strings.Join(o.Details, " ") + "\n"
	}
	if !strings.Contains(joined, "口径不一致") {
		t.Errorf("闸门报告没说明是口径对不上：\n%s", joined)
	}
	if !strings.Contains(joined, "R5-idle") {
		t.Errorf("闸门报告没点名是哪条规则：\n%s", joined)
	}
}

// TestRejectedReloadKeepsOldVersion 拒掉的换口径不碰在跑的版本。
func TestRejectedReloadKeepsOldVersion(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchive("")
	hr := NewHotReloader(archive, shippedCasesDir)

	// 先装一版好的。
	good := loadShipped(t)
	if _, err := hr.Reload(good, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}

	// 再试一版改坏的。
	brokenPath := copyShippedRuleSet(t, dir)
	patchRuleSet(t, brokenPath, "threshold: 0.3", "threshold: 0.25")
	broken, err := Load(brokenPath)
	if err != nil {
		t.Fatalf("装载改坏的规则集失败：%v", err)
	}
	if _, err := hr.Reload(broken, "设备科 李工", "调严阈值", time.Now()); err == nil {
		t.Fatal("改坏的规则集不该被放行")
	}

	// 在跑的仍然是首版：版本号、阈值、规则条数都没动。
	active, ok := hr.Active("idle-utilization")
	if !ok {
		t.Fatal("换口径被拒后，在跑的规则集不见了")
	}
	if active.Version != good.Version {
		t.Fatalf("在跑版本 = %q，期望仍是 %q", active.Version, good.Version)
	}
	rule, _ := active.Rule("R5-idle")
	if rule.Threshold != 0.3 {
		t.Fatalf("在跑规则的阈值 = %v，期望仍是 0.3（被拒的改动不该生效）", rule.Threshold)
	}
	// 档案里也只有首版：被拒的口径不进档案。
	if got := len(archive.History("idle-utilization")); got != 1 {
		t.Fatalf("归档版本数 = %d，期望 1（被拒的口径不该进档案）", got)
	}
}

// TestHotReloadSwitchesAtomically 换口径：一次替换、档案留痕、旧版可回看。
func TestHotReloadSwitchesAtomically(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchive("")
	hr := NewHotReloader(archive, shippedCasesDir)

	v1 := loadShipped(t)
	res1, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now())
	if err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}
	if res1.FromVersion != "" {
		t.Fatalf("首版的前一版 = %q，应为空", res1.FromVersion)
	}

	// 第二版：只改标签（severity），口径不动 —— 闸门应当放行。
	v2Path := copyShippedRuleSet(t, dir)
	patchRuleSet(t, v2Path, `severity: "warning"`, `severity: "critical"`)
	patchRuleSet(t, v2Path, `version: "2026-01-20"`, `version: "2026-02-01"`)
	patchRuleSet(t, v2Path, `effective_at: "2026-01-20T00:00:00Z"`, `effective_at: "2026-02-01T00:00:00Z"`)
	v2, err := Load(v2Path)
	if err != nil {
		t.Fatalf("装载第二版规则集失败：%v", err)
	}
	res2, err := hr.Reload(v2, "设备科 王工", "把闲置嫌疑的严重度提一级", time.Now())
	if err != nil {
		t.Fatalf("第二版口径不该被拒：%v", err)
	}
	if res2.FromVersion != v1.Version || res2.ToVersion != v2.Version {
		t.Fatalf("换版本记录 = %q → %q，期望 %q → %q",
			res2.FromVersion, res2.ToVersion, v1.Version, v2.Version)
	}
	// 切换后生效的是第二版，且规则内容确实是新的。
	active, ok := hr.Active("idle-utilization")
	if !ok {
		t.Fatal("换完之后生效规则集不见了")
	}
	if active.Version != v2.Version {
		t.Fatalf("生效版本 = %q，期望 %q", active.Version, v2.Version)
	}
	rule, _ := active.Rule("R5-idle")
	if rule.Labels["severity"] != "critical" {
		t.Fatalf("生效规则的 severity = %q，期望 critical", rule.Labels["severity"])
	}
	// 旧版本仍然可回看。
	old, err := archive.Version("idle-utilization", v1.Version)
	if err != nil {
		t.Fatalf("旧版本回看失败：%v", err)
	}
	oldRule, _ := old.Set()
	oldR, _ := oldRule.Rule("R5-idle")
	if oldR.Labels["severity"] != "warning" {
		t.Fatalf("旧版本的 severity = %q，期望 warning（旧版本不该被新版本改掉）", oldR.Labels["severity"])
	}
	// 档案里两版都在。
	if got := len(archive.History("idle-utilization")); got != 2 {
		t.Fatalf("归档版本数 = %d，期望 2", got)
	}
}

// TestChangeLogRecordsThresholdChange 变更留痕要能看出「改了哪个字段」。
func TestChangeLogRecordsThresholdChange(t *testing.T) {
	archive := NewArchive("")
	hr := NewHotReloader(archive, shippedCasesDir)

	v1 := loadShipped(t)
	if _, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}
	// 直接归档一版改过阈值的（绕过闸门，专测留痕）。
	v2 := loadShipped(t)
	v2.Version = "2026-03-01"
	rule, _ := v2.Rule("R5-idle")
	rule.Threshold = 0.25
	v2.Rules[0] = rule
	rec, err := archive.Register(v2, "设备科 王工", "阈值调严", time.Now())
	if err != nil {
		t.Fatalf("归档第二版失败：%v", err)
	}
	if rec.Change == nil || len(rec.Change.Changes) == 0 {
		t.Fatal("第二版没有变更留痕")
	}
	found := false
	for _, ch := range rec.Change.Changes {
		if ch.RuleID != "R5-idle" || ch.Kind != ChangeChanged {
			continue
		}
		found = true
		if !containsString(ch.Fields, "threshold") {
			t.Errorf("变更字段 = %v，应含 threshold", ch.Fields)
		}
		if !strings.Contains(ch.Before, "threshold=0.3") {
			t.Errorf("变更前摘要 = %q，应含 threshold=0.3", ch.Before)
		}
		if !strings.Contains(ch.After, "threshold=0.25") {
			t.Errorf("变更后摘要 = %q，应含 threshold=0.25", ch.After)
		}
	}
	if !found {
		t.Fatal("变更留痕里没有 R5-idle 的口径变更")
	}
	lines := rec.Change.Describe()
	if len(lines) == 0 {
		t.Fatal("变更留痕渲染不出人话")
	}
	if !strings.Contains(lines[0], "threshold") {
		t.Errorf("变更留痕人话 = %q，应点名 threshold", lines[0])
	}
}

// TestDeletedRuleRejectedByRegressionCheck 删掉有离线用例覆盖的规则 → 拒绝。
func TestDeletedRuleRejectedByRegressionCheck(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchive("")
	hr := NewHotReloader(archive, shippedCasesDir)

	v1 := loadShipped(t)
	if _, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}

	// 第二版：删掉 R5-idle（离线用例覆盖着它）。
	//
	// 先补一条同依据、同基线的备份规则再删 —— 删完不能是空规则集（空规则集
	// 在**加载**阶段就被拒，测的就不是闸门了）。剩下的那条备份规则与离线
	// 用例认领到的口径对不上（阈值 0.25 vs 用例写的 0.3），闸门照样拦下。
	v2Path := copyShippedRuleSet(t, dir)
	patchRuleSet(t, v2Path, `version: "2026-01-20"`, `version: "2026-04-01"`)
	patchRuleSet(t, v2Path, `effective_at: "2026-01-20T00:00:00Z"`, `effective_at: "2026-04-01T00:00:00Z"`)
	appendRuleToSet(t, v2Path, `  - rule_id: "R5-idle-backup"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.25"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.25
    exclusions:
      - "调拨在途"
    labels:
      severity: "info"
      category: "闲置嫌疑（备份口径）"
      basis: "R5"
`)
	removeRuleFromSet(t, v2Path, "R5-idle")
	v2, err := Load(v2Path)
	if err != nil {
		t.Fatalf("装载删掉规则的规则集失败：%v", err)
	}
	_, err = hr.Reload(v2, "设备科 王工", "删掉一条规则", time.Now())
	if err == nil {
		t.Fatal("删掉有离线用例覆盖的规则不该被放行")
	}
	if code := CodeOf(err); code != string(CodeTestFailed) {
		t.Fatalf("错误码 = %q，期望 %q", code, CodeTestFailed)
	}
	// 在跑的仍是首版。
	active, _ := hr.Active("idle-utilization")
	if active.Version != v1.Version {
		t.Fatalf("在跑版本 = %q，期望仍是 %q", active.Version, v1.Version)
	}
}

// TestUnclaimedRuleSetRejected 一条用例都没认领的规则集 → 拒绝。
//
// 「没认领」等于没闸门：删光规则的规则集不该换上去。
func TestUnclaimedRuleSetRejected(t *testing.T) {
	dir := t.TempDir()
	path := copyShippedRuleSet(t, dir)
	// 把两条规则的 rule_id 都改成认不出用例的名字。
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读规则集失败：%v", err)
	}
	out := strings.ReplaceAll(string(data), `rule_id: "R5-idle"`, `rule_id: "X-idle"`)
	out = strings.ReplaceAll(out, `rule_id: "R5-idle-peer"`, `rule_id: "X-idle-peer"`)
	out = strings.ReplaceAll(out, `basis: "R5"`, `basis: "X"`)
	if out == string(data) {
		t.Fatal("没能改掉规则 id")
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
	set, err := Load(path)
	if err != nil {
		t.Fatalf("装载规则集失败：%v", err)
	}
	hr := NewHotReloader(NewArchive(""), shippedCasesDir)
	report, err := hr.Check(set)
	if err == nil {
		t.Fatal("没被任何用例认领的规则集不该通过闸门")
	}
	if code := CodeOf(err); code != string(CodeTestFailed) {
		t.Fatalf("错误码 = %q，期望 %q", code, CodeTestFailed)
	}
	if report.Bound != 0 {
		t.Fatalf("已认领条数 = %d，期望 0", report.Bound)
	}
	joined := ""
	for _, o := range report.Outcomes {
		joined += o.Reason + "\n"
	}
	if !strings.Contains(joined, "没有认领") {
		t.Errorf("闸门报告没说明「没有用例认领这份规则集」：\n%s", joined)
	}
}

// TestDuplicateVersionRejected 版本号重复 → 拒绝。
func TestDuplicateVersionRejected(t *testing.T) {
	archive := NewArchive("")
	hr := NewHotReloader(archive, shippedCasesDir)
	v1 := loadShipped(t)
	if _, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}
	// 同一个版本号再装一次（内容相同也不行）。
	v2 := loadShipped(t)
	_, err := hr.Reload(v2, "设备科 王工", "重复版本", time.Now())
	if err == nil {
		t.Fatal("重复的版本号不该被放行")
	}
	if code := CodeOf(err); code != string(CodeVersionDuplicate) {
		t.Fatalf("错误码 = %q，期望 %q（错误信息：%v）", code, CodeVersionDuplicate, err)
	}
}

// TestArchivePersistsAcrossRestart 进程重启后旧版本仍可回看。
func TestArchivePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchive(dir)
	hr := NewHotReloader(archive, shippedCasesDir)
	v1 := loadShipped(t)
	if _, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}

	// 换个档案实例读回（模拟进程重启）。
	archive2 := NewArchive(dir)
	if err := archive2.Load(); err != nil {
		t.Fatalf("读回版本档案失败：%v", err)
	}
	rec, err := archive2.Version("idle-utilization", v1.Version)
	if err != nil {
		t.Fatalf("重启后回看旧版本失败：%v", err)
	}
	if rec.LoadedBy != "设备科 李工" {
		t.Fatalf("重启后旧版本的署名 = %q，期望 设备科 李工", rec.LoadedBy)
	}
	set, err := rec.Set()
	if err != nil {
		t.Fatalf("重启后还原规则集失败：%v", err)
	}
	rule, ok := set.Rule("R5-idle")
	if !ok {
		t.Fatal("重启后还原的规则集里没有 R5-idle")
	}
	if rule.Threshold != 0.3 || rule.Expr == "" {
		t.Fatalf("重启后还原的规则内容不对：阈值 %v 表达式 %q", rule.Threshold, rule.Expr)
	}
	if archive2.ActiveVersion("idle-utilization") != v1.Version {
		t.Fatalf("重启后生效版本 = %q，期望 %q",
			archive2.ActiveVersion("idle-utilization"), v1.Version)
	}
	// 还原出来的表达式能重新解析（AST 不落盘，回放时再解析）。
	if rule.AST == nil {
		t.Fatal("还原后的规则没有 AST")
	}
}

// TestRestoreBringsBackActiveVersion 重启后闸门知道「现在跑的是哪一版」。
func TestRestoreBringsBackActiveVersion(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchive(dir)
	hr := NewHotReloader(archive, shippedCasesDir)
	v1 := loadShipped(t)
	if _, err := hr.Reload(v1, "设备科 李工", "首版口径", time.Now()); err != nil {
		t.Fatalf("首版口径不该被拒：%v", err)
	}

	archive2 := NewArchive(dir)
	if err := archive2.Load(); err != nil {
		t.Fatalf("读回版本档案失败：%v", err)
	}
	hr2 := NewHotReloader(archive2, shippedCasesDir)
	if err := hr2.Restore(); err != nil {
		t.Fatalf("恢复生效口径失败：%v", err)
	}
	active, ok := hr2.Active("idle-utilization")
	if !ok {
		t.Fatal("重启后没恢复出生效口径")
	}
	if active.Version != v1.Version {
		t.Fatalf("重启后生效版本 = %q，期望 %q", active.Version, v1.Version)
	}
}

// TestMissingCaseDirRejected 用例集目录不存在 → 闸门不放行。
func TestMissingCaseDirRejected(t *testing.T) {
	hr := NewHotReloader(NewArchive(""), filepath.Join(t.TempDir(), "没有这个目录"))
	set := loadShipped(t)
	_, err := hr.Reload(set, "设备科 李工", "首版口径", time.Now())
	if err == nil {
		t.Fatal("没有离线用例集就不该放行换口径")
	}
	if code := CodeOf(err); code != string(CodeFileNotFound) {
		t.Fatalf("错误码 = %q，期望 %q（错误信息：%v）", code, CodeFileNotFound, err)
	}
}

// containsString 列表里有没有这一项。
func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// cutRuleBlock 从 YAML 里切掉以 ruleID 开头的那条规则块。
func cutRuleBlock(text, ruleID string) string {
	lines := strings.Split(text, "\n")
	var out []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- rule_id:") {
			skipping = strings.Contains(trimmed, `"`+ruleID+`"`)
			if skipping {
				continue
			}
		} else if skipping {
			// 规则块内部：缩进的字段行跟着一起跳过；空行结束这一块。
			if trimmed == "" {
				skipping = false
				out = append(out, line)
				continue
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// appendRuleToSet 在规则集副本的 rules 段末尾追加一条规则。
//
// 用法：先补一条备份规则，再删掉原来那条 —— 删完规则集不能是空的，
// 否则拒绝发生在**加载**阶段，测的就不是闸门了。
func appendRuleToSet(t *testing.T, path, block string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读规则集失败：%v", err)
	}
	out := strings.TrimRight(string(data), "\n") + "\n" + block
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
}

// removeRuleFromSet 从规则集 YAML 里删掉一条规则（按 rule_id）。
//
// 用 YAML 节点改，不做文本切割 —— 文本切割切错了会得到一份语法坏掉、
// 加载阶段就报错的 YAML，测的就不是「删规则」这件事了。
func removeRuleFromSet(t *testing.T, path, ruleID string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读规则集失败：%v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("规则集不是合法 YAML：%v", err)
	}
	root := doc.Content[0]
	var rulesNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "rules" {
			rulesNode = root.Content[i+1]
			break
		}
	}
	if rulesNode == nil {
		t.Fatal("规则集里没有 rules 段")
	}
	removed := false
	kept := make([]*yaml.Node, 0, len(rulesNode.Content))
	for _, item := range rulesNode.Content {
		match := false
		for i := 0; i+1 < len(item.Content); i += 2 {
			if item.Content[i].Value == "rule_id" && item.Content[i+1].Value == ruleID {
				match = true
				break
			}
		}
		if match {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed {
		t.Fatalf("规则集里没有规则 %s", ruleID)
	}
	rulesNode.Content = kept
	out, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}
}
