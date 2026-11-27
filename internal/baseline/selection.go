package baseline

// 基线口径的选定与版本化。
//
// 为什么口径要版本化：闲置判定是「近期日均 < 同期基线 × 阈值」——
// 里面的基线拿哪种算法算、窗口取多长、分母怎么算、阈值取几成，**每一样
// 都是设备科的口径**，不是程序员的实现细节。口径一改，所有「闲置」结论的
// 解释都跟着改；口径不落到版本上，三个月后没人说得清「上个月那台设备
// 为什么判闲置」。
//
// 三条纪律：
//
//  1. **口径是显式选定的，不是默认的**：没有选定就没有参照系，闲置规则
//     不启用。程序不替科室挑一种算法默默跑起来。
//  2. **一次只让一种基线生效**：档案里只有一个「当前生效」的口径版本。
//     换算法就是换版本，换版本留痕。
//  3. **每次选定都留痕**：谁、什么时候、从哪种基线改成哪种、改了哪些参数，
//     全部进追加式审计链 —— 只增不改，哈希链可校验。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// 口径档案登记的五类失败（哨兵错误）。
//
// 为什么带哨兵：调用方（命令行、界面）要按失败原因给**不同的错误码** ——
// 「版本号重复」和「版本号写法不合法」改法完全不同，靠匹配错误文案来
// 分类迟早改错。
var (
	// ErrVersionDuplicate 版本号重复登记。
	ErrVersionDuplicate = errors.New("口径版本号重复")
	// ErrVersionInvalid 版本号写法不合法。
	ErrVersionInvalid = errors.New("口径版本号不合法")
	// ErrAlgorithmUnknown 基线算法未登记。
	ErrAlgorithmUnknown = errors.New("基线算法未登记")
	// ErrSelectedByMissing 没写选定人。
	ErrSelectedByMissing = errors.New("口径版本没写选定人")
	// ErrEffectiveAtMissing 没写生效时间。
	ErrEffectiveAtMissing = errors.New("口径版本没写生效时间")
)

// ValidateVersion 校验口径版本号写法（命令行登记前先查一遍，给出准确错误码）。
func ValidateVersion(version string) error {
	if !selectionVersionPattern.MatchString(version) {
		return fmt.Errorf("%w：%q（只允许字母、数字、点、短横线，最长 32 字符）",
			ErrVersionInvalid, version)
	}
	return nil
}

// AlgorithmNames 返回登记在册的基线算法名（副本，顺序固定）。
//
// 顺序即展示顺序：自身同期排第一 —— 它是最容易向设备科解释清楚的一种。
func AlgorithmNames() []string {
	return []string{AlgorithmSelfPrevWindow, AlgorithmPeerWindow, AlgorithmRollingMedian}
}

// IsAlgorithm 判断名字是不是登记在册的基线算法。
func IsAlgorithm(name string) bool {
	for _, n := range AlgorithmNames() {
		if n == name {
			return true
		}
	}
	return false
}

// AlgorithmDisplayName 基线算法的中文显示名（界面与清单里给人看）。
func AlgorithmDisplayName(name string) string {
	switch name {
	case AlgorithmSelfPrevWindow:
		return "自身同期"
	case AlgorithmPeerWindow:
		return "同类设备同期"
	case AlgorithmRollingMedian:
		return "滚动中位数"
	default:
		return name
	}
}

