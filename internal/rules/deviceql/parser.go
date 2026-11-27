package deviceql

import (
	"fmt"
	"strings"

	"device-utilization-review/internal/errcode"
)

// ParseError 语法错误：带行号、列号与出错原文。
//
// 与词法错误同一个形状（LexError），区别只在错误码：词法层是
// RULE_LEX_ERROR，语法层是 RULE_SYNTAX_ERROR。两者的阶段域都是 rules、
// 都不可重试 —— 规则写错了，重投同一份规则还是同样的错，得人去改 YAML。
type ParseError struct {
	// Err 统一错误码表里的结构化错误（错误码 RULE_SYNTAX_ERROR，阶段 rules）。
	Err *errcode.Error
	// Line 行号（1 起）。
	Line int
	// Col 列号（1 起，按字符计）。
	Col int
	// Detail 出错处的原文片段。
	Detail string
}

// Error 渲染成「错误码 [阶段] 第 X 行第 Y 列：说明」。
func (e *ParseError) Error() string { return e.Err.Error() }

// Unwrap 保留底层错误，errors.As 能取到 *errcode.Error。
func (e *ParseError) Unwrap() error { return e.Err }

// Code 返回错误码。
func (e *ParseError) Code() errcode.Code { return e.Err.Code }

// MaxParseDepth 括号嵌套层数上限。
//
// 规则是人写的配置，不该出现几十层括号。设上限不是为了防攻击（规则来自
// 院内配置，不是公网输入），是为了**早失败**：括号漏写一个，报「嵌套超过
// 上限」比报「括号没闭合」难懂得多。超限报错时给出实际层数，指得准。
const MaxParseDepth = 32

// Parse 解析一条规则表达式，返回语法树。
//
// 先切词再解析：词法错误（字符串没闭合、时间单位不登记）原样带回来，
// 调用方能区分「切词就没切开」与「切开但拼错了」。
//
// 解析失败时返回 *ParseError（带行号、列号与错误码），任何输入都不 panic。
func Parse(src string) (Expr, error) {
	toks, err := Lex(src)
	if err != nil {
		return nil, err
	}
	return ParseTokens(toks)
}

// ParseTokens 从词法单元序列解析出语法树。
//
// 与 Parse 分开是因为词法层与语法层要能各自单测：词法层测切分，语法层
// 直接喂手工构造的 token 序列，不必每次都从字符串走一遍。
func ParseTokens(toks []Token) (Expr, error) {
	p := &parser{toks: toks, maxDepth: MaxParseDepth}
	if len(toks) == 0 {
		return nil, p.errorAt(Token{Line: 1, Col: 1, Type: TokenEOF}, "表达式不能为空")
	}
	// 非法字符由词法层放过、由语法层报错：规则里出现 `@` 这类字符时，
	// 指到它所在的位置比指到「解析失败」有用。
	if tok, ok := FirstUnknown(toks); ok {
		return nil, p.errorAt(tok, "非法字符 %q，规则表达式里不能出现", tok.Value)
	}
	if p.cur().Type == TokenEOF {
		return nil, p.errorAt(p.cur(), "表达式不能为空")
	}
	expr, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	// 顶层必须是判定式：规则要能算出 true / false。
	if class := classify(expr); class != classBoolean {
		if class == classUnknown {
			return nil, p.errorAt(p.tokAt(expr.Pos()), "顶层表达式必须是判定式（比较式），这里只是一段取值，算不出 true / false")
		}
		return nil, p.errorAt(p.tokAt(expr.Pos()), "顶层表达式必须是判定式（比较式），%s 算不出 true / false", class)
	}
	// 表达式必须正好用完，不能有多余的尾巴。
	if p.cur().Type != TokenEOF {
		return nil, p.errorAt(p.cur(), "表达式到 %s 就结束了，后面的 %q 请删掉", p.cur().String(), p.cur().Value)
	}
	return expr, nil
}

