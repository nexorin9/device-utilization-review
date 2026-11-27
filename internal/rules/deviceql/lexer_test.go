package deviceql_test

import (
	"errors"
	"strings"
	"testing"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/rules/deviceql"
)

// types 返回 token 类型序列。
func types(toks []deviceql.Token) []string {
	out := make([]string, 0, len(toks))
	for _, t := range toks {
		out = append(out, t.Type.String())
	}
	return out
}

// values 返回 token 原文序列。
func values(toks []deviceql.Token) []string {
	out := make([]string, 0, len(toks))
	for _, t := range toks {
		out = append(out, t.Value)
	}
	return out
}

// lexErr 取词法错误；不是词法错误时返回 nil。
func lexErr(t *testing.T, err error) *deviceql.LexError {
	t.Helper()
	if err == nil {
		return nil
	}
	var le *deviceql.LexError
	if !errors.As(err, &le) {
		t.Fatalf("错误 %v 不是 *deviceql.LexError", err)
	}
	return le
}

// TestLexSplitsFullExpression 一条完整表达式的切分。
//
// 这条表达式就是设备科实际会写的样子：窗口函数 + 标签选择器 + 时长窗口 +
// 与同期基线比较 + 阈值系数。
func TestLexSplitsFullExpression(t *testing.T) {
	src := `avg_over_time(usage_count{dept_code="放射科"}[30d]) < baseline_self(usage_count[90d]) * 0.5`
	toks, err := deviceql.Lex(src)
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	wantTypes := []string{
		"KEYWORD", "LPAREN", "IDENT", "LBRACE", "DIMENSION", "ASSIGN", "STRING",
		"RBRACE", "LBRACKET", "DURATION", "RBRACKET", "RPAREN",
		"COMPARE", "KEYWORD", "LPAREN", "IDENT", "LBRACKET", "DURATION",
		"RBRACKET", "RPAREN", "OP", "NUMBER", "EOF",
	}
	gotTypes := types(toks)
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("token 数 = %d（%v），期望 %d（%v）", len(gotTypes), gotTypes, len(wantTypes), wantTypes)
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Errorf("第 %d 个 token 类型 = %s，期望 %s", i, gotTypes[i], wantTypes[i])
		}
	}
	wantValues := []string{
		"avg_over_time", "(", "usage_count", "{", "dept_code", "=", "放射科",
		"}", "[", "30d", "]", ")",
		"<", "baseline_self", "(", "usage_count", "[", "90d",
		"]", ")", "*", "0.5", "",
	}
	gotValues := values(toks)
	for i := range wantValues {
		if gotValues[i] != wantValues[i] {
			t.Errorf("第 %d 个 token 原文 = %q，期望 %q", i, gotValues[i], wantValues[i])
		}
	}
	// 末尾一定是 EOF
	if last := toks[len(toks)-1]; last.Type != deviceql.TokenEOF {
		t.Errorf("最后一个 token 类型 = %s，期望 EOF", last.Type)
	}
	// 每个 token 都带位置
	for i, tok := range toks {
		if tok.Line < 1 || tok.Col < 1 {
			t.Errorf("第 %d 个 token 位置缺失：line=%d col=%d", i, tok.Line, tok.Col)
		}
	}
}

// TestLexDurationLiterals 数字与时间单位粘在一起时切成一个时长字面量。
func TestLexDurationLiterals(t *testing.T) {
	cases := []struct {
		src      string
		wantVal  float64
		wantUnit string
	}{
		{"30d", 30, "d"},
		{"30m", 30, "m"},
		{"90d", 90, "d"},
		{"2h", 2, "h"},
		{"45s", 45, "s"},
		{"1w", 1, "w"},
		{"500ms", 500, "ms"},
		{"0.5h", 0.5, "h"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			toks, err := deviceql.Lex(c.src)
			if err != nil {
				t.Fatalf("不该报错，实际：%v", err)
			}
			if len(toks) != 2 {
				t.Fatalf("token 数 = %d（%v），期望 2", len(toks), values(toks))
			}
			tok := toks[0]
			if tok.Type != deviceql.TokenDuration {
				t.Errorf("类型 = %s，期望 DURATION", tok.Type)
			}
			if tok.Number != c.wantVal {
				t.Errorf("数值 = %v，期望 %v", tok.Number, c.wantVal)
			}
			if tok.Unit != c.wantUnit {
				t.Errorf("单位 = %q，期望 %q", tok.Unit, c.wantUnit)
			}
			if tok.Value != c.src {
				t.Errorf("原文 = %q，期望 %q", tok.Value, c.src)
			}
		})
	}
}

