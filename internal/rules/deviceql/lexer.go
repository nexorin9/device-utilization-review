package deviceql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"device-utilization-review/internal/errcode"
)

// LexError 词法错误：带行号、列号与出错原文。
//
// 规则是配置不是代码 —— 改规则的是设备科的人，多半不写代码。错误提示必须
// 直接指到「第几行第几列」，并且说清「怎么改」，而不是抛一串栈。
type LexError struct {
	// Err 统一错误码表里的结构化错误（错误码 RULE_LEX_ERROR，阶段 rules）。
	Err *errcode.Error
	// Line 行号（1 起）。
	Line int
	// Col 列号（1 起，按字符计）。
	Col int
	// Detail 出错处的原文片段。
	Detail string
}

// Error 渲染成「错误码 [阶段] 第 X 行第 Y 列：说明」。
func (e *LexError) Error() string { return e.Err.Error() }

// Unwrap 保留底层错误，errors.As 能取到 *errcode.Error。
func (e *LexError) Unwrap() error { return e.Err }

// Code 返回错误码。
func (e *LexError) Code() errcode.Code { return e.Err.Code }

// Lex 把规则表达式切成词法单元序列。
//
// 返回的序列末尾一定是 TokenEOF。遇到硬性词法错误（字符串没闭合、指数写残、
// 数字后面粘了不认识的时间单位）时，返回已经切出的 token 与错误：调用方既能
// 报出错在哪一行，也能看到错之前切成了什么样。
//
// 非法字符不报错，落成一个 TokenUnknown 继续往下切 —— 让语法层去决定
// 怎么处理，词法层不替它做判断。
func Lex(src string) ([]Token, error) {
	s := &scanner{src: []rune(src), line: 1, col: 1}
	toks := make([]Token, 0, 16)
	for {
		tok, err := s.next()
		if err != nil {
			return toks, err
		}
		toks = append(toks, tok)
		if tok.Type == TokenEOF {
			return toks, nil
		}
	}
}

// FirstUnknown 返回第一个非法字符 token；没有则返回 nil。
//
// 语法层拿它报错：非法字符本身不打断切词，但规则不能拿它求值。
func FirstUnknown(toks []Token) (Token, bool) {
	for _, t := range toks {
		if t.Type == TokenUnknown {
			return t, true
		}
	}
	return Token{}, false
}

// scanner 扫描器。全程按 rune 走 —— 一个汉字占一列，列号才对得上人眼数的那一列。
type scanner struct {
	src  []rune
	pos  int
	line int
	col  int
}

// peek 看当前字符；到末尾返回 0。
func (s *scanner) peek() rune { return s.peekAt(0) }

// peekAt 看往后第 off 个字符；越界返回 0。
func (s *scanner) peekAt(off int) rune {
	if s.pos+off >= len(s.src) || s.pos+off < 0 {
		return 0
	}
	return s.src[s.pos+off]
}

// advance 取一个字符并推进位置。
func (s *scanner) advance() rune {
	if s.pos >= len(s.src) {
		return 0
	}
	r := s.src[s.pos]
	s.pos++
	if r == '\n' {
		s.line++
		s.col = 1
	} else {
		s.col++
	}
	return r
}

// tok 造一个 token，位置取切词开始处。
func (s *scanner) tok(typ TokenType, value string, startPos, startLine, startCol int) Token {
	return Token{Type: typ, Value: value, Line: startLine, Col: startCol, Offset: startPos}
}

// errorAt 造一个带行号列号的词法错误。
func (s *scanner) errorAt(line, col int, message, detail string) *LexError {
	return &LexError{
		Err: errcode.New(
			errcode.CodeRuleLexError,
			errcode.ScopeRules,
			"",
			fmt.Sprintf("第 %d 行第 %d 列：%s", line, col, message),
		),
		Line:   line,
		Col:    col,
		Detail: detail,
	}
}

