// Package deviceql 的语法层：词法单元 → AST。
//
// 这一层只做两件事：把 token 流变成一棵可检查的语法树，以及把语法树打印回
// 可读表达式。**不求值** —— 求值在 evaluator.go，规则生命周期（for 持续
// 时长状态机）在 forstate。
//
// 为什么语法树要单独成型：规则是设备科写的配置，规则写错时的第一诉求是
// 「错在哪一行哪一列、错的是什么」。一棵树比一串 token 好检查，因为可以
// 顺着树问下去：比较式的左边是不是序列、右边是不是标量、逻辑算子两边
// 是不是判定式 —— 类型对不上就在建树的那一刻报错，而不是等到求值时
// 拿两个不同类型的东西相乘。
//
// 三条纪律：
//
//  1. 错误必须带行号、列号与错误码（RULE_SYNTAX_ERROR），不 panic，
//     不静默跳过。规则改配置的人多半不写代码，指路要指到具体位置。
//  2. 类型不匹配在**建树时**就报错：序列不能相乘、常量不能和序列比大小、
//     逻辑算子不能作用在数字上 —— 这些都不该拖到求值期才炸。
//  3. 打印器要能还原表达式：解析 → 打印 → 再解析，得到的树必须一样。
//     界面展示规则原文、错误定位回指、审计链留痕都靠这一条。
package deviceql

import (
	"fmt"
	"strconv"
	"strings"
)

// Position 位置信息（行号、列号均从 1 起；列号按字符计，一个汉字占一列）。
type Position struct {
	// Line 行号。
	Line int
	// Col 列号。
	Col int
}

// String 渲染成「第 X 行第 Y 列」。
func (p Position) String() string { return fmt.Sprintf("第 %d 行第 %d 列", p.Line, p.Col) }

// Expr 是所有语法树节点的公共接口。
type Expr interface {
	// Pos 返回节点起始位置（出错时指到这里）。
	Pos() Position
	// String 把节点打印回可读表达式。
	String() string
}

// 表达式类别：类型检查用的粗分类。
type exprClass int

const (
	// classUnknown 不是可求值的表达式（选择器、时长单独出现时）。
	classUnknown exprClass = iota
	// classSeries 指标序列：窗口函数 / 基线函数的返回值。
	classSeries
	// classScalar 标量：数字字面量与标量算术的返回值。
	classScalar
	// classBoolean 判定式：比较式与逻辑式的返回值。
	classBoolean
)

// String 返回类别的中文说明，供错误提示使用。
func (c exprClass) String() string {
	switch c {
	case classSeries:
		return "指标序列"
	case classScalar:
		return "常量"
	case classBoolean:
		return "判定式"
	default:
		return "不能单独参与运算的表达式"
	}
}

// Matcher 一个维度匹配条件（`dept_code="放射科"`）。
type Matcher struct {
	// Key 登记在册的设备维度名。
	Key string
	// Value 取值（字符串字面量的值，已解转义）。
	Value string
}

