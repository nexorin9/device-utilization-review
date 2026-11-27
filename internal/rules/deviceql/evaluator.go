// Package deviceql 的求值层：语法树 → 命中 / 不命中 / 数据不足 + 依据。
//
// 这一层回答设备科最关心的一个问题：**这台设备这一期到底算不算闲置，
// 凭什么算的**。求值结果不是光一个 true / false，而是带着「用了哪个窗口、
// 哪个基线、哪条阈值线、覆盖了多少天、缺了多少天、证据是哪几行」的依据
// 一起出去 —— 下游的判定与证据链（M6）直接吃这份依据，不另算一遍。
//
// 三条纪律：
//
//  1. **没采到数据 ≠ 使用量为零**。窗口里一条流水都没有时报「数据不足」，
//     不报 0。报 0 会让「厂商日志没上来」被当成「这台机器真没人用」，
//     直接产出一条错误的闲置结论 —— 这是这套系统最不能犯的错。
//  2. **三值逻辑**。数据不足不是一个 false，而是一个「不知道」。逻辑与 /
//     逻辑或按 Kleene 强三值逻辑求值：短路该短路的，未知与确定值相遇时
//     只有「未知 ∧ 假 = 假」「未知 ∨ 真 = 真」两种能定案。
//  3. **依据不许丢**。短路时被跳过的子表达式会记进 Skipped —— 界面要
//     能告诉设备科「这一条只看了一半」。
package deviceql

import (
	"fmt"
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
)

// Status 求值结论。
type Status int

const (
	// StatusHit 命中：条件成立。
	StatusHit Status = iota
	// StatusNoHit 不命中：条件不成立。
	StatusNoHit
	// StatusInsufficientData 数据不足：算不出结论，这一期不出闲置判定。
	StatusInsufficientData
)

// String 返回结论的中文名。
func (s Status) String() string {
	switch s {
	case StatusHit:
		return "命中"
	case StatusNoHit:
		return "不命中"
	default:
		return "数据不足"
	}
}

// EvalOptions 求值参数。
type EvalOptions struct {
	// EvalTime 评估时点；零值取事实行的最大时间。
	//
	// 窗口一律按自然日对齐（UTC），与台账里的装入日期、流水里的日期同一
	// 套口径 —— 窗口跟日期对不上，「新装观察期未满」这类排除态就判不准。
	EvalTime time.Time
	// MinCoverageDays 被判定窗口（近期窗口）至少要有多少天的流水，
	// 不足判数据不足。0 表示不设门槛。
	//
	// 这条门槛只施加在**被判定窗口**上：近期窗口只有 3 天流水，算出来的
	// 「近 30 天日均」没有意义。参照窗口（基线）不受这条约束 —— 它只要
	// 非空就能比，覆盖天数不够是基线本身的口径问题。
	MinCoverageDays int
	// MaxEvidence 每条判定最多列出的证据行数。
	MaxEvidence int
	// DeviceDims 设备维度（权威实体键 → 维度名 → 取值），供选择器做维度
	// 匹配。台账里的科室、型号、台账状态走这里；行内维度（厂商、类别等）
	// 走事实行自带的维度。
	DeviceDims map[string]map[string]string
	// PeerDimensions 同类设备池的区分维度：池内设备与本机在这些维度上
	// 取值相同才算同类。默认为型号 + 科室 —— 「同型号同科室的设备池」是
	// 设备科能说清楚的口径。留空则不做同类区分。
	PeerDimensions []string
}

// DefaultEvalOptions 返回默认求值参数。
//
// 默认值与竖切阶段的直算口径一致（近期窗口 30 天、最少 25 天有效流水、
// 最多 8 条证据行）—— 求值器接上之后必须复现同样的结论，这条是回归基准。
func DefaultEvalOptions() EvalOptions {
	return EvalOptions{
		MinCoverageDays: 25,
		MaxEvidence:     8,
		PeerDimensions:  []string{"model", "dept_code"},
	}
}

