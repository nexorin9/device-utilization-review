// Package ruleset 是声明式规则集的加载与校验层。
//
// 为什么规则集要单独一层：判定口径属于**设备科**，不属于程序员。
// 阈值取几成、基线拿哪种算法比、连续多少天才算闲置 —— 这三件事设备科要
// 能自己写在 YAML 里，改完自己看得出改了什么。程序员的接口是
// `Load(path) → []Rule`，设备科的接口是「一个能读懂的 YAML 文件」。
//
// 这一层只做三件事，**一件求值的事都不做**：
//
//  1. **加载**：把 YAML 读成规则对象列表（一个规则集 = 一个文件，
//     一个规则集里有多条规则，每条有稳定 rule_id）。
//  2. **校验**：六类字段（expr / for / baseline / threshold / exclusions /
//     labels）逐项过一遍。写坏了要给**字段级**提示：错在哪个文件的哪个
//     字段、错成什么样、该怎么改 —— 不是「规则加载失败」。
//  3. **只读**：加载完得到一个可校验的规则对象列表，后续怎么用（求值、
//     热加载闸门、离线单测）是别的层的事。**加载时不执行任何规则** ——
//     加载阶段就出结论，等于没人复核就下判断。
//
// 几条纪律：
//
//  1. **不吞错也不炸**：任何输入都不 panic。规则集加载失败必须是一句
//     照着就能改的提示。
//  2. **缺字段不给默认值**：阈值留空就是「口径没定」，不是「阈值 = 0」。
//     静默补默认值是这类系统最阴险的失败方式 —— 规则「看着配了，
//     其实没生效」。
//  3. **口径必须显式**：基线算法名不在登记表里就报错。基线是设备科
//     书面选定的口径，产品不替科室选。
package ruleset

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/rules/deviceql"
	"device-utilization-review/internal/verdict"
)

// Set 是加载后的规则集（只读）。
//
// 字段导出但**约定只读**：加载完的规则对象不允许再改。要改口径就改
// YAML 重新加载 —— 改了内存里的对象却不落文件，审计链上的规则版本与
// 实际口径就对不上了。
type Set struct {
	// ID 规则集 id（与文件名一致，见 config/rules/README.md）。
	ID string
	// Version 规则集版本号：每条判定都记录产出它的版本，历史结论可按版本回放。
	Version string
	// EffectiveAt 生效时间：这一期按哪版口径算，看它。
	EffectiveAt time.Time
	// BaselineVersion 规则集引用的**基线口径版本**。
	//
	// 为什么规则集要引用一个具体的口径版本：基线算法（自身同期 / 同类设备
	// 同期 / 滚动中位数）连同窗口、分母、阈值是**设备科的口径**，口径会改。
	// 规则集只写「baseline: self_prev_window」等于只写了算法名 —— 哪天
	// 窗口从 30 天改成 60 天，这条规则集还是原来那条，历史结论就再也
	// 解释不清。引用一个具体版本，「上个月那台设备为什么判闲置」才答得出来。
	BaselineVersion string
	// Description 一句话说明（给人看的）。
	Description string
	// Rules 规则列表，按 YAML 原顺序。
	Rules []Rule
	// Completeness 完备度口径（R7）：数据不全时不出闲置结论的判据。
	//
	// 它是**规则集的一部分**，不是运行参数：阈值改了就是改了口径，
	// 历史结论要重跑，必须落到版本号上（见热更新闸门）。规则集里没写
	// completeness 段时用默认口径。
	Completeness verdict.CompletenessPolicy
	// SourcePath 规则集文件路径（从字节流加载时可能为空）。
	SourcePath string
}

// Rule 一条规则。
type Rule struct {
	// ID 稳定规则 id：审计链与工单文案都引用它。
	ID string
	// Expr 判定表达式原文。
	Expr string
	// AST 表达式语法树（已解析，求值器直接吃它）。
	//
	// 加载时就解析好：表达式写错要在加载阶段报出来，而不是等到半夜
	// 跑批时才发现 —— 那时候已经没人记得改过什么。
	AST deviceql.Expr
	// For 持续时长原文（如 7d）。
	For string
	// ForDuration 持续时长：命中须连续满足这么久才进 firing。
	ForDuration time.Duration
	// Baseline 基线算法名（登记在册的那一个）。
	Baseline string
	// BaselineDisplay 基线算法中文名（界面与清单里给人看）。
	BaselineDisplay string
	// Threshold 闲置阈值比例：近期日均 < 基线 × 阈值。
	Threshold float64
	// Exclusions 排除态（调拨在途 / 返修停机 / 季节性停用 / 观察期未满）。
	Exclusions []string
	// Labels 标签：界面分组与导出分类用。
	Labels map[string]string
}

