package ruleset

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/rules/deviceql"
	"device-utilization-review/internal/verdict"
)

// ChangeKind 一条规则的变更类型。
type ChangeKind string

const (
	// ChangeAdded 新增的规则。
	ChangeAdded ChangeKind = "added"
	// ChangeRemoved 删掉的规则。
	ChangeRemoved ChangeKind = "removed"
	// ChangeChanged 改了口径的规则。
	ChangeChanged ChangeKind = "changed"
)

// RuleChange 一条规则的变更留痕。
//
// 留痕记的是**改了什么字段**，不是「改了规则」四个字 —— 设备科主管
// 要能一眼看出「阈值从 0.3 调到了 0.25」，而不是自己去比两版 YAML。
type RuleChange struct {
	// Kind 变更类型。
	Kind ChangeKind `json:"kind"`
	// RuleID 规则 id。
	RuleID string `json:"rule_id"`
	// Fields 改了哪些字段（expr / for / baseline / threshold / exclusions / labels）。
	Fields []string `json:"fields,omitempty"`
	// Before 变更前摘要（逐字段「字段=取值」拼起来）。
	Before string `json:"before,omitempty"`
	// After 变更后摘要。
	After string `json:"after,omitempty"`
}

// ChangeLog 一版规则集的变更留痕。
type ChangeLog struct {
	// FromVersion 上一版版本号；首次归档时为空。
	FromVersion string `json:"from_version,omitempty"`
	// ToVersion 本版版本号。
	ToVersion string `json:"to_version"`
	// At 归档时点。
	At time.Time `json:"at"`
	// By 谁改的（设备科口径由人书面选定，署谁的名）。
	By string `json:"by"`
	// Summary 一句话说明（人写的）。
	Summary string `json:"summary,omitempty"`
	// Changes 逐条规则的变更。
	Changes []RuleChange `json:"changes,omitempty"`
}

// Empty 判断这次归档有没有实际改动。
func (c *ChangeLog) Empty() bool {
	return c == nil || len(c.Changes) == 0
}

// Describe 把变更留痕渲染成一行行人话。
func (c *ChangeLog) Describe() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.Changes))
	for _, ch := range c.Changes {
		switch ch.Kind {
		case ChangeAdded:
			out = append(out, fmt.Sprintf("新增规则 %s（%s）", ch.RuleID, ch.After))
		case ChangeRemoved:
			out = append(out, fmt.Sprintf("删除规则 %s（%s）", ch.RuleID, ch.Before))
		default:
			out = append(out, fmt.Sprintf("修改规则 %s：%s（%s → %s）",
				ch.RuleID, strings.Join(ch.Fields, "、"), ch.Before, ch.After))
		}
	}
	return out
}

// VersionRecord 一个已归档的规则集版本。
//
// 归档的是**规则内容本身**，不只是版本号：历史结论要按版本重放，
// 光有版本号没有内容是回放不出来的。
type VersionRecord struct {
	// SetID 规则集 id。
	SetID string `json:"rule_set_id"`
	// Version 版本号。
	Version string `json:"version"`
	// EffectiveAt 生效时间。
	EffectiveAt time.Time `json:"effective_at"`
	// BaselineVersion 这一版引用的基线口径版本。
	//
	// 归档的是**口径本身**：只记版本号不记引用的基线口径版本，三个月后
	// 回放历史结论时说不清当时「跟谁比」。
	BaselineVersion string `json:"baseline_version,omitempty"`
	// LoadedAt 归档时点（什么时候被装进来的）。
	LoadedAt time.Time `json:"loaded_at"`
	// LoadedBy 谁装的（署谁的名）。
	LoadedBy string `json:"loaded_by"`
	// Summary 一句话说明。
	Summary string `json:"summary,omitempty"`
	// Description 规则集自述。
	Description string `json:"description,omitempty"`
	// SourcePath 装进来的文件路径。
	SourcePath string `json:"source_path,omitempty"`
	// Rules 该版本的规则内容。
	Rules []Rule `json:"rules"`
	// Completeness 该版本的完备度口径。
	//
	// 归档的是**口径本身**：只记规则不记完备度阈值，三个月后回放历史
	// 结论时说不清「上个月那台为什么判数据不全」。
	Completeness verdict.CompletenessPolicy `json:"completeness"`
	// Change 与上一版的变更留痕；首次归档为 nil。
	Change *ChangeLog `json:"change,omitempty"`
}