// parser 递归下降语法分析器。
type parser struct {
	toks     []Token
	pos      int
	depth    int
	maxDepth int
}

// cur 取当前 token（越界返回 EOF）。
func (p *parser) cur() Token { return p.peekAt(0) }

// peekAt 往后看第 off 个 token（越界返回 EOF）。
func (p *parser) peekAt(off int) Token {
	if p.pos+off >= len(p.toks) {
		return Token{Type: TokenEOF, Line: 1, Col: 1}
	}
	return p.toks[p.pos+off]
}

// advance 前进一步。
func (p *parser) advance() {
	if p.pos < len(p.toks) {
		p.pos++
	}
}

// tokAt 按位置找 token（用于把 AST 节点位置换回原始 token 的原文）。
func (p *parser) tokAt(pos Position) Token {
	for _, t := range p.toks {
		if t.Line == pos.Line && t.Col == pos.Col {
			return t
		}
	}
	return Token{Type: TokenEOF, Line: pos.Line, Col: pos.Col}
}

// errorAt 造一个带行号列号的语法错误。
func (p *parser) errorAt(tok Token, format string, args ...any) *ParseError {
	msg := fmt.Sprintf(format, args...)
	detail := tok.Value
	if detail == "" {
		// 错在表达式结尾时没有原文片段，写明是结尾，别留空。
		detail = "表达式结尾"
	}
	return &ParseError{
		Err: errcode.New(
			errcode.CodeRuleSyntaxError,
			errcode.ScopeRules,
			"",
			fmt.Sprintf("第 %d 行第 %d 列：%s", tok.Line, tok.Col, msg),
		),
		Line:   tok.Line,
		Col:    tok.Col,
		Detail: detail,
	}
}

// parseExpression 顶层：逻辑或。
func (p *parser) parseExpression() (Expr, error) { return p.parseOr() }

// parseOr 逻辑或（最低优先级）。
func (p *parser) parseOr() (Expr, error) {
	lhs, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.cur()
		if !isLogicalOp(tok, "||", "or") {
			return lhs, nil
		}
		p.advance()
		rhs, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		if err := p.checkBooleanOperand(tok, lhs); err != nil {
			return nil, err
		}
		if err := p.checkBooleanOperand(tok, rhs); err != nil {
			return nil, err
		}
		lhs = &LogicalExpr{Op: "||", LHS: lhs, RHS: rhs, P: position(tok)}
	}
}

// parseAnd 逻辑与（比逻辑或紧）。
func (p *parser) parseAnd() (Expr, error) {
	lhs, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.cur()
		if !isLogicalOp(tok, "&&", "and") {
			return lhs, nil
		}
		p.advance()
		rhs, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		if err := p.checkBooleanOperand(tok, lhs); err != nil {
			return nil, err
		}
		if err := p.checkBooleanOperand(tok, rhs); err != nil {
			return nil, err
		}
		lhs = &LogicalExpr{Op: "&&", LHS: lhs, RHS: rhs, P: position(tok)}
	}
}

// parseNot 取反（比逻辑与紧、比比较松）。
func (p *parser) parseNot() (Expr, error) {
	tok := p.cur()
	if !isLogicalOp(tok, "!", "not") {
		return p.parseCompare()
	}
	p.advance()
	operand, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	if class := classify(operand); class != classBoolean {
		return nil, p.errorAt(tok, "取反只能作用在判定式上，%s 算不出 true / false", class)
	}
	return &LogicalExpr{Op: "!", LHS: operand, P: position(tok)}, nil
}

