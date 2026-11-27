package ruleset

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// 这一层是 YAML 节点的读取助手：把 yaml.Node 变成「带字段路径的结构化错误」。
//
// 为什么不直接 `yaml.Unmarshal` 到 struct 再靠 struct tag 报错：
//
//  1. struct tag 的报错只有「cannot unmarshal !!str into float64」这种没有
//     字段路径的话 —— 设备科看到这句话不知道是哪个字段写错了。
//  2. 「未知字段」用 KnownFields 能查出来，但它和「类型错」挤在同一个
//     yaml.TypeError 里，要靠字符串嗅探才能分开。规则集是配置，宁可
//     自己走一遍节点，把每类错误分开给码。
//  3. 必填 vs 选填要自己定：YAML 里 `for:` 后面什么都不写是「有这个键、
//     值是空」，不是「没这个键」。这两种在规则 YAML 里含义不同 ——
//     阈值留空就是口径没定，不能当成「阈值 = 0」。
//
// 所以：逐节点读，逐字段报错，每类错误一个码。

// entry 一个键值对。
type entry struct {
	// key 键名。
	key string
	// value 值节点。
	value *yaml.Node
	// line 键所在的行号（1 起）。
	line int
}

// fields 是一个映射节点的字段视图。
type fields struct {
	// path 字段路径前缀，如 rules[0]。
	path string
	// entries 按 YAML 原顺序排列的键值对。
	entries []entry
	// byKey 键名索引。
	byKey map[string]entry
	// allowed 本层认识的键名。
	allowed map[string]bool
	// source 文件名（错误提示用）。
	source string
}

// newFields 把映射节点拆成字段视图。
//
// allowed 是本层认识的键名清单：不在清单里的键一律判「不认识的字段」。
func newFields(n *yaml.Node, path, source string, allowed []string) (*fields, error) {
	if n.Kind != yaml.MappingNode {
		return nil, newError(CodeFieldTypeInvalid, source, path, n.Line,
			fmt.Sprintf("这里应该是一张「键: 值」的表，实际是 %s", kindName(n.Kind)), nil)
	}
	f := &fields{
		path:    path,
		byKey:   make(map[string]entry, len(n.Content)/2),
		allowed: make(map[string]bool, len(allowed)),
		source:  source,
	}
	for _, a := range allowed {
		f.allowed[a] = true
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			return nil, newError(CodeFieldTypeInvalid, source, path, k.Line,
				"这里的键必须是普通文本", nil)
		}
		e := entry{key: k.Value, value: v, line: k.Line}
		f.entries = append(f.entries, e)
		// 同一个键写两遍：后写的覆盖先写的，但这里直接判错 ——
		// YAML 允许重复键，但规则集里重复键几乎都是「想改没改对」。
		if _, dup := f.byKey[e.key]; dup {
			return nil, newError(CodeFieldUnknown, source, joinPath(path, e.key), e.line,
				"同一个键写了两遍，后写的会盖掉先写的；请合成一条", nil)
		}
		f.byKey[e.key] = e
	}
	return f, nil
}

// require 取必填字段；缺字段（含「键在但值为空」）报 CodeFieldMissing。
func (f *fields) require(key string) (entry, error) {
	e, ok := f.byKey[key]
	if !ok {
		return entry{}, newError(CodeFieldMissing, f.source, joinPath(f.path, key), 0,
			"少了这个必填字段", nil)
	}
	if isNull(e.value) {
		return entry{}, newError(CodeFieldMissing, f.source, joinPath(f.path, key), e.line,
			"这个必填字段没有值；规则集里没有默认值这一说，缺就是缺", nil)
	}
	return e, nil
}

// optional 取选填字段；没有就是没有。
func (f *fields) optional(key string) (entry, bool) {
	e, ok := f.byKey[key]
	if !ok {
		return entry{}, false
	}
	return e, true
}