// next 切下一个词法单元。
func (s *scanner) next() (Token, error) {
	s.skipSpaceAndComments()
	startPos, startLine, startCol := s.pos, s.line, s.col
	if s.pos >= len(s.src) {
		return s.tok(TokenEOF, "", startPos, startLine, startCol), nil
	}

	r := s.peek()
	switch {
	case isIdentStart(r):
		return s.scanIdent(startPos, startLine, startCol)
	case isDigit(r):
		return s.scanNumber(startPos, startLine, startCol)
	case r == '.' && isDigit(s.peekAt(1)):
		return s.scanNumber(startPos, startLine, startCol)
	case r == '"' || r == '\'':
		return s.scanString(startPos, startLine, startCol)
	}

	// 两字符算子先判，避免把 `==` 切成两个 `=`。
	switch {
	case r == '=' && s.peekAt(1) == '=':
		s.advance()
		s.advance()
		return s.tok(TokenCompare, "==", startPos, startLine, startCol), nil
	case r == '!' && s.peekAt(1) == '=':
		s.advance()
		s.advance()
		return s.tok(TokenCompare, "!=", startPos, startLine, startCol), nil
	case r == '>' && s.peekAt(1) == '=':
		s.advance()
		s.advance()
		return s.tok(TokenCompare, ">=", startPos, startLine, startCol), nil
	case r == '<' && s.peekAt(1) == '=':
		s.advance()
		s.advance()
		return s.tok(TokenCompare, "<=", startPos, startLine, startCol), nil
	case r == '&' && s.peekAt(1) == '&':
		s.advance()
		s.advance()
		return s.tok(TokenLogical, "&&", startPos, startLine, startCol), nil
	case r == '|' && s.peekAt(1) == '|':
		s.advance()
		s.advance()
		return s.tok(TokenLogical, "||", startPos, startLine, startCol), nil
	}

	switch r {
	case '=':
		s.advance()
		return s.tok(TokenAssign, "=", startPos, startLine, startCol), nil
	case '!':
		s.advance()
		return s.tok(TokenLogical, "!", startPos, startLine, startCol), nil
	case '>':
		s.advance()
		return s.tok(TokenCompare, ">", startPos, startLine, startCol), nil
	case '<':
		s.advance()
		return s.tok(TokenCompare, "<", startPos, startLine, startCol), nil
	case '+', '-', '*', '/':
		s.advance()
		return s.tok(TokenOp, string(r), startPos, startLine, startCol), nil
	case '{':
		s.advance()
		return s.tok(TokenLBrace, "{", startPos, startLine, startCol), nil
	case '}':
		s.advance()
		return s.tok(TokenRBrace, "}", startPos, startLine, startCol), nil
	case '(':
		s.advance()
		return s.tok(TokenLParen, "(", startPos, startLine, startCol), nil
	case ')':
		s.advance()
		return s.tok(TokenRParen, ")", startPos, startLine, startCol), nil
	case '[':
		s.advance()
		return s.tok(TokenLBracket, "[", startPos, startLine, startCol), nil
	case ']':
		s.advance()
		return s.tok(TokenRBracket, "]", startPos, startLine, startCol), nil
	case ',':
		s.advance()
		return s.tok(TokenComma, ",", startPos, startLine, startCol), nil
	}

	// 其余字符一律落成 UNKNOWN：切下去，不炸，也不吞位置。
	s.advance()
	return s.tok(TokenUnknown, string(r), startPos, startLine, startCol), nil
}

// skipSpaceAndComments 跳过空白与注释。
//
// 注释两种写法：`#` 到行尾、`//` 到行尾。全角空格也算空白 —— 设备科从
// 文档里复制粘贴规则时常带着全角空格。
func (s *scanner) skipSpaceAndComments() {
	for s.pos < len(s.src) {
		r := s.src[s.pos]
		switch {
		case isSpace(r):
			s.advance()
		case r == '#':
			s.skipLine()
		case r == '/' && s.peekAt(1) == '/':
			s.skipLine()
		default:
			return
		}
	}
}

// skipLine 跳过一行（含换行）。
func (s *scanner) skipLine() {
	for s.pos < len(s.src) {
		if s.advance() == '\n' {
			return
		}
	}
}

// scanIdent 切标识符，并按登记表判定它是关键字、设备维度名还是普通标识符。
func (s *scanner) scanIdent(startPos, startLine, startCol int) (Token, error) {
	var sb strings.Builder
	for s.pos < len(s.src) && isIdentPart(s.src[s.pos]) {
		sb.WriteRune(s.advance())
	}
	name := sb.String()
	typ := TokenIdent
	switch {
	case IsWindowFunc(name) || IsLogicalOp(name):
		typ = TokenKeyword
	case IsDimension(name):
		typ = TokenDimension
	}
	return s.tok(typ, name, startPos, startLine, startCol), nil
}

