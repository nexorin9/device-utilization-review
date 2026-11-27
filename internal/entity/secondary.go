package entity

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 二级归并键 —— 一级键对不上时的第二道。
//
// 一级键认的是「编号本身」：厂商编号、台账别名、信息科维护的显式映射表。
// 二级键认的是「设备长什么样」：型号 + 注册人 + 科室三元组为主键，UDI 的
// 厂商代码段与规格型号段作补充维度。
//
// 两条硬纪律：
//
//	① 二级键是候选，不是结论。命中多台一律交人工裁决，绝不就近合并 ——
//	   就近合并会把两台设备的使用量混成一台，直接产出一条错误的闲置结论。
//	② 归一必须留痕。注册证号写「国械注准20222050456」还是「（国械注准）
//	   20222050456」、科室写「1002」还是「01002」，比对前都要归一，
//	   但归一动作要写进候选理由 —— 人得知道系统到底比的是啥。

// 归一动作名。写进候选理由，人要看得懂系统比的是什么。
const (
	NormWidth      = "全角转半角"
	NormSpace      = "去空白"
	NormCase       = "大小写归一"
	NormBracket    = "去括号"
	NormSep        = "去分隔符"
	NormRegPrefix  = "去注册证号前缀"
	NormRegSuffix  = "去版本后缀"
	NormDeptPrefix = "去科室前缀"
	NormDeptParen  = "取括号内科室编码"
	NormDeptZero   = "去前导零"
)

// 二级归并的默认值。
const (
	// SecondaryMinEvidence 候选最少要命中的维度数。
	//
	// 只命中「科室」一维的候选没有意义 —— 一个科室里有几十上百台设备，
	// 拿科室码去猜是哪一台，等于没猜。
	SecondaryMinEvidence = 2
	// SecondaryCandidateLimit 候选台数上限。
	SecondaryCandidateLimit = 5
	// UDI 载荷的分段长度默认值：厂商代码段 + 规格型号段 + 序列号段。
	//
	// 发码机构的分段口径不完全一样，所以段长可配 —— 部署方按本院实际口径
	// 调一次即可。段长只影响诊断信息，不影响「UDI 是否一致」的判定。
	defaultCompanyPrefixLen = 6
	defaultSpecificationLen = 4
)

// 二级归并的结论形态。
const (
	// ResolutionUnique 三元组唯一命中 —— 仍需人工确认，不自动合并。
	ResolutionUnique = "unique_triple"
	// ResolutionAmbiguous 三元组命中多台 —— 必须人工裁决。
	ResolutionAmbiguous = "ambiguous_triple"
	// ResolutionCandidates 没有三元组级命中，只有维度候选。
	ResolutionCandidates = "candidates_only"
	// ResolutionInsufficient 证据不足，给不出候选。
	ResolutionInsufficient = "insufficient_evidence"
)

// dimLabels 维度的中文名（候选理由用；MatchedDims 仍用字段名）。
var dimLabels = map[string]string{
	DimModel:     "型号",
	DimRegCertNo: "注册人",
	DimDeptCode:  "科室",
	DimUDIDI:     "UDI",
}

// SecondaryOptions 二级归并键的可调参数。
type SecondaryOptions struct {
	// MinEvidence 候选最少要命中的维度数（<=0 用 SecondaryMinEvidence）。
	MinEvidence int
	// Limit 候选台数上限（<=0 用 SecondaryCandidateLimit）。
	Limit int
	// CompanyPrefixLen UDI 载荷里厂商代码段长度（<=0 用默认值 6）。
	CompanyPrefixLen int
	// SpecificationLen UDI 载荷里规格型号段长度（<=0 用默认值 4）。
	SpecificationLen int
}

// SecondaryCandidate 二级归并键给出的一个候选台账设备。
type SecondaryCandidate struct {
	Asset Asset
	// Score 命中的维度数（0..4：型号 / 注册人 / 科室 / UDI）。
	Score int
	// MatchedDims 命中的维度名，固定顺序（型号 → 注册人 → 科室 → UDI）。
	MatchedDims []string
	// MissingDims 比对不上的维度名。
	MissingDims []string
	// UnavailableDims 任一侧没登记、无法比对的维度名。
	UnavailableDims []string
	// Reason 人话理由：这台为什么像、差在哪（界面直接显示）。
	Reason string
	// Normalizations 比对前做过的归一动作。
	Normalizations []string
	// Notes 补充说明（UDI 分段诊断等），界面上分行显示。
	Notes []string
	// UDIConfirmed UDI 与台账完全一致 —— 最强的一维。
	UDIConfirmed bool
	// UDIContributed UDI 是否参与了判定（缺失或不完整时为 false）。
	UDIContributed bool
}

