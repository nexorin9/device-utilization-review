# 设计系统 · 医学装备科设备使用强度判定系统

> **令牌真源**：`design-system/tokens.css`（唯一真源，改它即改全站外观）
> **样式层**：`web/static/styles.css`（只写 `var(--token)` 引用）
> **硬约束**：`uis/UI_BASELINE.md`（令牌先行 · 一屏一个主角 · 七态齐备）
> **选型与六项决策**：`docs/ui-stack.md`（Phase 2 研究产出）；本文件记录六项决策在本轮的**落地写法**
> **生成器选型包**：`design-system/default/MASTER.md`（原始风格简报，已被本文件的改写覆盖）

---

## 一、设计基调

深色监控台，像 Prometheus / Grafana 那样克制：高密度表格、粘性表头、等宽数字、零装饰性动效。
**本产品自己那一下**：每条判定把证据行摊开在右栏 —— 点一条闲置结论，右边就是原始流水行与命中的规则条款原文。

界面是「盯屏 4 小时以上」的核查台，不是宣传页：因此默认深色、字号基数 14、动效只用在三处。

---

## 二、主题结构（深色默认 + 浅色独立令牌组）

| 主题 | 选择方式 | 页面背景 | 面板 | 分隔线 | 主文字 | 次文字 |
|---|---|---|---|---|---|---|
| 深色（默认） | `<html>` 无 `data-theme` | `#0f1115` | `#171a21` | `#262b36` | `#e6e9ef` | `#9aa3b2` |
| 浅色 | `<html data-theme="light">` | `#f7f8f8` | `#ffffff` | `#e3e7ea` | `#1a1f24` | `#5b6670` |

- **浅色是独立令牌组**（`[data-theme="light"]` 里逐值写死），**不是**深色的反相计算 —— 基线第四节明令禁止靠反相实现深色模式。
- 两套主题**共用**间距、字号、圆角、阴影、动效令牌；语义四色在两套主题下各自取值。
- 切换方式：`<html data-theme="light">`，由界面上的「深色 / 浅色」开关改写并记住选择（任务 3 落骨架时实现）。
- 用浅色的场合：出《设备使用情况与闲置设备清单》前给科长 / 院领导看。

---

## 三、令牌清单

### 3.1 中性色（深色主题）

| 令牌名 | 取值 | 用途 |
|---|---|---|
| `--color-bg` | `#0f1115` | 页面底色 |
| `--color-surface` | `#171a21` | 卡片 / 面板 |
| `--color-surface-raised` | `#1d2129` | 浮层、弹出层 |
| `--color-surface-hover` | `#1f242c` | 表格行悬停 |
| `--color-surface-sunken` | `#12151b` | 凹陷区（证据行底、代码块） |
| `--color-border` | `#262b36` | 1px 分隔线（装饰性，无需 3:1） |
| `--color-border-strong` | `#626a76` | 输入框描边、强调分隔（**有意义边界，对面板 3.19:1**） |
| `--color-text` | `#e6e9ef` | 正文 |
| `--color-text-muted` | `#9aa3b2` | 说明、时间、来源 |
| `--color-text-placeholder` | `#6b7686` | 占位与禁用 |
| `--color-disabled-bg` | `#1a1e25` | 禁用态底色 |
| `--color-disabled-text` | `#5c6572` | 禁用态文字 |
| `--color-overlay` | `rgba(6,8,12,.62)` | 模态遮罩 |

### 3.2 主色（医院识别色深青）

| 令牌名 | 深色取值 | 浅色取值 | 用途 |
|---|---|---|---|
| `--color-primary` | `#35a9a2` | `#0f6e68` | 主按钮、选中态、关键数据 |
| `--color-primary-hover` | `#46bab3` | `#0c5c57` | 悬停 |
| `--color-primary-active` | `#2a8f89` | `#094b47` | 按下 |
| `--color-on-primary` | `#06201f` | `#ffffff` | 主色之上的文字 |
| `--color-primary-bg` | `rgba(53,169,162,.14)` | `rgba(15,110,104,.10)` | 选中行底色 |

> 主色**只**用于主按钮、选中态与关键数据，不给主色配大面积背景。

### 3.3 语义四色

状态色专用，不得挪用为装饰；**颜色不得单独承载含义**（WCAG 1.4.1）—— 状态必须同时带图标或文字。

