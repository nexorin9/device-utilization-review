# UI 技术选型（Phase 2 研究产出 · 医学装备科设备使用强度判定系统）

> **产品**：医学装备科设备使用强度判定系统（`device-utilization-review`）
> **交付形态（编排层锁定）**：常驻服务 + 实时界面 —— Go 常驻进程，浏览器打开即用，数据到达即刷新
> **骨架来源**：`python cf_ui_ref.py --brief "医院医学装备科设备使用强度监控工作台：多源设备流水接入、设备台账实体绑定、使用强度偏离告警、证据行右栏抽屉、SSE 实时刷新" --stack web --out .`
> **硬约束**：`uis/UI_BASELINE.md`（令牌先行 · 一屏一个主角 · 七态齐备）
> **状态**：六项决策已填实；令牌文件路径已写死，可直接进入 Phase 3 Task 2（生成 `design-system/` 与 `tokens.css`）。

---

## 场景

- **用户与岗位**：医学装备科设备管理员（主办，1–2 人）；设备科主管（复核规则与阈值）；临床科室设备联络员（3–5 人，回执）。
- **使用设备与屏幕**：院内办公 PC，1920×1080 主用；副屏或笔记本 1440×900；偶发 1366×768。浏览器为院内统一 Chrome / Edge。**不触打印驱动、不触串口**。
- **单屏信息量**：主屏为「偏离榜」表格，约 12 列 × 30 行可见；右栏证据抽屉摊开 6–8 行原始流水（等宽）；左栏设备目录 20–40 项。
- **使用时长与频次**：工作日全天常驻看屏（≥ 4 小时/天）；周频集中出清单，月频出正式材料 → **需要长时间盯屏的高密度深色界面**，也**需要浅色模式**（月度清单导出前给科长/院领导看时用）。
- **不做**：移动端优先（390 视口只保证不塌，不做移动优先布局）、大屏 3D、驾驶舱。

---

## 决策一：渲染栈

- **选定**：**本地 Web 工作台** —— Go `net/http` + `embed` 内嵌静态前端（原生 HTML / CSS / 少量原生 JS）+ **SSE**（`text/event-stream`）推流。单二进制部署，无构建步骤、无 npm、无 CDN。
- **备选与否决理由**：
  - **PySide6 / Qt**：否决。院内机器 GPU 与 Qt 运行环境差异大；更重要的是 Qt 默认样式是「像半成品」的最大来源，改 QSS 的成本高于写 HTML；本产品无串口 / 打印驱动深交互，不满足选 Qt 的前提。
  - **Electron**：否决。安装体积与内存占用对院内老终端不友好，且需要三套进程管理。
  - **纯 CLI**：否决。编排层锁定「必须有一屏是给人实时看的」，且产品存在多角色（管理员 → 主管 → 科室回执）的确认动线，终端输出承载不了。
  - **Vue / React + Tailwind / Ant Design 等**：否决。重型 UI 框架的默认皮肤恰是模板感的来源；且需要构建链与 node_modules，与「单二进制内嵌」冲突。
- **与院内环境的约束**：内网不出网 → **零外部字体、零 CDN、图标本地 vendored**；服务默认只监听 `127.0.0.1`，对外暴露由院内反向代理与等保策略决定；`/healthz`、`/metrics` 供院内监控采集。

---

## 决策二：组件与样式方案

- **选定**：**原生 HTML 元素 + 自建令牌层**（CSS 自定义属性）。表格、抽屉、按钮、标签、空态全部手写，不引组件库、不引 CSS 框架。
- **为什么不引重型 UI 框架**：Ant Design / Element Plus / Naive UI 的默认皮肤与圆角、阴影、密度是「一眼 demo」的主要来源；一旦引入，其设计语言会反过来绑架令牌层，最终出现「令牌是自定义的、控件是别人的」两套视觉系统。原生方案下每个控件的七态都由我们自己控制，反而可控。
- **令牌文件路径**：**`<项目根>/design-system/tokens.css`**（Phase 3 Task 2 由 `python cf_ui_ref.py --design-system -p "医学装备科设备使用强度判定系统" --query "hospital medical equipment utilization monitoring dashboard evidence drawer dark dense table" --stack web --out <项目根>` 生成后，按 `uis/UI_BASELINE.md` 第二 / 三 / 四 / 六节改写）。
- **主题结构（双主题，遵守「深色模式必须走独立令牌」）**：
  - `:root` = **深色（默认）**：底 `#0f1115`、面板 `#171a21`、分隔线 `#262b36`、主文本 `#e6e9ef`、次文本 `#9aa3b2`。
  - `[data-theme="light"]` = **浅色（独立令牌组，非反相计算）**：按 `uis/UI_BASELINE.md` 第四节：页面背景 `#F7F8F8`、卡片 `#FFFFFF`、分隔线 `#E3E7EA`、主文字 `#1A1F24`、次文字 `#5B6670`。
  - 两套主题**共用**间距、字号、圆角、阴影、动效令牌；语义四色在两套主题下各自取值。
