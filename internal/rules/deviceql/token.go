// Package deviceql 是设备域规则表达式语言 DeviceQL 的词法层。
//
// 为什么自研一套窄语言：规则要写在设备科看得懂的 YAML 里，表达式部分是
// 「标签选择器 + 窗口 / 基线函数 + 比较算子」这一小块。通用时序查询语言的
// 求值语义是「多租户时序向量聚合」，套到设备域要付一大笔适配税，而且设备科
// 看不懂。本包只切词，不做语法分析、不做求值 —— 语法分析在 parser.go，
// 求值在 evaluator.go。
//
// 三条纪律：
//
//  1. 关键字与用户标签分开：`avg_over_time`、`dept` 这类登记在册的名字切出
//     固定类型，用户自己起的标签名切成普通标识符。设备科把标签写成
//     `dep="放射科"`（少一个字）时，词法层就把它跟真标签区分开，语法层能
//     报「标签名不在册」，而不是等到求值时静默取不到数据。
//  2. 位置信息不能丢：每个 token 都带行号、列号、字节偏移。规则写错时
//     设备科要立刻知道错在哪一行哪一列 —— 规则是配置，不是代码，改配置的
//     人多半不写代码。
//  3. 不吞错也不炸：非法字符落成一个 TokenUnknown 继续往下切；真正没法
//     往下切的地方（字符串没闭合、数字后面粘了不认识的时间单位）报带行号
//     列号的结构化错误。任何情况下都不 panic。
package deviceql

import (
	"fmt"
	"strings"
)

// TokenType 是词法单元的类型。
type TokenType int

const (
	// TokenEOF 表达式结束。词法结果的最后一定是它。
	TokenEOF TokenType = iota
	// TokenIdent 普通标识符：指标名、没登记在册的用户标签名。
	TokenIdent
	// TokenDimension 登记在册的设备维度名（标签名），如 dept_code。
	TokenDimension
	// TokenKeyword 关键字：窗口 / 基线函数名与逻辑算子字面量。
	TokenKeyword
	// TokenNumber 数字字面量。
	TokenNumber
	// TokenDuration 时长字面量（30d / 30m / 2h / 45s / 1w / 500ms）。
	TokenDuration
	// TokenString 字符串字面量（标签取值）。
	TokenString
	// TokenCompare 比较算子（== != > >= < <=）。
	TokenCompare
	// TokenLogical 逻辑算子（&& || !）。
	TokenLogical
	// TokenOp 算术算子（+ - * /）。
	TokenOp
	// TokenAssign 标签匹配符（=）。
	TokenAssign
	// TokenLBrace 左花括号。
	TokenLBrace
	// TokenRBrace 右花括号。
	TokenRBrace
	// TokenLParen 左圆括号。
	TokenLParen
	// TokenRParen 右圆括号。
	TokenRParen
	// TokenLBracket 左方括号。
	TokenLBracket
	// TokenRBracket 右方括号。
	TokenRBracket
	// TokenComma 逗号。
	TokenComma
	// TokenUnknown 非法字符：切成一个 token 继续往下走，不让整条表达式作废。
	TokenUnknown
)

// tokenTypeNames 类型名表，供错误提示与界面显示用。
var tokenTypeNames = map[TokenType]string{
	TokenEOF:       "EOF",
	TokenIdent:     "IDENT",
	TokenDimension: "DIMENSION",
	TokenKeyword:   "KEYWORD",
	TokenNumber:    "NUMBER",
	TokenDuration:  "DURATION",
	TokenString:    "STRING",
	TokenCompare:   "COMPARE",
	TokenLogical:   "LOGICAL",
	TokenOp:        "OP",
	TokenAssign:    "ASSIGN",
	TokenLBrace:    "LBRACE",
	TokenRBrace:    "RBRACE",
	TokenLParen:    "LPAREN",
	TokenRParen:    "RPAREN",
	TokenLBracket:  "LBRACKET",
	TokenRBracket:  "RBRACKET",
	TokenComma:     "COMMA",
	TokenUnknown:   "UNKNOWN",
}

// String 返回类型名。
func (t TokenType) String() string {
	if name, ok := tokenTypeNames[t]; ok {
		return name
	}
	return fmt.Sprintf("TOKEN(%d)", int(t))
}

// Token 一个词法单元。
type Token struct {
	// Type 单元类型。
	Type TokenType
	// Value 原文（字符串字面量是转义解出来的值，其余是源文片段）。
	Value string
	// Line 行号（1 起）。
	Line int
	// Col 列号（1 起，按字符计 —— 一个汉字算一列，不按字节）。
	Col int
	// Offset 字节偏移（从 0 起）。
	Offset int
	// Number 数字字面量 / 时长字面量的数值部分（30d 的 30）。
	Number float64
	// Unit 时长字面量的单位（30d 的 d）。
	Unit string
}

// String 还原成「类型:原文」的短描述，用于错误提示。
func (t Token) String() string {
	switch t.Type {
	case TokenEOF:
		return "EOF"
	case TokenString:
		return fmt.Sprintf("%s:%q", t.Type, t.Value)
	default:
		return fmt.Sprintf("%s:%s", t.Type, t.Value)
	}
}