| 语义 | 令牌名 | 深色取值 | 浅色取值 | 场景 | 同屏文字 |
|---|---|---|---|---|---|
| 成功 | `--color-success` | `#3fb950` | `#067647` | 已闭环、绑定成功、导出完成 | 须带 ✓ 图标或「已闭环」文字 |
| 警告 | `--color-warning` | `#d29922` | `#b54708` | 待人工确认、临界偏离 | 须带「待确认」文字 |
| 危险 | `--color-danger` | `#f0645a` | `#b42318` | 闲置命中、采集失败、必须处理 | 须带「闲置」「失败」文字 |
| 信息 | `--color-info` | `#58a6ff` | `#175cd3` | 数据不全、缺口提示、说明 | 须带「数据不全」文字 |

配套底色令牌：`--color-success-bg` / `--color-warning-bg` / `--color-danger-bg` / `--color-info-bg`（各主题独立取值）。

### 3.4 字体与字号

| 令牌名 | 取值 | 用途 |
|---|---|---|
| `--font-sans` | 中文系统栈（PingFang SC / HarmonyOS Sans SC / Source Han Sans SC / Microsoft YaHei） | 全站正文；**不联网加载字体**（院内网出不去） |
| `--font-mono` | `ui-monospace / SF Mono / Menlo / Consolas` | 仅证据行、规则原文、设备编码 |
| `--font-weight-regular / medium / semibold` | `400 / 500 / 600` | 700 以上在中文里会糊，不用 |

### 3.5 字号阶梯（基数 14）

| 令牌名 | 取值 | 等效 px | 用途 |
|---|---|---|---|
| `--text-2xs` | `0.6875rem` | 11 | 辅助标记、单位、轴标签 |
| `--text-xs` | `0.75rem` | 12 | 表头、辅助说明、标签 |
| `--text-sm` | `0.8125rem` | 13 | 表格正文、紧凑列表 |
| `--text-base` | `0.875rem` | 14 | 正文、表单、按钮 |
| `--text-lg` | `1rem` | 16 | 区块标题、强调正文 |
| `--text-xl` | `1.25rem` | 20 | 页面内小节标题 |
| `--text-2xl` | `1.625rem` | 26 | 页面主标题 |
| `--text-3xl` | `2rem` | 32 | 概览数字 |

行高：`--line-height-tight 1.25`（标题）/ `--line-height-base 1.5`（正文）/ `--line-height-table 1.35`（表格）/ `--line-height-figure 1.1`（数字卡片）。
数字对齐：所有数值列走 `.num`（`font-variant-numeric: tabular-nums` + 右对齐）。

### 3.6 间距、圆角、阴影、动效、层级

| 组 | 令牌 | 取值 |
|---|---|---|
| 间距（4 基数、8 主格） | `--space-1 … --space-10` | 4 / 8 / 12 / 16 / 20 / 24 / 32 / 40px |
| 布局 | `--layout-sidebar-width` / `--layout-content-max` / `--layout-drawer-width` / `--layout-tree-width` | 240px / 1280px / 420px / 240px（15rem） |
| 表格 | `--table-head-height` / `--table-row-height` / `--table-row-height-compact` / `--table-row-height-active` | 40 / 36 / 32 / 44px |
| 圆角 | `--radius-sm / md / lg / full` | 4 / 6 / 10 / 999px |
| 阴影（卡片 / 浮层 / 模态三级） | `--shadow-1 / --shadow-2 / --shadow-3` | 逐级加深，各主题独立取值 |
| 动效时长 | `--duration-120 / -180 / -240 / -320` | 120 / 180 / 240 / 320ms |
| 动效时长（加载呼吸） | `--duration-skeleton` | 1600ms（唯一允许的循环动效，降级时归零） |
| 缓动 | `--ease-enter / --ease-exit / --ease-move` | `cubic-bezier(.2,.8,.2,1)` / `cubic-bezier(.4,0,1,1)` / `ease-in-out` |
| 焦点 | `--color-ring` / `--focus-ring-width` / `--focus-ring-offset` | 各主题取值 / 2px / 2px |
| 层级 | `--z-drawer / --z-toast / --z-modal` | 40 / 50 / 60 |

---

## 四、动效只用在三处