// SecondaryExclusion 被排除的候选与原因。
//
// 排除不等于丢弃：原因要留着，人在界面上能看见「为什么这台没出现」。
type SecondaryExclusion struct {
	Asset  Asset
	Reason string
}

// SecondaryResult 一次二级归并的结果。
type SecondaryResult struct {
	// Candidates 候选，按匹配度排序（分高在前，同分按 UDI 一致优先、资产编号）。
	Candidates []SecondaryCandidate
	// Excluded 被排除的候选与原因。
	Excluded []SecondaryExclusion
	// TripleHits 三元组（型号 + 注册人 + 科室）全中的台账设备。
	TripleHits []Asset
	// BelowEvidence 命中维度数不够、没进候选的台账设备数。
	BelowEvidence int
	// Resolution 结论形态。
	Resolution string
	// Reason 一句话说明这个结论怎么来的。
	Reason string
}

// Ambiguous 三元组命中多台 —— 必须人工裁决，绝不就近合并。
func (r SecondaryResult) Ambiguous() bool { return r.Resolution == ResolutionAmbiguous }

// Unique 三元组唯一命中。
func (r SecondaryResult) Unique() bool { return r.Resolution == ResolutionUnique }

// SecondaryKey 二级归并键。
type SecondaryKey struct {
	opts SecondaryOptions
}

// NewSecondaryKey 建立二级归并键。
func NewSecondaryKey(opts SecondaryOptions) *SecondaryKey {
	if opts.MinEvidence <= 0 {
		opts.MinEvidence = SecondaryMinEvidence
	}
	if opts.Limit <= 0 {
		opts.Limit = SecondaryCandidateLimit
	}
	if opts.CompanyPrefixLen <= 0 {
		opts.CompanyPrefixLen = defaultCompanyPrefixLen
	}
	if opts.SpecificationLen <= 0 {
		opts.SpecificationLen = defaultSpecificationLen
	}
	return &SecondaryKey{opts: opts}
}

// MatchSecondary 便捷入口：按默认参数做一次二级归并。
func MatchSecondary(dims VendorDims, assets []Asset) SecondaryResult {
	return NewSecondaryKey(SecondaryOptions{}).Match(dims, assets)
}

// Match 对一组厂商侧设备属性做二级归并。
//
// 返回的永远是候选，不是结论：调用方（待绑定区）拿这些候选让人一键确认。
func (k *SecondaryKey) Match(dims VendorDims, assets []Asset) SecondaryResult {
	res := SecondaryResult{}
	if dims.Empty() {
		res.Resolution = ResolutionInsufficient
		res.Reason = "厂商设备名录未登记设备属性（型号 / 注册人 / 科室 / UDI 全空），给不出候选"
		return res
	}

	var cands []SecondaryCandidate
	for _, a := range assets {
		cand, excluded, triple := k.scoreOne(dims, a)
		if excluded != "" {
			res.Excluded = append(res.Excluded, SecondaryExclusion{Asset: a, Reason: excluded})
			continue
		}
		if triple {
			res.TripleHits = append(res.TripleHits, a)
		}
		if cand.Score >= k.opts.MinEvidence {
			cands = append(cands, cand)
		} else {
			res.BelowEvidence++
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		if cands[i].UDIConfirmed != cands[j].UDIConfirmed {
			return cands[i].UDIConfirmed
		}
		return cands[i].Asset.AssetNo < cands[j].Asset.AssetNo
	})
	if len(cands) > k.opts.Limit {
		cands = cands[:k.opts.Limit]
	}
	res.Candidates = cands
	sort.Slice(res.TripleHits, func(i, j int) bool {
		return res.TripleHits[i].AssetNo < res.TripleHits[j].AssetNo
	})

	switch {
	case len(res.TripleHits) >= 2:
		res.Resolution = ResolutionAmbiguous
		res.Reason = fmt.Sprintf("型号+注册人+科室三元组命中 %d 台（%s），必须人工裁决，绝不就近合并",
			len(res.TripleHits), assetNoList(res.TripleHits))
	case len(res.TripleHits) == 1:
		res.Resolution = ResolutionUnique
		res.Reason = "型号+注册人+科室三元组唯一命中 " + res.TripleHits[0].AssetNo + "，仍需人工确认后才并入"
	case len(cands) > 0:
		res.Resolution = ResolutionCandidates
		res.Reason = fmt.Sprintf("三元组未完整命中，给出 %d 台候选供人工挑选", len(cands))
	default:
		res.Resolution = ResolutionInsufficient
		res.Reason = fmt.Sprintf("证据不足：没有台账设备同时命中 %d 个维度", k.opts.MinEvidence)
	}
	if res.BelowEvidence > 0 && res.Resolution != ResolutionInsufficient {
		res.Reason += fmt.Sprintf("；另有 %d 台只命中不足 %d 维，不作候选", res.BelowEvidence, k.opts.MinEvidence)
	}
	return res
}