// 窗口 / 基线函数名登记表。
//
// 这十个是设备域真正需要的窗口与基线算子：前五个是常规窗口聚合，接着两个
// 是设备域特有的两个「天」口径算子（缺口天数 / 连续低于阈值线的天数），
// 后三个是「同期基线」的三种取法（自身同期 / 同类设备同期 / 滚动中位数）。
// 基线函数是本项目新建的 —— 通用时序语言里没有「同期基线」这层语义。
var windowFuncs = []string{
	"avg_over_time",
	"sum_over_time",
	"max_over_time",
	"min_over_time",
	"count_over_time",
	"missing_days",
	"days_below",
	"baseline_self",
	"baseline_peer",
	"baseline_median",
}

// binaryWindowFuncs 需要第二个参数（阈值线）的窗口函数。
//
// 「连续低于阈值线多少天」这件事，阈值线本身也是一条表达式（多半是
// 「基线 × 阈值系数」），所以这个函数带两个参数：前面是被判定的指标与
// 窗口，后面是阈值线表达式。
var binaryWindowFuncs = []string{
	"days_below",
}

// BinaryWindowFuncs 返回需要第二个参数的窗口函数名（副本）。
func BinaryWindowFuncs() []string {
	out := make([]string, len(binaryWindowFuncs))
	copy(out, binaryWindowFuncs)
	return out
}

// IsBinaryWindowFunc 判断名字是不是需要第二个参数的窗口函数。
func IsBinaryWindowFunc(name string) bool {
	for _, f := range binaryWindowFuncs {
		if f == name {
			return true
		}
	}
	return false
}

// WindowFuncs 返回登记在册的窗口 / 基线函数名（副本）。
func WindowFuncs() []string {
	out := make([]string, len(windowFuncs))
	copy(out, windowFuncs)
	return out
}

// IsWindowFunc 判断名字是不是登记在册的窗口 / 基线函数。
func IsWindowFunc(name string) bool {
	for _, f := range windowFuncs {
		if f == name {
			return true
		}
	}
	return false
}

// baselineFuncs 同期基线函数名：基线函数的语义与窗口聚合不同 —— 窗口聚合
// 回答「最近这段时间平均是多少」，基线回答「跟同期比掉了多少」。
var baselineFuncs = []string{
	"baseline_self",   // 自身同期：同一台设备上一段同期窗口
	"baseline_peer",   // 同类设备同期：同型号同科室设备池
	"baseline_median", // 滚动中位数：自身历史滚动窗口中位数
}

// BaselineFuncs 返回登记在册的基线函数名（副本）。
func BaselineFuncs() []string {
	out := make([]string, len(baselineFuncs))
	copy(out, baselineFuncs)
	return out
}

// IsBaselineFunc 判断名字是不是登记在册的同期基线函数。
func IsBaselineFunc(name string) bool {
	for _, f := range baselineFuncs {
		if f == name {
			return true
		}
	}
	return false
}

// 逻辑算子字面量（与 && || ! 等价，两种写法都收）。
var logicalOps = []string{"and", "or", "not"}

// LogicalOps 返回登记在册的逻辑算子字面量（副本）。
func LogicalOps() []string {
	out := make([]string, len(logicalOps))
	copy(out, logicalOps)
	return out
}

// IsLogicalOp 判断名字是不是逻辑算子字面量。
func IsLogicalOp(name string) bool {
	for _, op := range logicalOps {
		if op == name {
			return true
		}
	}
	return false
}

// 设备维度名登记表：能当标签名用的登记名字。
//
// 维度名取自本项目三类入站数据的真实字段名（台账字段、厂商流水字段、
// 归一后的维度），不另造词。登记在册的名字切出 TokenDimension，没登记的
// 用户标签切成 TokenIdent —— 两者在语法层待遇不同。
var dimensionNames = []string{
	"asset_no",    // 资产编号（权威实体键）
	"device_code", // 厂商侧设备编号
	"dept_code",   // 科室
	"category",    // 设备类别
	"vendor",      // 厂商
	"metric",      // 指标口径
	"status",      // 台账状态
	"model",       // 型号
}

// DimensionNames 返回登记在册的设备维度名（副本）。
func DimensionNames() []string {
	out := make([]string, len(dimensionNames))
	copy(out, dimensionNames)
	return out
}

// IsDimension 判断名字是不是登记在册的设备维度名。
func IsDimension(name string) bool {
	for _, d := range dimensionNames {
		if d == name {
			return true
		}
	}
	return false
}

// 时间单位登记表。
//
// 顺序按长度从长到短排 —— 扫描时先匹配长的，`500ms` 才不会被切成 `500m` + `s`。
var timeUnits = []string{"ms", "s", "m", "h", "d", "w"}

// TimeUnits 返回登记在册的时间单位（副本）。
func TimeUnits() []string {
	out := make([]string, len(timeUnits))
	copy(out, timeUnits)
	return out
}

// IsTimeUnit 判断是不是登记在册的时间单位。
func IsTimeUnit(unit string) bool {
	for _, u := range timeUnits {
		if u == unit {
			return true
		}
	}
	return false
}

// timeUnitList 时间单位的可读清单，用于错误提示。
func timeUnitList() string {
	return strings.Join(timeUnits, " / ")
}
