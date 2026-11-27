package baseline

// 基线口径的选定与版本化的测试。
//
// 这一条守的是「口径要落到具体版本上」这件事：
//
//  1. **没选定就没有参照系**：口径不替科室选，闲置规则不启用。
//  2. **一次只让一种基线生效**：档案里只有一个「当前生效」的口径版本。
//  3. **每次选定都留痕**：谁、什么时候、从哪种基线改成哪种、哪些参数动了。
//  4. **留痕可校验**：哈希链能把被改过的条目揪出来。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// selTime 口径选定的时点。
var selTime = time.Date(2025, 6, 30, 9, 0, 0, 0, time.UTC)

// selParams 默认的口径参数。
func selParams() SelectionParams {
	return SelectionParams{
		WindowDays:    30,
		WindowCount:   3,
		Denominator:   DenominatorValidDays,
		Alignment:     AlignmentWeekday,
		Threshold:     0.3,
		MinSampleDays: 10,
		MaxGapDays:    7,
	}
}

// selVersion 造一版待登记的口径。
func selVersion(algo, version, by string, at time.Time) *Selection {
	return &Selection{
		Algorithm:   algo,
		Version:     version,
		EffectiveAt: at,
		SelectedBy:  by,
		Summary:     "设备科书面选定",
		Params:      selParams(),
	}
}

// TestSelectionRegisterAndActivate 登记一版口径并让它生效。
func TestSelectionRegisterAndActivate(t *testing.T) {
	arch := NewSelectionArchive("")
	sel, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self-2026-01-15", "设备科 李工", selTime))
	if err != nil {
		t.Fatalf("登记口径失败: %v", err)
	}
	if sel.AlgorithmDisplay != "自身同期" {
		t.Fatalf("算法中文名 = %q，期望 自身同期", sel.AlgorithmDisplay)
	}
	// 登记不等于生效。
	if _, ok := arch.Current(); ok {
		t.Fatal("刚登记的口径不该已经生效")
	}
	activated, err := arch.Activate("bv-self-2026-01-15", "设备科 李工", selTime)
	if err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	if activated.Version != "bv-self-2026-01-15" {
		t.Fatalf("生效版本 = %q，期望 bv-self-2026-01-15", activated.Version)
	}
	cur, ok := arch.Current()
	if !ok || cur.Version != "bv-self-2026-01-15" {
		t.Fatalf("当前生效口径 = %+v，期望 bv-self-2026-01-15", cur)
	}
	if arch.ActiveVersion() != "bv-self-2026-01-15" {
		t.Fatalf("生效版本号 = %q，期望 bv-self-2026-01-15", arch.ActiveVersion())
	}
	// 首次生效没有「从哪种改成哪种」——之前没有生效版本。
	if activated.Change == nil {
		t.Fatal("首次生效也该留一条变更记录")
	}
	if activated.Change.FromAlgorithm != "" {
		t.Fatalf("首次生效的变更前算法 = %q，期望空", activated.Change.FromAlgorithm)
	}
}

// TestSelectionDuplicateVersionRejected 同一个版本号登记两次 → 拒收。
//
// 版本号是回放锚点：重复了就没有锚点可言。
func TestSelectionDuplicateVersionRejected(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-1", "设备科 李工", selTime)); err != nil {
		t.Fatalf("首次登记失败: %v", err)
	}
	_, err := arch.Register(selVersion(AlgorithmPeerWindow, "bv-1", "设备科 王工", selTime))
	if err == nil {
		t.Fatal("同一个版本号登记两次却成功了")
	}
	if !strings.Contains(err.Error(), "bv-1") {
		t.Fatalf("错误信息没点名版本号: %v", err)
	}
	if len(arch.History()) != 1 {
		t.Fatalf("登记条数 = %d，期望 1（重复的没进去）", len(arch.History()))
	}
}