// scoreOne 给一台台账设备打分。
//
// 第二个返回值非空表示这台被排除（目前只有 UDI 与台账不符会排除）；
// 第三个返回值表示三元组是否全中。
func (k *SecondaryKey) scoreOne(dims VendorDims, a Asset) (SecondaryCandidate, string, bool) {
	c := SecondaryCandidate{Asset: a}
	ledger := VendorDims{
		Model:     a.Model,
		RegCertNo: a.RegCertNo,
		DeptCode:  a.DeptCode,
		UDIDI:     a.UDIDI,
	}

	matchDim := func(name string, cmp dimCompare) {
		switch {
		case cmp.Unavailable:
			c.UnavailableDims = append(c.UnavailableDims, name)
		case cmp.Matched:
			c.MatchedDims = append(c.MatchedDims, name)
			c.Score++
			c.Normalizations = append(c.Normalizations, cmp.Applied...)
		default:
			c.MissingDims = append(c.MissingDims, name)
		}
	}

	matchDim(DimModel, compareModel(dims.Model, ledger.Model))
	matchDim(DimRegCertNo, compareRegCert(dims.RegCertNo, ledger.RegCertNo))
	matchDim(DimDeptCode, compareDept(dims.DeptCode, ledger.DeptCode))

	udi := compareUDI(dims.UDIDI, ledger.UDIDI, k.opts.CompanyPrefixLen, k.opts.SpecificationLen)
	switch udi.State {
	case udiExact:
		c.MatchedDims = append(c.MatchedDims, DimUDIDI)
		c.Score++
		c.UDIConfirmed = true
		c.UDIContributed = true
	case udiSeries:
		// 同厂商同型号、不同序列号：不是同一台机器，但也不据此否掉候选。
		c.MissingDims = append(c.MissingDims, DimUDIDI)
		c.UDIContributed = true
		c.Notes = append(c.Notes, udi.Note)
	case udiMissing:
		c.UnavailableDims = append(c.UnavailableDims, DimUDIDI)
		c.Notes = append(c.Notes, udi.Note)
	case udiConflict:
		return c, udi.Note, false
	}

	c.Reason = c.buildReason()
	triple := contains(c.MatchedDims, DimModel) &&
		contains(c.MatchedDims, DimRegCertNo) &&
		contains(c.MatchedDims, DimDeptCode)
	return c, "", triple
}

// buildReason 组装人话理由。
func (c SecondaryCandidate) buildReason() string {
	var parts []string
	if len(c.MatchedDims) > 0 {
		parts = append(parts, "命中 "+joinLabels(c.MatchedDims))
	}
	if len(c.MissingDims) > 0 {
		parts = append(parts, "未命中 "+joinLabels(c.MissingDims))
	}
	if len(c.UnavailableDims) > 0 {
		parts = append(parts, "未参与判定 "+joinLabels(c.UnavailableDims))
	}
	if len(c.Normalizations) > 0 {
		parts = append(parts, "归一后一致（"+strings.Join(c.Normalizations, "、")+"）")
	}
	parts = append(parts, c.Notes...)
	if len(parts) == 0 {
		return "没有任何维度命中"
	}
	return strings.Join(parts, "；")
}

// dimCompare 一个维度的比对结果。
type dimCompare struct {
	// Matched 两个取值归一后一致。
	Matched bool
	// Unavailable 任一侧没登记这个维度，无法比对。
	Unavailable bool
	// Applied 用到的归一动作。
	Applied []string
}

