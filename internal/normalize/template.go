// 模板改写：把厂商的点分源字段名拆成多个设备维度。
//
// 语义沿用参考实现（Apache-2.0）里的 graphite 模板匹配：模板按 '*' 切成
// 交替的字面量段与通配段；通配捕获一段**不含点**的文本；'$0' 代表整个源字段名，
// '$1' 起是第 n 段捕获。替换模板里 '$1' / '${1}' 引用捕获组，引用不到的组
// 按字面量原样留下。
//
// 差别只有一处：匹配对象从指标路径换成设备侧的**源字段名**（厂商把指标写成
// `medimg.ct.usage_count` 这样的点分路径），替换产物从标签集换成**设备维度集**
// （厂商、类别、指标口径）。
package normalize

import (
	"sort"
	"strconv"
	"strings"
)

// MatchTemplate 源字段名的匹配模板。
type MatchTemplate struct {
	orig  string
	parts []string
}

// NewMatchTemplate 解析匹配模板。
//
// 模板按 '*' 切成若干片段，字面量段与通配段交替出现：`a.*.c` 切成
// `a.` / `*` / `.c` 三段。空片段不计（`*a*` 与 `*a` 等价）。
func NewMatchTemplate(s string) *MatchTemplate {
	parts := make([]string, 0, 4)
	rest := s
	for {
		n := strings.IndexByte(rest, '*')
		if n < 0 {
			if rest != "" {
				parts = append(parts, rest)
			}
			break
		}
		if n > 0 {
			parts = append(parts, rest[:n])
		}
		parts = append(parts, "*")
		rest = rest[n+1:]
	}
	return &MatchTemplate{orig: s, parts: parts}
}

// String 还原模板原文。
func (t *MatchTemplate) String() string { return t.orig }

// Match 把源字段名 s 与模板比对。
//
// 命中时把捕获组追加到 dst 并返回 true：dst[0] 是整个源字段名，dst[1] 起
// 是通配段依次捕获的文本。未命中返回 false —— 此时 dst 内容不作保证，
// 调用方应整段丢弃。
func (t *MatchTemplate) Match(dst []string, s string) ([]string, bool) {
	dst = append(dst, s)
	parts := t.parts
	// 末段是字面量时先做后缀快筛：源字段名大多以固定后缀结尾，
	// 这一筛能省掉整串扫描。
	if len(parts) > 0 {
		if last := parts[len(parts)-1]; last != "*" && !strings.HasSuffix(s, last) {
			return dst, false
		}
	}
	i := 0
	for i < len(parts) {
		p := parts[i]
		if p != "*" {
			if !strings.HasPrefix(s, p) {
				return dst, false
			}
			s = s[len(p):]
			i++
			continue
		}
		if i+1 >= len(parts) {
			// 末段通配：捕获到结尾，但一段里不允许带点 ——
			// 通配抓的是「一段」，不是「一整串」。
			if strings.ContainsRune(s, '.') {
				return dst, false
			}
			return append(dst, s), true
		}
		// 通配段之后紧跟字面量段：按字面量段第一次出现的位置切分。
		next := parts[i+1]
		i += 2
		n := strings.Index(s, next)
		if n < 0 {
			return dst, false
		}
		captured := s[:n]
		if strings.ContainsRune(captured, '.') {
			return dst, false
		}
		dst = append(dst, captured)
		s = s[n+len(next):]
	}
	return dst, s == ""
}

// replacePart 替换模板的一段：字面量或捕获组引用。
type replacePart struct {
	text  string
	index int // >= 0 是捕获组序号；-1 是字面量
}

// ReplaceTemplate 取值模板：把捕获组替换进维度取值。
type ReplaceTemplate struct {
	orig  string
	parts []replacePart
}