| # | 处数 | 时长 | 缓动 | 实现 | 为什么 |
|---|---|---|---|---|---|
| 1 | 按钮按下 | 120ms | `--ease-move` | `transform: translateY(1px)` | 「按下去有反应」的最低成本实现 |
| 2 | 面板与浮层进出（证据抽屉 / 模态 / 提示条） | 240ms | `--ease-enter` / `--ease-exit` | 只动 `transform` 与 `opacity` | 抽屉是本产品的核心交互，需要让用户看清它从哪来 |
| 3 | 视图切换（换屏 / 换筛选后列表重排） | 320ms | `--ease-enter` | 列表淡入 | 换筛选条件后需要提示「内容换了」 |

**降级**：`@media (prefers-reduced-motion: reduce)` 命中时，`tokens.css` 把五个时长令牌（含 `--duration-skeleton`）全部置 `0ms`；`styles.css` 的降级块再把每一处 `transition` / `animation` 显式关掉 —— 令牌归零管的是「时长」，循环的那一处还要整个停掉，否则 `0ms × infinite` 变成空转。

**加载骨架的呼吸**：骨架行用一次 1.6s 的 `opacity` 脉冲（`1 → 0.45 → 1`）表示「正在取数」。它属于**状态指示**而非装饰动效 —— 只改 `opacity`、不循环位移、不掩盖真实等待；reduced-motion 命中时 `animation: none`，骨架退化为静态灰块。

**任务 48 收紧**：折叠箭头与排序箭头的旋转动画已下线（180ms 一档整体去掉）—— 状态变了、图标朝向变了，就够了，不需要转过去。折叠树展开、排序翻向改成立即生效。

**禁止**：无限循环装饰动效、动 `width` / `height` / `top` / `left`、用动效掩盖加载慢、每个元素都加动效。

**机检**：`internal/web/ui_polish_test.go` 的 `TestMotionBudgetThreePlaces` 逐处核时长令牌是否在预算内，`TestReducedMotionCoversEveryMotionSite` 核对降级块覆盖每一处动效 —— 以后新增动效而忘了写降级，自测立刻红。

---

## 四之二、七态齐备（任务 48 补）

七态指每个可交互元素与每块数据区在真实界面里都要能落到的状态。每一态都有一张**真实运行截图**（常驻服务真跑 + headless Chrome 真点真按，落 `docs/screenshots/`）。

| 态 | 落点 | 真实截图 | 怎么造出来的（可复现） |
|---|---|---|---|
| 默认 | `.btn` / `.data-table` 基座规则 | `state-default-1440.png` | 打开 `/hits` |
| 悬停 | `.data-table tbody tr:hover td` | `state-hover-1440.png` | 真鼠标停在第三行（`tools/shot.py --hover`），工具回读计算背景色自证 `#1f242c` 已生效 |
| 按下 | `.btn:active:not([disabled])` → `translateY(1px)` | `state-press-1440.png` | 真按住「确认派单」不松开（`--press`） |
| 焦点可见 | 全局 `:focus-visible` + `--color-ring` | `state-focus-1440.png` | 连按 10 次 Tab，焦点落在搜索框；输入框自身 `outline:none`，环画在外层 `.search-box:focus-within` 上（2px 蓝环，浏览器实跑回读 `box-shadow: rgb(88,166,255) 0px 0px 0px 2px`） |
| 禁用 | `.btn[disabled]` + `--color-disabled-*` | `state-disabled-1440.png` | 打开一条「未闲置」判定，「确认派单」禁用并写明原因「只有闲置嫌疑的建议才能派单」 |
| 加载 | `.sk` 骨架 + `--duration-skeleton` 呼吸 | `state-loading-1440.png` | 把 `/api/v1/*` 请求挂起不返回（`--pause-api`），界面停在骨架屏 |
| 空 | `[data-state="empty"]` + `.state-title` | `state-empty-1440.png` | 处置筛「已驳回」本期为空，空态给「看设备目录 / 重新取数」两个下一步动作 |
| 错 | `[data-state="error"]` + `.state-icon-danger` | `state-error-1440.png` | 把 `/api/v1/*` 请求掐掉（`--block-api`），界面给错误码与「重试」入口 |

**采集脚本**：`bash tools/capture-states.sh`（前置条件写在脚本注释里：先起 ITSM 协议替身，再起带规则集的常驻服务）。悬停 / 按下 / 焦点三个态用真实鼠标与键盘事件制造 —— 写脚本改 class 造出来的是假的。