// TestSelectionUnknownAlgorithmRejected 未登记的基线算法 → 拒收。
func TestSelectionUnknownAlgorithmRejected(t *testing.T) {
	arch := NewSelectionArchive("")
	_, err := arch.Register(selVersion("last_year", "bv-x", "设备科 李工", selTime))
	if err == nil {
		t.Fatal("未登记的基线算法却登记成功了")
	}
	if !strings.Contains(err.Error(), "last_year") {
		t.Fatalf("错误信息没点名那个算法: %v", err)
	}
	// 错误信息要给出在册的算法名：设备科照着改。
	for _, want := range []string{AlgorithmSelfPrevWindow, AlgorithmPeerWindow, AlgorithmRollingMedian} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息里没列在册算法 %q: %v", want, err)
		}
	}
}

// TestSelectionRequiresSelectedBy 没写选定人 → 拒收。
func TestSelectionRequiresSelectedBy(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-1", "  ", selTime)); err == nil {
		t.Fatal("没写选定人却登记成功了")
	}
}

// TestSelectionRequiresEffectiveAt 没写生效时间 → 拒收。
func TestSelectionRequiresEffectiveAt(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-1", "设备科 李工", time.Time{})); err == nil {
		t.Fatal("没写生效时间却登记成功了")
	}
}

// TestSelectionInvalidVersionRejected 版本号写法不合法 → 拒收。
func TestSelectionInvalidVersionRejected(t *testing.T) {
	arch := NewSelectionArchive("")
	for _, bad := range []string{"", "有中文", "bv 1", strings.Repeat("x", 40)} {
		if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, bad, "设备科 李工", selTime)); err == nil {
			t.Fatalf("版本号 %q 却不合法却登记成功了", bad)
		}
	}
}

// TestSelectionOnlyOneActive 一次只让一种基线生效。
//
// 换算法就是换版本：档案里只有一个「当前生效」，换过去的版本要能回看。
func TestSelectionOnlyOneActive(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Register(selVersion(AlgorithmPeerWindow, "bv-peer", "设备科 王工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	if _, err := arch.Activate("bv-peer", "设备科 王工", selTime.AddDate(0, 0, 30)); err != nil {
		t.Fatalf("换口径失败: %v", err)
	}
	cur, ok := arch.Current()
	if !ok || cur.Version != "bv-peer" {
		t.Fatalf("当前生效 = %+v，期望 bv-peer", cur)
	}
	// 旧版本仍可回看。
	old, err := arch.Version("bv-self")
	if err != nil {
		t.Fatalf("旧版本回看失败: %v", err)
	}
	if old.Algorithm != AlgorithmSelfPrevWindow {
		t.Fatalf("旧版本算法 = %q，期望 %q", old.Algorithm, AlgorithmSelfPrevWindow)
	}
	if len(arch.History()) != 2 {
		t.Fatalf("登记条数 = %d，期望 2", len(arch.History()))
	}
}

// TestSelectionChangeTrailRecordsFromTo 变更留痕记清「从哪种改成哪种」。
func TestSelectionChangeTrailRecordsFromTo(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}

	// 第二版：换成同类设备同期，并把窗口从 30 天改成 60 天。
	second := selVersion(AlgorithmPeerWindow, "bv-peer", "设备科 王工", selTime.AddDate(0, 0, 30))
	second.Params.WindowDays = 60
	second.Params.Threshold = 0.25
	if _, err := arch.Register(second); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	activated, err := arch.Activate("bv-peer", "设备科 王工", selTime.AddDate(0, 0, 30))
	if err != nil {
		t.Fatalf("换口径失败: %v", err)
	}
	ch := activated.Change
	if ch == nil {
		t.Fatal("换口径没留痕")
	}
	if ch.FromAlgorithm != AlgorithmSelfPrevWindow || ch.ToAlgorithm != AlgorithmPeerWindow {
		t.Fatalf("留痕的算法 = %s → %s，期望 %s → %s",
			ch.FromAlgorithm, ch.ToAlgorithm, AlgorithmSelfPrevWindow, AlgorithmPeerWindow)
	}
	if ch.FromVersion != "bv-self" || ch.ToVersion != "bv-peer" {
		t.Fatalf("留痕的版本 = %s → %s，期望 bv-self → bv-peer", ch.FromVersion, ch.ToVersion)
	}
	if ch.By != "设备科 王工" {
		t.Fatalf("留痕的人 = %q，期望 设备科 王工", ch.By)
	}
	// 改了哪些参数要列出来：设备科回看时得知道这次动了什么。
	for _, want := range []string{"window_days", "threshold"} {
		found := false
		for _, f := range ch.Fields {
			if f == want {
				found = true
			}
		}
		if !found {
			t.Errorf("留痕里没列出改动的参数 %q（改动项 = %v）", want, ch.Fields)
		}
	}
	if ch.Before == "" || ch.After == "" {
		t.Fatalf("留痕缺变更前后摘要: %+v", ch)
	}
}