// SubExpr 一个子表达式的求值结果与依据。
//
// 依据是**下游直接吃的**：判定与证据链（M6）不再另算一遍，只把这里的
// 数值与窗口抄进工单文案与月度清单。
type SubExpr struct {
	// Expr 规范化后的表达式文本。
	Expr string
	// Func 函数名（窗口函数 / 基线函数）。
	Func string
	// Metric 指标名。
	Metric string
	// Unit 单位（次/天、次、天、条）。
	Unit string
	// WindowStart 窗口起（自然日 00:00 UTC，含）。
	WindowStart time.Time
	// WindowEnd 窗口止（自然日 00:00 UTC，含）。
	WindowEnd time.Time
	// WindowDays 窗口天数。
	WindowDays int
	// Value 求出的值；HasValue 为 false 时无意义。
	Value float64
	// HasValue 是否算出了数。
	HasValue bool
	// CoveredDays 窗口内有流水的自然日天数。
	CoveredDays int
	// MissingDays 窗口内没有流水的自然日天数。
	MissingDays int
	// Rows 窗口内的样本条数。
	Rows int
	// RowRefs 证据行引用（文件名:行号）。
	RowRefs []string
	// Reason 数据不足原因（HasValue 为 false 时说明为什么算不出来）。
	Reason string
}

// Result 一台设备对一条规则的求值结果。
type Result struct {
	// EntityKey 权威实体键（台账 asset_no）。
	EntityKey string
	// Status 结论。
	Status Status
	// Hit 是否命中（Status == StatusHit 时为 true）。
	Hit bool
	// Reason 结论说明（数据不足时是具体原因）。
	Reason string
	// Expr 求值用的表达式文本（规范化形式）。
	Expr string
	// Subs 各子表达式的依据；短路时只有真正算过的那几个。
	Subs []SubExpr
	// Skipped 因短路未求值的子表达式文本。
	Skipped []string
	// EvidenceRowRefs 证据行引用（去重后按求值顺序）。
	EvidenceRowRefs []string
}

// Sub 按函数名取一条子表达式的依据；没有则返回 false。
func (r Result) Sub(funcName string) (SubExpr, bool) {
	for _, s := range r.Subs {
		if s.Func == funcName {
			return s, true
		}
	}
	return SubExpr{}, false
}

// Evaluator 设备域规则求值器。
type Evaluator struct {
	opts EvalOptions
}

// New 创建求值器。
func New(opts EvalOptions) *Evaluator {
	if opts.MaxEvidence <= 0 {
		opts.MaxEvidence = 8
	}
	return &Evaluator{opts: opts}
}

// Options 返回求值参数。
func (e *Evaluator) Options() EvalOptions { return e.opts }

// EvaluateBatch 对一批事实行逐设备求值。
//
// 事实行按权威实体键分组，每台设备一份结果，结果按实体键排序。同类设备
// 同期基线（baseline_peer）要用到其他设备的数据，所以求值是**整批**做的，
// 不是一台一台单独算。
func (e *Evaluator) EvaluateBatch(expr Expr, facts []ingest.FactRow) ([]Result, error) {
	if expr == nil {
		return nil, fmt.Errorf("表达式为空：没有表达式就没法求值")
	}
	evalTime := e.opts.EvalTime
	if evalTime.IsZero() {
		evalTime = evalTimeOf(facts)
	}
	byDevice := map[string][]ingest.FactRow{}
	for _, f := range facts {
		byDevice[f.EntityKey] = append(byDevice[f.EntityKey], f)
	}
	keys := make([]string, 0, len(byDevice))
	for k := range byDevice {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]Result, 0, len(keys))
	for _, key := range keys {
		res, err := e.evaluateDevice(expr, key, byDevice[key], facts, evalTime)
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}

// evaluateDevice 求值一台设备。
func (e *Evaluator) evaluateDevice(expr Expr, key string, deviceFacts, allFacts []ingest.FactRow, evalTime time.Time) (Result, error) {
	ctx := &evalCtx{
		deviceKey:   key,
		deviceFacts: deviceFacts,
		allFacts:    allFacts,
		evalTime:    evalTime,
	}
	v := e.evalExpr(ctx, expr)
	if v.err != nil {
		return Result{}, v.err
	}
	res := Result{
		EntityKey: key,
		Expr:      expr.String(),
		Subs:      ctx.subs,
		Skipped:   ctx.skipped,
	}
	switch {
	case v.insufficient:
		res.Status = StatusInsufficientData
		res.Reason = v.reason
	case v.num != 0:
		res.Status = StatusHit
		res.Hit = true
	default:
		res.Status = StatusNoHit
	}
	res.EvidenceRowRefs = collectRefs(ctx.subs, e.opts.MaxEvidence)
	return res, nil
}

