package deviceql

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"device-utilization-review/internal/errcode"
)

// parseOK 解析并断言成功。
func parseOK(t *testing.T, src string) Expr {
	t.Helper()
	expr, err := Parse(src)
	if err != nil {
		t.Fatalf("解析 %q 失败：%v", src, err)
	}
	return expr
}

// parseErr 解析并断言失败，返回错误。
func parseErr(t *testing.T, src string) error {
	t.Helper()
	expr, err := Parse(src)
	if err == nil {
		t.Fatalf("解析 %q 本该失败，却成功了：%s", src, Format(expr))
	}
	if expr != nil {
		t.Fatalf("解析 %q 失败时不该返回语法树", src)
	}
	return err
}

// assertSyntaxError 断言是语法错误（错误码 + 阶段域 + 行列号）。
func assertSyntaxError(t *testing.T, err error, wantLine, wantCol int) *ParseError {
	t.Helper()
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("错误不是 *ParseError：%v", err)
	}
	if pe.Code() != errcode.CodeRuleSyntaxError {
		t.Fatalf("错误码 = %s，期望 %s", pe.Code(), errcode.CodeRuleSyntaxError)
	}
	var ee *errcode.Error
	if !errors.As(err, &ee) {
		t.Fatalf("错误里取不到 *errcode.Error：%v", err)
	}
	if ee.Stage != errcode.ScopeRules {
		t.Fatalf("阶段域 = %q，期望 %q", ee.Stage, errcode.ScopeRules)
	}
	if ee.Retryable {
		t.Fatal("语法错误不应判为可重试：规则得改好了才能继续求值")
	}
	if wantLine > 0 && pe.Line != wantLine {
		t.Fatalf("行号 = %d，期望 %d（%v）", pe.Line, wantLine, err)
	}
	if wantCol > 0 && pe.Col != wantCol {
		t.Fatalf("列号 = %d，期望 %d（%v）", pe.Col, wantCol, err)
	}
	return pe
}

// sameTree 判断两棵语法树结构相同（不比位置）。
func sameTree(a, b Expr) bool {
	switch x := a.(type) {
	case *SelectorExpr:
		y, ok := b.(*SelectorExpr)
		if !ok || x.Metric != y.Metric || len(x.Matchers) != len(y.Matchers) {
			return false
		}
		for i := range x.Matchers {
			if x.Matchers[i] != y.Matchers[i] {
				return false
			}
		}
		return true
	case *DurationLiteral:
		y, ok := b.(*DurationLiteral)
		return ok && x.Value == y.Value && x.Unit == y.Unit
	case *NumberLiteral:
		y, ok := b.(*NumberLiteral)
		return ok && x.Value == y.Value
	case *WindowFunc:
		y, ok := b.(*WindowFunc)
		return ok && x.Func == y.Func && sameTree(x.Selector, y.Selector) && sameTree(x.Range, y.Range)
	case *BaselineFunc:
		y, ok := b.(*BaselineFunc)
		return ok && x.Func == y.Func && sameTree(x.Selector, y.Selector) && sameTree(x.Range, y.Range)
	case *CompareExpr:
		y, ok := b.(*CompareExpr)
		return ok && x.Op == y.Op && sameTree(x.LHS, y.LHS) && sameTree(x.RHS, y.RHS)
	case *LogicalExpr:
		y, ok := b.(*LogicalExpr)
		if !ok || x.Op != y.Op || !sameTree(x.LHS, y.LHS) {
			return false
		}
		if x.RHS == nil || y.RHS == nil {
			return x.RHS == nil && y.RHS == nil
		}
		return sameTree(x.RHS, y.RHS)
	case *BinaryExpr:
		y, ok := b.(*BinaryExpr)
		return ok && x.Op == y.Op && sameTree(x.LHS, y.LHS) && sameTree(x.RHS, y.RHS)
	default:
		return false
	}
}