- **令牌清单**（只列键，值由 Task 2 生成后按基线改写）：`--color-bg` `--color-surface` `--color-border` `--color-text` `--color-text-muted` `--color-text-placeholder` `--color-primary` `--color-danger` `--color-warning` `--color-success` `--color-info` `--color-ring` `--space-1..10` `--text-2xs..3xl` `--radius-sm/md/lg` `--shadow-1/2` `--duration-120/180/240/320` `--font-sans` `--font-mono`。
- **纪律**：代码中除 `0` / `1px` / `100%` 外**不得出现裸色值、裸字号、裸间距**；出现即视为不合格。

---

## 决策三：图标与字体

- **图标库**：**Lucide**（MIT）。**本地 vendored**：构建期把所需图标抽成一个 SVG sprite（`<项目根>/web/static/icons/lucide-sprite.svg`），页面用 `<use href="#icon-xxx">` 引用，**内网零请求**。**emoji 一律不得作图标**（这是「像 demo」的最强信号）。图标尺寸跟字号走（14 / 16 / 20），图标与文字并排留 4px。
- **字体栈**（`uis/UI_BASELINE.md` 第二节，不联网加载中文字体）：
  - `--font-sans: -apple-system, BlinkMacSystemFont, "PingFang SC", "HarmonyOS Sans SC", "Source Han Sans SC", "Microsoft YaHei", system-ui, sans-serif;`
  - `--font-mono: ui-monospace, "SF Mono", Menlo, Consolas, monospace;`（仅证据行与规则原文用）
- **数字对齐**：**所有数值列**（日均使用量、同期基线、偏离比例、剩余天数、拒收计数、队列水位）一律 `font-variant-numeric: tabular-nums`；概览大数字同样使用。
- **字号阶梯**（基线，基数 14）：11 / 12 / 13 / 14 / 16 / 20 / 26 / 32px；Web 端 `font-size` **一律用 rem**，正文不小于 12px。

---

## 决策四：动效

- **时长令牌**：`--duration-120` / `-180` / `-240` / `-320`，缓动 `power1.out` / `power2.out`。
- **用在哪三处（仅此三处）**：
  1. **120ms** —— 按钮按下位移 `translateY(1px)` + 阴影收紧（"按下去有反应"的最低成本实现）。
  2. **240ms** —— 证据抽屉从右滑入 / 滑出（`transform` + `opacity`）。
  3. **320ms** —— 路由 / 筛选条件切换后的列表重排淡入。
- **reduced-motion 降级**：`@media (prefers-reduced-motion: reduce)` 下三处全部置 `0ms` 并去掉 `transform`（保留状态变化本身，只去掉位移）。
- **禁止**：无限循环装饰动效、动 `width` / `height` / `top` / `left`（只动 `transform` 与 `opacity`）、用动效掩盖加载慢。

---

## 决策五：数据可视化

- **图表库**：**不引图表库**。本产品的可视化需求是「每行一个偏离值 + 一条迷你走势」，≤ 30 个数据点，**手写 SVG polyline** 足够；引入 uPlot / ECharts 会带来样式失控与体积。
- **表格实现（核查主界面）**：
  - 粘性表头（`position: sticky`，表头高 40px），数据行高 36px；
  - 数值列右对齐 + `tabular-nums`；设备编码与科室用等宽或半等宽以利扫读；
  - 行悬停高亮（`--color-surface-hover`）；命中行左侧 3px 语义色条（danger / warning），**且同时带文字标签**（WCAG 1.4.1：颜色不得单独承载含义）；
  - > 200 行分页（每页 50，默认按偏离幅度降序）；筛选条件（科室 / 类别 / 状态 / 规则）走 URL query，可分享给主管；
  - 导出 CSV / XLSX（带证据引用列）。
- **空态与错态文案**（写人话，给下一步动作）：
  - 空态（还没接入流水）：「还没有接入设备流水。先到『接入』页配置采集接口或投递目录，水位条变绿后这里会自动出结果。」+ 直达按钮「去配置接入」。
  - 空态（接入了但无命中）：「本轮没有低于基线的设备。规则：<规则名> · 基线：<算法> · 窗口：30 天 · 阈值：70%。」+ 「调规则」入口。
  - 错态（adapter 失败）：「采集接口 401：token 过期（环境变量 `DEVICE_GATEWAY_TOKEN`）。已暂停该来源的判定，其余来源不受影响。」+ 「重试」+ 「看错误明细」。
  - 错态（数据不全）：「<某设备> 近 3 天流水缺失（该来源 12:05 起报错），本期不出闲置结论。」—— **缺口期间只出缺口提示，不出判定**。
  - 加载态：表格区显示骨架行 + 顶部「评估周期 60s · 下一轮 00:42」；**不用动效掩盖加载**。

---

## 决策六：视觉验收方式