// evalCtx 一次求值的上下文。
type evalCtx struct {
	// deviceKey 当前设备的权威实体键。
	deviceKey string
	// deviceFacts 当前设备的事实行。
	deviceFacts []ingest.FactRow
	// allFacts 整批事实行（同类设备同期基线要用）。
	allFacts []ingest.FactRow
	// evalTime 评估时点。
	evalTime time.Time
	// subs 已求值的子表达式依据（按求值顺序）。
	subs []SubExpr
	// skipped 因短路未求值的子表达式。
	skipped []string
}

// value 求值过程中的中间值。
type value struct {
	// num 数值（布尔按 1 / 0 计）。
	num float64
	// has 是否算出了数。
	has bool
	// insufficient 是否数据不足。
	insufficient bool
	// reason 数据不足的具体原因。
	reason string
	// err 规则本身有问题（除零、未登记的算子等）—— 与数据不足分开。
	err error
}

// numValue 一个数值。
func numValue(v float64) value { return value{num: v, has: true} }

// boolValue 一个判定结果。
func boolValue(b bool) value {
	if b {
		return value{num: 1, has: true}
	}
	return value{num: 0, has: true}
}

// insufficientValue 数据不足。
func insufficientValue(reason string) value {
	return value{insufficient: true, reason: reason}
}

// evalExpr 求值一个表达式节点。
func (e *Evaluator) evalExpr(ctx *evalCtx, ex Expr) value {
	switch n := ex.(type) {
	case *NumberLiteral:
		return numValue(n.Value)
	case *CompareExpr:
		return e.evalCompare(ctx, n)
	case *LogicalExpr:
		return e.evalLogical(ctx, n)
	case *BinaryExpr:
		return e.evalBinary(ctx, n)
	case *WindowFunc:
		return e.evalWindow(ctx, n)
	case *BaselineFunc:
		return e.evalBaseline(ctx, n)
	case *SelectorExpr:
		// 语法层已禁止裸选择器出现在顶层；这里能到，说明 AST 是手工拼的。
		return insufficientValue("指标名不能单独参与比较，要套窗口函数或基线函数")
	default:
		return insufficientValue("这个表达式不能求值")
	}
}

// evalCompare 比较式：`a < b`。
//
// 任何一边数据不足，整条比较就是数据不足 —— 不能拿「不知道」去比。
func (e *Evaluator) evalCompare(ctx *evalCtx, c *CompareExpr) value {
	lhs := e.evalExpr(ctx, c.LHS)
	if lhs.err != nil {
		return lhs
	}
	rhs := e.evalExpr(ctx, c.RHS)
	if rhs.err != nil {
		return rhs
	}
	if lhs.insufficient || rhs.insufficient {
		return insufficientValue(compareInsufficientReason(lhs, rhs))
	}
	res, known := applyCompare(c.Op, lhs.num, rhs.num)
	if !known {
		return value{err: fmt.Errorf("比较算子 %q 不在册", c.Op)}
	}
	return boolValue(res)
}

// compareInsufficientReason 说明是哪一边数据不足。
func compareInsufficientReason(lhs, rhs value) string {
	switch {
	case lhs.insufficient && rhs.insufficient:
		return "两边数据不足：" + lhs.reason + "；" + rhs.reason
	case lhs.insufficient:
		return "左边数据不足：" + lhs.reason
	default:
		return "右边数据不足：" + rhs.reason
	}
}

// applyCompare 执行比较算子。
func applyCompare(op string, lhs, rhs float64) (bool, bool) {
	switch op {
	case "==":
		return lhs == rhs, true
	case "!=":
		return lhs != rhs, true
	case ">":
		return lhs > rhs, true
	case ">=":
		return lhs >= rhs, true
	case "<":
		return lhs < rhs, true
	case "<=":
		return lhs <= rhs, true
	default:
		return false, false
	}
}