// Set 把归档记录还原成可求值的规则集。
func (v *VersionRecord) Set() (*Set, error) {
	set := &Set{
		ID:              v.SetID,
		Version:         v.Version,
		EffectiveAt:     v.EffectiveAt,
		BaselineVersion: v.BaselineVersion,
		Description:     v.Description,
		SourcePath:      v.SourcePath,
		Rules:           append([]Rule(nil), v.Rules...),
		Completeness:    v.Completeness,
	}
	if strings.TrimSpace(set.Completeness.Version) == "" {
		// 老版本档案里没有这一段（口径是后加的）：按默认口径回放，
		// 别让「没有这段」变成「这段坏了」。
		set.Completeness = verdict.DefaultCompletenessPolicy()
	}
	// 表达式重新解析：AST 不落盘（它是接口，落盘了版本一换就编不过），
	// 落盘的是表达式原文，回放时按原文重新解析。
	for i := range set.Rules {
		if set.Rules[i].AST != nil {
			continue
		}
		ast, err := deviceql.Parse(set.Rules[i].Expr)
		if err != nil {
			return nil, newError(CodeInvalidYAML, v.SourcePath, "expr", 0,
				fmt.Sprintf("归档版本 %s 的规则 %s 表达式解析失败：%v", v.Version, set.Rules[i].ID, err), err)
		}
		set.Rules[i].AST = ast
	}
	return set, nil
}

// ruleSnapshot 落盘用的规则快照（AST 不落盘，只留原文）。
type ruleSnapshot struct {
	ID              string            `json:"rule_id"`
	Expr            string            `json:"expr"`
	For             string            `json:"for"`
	ForDuration     time.Duration     `json:"for_duration"`
	Baseline        string            `json:"baseline"`
	BaselineDisplay string            `json:"baseline_display"`
	Threshold       float64           `json:"threshold"`
	Exclusions      []string          `json:"exclusions"`
	Labels          map[string]string `json:"labels"`
}

// archiveFile 落盘文件结构：一个规则集 id 一个文件。
type archiveFile struct {
	SetID         string           `json:"rule_set_id"`
	ActiveVersion string           `json:"active_version,omitempty"`
	Versions      []*VersionRecord `json:"versions"`
}

// Archive 规则集版本档案。
//
// 为什么要有档案：改口径是常态，但「改口径」不能等于「结论随时会变」。
// 每一版口径连同**变更留痕**（谁改的、改了哪些字段）一起归档，
// 旧版本随时可回看，历史结论可按版本重放 —— 三个月后有人问
// 「上个月那台设备为什么判闲置」，答案要能查得到。
//
// 并发：热更新与回看可能同时发生，用一把读写锁保护。
type Archive struct {
	mu       sync.RWMutex
	versions map[string][]*VersionRecord // 规则集 id → 版本列表（归档顺序）
	active   map[string]string           // 规则集 id → 当前生效版本
	dir      string                      // 落盘目录；空串表示只在内存里
}

// NewArchive 建一个版本档案。
//
// dir 为空表示只在内存里跑（测试与一次性体检用）；给了目录就落盘，
// 进程重启后旧版本仍在，可回看也可重放。
func NewArchive(dir string) *Archive {
	return &Archive{
		versions: map[string][]*VersionRecord{},
		active:   map[string]string{},
		dir:      dir,
	}
}