// checkUnknown 检查有没有本程序不认识的字段。
//
// 拼错的字段等于没写：「threshhold: 0.3」不会报错，只会让阈值走默认值 ——
// 规则「看着配了，其实没生效」是最难查的一类问题，所以这里宁可报错。
//
// 这一步排在必填校验**之前**：文件里同时有「拼错的字段」与「少写的字段」
// 时，先说拼错的那个 —— 改完拼错的那个，少写的那个往往也补上了。
func (f *fields) checkUnknown() error {
	for _, e := range f.entries {
		if f.allowed[e.key] {
			continue
		}
		return newError(CodeFieldUnknown, f.source, joinPath(f.path, e.key), e.line,
			fmt.Sprintf("不认识的字段；这一层只认：%s", strings.Join(f.allowedNames(), " / ")), nil)
	}
	return nil
}

// allowedNames 本层认识的键名（按字母序）。
func (f *fields) allowedNames() []string {
	out := make([]string, 0, len(f.allowed))
	for k := range f.allowed {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// joinPath 拼字段路径。
func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

// kindName 给出节点种类的中文说明，用于类型错误提示。
func kindName(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "一份文档"
	case yaml.MappingNode:
		return "一张表"
	case yaml.SequenceNode:
		return "一个列表"
	case yaml.ScalarNode:
		return "一个值"
	case yaml.AliasNode:
		return "一个别名"
	default:
		return "无法识别的东西"
	}
}

// isNull 判断节点是不是空值（键在、值没给）。
func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && (n.Tag == "!!null" || n.Value == "" && n.Tag == "")
}

// rawText 取一个文本字段，允许取到空串。
//
// 与 scalarText 的区别只在空串：空串交给调用方按字段自己的口径判
// （版本号空 → 版本号不合法；持续时长空 → 持续时长不合法），
// 而不是一律报「缺字段」。
func (f *fields) rawText(e entry, key string) (string, error) {
	path := joinPath(f.path, key)
	if e.value.Kind != yaml.ScalarNode {
		return "", newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一段文本，实际是 %s", kindName(e.value.Kind)), nil)
	}
	if e.value.Tag != "!!str" {
		return "", newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一段文本，实际写的是 %s（%s）", typeLabel(e.value.Tag), e.value.Value), nil)
	}
	return strings.TrimSpace(e.value.Value), nil
}

// scalarNumber 取一个数字字段。
func (f *fields) scalarNumber(e entry, key string) (float64, error) {
	path := joinPath(f.path, key)
	if e.value.Kind != yaml.ScalarNode {
		return 0, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一个数字，实际是 %s", kindName(e.value.Kind)), nil)
	}
	switch e.value.Tag {
	case "!!int", "!!float":
		var num float64
		if _, err := fmt.Sscanf(e.value.Value, "%g", &num); err != nil {
			return 0, newError(CodeFieldTypeInvalid, f.source, path, e.line,
				fmt.Sprintf("这里写的是 %q，读不出数字", e.value.Value), err)
		}
		return num, nil
	case "!!str":
		return 0, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写数字（不加引号），却写成了文本 %q", e.value.Value), nil)
	default:
		return 0, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一个数字，实际写的是 %s", typeLabel(e.value.Tag)), nil)
	}
}

// scalarBool 取一个真假值字段。
//
// 只认 YAML 原生的 true / false：写 "true"（带引号）当成字符串处理 ——
// 配置文件里引号包起来的 true 与裸 true 意思一样，是配置写坏而不是
// 两种表达方式。
func (f *fields) scalarBool(e entry, key string) (bool, error) {
	path := joinPath(f.path, key)
	if e.value.Kind != yaml.ScalarNode {
		return false, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写 true 或 false，实际是 %s", kindName(e.value.Kind)), nil)
	}
	switch e.value.Tag {
	case "!!bool":
		return e.value.Value == "true", nil
	default:
		return false, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写 true 或 false，实际写的是 %s（%q）", typeLabel(e.value.Tag), e.value.Value), nil)
	}
}