// TestLexMillisecondsNotSplit 500ms 不会被切成 500m 加 s。
func TestLexMillisecondsNotSplit(t *testing.T) {
	toks, err := deviceql.Lex("500ms")
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	if len(toks) != 2 || toks[0].Type != deviceql.TokenDuration {
		t.Fatalf("token 序列 = %v，期望只有一个 DURATION", values(toks))
	}
	if toks[0].Unit != "ms" {
		t.Errorf("单位 = %q，期望 %q", toks[0].Unit, "ms")
	}
}

// TestLexNumberFollowedByUnregisteredUnit 数字后面粘了不认识的单位要报错，
// 且错误带行号列号 —— 不能切成两个 token 让语法层去猜。
func TestLexNumberFollowedByUnregisteredUnit(t *testing.T) {
	toks, err := deviceql.Lex("usage_count[30x]")
	if err == nil {
		t.Fatalf("该报错，实际切出 %v", values(toks))
	}
	le := lexErr(t, err)
	if le.Code() != errcode.CodeRuleLexError {
		t.Errorf("错误码 = %s，期望 %s", le.Code(), errcode.CodeRuleLexError)
	}
	if le.Line != 1 {
		t.Errorf("行号 = %d，期望 1", le.Line)
	}
	// 位置指在出错的单位字符 'x' 上（第 15 列），不是数字 '30' 的起点（第 13 列）
	if le.Col != 15 {
		t.Errorf("列号 = %d，期望 15（出错的那个字符）", le.Col)
	}
	if !strings.Contains(le.Error(), "第 1 行第 15 列") {
		t.Errorf("错误信息没带行号列号：%s", le.Error())
	}
	if !strings.Contains(le.Error(), "时间单位") {
		t.Errorf("错误信息没说明是时间单位的问题：%s", le.Error())
	}
}

// TestLexUnknownCharBecomesUnknownToken 非法字符落成 UNKNOWN token，
// 不报错也不 panic —— 位置留给语法层去报。
func TestLexUnknownCharBecomesUnknownToken(t *testing.T) {
	toks, err := deviceql.Lex("usage_count @ 30")
	if err != nil {
		t.Fatalf("非法字符不该让词法层报错，实际：%v", err)
	}
	unk, ok := deviceql.FirstUnknown(toks)
	if !ok {
		t.Fatal("没切出 UNKNOWN token")
	}
	if unk.Value != "@" {
		t.Errorf("UNKNOWN 原文 = %q，期望 %q", unk.Value, "@")
	}
	if unk.Line != 1 || unk.Col != 13 {
		t.Errorf("UNKNOWN 位置 = %d 行 %d 列，期望 1 行 13 列", unk.Line, unk.Col)
	}
	// 非法字符之后的 token 照常切出来
	if len(toks) != 4 {
		t.Errorf("token 数 = %d（%v），期望 4", len(toks), values(toks))
	}
}

// TestLexUnterminatedString 字符串没闭合要报错，位置指回开引号那一处。
func TestLexUnterminatedString(t *testing.T) {
	src := `avg_over_time(usage_count{dept_code="放射科}[30d])`
	toks, err := deviceql.Lex(src)
	if err == nil {
		t.Fatalf("该报错，实际切出 %v", values(toks))
	}
	le := lexErr(t, err)
	quoteCol := len([]rune(src[:strings.Index(src, `"`)])) + 1
	if le.Line != 1 {
		t.Errorf("行号 = %d，期望 1", le.Line)
	}
	if le.Col != quoteCol {
		t.Errorf("列号 = %d，期望 %d（开引号那一列）", le.Col, quoteCol)
	}
	if !strings.Contains(le.Error(), "没有闭合") {
		t.Errorf("错误信息没说明是没闭合：%s", le.Error())
	}
	// 错之前的 token 照样返回 —— 界面要能显示「已经切到哪儿了」
	if len(toks) == 0 {
		t.Error("出错前的 token 没返回")
	}
}

