package benchmark

// 报告渲染：reports/benchmark.md 与配套 CSV。
//
// 报告要回答三个问题，每个都得能用数字回答：
//
//	① 快多少        —— 人工拼表 vs 本产品的耗时对比
//	② 准不准        —— 相对基准集真值的误报 / 漏报
//	③ 差在哪几台    —— 逐台差异清单，每条写清差在哪个能力上
//
// 口径、假设、参数全部写在报告里，读者不需要回头翻代码就知道这些数字
// 是在什么前提下测出来的。

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ReportInput 渲染报告需要的全部输入。
type ReportInput struct {
	// Samples 基准集目录。
	Samples string
	// TruthFile 真值标签文件路径。
	TruthFile string
	// ManualOpts 人工基线口径参数。
	ManualOpts ManualOptions
	// ProductOpts 本产品判定参数。
	ProductOpts ProductOptions
	// Comparison 三方对照结果。
	Comparison *Comparison
	// Timing 三种耗时对照。
	Timing TimingComparison
	// Sensitivity 耗时假设的敏感度分析。
	Sensitivity []SensitivityPoint
	// BaselineArm 换基线算法重算的结果（可为 nil）。
	BaselineArm *BaselineArmResult
	// Rerun 改阈值重算的结果（可为 nil）。
	Rerun *ProductResult
	// Corpus 基准集概况（设备台数、档位分布）。
	Corpus *Corpus
	// GeneratedAt 生成时刻（只写在报告抬头，不进 CSV —— CSV 要逐字节可复现）。
	GeneratedAt time.Time
}