// evalLogical 逻辑算子：短路求值 + Kleene 强三值逻辑。
//
// 三值规则（数据不足 = 未知）：
//
//	未知 ∧ 假 = 假      未知 ∧ 真 = 未知      未知 ∧ 未知 = 未知
//	未知 ∨ 真 = 真      未知 ∨ 假 = 未知      未知 ∨ 未知 = 未知
//
// 「未知 ∧ 假 = 假」这一条不是学术洁癖：左边数据不全、右边已经确定不成立，
// 整条判定就是不成立，没必要等左边的数据补齐。
func (e *Evaluator) evalLogical(ctx *evalCtx, l *LogicalExpr) value {
	switch l.Op {
	case "!":
		v := e.evalExpr(ctx, l.LHS)
		if v.err != nil {
			return v
		}
		if v.insufficient {
			return v
		}
		return boolValue(v.num == 0)

	case "&&":
		lhs := e.evalExpr(ctx, l.LHS)
		if lhs.err != nil {
			return lhs
		}
		if !lhs.insufficient && lhs.num == 0 {
			// 左边已经确定为假，右边不必算。
			ctx.skipped = append(ctx.skipped, l.RHS.String())
			return boolValue(false)
		}
		rhs := e.evalExpr(ctx, l.RHS)
		if rhs.err != nil {
			return rhs
		}
		if lhs.insufficient {
			if !rhs.insufficient && rhs.num == 0 {
				return boolValue(false)
			}
			return insufficientValue("左边数据不足，且右边不能定案：" + lhs.reason)
		}
		if rhs.insufficient {
			return insufficientValue("右边数据不足：" + rhs.reason)
		}
		return boolValue(lhs.num != 0 && rhs.num != 0)

	case "||":
		lhs := e.evalExpr(ctx, l.LHS)
		if lhs.err != nil {
			return lhs
		}
		if !lhs.insufficient && lhs.num != 0 {
			ctx.skipped = append(ctx.skipped, l.RHS.String())
			return boolValue(true)
		}
		rhs := e.evalExpr(ctx, l.RHS)
		if rhs.err != nil {
			return rhs
		}
		if lhs.insufficient {
			if !rhs.insufficient && rhs.num != 0 {
				return boolValue(true)
			}
			return insufficientValue("左边数据不足，且右边不能定案：" + lhs.reason)
		}
		if rhs.insufficient {
			return insufficientValue("右边数据不足：" + rhs.reason)
		}
		return boolValue(lhs.num != 0 || rhs.num != 0)

	default:
		return value{err: fmt.Errorf("逻辑算子 %q 不在册", l.Op)}
	}
}

// evalBinary 算术式：常量给序列定标（`基线 × 阈值系数`）。
func (e *Evaluator) evalBinary(ctx *evalCtx, b *BinaryExpr) value {
	lhs := e.evalExpr(ctx, b.LHS)
	if lhs.err != nil {
		return lhs
	}
	rhs := e.evalExpr(ctx, b.RHS)
	if rhs.err != nil {
		return rhs
	}
	if lhs.insufficient || rhs.insufficient {
		return insufficientValue(compareInsufficientReason(lhs, rhs))
	}
	switch b.Op {
	case "+":
		return numValue(lhs.num + rhs.num)
	case "-":
		return numValue(lhs.num - rhs.num)
	case "*":
		return numValue(lhs.num * rhs.num)
	case "/":
		if rhs.num == 0 {
			return value{err: fmt.Errorf("除数为 0：%s 里的阈值系数不能是 0", b.String())}
		}
		return numValue(lhs.num / rhs.num)
	default:
		return value{err: fmt.Errorf("算术算子 %q 不在册", b.Op)}
	}
}

// collectRefs 汇总各子表达式的证据行引用（去重，按求值顺序）。
func collectRefs(subs []SubExpr, max int) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range subs {
		for _, ref := range s.RowRefs {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, ref)
			if max > 0 && len(out) >= max {
				return out
			}
		}
	}
	return out
}

// evalTimeOf 取一批事实行的评估时点：各行时间的最大值。
func evalTimeOf(facts []ingest.FactRow) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	return latest
}