// TestLexStringEscapes 字符串转义。
func TestLexStringEscapes(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{`"放射科"`, "放射科"},
		{`'放射科'`, "放射科"},
		{`"a\"b"`, `a"b`},
		{`"a\\b"`, `a\b`},
		{`"a\nb"`, "a\nb"},
		{`"a\tb"`, "a\tb"},
		{`"中"`, "中"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			toks, err := deviceql.Lex(c.src)
			if err != nil {
				t.Fatalf("不该报错，实际：%v", err)
			}
			if toks[0].Type != deviceql.TokenString {
				t.Fatalf("类型 = %s，期望 STRING", toks[0].Type)
			}
			if toks[0].Value != c.want {
				t.Errorf("字符串值 = %q，期望 %q", toks[0].Value, c.want)
			}
		})
	}
}

// TestLexInvalidEscape 未登记的转义要报错。
func TestLexInvalidEscape(t *testing.T) {
	_, err := deviceql.Lex(`"a\qb"`)
	if err == nil {
		t.Fatal("该报错")
	}
	le := lexErr(t, err)
	if le.Code() != errcode.CodeRuleLexError {
		t.Errorf("错误码 = %s，期望 %s", le.Code(), errcode.CodeRuleLexError)
	}
	if !strings.Contains(le.Error(), "转义") {
		t.Errorf("错误信息没提转义：%s", le.Error())
	}
}

// TestLexStringCannotSpanLines 字符串不能跨行。
func TestLexStringCannotSpanLines(t *testing.T) {
	_, err := deviceql.Lex("\"放射\n科\"")
	if err == nil {
		t.Fatal("该报错")
	}
	le := lexErr(t, err)
	if !strings.Contains(le.Error(), "跨行") {
		t.Errorf("错误信息没提跨行：%s", le.Error())
	}
}

// TestLexChineseLabelName 中文标签名能切出来，值也照旧是字符串。
func TestLexChineseLabelName(t *testing.T) {
	src := `{科室="放射科"}`
	toks, err := deviceql.Lex(src)
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	wantTypes := []string{"LBRACE", "IDENT", "ASSIGN", "STRING", "RBRACE", "EOF"}
	gotTypes := types(toks)
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Errorf("第 %d 个 token 类型 = %s，期望 %s", i, gotTypes[i], wantTypes[i])
		}
	}
	if toks[1].Value != "科室" {
		t.Errorf("中文标签名 = %q，期望 %q", toks[1].Value, "科室")
	}
	if toks[3].Value != "放射科" {
		t.Errorf("标签值 = %q，期望 %q", toks[3].Value, "放射科")
	}
	// 中文按字符算列：{ 在第 1 列，「科室」占第 2、3 列，= 在第 4 列
	if toks[3].Col != 5 {
		t.Errorf("中文串的列号 = %d，期望 5（一个汉字占一列）", toks[3].Col)
	}
}

// TestLexKeywordVersusUserLabel 关键字与用户标签分开切。
func TestLexKeywordVersusUserLabel(t *testing.T) {
	cases := []struct {
		src      string
		wantType deviceql.TokenType
	}{
		{"avg_over_time", deviceql.TokenKeyword},
		{"baseline_self", deviceql.TokenKeyword},
		{"baseline_peer", deviceql.TokenKeyword},
		{"baseline_median", deviceql.TokenKeyword},
		{"count_over_time", deviceql.TokenKeyword},
		{"and", deviceql.TokenKeyword},
		{"or", deviceql.TokenKeyword},
		{"not", deviceql.TokenKeyword},
		{"dept_code", deviceql.TokenDimension},
		{"asset_no", deviceql.TokenDimension},
		{"usage_count", deviceql.TokenIdent},
		{"自定义标签", deviceql.TokenIdent},
		{"avg_over_by_time", deviceql.TokenIdent},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			toks, err := deviceql.Lex(c.src)
			if err != nil {
				t.Fatalf("不该报错，实际：%v", err)
			}
			if toks[0].Type != c.wantType {
				t.Errorf("%q 类型 = %s，期望 %s", c.src, toks[0].Type, c.wantType)
			}
		})
	}
}