// TestSelectionAuditTrailRecordsChange 变更留痕进审计链，且可校验。
func TestSelectionAuditTrailRecordsChange(t *testing.T) {
	dir := t.TempDir()
	arch := NewSelectionArchive(dir)
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	second := selVersion(AlgorithmRollingMedian, "bv-rolling", "设备科 王工", selTime.AddDate(0, 0, 10))
	if _, err := arch.Register(second); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-rolling", "设备科 王工", selTime.AddDate(0, 0, 10)); err != nil {
		t.Fatalf("换口径失败: %v", err)
	}

	entries := arch.Audit().Entries()
	if len(entries) != 2 {
		t.Fatalf("审计链条数 = %d，期望 2", len(entries))
	}
	first := entries[0]
	if first.Event != AuditEventBaselineSelection {
		t.Fatalf("事件名 = %q，期望 %q", first.Event, AuditEventBaselineSelection)
	}
	if first.ToAlgorithm != AlgorithmSelfPrevWindow || first.FromAlgorithm != "" {
		t.Fatalf("第一条留痕 = %s → %s，期望（空）→ %s",
			first.FromAlgorithm, first.ToAlgorithm, AlgorithmSelfPrevWindow)
	}
	if first.By != "设备科 李工" {
		t.Fatalf("第一条留痕的人 = %q，期望 设备科 李工", first.By)
	}
	second2 := entries[1]
	if second2.FromAlgorithm != AlgorithmSelfPrevWindow || second2.ToAlgorithm != AlgorithmRollingMedian {
		t.Fatalf("第二条留痕 = %s → %s，期望 %s → %s",
			second2.FromAlgorithm, second2.ToAlgorithm, AlgorithmSelfPrevWindow, AlgorithmRollingMedian)
	}
	if second2.Seq != 2 {
		t.Fatalf("第二条留痕的序号 = %d，期望 2", second2.Seq)
	}
	if second2.PrevHash != first.Hash {
		t.Fatal("第二条留痕没接上第一条的哈希：链断了就查不出改动")
	}
	if err := arch.Audit().Verify(); err != nil {
		t.Fatalf("审计链校验不过: %v", err)
	}
	// 审计链要落盘。
	if _, err := os.Stat(filepath.Join(dir, SelectionAuditFile)); err != nil {
		t.Fatalf("审计链文件没落盘: %v", err)
	}
}

// TestSelectionAuditTrailDetectsTampering 改过一条留痕 → 校验报错。
func TestSelectionAuditTrailDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	arch := NewSelectionArchive(dir)
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	if _, err := arch.Register(selVersion(AlgorithmPeerWindow, "bv-peer", "设备科 王工", selTime.AddDate(0, 0, 10))); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-peer", "设备科 王工", selTime.AddDate(0, 0, 10)); err != nil {
		t.Fatalf("换口径失败: %v", err)
	}

	// 把落盘文件里第一条留痕的选定人改掉 —— 有人事后补了个名。
	path := filepath.Join(dir, SelectionAuditFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读审计链失败: %v", err)
	}
	tampered := strings.Replace(string(data), "设备科 李工", "设备科 某", 1)
	if tampered == string(data) {
		t.Fatal("审计链里没找到要改的内容")
	}
	if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
		t.Fatalf("写审计链失败: %v", err)
	}

	reloaded := NewSelectionArchive(dir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("读回审计链失败: %v", err)
	}
	if err := reloaded.Audit().Verify(); err == nil {
		t.Fatal("被改过的审计链竟然校验通过了")
	}
}