// TestParseValidExpressions 合法表达式：建出的树节点类型与字段都对。
func TestParseValidExpressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "窗口函数比基线",
			src:  "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d])",
			want: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d])",
		},
		{
			name: "带维度条件与阈值系数",
			src:  `avg_over_time(usage_count{dept_code="放射科"}[30d]) < baseline_self(usage_count[90d]) * 0.5`,
			want: `avg_over_time(usage_count{dept_code="放射科"}[30d]) < baseline_self(usage_count[90d]) * 0.5`,
		},
		{
			name: "逻辑与",
			src:  "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) and count_over_time(usage_count[30d]) == 0",
			want: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) && count_over_time(usage_count[30d]) == 0",
		},
		{
			name: "逻辑或字面量",
			src:  "avg_over_time(a[30d]) < baseline_self(a[90d]) or avg_over_time(b[30d]) < baseline_self(b[90d])",
			want: "avg_over_time(a[30d]) < baseline_self(a[90d]) || avg_over_time(b[30d]) < baseline_self(b[90d])",
		},
		{
			name: "取反",
			src:  "!(avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]))",
			want: "!(avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]))",
		},
		{
			name: "多维度匹配",
			src:  `avg_over_time(usage_count{dept_code="放射科", category="CT"}[30d]) < baseline_self(usage_count[90d])`,
			want: `avg_over_time(usage_count{dept_code="放射科", category="CT"}[30d]) < baseline_self(usage_count[90d])`,
		},
		{
			name: "基线三类",
			src:  "avg_over_time(usage_count[30d]) < baseline_peer(usage_count[90d])",
			want: "avg_over_time(usage_count[30d]) < baseline_peer(usage_count[90d])",
		},
		{
			name: "毫秒窗口",
			src:  "max_over_time(on_time_minutes[500ms]) > 30",
			want: "max_over_time(on_time_minutes[500ms]) > 30",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expr := parseOK(t, c.src)
			if got := Format(expr); got != c.want {
				t.Fatalf("打印结果 = %q，期望 %q", got, c.want)
			}
		})
	}
}

// TestParseSelectorStructure 选择器的指标名与维度条件逐项对得上。
func TestParseSelectorStructure(t *testing.T) {
	expr := parseOK(t, `avg_over_time(usage_count{dept_code="放射科", category="CT"}[30d]) < 1`)
	cmp, ok := expr.(*CompareExpr)
	if !ok {
		t.Fatalf("顶层不是比较式：%T", expr)
	}
	wf, ok := cmp.LHS.(*WindowFunc)
	if !ok {
		t.Fatalf("左边不是窗口函数：%T", cmp.LHS)
	}
	if wf.Func != "avg_over_time" {
		t.Fatalf("函数名 = %q", wf.Func)
	}
	if wf.Selector.Metric != "usage_count" {
		t.Fatalf("指标名 = %q", wf.Selector.Metric)
	}
	if len(wf.Selector.Matchers) != 2 {
		t.Fatalf("维度条件数 = %d，期望 2", len(wf.Selector.Matchers))
	}
	if wf.Selector.Matchers[0] != (Matcher{Key: "dept_code", Value: "放射科"}) {
		t.Fatalf("第一条维度条件 = %+v", wf.Selector.Matchers[0])
	}
	if wf.Selector.Matchers[1] != (Matcher{Key: "category", Value: "CT"}) {
		t.Fatalf("第二条维度条件 = %+v", wf.Selector.Matchers[1])
	}
	if wf.Range == nil || wf.Range.Value != 30 || wf.Range.Unit != "d" {
		t.Fatalf("窗口长度 = %+v", wf.Range)
	}
}