// NewReplaceTemplate 解析替换模板。
//
// 支持两种引用写法：`$1` 与 `${1}`。引用序号不是数字（`${foo}`）、括号没闭合
// （`${123`）或没有数字（单个 `$`）时，该段按字面量原样保留 —— 宁可原样留着
// 让设备科看见，也不替它猜一个值。
func NewReplaceTemplate(s string) *ReplaceTemplate {
	parts := make([]replacePart, 0, 4)
	rest := s
	for {
		n := strings.IndexByte(rest, '$')
		if n < 0 {
			parts = appendLiteralPart(parts, rest)
			break
		}
		if n > 0 {
			parts = appendLiteralPart(parts, rest[:n])
		}
		rest = rest[n+1:]
		if strings.HasPrefix(rest, "{") {
			// ${序号} 写法
			end := strings.IndexByte(rest, '}')
			if end < 0 {
				parts = appendLiteralPart(parts, "$"+rest)
				break
			}
			idxText := rest[1:end]
			rest = rest[end+1:]
			idx, err := strconv.Atoi(idxText)
			if err != nil {
				parts = appendLiteralPart(parts, "${"+idxText+"}")
				continue
			}
			// 连原文一起记下：序号取不到时按字面量原样留下。
			parts = append(parts, replacePart{text: "${" + idxText + "}", index: idx})
			continue
		}
		// $序号 写法：吃掉开头连续的数字
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		idxText := rest[:digits]
		rest = rest[digits:]
		idx, err := strconv.Atoi(idxText)
		if err != nil {
			parts = appendLiteralPart(parts, "$"+idxText)
			continue
		}
		// 连原文一起记下：序号取不到时按字面量原样留下。
		parts = append(parts, replacePart{text: "$" + idxText, index: idx})
	}
	return &ReplaceTemplate{orig: s, parts: parts}
}

// appendLiteralPart 追加一段字面量；空串不计。
func appendLiteralPart(dst []replacePart, s string) []replacePart {
	if s == "" {
		return dst
	}
	return append(dst, replacePart{text: s, index: -1})
}

// String 还原模板原文。
func (t *ReplaceTemplate) String() string { return t.orig }

// Expand 用捕获组展开模板，结果追加到 dst。
//
// 捕获组序号越界时该段按字面量原样保留（此时字面量为空，等于留空）——
// 取不到的维度值宁可空着，也不用别的段凑数。
func (t *ReplaceTemplate) Expand(dst []byte, matches []string) []byte {
	for _, p := range t.parts {
		if p.index >= 0 && p.index < len(matches) {
			dst = append(dst, matches[p.index]...)
			continue
		}
		dst = append(dst, p.text...)
	}
	return dst
}

// Dimension 一条设备维度取值。
type Dimension struct {
	Name  string // 维度名，如 vendor / category / metric
	Value string // 维度取值
}

// 设备维度名。DimMetric 是指标口径维，其余维度由规则声明。
const (
	// DimMetric 指标口径维：模板捕获到的指标段，经别名表归一后落在这里。
	DimMetric = "metric"
	// DimVendor 厂商维：从点分源字段名拆出来的厂商段。
	DimVendor = "vendor"
	// DimCategory 设备类别维：从点分源字段名拆出来的类别段。
	DimCategory = "category"
)

// DimensionRule 一个维度名与它的取值模板。
type DimensionRule struct {
	Dim string
	Tpl *ReplaceTemplate
}

// RewriteRule 一条模板改写规则：源字段名按模板匹配，命中后按维度规则取值。
type RewriteRule struct {
	Match *MatchTemplate
	Dims  []DimensionRule
}

// NewRewriteRule 由匹配模板与维度模板构造规则。
//
// dimTpls 的键是维度名、值是取值模板。维度顺序按名字排序后固定下来 ——
// 同一份规则每次拆出的维度顺序必须一致，导出与对照才有意义。
func NewRewriteRule(matchTpl string, dimTpls map[string]string) RewriteRule {
	rule := RewriteRule{Match: NewMatchTemplate(matchTpl)}
	names := make([]string, 0, len(dimTpls))
	for name := range dimTpls {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rule.Dims = append(rule.Dims, DimensionRule{Dim: name, Tpl: NewReplaceTemplate(dimTpls[name])})
	}
	return rule
}

// Rewrite 把源字段名拆成设备维度；模板不匹配时返回 ok=false。
func (r *RewriteRule) Rewrite(src string) ([]Dimension, bool) {
	captures, ok := r.Match.Match(nil, src)
	if !ok {
		return nil, false
	}
	dims := make([]Dimension, 0, len(r.Dims))
	for _, d := range r.Dims {
		dims = append(dims, Dimension{Name: d.Dim, Value: string(d.Tpl.Expand(nil, captures))})
	}
	return dims, true
}

// DimensionValue 取某个维度的取值；没有这个维度时返回空串。
func DimensionValue(dims []Dimension, name string) string {
	for _, d := range dims {
		if d.Name == name {
			return d.Value
		}
	}
	return ""
}