// TestLexSkipsCommentsAndWhitespace 注释与空白跳过，全角空格也算空白。
func TestLexSkipsCommentsAndWhitespace(t *testing.T) {
	src := "# 这是一条注释\navg_over_time(usage_count[30d]) // 行尾注释\n\t{dept_code=\"放射科\"}"
	toks, err := deviceql.Lex(src)
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	for _, tok := range toks {
		if tok.Type == deviceql.TokenUnknown {
			t.Errorf("注释 / 空白没跳干净，切出了 UNKNOWN：%q", tok.Value)
		}
		if strings.HasPrefix(tok.Value, "#") || strings.HasPrefix(tok.Value, "//") {
			t.Errorf("注释没跳干净：%q", tok.Value)
		}
	}
	// 注释在第 1 行，`{` 在第 3 行 —— 行号不能被注释带偏
	for _, tok := range toks {
		if tok.Value == "{" {
			if tok.Line != 3 {
				t.Errorf("花括号行号 = %d，期望 3", tok.Line)
			}
		}
	}
}

// TestLexFullWidthSpaceIsWhitespace 全角空格当空白处理。
func TestLexFullWidthSpaceIsWhitespace(t *testing.T) {
	toks, err := deviceql.Lex("usage_count　30")
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	if len(toks) != 3 {
		t.Fatalf("token 数 = %d（%v），期望 3", len(toks), values(toks))
	}
	if toks[0].Type != deviceql.TokenIdent || toks[1].Type != deviceql.TokenNumber {
		t.Errorf("切分 = %v，期望 IDENT + NUMBER", types(toks))
	}
}

// TestLexErrorCarriesLineAndColumn 多行表达式里的错误要报到正确的那一行那一列。
func TestLexErrorCarriesLineAndColumn(t *testing.T) {
	src := "avg_over_time(usage_count[30d])\n" +
		"  and\n" +
		"  baseline_self(usage_count[90x])"
	_, err := deviceql.Lex(src)
	if err == nil {
		t.Fatal("该报错")
	}
	le := lexErr(t, err)
	if le.Line != 3 {
		t.Errorf("行号 = %d，期望 3", le.Line)
	}
	// 第 3 行里出错的 'x' 在第 31 列（两个空格缩进）
	wantCol := len([]rune("  baseline_self(usage_count[90")) + 1
	if le.Col != wantCol {
		t.Errorf("列号 = %d，期望 %d", le.Col, wantCol)
	}
	if !strings.Contains(le.Error(), "第 3 行") {
		t.Errorf("错误信息没带行号：%s", le.Error())
	}
}

// TestLexColumnCountsCharactersNotBytes 列号按字符算，不按字节。
func TestLexColumnCountsCharactersNotBytes(t *testing.T) {
	// 三个汉字（每个 3 字节）后面接一个非法单位
	src := "使用量[30x]"
	_, err := deviceql.Lex(src)
	if err == nil {
		t.Fatal("该报错")
	}
	le := lexErr(t, err)
	if le.Col != 7 {
		t.Errorf("列号 = %d，期望 7（按字符算；按字节算会是 13）", le.Col)
	}
}