// LabelsCopy 返回标签表的副本。
//
// 标签表是 map，直接给出会被调用方改掉 —— 规则集是只读的。
func (r Rule) LabelsCopy() map[string]string {
	out := make(map[string]string, len(r.Labels))
	for k, v := range r.Labels {
		out[k] = v
	}
	return out
}

// Rule 按 id 取一条规则；没有则返回 false。
func (s *Set) Rule(id string) (Rule, bool) {
	for _, r := range s.Rules {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}

// Validate 重新校验一个已加载的规则集。
//
// 加载时已经校验过一遍；这个方法给「对象被别处改过」的情况兜底 ——
// 拿到一个规则集对象，问它自己还成不成立。热加载闸门（改口径先过校验）
// 用的就是这条。
func (s *Set) Validate() error {
	if s == nil {
		return newError(CodeFieldMissing, "", "", 0, "规则集是空的", nil)
	}
	if strings.TrimSpace(s.ID) == "" {
		return newError(CodeIDInvalid, s.SourcePath, "rule_set_id", 0, "规则集 id 不能为空", nil)
	}
	if !idPattern.MatchString(s.ID) {
		return newError(CodeIDInvalid, s.SourcePath, "rule_set_id", 0,
			fmt.Sprintf("规则集 id %q 不合法（只允许字母、数字、点、下划线、短横线，且以字母或数字开头）", s.ID), nil)
	}
	if err := validateVersion(s.Version, s.SourcePath); err != nil {
		return err
	}
	if s.EffectiveAt.IsZero() {
		return newError(CodeEffectiveAtInvalid, s.SourcePath, "effective_at", 0,
			"规则集生效时间不能为空", nil)
	}
	if len(s.Rules) == 0 {
		return newError(CodeFieldMissing, s.SourcePath, "rules", 0,
			"规则集里至少要有一条规则", nil)
	}
	seen := make(map[string]bool, len(s.Rules))
	for i, r := range s.Rules {
		path := fmt.Sprintf("rules[%d]", i)
		if err := validateRuleValues(r, path, s.SourcePath); err != nil {
			return err
		}
		if seen[r.ID] {
			return newError(CodeIDDuplicate, s.SourcePath, joinPath(path, "rule_id"), 0,
				fmt.Sprintf("规则 id %q 在同一个规则集里出现了两次；重复的 id 会让审计链分不清是哪条规则出的结论", r.ID), nil)
		}
		seen[r.ID] = true
	}
	if err := validateSingleBaseline(s.Rules, s.SourcePath); err != nil {
		return err
	}
	// 完备度口径：手搓出来的规则集对象可能没设这一段（零值），按默认口径校验。
	policy := s.Completeness
	if strings.TrimSpace(policy.Version) == "" {
		policy = verdict.DefaultCompletenessPolicy()
	}
	if err := policy.Validate(); err != nil {
		return newError(CodeFieldTypeInvalid, s.SourcePath, "completeness", 0, err.Error(), err)
	}
	return nil
}

// validateSingleBaseline 一个规则集里只允许一种基线算法。
//
// 为什么：一份《设备使用情况与闲置设备清单》只能有一种口径。两种基线混在
// 同一个规则集里，同一张表上「跟谁比」逐行都不一样 —— 设备科问「这一行
// 为什么判闲置」，答案得逐行给，还不能说两句话（一半说跟自己的上一段比，
// 一半说跟同侪比）。要么拆成两个规则集分别出清单，要么统一成一种基线。
func validateSingleBaseline(rules []Rule, source string) error {
	byAlg := map[string][]string{}
	for _, r := range rules {
		byAlg[r.Baseline] = append(byAlg[r.Baseline], r.ID)
	}
	if len(byAlg) <= 1 {
		return nil
	}
	algs := make([]string, 0, len(byAlg))
	for a := range byAlg {
		algs = append(algs, a)
	}
	sort.Strings(algs)
	parts := make([]string, 0, len(algs))
	for _, a := range algs {
		parts = append(parts, fmt.Sprintf("%s（%s）用在规则 %s",
			a, algorithmDisplay(a), strings.Join(byAlg[a], " / ")))
	}
	return newError(CodeBaselineConflict, source, "rules[*].baseline", 0,
		fmt.Sprintf("一个规则集里出现了 %d 种基线算法：%s；一份清单只能有一种口径 —— 拆成两个规则集分别跑，或统一成同一种基线",
			len(algs), strings.Join(parts, "；")), nil)
}

// 规则 id / 规则集 id 的形状：字母或数字开头，后跟字母、数字、点、下划线、
// 短横线，最长 64 字符。
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// 标签键的形状：小写字母开头，后跟小写字母、数字、下划线，最长 32 字符。
var labelKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// 版本号的形状：字母、数字、点、短横线，最长 32 字符。
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,31}$`)

// 标签条数与取值长度的上限。
const (
	// MaxLabels 单条规则最多带多少个标签。
	MaxLabels = 16
	// MaxLabelValueLen 标签取值最长多少字符。
	MaxLabelValueLen = 128
	// MaxForDuration 持续时长的上限：一年。再长就不是「持续多少天」，
	// 而是「这台机器一直不用」—— 那是另一类结论，不该由 for 表达。
	MaxForDuration = 365 * 24 * time.Hour
)

// Load 从文件加载一个规则集。
//
// 文件名即规则集 id（config/rules/README.md 的约定）：文件名与文件里
// 声明的 rule_set_id 对不上就报错 —— 规则集以文件为单位热更新，
// 对不上号会让界面、审计链与版本回放各说各的。
func Load(path string) (*Set, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newError(CodeFileNotFound, path, "", 0,
				"规则集文件不存在；规则目录配错了，或文件还没部署上去", err)
		}
		return nil, newError(CodeFileNotFound, path, "", 0,
			"规则集文件读不出来", err)
	}
	set, err := LoadBytes(data, path)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if base != set.ID {
		return nil, newError(CodeIDMismatch, path, "rule_set_id", 0,
			fmt.Sprintf("规则集 id 是 %q，与文件名 %q 对不上；文件名即规则集 id，改一处就行", set.ID, base), nil)
	}
	return set, nil
}

// LoadBytes 从字节流加载一个规则集。
//
// source 只是错误提示里的文件名；传空串也行。
func LoadBytes(data []byte, source string) (*Set, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, newError(CodeInvalidYAML, source, "", 0,
			fmt.Sprintf("不是合法的 YAML：%v", err), err)
	}
	root := &doc
	if root.Kind == 0 {
		return nil, newError(CodeInvalidYAML, source, "", 0,
			"文件是空的：一个规则集至少要有一张「键: 值」的表", nil)
	}
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, newError(CodeInvalidYAML, source, "", 0, "文件是空的", nil)
		}
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil, newError(CodeFieldTypeInvalid, source, "", root.Line,
			fmt.Sprintf("规则集顶层应该是一张「键: 值」的表，实际是 %s", kindName(root.Kind)), nil)
	}

	f, err := newFields(root, "", source, topLevelKeys)
	if err != nil {
		return nil, err
	}
	// 顶层未知字段先报：拼错的字段比少写的字段更该先改。
	if err := f.checkUnknown(); err != nil {
		return nil, err
	}

	set := &Set{SourcePath: source, Completeness: verdict.DefaultCompletenessPolicy()}

	// rule_set_id
	e, err := f.require("rule_set_id")
	if err != nil {
		return nil, err
	}
	set.ID, err = f.rawText(e, "rule_set_id")
	if err != nil {
		return nil, err
	}
	if !idPattern.MatchString(set.ID) {
		return nil, newError(CodeIDInvalid, source, "rule_set_id", e.line,
			fmt.Sprintf("规则集 id %q 不合法（只允许字母、数字、点、下划线、短横线，且以字母或数字开头）", set.ID), nil)
	}

	// version
	e, err = f.require("version")
	if err != nil {
		return nil, err
	}
	set.Version, err = f.rawText(e, "version")
	if err != nil {
		return nil, err
	}
	if err := validateVersion(set.Version, source); err != nil {
		return nil, err
	}

	// effective_at
	e, err = f.require("effective_at")
	if err != nil {
		return nil, err
	}
	atText, err := f.rawText(e, "effective_at")
	if err != nil {
		return nil, err
	}
	at, perr := time.Parse(time.RFC3339, atText)
	if perr != nil {
		return nil, newError(CodeEffectiveAtInvalid, source, "effective_at", e.line,
			fmt.Sprintf("生效时间 %q 不是 RFC3339 写法（如 2026-01-15T00:00:00Z）", atText), perr)
	}
	set.EffectiveAt = at.UTC()

	// baseline_version
	//
	// 必填：口径要落到具体版本上。没有它，「跟谁比」就只是算法名，
	// 改了参数没人说得清，审计链上的口径版本与实际口径也对不上。
	verEntry, hasVer := f.optional("baseline_version")
	if !hasVer {
		return nil, newError(CodeBaselineVersionInvalid, source, "baseline_version", 0,
			"规则集没引用基线口径版本：口径要落到具体版本上（写 baseline_version: <版本号>，版本由设备科选定后登记）", nil)
	}
	e = verEntry
	if isNull(e.value) {
		return nil, newError(CodeBaselineVersionInvalid, source, "baseline_version", e.line,
			"规则集没引用基线口径版本：口径要落到具体版本上（写 baseline_version: <版本号>）", nil)
	}
	set.BaselineVersion, err = f.rawText(e, "baseline_version")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(set.BaselineVersion) == "" {
		return nil, newError(CodeBaselineVersionInvalid, source, "baseline_version", e.line,
			"基线口径版本不能为空：空版本等于没有口径版本", nil)
	}
	if !versionPattern.MatchString(set.BaselineVersion) {
		return nil, newError(CodeBaselineVersionInvalid, source, "baseline_version", e.line,
			fmt.Sprintf("基线口径版本号 %q 不合法（只允许字母、数字、点、短横线）", set.BaselineVersion), nil)
	}

	// description（选填）
	if e, ok := f.optional("description"); ok {
		if !isNull(e.value) {
			set.Description, err = f.rawText(e, "description")
			if err != nil {
				return nil, err
			}
		}
	}

	// completeness（选填）：完备度口径段。没写就用默认口径。
	if e, ok := f.optional("completeness"); ok && !isNull(e.value) {
		policy, err := parseCompleteness(e.value, source)
		if err != nil {
			return nil, err
		}
		set.Completeness = policy
	}

	// rules
	e, err = f.require("rules")
	if err != nil {
		return nil, err
	}
	if e.value.Kind != yaml.SequenceNode {
		return nil, newError(CodeFieldTypeInvalid, source, "rules", e.line,
			fmt.Sprintf("rules 应该是一个列表（每条规则用 - 开头），实际是 %s", kindName(e.value.Kind)), nil)
	}
	if len(e.value.Content) == 0 {
		return nil, newError(CodeFieldMissing, source, "rules", e.line,
			"规则集里至少要有一条规则", nil)
	}
	for i, item := range e.value.Content {
		rule, err := parseRule(item, i, source)
		if err != nil {
			return nil, err
		}
		set.Rules = append(set.Rules, rule)
	}

	if err := set.Validate(); err != nil {
		return nil, err
	}
	return set, nil
}

// 顶层与规则层各自认识的键名。
var (
	topLevelKeys = []string{"rule_set_id", "version", "effective_at", "baseline_version", "description", "completeness", "rules"}
	ruleKeys     = []string{"rule_id", "expr", "for", "baseline", "threshold", "exclusions", "labels"}
)

// BaselineVersionResolver 解析一个基线口径版本 → 它是哪种基线算法。
//
// 由口径档案（internal/baseline 的 SelectionArchive）实现；规则集层只
// 声明「我要问哪个版本是哪种算法」，不自己查档案 —— 两处各查一次，
// 迟早对不上号。
type BaselineVersionResolver interface {
	// BaselineAlgorithmOf 取某个口径版本对应的基线算法名；没登记过返回 false。
	BaselineAlgorithmOf(version string) (string, bool)
}

// CheckBaselineVersion 核对规则集引用的口径版本。
//
// 两件事：① 这一版口径登记过没有；② 这一版的算法与规则集里写的基线算法
// 对不对得上。第二件最容易出事 —— 规则集写着「用滚动中位数」，引用的却是
// 上一版「自身同期」的版本号，规则集照样能加载，跑出来的结论却不是
// 声明的那种参照系。
func CheckBaselineVersion(set *Set, resolver BaselineVersionResolver) error {
	if set == nil {
		return newError(CodeFieldMissing, "", "", 0, "规则集是空的", nil)
	}
	if resolver == nil {
		return nil
	}
	if strings.TrimSpace(set.BaselineVersion) == "" {
		return newError(CodeBaselineVersionInvalid, set.SourcePath, "baseline_version", 0,
			"规则集没引用基线口径版本：口径要落到具体版本上", nil)
	}
	alg, ok := resolver.BaselineAlgorithmOf(set.BaselineVersion)
	if !ok {
		return newError(CodeBaselineVersionUnknown, set.SourcePath, "baseline_version", 0,
			fmt.Sprintf("规则集引用的基线口径版本 %q 没登记过；口径要设备科书面选定并登记后才算数", set.BaselineVersion), nil)
	}
	if len(set.Rules) == 0 {
		return nil
	}
	for i, r := range set.Rules {
		if r.Baseline != alg {
			return newError(CodeBaselineConflict, set.SourcePath,
				fmt.Sprintf("rules[%d].baseline", i), 0,
				fmt.Sprintf("规则集引用的基线口径版本 %s 是 %s（%s），规则 %s 写的是 %s（%s）：两者对不上",
					set.BaselineVersion, alg, algorithmDisplay(alg), r.ID, r.Baseline, algorithmDisplay(r.Baseline)), nil)
		}
	}
	return nil
}

// algorithmDisplay 取基线算法的中文显示名（未登记的按原样返回）。
func algorithmDisplay(name string) string {
	if alg, ok := LookupBaseline(name); ok {
		return alg.DisplayName
	}
	return name
}

// parseRule 解析一条规则。
func parseRule(n *yaml.Node, index int, source string) (Rule, error) {
	path := fmt.Sprintf("rules[%d]", index)
	f, err := newFields(n, path, source, ruleKeys)
	if err != nil {
		return Rule{}, err
	}
	// 规则层未知字段先报：拼错的字段比少写的字段更该先改。
	if err := f.checkUnknown(); err != nil {
		return Rule{}, err
	}
	var r Rule

	// rule_id
	e, err := f.require("rule_id")
	if err != nil {
		return Rule{}, err
	}
	r.ID, err = f.rawText(e, "rule_id")
	if err != nil {
		return Rule{}, err
	}
	if r.ID == "" {
		return Rule{}, newError(CodeIDInvalid, source, joinPath(path, "rule_id"), e.line,
			"规则 id 不能为空：审计链与工单文案都引用它", nil)
	}
	if !idPattern.MatchString(r.ID) {
		return Rule{}, newError(CodeIDInvalid, source, joinPath(path, "rule_id"), e.line,
			fmt.Sprintf("规则 id %q 不合法（只允许字母、数字、点、下划线、短横线，且以字母或数字开头）", r.ID), nil)
	}

	// expr
	e, err = f.require("expr")
	if err != nil {
		return Rule{}, err
	}
	r.Expr, err = f.rawText(e, "expr")
	if err != nil {
		return Rule{}, err
	}
	if r.Expr == "" {
		return Rule{}, newError(CodeFieldMissing, source, joinPath(path, "expr"), e.line,
			"表达式不能为空", nil)
	}
	ast, perr := deviceql.Parse(r.Expr)
	if perr != nil {
		return Rule{}, wrapExprError(perr, source, joinPath(path, "expr"))
	}
	r.AST = ast

	// for
	e, err = f.require("for")
	if err != nil {
		return Rule{}, err
	}
	r.For, err = f.rawText(e, "for")
	if err != nil {
		return Rule{}, err
	}
	if r.For == "" {
		return Rule{}, newError(CodeForInvalid, source, joinPath(path, "for"), e.line,
			"持续时长不能为空：命中要连续满足多少天才算，得写出来（写 0d 表示命中即成立）", nil)
	}
	d, derr := parseDuration(r.For)
	if derr != nil {
		return Rule{}, newError(CodeForInvalid, source, joinPath(path, "for"), e.line, derr.Error(), derr)
	}
	if d < 0 || d > MaxForDuration {
		return Rule{}, newError(CodeForInvalid, source, joinPath(path, "for"), e.line,
			fmt.Sprintf("持续时长 %q 超出上限（最大 365d）", r.For), nil)
	}
	r.ForDuration = d

	// baseline
	e, err = f.require("baseline")
	if err != nil {
		return Rule{}, err
	}
	r.Baseline, err = f.rawText(e, "baseline")
	if err != nil {
		return Rule{}, err
	}
	alg, ok := LookupBaseline(r.Baseline)
	if !ok {
		return Rule{}, newError(CodeBaselineUnknown, source, joinPath(path, "baseline"), e.line,
			fmt.Sprintf("基线算法 %q 未登记；登记在册的是：%s（口径要设备科书面选定）",
				r.Baseline, strings.Join(BaselineNames(), " / ")), nil)
	}
	r.BaselineDisplay = alg.DisplayName

	// threshold
	e, err = f.require("threshold")
	if err != nil {
		return Rule{}, err
	}
	r.Threshold, err = f.scalarNumber(e, "threshold")
	if err != nil {
		return Rule{}, err
	}
	if r.Threshold <= 0 || r.Threshold > 1 {
		return Rule{}, newError(CodeThresholdOutOfRange, source, joinPath(path, "threshold"), e.line,
			fmt.Sprintf("阈值 %g 不在合法区间（须 0 < 阈值 ≤ 1）：阈值是设备科书面选定的口径，不合法就不出结论",
				r.Threshold), nil)
	}

	// exclusions
	e, err = f.require("exclusions")
	if err != nil {
		return Rule{}, err
	}
	r.Exclusions, err = f.stringList(e, "exclusions")
	if err != nil {
		return Rule{}, err
	}
	seenExcl := make(map[string]bool, len(r.Exclusions))
	for _, x := range r.Exclusions {
		if !isRegisteredExclusion(x) {
			return Rule{}, newError(CodeExclusionUnknown, source, joinPath(path, "exclusions"), e.line,
				fmt.Sprintf("排除态 %q 未登记；登记在册的是：%s", x, strings.Join(ExclusionReasons(), " / ")), nil)
		}
		if seenExcl[x] {
			return Rule{}, newError(CodeExclusionUnknown, source, joinPath(path, "exclusions"), e.line,
				fmt.Sprintf("排除态 %q 写了两遍", x), nil)
		}
		seenExcl[x] = true
	}

	// labels
	e, err = f.require("labels")
	if err != nil {
		return Rule{}, err
	}
	r.Labels, err = f.stringMap(e, "labels")
	if err != nil {
		return Rule{}, err
	}
	if len(r.Labels) > MaxLabels {
		return Rule{}, newError(CodeFieldTypeInvalid, source, joinPath(path, "labels"), e.line,
			fmt.Sprintf("标签最多 %d 个，实际 %d 个", MaxLabels, len(r.Labels)), nil)
	}
	for key, value := range r.Labels {
		if !labelKeyPattern.MatchString(key) {
			return Rule{}, newError(CodeFieldTypeInvalid, source,
				joinPath(joinPath(path, "labels"), key), e.line,
				fmt.Sprintf("标签名 %q 不合法（只允许小写字母开头的小写字母、数字、下划线）", key), nil)
		}
		if len(value) > MaxLabelValueLen {
			return Rule{}, newError(CodeFieldTypeInvalid, source,
				joinPath(joinPath(path, "labels"), key), e.line,
				fmt.Sprintf("标签 %q 的取值超过 %d 个字符", key, MaxLabelValueLen), nil)
		}
	}
	return r, nil
}

// validateRuleValues 校验一条规则已解析出来的字段取值。
//
// 与 parseRule 里的检查同一套口径，单独拎出来是为了让 Validate() 能
// 对「别处改过的规则对象」再查一遍。
func validateRuleValues(r Rule, path, source string) error {
	if strings.TrimSpace(r.ID) == "" {
		return newError(CodeIDInvalid, source, joinPath(path, "rule_id"), 0, "规则 id 不能为空", nil)
	}
	if !idPattern.MatchString(r.ID) {
		return newError(CodeIDInvalid, source, joinPath(path, "rule_id"), 0,
			fmt.Sprintf("规则 id %q 不合法", r.ID), nil)
	}
	if strings.TrimSpace(r.Expr) == "" {
		return newError(CodeFieldMissing, source, joinPath(path, "expr"), 0, "表达式不能为空", nil)
	}
	if _, ok := LookupBaseline(r.Baseline); !ok {
		return newError(CodeBaselineUnknown, source, joinPath(path, "baseline"), 0,
			fmt.Sprintf("基线算法 %q 未登记；登记在册的是：%s", r.Baseline, strings.Join(BaselineNames(), " / ")), nil)
	}
	if r.Threshold <= 0 || r.Threshold > 1 {
		return newError(CodeThresholdOutOfRange, source, joinPath(path, "threshold"), 0,
			fmt.Sprintf("阈值 %g 不在合法区间（须 0 < 阈值 ≤ 1）", r.Threshold), nil)
	}
	if r.ForDuration < 0 || r.ForDuration > MaxForDuration {
		return newError(CodeForInvalid, source, joinPath(path, "for"), 0,
			fmt.Sprintf("持续时长 %q 超出上限（最大 365d）", r.For), nil)
	}
	return nil
}

// validateVersion 校验规则集版本号。
func validateVersion(version, source string) error {
	if strings.TrimSpace(version) == "" {
		return newError(CodeVersionInvalid, source, "version", 0,
			"版本号不能为空：每条判定都记录产出它的版本，历史结论按版本回放，空版本等于没有回放依据", nil)
	}
	if !versionPattern.MatchString(version) {
		return newError(CodeVersionInvalid, source, "version", 0,
			fmt.Sprintf("版本号 %q 不合法（只允许字母、数字、点、短横线）", version), nil)
	}
	return nil
}

// wrapExprError 把表达式解析错误包成带字段路径的规则集错误。
//
// 词法错与语法错保留各自的错误码 —— 「字符串没闭合」与「括号没闭合」
// 是两种错，设备科改法也不同。
func wrapExprError(err error, source, path string) error {
	var lexErr *deviceql.LexError
	if errors.As(err, &lexErr) {
		return newError(errcode.CodeRuleLexError, source, path, lexErr.Line,
			fmt.Sprintf("表达式词法错：%s", lexErr.Err.Message), err)
	}
	var parseErr *deviceql.ParseError
	if errors.As(err, &parseErr) {
		return newError(errcode.CodeRuleSyntaxError, source, path, parseErr.Line,
			fmt.Sprintf("表达式语法错：%s", parseErr.Err.Message), err)
	}
	return newError(errcode.CodeRuleSyntaxError, source, path, 0,
		fmt.Sprintf("表达式解析失败：%v", err), err)
}

// LoadDir 加载一个目录下的全部规则集。
//
// 只认 *.yaml / *.yml，按文件名排序加载。**一个文件坏了整目录不装** ——
// 热更新时宁可保持旧规则集不动，也不要半新半旧：两版口径混着跑，
// 出来的结论没法回放。
func LoadDir(dir string) ([]*Set, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newError(CodeFileNotFound, dir, "", 0,
				"规则集目录不存在；rules.dir 配错了，或目录还没建", err)
		}
		return nil, newError(CodeFileNotFound, dir, "", 0, "规则集目录读不出来", err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".yaml", ".yml":
			files = append(files, filepath.Join(dir, name))
		}
	}
	sort.Strings(files)

	sets := make([]*Set, 0, len(files))
	seen := make(map[string]string, len(files))
	for _, f := range files {
		set, err := Load(f)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[set.ID]; dup {
			return nil, newError(CodeIDDuplicate, f, "rule_set_id", 0,
				fmt.Sprintf("规则集 id %q 与 %s 重复", set.ID, prev), nil)
		}
		seen[set.ID] = f
		sets = append(sets, set)
	}
	return sets, nil
}