// RenderReport 渲染 benchmark 报告正文。
func RenderReport(in ReportInput) string {
	cmp := in.Comparison
	var b strings.Builder

	b.WriteString("# 设备使用强度判定 · 人工拼表 vs 本产品 对照报告\n\n")
	b.WriteString("> 同一批设备流水上，把「设备科现在的 Excel 拼表」与「本产品的判定主路径」各跑一遍，\n")
	b.WriteString("> 比耗时、比识别出的设备数、比误报漏报差在哪几台。\n\n")
	b.WriteString(fmt.Sprintf("- 基准集目录：`%s`\n", in.Samples))
	b.WriteString(fmt.Sprintf("- 真值标签：`%s`\n", in.TruthFile))
	b.WriteString(fmt.Sprintf("- 近期窗口：%s ~ %s（%d 天），基线窗口与之等长、紧邻\n",
		cmp.Manual.WindowStart, cmp.Manual.WindowEnd, in.ProductOpts.WindowDays))
	b.WriteString(fmt.Sprintf("- 闲置阈值：%.2f（近期日均 < 基线 × 阈值 判闲置）\n", in.ProductOpts.Threshold))
	b.WriteString(fmt.Sprintf("- 完备度口径：近期窗口至少 %d 天有效流水，否则判数据不全不出闲置结论\n",
		in.ProductOpts.MinCoverageDays))
	b.WriteString(fmt.Sprintf("- 观察期：%d 天（新装未满不进闲置判定）\n", in.ProductOpts.ObservationDays))
	b.WriteString(fmt.Sprintf("- 生成时刻：%s\n\n", in.GeneratedAt.Format("2006-01-02 15:04:05")))

	// ── 一、结论摘要 ────────────────────────────────────────────────
	b.WriteString("## 一、结论摘要\n\n")
	b.WriteString("| 口径 | 耗时 | 说明 |\n|------|------|------|\n")
	b.WriteString(fmt.Sprintf("| 人工拼表（现有做法） | %s | 成本模型推算值，参数见第三节 |\n",
		FormatDuration(in.Timing.ManualSeconds)))
	b.WriteString(fmt.Sprintf("| 本产品首次判定 | %s | 本机实测（墙钟），含接入归一 / 实体键绑定 / 排除态 / 规则评估与证据生成 |\n",
		FormatDuration(in.Timing.ProductSeconds)))
	b.WriteString(fmt.Sprintf("| 人工口径变更后重做 | %s | 阈值或基线算法一改，整表重做（保守上界） |\n",
		FormatDuration(in.Timing.ManualRerunSeconds)))
	b.WriteString(fmt.Sprintf("| 本产品改阈值后重算 | %s | 本机实测，重跑同一条判定链路 |\n",
		FormatDuration(in.Timing.ProductRerunSeconds)))
	if in.BaselineArm != nil {
		b.WriteString(fmt.Sprintf("| 本产品换基线算法后重算 | %s | 本机实测（三基线横向对照） |\n",
			FormatDuration(in.Timing.ProductBaselineRerunSeconds)))
	}
	b.WriteString("\n")
	if in.Timing.Compression > 0 {
		b.WriteString(fmt.Sprintf("**压缩倍数：人工拼表 ÷ 本产品判定 = %s**（耗时口径：%s → %s）。\n\n",
			FormatRatio(in.Timing.Compression), FormatDuration(in.Timing.ManualSeconds), FormatDuration(in.Timing.ProductSeconds)))
	}
	if in.Timing.RerunCompression > 0 {
		b.WriteString(fmt.Sprintf("**口径变更重算：人工 %s 慢于本产品**（%s → %s）。\n\n",
			FormatRatio(in.Timing.RerunCompression), FormatDuration(in.Timing.ManualRerunSeconds),
			FormatDuration(in.Timing.ProductRerunSeconds)))
	}
	b.WriteString(fmt.Sprintf("- 识别差异：人工多报闲置 **%d 台**，本产品多报闲置 **%d 台**，两侧都报 **%d 台**\n",
		len(cmp.ManualOnlyIdle), len(cmp.ProductOnlyIdle), len(cmp.BothIdle)))
	b.WriteString(fmt.Sprintf("- 相对基准集真值：人工误报 **%d 台** / 漏报 **%d 台**；本产品误报 **%d 台** / 漏报 **%d 台**\n",
		len(cmp.ManualFP), len(cmp.ManualFN), len(cmp.ProductFP), len(cmp.ProductFN)))
	b.WriteString(fmt.Sprintf("- 人工判不出 **%d 台**（编号对不上台账 / 没有上一段可比）；本产品未出结论 **%d 台**（数据不全 / 排除态 / 未绑定）\n\n",
		cmp.ManualUnresolved, cmp.ProductUnresolved))

	// ── 二、样例来源与对照口径 ──────────────────────────────────────
	b.WriteString("## 二、样例来源与对照口径\n\n")
	if in.Corpus != nil {
		byTier := map[Tier]int{}
		for _, d := range in.Corpus.Devices {
			byTier[d.Tier]++
		}
		b.WriteString(fmt.Sprintf("基准集共 **%d 台设备**、**%d 行流水**（另掺 %d 条脏行），评估时点 %s。档位分布：\n\n",
			len(in.Corpus.Devices), in.Corpus.Rows, in.Corpus.DirtyRows,
			in.Corpus.End.Format("2006-01-02")))
		b.WriteString("| 档位 | 台数 | 说明 |\n|------|------|------|\n")
		tierDesc := []struct {
			t Tier
			d string
		}{
			{TierHigh, "高频：近期日均约为基线的 1.4–1.8 倍"},
			{TierMid, "中频：近期日均约为基线的 0.55–0.85 倍"},
			{TierLow, "低频：近期日均约为基线的 0.05–0.20 倍"},
			{TierBorderline, "边界档：贴着阈值线，结论本就取决于口径"},
			{TierRepair, "返修停机：低使用量，但按 R6 应当排除"},
			{TierSeasonal, "季节性停用：低使用量，但按 R6 应当排除"},
			{TierNew, "新装未满观察期：低使用量，但按 R6 应当排除"},
			{TierGap, "采集缺口：近期窗口只有零星几天有流水，按 R7 应当弃判"},
			{TierAliasDrift, "台账别名写法与厂商编号不一致：按字面查表对不上"},
			{TierUnbound, "台账查无此机：谁都判不了"},
		}
		for _, t := range tierDesc {
			b.WriteString(fmt.Sprintf("| %s | %d | %s |\n", t.t, byTier[t.t], t.d))
		}
		b.WriteString("\n")
	}
	b.WriteString("**真值怎么来的**：每台设备的使用量按档位直接生成，真值标签写的是「按构造它应该是什么」，\n")
	b.WriteString("不是拿判定引擎算一遍再抄回去 —— 那是自己给自己判卷。边界档单列，既不记误报也不记漏报。\n\n")
	b.WriteString("**基准集的定位**：只用于计时与识别能力对照，**不参与通过判定**。\n")
	b.WriteString("参与通过判定的是 `tests/gold/` 的 80 例人工标注用例集（precision / recall / 拒判率走那里）。\n\n")
	b.WriteString("**两个参照系**：① 对**真值** —— 看谁判错了（误报 / 漏报）；② 对**人工判定** —— 看两侧识别能力\n")
	b.WriteString("差在哪台设备、差在哪个能力上。混成一个数字就会把「谁错了」与「谁多做了事」搅在一起。\n\n")

	// ── 三、人工基线口径与耗时模型 ──────────────────────────────────
	b.WriteString("## 三、人工基线：现有做法与耗时模型\n\n")
	b.WriteString("人工基线模拟的是**设备科现在的做法**，不是理想做法。八步：\n\n")
	b.WriteString("| 步骤 | 人工做法 | 耗时归属 |\n|------|----------|----------|\n")
	b.WriteString("| S1 | 按设备编号在流水表里筛选，定位本台设备的行区间 | 每台固定 |\n")
	b.WriteString("| S2 | 逐行核对日期与数量，把异常行剔掉 | 每行 |\n")
	b.WriteString("| S3 | 汇总近 30 天用量，除以 30 得近期日均 | 每台固定 |\n")
	b.WriteString("| S4 | 汇总上 30 天用量，除以 30 得基线日均 | 每台固定 |\n")
	b.WriteString("| S5 | 近期日均与「基线 × 阈值」比较，打标 | 每台固定 |\n")
	b.WriteString("| S6 | 与台账表比设备编号，对不上就人工查型号、科室、UDI | 每台固定 + 对不上时加计 |\n")
	b.WriteString("| S7 | 写进《设备使用情况与闲置设备清单》草表 | 每台固定 |\n")
	b.WriteString("| S8 | 口径一改（阈值或基线算法），整表重做一遍 | 全量重做系数 |\n\n")
	b.WriteString("**耗时模型参数（假设值，可覆盖）**：\n\n")
	b.WriteString("| 参数 | 取值 | 说明 |\n|------|------|------|\n")
	b.WriteString(fmt.Sprintf("| 每台设备固定开销 | %.0f 秒 | 筛选定位 + 两次透视汇总 + 阈值比较 + 填清单 |\n",
		in.ManualOpts.Cost.SecondsPerDevice))
	b.WriteString(fmt.Sprintf("| 每行核对开销 | %.2f 秒 | 读一行日期、读一行数量、心里比一次异常 |\n",
		in.ManualOpts.Cost.SecondsPerRow))
	b.WriteString(fmt.Sprintf("| 编号对不上台账 | %.0f 秒 | 翻台账表 + 按型号科室找候选 + 比注册证号与 UDI |\n",
		in.ManualOpts.Cost.SecondsPerUnresolved))
	b.WriteString(fmt.Sprintf("| 查数据完备度（每台） | %.0f 秒 | 数一遍近期窗口有多少天有流水，并跟设备侧应有台次对账 |\n",
		in.ManualOpts.Cost.SecondsPerCompletenessCheck))
	b.WriteString(fmt.Sprintf("| 查台账状态（每台） | %.0f 秒 | 翻台账表看这台是返修、调拨还是在用 |\n",
		in.ManualOpts.Cost.SecondsPerStatusCheck))
	b.WriteString(fmt.Sprintf("| 算新装观察期（每台） | %.0f 秒 | 拿装入日期与评估时点做日期差 |\n",
		in.ManualOpts.Cost.SecondsPerObservationCheck))
	b.WriteString(fmt.Sprintf("| 口径变更整表重做系数 | %.2f | 1.0 = 全量重做（保守上界） |\n\n", in.ManualOpts.Cost.RerunFactor))
	b.WriteString("> 这三个数值是**假设值**，不是现场实测工时 —— 报告里的每个耗时数字都随它们走，\n")
	b.WriteString("> 设备科若给出不同经验值，改参数重跑即可（见第九节敏感度分析）。\n\n")
	b.WriteString("**现有做法不做的三件事**（也就是本产品多出来的能力）：\n\n")
	b.WriteString("| 事项 | 现有做法 | 为什么现有做法做不到 |\n|------|----------|--------------------|\n")
	b.WriteString("| 数据完备度 | 不查 | 从流水导出里看不出「应该有却没有」，除非另有一份设备侧应有台次 |\n")
	b.WriteString("| 台账状态排除态 | 不按状态过滤 | 台账状态字段常年不更新（返修、调拨常挂着旧值）——**此条为假设，须由设备科确认** |\n")
	b.WriteString("| 新装观察期 | 不算 | 观察期要与评估时点做日期差，现有流程里没有「评估时点」这个概念 |\n\n")

	// ── 四、耗时明细 ────────────────────────────────────────────────
	b.WriteString("## 四、耗时明细\n\n")
	b.WriteString("### 本产品首次判定（分段实测）\n\n")
	b.WriteString("| 阶段 | 耗时 | 这一段在做什么 |\n|------|------|----------------|\n")
	if p := cmp.Product; p != nil {
		b.WriteString(fmt.Sprintf("| 接入与归一 | %s | 读文件、解码（UTF-8 / GB18030）、归一列名、脏行计数 |\n", FormatMillis(p.Timing.Ingest)))
		b.WriteString(fmt.Sprintf("| 实体键绑定 | %s | 厂商编号 → 台账资产编号；命中 0 条拒收、命中 ≥2 条进歧义队列 |\n", FormatMillis(p.Timing.Bind)))
		b.WriteString(fmt.Sprintf("| 排除态（R6） | %s | 调拨在途 / 返修停机 / 季节性停用 / 观察期未满 |\n", FormatMillis(p.Timing.Exclude)))
		b.WriteString(fmt.Sprintf("| 规则评估与证据生成 | %s | 窗口函数 + 基线 + 阈值比较 + 证据链回指原始流水行 |\n", FormatMillis(p.Timing.Evaluate)))
		b.WriteString(fmt.Sprintf("| **合计** | **%s** | %d 行流水 → %d 台设备判定 |\n", FormatMillis(p.Timing.Total), p.RawRows, p.Devices))
	}
	b.WriteString("\n### 人工拼表（模型推算）\n\n")
	b.WriteString("| 组成 | 台数 / 行数 | 耗时 |\n|------|------------|------|\n")
	b.WriteString(fmt.Sprintf("| 每台固定开销 | %d 台 | %s |\n", len(cmp.Manual.Devices),
		FormatDuration(in.ManualOpts.Cost.SecondsPerDevice*float64(len(cmp.Manual.Devices)))))
	b.WriteString(fmt.Sprintf("| 逐行核对 | %d 行 | %s |\n", cmp.Manual.TotalRows,
		FormatDuration(in.ManualOpts.Cost.SecondsPerRow*float64(cmp.Manual.TotalRows))))
	b.WriteString(fmt.Sprintf("| 编号对不上台账 | %d 台 | %s |\n", cmp.ManualUnresolved,
		FormatDuration(in.ManualOpts.Cost.SecondsPerUnresolved*float64(cmp.ManualUnresolved))))
	b.WriteString(fmt.Sprintf("| **合计** | | **%s** |\n\n", FormatDuration(cmp.Manual.TotalSeconds)))

	// ── 五、识别差异 ────────────────────────────────────────────────
	b.WriteString("## 五、识别设备数差异\n\n")
	b.WriteString("| 类别 | 台数 | 说明 |\n|------|------|------|\n")
	b.WriteString(fmt.Sprintf("| 两侧都判为闲置 | %d | 口径一致的部分 |\n", len(cmp.BothIdle)))
	b.WriteString(fmt.Sprintf("| 仅人工判为闲置 | %d | 本产品没报出来的那几台，逐台原因见第七节 |\n", len(cmp.ManualOnlyIdle)))
	b.WriteString(fmt.Sprintf("| 仅本产品判为闲置 | %d | 人工没报出来的那几台，逐台原因见第七节 |\n", len(cmp.ProductOnlyIdle)))
	b.WriteString(fmt.Sprintf("| 人工判不出 | %d | 编号与台账按字面对不上 %d 台 ｜ 没有上一段可比 %d 台 |\n",
		cmp.ManualUnresolved, cmp.ManualUnresolvedCodes, cmp.ManualNoBaseline))
	b.WriteString(fmt.Sprintf("| 本产品未出结论 | %d | 数据不全（R7）%d 台 ｜ 排除态（R6）%d 台 ｜ 台账在册但没流水 %d 台 |\n",
		cmp.ProductUnresolved, cmp.ProductInsufficient, cmp.ProductExcluded, cmp.ProductUncovered))
	b.WriteString(fmt.Sprintf("| 台账查无此机 | %d | 厂商流水里有这台机器，台账里没有 —— 两侧都判不了 |\n", cmp.UnboundCodes))
	b.WriteString(fmt.Sprintf("| 边界档（不计入误报漏报） | %d | 贴着阈值线，结论取决于口径 |\n", len(cmp.Borderline)))
	b.WriteString("\n")

	// ── 六、误报与漏报清单 ──────────────────────────────────────────
	b.WriteString("## 六、误报与漏报清单（相对基准集真值）\n\n")
	b.WriteString("判定口径：**误报** = 这一侧判「闲置」而真值不是「闲置」；**漏报** = 真值是「闲置」而这一侧没判「闲置」。\n")
	b.WriteString("真值是「边界档 / 排除态 / 数据不全 / 谁都判不了」的设备**不参与**统计 —— 这些档位的正确做法是「不出结论」。\n\n")
	b.WriteString(fmt.Sprintf("| 口径 | 误报 | 漏报 | 参与统计台数 |\n|------|------|------|--------------|\n"))
	b.WriteString(fmt.Sprintf("| 人工拼表 | %d | %d | %d |\n", len(cmp.ManualFP), len(cmp.ManualFN), cmp.Counted))
	b.WriteString(fmt.Sprintf("| 本产品 | %d | %d | %d |\n\n", len(cmp.ProductFP), len(cmp.ProductFN), cmp.Counted))

	writeDiffSection(&b, "### 人工口径的误报（多报了闲置）", cmp.ManualFP)
	writeDiffSection(&b, "### 人工口径的漏报（真闲置没报出来）", cmp.ManualFN)
	writeDiffSection(&b, "### 本产品的误报", cmp.ProductFP)
	writeDiffSection(&b, "### 本产品的漏报", cmp.ProductFN)

	// ── 七、逐台差异 ────────────────────────────────────────────────
	b.WriteString("## 七、逐台差异（两侧对照）\n\n")
	writeDiffSection(&b, "### 仅人工判为闲置（本产品未出闲置结论）", cmp.ManualOnlyIdle)
	writeDiffSection(&b, "### 仅本产品判为闲置（人工未报出）", cmp.ProductOnlyIdle)
	writeDiffSection(&b, "### 边界档设备（不计入误报漏报）", cmp.Borderline)

	// ── 八、口径变更重算 ────────────────────────────────────────────
	b.WriteString("## 八、口径变更后的重算代价\n\n")
	b.WriteString("| 场景 | 人工 | 本产品 | 压缩倍数 |\n|------|------|--------|----------|\n")
	b.WriteString(fmt.Sprintf("| 首次判定 | %s | %s | %s |\n",
		FormatDuration(in.Timing.ManualSeconds), FormatDuration(in.Timing.ProductSeconds), FormatRatio(in.Timing.Compression)))
	b.WriteString(fmt.Sprintf("| 改阈值后重算 | %s | %s | %s |\n",
		FormatDuration(in.Timing.ManualRerunSeconds), FormatDuration(in.Timing.ProductRerunSeconds), FormatRatio(in.Timing.RerunCompression)))
	if in.BaselineArm != nil {
		b.WriteString(fmt.Sprintf("| 换基线算法后重算 | %s | %s | %s |\n",
			FormatDuration(in.Timing.ManualRerunSeconds), FormatDuration(in.Timing.ProductBaselineRerunSeconds),
			FormatRatio(safeRatio(in.Timing.ManualRerunSeconds, in.Timing.ProductBaselineRerunSeconds))))
	}
	b.WriteString("\n")
	if in.BaselineArm != nil {
		b.WriteString(fmt.Sprintf("换基线算法后有 **%d 台**设备结论与自身同期基线相反 —— 口径一换，评审材料就得重讲一遍，\n", in.BaselineArm.Flipped))
		b.WriteString("这正是「口径一改整表重做」在人工那边的代价来源。\n\n")
	}

	// ── 九、敏感度分析 ──────────────────────────────────────────────
	b.WriteString("## 九、耗时假设的敏感度分析\n\n")
	b.WriteString("参数是人定的，人定的参数不该只给一个数。下表是几组「每台 / 每行」假设下的人工总耗时与压缩倍数：\n\n")
	b.WriteString("| 每台设备（秒） \\ 每行（秒） | 0.50 | 0.90 | 1.50 |\n|------|------|------|------|\n")
	byDevice := map[float64]map[float64]SensitivityPoint{}
	for _, p := range in.Sensitivity {
		if byDevice[p.SecondsPerDevice] == nil {
			byDevice[p.SecondsPerDevice] = map[float64]SensitivityPoint{}
		}
		byDevice[p.SecondsPerDevice][p.SecondsPerRow] = p
	}
	devices := make([]float64, 0, len(byDevice))
	for d := range byDevice {
		devices = append(devices, d)
	}
	sort.Float64s(devices)
	for _, d := range devices {
		cells := []string{fmt.Sprintf("%.0f", d)}
		for _, r := range []float64{0.5, 0.9, 1.5} {
			p := byDevice[d][r]
			cells = append(cells, fmt.Sprintf("%.0f 分钟 / **%s**", p.ManualSeconds/60, FormatRatio(p.Compression)))
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	b.WriteString("\n")

	// ── 十、复现 ────────────────────────────────────────────────────
	b.WriteString("## 十、复现方式\n\n")
	b.WriteString("```bash\n")
	b.WriteString("# 1. 生成基准集（确定性，同一份代码永远长成同一个样子）\n")
	b.WriteString("go run ./cmd/device-utilization-review benchmark-gen -out tests/benchmark/data\n\n")
	b.WriteString("# 2. 跑对照，落 reports/benchmark.md 与 reports/benchmark-diff.csv\n")
	b.WriteString("make benchmark\n\n")
	b.WriteString("# 3. 改耗时假设后重跑（例：设备科给的每台 90 秒、每行 1.5 秒）\n")
	b.WriteString("go run ./cmd/device-utilization-review benchmark \\\n")
	b.WriteString("  --samples tests/benchmark/data --out-dir reports \\\n")
	b.WriteString("  --manual-seconds-per-device 90 --manual-seconds-per-row 1.5\n")
	b.WriteString("```\n\n")
	b.WriteString("> `reports/benchmark.md` 含实测耗时，逐字节不可复现（墙钟每次不同）；\n")
	b.WriteString("> `reports/benchmark-diff.csv` 只含判定结论，逐字节可复现。\n")
	return b.String()
}

// writeDiffSection 写一张差异表。
func writeDiffSection(b *strings.Builder, title string, items []DiffItem) {
	b.WriteString(title + "\n\n")
	if len(items) == 0 {
		b.WriteString("（无）\n\n")
		return
	}
	sorted := append([]DiffItem(nil), items...)
	SortDiff(sorted)
	b.WriteString("| 厂商编号 | 资产编号 | 真值 | 人工 | 本产品 | 差在哪 |\n")
	b.WriteString("|----------|----------|------|------|--------|--------|\n")
	for _, it := range sorted {
		b.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s |\n",
			it.VendorCode, dashIfEmpty(it.AssetNo), it.Truth, dashIfEmpty(it.Manual),
			dashIfEmpty(it.Product), it.Reason))
	}
	b.WriteString("\n")
}