// TestLexNeverPanics 乱七八糟的输入不能把词法层搞崩。
func TestLexNeverPanics(t *testing.T) {
	inputs := []string{
		"", " ", "\n\n", "#", "//", "\"", "'", "\\", "{{{", ")))", "[]",
		"=", "==", "!=", "!", "&&", "||", "&", "|", "<", ">", "<=", ">=",
		"1e", "1e+", "1.2.3", "..", "0x", "30", "30d", "30ms", "30m",
		"\"\\u", "\"\\uZZZZ\"", "\"\\q\"", "设备", "{}", "[]()", "avg_over_time(",
		"avg_over_time(usage_count[30d]) <", "\x00", "\x01\x02",
	}
	for _, src := range inputs {
		t.Run(src, func(t *testing.T) {
			toks, err := deviceql.Lex(src)
			if err != nil {
				// 报错也接受，但错误必须带行号列号且能被识别为词法错误
				le := lexErr(t, err)
				if le.Line < 1 || le.Col < 1 {
					t.Errorf("错误位置缺失：line=%d col=%d", le.Line, le.Col)
				}
				if le.Code() != errcode.CodeRuleLexError {
					t.Errorf("错误码 = %s，期望 %s", le.Code(), errcode.CodeRuleLexError)
				}
				return
			}
			if len(toks) == 0 {
				t.Fatal("没切出任何 token")
			}
			if toks[len(toks)-1].Type != deviceql.TokenEOF {
				t.Errorf("最后一个 token 不是 EOF：%v", values(toks))
			}
		})
	}
}

// TestLexEmptySource 只切出一个 EOF。
func TestLexEmptySource(t *testing.T) {
	toks, err := deviceql.Lex("")
	if err != nil {
		t.Fatalf("不该报错，实际：%v", err)
	}
	if len(toks) != 1 || toks[0].Type != deviceql.TokenEOF {
		t.Errorf("token 序列 = %v，期望只有一个 EOF", types(toks))
	}
}

// TestRegisteredTables 三张登记表的内容与一致性。
func TestRegisteredTables(t *testing.T) {
	funcs := deviceql.WindowFuncs()
	if len(funcs) != 10 {
		t.Errorf("窗口 / 基线函数 = %d 个，期望 10", len(funcs))
	}
	for _, f := range funcs {
		if !deviceql.IsWindowFunc(f) {
			t.Errorf("%q 在表里却不是窗口函数", f)
		}
		toks, err := deviceql.Lex(f)
		if err != nil {
			t.Fatalf("%q 不该报错：%v", f, err)
		}
		if toks[0].Type != deviceql.TokenKeyword {
			t.Errorf("%q 类型 = %s，期望 KEYWORD", f, toks[0].Type)
		}
	}
	dims := deviceql.DimensionNames()
	if len(dims) == 0 {
		t.Error("设备维度名登记表是空的")
	}
	for _, d := range dims {
		if !deviceql.IsDimension(d) {
			t.Errorf("%q 在表里却不是设备维度名", d)
		}
	}
	for _, u := range deviceql.TimeUnits() {
		if !deviceql.IsTimeUnit(u) {
			t.Errorf("%q 在表里却不是时间单位", u)
		}
	}
	if deviceql.IsTimeUnit("x") {
		t.Error("x 不该是登记在册的时间单位")
	}
	if deviceql.IsWindowFunc("foo_over_time") {
		t.Error("foo_over_time 不该是登记在册的窗口函数")
	}
	if deviceql.IsDimension("dep") {
		t.Error("dep 不该是登记在册的设备维度名")
	}
}

// TestLexErrorIsStructuredError 词法错误能从统一错误码表里取到错误码。
func TestLexErrorIsStructuredError(t *testing.T) {
	_, err := deviceql.Lex("\"没闭合")
	if err == nil {
		t.Fatal("该报错")
	}
	var structured *errcode.Error
	if !errors.As(err, &structured) {
		t.Fatal("词法错误里取不到 *errcode.Error")
	}
	if structured.Code != errcode.CodeRuleLexError {
		t.Errorf("错误码 = %s，期望 %s", structured.Code, errcode.CodeRuleLexError)
	}
	if structured.Stage != errcode.ScopeRules {
		t.Errorf("阶段 = %s，期望 %s", structured.Stage, errcode.ScopeRules)
	}
	spec, ok := errcode.Lookup(structured.Code)
	if !ok {
		t.Fatalf("错误码 %s 没登记在统一表里", structured.Code)
	}
	if spec.Scope != errcode.ScopeRules {
		t.Errorf("错误码 %s 的阶段域 = %s，期望 %s", structured.Code, spec.Scope, errcode.ScopeRules)
	}
	if errcode.Retryable(errcode.CodeRuleLexError) {
		t.Error("规则写错不该判为可重试：重投同样的规则还是同样的错")
	}
}