// Register 归档一个规则集版本。
//
// 同一个规则集 id 下版本号重复直接拒收：版本号是回放锚点，
// 重复了就没有锚点可言 —— 两版同名却内容不同，回放时挑哪一版？
func (a *Archive) Register(set *Set, by, summary string, at time.Time) (*VersionRecord, error) {
	if set == nil {
		return nil, newError(CodeFieldMissing, "", "", 0, "规则集是空的", nil)
	}
	if err := set.Validate(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, v := range a.versions[set.ID] {
		if v.Version == set.Version {
			return nil, newError(CodeVersionDuplicate, set.SourcePath, "version", 0,
				fmt.Sprintf("规则集 %s 的版本 %s 已经归档过了；换一个版本号再装", set.ID, set.Version), nil)
		}
	}
	rec := &VersionRecord{
		SetID:           set.ID,
		Version:         set.Version,
		EffectiveAt:     set.EffectiveAt,
		BaselineVersion: set.BaselineVersion,
		LoadedAt:        at.UTC(),
		LoadedBy:        by,
		Summary:         summary,
		Description:     set.Description,
		SourcePath:      set.SourcePath,
		Rules:           append([]Rule(nil), set.Rules...),
		Completeness:    set.Completeness,
	}
	// 变更留痕：与同一规则集 id 的上一版比。
	if prev := a.latestLocked(set.ID); prev != nil {
		changes := DiffRules(prev.Rules, set.Rules)
		changes = append(changes, DiffCompleteness(prev.Completeness, set.Completeness)...)
		rec.Change = &ChangeLog{
			FromVersion: prev.Version,
			ToVersion:   set.Version,
			At:          at.UTC(),
			By:          by,
			Summary:     summary,
			Changes:     changes,
		}
	} else {
		rec.Change = &ChangeLog{ToVersion: set.Version, At: at.UTC(), By: by, Summary: summary}
	}
	a.versions[set.ID] = append(a.versions[set.ID], rec)
	if err := a.saveLocked(set.ID); err != nil {
		return nil, err
	}
	return rec, nil
}

// Activate 把某个已归档版本设为当前生效版本。
func (a *Archive) Activate(setID, version string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	found := false
	for _, v := range a.versions[setID] {
		if v.Version == version {
			found = true
			break
		}
	}
	if !found {
		return newError(CodeVersionUnknown, "", "version", 0,
			fmt.Sprintf("规则集 %s 没有归档过版本 %s", setID, version), nil)
	}
	a.active[setID] = version
	return a.saveLocked(setID)
}

// Current 取当前生效版本；没有则返回 false。
func (a *Archive) Current(setID string) (*VersionRecord, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	ver, ok := a.active[setID]
	if !ok {
		return nil, false
	}
	for _, v := range a.versions[setID] {
		if v.Version == ver {
			return v, true
		}
	}
	return nil, false
}

// ActiveVersion 取当前生效版本号；没有则返回空串。
func (a *Archive) ActiveVersion(setID string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.active[setID]
}

// Version 按版本号取一份归档（旧版本回看）。
func (a *Archive) Version(setID, version string) (*VersionRecord, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, v := range a.versions[setID] {
		if v.Version == version {
			return v, nil
		}
	}
	return nil, newError(CodeVersionUnknown, "", "version", 0,
		fmt.Sprintf("规则集 %s 没有归档过版本 %s；已归档的版本：%s",
			setID, version, strings.Join(a.versionNamesLocked(setID), " / ")), nil)
}

// History 取某个规则集的全部版本（按归档顺序）。
func (a *Archive) History(setID string) []*VersionRecord {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*VersionRecord, len(a.versions[setID]))
	copy(out, a.versions[setID])
	return out
}