// compareModel 型号比对。
//
// 严格口径：全角转半角 + 去空白 + 字母转大写（「us-9」与「US-9」算同一台）。
// 严格口径对不上时才放宽到去分隔符（「US 9」与「US-9」也算同一台）——
// 放宽是最后一步，且要留痕。
func compareModel(a, b string) dimCompare {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return dimCompare{Unavailable: true}
	}
	ka, na := normalizeStrict(a)
	kb, nb := normalizeStrict(b)
	if ka == kb {
		return dimCompare{Matched: true, Applied: mergeNotes(na, nb)}
	}
	la, sa := stripSeparators(ka)
	lb, sb := stripSeparators(kb)
	if la == lb && la != "" {
		notes := mergeNotes(na, nb)
		if sa || sb {
			notes = mergeNotes(notes, []string{NormSep})
		}
		return dimCompare{Matched: true, Applied: notes}
	}
	return dimCompare{}
}

// compareRegCert 注册人（医疗器械注册证号）比对。
//
// 院内与厂商两套写法经常对不上：带不带省份前缀、有没有括号、有没有空格、
// 结尾有没有版本号。严格口径对不上时依次放宽：去括号内容 → 去注册证号
// 前缀 → 去版本后缀 → 去分隔符。
func compareRegCert(a, b string) dimCompare {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return dimCompare{Unavailable: true}
	}
	ka, na := normalizeStrict(a)
	kb, nb := normalizeStrict(b)
	if ka == kb {
		return dimCompare{Matched: true, Applied: mergeNotes(na, nb)}
	}
	la, sa := looseRegCert(ka)
	lb, sb := looseRegCert(kb)
	if la != "" && la == lb {
		return dimCompare{Matched: true, Applied: mergeNotes(append(na, sa...), append(nb, sb...))}
	}
	return dimCompare{}
}

// compareDept 科室比对。
//
// 科室这一维在两套系统里形态最乱：有的写「1002」，有的写「01002」，
// 有的写「放射科(1002)」，有的写「dept-1002」。先比数字码，数字码对不上
// 再比文本名；两边都没有可比形态时判为不可比对，不硬凑。
func compareDept(a, b string) dimCompare {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return dimCompare{Unavailable: true}
	}
	ka, na := normalizeStrict(a)
	kb, nb := normalizeStrict(b)
	if ka == kb {
		return dimCompare{Matched: true, Applied: mergeNotes(na, nb)}
	}
	da, dna := deptDigits(ka)
	db, dnb := deptDigits(kb)
	if da != "" && db != "" {
		if da == db {
			return dimCompare{Matched: true, Applied: mergeNotes(append(na, dna...), append(nb, dnb...))}
		}
		return dimCompare{}
	}
	ta, tna := deptText(ka)
	tb, tnb := deptText(kb)
	if ta != "" && tb != "" && ta == tb {
		return dimCompare{Matched: true, Applied: mergeNotes(append(na, tna...), append(nb, tnb...))}
	}
	return dimCompare{}
}

// ── 归一工具 ────────────────────────────────────────────────────

// normalizeStrict 严格归一：全角转半角、去空白、字母转大写。
func normalizeStrict(s string) (string, []string) {
	trimmed := strings.TrimSpace(s)
	var applied []string

	half := toHalfWidth(trimmed)
	if half != trimmed {
		applied = append(applied, NormWidth)
	}
	compact := strings.Join(strings.Fields(half), "")
	if compact != half {
		applied = append(applied, NormSpace)
	}
	upper := strings.ToUpper(compact)
	if upper != compact {
		applied = append(applied, NormCase)
	}
	return upper, applied
}

// regCertPrefixRe 医疗器械注册证号前缀：省份 + 「械注准 / 械注进」。
var regCertPrefixRe = regexp.MustCompile(`^[\p{Han}]{1,3}械注[准进]`)

// bracketContentRe 括号及其内容。
var bracketContentRe = regexp.MustCompile(`[(（【\[][^)）】\]]*[)）】\]]`)

// versionSuffixRe 版本后缀（前面必须有分隔符，避免把证号末位数字削掉）。
var versionSuffixRe = regexp.MustCompile(`[-_/][0-9A-Za-z]$`)

