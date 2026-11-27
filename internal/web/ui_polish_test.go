package web

import (
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"

	assets "device-utilization-review"
)

// 本文件是任务 48 的「令牌化自查」与「七态齐备」机检。
//
// 为什么要有它：界面层的纪律（七态、四档响应式、动效预算、令牌化、
// 不用 emoji）全靠人眼复核会漏 —— 改一处样式就可能把降级块漏掉、
// 或者顺手写进一个裸色值。这里把纪律写成断言，改坏了自测立刻红。

// staticAsset 读嵌入的静态资源；资源缺失直接判失败（说明打包漏了）。
func staticAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(assets.StaticFS, "web/static/"+name)
	if err != nil {
		t.Fatalf("读取静态资源 %s 失败: %v", name, err)
	}
	return string(b)
}

// cssWithoutReducedMotion 去掉 prefers-reduced-motion 块，剩下的才是
// 「正常情况下真正在动的东西」。
func cssWithoutReducedMotion(css string) string {
	re := regexp.MustCompile(`(?s)@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{`)
	loc := re.FindStringIndex(css)
	if loc == nil {
		return css
	}
	depth := 0
	end := -1
	for i := loc[1]; i < len(css); i++ {
		switch css[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
		if end > 0 {
			break
		}
	}
	if end < 0 {
		return css[:loc[0]]
	}
	return css[:loc[0]] + css[end:]
}

// ---------------------------------------------------------------------------
// 一、七态齐备
// ---------------------------------------------------------------------------

// TestSevenStatesPresent 核对七态在样式表里都有落点。
//
// 七态：默认 / 悬停 / 按下 / 焦点可见 / 禁用 / 加载 / 空 / 错。
// 「默认态」由基座规则承担（.btn / .data-table tbody tr 有基础样式）。
func TestSevenStatesPresent(t *testing.T) {
	css := staticAsset(t, "styles.css")
	html := staticAsset(t, "index.html")
	js := staticAsset(t, "app.js")

	cases := []struct {
		state string
		// wantCSS 样式表里必须出现的记号
		wantCSS []string
		// wantAny 页面或脚本里必须出现的记号（证明该态在真实界面里可达）。
		// 悬停 / 按下 / 焦点可见是纯 CSS 态（浏览器自己触发），不要求页面里
		// 有记号；禁用 / 加载 / 空 / 错是数据驱动的态，必须在页面或脚本里
		// 真的会出现，否则样式写了也永远看不到。
		wantAny []string
	}{
		{
			state:   "默认",
			wantCSS: []string{".btn {", ".data-table"},
			wantAny: []string{"class=\"btn"},
		},
		{
			state:   "悬停",
			wantCSS: []string{".btn:hover:not([disabled])", ".tree-row:hover"},
		},
		{
			state:   "按下",
			wantCSS: []string{".btn:active:not([disabled])", "translateY(1px)"},
		},
		{
			state:   "焦点可见",
			wantCSS: []string{":focus-visible", "var(--color-ring)"},
		},
		{
			state:   "禁用",
			wantCSS: []string{".btn[disabled]", "var(--color-disabled-bg)"},
			wantAny: []string{"disabled"},
		},
		{
			state:   "加载",
			wantCSS: []string{".sk {", "sk-pulse", "var(--duration-skeleton)"},
			wantAny: []string{"skeleton"},
		},
		{
			state:   "空",
			wantCSS: []string{`data-state="empty"`, ".state-title"},
			wantAny: []string{"empty"},
		},
		{
			state:   "错",
			wantCSS: []string{`data-state="error"`, ".state-icon-danger"},
			wantAny: []string{"error"},
		},
	}

	for _, c := range cases {
		t.Run(c.state, func(t *testing.T) {
			for _, w := range c.wantCSS {
				if !strings.Contains(css, w) {
					t.Errorf("样式表缺少「%s」态的记号 %q", c.state, w)
				}
			}
			for _, w := range c.wantAny {
				if !strings.Contains(html, w) && !strings.Contains(js, w) {
					t.Errorf("界面里找不到「%s」态的落点 %q（该态在真实界面里不可达）", c.state, w)
				}
			}
		})
	}
}

// TestDisabledStateReachableInRealUI 核对禁用态在真实界面里真的会出现：
// 分页的「上一页 / 下一页」在首末页必须是禁用的，而不是永远可点。
func TestDisabledStateReachableInRealUI(t *testing.T) {
	html := staticAsset(t, "index.html")
	js := staticAsset(t, "app.js")

	for _, want := range []string{`id="page-prev" disabled`, `id="page-next" disabled`, `id="hit-page-prev" disabled`, `id="hit-page-next" disabled`} {
		if !strings.Contains(html, want) {
			t.Errorf("首页缺少初始即禁用的分页按钮 %q", want)
		}
	}
	for _, want := range []string{"pagePrev.disabled", "pageNext.disabled", "hitPagePrev.disabled", "hitPageNext.disabled"} {
		if !strings.Contains(js, want) {
			t.Errorf("脚本里没有按页码边界切换禁用态的逻辑 %q", want)
		}
	}
}

// ---------------------------------------------------------------------------
// 二、响应式四档：1440 / 1024 / 768 / 390
// ---------------------------------------------------------------------------

// TestResponsiveFourTiers 核对四档视口各有落点，且窄档把三处关键容器
// 都改成了不会挤爆的排布（导航横排 / 抽屉下沉 / 表格自身滚动）。
func TestResponsiveFourTiers(t *testing.T) {
	css := staticAsset(t, "styles.css")

	tiers := []struct {
		name  string
		width string
	}{
		{"1440", "1440"},
		{"1024", "1024"},
		{"768", "768"},
		{"390", "390"},
	}
	for _, tier := range tiers {
		t.Run(tier.name, func(t *testing.T) {
			// 该档必须命中至少一条媒体查询（1440 命中基座规则即可）。
			if tier.name != "1440" {
				re := regexp.MustCompile(`@media\s*\(max-width:\s*(\d+)px\)`)
				matches := re.FindAllStringSubmatch(css, -1)
				covered := false
				for _, m := range matches {
					if widthAtMost(m[1], tier.name) {
						covered = true
						break
					}
				}
				if !covered {
					t.Errorf("视口 %s 没有任何媒体查询命中（max-width 断点：%v）", tier.name, matches)
				}
			}
		})
	}

	// 窄档的关键排布：导航横排、抽屉下沉为静态块、表格自己横向滚。
	narrow := css[strings.Index(css, "@media (max-width: 1080px)"):]
	for _, want := range []string{
		".sidenav {", // 导航改横排
		"flex-direction: row",
		".drawer {", // 抽屉不再与主表并排
		"position: static",
		".data-table {", // 表格自己滚动
		"min-width:",
	} {
		if !strings.Contains(narrow, want) {
			t.Errorf("1080 以下档位缺少 %q（导航收纳 / 抽屉不遮主表 / 表格不塌）", want)
		}
	}
}

// widthAtMost 判断媒体查询断点是否覆盖给定视口宽度。
func widthAtMost(breakpoint, width string) bool {
	b := atoi(breakpoint)
	w := atoi(width)
	return w <= b
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// TestDrawerDoesNotCoverMainTable 核对窄档下抽屉不再与主表并排：
// 并排会把主表挤到半屏，命中项一行都读不全。
func TestDrawerDoesNotCoverMainTable(t *testing.T) {
	css := staticAsset(t, "styles.css")
	idx := strings.Index(css, "@media (max-width: 1080px)")
	if idx < 0 {
		t.Fatal("样式表缺少 1080 以下档位")
	}
	block := css[idx:]
	if end := strings.Index(block, "@media"); end > 0 {
		block = block[:end]
	}
	if !strings.Contains(block, "grid-template-columns: minmax(0, 1fr)") {
		t.Error("窄档未把主区改为单列：抽屉会与主表并排，挤掉表格")
	}
	if !strings.Contains(block, "position: static") {
		t.Error("窄档未把抽屉改为静态定位（仍在并排遮主表）")
	}
}

// ---------------------------------------------------------------------------
// 三、令牌化自查
// ---------------------------------------------------------------------------

// TestNoBareColorValues 核对界面代码里没有裸色值（hex / rgb / hsl / 具名色）。
func TestNoBareColorValues(t *testing.T) {
	files := map[string]string{
		"styles.css": staticAsset(t, "styles.css"),
		"index.html": staticAsset(t, "index.html"),
		"app.js":     staticAsset(t, "app.js"),
	}
	hexRe := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	funcRe := regexp.MustCompile(`(?i)\b(rgba?|hsla?)\s*\(`)
	// 具名色只在「值的位置」才算：white-space / border-style 这类属性名不算。
	namedRe := regexp.MustCompile(`(?i):\s*(white|black|red|blue|green|grey|gray|orange|yellow|purple)\s*[;}]`)

	for name, blob := range files {
		if name == "styles.css" {
			// 令牌文件是色值真源，界面层不该再写裸色值。
			for _, m := range hexRe.FindAllString(blob, -1) {
				t.Errorf("%s 里有裸色值 %q（应走 var(--token)）", name, m)
			}
		}
		for _, m := range funcRe.FindAllString(blob, -1) {
			t.Errorf("%s 里有裸色函数 %q（应走 var(--token)）", name, m)
		}
		for _, m := range namedRe.FindAllString(blob, -1) {
			t.Errorf("%s 里有裸具名色 %q（应走 var(--token)）", name, m)
		}
	}
}

// TestNoBareFontSize 核对字号一律走令牌（rem / var），没有裸 px 字号。
func TestNoBareFontSize(t *testing.T) {
	css := staticAsset(t, "styles.css")
	re := regexp.MustCompile(`font-size:\s*([^;]+);`)
	for _, m := range re.FindAllStringSubmatch(css, -1) {
		v := strings.TrimSpace(m[1])
		if v == "100%" || strings.Contains(v, "var(") {
			continue
		}
		t.Errorf("裸字号 font-size: %s（应走 var(--text-*)）", v)
	}
}

// TestFocusNeverSilentlyKilled 核对没有「把焦点圈直接干掉又不给替代」的地方。
func TestFocusNeverSilentlyKilled(t *testing.T) {
	css := staticAsset(t, "styles.css")
	if !strings.Contains(css, ":focus-visible") {
		t.Fatal("样式表没有任何 focus-visible 规则")
	}
	// 出现 outline: none 的选择器，必须另有一条替代焦点样式。
	outlineNoneRe := regexp.MustCompile(`(?s)([^}]*?)\{[^}]*?outline:\s*none;[^}]*\}`)
	for _, m := range outlineNoneRe.FindAllStringSubmatch(css, -1) {
		selector := strings.TrimSpace(m[1])
		if selector == "" {
			continue
		}
		// 该选择器（或其后续的 :focus-visible 变体）必须另有焦点指示。
		hasAlt := strings.Contains(css, selector+" {") && strings.Contains(css, "var(--color-ring)")
		if !hasAlt {
			// 逐个检查：选择器里带 focus 的（自身就是焦点态）必须有替代指示。
			if strings.Contains(selector, ":focus") {
				blockRe := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(selector) + `\s*\{[^}]*\}`)
				block := blockRe.FindString(css)
				if !strings.Contains(block, "box-shadow") && !strings.Contains(block, "var(--color-ring)") {
					t.Errorf("选择器 %q 把 outline 置空却没有替代焦点指示", selector)
				}
			}
		}
	}
}

// TestFocusRingShadowIsValidCSS 核对焦点环的 box-shadow 写法是**合法 CSS**。
//
// 这一条是被真实缺陷逼出来的：原来的
//
//	box-shadow: 0 0 0 var(--focus-ring-width) var(--focus-ring-offset) var(--color-ring);
//
// 塞了五个长度值（x / y / 模糊 / 扩张 / 多一个偏移），整条声明被判为无效 ——
// 焦点环**从来没画出来过**，而搜索框与浏览树行都靠它当唯一的焦点指示。
// 语法错误不会报错、不会告警，只会让那一行样式悄悄不生效。
func TestFocusRingShadowIsValidCSS(t *testing.T) {
	css := staticAsset(t, "styles.css")

	// box-shadow 简写：<offset-x> <offset-y> <blur> <spread> <color>，
	// 长度值最多四个。裸 0 也算一个长度值。
	shadowRe := regexp.MustCompile(`box-shadow:\s*([^;]+);`)
	lengthRe := regexp.MustCompile(`(?i)(?:\b0\b|\b\d*\.?\d+(?:px|rem|em|%|s|ms)\b|var\(--[a-z0-9-]*(?:width|offset|size|radius)[a-z0-9-]*\))`)

	for _, m := range shadowRe.FindAllStringSubmatch(css, -1) {
		value := m[1]
		// 引用阴影令牌（var(--shadow-1) 等）由令牌文件定义，这里不判长度。
		if strings.Contains(value, "var(--shadow-") {
			continue
		}
		lengths := lengthRe.FindAllString(value, -1)
		if len(lengths) > 4 {
			t.Errorf("box-shadow 声明有 %d 个长度值，语法非法（最多四个），整条会被丢弃：%s",
				len(lengths), strings.TrimSpace(value))
		}
		if strings.Contains(value, "var(--color-ring)") && len(lengths) < 3 {
			t.Errorf("焦点环的 box-shadow 长度值不足，画不出环来：%s", strings.TrimSpace(value))
		}
	}
}

// TestEveryFocusableHasVisibleIndicator 核对「靠 box-shadow 画焦点环」的地方，
// 写法确实是能画出来的（与上一条配套：数量对，还要长度对）。
func TestEveryFocusableHasVisibleIndicator(t *testing.T) {
	css := staticAsset(t, "styles.css")

	// 需要替代焦点指示的选择器（自身 outline:none 或由外层画环）
	cases := []struct {
		selector string
		marker   string
	}{
		{".search-box:focus-within", "var(--color-ring)"},
		{".tree-row:focus-visible", "var(--color-ring)"},
		{".tree-label-btn:focus-visible", "var(--color-ring)"},
		{".drawer:focus", "var(--color-ring)"},
	}
	for _, c := range cases {
		blockRe := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(c.selector) + `\s*\{[^}]*\}`)
		block := blockRe.FindString(css)
		if block == "" {
			t.Errorf("样式表缺少 %q 的规则", c.selector)
			continue
		}
		if !strings.Contains(block, c.marker) {
			t.Errorf("%q 没有画出焦点环（缺 %s）", c.selector, c.marker)
		}
	}
}