// parseCompare 比较式（比逻辑紧）。比较不可连用。
func (p *parser) parseCompare() (Expr, error) {
	lhs, err := p.parseArith()
	if err != nil {
		return nil, err
	}
	tok := p.cur()
	if tok.Type != TokenCompare {
		return lhs, nil
	}
	p.advance()
	rhs, err := p.parseArith()
	if err != nil {
		return nil, err
	}
	if p.cur().Type == TokenCompare {
		return nil, p.errorAt(p.cur(), "比较算子不能连着写（%s 一次只比两个数）", p.cur().Value)
	}
	if err := p.checkOperands(tok, lhs, rhs, "比较"); err != nil {
		return nil, err
	}
	return &CompareExpr{Op: tok.Value, LHS: lhs, RHS: rhs, P: position(tok)}, nil
}

// parseArith 加减（比比较紧）。
func (p *parser) parseArith() (Expr, error) {
	lhs, err := p.parseMul()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.cur()
		if tok.Type != TokenOp || (tok.Value != "+" && tok.Value != "-") {
			return lhs, nil
		}
		p.advance()
		rhs, err := p.parseMul()
		if err != nil {
			return nil, err
		}
		if err := p.checkArithOperands(tok, lhs, rhs); err != nil {
			return nil, err
		}
		lhs = &BinaryExpr{Op: tok.Value, LHS: lhs, RHS: rhs, P: position(tok)}
	}
}

// parseMul 乘除（比加减紧）。
func (p *parser) parseMul() (Expr, error) {
	lhs, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.cur()
		if tok.Type != TokenOp || (tok.Value != "*" && tok.Value != "/") {
			return lhs, nil
		}
		p.advance()
		rhs, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		if err := p.checkArithOperands(tok, lhs, rhs); err != nil {
			return nil, err
		}
		lhs = &BinaryExpr{Op: tok.Value, LHS: lhs, RHS: rhs, P: position(tok)}
	}
}

// parsePrimary 最小单元：数字、时长、函数调用、选择器、括号表达式。
func (p *parser) parsePrimary() (Expr, error) {
	tok := p.cur()
	switch tok.Type {
	case TokenNumber:
		p.advance()
		return &NumberLiteral{Value: tok.Number, P: position(tok)}, nil

	case TokenDuration:
		p.advance()
		dur, err := p.buildDuration(tok)
		if err != nil {
			return nil, err
		}
		return dur, nil

	case TokenKeyword:
		if IsWindowFunc(tok.Value) {
			return p.parseFuncCall(tok)
		}
		return nil, p.errorAt(tok, "%q 是逻辑算子字面量，这里放不下", tok.Value)

	case TokenIdent, TokenDimension:
		sel, err := p.parseSelector(tok)
		if err != nil {
			return nil, err
		}
		if p.cur().Type == TokenLParen {
			return nil, p.errorAt(p.cur(), "%q 不是登记在册的窗口 / 基线函数（可用：%s）",
				sel.Metric, strings.Join(WindowFuncs(), " / "))
		}
		return sel, nil

	case TokenLParen:
		p.advance()
		p.depth++
		if p.depth > p.maxDepth {
			return nil, p.errorAt(tok, "括号嵌套超过上限 %d 层（现在第 %d 层）", p.maxDepth, p.depth)
		}
		inner, err := p.parseExpression()
		p.depth--
		if err != nil {
			return nil, err
		}
		if p.cur().Type != TokenRParen {
			return nil, p.errorAt(p.cur(), "括号没闭合，缺一个 )")
		}
		p.advance()
		return inner, nil

	case TokenEOF:
		return nil, p.errorAt(tok, "表达式写到这里就没了，缺一段")

	default:
		return nil, p.errorAt(tok, "这里放不下 %s", tok.String())
	}
}