// TestSelectionSurvivesRestart 进程重启后旧版本与留痕都还在。
func TestSelectionSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	arch := NewSelectionArchive(dir)
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	second := selVersion(AlgorithmRollingMedian, "bv-rolling", "设备科 王工", selTime.AddDate(0, 0, 10))
	if _, err := arch.Register(second); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-rolling", "设备科 王工", selTime.AddDate(0, 0, 10)); err != nil {
		t.Fatalf("换口径失败: %v", err)
	}

	// 重启：换一个档案实例，从磁盘读回来。
	restarted := NewSelectionArchive(dir)
	if err := restarted.Load(); err != nil {
		t.Fatalf("重启后读档案失败: %v", err)
	}
	if len(restarted.History()) != 2 {
		t.Fatalf("重启后登记条数 = %d，期望 2", len(restarted.History()))
	}
	cur, ok := restarted.Current()
	if !ok || cur.Version != "bv-rolling" {
		t.Fatalf("重启后当前生效 = %+v，期望 bv-rolling", cur)
	}
	if restarted.Audit().Len() != 2 {
		t.Fatalf("重启后审计链条数 = %d，期望 2", restarted.Audit().Len())
	}
	if err := restarted.Audit().Verify(); err != nil {
		t.Fatalf("重启后审计链校验不过: %v", err)
	}
	// 规则集引用哪一版是哪种算法，重启后也要查得到。
	if alg, ok := restarted.BaselineAlgorithmOf("bv-self"); !ok || alg != AlgorithmSelfPrevWindow {
		t.Fatalf("重启后查 bv-self = %q（%v），期望 %q", alg, ok, AlgorithmSelfPrevWindow)
	}
}

// TestSelectionActivateUnknownVersionRejected 生效一版没登记过的口径 → 拒收。
func TestSelectionActivateUnknownVersionRejected(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Activate("bv-没登记", "设备科 李工", selTime); err == nil {
		t.Fatal("没登记过的版本却生效成功了")
	}
}

// TestSelectionActivateSameVersionNoDuplicateTrail 重复生效同一版不重复记留痕。
//
// 同一件事记两遍，审计链就查不出「到底改了几次」。
func TestSelectionActivateSameVersionNoDuplicateTrail(t *testing.T) {
	arch := NewSelectionArchive("")
	if _, err := arch.Register(selVersion(AlgorithmSelfPrevWindow, "bv-self", "设备科 李工", selTime)); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime); err != nil {
		t.Fatalf("生效失败: %v", err)
	}
	if _, err := arch.Activate("bv-self", "设备科 李工", selTime.AddDate(0, 0, 1)); err != nil {
		t.Fatalf("重复生效失败: %v", err)
	}
	if arch.Audit().Len() != 1 {
		t.Fatalf("审计链条数 = %d，期望 1（重复生效不该再记一条）", arch.Audit().Len())
	}
}

// TestAlgorithmRegistry 三种基线算法登记在册，名字与规则集层对得上。
func TestAlgorithmRegistry(t *testing.T) {
	names := AlgorithmNames()
	want := []string{AlgorithmSelfPrevWindow, AlgorithmPeerWindow, AlgorithmRollingMedian}
	if len(names) != len(want) {
		t.Fatalf("登记在册的基线算法 = %d 个，期望 %d 个", len(names), len(want))
	}
	for i, n := range want {
		if names[i] != n {
			t.Errorf("算法[%d] = %q，期望 %q", i, names[i], n)
		}
		if !IsAlgorithm(n) {
			t.Errorf("IsAlgorithm(%q) = false", n)
		}
	}
	if IsAlgorithm("last_year") {
		t.Error("未登记的算法被判成在册")
	}
	if AlgorithmDisplayName(AlgorithmRollingMedian) != "滚动中位数" {
		t.Errorf("滚动中位数的显示名 = %q", AlgorithmDisplayName(AlgorithmRollingMedian))
	}
}

// TestSelectionParamsSummary 口径摘要要写清各项参数（留痕与界面都用它）。
func TestSelectionParamsSummary(t *testing.T) {
	s := selParams().Summary()
	for _, want := range []string{"窗口 30 天", "valid_days", "weekday", "阈值 0.3", "滚动 3 段"} {
		if !strings.Contains(s, want) {
			t.Errorf("口径摘要里没有 %q: %s", want, s)
		}
	}
}