// dashIfEmpty 空值写成横线，表格里不出现空格子。
func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// safeRatio 安全除法。
func safeRatio(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b
}

// DiffCSVHeader 差异表 CSV 的表头。
var DiffCSVHeader = []string{
	"vendor_code", "asset_no", "truth", "manual_verdict", "product_verdict",
	"category", "reason",
}

// DiffRow 差异表 CSV 的一行。
type DiffRow struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// AssetNo 台账资产编号。
	AssetNo string
	// Truth 真值标签。
	Truth string
	// Manual 人工口径结论。
	Manual string
	// Product 本产品结论。
	Product string
	// Category 差异类别。
	Category string
	// Reason 差异原因。
	Reason string
}

// WriteDiffCSV 写逐台差异表。
//
// 只含判定结论，不含耗时 —— 同一份输入两次跑出来的文件必须逐字节一致。
func WriteDiffCSV(path string, cmp *Comparison) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("建目录 %s: %w", filepath.Dir(path), err)
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("建差异表 %s: %w", path, err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(DiffCSVHeader); err != nil {
		return fmt.Errorf("写差异表 %s: %w", path, err)
	}
	rows := []struct {
		category string
		items    []DiffItem
	}{
		{"manual_false_positive", cmp.ManualFP},
		{"manual_false_negative", cmp.ManualFN},
		{"product_false_positive", cmp.ProductFP},
		{"product_false_negative", cmp.ProductFN},
		{"manual_only_idle", cmp.ManualOnlyIdle},
		{"product_only_idle", cmp.ProductOnlyIdle},
		{"both_idle", cmp.BothIdle},
		{"borderline", cmp.Borderline},
	}
	for _, r := range rows {
		items := append([]DiffItem(nil), r.items...)
		SortDiff(items)
		for _, it := range items {
			rec := []string{
				it.VendorCode, it.AssetNo, it.Truth, it.Manual, it.Product, r.category, it.Reason,
			}
			if err := w.Write(rec); err != nil {
				return fmt.Errorf("写差异表 %s: %w", path, err)
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("写差异表 %s: %w", path, err)
	}
	return nil
}

// WriteReport 写报告正文到文件。
func WriteReport(path string, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("建目录 %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return fmt.Errorf("写报告 %s: %w", path, err)
	}
	return nil
}