// scanNumber 切数字字面量，并处理紧跟在后面的时间单位。
//
// `30d` 切成一个 TokenDuration（数值 30、单位 d）；`30x` 是错的 —— 单位没
// 登记，报错而不是切成两个 token 让语法层去猜。
func (s *scanner) scanNumber(startPos, startLine, startCol int) (Token, error) {
	var sb strings.Builder
	for s.pos < len(s.src) && isDigit(s.src[s.pos]) {
		sb.WriteRune(s.advance())
	}
	// 小数部分：`.` 后面必须跟数字，否则这个点另有含义。
	if s.peek() == '.' && isDigit(s.peekAt(1)) {
		sb.WriteRune(s.advance())
		for s.pos < len(s.src) && isDigit(s.src[s.pos]) {
			sb.WriteRune(s.advance())
		}
	}
	// 指数部分：e 后面必须跟数字，否则是写残了。
	if c := s.peek(); c == 'e' || c == 'E' {
		expOK := isDigit(s.peekAt(1)) ||
			((s.peekAt(1) == '+' || s.peekAt(1) == '-') && isDigit(s.peekAt(2)))
		if !expOK {
			return Token{}, s.errorAt(startLine, startCol,
				"指数写法不完整（e 后面要跟数字）", sb.String()+"e")
		}
		sb.WriteRune(s.advance())
		if c := s.peek(); c == '+' || c == '-' {
			sb.WriteRune(s.advance())
		}
		for s.pos < len(s.src) && isDigit(s.src[s.pos]) {
			sb.WriteRune(s.advance())
		}
	}
	text := sb.String()

	// 数字后面紧跟标识符：只可能是时间单位。
	if s.pos < len(s.src) && isIdentStart(s.src[s.pos]) {
		unitLine, unitCol := s.line, s.col
		var unitSB strings.Builder
		for s.pos < len(s.src) && isIdentPart(s.src[s.pos]) {
			unitSB.WriteRune(s.advance())
		}
		unit := unitSB.String()
		if !IsTimeUnit(unit) {
			// 位置指在出错的单位字符上，不指在数字上 ——
			// 用户要改的是那个「x」，不是前面那个「30」。
			return Token{}, s.errorAt(unitLine, unitCol,
				fmt.Sprintf("数字 %s 后面紧跟 %q：时间单位只认 %s", text, unit, timeUnitList()),
				text+unit)
		}
		val, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return Token{}, s.errorAt(startLine, startCol, "数字解析不了", text)
		}
		tok := s.tok(TokenDuration, text+unit, startPos, startLine, startCol)
		tok.Number = val
		tok.Unit = unit
		return tok, nil
	}

	val, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return Token{}, s.errorAt(startLine, startCol, "数字解析不了", text)
	}
	tok := s.tok(TokenNumber, text, startPos, startLine, startCol)
	tok.Number = val
	return tok, nil
}

// scanString 切字符串字面量（单引号或双引号）。
//
// 字符串不能跨行；没闭合就报错，位置指回开引号那一处 —— 让改规则的人知道
// 是从哪一行开始漏的。
func (s *scanner) scanString(startPos, startLine, startCol int) (Token, error) {
	quote := s.advance()
	var sb strings.Builder
	for {
		if s.pos >= len(s.src) {
			return Token{}, s.errorAt(startLine, startCol, "字符串没有闭合", string(quote))
		}
		r := s.advance()
		switch {
		case r == quote:
			return s.tok(TokenString, sb.String(), startPos, startLine, startCol), nil
		case r == '\n':
			return Token{}, s.errorAt(startLine, startCol, "字符串不能跨行", string(quote))
		case r == '\\':
			esc, err := s.scanEscape(startLine, startCol)
			if err != nil {
				return Token{}, err
			}
			sb.WriteRune(esc)
		default:
			sb.WriteRune(r)
		}
	}
}

// scanEscape 切一个转义序列。
func (s *scanner) scanEscape(startLine, startCol int) (rune, error) {
	if s.pos >= len(s.src) {
		return 0, s.errorAt(startLine, startCol, "转义符后面没有内容", "\\")
	}
	r := s.advance()
	switch r {
	case 'n':
		return '\n', nil
	case 't':
		return '\t', nil
	case 'r':
		return '\r', nil
	case '0':
		return 0, nil
	case '\\':
		return '\\', nil
	case '"':
		return '"', nil
	case '\'':
		return '\'', nil
	case 'u':
		var hex strings.Builder
		for i := 0; i < 4; i++ {
			if s.pos >= len(s.src) || !isHexDigit(s.src[s.pos]) {
				return 0, s.errorAt(startLine, startCol, "\\u 转义要跟 4 位十六进制数字", "\\u"+hex.String())
			}
			hex.WriteRune(s.advance())
		}
		v, err := strconv.ParseUint(hex.String(), 16, 32)
		if err != nil {
			return 0, s.errorAt(startLine, startCol, "\\u 转义解析不了", "\\u"+hex.String())
		}
		return rune(v), nil
	}
	return 0, s.errorAt(startLine, startCol,
		fmt.Sprintf("未登记的转义 \\%c", r), "\\"+string(r))
}

// isDigit 判断是不是十进制数字。
func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// isHexDigit 判断是不是十六进制数字。
func isHexDigit(r rune) bool {
	return isDigit(r) || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

// isIdentStart 判断能不能当标识符开头（字母或下划线；汉字算字母）。
func isIdentStart(r rune) bool {
	return r == '_' || unicode.IsLetter(r)
}

// isIdentPart 判断能不能当标识符的一部分。
func isIdentPart(r rune) bool {
	return isIdentStart(r) || isDigit(r)
}

// isSpace 判断是不是空白（含全角空格）。
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '　'
}