// 口径版本号的形状：字母或数字开头，后跟字母、数字、点、短横线，最长 32 字符。
var selectionVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,31}$`)

// SelectionParams 一次选定里定下来的口径参数。
//
// 这些都是设备科写进 YAML 的那几项：窗口取多长、滚动中位数取几段、
// 分母怎么算、窗口怎么对齐、阈值取几成、样本与缺口的下限。
type SelectionParams struct {
	// WindowDays 近期窗口天数；基线窗口与之等长。
	WindowDays int `json:"window_days"`
	// WindowCount 滚动中位数取近几段等长窗口（仅滚动中位数用）。
	WindowCount int `json:"window_count,omitempty"`
	// Denominator 日均分母口径。
	Denominator Denominator `json:"denominator"`
	// Alignment 基线窗口对齐方式。
	Alignment Alignment `json:"alignment"`
	// Threshold 闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// MinSampleDays 基线最少有效采样日。
	MinSampleDays int `json:"min_sample_days,omitempty"`
	// MaxGapDays 基线允许的最长连续采集缺口天数。
	MaxGapDays int `json:"max_gap_days,omitempty"`
}

// Summary 渲染口径参数摘要（一行，给变更留痕用）。
func (p SelectionParams) Summary() string {
	parts := []string{
		fmt.Sprintf("窗口 %d 天", p.WindowDays),
		fmt.Sprintf("分母 %s", p.Denominator),
		fmt.Sprintf("对齐 %s", p.Alignment),
		fmt.Sprintf("阈值 %.4g", p.Threshold),
	}
	if p.WindowCount > 0 {
		parts = append(parts, fmt.Sprintf("滚动 %d 段", p.WindowCount))
	}
	if p.MinSampleDays > 0 {
		parts = append(parts, fmt.Sprintf("最少采样 %d 天", p.MinSampleDays))
	}
	if p.MaxGapDays > 0 {
		parts = append(parts, fmt.Sprintf("最长缺口 %d 天", p.MaxGapDays))
	}
	return strings.Join(parts, " / ")
}

// SelectionChange 一次口径变更的留痕。
//
// 留痕记的是**从哪种基线改成哪种、哪些参数动了**，不是「改了口径」四个字。
type SelectionChange struct {
	// FromAlgorithm 变更前的基线算法（首次选定时为空）。
	FromAlgorithm string `json:"from_algorithm,omitempty"`
	// ToAlgorithm 变更后的基线算法。
	ToAlgorithm string `json:"to_algorithm"`
	// FromVersion 变更前的口径版本（首次选定时为空）。
	FromVersion string `json:"from_version,omitempty"`
	// ToVersion 变更后的口径版本。
	ToVersion string `json:"to_version"`
	// At 变更时点。
	At time.Time `json:"at"`
	// By 谁改的（署谁的名）。
	By string `json:"by"`
	// Fields 改了哪些参数。
	Fields []string `json:"fields,omitempty"`
	// Before 变更前的口径摘要。
	Before string `json:"before,omitempty"`
	// After 变更后的口径摘要。
	After string `json:"after,omitempty"`
}

// Selection 一次基线口径的选定。
type Selection struct {
	// Algorithm 选定的基线算法名。
	Algorithm string `json:"algorithm"`
	// AlgorithmDisplay 中文显示名。
	AlgorithmDisplay string `json:"algorithm_display,omitempty"`
	// Version 口径版本号：规则集引用的是它。
	Version string `json:"version"`
	// EffectiveAt 生效时间。
	EffectiveAt time.Time `json:"effective_at"`
	// SelectedBy 谁选定的（署谁的名）。
	SelectedBy string `json:"selected_by"`
	// Summary 一句话说明（人写的）。
	Summary string `json:"summary,omitempty"`
	// Params 这一版定下来的口径参数。
	Params SelectionParams `json:"params"`
	// Change 与上一版生效口径的变更留痕；首次生效时为空。
	Change *SelectionChange `json:"change,omitempty"`
}

// ParamsSummary 渲染这一版的口径摘要。
func (s *Selection) ParamsSummary() string {
	return s.Params.Summary()
}

// selectionFile 落盘文件结构。
type selectionFile struct {
	// ActiveVersion 当前生效的口径版本（一次只让一种基线生效）。
	ActiveVersion string `json:"active_version,omitempty"`
	// Selections 已登记的口径版本（登记顺序）。
	Selections []*Selection `json:"selections"`
}

// SelectionArchive 基线口径版本档案。
//
// 为什么要有档案：口径是常态会改的东西，但「改口径」不能等于「结论随时
// 会变」。每一版口径连同**变更留痕**一起归档，旧版本随时可回看 ——
// 规则集引用的具体版本要能查到它定下来时是什么参数。
//
// 并发：选定与回看可能同时发生，用一把读写锁保护。
type SelectionArchive struct {
	mu         sync.RWMutex
	selections []*Selection
	active     string
	dir        string
	audit      *AuditTrail
}

// 落盘文件名。
const (
	// SelectionArchiveFile 口径档案文件名。
	SelectionArchiveFile = "selections.json"
	// SelectionAuditFile 口径变更审计链文件名。
	SelectionAuditFile = "audit-chain.jsonl"
)

// NewSelectionArchive 建一个口径档案。
//
// dir 为空表示只在内存里跑（测试与一次性体检用）；给了目录就落盘，
// 进程重启后旧版本仍在，可回看也可查变更留痕。
func NewSelectionArchive(dir string) *SelectionArchive {
	a := &SelectionArchive{dir: dir}
	if dir != "" {
		a.audit = NewAuditTrail(filepath.Join(dir, SelectionAuditFile))
	} else {
		a.audit = NewAuditTrail("")
	}
	return a
}

// Audit 返回档案挂着的审计链（供校验与查询）。
func (a *SelectionArchive) Audit() *AuditTrail { return a.audit }

// Register 登记一版口径。
//
// 登记只是「归档」，还不生效 —— 生效由 Activate 决定。同一个版本号登记两次
// 直接拒收：版本号是回放锚点，重复了就没有锚点可言。
func (a *SelectionArchive) Register(sel *Selection) (*Selection, error) {
	if sel == nil {
		return nil, fmt.Errorf("口径版本是空的")
	}
	if !IsAlgorithm(sel.Algorithm) {
		return nil, fmt.Errorf("%w：%q；登记在册的是：%s",
			ErrAlgorithmUnknown, sel.Algorithm, strings.Join(AlgorithmNames(), " / "))
	}
	if !selectionVersionPattern.MatchString(sel.Version) {
		return nil, fmt.Errorf("%w：%q（只允许字母、数字、点、短横线，最长 32 字符）", ErrVersionInvalid, sel.Version)
	}
	if strings.TrimSpace(sel.SelectedBy) == "" {
		return nil, fmt.Errorf("%w：口径版本 %s 得署谁的名", ErrSelectedByMissing, sel.Version)
	}
	if sel.EffectiveAt.IsZero() {
		return nil, fmt.Errorf("%w：口径版本 %s", ErrEffectiveAtMissing, sel.Version)
	}
	if sel.AlgorithmDisplay == "" {
		sel.AlgorithmDisplay = AlgorithmDisplayName(sel.Algorithm)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.selections {
		if s.Version == sel.Version {
			return nil, fmt.Errorf("%w：口径版本 %s 已经登记过了；换一个版本号再登记",
				ErrVersionDuplicate, sel.Version)
		}
	}
	cp := *sel
	cp.EffectiveAt = sel.EffectiveAt.UTC()
	a.selections = append(a.selections, &cp)
	if err := a.saveLocked(); err != nil {
		a.selections = a.selections[:len(a.selections)-1]
		return nil, err
	}
	return &cp, nil
}

// Activate 让某一版口径生效。
//
// **一次只让一种基线生效**：档案里只有一个当前生效的版本。换成另一种算法
// 就是换版本，换版本要留痕 —— 谁、什么时候、从哪种改成哪种、哪些参数动了。
//
// 生效同一版（重复指定）不重复记留痕：同一件事记两遍，审计链就查不出
// 「到底改了几次」。
func (a *SelectionArchive) Activate(version string, by string, at time.Time) (*Selection, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	var target *Selection
	for _, s := range a.selections {
		if s.Version == version {
			target = s
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("口径版本 %s 没登记过；已登记的版本：%s",
			version, strings.Join(a.versionNamesLocked(), " / "))
	}
	if a.active == version {
		return target, nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	var prev *Selection
	if a.active != "" {
		for _, s := range a.selections {
			if s.Version == a.active {
				prev = s
				break
			}
		}
	}

	change := &SelectionChange{
		ToAlgorithm: target.Algorithm,
		ToVersion:   target.Version,
		At:          at.UTC(),
		By:          by,
		After:       target.Params.Summary(),
	}
	if prev != nil {
		change.FromAlgorithm = prev.Algorithm
		change.FromVersion = prev.Version
		change.Before = prev.Params.Summary()
		change.Fields = changedSelectionFields(prev.Params, target.Params)
	}
	target.Change = change
	a.active = version

	entry := AuditEntry{
		At:            at.UTC(),
		By:            firstNonEmpty(strings.TrimSpace(by), target.SelectedBy),
		Event:         AuditEventBaselineSelection,
		FromAlgorithm: change.FromAlgorithm,
		ToAlgorithm:   change.ToAlgorithm,
		FromVersion:   change.FromVersion,
		ToVersion:     change.ToVersion,
		Summary:       firstNonEmpty(target.Summary, change.After),
		Fields:        change.Fields,
	}
	if _, err := a.audit.Append(entry); err != nil {
		a.active = ""
		return nil, fmt.Errorf("口径变更留痕写不进去，生效已撤回: %w", err)
	}
	if err := a.saveLocked(); err != nil {
		a.active = ""
		return nil, err
	}
	return target, nil
}

// Current 取当前生效的口径版本。
func (a *SelectionArchive) Current() (*Selection, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.active == "" {
		return nil, false
	}
	for _, s := range a.selections {
		if s.Version == a.active {
			return s, true
		}
	}
	return nil, false
}

// ActiveVersion 取当前生效的口径版本号；没有则返回空串。
func (a *SelectionArchive) ActiveVersion() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.active
}

// Version 按版本号取一份已登记的口径（旧版本回看）。
func (a *SelectionArchive) Version(version string) (*Selection, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, s := range a.selections {
		if s.Version == version {
			return s, nil
		}
	}
	return nil, fmt.Errorf("口径版本 %s 没登记过；已登记的版本：%s",
		version, strings.Join(a.versionNamesLocked(), " / "))
}

// BaselineAlgorithmOf 取某个口径版本对应的基线算法。
//
// 给规则集引用校验用：规则集写「用这一版口径」，这里回「这一版是哪种算法」，
// 两者对不上就是引用错了。
func (a *SelectionArchive) BaselineAlgorithmOf(version string) (string, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, s := range a.selections {
		if s.Version == version {
			return s.Algorithm, true
		}
	}
	return "", false
}

// History 取全部已登记的口径版本（按登记顺序）。
func (a *SelectionArchive) History() []*Selection {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*Selection, len(a.selections))
	copy(out, a.selections)
	return out
}

// Save 落盘档案。
func (a *SelectionArchive) Save() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saveLocked()
}

// saveLocked 落盘档案（调用方持锁）。
//
// 先写临时文件再改名：进程死在写一半时，档案要么是旧的完整文件，
// 要么是新的完整文件，不会是半截 —— 半截档案会让「旧版本可回看」变成空话。
func (a *SelectionArchive) saveLocked() error {
	if a.dir == "" {
		return nil
	}
	if err := os.MkdirAll(a.dir, 0o755); err != nil {
		return fmt.Errorf("口径档案目录 %s 建不出来: %w", a.dir, err)
	}
	payload := selectionFile{ActiveVersion: a.active, Selections: a.selections}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("口径档案序列化失败: %w", err)
	}
	path := filepath.Join(a.dir, SelectionArchiveFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("口径档案写不进去: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("口径档案落盘失败: %w", err)
	}
	return nil
}

// Load 读回档案与审计链（进程重启后旧版本仍可回看）。
func (a *SelectionArchive) Load() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.dir == "" {
		return nil
	}
	path := filepath.Join(a.dir, SelectionArchiveFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return a.audit.Load()
		}
		return fmt.Errorf("口径档案 %s 读不出来: %w", path, err)
	}
	var payload selectionFile
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("口径档案 %s 不是合法 JSON: %w", path, err)
	}
	a.selections = payload.Selections
	a.active = payload.ActiveVersion
	return a.audit.Load()
}

// versionNamesLocked 列出版本号（调用方持锁）。
func (a *SelectionArchive) versionNamesLocked() []string {
	out := make([]string, 0, len(a.selections))
	for _, s := range a.selections {
		out = append(out, s.Version)
	}
	sort.Strings(out)
	return out
}

// changedSelectionFields 比出两版口径的参数差异。
func changedSelectionFields(a, b SelectionParams) []string {
	var fields []string
	if a.WindowDays != b.WindowDays {
		fields = append(fields, "window_days")
	}
	if a.WindowCount != b.WindowCount {
		fields = append(fields, "window_count")
	}
	if a.Denominator != b.Denominator {
		fields = append(fields, "denominator")
	}
	if a.Alignment != b.Alignment {
		fields = append(fields, "alignment")
	}
	if a.Threshold != b.Threshold {
		fields = append(fields, "threshold")
	}
	if a.MinSampleDays != b.MinSampleDays {
		fields = append(fields, "min_sample_days")
	}
	if a.MaxGapDays != b.MaxGapDays {
		fields = append(fields, "max_gap_days")
	}
	return fields
}

// firstNonEmpty 取第一个非空串。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