// parseFuncCall 解析窗口 / 基线函数调用。
func (p *parser) parseFuncCall(nameTok Token) (Expr, error) {
	p.advance() // 消费函数名
	if p.cur().Type != TokenLParen {
		return nil, p.errorAt(p.cur(), "函数 %q 后面缺一对括号", nameTok.Value)
	}
	p.advance()

	argTok := p.cur()
	if argTok.Type != TokenIdent && argTok.Type != TokenDimension {
		return nil, p.errorAt(argTok, "函数 %q 缺参数：这里应该是指标名", nameTok.Value)
	}
	sel, err := p.parseSelector(argTok)
	if err != nil {
		return nil, err
	}

	var rng *DurationLiteral
	if p.cur().Type == TokenLBracket {
		p.advance()
		durTok := p.cur()
		if durTok.Type != TokenDuration {
			return nil, p.errorAt(durTok, "窗口长度要写成时长（如 30d），这里不是时长")
		}
		p.advance()
		dur, err := p.buildDuration(durTok)
		if err != nil {
			return nil, err
		}
		if dur.Value <= 0 {
			return nil, p.errorAt(durTok, "窗口长度必须大于 0")
		}
		rng = dur
		if p.cur().Type != TokenRBracket {
			return nil, p.errorAt(p.cur(), "窗口长度没闭合，缺一个 ]")
		}
		p.advance()
	}
	if rng == nil {
		return nil, p.errorAt(nameTok, "函数 %q 缺窗口长度（如 %s(usage_count[30d])）", nameTok.Value, nameTok.Value)
	}
	// 二元窗口函数（days_below）还要一个阈值线表达式。
	var threshold Expr
	if IsBinaryWindowFunc(nameTok.Value) {
		if p.cur().Type != TokenComma {
			return nil, p.errorAt(p.cur(),
				"函数 %q 缺第二个参数（阈值线），写法如 %s(usage_count[30d], baseline_self(usage_count[90d]) * 0.3)",
				nameTok.Value, nameTok.Value)
		}
		p.advance()
		line, err := p.parseArith()
		if err != nil {
			return nil, err
		}
		if class := classify(line); class == classUnknown {
			return nil, p.errorAt(p.tokAt(line.Pos()), "阈值线放不下：%s", describeOperand(line))
		}
		threshold = line
	} else if p.cur().Type == TokenComma {
		return nil, p.errorAt(p.cur(), "函数 %q 只接一个参数，后面这个逗号请删掉", nameTok.Value)
	}
	if p.cur().Type != TokenRParen {
		return nil, p.errorAt(p.cur(), "函数 %q 的括号没闭合，缺一个 )", nameTok.Value)
	}
	p.advance()

	if IsBaselineFunc(nameTok.Value) {
		return &BaselineFunc{Func: nameTok.Value, Selector: sel, Range: rng, P: position(nameTok)}, nil
	}
	return &WindowFunc{Func: nameTok.Value, Selector: sel, Range: rng, Threshold: threshold, P: position(nameTok)}, nil
}

// parseSelector 解析指标选择器（指标名 + 可选维度匹配）。
func (p *parser) parseSelector(metricTok Token) (*SelectorExpr, error) {
	sel := &SelectorExpr{Metric: metricTok.Value, P: position(metricTok)}
	p.advance() // 消费指标名
	if p.cur().Type != TokenLBrace {
		return sel, nil
	}
	p.advance()
	for {
		keyTok := p.cur()
		if keyTok.Type != TokenDimension {
			return nil, p.errorAt(keyTok, "{ } 里的 %q 不是登记在册的设备维度名（可用：%s）",
				keyTok.Value, strings.Join(DimensionNames(), " / "))
		}
		p.advance()
		if p.cur().Type != TokenAssign {
			return nil, p.errorAt(p.cur(), "维度 %q 后面要写 = 取值（单个等号）", keyTok.Value)
		}
		p.advance()
		valTok := p.cur()
		if valTok.Type != TokenString {
			return nil, p.errorAt(valTok, "维度 %q 的取值要写成字符串（如 \"%s\"）", keyTok.Value, keyTok.Value)
		}
		p.advance()
		sel.Matchers = append(sel.Matchers, Matcher{Key: keyTok.Value, Value: valTok.Value})
		if p.cur().Type == TokenComma {
			p.advance()
			continue
		}
		break
	}
	if p.cur().Type != TokenRBrace {
		return nil, p.errorAt(p.cur(), "{ } 没闭合，缺一个 }")
	}
	p.advance()
	return sel, nil
}