// TestParsePrecedence 优先级：比较 > 逻辑与 > 逻辑或。
func TestParsePrecedence(t *testing.T) {
	// a < b and c < d or e < f  ⇒  (a<b and c<d) or (e<f)
	expr := parseOK(t, "avg_over_time(a[30d]) < 1 and avg_over_time(b[30d]) < 2 or avg_over_time(c[30d]) < 3")
	or, ok := expr.(*LogicalExpr)
	if !ok || or.Op != "||" {
		t.Fatalf("顶层不是逻辑或：%T / %v", expr, or)
	}
	and, ok := or.LHS.(*LogicalExpr)
	if !ok || and.Op != "&&" {
		t.Fatalf("逻辑或的左边不是逻辑与：%T", or.LHS)
	}
	if _, ok := and.LHS.(*CompareExpr); !ok {
		t.Fatalf("逻辑与的左边不是比较式：%T", and.LHS)
	}
	if _, ok := or.RHS.(*CompareExpr); !ok {
		t.Fatalf("逻辑或的右边不是比较式：%T", or.RHS)
	}

	// a < b or c < d and e < f  ⇒  (a<b) or (c<d and e<f)
	expr = parseOK(t, "avg_over_time(a[30d]) < 1 or avg_over_time(b[30d]) < 2 and avg_over_time(c[30d]) < 3")
	or, ok = expr.(*LogicalExpr)
	if !ok || or.Op != "||" {
		t.Fatalf("顶层不是逻辑或：%T", expr)
	}
	if _, ok := or.LHS.(*CompareExpr); !ok {
		t.Fatalf("逻辑或的左边不是比较式：%T", or.LHS)
	}
	if _, ok := or.RHS.(*LogicalExpr); !ok {
		t.Fatalf("逻辑或的右边不是逻辑与：%T", or.RHS)
	}
}

// TestParseParenthesesChangePriority 括号能改优先级。
func TestParseParenthesesChangePriority(t *testing.T) {
	expr := parseOK(t, "(avg_over_time(a[30d]) < 1 or avg_over_time(b[30d]) < 2) and avg_over_time(c[30d]) < 3")
	and, ok := expr.(*LogicalExpr)
	if !ok || and.Op != "&&" {
		t.Fatalf("顶层不是逻辑与：%T", expr)
	}
	if _, ok := and.LHS.(*LogicalExpr); !ok {
		t.Fatalf("逻辑与的左边不是括号里的逻辑或：%T", and.LHS)
	}
}

// TestParseComparisonNotAssociative 比较算子不能连着写。
func TestParseComparisonNotAssociative(t *testing.T) {
	err := parseErr(t, "avg_over_time(a[30d]) < avg_over_time(b[30d]) < avg_over_time(c[30d])")
	pe := assertSyntaxError(t, err, 0, 0)
	if !strings.Contains(pe.Error(), "比较算子不能连着写") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
}

