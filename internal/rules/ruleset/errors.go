package ruleset

import (
	"errors"
	"fmt"

	"device-utilization-review/internal/errcode"
)

// ErrorCode 规则集加载层结构化错误码。
//
// 码本身登记在统一错误码表里（internal/errcode）—— 规则层与接入层、
// 写回层、配置层共用一张表，同一个词在哪儿出现都是同一件事。
type ErrorCode = errcode.Code

const (
	// CodeFileNotFound 规则集文件不存在或读不出来。
	CodeFileNotFound = errcode.CodeRuleSetFileNotFound
	// CodeInvalidYAML 规则集文件不是合法 YAML。
	CodeInvalidYAML = errcode.CodeRuleSetInvalidYAML
	// CodeFieldMissing 必填字段缺失。
	CodeFieldMissing = errcode.CodeRuleSetFieldMissing
	// CodeFieldTypeInvalid 字段类型不对。
	CodeFieldTypeInvalid = errcode.CodeRuleSetFieldTypeInvalid
	// CodeFieldUnknown 出现了本程序不认识的字段。
	CodeFieldUnknown = errcode.CodeRuleSetFieldUnknown
	// CodeThresholdOutOfRange 阈值不在合法区间。
	CodeThresholdOutOfRange = errcode.CodeRuleSetThresholdOutOfRange
	// CodeBaselineUnknown 基线算法名未登记。
	CodeBaselineUnknown = errcode.CodeRuleSetBaselineUnknown
	// CodeExclusionUnknown 排除态未登记。
	CodeExclusionUnknown = errcode.CodeRuleSetExclusionUnknown
	// CodeForInvalid 持续时长 for 写坏了。
	CodeForInvalid = errcode.CodeRuleSetForInvalid
	// CodeIDInvalid 规则 id / 规则集 id 不合法。
	CodeIDInvalid = errcode.CodeRuleSetIDInvalid
	// CodeIDDuplicate 规则 id / 规则集 id 重复。
	CodeIDDuplicate = errcode.CodeRuleSetIDDuplicate
	// CodeVersionInvalid 规则集版本号不合法。
	CodeVersionInvalid = errcode.CodeRuleSetVersionInvalid
	// CodeEffectiveAtInvalid 规则集生效时间不合法。
	CodeEffectiveAtInvalid = errcode.CodeRuleSetEffectiveAtInvalid
	// CodeIDMismatch 规则集 id 与文件名对不上。
	CodeIDMismatch = errcode.CodeRuleSetIDMismatch
	// CodeTestFailed 离线规则用例集没全绿，新规则集被拒绝热加载。
	// 出现这码就意味着在跑的旧版本没被动过 —— 拒绝比换上去强。
	CodeTestFailed = errcode.CodeRuleSetTestFailed
	// CodeVersionUnknown 要回看 / 要回放的版本不存在或还没归档。
	CodeVersionUnknown = errcode.CodeRuleSetVersionUnknown
	// CodeVersionDuplicate 同一个规则集 id 下版本号重复。
	CodeVersionDuplicate = errcode.CodeRuleSetVersionDuplicate
	// CodeBaselineConflict 一个规则集里出现了两种不同的基线算法。
	CodeBaselineConflict = errcode.CodeRuleSetBaselineConflict
	// CodeBaselineVersionInvalid 规则集没引用基线口径版本，或版本号不合法。
	CodeBaselineVersionInvalid = errcode.CodeRuleSetBaselineVersionInvalid
	// CodeBaselineVersionUnknown 规则集引用的基线口径版本没登记过。
	CodeBaselineVersionUnknown = errcode.CodeRuleSetBaselineVersionUnknown
	// CodeCompletenessVersionStale 完备度口径改了却没换规则集版本号。
	CodeCompletenessVersionStale = errcode.CodeRuleSetCompletenessVersionStale
	// CodeCompletenessPolicyConflict 完备度口径改动后离线用例结论翻转。
	CodeCompletenessPolicyConflict = errcode.CodeRuleSetCompletenessPolicyConflict
)

// Error 规则集字段级错误。
//
// 三条纪律：
//
//  1. **字段级**：每个错误都指到具体字段路径（rules[0].threshold），
//     规则是设备科自己维护的配置，写错时要立刻知道改哪儿。
//  2. **错误码分级**：缺字段、类型错、未知字段、阈值越界、基线未登记各给
//     一个码 —— 「是 YAML 写坏了」与「是口径没选定」是两件不同的事，
//     混成一个码就得多问一轮。
//  3. **不 panic**：任何输入都不炸。规则集加载失败必须是一句能照着改的提示。
type Error struct {
	// Code 错误码。
	Code ErrorCode
	// Field 出问题的字段路径，如 rules[0].threshold。
	Field string
	// Source 出问题的文件（加载字节流时可能为空）。
	Source string
	// Line YAML 里的行号（1 起；能定位到行就带上）。
	Line int
	// Message 一句可执行的说明：改哪儿、改成什么。
	Message string
	// Err 原始错误（可为 nil）。
	Err error
}

// Error 渲染成「错误码 [文件/字段] 第 X 行：说明」。
func (e *Error) Error() string {
	var where string
	switch {
	case e.Source != "" && e.Field != "":
		where = fmt.Sprintf("%s/%s", e.Source, e.Field)
	case e.Source != "":
		where = e.Source
	case e.Field != "":
		where = e.Field
	default:
		where = "规则集"
	}
	if e.Line > 0 {
		where = fmt.Sprintf("%s 第 %d 行", where, e.Line)
	}
	return fmt.Sprintf("%s [%s] %s", e.Code, where, e.Message)
}

// Unwrap 保留原始错误，errors.Is / errors.As 仍能向下匹配。
func (e *Error) Unwrap() error { return e.Err }

// CodeOf 从任意错误里取出规则集错误码；不是规则集错误时返回空串。
func CodeOf(err error) string {
	var re *Error
	if errors.As(err, &re) {
		return string(re.Code)
	}
	return ""
}

// newError 造一个规则集错误。
func newError(code ErrorCode, source, field string, line int, message string, cause error) *Error {
	return &Error{
		Code:    code,
		Field:   field,
		Source:  source,
		Line:    line,
		Message: message,
		Err:     cause,
	}
}