- **截图工具**：headless Chrome CLI（`chrome --headless --screenshot=... --window-size=W,H <url>`），不依赖 MCP / Playwright；服务以 `go run ./cmd/...` 起在 `127.0.0.1:8420`，用带种子数据的本地库启动，截完再清理运行时数据。
- **视口清单**：**1440 / 1024 / 768 / 390**（1440 为主验收宽度；768 验证两栏塌为一栏；390 只保证不横向溢出）。
- **必备状态截图（≥4 张，落到 `docs/screenshots/`）**：**主屏满数据 / 空态 / 错态 / 加载态**，另加 1440 / 1024 / 768 三档宽度；证据抽屉展开态单独一张。
- **机检**：`python cf_ui_ref.py --audit <项目根>` 必须 **0 error**（裸色值 / 裸字号 / emoji 图标 / 缺 `focus-visible` / 缺 reduced-motion 均会被判 error）。
- **评审依据**：`uis/oil-ui/references/visual-review.md`（先删减、锁主角与主动作）；逐条对照 `uis/UI_BASELINE.md` 第九节验收清单。
- **诚实标注**：README「概念 / 实测对照」小节须写明哪一侧是 Phase 1 视觉目标卡、哪一侧是真实运行截图，**不得声称两者完全一致**。

---

## 依据

- **参考仓库与条目（逐条 `uis/...` 路径）**：
  - `uis/UI_BASELINE.md` —— 第一节三条不可谈判（令牌先行 / 一屏一个主角 / 七态齐备）、第二节字体与字号阶梯、第三节 4/8 栅格与表格规格、第四节中性色与语义四色、第五节按钮与表格规范（粘性表头、tabular-nums、图标库、禁 emoji）、第六节动效四档、第七节数据可视化、第九节验收清单。**本文件全部决策以此为硬约束。**
  - `uis/modern-web-guidance/skills/modern-web-guidance/guides/visual-design/typography.md` —— 字号与数字对齐。
  - `uis/material-web/tokens/`、`uis/material-web/typography/` —— 4dp 栅格与 Material 3 字号阶梯。
  - `uis/ant-design/DESIGN.md` —— 中文后台界面的字号（12/14/16/20/24/30/38）与表格密度参照。
  - `uis/IBM-carbon/` —— 2x Grid 与数据密度参照。
  - `uis/oil-ui/references/design-direction.md`、`uis/oil-ui/references/visual-review.md` —— 「先删减、锁定主角与主动作」与视觉评审协议。
  - `uis/huashu-design/` —— 风格库与批评清单（**禁区**：不整篇读 `design-styles.md`，按关键词检索章节）。
  - `uis/vue-vben-admin/` —— 中文中后台同构布局与信息密度参考（**禁区**：不搬 Vue 生态与权限框架）。
- **选型包产出命令（Phase 3 须真的跑）**：
  ```bash
  # 1) 选型包（本轮已跑）
  python cf_ui_ref.py --brief "医院医学装备科设备使用强度监控工作台：多源设备流水接入、设备台账实体绑定、使用强度偏离告警、证据行右栏抽屉、SSE 实时刷新" --stack web --out .
  # 2) 令牌与设计系统（Phase 3 Task 2 执行）
  python cf_ui_ref.py --design-system -p "医学装备科设备使用强度判定系统" --query "hospital medical equipment utilization monitoring dashboard evidence drawer dark dense table" --stack web --out <项目根>
  ```
- **与 `uis/UI_BASELINE.md` 的偏离项及理由**：
  | 偏离 | 理由 |
  |---|---|
  | **深色为默认主题**（基线默认浅色） | 本产品是长时间盯屏的核查工作台（≥ 4 小时/天），深色降低疲劳；且这是 Phase 1 视觉目标卡锚定的参照（"像 Prometheus / Grafana 那样克制的深色监控台"）。**按基线要求，深色实现为独立令牌组，并另备一套浅色令牌（`[data-theme="light"]`），非反相计算。** |
  | 语义四色取值与基线不同 | 基线浅色组为 `#B42318` / `#B54708` / `#067647` / `#175CD3`；深色组按同样的**语义**重新取值（danger `#f85149` / warning `#d29922` / success `#3fb950` / info `#58a6ff`），并在 Task 2 生成后实测对比度（正文 ≥ 4.5:1，18px 以上文字与图形 ≥ 3:1）。**语义位不挪作装饰色。** |
  | 不引图表库 | 基线第七节允许图表库，但本产品可视需求仅「每行一条 ≤30 点迷你走势」，手写 SVG polyline 更可控且零依赖；表格为核查主界面。 |
- **Phase 3 承接点**：Task 2 = 生成 `design-system/` 与 `tokens.css` 并按本文件改写 + 产出 `docs/DESIGN.md`；Task 3 = 用令牌搭主屏灰度骨架（七态齐备，不接业务逻辑）。两任务位置固定在第 2 / 第 3 位（编排层 `--max-tasks-per-round 1` 的硬要求）。