// stringList 取一个文本列表字段。
func (f *fields) stringList(e entry, key string) ([]string, error) {
	path := joinPath(f.path, key)
	if e.value.Kind != yaml.SequenceNode {
		return nil, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一个列表（每行一个，用 - 开头），实际是 %s", kindName(e.value.Kind)), nil)
	}
	out := make([]string, 0, len(e.value.Content))
	for i, item := range e.value.Content {
		itemPath := fmt.Sprintf("%s[%d]", path, i)
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return nil, newError(CodeFieldTypeInvalid, f.source, itemPath, item.Line,
				"列表里每一项都应该是文本", nil)
		}
		text := strings.TrimSpace(item.Value)
		if text == "" {
			return nil, newError(CodeFieldMissing, f.source, itemPath, item.Line,
				"列表里不能有空项", nil)
		}
		out = append(out, text)
	}
	return out, nil
}

// stringMap 取一个「文本: 文本」的表字段。
func (f *fields) stringMap(e entry, key string) (map[string]string, error) {
	path := joinPath(f.path, key)
	if e.value.Kind != yaml.MappingNode {
		return nil, newError(CodeFieldTypeInvalid, f.source, path, e.line,
			fmt.Sprintf("这里应该写一张「键: 值」的表，实际是 %s", kindName(e.value.Kind)), nil)
	}
	out := make(map[string]string, len(e.value.Content)/2)
	for i := 0; i+1 < len(e.value.Content); i += 2 {
		k, v := e.value.Content[i], e.value.Content[i+1]
		itemPath := joinPath(path, k.Value)
		if k.Kind != yaml.ScalarNode {
			return nil, newError(CodeFieldTypeInvalid, f.source, itemPath, k.Line,
				"标签名必须是普通文本", nil)
		}
		if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
			return nil, newError(CodeFieldTypeInvalid, f.source, itemPath, k.Line,
				"标签的值应该是文本", nil)
		}
		value := strings.TrimSpace(v.Value)
		if value == "" {
			return nil, newError(CodeFieldMissing, f.source, itemPath, k.Line,
				"标签的值不能是空串", nil)
		}
		out[k.Value] = value
	}
	return out, nil
}

// typeLabel 给出 YAML 标签的中文说明。
func typeLabel(tag string) string {
	switch tag {
	case "!!int":
		return "整数"
	case "!!float":
		return "小数"
	case "!!bool":
		return "真假值"
	case "!!null":
		return "空值"
	case "!!timestamp":
		return "时间"
	case "!!str":
		return "文本"
	default:
		return tag
	}
}

// 时长单位表。顺序按长度从长到短 —— 扫描时先匹配长的，
// 「500ms」才不会被切成「500m」加「s」。
var durationUnits = []struct {
	suffix string
	size   time.Duration
}{
	{"ms", time.Millisecond},
	{"s", time.Second},
	{"m", time.Minute},
	{"h", time.Hour},
	{"d", 24 * time.Hour},
	{"w", 7 * 24 * time.Hour},
}

// durationPattern 时长文本的形状：数字 + 单位（30d / 72h / 0d）。
var durationPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(ms|s|m|h|d|w)$`)

// parseDuration 解析时长文本（30d / 72h / 0d）。
//
// 单位表与 DeviceQL 词法层登记的那一套一致：规则里的「7d」与表达式里的
// 「[30d]」是同一个单位表，写错单位在两处都得报出来。
func parseDuration(text string) (time.Duration, error) {
	m := durationPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, fmt.Errorf("时长写法不对：%q（应写成 30d / 72h / 1w 这类「数字+单位」）", text)
	}
	var num float64
	if _, err := fmt.Sscanf(m[1], "%g", &num); err != nil {
		return 0, fmt.Errorf("时长里的数字读不出来：%q", m[1])
	}
	for _, u := range durationUnits {
		if u.suffix == m[2] {
			return time.Duration(num * float64(u.size)), nil
		}
	}
	return 0, fmt.Errorf("时长单位 %q 不登记（可用：ms / s / m / h / d / w）", m[2])
}