// SetIDs 列出去过哪些规则集 id。
func (a *Archive) SetIDs() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]string, 0, len(a.versions))
	for id := range a.versions {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// latestLocked 取最新归档的版本（调用方持锁）。
func (a *Archive) latestLocked(setID string) *VersionRecord {
	list := a.versions[setID]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

// versionNamesLocked 列出版本号（调用方持锁）。
func (a *Archive) versionNamesLocked(setID string) []string {
	out := make([]string, 0, len(a.versions[setID]))
	for _, v := range a.versions[setID] {
		out = append(out, v.Version)
	}
	return out
}

// DiffRules 比两版规则，产出逐条变更。
//
// 逐字段比而不是整条比：规则集里改了一个标签（labels）不该被报成
// 「口径变了」—— 口径是阈值、基线、持续时长与表达式，标签只是分类。
func DiffRules(oldRules, newRules []Rule) []RuleChange {
	oldByID := map[string]Rule{}
	for _, r := range oldRules {
		oldByID[r.ID] = r
	}
	newByID := map[string]Rule{}
	for _, r := range newRules {
		newByID[r.ID] = r
	}
	var out []RuleChange
	for _, r := range newRules {
		prev, ok := oldByID[r.ID]
		if !ok {
			out = append(out, RuleChange{Kind: ChangeAdded, RuleID: r.ID, After: ruleSummary(r)})
			continue
		}
		if fields := changedFields(prev, r); len(fields) > 0 {
			out = append(out, RuleChange{
				Kind:   ChangeChanged,
				RuleID: r.ID,
				Fields: fields,
				Before: ruleSummary(prev),
				After:  ruleSummary(r),
			})
		}
	}
	for _, r := range oldRules {
		if _, ok := newByID[r.ID]; !ok {
			out = append(out, RuleChange{Kind: ChangeRemoved, RuleID: r.ID, Before: ruleSummary(r)})
		}
	}
	return out
}

// changedFields 比出两条规则的差异字段。
func changedFields(a, b Rule) []string {
	var fields []string
	if a.Expr != b.Expr {
		fields = append(fields, "expr")
	}
	if a.For != b.For {
		fields = append(fields, "for")
	}
	if a.Baseline != b.Baseline {
		fields = append(fields, "baseline")
	}
	if a.Threshold != b.Threshold {
		fields = append(fields, "threshold")
	}
	if !sameStrings(a.Exclusions, b.Exclusions) {
		fields = append(fields, "exclusions")
	}
	if !sameLabels(a.Labels, b.Labels) {
		fields = append(fields, "labels")
	}
	return fields
}

// ruleSummary 渲染一条规则的摘要（逐字段「字段=取值」）。
func ruleSummary(r Rule) string {
	parts := []string{
		"expr=" + r.Expr,
		"for=" + r.For,
		"baseline=" + r.Baseline,
		fmt.Sprintf("threshold=%.4g", r.Threshold),
	}
	if len(r.Exclusions) > 0 {
		parts = append(parts, "exclusions="+strings.Join(r.Exclusions, "+"))
	}
	return strings.Join(parts, " ")
}

// sameStrings 比两个字符串列表（顺序无关）。
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// sameLabels 比两张标签表。
func sameLabels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Save 落盘整个档案（一个规则集 id 一个文件）。
func (a *Archive) Save() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.versions {
		if err := a.saveLocked(id); err != nil {
			return err
		}
	}
	return nil
}

// saveLocked 落盘一个规则集 id 的全部版本（调用方持锁）。
//
// 先写临时文件再改名：进程死在写一半时，档案要么是旧的完整文件，
// 要么是新的完整文件，不会是半截 —— 半截档案会让「旧版本可回看」变成空话。
func (a *Archive) saveLocked(setID string) error {
	if a.dir == "" {
		return nil
	}
	if err := os.MkdirAll(a.dir, 0o755); err != nil {
		return newError(CodeFileNotFound, a.dir, "", 0, "版本档案目录建不出来", err)
	}
	payload := archiveFile{SetID: setID, ActiveVersion: a.active[setID], Versions: a.versions[setID]}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return newError(CodeInvalidYAML, a.dir, "", 0, "版本档案序列化失败", err)
	}
	path := filepath.Join(a.dir, setID+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return newError(CodeFileNotFound, path, "", 0, "版本档案写不进去", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return newError(CodeFileNotFound, path, "", 0, "版本档案落盘失败", err)
	}
	return nil
}

// Load 读回档案（进程重启后旧版本仍可回看）。
func (a *Archive) Load() error {
	if a.dir == "" {
		return nil
	}
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return newError(CodeFileNotFound, a.dir, "", 0, "版本档案目录读不出来", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(a.dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return newError(CodeFileNotFound, path, "", 0, "版本档案读不出来", err)
		}
		var payload archiveFile
		if err := json.Unmarshal(data, &payload); err != nil {
			return newError(CodeInvalidYAML, path, "", 0, "版本档案不是合法 JSON", err)
		}
		if payload.SetID == "" {
			return newError(CodeFieldMissing, path, "rule_set_id", 0, "版本档案缺规则集 id", nil)
		}
		a.versions[payload.SetID] = payload.Versions
		if payload.ActiveVersion != "" {
			a.active[payload.SetID] = payload.ActiveVersion
		}
	}
	return nil
}

// MarshalJSON 归档记录落盘时把规则换成快照（AST 不落盘）。
func (v VersionRecord) MarshalJSON() ([]byte, error) {
	snaps := make([]ruleSnapshot, 0, len(v.Rules))
	for _, r := range v.Rules {
		snaps = append(snaps, ruleSnapshot{
			ID:              r.ID,
			Expr:            r.Expr,
			For:             r.For,
			ForDuration:     r.ForDuration,
			Baseline:        r.Baseline,
			BaselineDisplay: r.BaselineDisplay,
			Threshold:       r.Threshold,
			Exclusions:      r.Exclusions,
			Labels:          r.Labels,
		})
	}
	type alias VersionRecord
	return json.Marshal(struct {
		alias
		Rules []ruleSnapshot `json:"rules"`
	}{alias: alias(v), Rules: snaps})
}

// UnmarshalJSON 读回归档记录时把快照还原成规则（AST 留空，回放时再解析）。
func (v *VersionRecord) UnmarshalJSON(data []byte) error {
	type alias VersionRecord
	var shadow struct {
		alias
		Rules []ruleSnapshot `json:"rules"`
	}
	if err := json.Unmarshal(data, &shadow); err != nil {
		return err
	}
	*v = VersionRecord(shadow.alias)
	v.Rules = make([]Rule, 0, len(shadow.Rules))
	for _, s := range shadow.Rules {
		v.Rules = append(v.Rules, Rule{
			ID:              s.ID,
			Expr:            s.Expr,
			For:             s.For,
			ForDuration:     s.ForDuration,
			Baseline:        s.Baseline,
			BaselineDisplay: s.BaselineDisplay,
			Threshold:       s.Threshold,
			Exclusions:      s.Exclusions,
			Labels:          s.Labels,
		})
	}
	return nil
}

// errVersionUnknown 造一个「版本不存在」错误（供包内复用）。
func errVersionUnknown(setID, version string) error {
	return newError(CodeVersionUnknown, "", "version", 0,
		fmt.Sprintf("规则集 %s 没有归档过版本 %s", setID, version), nil)
}