**抽屉的焦点落点**：抽屉打开后焦点落在抽屉容器上（`tabindex="-1"`），所以容器本身要看得见焦点 —— 用内描边焦点环（`box-shadow: inset`），不挪动布局、也不把抽屉推出屏幕。

**焦点环的写法（任务 48 修正）**：焦点环统一 `box-shadow: 0 0 0 var(--focus-ring-width) var(--color-ring)` —— x / y / 模糊 / 扩张 / 颜色，**长度值最多四个**。原来搜索框与浏览树行写的是五个长度值（把 `--focus-ring-offset` 也当长度塞了进去），整条 `box-shadow` 声明被判为非法而**整条丢弃**：搜索框自身 `outline: none`、外层的环又画不出来 —— 焦点落上去时**一个可见焦点指示都没有**。`internal/web/ui_polish_test.go` 的 `TestFocusRingShadowIsValidCSS` 现在机械核对这件事：焦点环的长度值超过四个就判红。

### 响应式四档

| 视口 | 排布 | 截图 |
|---|---|---|
| 1440 | 侧边导航 + 主表 + 右侧证据抽屉三栏 | `responsive-1440.png` |
| 1024 | 抽屉不再与主表并排（并排会把主表挤到半屏），改为上下堆叠 | `responsive-1024.png` |
| 768 | 同上，导航横条、页头换行 | `responsive-768.png` |
| 390 | 表格自己在 `.table-scroll` 里横向滚（`min-width: 44rem`），**页面本身不产生横向滚动** | `responsive-390.png` |

**塌没塌怎么判**：采集工具每次截图都回读 `document.documentElement.scrollWidth` 与 `window.innerWidth`，两者相等即页面级无横向溢出。390 档实测 `scrollW=390 / innerW=390`。

**导航收纳**：1080 以下左侧导航改成横向可滚动条（`overflow-x: auto`），标题行收起；抽屉改为 `position: static` 沉到主表下方，不再遮挡表格。

---

## 五、六项 UI 决策的落地写法

| 决策 | 选型 | 本轮的落地 |
|---|---|---|
| 一 · 渲染栈 | 本地 Web 工作台（Go `net/http` + `embed` + 原生 HTML/CSS/JS + SSE） | 静态资源在 `web/static/`，`tokens.css` 与 `styles.css` 由二进制内嵌；零构建、零 npm、零 CDN |
| 二 · 组件与样式方案 | 原生元素 + 自建令牌层，不引组件库 | 令牌真源 `design-system/tokens.css`；样式层 `web/static/styles.css` 只写 `var(--token)` |
| 三 · 图标与字体 | Lucide 本地 SVG sprite，emoji 一律不作图标 | `web/static/icons/lucide.svg`（任务 3 已落地），页面用 `<svg class="icon"><use href="/static/icons/lucide.svg#i-xxx"/></svg>` 引用；中文系统栈 + 等宽数字 |
| 四 · 动效 | 四档时长，仅三处使用，reduced-motion 降级 | 见上节；令牌在 `tokens.css`，降级块同文件 |
| 五 · 数据可视化 | 不引图表库，手写 SVG 迷你走势 | 表格为主：粘性表头、数值右对齐 + `tabular-nums`、>200 行分页、状态色须同时带文字 |
| 六 · 视觉验收 | headless Chrome 真跑截图（`tools/shot.py` 走 CDP，SSE 长连接下也能截），四视口 + 七态 | 1440 / 1024 / 768 / 390 四档 + 七态各一张（`docs/screenshots/state-*.png`、`responsive-*.png`）；采集脚本 `bash tools/capture-states.sh`；机检 `python3 ../cf_ui_ref.py --audit .` + `go test ./internal/web/`（七态 / 四档 / 动效预算 / 令牌化） |

---

## 六、相对生成器选型包的改写说明

`design-system/default/MASTER.md` 是生成器的原始风格简报（query: `observability dashboard dense table monitoring`）。按 `uis/UI_BASELINE.md` 改写了以下四处，**以本文件与 `tokens.css` 为准**：