// looseRegCert 注册人宽松归一：去括号内容 → 去注册证号前缀 → 去版本后缀 → 去分隔符。
func looseRegCert(s string) (string, []string) {
	var applied []string

	out := bracketContentRe.ReplaceAllString(s, "")
	if out != s {
		applied = append(applied, NormBracket)
	}
	if m := regCertPrefixRe.FindString(out); m != "" {
		out = strings.TrimPrefix(out, m)
		applied = append(applied, NormRegPrefix)
	}
	if versionSuffixRe.MatchString(out) {
		out = versionSuffixRe.ReplaceAllString(out, "")
		applied = append(applied, NormRegSuffix)
	}
	stripped, sep := stripSeparators(out)
	if sep {
		applied = append(applied, NormSep)
	}
	return stripped, applied
}

// sepChars 视为分隔符的字符。
const sepChars = "-_./\\ "

// stripSeparators 去分隔符，返回归一后的取值与是否真的动过。
func stripSeparators(s string) (string, bool) {
	out := strings.Map(func(r rune) rune {
		if strings.ContainsRune(sepChars, r) {
			return -1
		}
		return r
	}, s)
	return out, out != s
}

// deptPrefixes 科室编码里要剥掉的前缀。
var deptPrefixes = []string{"DEPT", "DEPARTMENT", "科室", "科"}

// deptParenDigitsRe 括号里的数字（括号内是编码时的形态：「放射科(1002)」）。
var deptParenDigitsRe = regexp.MustCompile(`[(（【\[]([0-9]+)[)）】\]]`)

// deptDigitsRe 连续数字段。
var deptDigitsRe = regexp.MustCompile(`[0-9]+`)

// deptDigits 取科室的数字码形态。
func deptDigits(s string) (string, []string) {
	var applied []string

	if m := deptParenDigitsRe.FindStringSubmatch(s); m != nil {
		digits := trimLeadingZeros(m[1])
		if digits != m[1] {
			applied = append(applied, NormDeptZero)
		}
		return digits, append(applied, NormDeptParen)
	}
	m := deptDigitsRe.FindString(s)
	if m == "" {
		return "", nil
	}
	digits := trimLeadingZeros(m)
	if digits != m {
		applied = append(applied, NormDeptZero)
	}
	return digits, applied
}

// deptText 取科室的文本名形态（去掉数字与分隔符、剥掉「科室 / dept / 科」前缀）。
func deptText(s string) (string, []string) {
	var applied []string

	out := deptDigitsRe.ReplaceAllString(s, "")
	out, sep := stripSeparators(out)
	if sep {
		applied = append(applied, NormSep)
	}
	for _, p := range deptPrefixes {
		if strings.HasPrefix(out, p) && len(out) > len(p) {
			out = strings.TrimPrefix(out, p)
			applied = append(applied, NormDeptPrefix)
			break
		}
	}
	return out, applied
}