// SelectorExpr 指标选择器：指标名 + 可选的维度匹配。
//
// 形状：`usage_count` 或 `usage_count{dept_code="放射科", category="CT"}`。
// 维度名必须在登记在册的八个设备维度里（见 token.go 的 dimensionNames），
// 用户自起的标签名不收 —— 收进来求值期取不到数据，是静默失败。
type SelectorExpr struct {
	// Metric 指标名（如 usage_count）。
	Metric string
	// Matchers 维度匹配条件（可为空）。
	Matchers []Matcher
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (s *SelectorExpr) Pos() Position { return s.P }

// String 打印成 `metric{key="value"}`。
func (s *SelectorExpr) String() string {
	if len(s.Matchers) == 0 {
		return s.Metric
	}
	parts := make([]string, 0, len(s.Matchers))
	for _, m := range s.Matchers {
		parts = append(parts, fmt.Sprintf("%s=%q", m.Key, m.Value))
	}
	return s.Metric + "{" + strings.Join(parts, ", ") + "}"
}

// DurationLiteral 时长字面量（`30d`）。
type DurationLiteral struct {
	// Value 数值部分（30d 的 30）。
	Value float64
	// Unit 单位部分（30d 的 d）。
	Unit string
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (d *DurationLiteral) Pos() Position { return d.P }

// String 打印成 `30d`。
func (d *DurationLiteral) String() string {
	return formatNumber(d.Value) + d.Unit
}

// NumberLiteral 数字字面量（`0.5`）。
type NumberLiteral struct {
	// Value 数值。
	Value float64
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (n *NumberLiteral) Pos() Position { return n.P }

// String 打印成 `0.5`。
func (n *NumberLiteral) String() string { return formatNumber(n.Value) }

// WindowFunc 窗口聚合函数调用：`avg_over_time(usage_count[30d])`。
type WindowFunc struct {
	// Func 函数名（登记在册的窗口函数之一）。
	Func string
	// Selector 指标选择器。
	Selector *SelectorExpr
	// Range 窗口长度。
	Range *DurationLiteral
	// Threshold 阈值线表达式：只有 `days_below` 这类二元窗口函数有，
	// 其余函数为 nil。写法如
	// `days_below(usage_count[30d], baseline_self(usage_count[90d]) * 0.3)`。
	Threshold Expr
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (w *WindowFunc) Pos() Position { return w.P }

// String 打印成 `avg_over_time(usage_count[30d])`。
func (w *WindowFunc) String() string {
	if w.Threshold != nil {
		return w.Func + "(" + w.Selector.String() + w.rangeText() + ", " + printChild(w.Threshold, precCompare+1) + ")"
	}
	return w.Func + "(" + w.Selector.String() + w.rangeText() + ")"
}

// rangeText 打印窗口长度部分。
func (w *WindowFunc) rangeText() string {
	if w.Range == nil {
		return ""
	}
	return "[" + w.Range.String() + "]"
}

// BaselineFunc 同期基线函数调用：`baseline_self(usage_count[90d])`。
//
// 基线函数是本项目**新建**的语义 —— 通用时序查询语言里没有「同期基线」这层：
// 它要回答的不是「最近 30 天平均是多少」，而是「跟同期比掉了多少」。
type BaselineFunc struct {
	// Func 函数名（baseline_self / baseline_peer / baseline_median）。
	Func string
	// Selector 指标选择器。
	Selector *SelectorExpr
	// Range 基线窗口长度。
	Range *DurationLiteral
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (b *BaselineFunc) Pos() Position { return b.P }

// String 打印成 `baseline_self(usage_count[90d])`。
func (b *BaselineFunc) String() string {
	rng := ""
	if b.Range != nil {
		rng = "[" + b.Range.String() + "]"
	}
	return b.Func + "(" + b.Selector.String() + rng + ")"
}

// CompareExpr 比较判定式：`avg_over_time(x[30d]) < baseline_self(x[90d])`。
//
// 比较算子**不可连用**：`a < b < c` 在这条语言里是语法错误（不是「先比
// 前两个再比后两个」），因为读规则的人会误读成两段意思。
type CompareExpr struct {
	// Op 比较算子（== != > >= < <=）。
	Op string
	// LHS 左操作数。
	LHS Expr
	// RHS 右操作数。
	RHS Expr
	// P 起始位置（算子位置）。
	P Position
}

// Pos 返回起始位置。
func (c *CompareExpr) Pos() Position { return c.P }

// String 打印成 `lhs < rhs`。
func (c *CompareExpr) String() string {
	return printChild(c.LHS, precCompare+1) + " " + c.Op + " " + printChild(c.RHS, precCompare+1)
}

// LogicalExpr 逻辑算子：`a < b and c < d`、`!(a < b)`、`a < b or c < d`。
type LogicalExpr struct {
	// Op 逻辑算子（&& / || / !）。
	Op string
	// LHS 左操作数。
	LHS Expr
	// RHS 右操作数（一元 ! 时为 nil）。
	RHS Expr
	// P 起始位置。
	P Position
}

// Pos 返回起始位置。
func (l *LogicalExpr) Pos() Position { return l.P }

// String 打印成 `lhs && rhs` 或 `!lhs`。
func (l *LogicalExpr) String() string {
	if l.Op == "!" || l.RHS == nil {
		operand := l.LHS.String()
		switch l.LHS.(type) {
		case *CompareExpr, *LogicalExpr:
			// 判定式外面补括号：`!` 的操作数是判定式时，不补括号会被读成
			// `(!a) < b`，与本语言的实际解析相反。
			operand = "(" + operand + ")"
		}
		return "!" + operand
	}
	switch l.Op {
	case "||":
		return printChild(l.LHS, precOr) + " || " + printChild(l.RHS, precOr+1)
	default:
		return printChild(l.LHS, precAnd) + " && " + printChild(l.RHS, precAnd+1)
	}
}

// BinaryExpr 算术（阈值系数）：`baseline_self(x[90d]) * 0.5` 里的 `*`。
//
// 序列与常量可以算（常量给序列定标 —— 「基线的百分之多少」就是这么写的）；
// **序列与序列不能算**：两个指标单位不同（次 vs 分钟），加起来没有含义。
type BinaryExpr struct {
	// Op 算术算子（+ - * /）。
	Op string
	// LHS 左操作数。
	LHS Expr
	// RHS 右操作数。
	RHS Expr
	// P 起始位置（算子位置）。
	P Position
}

// Pos 返回起始位置。
func (b *BinaryExpr) Pos() Position { return b.P }

// String 打印成 `lhs * rhs`。
func (b *BinaryExpr) String() string {
	switch b.Op {
	case "*", "/":
		return printChild(b.LHS, precMul) + " " + b.Op + " " + printChild(b.RHS, precMul+1)
	default:
		return printChild(b.LHS, precAdd) + " " + b.Op + " " + printChild(b.RHS, precAdd+1)
	}
}

// 打印优先级：数值越大结合得越紧。
const (
	precOr      = 1 // ||
	precAnd     = 2 // &&
	precNot     = 3 // !
	precCompare = 4 // == != > >= < <=
	precAdd     = 5 // + -
	precMul     = 6 // * /
	precAtom    = 7 // 字面量 / 函数调用 / 选择器
)

// precedence 取一个节点的打印优先级。
func precedence(e Expr) int {
	switch n := e.(type) {
	case *LogicalExpr:
		switch n.Op {
		case "||":
			return precOr
		case "&&":
			return precAnd
		default:
			return precNot
		}
	case *CompareExpr:
		return precCompare
	case *BinaryExpr:
		if n.Op == "*" || n.Op == "/" {
			return precMul
		}
		return precAdd
	default:
		return precAtom
	}
}

// printChild 打印子节点；优先级不够时补括号，保证打印结果再解析得到同一棵树。
func printChild(e Expr, minPrec int) string {
	s := e.String()
	if precedence(e) < minPrec {
		return "(" + s + ")"
	}
	return s
}

// Format 把语法树打印回可读表达式。
//
// 界面展示规则原文、错误定位回指、审计链留痕都用这个函数。打印结果是
// **规范形式**：解析 → 打印 → 再解析，得到的树与原来一致。
func Format(e Expr) string {
	if e == nil {
		return ""
	}
	return e.String()
}

// formatNumber 数字转文本：去掉多余的零（0.500 → 0.5，30.0 → 30）。
func formatNumber(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// classify 给表达式归类，供类型检查用。
//
// 算术式的类别看操作数：只要有一边是序列，结果就是序列（常量给序列定标）。
func classify(e Expr) exprClass {
	switch n := e.(type) {
	case *WindowFunc, *BaselineFunc:
		return classSeries
	case *NumberLiteral:
		return classScalar
	case *BinaryExpr:
		if classify(n.LHS) == classSeries || classify(n.RHS) == classSeries {
			return classSeries
		}
		return classScalar
	case *CompareExpr, *LogicalExpr:
		return classBoolean
	case *SelectorExpr, *DurationLiteral:
		return classUnknown
	default:
		return classUnknown
	}
}