| 项 | 生成器原始值 | 改写后 | 依据 |
|---|---|---|---|
| 主色 | `#16A34A`（运营绿） | `#35a9a2` / 浅色 `#0f6e68`（医院识别色深青） | 基线第四节：主色取机构识别色，深青或深蓝 |
| 字体 | Fira Code + Fira Sans（需联网加载） | 中文系统栈 + 等宽栈，零外部字体 | 基线第二节：院内网通常出不去；`docs/ui-stack.md` 决策三 |
| 令牌组 | 仅 color / font / space | 补齐 radius / shadow / duration / easing / ring / 层级 / 布局尺寸 | 基线第一、五、六节 |
| 主题 | 单套深色 | 深色默认 + 浅色**独立**令牌组（非反相计算） | 基线第四节：深色模式必须走独立令牌 |

---

## 七、对比度实测（WCAG 2.2）

对两套主题逐色算过，脚本可复算（`python3` 计算相对亮度与对比度）：

| 前景 | 深色主题 | 浅色主题 | 要求 | 结论 |
|---|---|---|---|---|
| 主文字 `--color-text` | 15.54:1 | 15.60:1 | ≥4.5 | 通过 |
| 次文字 `--color-text-muted` | 7.43:1 | 5.51:1 | ≥4.5 | 通过 |
| 主色 `--color-primary` | 6.61:1 | 5.72:1 | ≥4.5 | 通过 |
| 成功 `--color-success` | 7.44:1 | 5.35:1 | ≥4.5 | 通过 |
| 警告 `--color-warning` | 7.49:1 | 5.10:1 | ≥4.5 | 通过 |
| 危险 `--color-danger` | 6.01:1 | 6.18:1 | ≥4.5 | 通过 |
| 信息 `--color-info` | 7.48:1 | 5.63:1 | ≥4.5 | 通过 |
| 焦点环 `--color-ring` | 7.48:1 | 5.63:1 | ≥3（WCAG 2.4.7 / 1.4.11） | 通过 |
| 主色之上的文字 `--color-on-primary` | 5.95:1 | 6.09:1 | ≥4.5 | 通过 |
| 输入框描边 `--color-border-strong` | 3.19:1 | 3.14:1 | ≥3（WCAG 1.4.11 有意义边界） | 通过 |

**两处低于 4.5:1，说明如下（不隐瞒）**：
- `--color-text-placeholder`（深色 4.10:1 / 浅色 2.44:1）—— 基线第四节规定该值**仅**用于 placeholder 与禁用态；placeholder 不承载必备内容，WCAG 1.4.3 不适用，取值与基线给定的 `#98A2AC` 一致。
- `--color-border`（1.23:1 / 1.24:1）—— 装饰性分隔线，不承担「识别界面组件」的功能；需要承担该功能的输入框描边一律走 `--color-border-strong`（已按 3:1 校准）。

---

## 八、验收自查

| 项 | 判定方式 | 期望 |
|---|---|---|
| 令牌先行 | `grep -n "#[0-9a-fA-F]\{6\}" web/static/styles.css` | 0 处裸色值 |
| 字号用 rem | `grep -n "font-size:.*px" web/static/styles.css design-system/tokens.css` | 0 处 |
| 焦点可见 | `grep -n "focus-visible" web/static/styles.css` | 命中；`outline: none` 的四处（搜索框 / 浏览树行 / 树标签按钮 / 抽屉容器）各自另有替代焦点指示 |
| 焦点环写法合法 | `go test ./internal/web/ -run TestFocusRingShadowIsValidCSS` | 通过（长度值 ≤ 4；超了会判红） |
| 动效降级 | `grep -n "prefers-reduced-motion" design-system/tokens.css web/static/styles.css` | 两处都命中：令牌五档时长归零 + 样式层逐处关停 |
| 数字对齐 | `grep -n "tabular-nums" web/static/styles.css` | 命中 |
| emoji 当图标 | `python3 ../cf_ui_ref.py --audit .` | 0 处 |
| 界面机检 | `python3 ../cf_ui_ref.py --audit .` | 0 error |
| **七态 / 四档 / 动效预算 / 令牌化（任务 48 补）** | `go test ./internal/web/ -run "TestSevenStates\|TestResponsive\|TestMotionBudget\|TestReducedMotion\|TestNoBare\|TestFocus\|TestEveryFocusable\|TestNoEmoji\|TestIcons\|TestDrawerDoes\|TestDisabledState"` | 全绿（13 个测试函数） |
| 七态截图可复现 | `bash tools/capture-states.sh` | 落 8 张七态截图 + 4 张四档截图 |
| 页面不塌 | 采集工具回读 `scrollWidth` vs `innerWidth` | 四档均相等（390 档 `390/390`） |