// TestParseMissingField 缺字段：选择器不能单独用、缺指标名、取值没写。
func TestParseMissingField(t *testing.T) {
	t.Run("选择器不能单独作表达式", func(t *testing.T) {
		err := parseErr(t, `usage_count{dept_code="放射科"}`)
		pe := assertSyntaxError(t, err, 1, 1)
		if !strings.Contains(pe.Error(), "顶层表达式必须是判定式") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
	t.Run("函数缺参数", func(t *testing.T) {
		err := parseErr(t, "avg_over_time()")
		pe := assertSyntaxError(t, err, 0, 0)
		if !strings.Contains(pe.Error(), "缺参数") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
	t.Run("维度取值没写", func(t *testing.T) {
		err := parseErr(t, `avg_over_time(usage_count{dept_code=}[30d]) < 1`)
		pe := assertSyntaxError(t, err, 0, 0)
		if !strings.Contains(pe.Error(), "取值要写成字符串") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
	t.Run("维度名不在册", func(t *testing.T) {
		err := parseErr(t, `avg_over_time(usage_count{usage_kind="CT"}[30d]) < 1`)
		pe := assertSyntaxError(t, err, 0, 0)
		if !strings.Contains(pe.Error(), "不是登记在册的设备维度名") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
	t.Run("维度后面不是等号", func(t *testing.T) {
		err := parseErr(t, `avg_over_time(usage_count{dept_code=="放射科"}[30d]) < 1`)
		pe := assertSyntaxError(t, err, 0, 0)
		if !strings.Contains(pe.Error(), "单个等号") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
}

// TestParseTypeMismatch 类型不匹配：序列相乘、常量比常量、逻辑算子作用在数字上。
func TestParseTypeMismatch(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "序列与序列不能相加",
			src:  "avg_over_time(a[30d]) + avg_over_time(b[30d]) < 1",
			want: "指标序列之间不能做算术运算",
		},
		{
			name: "两个常量比较没有意义",
			src:  "0.5 < 0.3",
			want: "两个常量比较没有意义",
		},
		{
			name: "逻辑算子作用在序列上",
			src:  "avg_over_time(a[30d]) && avg_over_time(b[30d])",
			want: "逻辑算子只能作用在判定式上",
		},
		{
			name: "取反作用在数字上",
			src:  "!1",
			want: "取反只能作用在判定式上",
		},
		{
			name: "时长不能直接比较",
			src:  "30d < 1",
			want: "时长只能写在方括号里当窗口长度",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := parseErr(t, c.src)
			pe := assertSyntaxError(t, err, 0, 0)
			if !strings.Contains(pe.Error(), c.want) {
				t.Fatalf("错误提示 %q 里没有 %q", pe.Error(), c.want)
			}
		})
	}
}

// TestParseWindowFuncMissingArgs 窗口函数缺参数：缺窗口长度、括号没闭合。
func TestParseWindowFuncMissingArgs(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"缺窗口长度", "avg_over_time(usage_count) < 1", "缺窗口长度"},
		{"基线缺窗口长度", "baseline_self(usage_count) < 1", "缺窗口长度"},
		{"函数后缺括号", "avg_over_time usage_count[30d] < 1", "后面缺一对括号"},
		{"括号没闭合", "avg_over_time(usage_count[30d] < 1", "括号没闭合"},
		{"方括号没闭合", "avg_over_time(usage_count[30d < 1", "窗口长度没闭合"},
		{"窗口长度不是时长", "avg_over_time(usage_count[30]) < 1", "窗口长度要写成时长"},
		{"窗口长度为零", "avg_over_time(usage_count[0d]) < 1", "窗口长度必须大于 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := parseErr(t, c.src)
			pe := assertSyntaxError(t, err, 0, 0)
			if !strings.Contains(pe.Error(), c.want) {
				t.Fatalf("错误提示 %q 里没有 %q", pe.Error(), c.want)
			}
		})
	}
}

// TestParseInvalidUnit 单位非法：词法层拦的与语法层拦的分别验证。
func TestParseInvalidUnit(t *testing.T) {
	t.Run("词法层拦下", func(t *testing.T) {
		_, err := Parse("avg_over_time(usage_count[30x]) < 1")
		var le *LexError
		if !errors.As(err, &le) {
			t.Fatalf("错误不是 *LexError：%v", err)
		}
		if le.Code() != errcode.CodeRuleLexError {
			t.Fatalf("错误码 = %s，期望 %s", le.Code(), errcode.CodeRuleLexError)
		}
	})
	t.Run("语法层兜住", func(t *testing.T) {
		// 直接喂 token 序列：绕过词法层，验证语法层自己也认单位表。
		toks := []Token{
			{Type: TokenKeyword, Value: "avg_over_time", Line: 1, Col: 1},
			{Type: TokenLParen, Value: "(", Line: 1, Col: 14},
			{Type: TokenIdent, Value: "usage_count", Line: 1, Col: 15},
			{Type: TokenLBracket, Value: "[", Line: 1, Col: 26},
			{Type: TokenDuration, Value: "30x", Number: 30, Unit: "x", Line: 1, Col: 27},
			{Type: TokenRBracket, Value: "]", Line: 1, Col: 30},
			{Type: TokenRParen, Value: ")", Line: 1, Col: 31},
			{Type: TokenEOF, Line: 1, Col: 32},
		}
		_, err := ParseTokens(toks)
		pe := assertSyntaxError(t, err, 1, 27)
		if !strings.Contains(pe.Error(), "时间单位") {
			t.Fatalf("错误提示没点名问题：%v", err)
		}
	})
}

// TestParseNestingDepthExceeded 括号嵌套超过上限。
func TestParseNestingDepthExceeded(t *testing.T) {
	deep := strings.Repeat("(", MaxParseDepth+5) +
		"avg_over_time(usage_count[30d]) < 1" +
		strings.Repeat(")", MaxParseDepth+5)
	err := parseErr(t, deep)
	pe := assertSyntaxError(t, err, 0, 0)
	if !strings.Contains(pe.Error(), "嵌套超过上限") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
	// 上限之内必须能解析。
	ok := strings.Repeat("(", MaxParseDepth-1) +
		"avg_over_time(usage_count[30d]) < 1" +
		strings.Repeat(")", MaxParseDepth-1)
	parseOK(t, ok)
}

// TestParseErrorCarriesLineAndColumn 错误必须指到具体位置。
func TestParseErrorCarriesLineAndColumn(t *testing.T) {
	err := parseErr(t, "avg_over_time(usage_count[30d]) <\n  baseline_self(usage_count[90d]")
	pe := assertSyntaxError(t, err, 2, 0)
	if pe.Detail == "" {
		t.Fatal("错误没带出错处的原文片段")
	}
	if !strings.Contains(pe.Error(), "第 2 行") {
		t.Fatalf("错误文本里没有行号：%v", err)
	}
}

// TestParseRejectsIllegalChar 非法字符由语法层报错（词法层放过它）。
func TestParseRejectsIllegalChar(t *testing.T) {
	err := parseErr(t, "avg_over_time(usage_count[30d]) < 1 @ 2")
	pe := assertSyntaxError(t, err, 1, 37)
	if !strings.Contains(pe.Error(), "非法字符") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
}

// TestParseUnknownFunction 未登记的函数名要指出来，不当指标名处理。
func TestParseUnknownFunction(t *testing.T) {
	err := parseErr(t, "foo_over_time(usage_count[30d]) < 1")
	pe := assertSyntaxError(t, err, 0, 0)
	if !strings.Contains(pe.Error(), "不是登记在册的窗口 / 基线函数") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
}

// TestParseTopLevelMustBeBoolean 顶层必须是判定式。
func TestParseTopLevelMustBeBoolean(t *testing.T) {
	err := parseErr(t, "avg_over_time(usage_count[30d])")
	pe := assertSyntaxError(t, err, 1, 1)
	if !strings.Contains(pe.Error(), "顶层表达式必须是判定式") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
}

// TestParseEmptyExpression 空表达式报错。
func TestParseEmptyExpression(t *testing.T) {
	err := parseErr(t, "   # 只有注释\n")
	pe := assertSyntaxError(t, err, 0, 0)
	if !strings.Contains(pe.Error(), "表达式不能为空") {
		t.Fatalf("错误提示没点名问题：%v", err)
	}
}

// TestFormatRoundTrip 打印器能还原表达式：解析 → 打印 → 再解析，树一样。
func TestFormatRoundTrip(t *testing.T) {
	srcs := []string{
		"avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d])",
		`avg_over_time(usage_count{dept_code="放射科"}[30d]) < baseline_self(usage_count[90d]) * 0.5`,
		"avg_over_time(a[30d]) < 1 and avg_over_time(b[30d]) < 2 or avg_over_time(c[30d]) < 3",
		"!(avg_over_time(a[30d]) < 1)",
		"(avg_over_time(a[30d]) < 1 or avg_over_time(b[30d]) < 2) and avg_over_time(c[30d]) < 3",
		"max_over_time(on_time_minutes[500ms]) > 30",
	}
	for _, src := range srcs {
		first := parseOK(t, src)
		printed := Format(first)
		second := parseOK(t, printed)
		if !sameTree(first, second) {
			t.Fatalf("往返后树不一样：%q → %q", src, printed)
		}
		if again := Format(second); again != printed {
			t.Fatalf("打印不幂等：%q → %q → %q", src, printed, again)
		}
	}
}

// TestFormatParenthesesOnPrint 取反的判定式要补括号，避免读成 `(!a) < b`。
func TestFormatParenthesesOnPrint(t *testing.T) {
	expr := parseOK(t, "!(avg_over_time(a[30d]) < 1)")
	got := Format(expr)
	if !strings.Contains(got, "!(") {
		t.Fatalf("打印结果没给取反的操作数补括号：%q", got)
	}
	if !sameTree(expr, parseOK(t, got)) {
		t.Fatalf("补括号后往返失败：%q", got)
	}
}

// TestParseNeverPanics 畸形输入一律不 panic。
func TestParseNeverPanics(t *testing.T) {
	bad := []string{
		"", "   ", "(", ")", "()", "{", "}", "[]", "<", ">", "==", "!=",
		"avg_over_time(", "avg_over_time()", "avg_over_time(]", "avg_over_time(usage_count[",
		"avg_over_time(usage_count[30d]", "avg_over_time(usage_count[30d]))",
		"<<<<", "&&&&", "|||", "!!!", "1 +", "1 + + 2", "* 3",
		`avg_over_time(usage_count{dept_code="放射科)[30d]) < 1`,
		`avg_over_time(usage_count{dept_code="放射科"}[30d]) < 1 extra`,
		"avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) and",
		"not", "and", "or", "not avg_over_time(a[30d]) < 1",
		"avg_over_time(usage_count[30d]) < 1 and and avg_over_time(b[30d]) < 2",
		strings.Repeat("(", 200),
		strings.Repeat(")", 200),
		"avg_over_time(usage_count[30d]) < 1 中文",
	}
	for _, src := range bad {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("解析 %q panic 了：%v", src, r)
				}
			}()
			_, _ = Parse(src)
		}()
	}
}

// TestParseErrorIsNotRetryable 语法错误不可重试：规则得改好了才能继续求值。
func TestParseErrorIsNotRetryable(t *testing.T) {
	parseErr(t, "avg_over_time(usage_count[30d]) <")
	if errcode.Retryable(errcode.CodeRuleSyntaxError) {
		t.Fatal("RULE_SYNTAX_ERROR 不应判为可重试")
	}
	spec, ok := errcode.Lookup(errcode.CodeRuleSyntaxError)
	if !ok {
		t.Fatal("RULE_SYNTAX_ERROR 没登记在统一错误码表里")
	}
	if spec.Scope != errcode.ScopeRules {
		t.Fatalf("阶段域 = %q", spec.Scope)
	}
}

// TestParseSymbolAndWordLogicalForms 符号写法与字面量写法等价。
func TestParseSymbolAndWordLogicalForms(t *testing.T) {
	symbol := parseOK(t, "avg_over_time(a[30d]) < 1 && avg_over_time(b[30d]) < 2")
	word := parseOK(t, "avg_over_time(a[30d]) < 1 and avg_over_time(b[30d]) < 2")
	if !sameTree(symbol, word) {
		t.Fatal("&& 与 and 解析结果不一致")
	}
	notSymbol := parseOK(t, "!(avg_over_time(a[30d]) < 1)")
	notWord := parseOK(t, "not (avg_over_time(a[30d]) < 1)")
	if !sameTree(notSymbol, notWord) {
		t.Fatal("! 与 not 解析结果不一致")
	}
}

// TestParsePositions 每个节点都带位置，出错时指得准。
func TestParsePositions(t *testing.T) {
	expr := parseOK(t, "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d])")
	cmp, ok := expr.(*CompareExpr)
	if !ok {
		t.Fatalf("顶层不是比较式：%T", expr)
	}
	if cmp.Pos().Line != 1 || cmp.Pos().Col != 33 {
		t.Fatalf("比较算子的位置 = %+v，期望第 1 行第 33 列", cmp.Pos())
	}
	wf := cmp.LHS.(*WindowFunc)
	if wf.Pos().Col != 1 {
		t.Fatalf("窗口函数的位置 = %+v", wf.Pos())
	}
	if wf.Range.Pos().Col != 27 {
		t.Fatalf("窗口长度的位置 = %+v，期望第 27 列", wf.Range.Pos())
	}
}

// TestParseLargeExpression 真实规模的规则表达式（多条件串联）能解析且能打印。
func TestParseLargeExpression(t *testing.T) {
	var parts []string
	for i := 0; i < 12; i++ {
		parts = append(parts, fmt.Sprintf(
			"avg_over_time(usage_count{dept_code=\"科室%02d\"}[30d]) < baseline_self(usage_count[90d]) * %.1f",
			i, 0.5-float64(i)/100))
	}
	src := strings.Join(parts, " and ")
	expr := parseOK(t, src)
	printed := Format(expr)
	if !sameTree(expr, parseOK(t, printed)) {
		t.Fatal("大表达式往返失败")
	}
}