// buildDuration 校验时长字面量（单位在册、数值合法）。
func (p *parser) buildDuration(tok Token) (*DurationLiteral, error) {
	if !IsTimeUnit(tok.Unit) {
		return nil, p.errorAt(tok, "时间单位 %q 不在册（可用：%s）", tok.Unit, timeUnitList())
	}
	return &DurationLiteral{Value: tok.Number, Unit: tok.Unit, P: position(tok)}, nil
}

// checkOperands 检查比较式两边的类型。
//
// 规则：至少一边是指标序列；两边都是常量没有意义（阈值比较要跟基线比）；
// 选择器与时长不能直接参与比较。
func (p *parser) checkOperands(opTok Token, lhs, rhs Expr, what string) error {
	lhsClass := classify(lhs)
	rhsClass := classify(rhs)
	if lhsClass == classUnknown {
		return p.errorAt(p.tokAt(lhs.Pos()), "%s左边放不下：%s", what, describeOperand(lhs))
	}
	if rhsClass == classUnknown {
		return p.errorAt(p.tokAt(rhs.Pos()), "%s右边放不下：%s", what, describeOperand(rhs))
	}
	if lhsClass == classScalar && rhsClass == classScalar {
		return p.errorAt(opTok, "两个常量%s没有意义，阈值要和基线比", what)
	}
	return nil
}

// checkBooleanOperand 检查逻辑算子的操作数是判定式。
func (p *parser) checkBooleanOperand(tok Token, e Expr) error {
	if class := classify(e); class != classBoolean {
		return p.errorAt(p.tokAt(e.Pos()), "逻辑算子只能作用在判定式上，这里是%s", class)
	}
	return nil
}

// checkArithOperands 检查算术两边的类型。
//
// 序列与常量可以算（常量给序列定标，「基线 × 阈值系数」就是这么写的）；
// 序列与序列不能算 —— 两个指标单位不同（次 vs 分钟），加起来没有含义；
// 选择器与时长不能参与算术。
func (p *parser) checkArithOperands(opTok Token, lhs, rhs Expr) error {
	lhsClass := classify(lhs)
	rhsClass := classify(rhs)
	for _, side := range []struct {
		class exprClass
		expr  Expr
	}{{lhsClass, lhs}, {rhsClass, rhs}} {
		if side.class == classUnknown {
			return p.errorAt(p.tokAt(side.expr.Pos()), "%s不能参与算术运算（%s）", describeOperand(side.expr), opTok.Value)
		}
	}
	if lhsClass == classSeries && rhsClass == classSeries {
		return p.errorAt(opTok, "指标序列之间不能做算术运算（%s）：两个指标单位不同，含义不明", opTok.Value)
	}
	return nil
}

// describeOperand 说明一个操作数哪里不对。
func describeOperand(e Expr) string {
	switch n := e.(type) {
	case *SelectorExpr:
		return "指标名要先套窗口函数或基线函数才能参与比较"
	case *DurationLiteral:
		return "时长只能写在方括号里当窗口长度"
	case *WindowFunc:
		return n.Func + "(...) 是指标序列"
	case *BaselineFunc:
		return n.Func + "(...) 是基线序列"
	default:
		return "这个表达式不能参与运算"
	}
}

// isLogicalOp 判断 token 是不是指定的逻辑算子（符号写法与字面量写法等价）。
func isLogicalOp(tok Token, symbol, word string) bool {
	if tok.Type == TokenLogical && tok.Value == symbol {
		return true
	}
	return tok.Type == TokenKeyword && tok.Value == word
}

// position 取 token 的位置。
func position(tok Token) Position { return Position{Line: tok.Line, Col: tok.Col} }