// trimLeadingZeros 去前导零（至少留一位数字）。
func trimLeadingZeros(s string) string {
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// mergeNotes 合并归一动作清单并去重（保持出现顺序）。
func mergeNotes(groups ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range groups {
		for _, n := range g {
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// ── UDI ─────────────────────────────────────────────────────────

// UDIParts UDI-DI 的分段结果。
type UDIParts struct {
	Raw           string
	AICode        string // 应用标识，如 "(69)"
	Payload       string // 数字载荷
	CompanyPrefix string // 厂商代码段
	Specification string // 规格型号段
	Serial        string // 序列号段
	WellFormed    bool   // 是否可解析
}

// udiAICodeRe UDI 的应用标识（括号里的数字）。
var udiAICodeRe = regexp.MustCompile(`[(（]([0-9]{2,4})[)）]`)

// parseUDI 解析 UDI-DI。
//
// 载荷按「厂商代码 + 规格型号 + 序列号」分段，段长可配。解析不出来
// （没有应用标识、载荷带非数字字符、长度不够）时标为不完整：这种值
// 不参与判定，也不据此排除候选 —— 拿一个残缺的 UDI 去否掉一台设备，
// 比不比更糟。
func parseUDI(di string, companyLen, specLen int) UDIParts {
	p := UDIParts{Raw: strings.TrimSpace(di)}
	if p.Raw == "" {
		return p
	}
	if m := udiAICodeRe.FindStringSubmatch(p.Raw); m != nil {
		p.AICode = m[1]
	}
	rest := udiAICodeRe.ReplaceAllString(p.Raw, "")
	rest = strings.Join(strings.Fields(rest), "")
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, rest)
	if digits != rest {
		return p
	}
	p.Payload = digits
	if len(digits) < companyLen+specLen+1 {
		return p
	}
	p.CompanyPrefix = digits[:companyLen]
	p.Specification = digits[companyLen : companyLen+specLen]
	p.Serial = digits[companyLen+specLen:]
	p.WellFormed = p.AICode != ""
	return p
}

// UDI 比对结论。
type udiState int

const (
	// udiMissing 有一侧没有可用的 UDI —— 不参与判定。
	udiMissing udiState = iota
	// udiExact UDI 完全一致 —— 最强的一维。
	udiExact
	// udiSeries 同厂商同型号、不同序列号 —— 不是同一台机器，但也不据此排除候选。
	udiSeries
	// udiConflict UDI 与台账不是同一产品 —— 排除该候选。
	udiConflict
)

// udiResult UDI 比对结果。
type udiResult struct {
	State udiState
	Note  string
}

// compareUDI 比对两边的 UDI。
//
// 判定口径：
//
//	① 载荷完全一致 —— UDI 一致，最强的一维，计入命中；
//	② 厂商代码段不同 —— 不是同一家厂商的产品，必然不是同一台设备，排除该候选；
//	③ 厂商代码段一致但载荷不同 —— 疑似同系列不同机台，也可能是厂商登记有误；
//	   不排除、不计入命中，把分段差异写进理由交人工核对。
//
// 段长可配（CompanyPrefixLen / SpecificationLen）：各发码机构的分段口径
// 不完全一样，部署方按本院实际口径调一次即可。
func compareUDI(vendor, ledger string, companyLen, specLen int) udiResult {
	v := parseUDI(vendor, companyLen, specLen)
	l := parseUDI(ledger, companyLen, specLen)
	switch {
	case v.Raw == "" && l.Raw == "":
		return udiResult{udiMissing, "UDI 未参与判定（厂商名录与台账都没有登记 UDI）"}
	case v.Raw == "":
		return udiResult{udiMissing, "UDI 未参与判定（厂商名录未登记 UDI）"}
	case l.Raw == "":
		return udiResult{udiMissing, "UDI 未参与判定（台账未登记 UDI）"}
	case !v.WellFormed || !l.WellFormed:
		return udiResult{udiMissing, "UDI 未参与判定（UDI 格式不完整，不据此排除候选）"}
	case v.Payload == l.Payload:
		return udiResult{udiExact, ""}
	case v.CompanyPrefix == l.CompanyPrefix && v.Specification == l.Specification:
		return udiResult{udiSeries, fmt.Sprintf(
			"同厂商同型号不同序列号（厂商代码段 %s 一致、规格型号段 %s 一致、序列号段 %s 与 %s 不同），疑似同系列不同机台，请人工核对",
			v.CompanyPrefix, v.Specification, v.Serial, l.Serial)}
	case v.CompanyPrefix == l.CompanyPrefix:
		return udiResult{udiSeries, fmt.Sprintf(
			"同厂商但规格型号段不同（厂商代码段 %s 一致、规格型号段 %s 与 %s 不同、序列号段 %s 与 %s 不同），请人工核对",
			v.CompanyPrefix, v.Specification, l.Specification, v.Serial, l.Serial)}
	default:
		return udiResult{udiConflict, fmt.Sprintf(
			"UDI 与台账不是同一厂商的产品（厂商代码段 %s 与 %s 不同），已排除该候选",
			v.CompanyPrefix, l.CompanyPrefix)}
	}
}

// ── 小工具 ───────────────────────────────────────────────────────

// contains 判断列表里有没有某个值。
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// joinLabels 把维度名拼成中文短语。
func joinLabels(dims []string) string {
	out := make([]string, 0, len(dims))
	for _, d := range dims {
		if label, ok := dimLabels[d]; ok {
			out = append(out, label)
			continue
		}
		out = append(out, d)
	}
	return strings.Join(out, " / ")
}

// assetNoList 资产编号列表（逗号分隔）。
func assetNoList(assets []Asset) string {
	return strings.Join(assetNoSlice(assets), ", ")
}

// assetNoSlice 资产编号切片。
func assetNoSlice(assets []Asset) []string {
	out := make([]string, 0, len(assets))
	for _, a := range assets {
		out = append(out, a.AssetNo)
	}
	return out
}