// TestNoEmojiAsIcon 核对没有 emoji 当图标用。
func TestNoEmojiAsIcon(t *testing.T) {
	emojiRe := regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}\x{FE0F}]`)
	for _, name := range []string{"styles.css", "index.html", "app.js"} {
		blob := staticAsset(t, name)
		for _, m := range emojiRe.FindAllString(blob, -1) {
			t.Errorf("%s 里出现 emoji %q（图标一律走 Lucide sprite）", name, m)
		}
	}
}

// ---------------------------------------------------------------------------
// 四、动效预算与降级
// ---------------------------------------------------------------------------

// TestMotionBudgetThreePlaces 核对动效只用在三处：
// 按钮按下 120ms、面板与浮层进出 240ms、视图切换 320ms。
// 加载骨架的呼吸是唯一允许的循环动效（状态指示，不是装饰）。
func TestMotionBudgetThreePlaces(t *testing.T) {
	css := staticAsset(t, "styles.css")
	moving := cssWithoutReducedMotion(css)

	type motionSite struct {
		selector string
		kind     string
		duration string
	}
	var sites []motionSite

	ruleRe := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	for _, m := range ruleRe.FindAllStringSubmatch(moving, -1) {
		selector := strings.TrimSpace(m[1])
		body := m[2]
		if strings.HasPrefix(selector, "@") || strings.Contains(selector, "@keyframes") {
			continue
		}
		if strings.Contains(body, "transition:") && !strings.Contains(body, "transition: none") {
			sites = append(sites, motionSite{selector, "transition", firstDuration(body, "transition")})
		}
		if strings.Contains(body, "animation:") && !strings.Contains(body, "animation: none") {
			sites = append(sites, motionSite{selector, "animation", firstDuration(body, "animation")})
		}
	}

	// 允许出现的动效档位：120（按钮按下）/ 240（面板浮层）/ 320（视图切换）
	// 与骨架呼吸（1600ms，唯一允许的循环）。
	allowed := map[string]bool{
		"var(--duration-120)":      true,
		"var(--duration-240)":      true,
		"var(--duration-320)":      true,
		"var(--duration-skeleton)": true,
	}
	for _, s := range sites {
		if !allowed[s.duration] {
			t.Errorf("动效出现在未登记的位置：%s {%s: %s}（预算只有三处 + 骨架呼吸）",
				firstSelector(s.selector), s.kind, s.duration)
		}
	}
	if len(sites) == 0 {
		t.Fatal("样式表里一处动效都没有 —— 三处预算被清空了？")
	}
}

// TestReducedMotionCoversEveryMotionSite 核对降级块覆盖每一处动效。
func TestReducedMotionCoversEveryMotionSite(t *testing.T) {
	css := staticAsset(t, "styles.css")
	moving := cssWithoutReducedMotion(css)
	block := reducedMotionBlock(t, css)

	ruleRe := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	for _, m := range ruleRe.FindAllStringSubmatch(moving, -1) {
		selector := strings.TrimSpace(m[1])
		body := m[2]
		if strings.HasPrefix(selector, "@") {
			continue
		}
		hasMotion := (strings.Contains(body, "transition:") && !strings.Contains(body, "transition: none")) ||
			(strings.Contains(body, "animation:") && !strings.Contains(body, "animation: none"))
		if !hasMotion {
			continue
		}
		for _, sel := range splitSelectors(selector) {
			if !blockCovers(block, sel) {
				t.Errorf("动效 %q 没有对应的降级写法（prefers-reduced-motion 块里缺 %q）",
					sel, sel)
			}
		}
	}
}

// reducedMotionBlock 取出 prefers-reduced-motion 块的内容。
func reducedMotionBlock(t *testing.T, css string) string {
	t.Helper()
	idx := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if idx < 0 {
		t.Fatal("样式表缺少 prefers-reduced-motion 降级块")
	}
	rest := css[idx:]
	depth := 0
	for i := len("@media (prefers-reduced-motion: reduce)") - 1; i < len(rest); i++ {
		switch rest[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[:i+1]
			}
		}
	}
	t.Fatal("prefers-reduced-motion 块没有闭合")
	return ""
}

// blockCovers 判断降级块里是否点名了某个选择器（按类名/元素名匹配）。
func blockCovers(block, sel string) bool {
	key := selectorKey(sel)
	if key == "" {
		return true
	}
	return strings.Contains(block, key)
}

// selectorKey 取选择器的「关键名」：.btn / .sk / .drawer 这类简单类名。
func selectorKey(sel string) string {
	sel = strings.TrimSpace(sel)
	if i := strings.Index(sel, "{"); i >= 0 {
		sel = sel[:i]
	}
	sel = strings.TrimSpace(sel)
	if sel == "" || strings.Contains(sel, "@") {
		return ""
	}
	if strings.HasPrefix(sel, ".") && !strings.ContainsAny(sel, " :>+~[]") {
		return sel
	}
	return ""
}

// splitSelectors 把选择器列表拆成单项。
func splitSelectors(selector string) []string {
	parts := strings.Split(selector, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// firstSelector 取选择器列表的第一项（用于报错信息）。
func firstSelector(selector string) string {
	parts := splitSelectors(selector)
	if len(parts) == 0 {
		return selector
	}
	return parts[0]
}

// firstDuration 取出 transition / animation 声明里引用的时长令牌。
func firstDuration(body, kind string) string {
	re := regexp.MustCompile(kind + `:\s*([^;]+);`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	decl := m[1]
	durRe := regexp.MustCompile(`var\(--duration-[a-z0-9-]+\)|[0-9]+m?s`)
	if dm := durRe.FindString(decl); dm != "" {
		return dm
	}
	return strings.TrimSpace(decl)
}

// ---------------------------------------------------------------------------
// 五、图标：本地 Lucide sprite
// ---------------------------------------------------------------------------

// TestIconsResolveInLocalSprite 核对页面引用的每个图标都在本地 sprite 里
// 真实存在 —— 引了个不存在的 symbol，界面就是一个空白方块。
func TestIconsResolveInLocalSprite(t *testing.T) {
	sprite := staticAsset(t, "icons/lucide.svg")
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol[^>]*\bid="([^"]+)"`).FindAllStringSubmatch(sprite, -1) {
		defined[m[1]] = true
	}
	if len(defined) == 0 {
		t.Fatal("图标 sprite 里没有 symbol")
	}

	used := map[string]bool{}
	for _, name := range []string{"index.html", "app.js"} {
		for _, m := range regexp.MustCompile(`lucide\.svg#([a-z0-9\-]+)`).FindAllStringSubmatch(staticAsset(t, name), -1) {
			used[m[1]] = true
		}
	}
	if len(used) == 0 {
		t.Fatal("页面里一处图标引用都没有")
	}

	var missing []string
	for id := range used {
		if !defined[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	for _, id := range missing {
		t.Errorf("引用的图标 %q 在本地 sprite 里不存在（会渲染成空白方块）", id)
	}
}

// TestIconsAreLocalSprite 核对图标走的是本地 sprite，而不是外链 CDN。
func TestIconsAreLocalSprite(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "styles.css"} {
		blob := staticAsset(t, name)
		for _, bad := range []string{"http://unpkg", "cdn.jsdelivr", "cdnjs.cloudflare", "fonts.googleapis"} {
			if strings.Contains(blob, bad) {
				t.Errorf("%s 里引用了外链资源 %q（部署环境可能没有外网）", name, bad)
			}
		}
	}
}
