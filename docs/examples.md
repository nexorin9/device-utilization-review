# 输出样例

> 本文汇集本产品各类产物的真实输出片段（用 `tests/samples/` 下的脱敏样例跑出来的）。
> [README](../README.md) 只放代表性片段；全量在这里。

## 目录

- 判定清单（`reports/verdicts.csv`）
- 月度《设备使用情况与闲置设备清单》（`monthly` 子命令）
- 证据附页（`appendix` 子命令）
- 排除清单（`reports/exclusions.csv`）
- 终端运行摘要
- 绑定率体检表（`bindrate` 子命令）
- 基线体检表（`baseline` 子命令）
- 同类设备参照（`baseline --algorithm peer_window`）
- 基线口径档案与变更留痕（`select-baseline` 子命令）
- 滚动中位数参照系（`baseline --algorithm rolling_median`）
- 三基线横向对比表（`baseline-compare` 子命令）
- 事实库与水位（`facts` 子命令）
- 保留期清理计划（`retention` 子命令）
- 容量用例（`capacity` 子命令）
- 规则集体检表（`check-rules` 子命令）
- 热更新闸门报告（`reload-rules` 子命令）
- 规则集版本档案（`rules-history` 子命令）
- 离线规则单测报告（`rulecheck` 子命令）
- 金标准对拍报告（`goldmatch` 子命令）
- 运行环境体检表（`doctor` 子命令）
- 派单台账与键冲突（`dispatch-log` 子命令）
- 工单派发（`dispatch-ticket` 子命令）
- 台账写回与撤回（`writeback` 子命令）
- 审计链与轨迹回放（`audit` 子命令）
- 判定对照报告（`benchmark` 子命令）
- 人工口径的误报（多报了闲置）
- 样例输入（`tests/samples/vendor_usage.csv`）
- 真实产物的三份留存证据

---

### 判定清单（`reports/verdicts.csv`）

一条判定要能回答四个问题：结论是什么、凭什么这么说、拿哪几行算的、哪一版口径算的。
下面两行是真实样例跑出来的（`vendor_usage.csv` 为脱敏样例）：

```csv
device_code,asset_no,dept_code,metric,verdict,reason,basis_rule,basis_expr,basis_clause_id,basis_source,basis_citation,basis_excerpt,basis_operator,basis_threshold,baseline_algorithm,baseline_version,baseline_value,recent_avg,window_start,window_end,window_days,baseline_window_start,baseline_window_end,evidence_row_refs,evidence_truncated,confidence,rule_set_id,rule_set_version
MD-0033,ZC-2021-0188,1003,usage_count,idle,,R5-窄口径直算,avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3000,R5,经验推断,经验推断：院级与国家层面均无「设备闲置」的统一数值定义，语料未收录；阈值与基线须设备科书面选定后写入规则 YAML,,基线窗口统计 + 阈值比例比较 + 连续天数计数；阈值与基线不写死在本产品里,0.3000,self_prev_window,,8.0000,0.0000,2025-06-01,2025-06-30,30,2025-05-02,2025-05-31,vendor_usage.csv:90 vendor_usage.csv:91 vendor_usage.csv:92 vendor_usage.csv:93 vendor_usage.csv:337 vendor_usage.csv:338 vendor_usage.csv:339 vendor_usage.csv:340,52,1.0000,,
MD-0037,ZC-2025-0601,1007,usage_count,insufficient_data,采集缺口：近期窗口仅 20/30 天有流水,R5-窄口径直算,avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3000,R5,经验推断,经验推断：院级与国家层面均无「设备闲置」的统一数值定义，语料未收录；阈值与基线须设备科书面选定后写入规则 YAML,,基线窗口统计 + 阈值比例比较 + 连续天数计数；阈值与基线不写死在本产品里,0.3000,self_prev_window,,1.0000,0.6667,2025-06-01,2025-06-30,30,2025-05-02,2025-05-31,vendor_usage.csv:210 vendor_usage.csv:211 vendor_usage.csv:212 vendor_usage.csv:213 vendor_usage.csv:447 vendor_usage.csv:448 vendor_usage.csv:449 vendor_usage.csv:450,42,0.6667,,
```

| 列 | 含义 |
|---|---|
| `device_code` | 厂商侧设备编号 |
| `asset_no` | 资产台账权威实体键 |
| `verdict` | `idle` 闲置嫌疑 / `not_idle` 使用正常 / `insufficient_data` 数据不全 / `ambiguous` 待裁决 |
| `reason` | 结论说明（采集缺口、绑定歧义的具体原因） |
| `basis_rule` / `basis_expr` | 命中的规则 id 与判定表达式原文 |
| `basis_clause_id` / `basis_source` | 命中条款号（R1–R7）与来源分类（`官方语料` / `经验推断` / `产品内一致性约束` / `未登记`） |
| `basis_citation` / `basis_excerpt` | 依据出处（文件 + 文号 + 条款）与原文摘录；官方语料类才有原文 |
| `basis_operator` | 这条条款落到产品里是怎么算的 |
| `basis_threshold` / `baseline_algorithm` / `baseline_version` / `baseline_value` / `recent_avg` | 阈值、基线算法、基线口径版本、基线日均、近期日均 |
| `window_start` / `window_end` / `window_days` | 近期窗口起止与天数 |
| `baseline_window_start` / `baseline_window_end` | 基线窗口起止（「跟哪一段比」） |
| `evidence_row_refs` | 证据行引用 `文件名:行号`，按时间序，可逐条点回原始流水 |
| `evidence_truncated` | 因超出上限而没列出的证据行条数 |
| `confidence` | 数据完备度：近期窗口里有流水的天数占比（**不是**模型置信度，本产品不引入模型） |
| `rule_set_id` / `rule_set_version` | 产出这条判定的规则集与版本（历史结论按版本回放靠它） |

> 证据行上限可配（默认 8 条/条判定），两段窗口各留一半 —— 只列最近的
> 几行的话，基线段会被挤掉，而「跟哪一段比」恰恰是最会被追问的一句。
> 截断的条数写在 `evidence_truncated` 里，不藏着。

待裁决的歧义设备默认不进判定清单（裁决前它们没并入任何设备）；要一并列出加 `--include-ambiguous`，
这类行的 `verdict` 是 `ambiguous`，`reason` 点名候选设备，`evidence_row_refs` 指向原始流水行。

### 月度《设备使用情况与闲置设备清单》（`monthly` 子命令）

设备科每月要交的那份材料。与上面的判定清单是**同一批判定**（同一套装配、
同一套口径），区别只在排版：这份是给人看的，所以设备名称、科室、结论中文、
依据条款、证据行引用都在表上，确认人 / 工单号 / 处置状态也一并并上。

文件是 UTF-8 + BOM 的 CSV（Excel 双击打开中文不乱码），表头 36 列，行序按
（资产编号, 厂商编号, 规则 id, 窗口）定死 —— 同一份输入两次导出**逐字节一致**，
归档时说得清哪份算数。

```csv
period,device_code,asset_no,device_name,model,dept_code,dept_name,metric,verdict,verdict_label,reason,recent_avg,baseline_value,threshold,baseline_algorithm,window_start,window_end,baseline_window_start,baseline_window_end,basis_rule,basis_clause_id,basis_source,basis_citation,evidence_count,evidence_refs,evidence_omitted,write_state,disposition,confirmed_by,ticket_no,dismiss_reason,rule_set_id,rule_set_version,baseline_version,completeness,incomplete_label
2025-06,MD-0032,ZC-2022-0308,全身超声诊断仪,US-9,1002,超声科,usage_count,idle,闲置嫌疑（待人工确认）,,2.0000,12.0000,0.3000,self_prev_window,2025-06-01,2025-06-30,2025-05-02,2025-05-31,R5-窄口径直算,R5,经验推断,经验推断：院级与国家层面均无「设备闲置」的统一数值定义，语料未收录；阈值与基线须设备科书面选定后写入规则 YAML,60,vendor_usage.csv:60 vendor_usage.csv:61 vendor_usage.csv:62 vendor_usage.csv:63 vendor_usage.csv:307 vendor_usage.csv:308 vendor_usage.csv:309 vendor_usage.csv:310,52,,无人处理,,,,,,,complete,
2025-06,MD-0033,ZC-2021-0188,64排螺旋CT,CT-64,1003,影像科,usage_count,insufficient_data,数据不全（不出闲置结论）,绑定歧义未决：厂商编号 VN-9100 命中 2 条候选（ZC-2020-0051 / ZC-2021-0188），裁决前不并入任何设备；本期另有 5 行坏行（1.04%，未超阈）,0.0000,8.0000,0.3000,self_prev_window,2025-06-01,2025-06-30,2025-05-02,2025-05-31,R7,R7,产品内一致性约束,产品内一致性约束：采集缺口期不得给出闲置结论（与「队列满返回可重试、不静默丢数据」同源）,60,vendor_usage.csv:90 vendor_usage.csv:91 vendor_usage.csv:92 vendor_usage.csv:93 vendor_usage.csv:337 vendor_usage.csv:338 vendor_usage.csv:339 vendor_usage.csv:340,52,,无人处理,,,,,,,incomplete,绑定歧义未决
```

> **证据条数的账是平的**：表上列了 8 条引用，`evidence_count` 写 60、
> `evidence_omitted` 写 52 —— 8 + 52 = 60。两处截断（判定引擎按条数上限、
> 导出时按 Excel 单元格长度上限）都记在「没列出的条数」里，不藏着。

| 列组 | 列 | 含义 |
|---|---|---|
| 这台设备是谁 | `period` / `device_code` / `asset_no` | 期次（YYYY-MM）、厂商侧设备编号、资产台账权威实体键 |
| | `device_name` / `model` / `dept_code` / `dept_name` | 设备名称、型号、科室代码、科室名称（`--dept-names` 给映射表时才有） |
| 判了什么 | `verdict` / `verdict_label` | `idle` / `not_idle` / `insufficient_data` / `ambiguous` + 对应中文标签 |
| | `reason` | 结论说明（数据不全时写明「近 30 天只有 6 天有流水」这类具体原因） |
| | `recent_avg` / `baseline_value` / `threshold` | 近期日均使用量、同期基线日均、闲置阈值 |
| | `baseline_algorithm` / `window_start` / `window_end` / `baseline_window_start` / `baseline_window_end` | 基线算法与两段窗口（「跟哪一段比」） |
| 凭什么判 | `basis_rule` / `basis_clause_id` / `basis_source` / `basis_citation` | 命中规则、条款号（R1–R7）、依据来源分类、依据出处（文件 + 文号 + 条款） |
| | `evidence_count` / `evidence_refs` / `evidence_omitted` | 证据行总数、证据行引用 `文件名:行号`、因单元格上限没列出的条数 |
| 处理到哪一步 | `write_state` / `disposition` | 产品侧写回状态（`hit_pending` / `confirmed` / `dispatched` / `reverted` / `dismissed`）与处置中文（`待确认` / `已确认待派单` / `已派单` / `已撤回` / `已驳回` / `无人处理`） |
| | `confirmed_by` / `ticket_no` / `dismiss_reason` | 确认人、ITSM 工单号、驳回原因（被驳回时才有） |
| 哪一版口径 | `rule_set_id` / `rule_set_version` / `baseline_version` | 产出这条判定的规则集、规则集版本、基线口径版本 |
| | `completeness` / `incomplete_label` | 数据完备度结论与不完备原因标签 |

> **结论与处置是两列，不是一列。** `verdict` 说「判了什么」（产品建议），
> `disposition` 说「人处理到哪一步」（设备科的动作）。被驳回的那一行，
> 结论仍然是 `idle`，处置是 `已驳回` —— 混在一列里，「已驳回」会被读成
> 「没处理过」。

### 证据附页（`appendix` 子命令）

清单是结论，附页是结论背后的**原始流水行**。多表 xlsx：第一张索引表，
其后每个命中一张表。下面是真实样例跑出来的两张表（内容按行列展开成文本，
实际文件是 xlsx，Excel / WPS 直接双击打开）。

**索引表 `附页索引`**

| 命中 id | 清单行号 | 工作表 | 资产编号 | 厂商编号 | 设备名称 | 科室 | 结论 |
|---|---|---|---|---|---|---|---|
| `ZC-2022-0308\|MD-0032\|R5-窄口径直算\|2025-06-01\|2025-06-30` | 3 | 命中01 ZC-2022-0308 | ZC-2022-0308 | MD-0032 | 全身超声诊断仪 | 超声科（1002） | 闲置嫌疑（待人工确认） |
| `ZC-2022-0350\|MD-0038\|R5-窄口径直算\|2025-06-01\|2025-06-30` | 4 | 命中02 ZC-2022-0350 | ZC-2022-0350 | MD-0038 | 全自动生化分析仪 | 检验科（1008） | 闲置嫌疑（待人工确认） |
| `ZC-2023-0433\|MD-0039\|R5-窄口径直算\|2025-06-01\|2025-06-30` | 6 | 命中03 ZC-2023-0433 | ZC-2023-0433 | MD-0039 | 钬激光碎石机 | 泌尿外科（1009） | 闲置嫌疑（待人工确认） |

**命中段 `命中01 ZC-2022-0308`（前 8 行是这段结论的依据，其后是原始流水行）**

| 字段 | 值 |
|---|---|
| 命中 id | `ZC-2022-0308\|MD-0032\|R5-窄口径直算\|2025-06-01\|2025-06-30` |
| 清单行号 | 3 |
| 资产编号 / 厂商编号 | ZC-2022-0308 / MD-0032 |
| 科室 | 超声科（1002） |
| 结论 / 判定依据 / 依据条款 | 闲置嫌疑（待人工确认） / R5-窄口径直算 / R5 |
| 近期窗口 / 基线窗口 | 2025-06-01 ~ 2025-06-30 / 2025-05-02 ~ 2025-05-31 |
| 近期日均 / 基线日均 / 阈值线 | 2 / 12 / 3.6 |
| 本段原始流水 / 清单列出证据 / 清单未列出 | 60 行 / 8 条 / 52 条 |
| 原始编码 | utf-8+gb18030 |

| 序号 | 事实时间 | 窗口 | 来源文件 | 原始行号 | 数量 | 归一后维度 | 原始行文本（保真不改写） |
|---|---|---|---|---|---|---|---|
| 1 | 2025-05-02 09:30 | 基线窗口 | vendor_usage.csv | 34 | 12 | | `MD-0032,2025-05-02T09:30:00,IMG-US,12,全身超声诊断仪` |
| 2 | 2025-05-03 08:00 | 基线窗口 | vendor_usage.csv | 35 | 12 | | `MD-0032,2025-05-03 08:00:00,IMG-US,12,全身超声诊断仪` |
| … | … | … | … | … | … | … | … |
| 59 | 2025-06-29 08:00 | 近期窗口 | vendor_usage.csv | 309 | 2 | | `MD-0032,2025-06-29 08:00:00,IMG-US,2,全身超声诊断仪` |
| 60 | 2025-06-30 08:00 | 近期窗口 | vendor_usage.csv | 310 | 2 | | `MD-0032,2025-06-30 08:00:00,IMG-US,2,全身超声诊断仪` |

> **附页与清单的账是平的**：清单上列了 8 条证据引用，附页里这 8 行一条不少
> （`TestAppendixCoversEveryEvidenceRefOnList` 逐条守着）；附页多摊出来的
> 52 行，是清单因证据条数上限折叠掉的那部分。**命中 id** 用的是自然键
> （资产编号\|厂商编号\|规则 id\|窗口起\|窗口止），与派单幂等键的四个输入
> 一样 —— 月度清单、证据附页、写回台账三处对着看的是同一件事。

### 排除清单（`reports/exclusions.csv`）

这一期**哪些设备没被判闲置、为什么**。与判定清单同一个目录，两份对着看才知道
「这台机器为什么不在清单里」。

```csv
asset_no,device_code,disposition,reason,reason_code,status,status_raw,observed_days,observation_days,detail
ZC-2020-0091,MD-0035,excluded,返修停机,repairing,返修,返修,0,60,台账状态 返修（返修停机）：设备送修或故障停机中，这一期不判闲置
ZC-2025-0601,MD-0037,judged,,,在用,在用,149,60,台账状态 在用，已观察 149 天，正常参与本期判定
```

| `disposition` | 含义 | 这一期怎么处理 |
|---|---|---|
| `excluded` | 被 R6 排除 | 不进闲置判定，原因写在 `reason` / `detail` |
| `judged` | 正常参与判定 | 进判定清单 |
| `observation_unknown` | 台账缺日期，观察期判不了 | 不排除，单独计数，改由数据完备度判定接手 |
| `status_unrecognized` | 台账状态写法认不出来 | 不排除，计数并点名写法，提示补映射表 |
| `retired` | 已注销 | 本来就不进判定，也不属 R6 排除 |

`reason` 的四个取值：`调拨在途` / `返修停机` / `季节性停用` / `观察期未满`。

### 终端运行摘要

```text
读取目录: tests/samples
资产台账: 10 台设备 / 10 行 / 脏行 0
厂商流水: 1 个文件 / 477 行 / 脏行 5 / 说明行 2 / 重复表头 1 / GB18030 回退 60 行
绑定: 成功 471 行 / 拒收 2 行 / 歧义 4 行 / 无效 0 行 / 指标码未登记 0 行 / 绑定设备 8 台
绑定来源: device_alias 471 行
拒收设备编号: VN-7777
歧义待裁决: VN-9100 → 候选 ZC-2020-0051 / ZC-2021-0188（vendor_usage.csv:481）
厂商设备名录: tests/samples/vendor_roster.csv / 11 台设备
待绑定: 1 个厂商编号 / 2 行（等人工确认，不并入任何设备）
  待绑定 VN-7777 → 2 行，候选 ZC-2022-0308(4 维命中)；证据行 vendor_usage.csv:485 vendor_usage.csv:486
绑定率: 成功率 88.89%（8/9 台设备，分母=台账在册且未注销设备数）｜歧义率 0.84%（4/477 行，分母=参与绑定的流水行数）｜拒收率 0.42%（2/477 行）
覆盖缺口: 1 台在册设备一条流水都没绑上（ZC-2020-0091）
判定: 8 条（闲置嫌疑 3 / 未闲置 3 / 数据不全 2 / 待裁决 0）
  数据不全 ZC-2021-0188（MD-0041）：绑定歧义未决：厂商编号 VN-9100 命中 2 条候选（ZC-2020-0051 / ZC-2021-0188），裁决前不并入任何设备
  数据不全 ZC-2025-0601（MD-0037）：采集缺口：近 30 天仅 20 天有流水，低于最低覆盖 25 天；本期另有 5 行坏行（1.04%，未超阈）
排除(R6): 1 台设备这一期不进闲置判定（滤掉 0 行流水）｜观察期 60 天（命令行参数 --observation-days）
  正常参与本期判定: 8 台
  返修停机: 1 台
    ZC-2020-0091（MD-0035）台账状态 返修（返修停机）：设备送修或故障停机中，这一期不判闲置
  已注销: 1 台（本来就不进判定，也不属 R6 排除）
```

### 绑定率体检表（`bindrate` 子命令）

```text
读取目录: tests/samples
绑定率日期: 2026-11-19
台账在册设备: 10 台（其中已注销 1 台，不计入设备口径分母）
分母: 设备口径 9（台账在册且未注销设备数）｜行口径 477（参与绑定的流水行数）
绑定成功率: 88.89%（8/9 台设备）
歧义率:     0.84%（4/477 行，待人工裁决）
拒收率:     0.42%（2/477 行，命中 0 条候选）
待绑定:     1 个厂商编号 / 2 行（等人工确认；与拒收同一批行的队列视角）
按来源拆分:
  vendor_usage.csv：477 行 / 成功 471 / 歧义 4 / 拒收 2 / 绑定设备 8 台 / 歧义率 0.84% / 拒收率 0.42%
覆盖缺口（一条流水都没绑上的在册设备）:
  ZC-2020-0091：0 行
快照: data/binding-rate/binding-rate-2026-11-19.json
历史快照: 2026-11-19
```

两个分母分开标注，读的人不用猜这个百分比说的是设备还是流水行：

| 指标 | 分母 | 口径 |
|------|------|------|
| 绑定成功率 | 台账在册且未注销设备数（已注销的设备不再产生流水，不进分母） | 已绑定设备数 ÷ 设备数 |
| 歧义率 | 参与绑定的流水行数（解析不出来的脏行不计入） | 歧义行数 ÷ 行数 |
| 拒收率 | 同上 | 拒收行数 ÷ 行数 |
| 待绑定率 | 同上 | 待绑定行数 ÷ 行数（与拒收同一批行的队列视角，行数必然相等） |

### 基线体检表（`baseline` 子命令）

```text
基线算法: self_prev_window ｜ 窗口 30 天 ｜ 对齐 weekday ｜ 分母 valid_days ｜ 阈值 0.3
共 8 台设备
基线可用 8 台 / 不可用 0 台

  ZC-2021-0188（MD-0033）：基线日均 8.00 ｜ 近期日均 0.00 ｜ 阈值线 2.40
    基线窗口 2025-05-04 ~ 2025-05-26（有效采样 23/23 天，缺 0 天，最长连续缺口 0 天，窗口已按实际数据范围截断）
    近期窗口 2025-06-01 ~ 2025-06-30
  ZC-2022-0308（MD-0032）：基线日均 12.00 ｜ 近期日均 2.00 ｜ 阈值线 3.60
    基线窗口 2025-05-04 ~ 2025-05-26（有效采样 23/23 天，缺 0 天，最长连续缺口 0 天，窗口已按实际数据范围截断）
    近期窗口 2025-06-01 ~ 2025-06-30
```

「这台设备到底用没在用」的第一屏不是结论，是**参照系**：基线日均多少、近期日均多少、阈值线在哪、基线是拿哪一段算的、那段缺了几天。设备科先在这张表上认口径，判定才谈得上。

三个容易看走眼的地方，表里都写明了：

| 看什么 | 表里怎么写 | 为什么不能省 |
|--------|------------|--------------|
| 基线窗口为什么比近期窗口短 | 「窗口已按实际数据范围截断」，窗口起点挪到与近期窗口同一星期几的那天 | 新装设备的数据从装上那天才有；截断时砍整周，工作日与周末的比例不搅乱 |
| 日均的分母是哪种口径 | 表头写 `分母 valid_days` 或 `分母 natural_days` | `valid_days` 缺采样不进分母（采集缺口不当成零使用）；`natural_days` 缺采样按 0 计入（采集越差基线越低）。由设备科书面选定，产品不替他选 |
| 基线能不能拿来出结论 | 「基线可用 N 台 / 不可用 M 台」，不可用的逐台写明原因 | 窗口不满一个完整星期、样本不足、连续缺口超上限，都判「基线不可用」，不出闲置结论 |

### 同类设备参照（`baseline --algorithm peer_window`）

```text
基线算法: peer_window ｜ 窗口 30 天 ｜ 分母 valid_days ｜ 阈值 0.3 ｜ 最少参照 1 台
共 6 台设备
基线可用 5 台 ｜ 设备池不足 0 台 ｜ 池为空 1 台 ｜ 参照无采样 0 台 ｜ 归不进池 0 台 ｜ 涉及设备池 2 个
R6 排除 1 台（本期不判闲置，不出基线）

  ZC-P3（VN-P3）：同类设备基线 11.00 ｜ 本机近期日均 1.00 ｜ 阈值线 3.30
    型号 DR-500 @ 科室 1001
    同池 4 台，参照 2 台，R6 排除 1 台未进池
    本机窗口 2025-06-01 ~ 2025-06-30 ｜ 参照窗口 2025-06-01 ~ 2025-06-30
      参照 ZC-P1：日均 10.00（有效 30 天）
      参照 ZC-P2：日均 12.00（有效 30 天）
  ZC-P7（VN-P7）：基线不可用 —— 同类设备池为空：型号 US-9 @ 科室 1002 下没有可作参照的设备（本机与 R6 排除的设备都不计入参照）
```

自身同期基线有个盲区：**一台设备如果一直很闲，它自己的同期基线同样很低**，
「比掉三成」永远不成立这台闲置设备就出不了清单。上面这台的近期日均是 1，
自身同期基线也是 1（比不出来），同类设备参照是 11（比得出来：1 < 3.3）。

三类情况分别说清：

| 情况 | 表里怎么写 | 为什么 |
|------|------------|--------|
| 参照池怎么归的 | 「型号 DR-500 @ 科室 1001」，型号与科室取自资产台账 | 厂商流水里的型号是厂商自己写的；台账才是权威源 |
| 谁没进池 | 「R6 排除 1 台未进池」，排除态设备这一期不出基线 | 返修停机的机器用得少是应该的，算进池子会把同侪里真在用的设备一起拖成「闲置」 |
| 池子不够怎么办 | 「同类设备池为空」／「设备池不足」，并标成数据不全 | 拿一台设备的量当全组参照系，是把个案当结论；这类设备这一期不出闲置结论 |

### 基线口径档案与变更留痕（`select-baseline` 子命令）

```text
$ go run ./cmd/device-utilization-review select-baseline --algorithm self_prev_window \
    --by "设备科 李工" --window-days 30 --threshold 0.3 --effective-at 2026-01-15 \
    --summary "首版口径：跟这台机器自己比"
基线口径已登记并生效
  版本: bv-self-prev-window-2026-01-15 ｜ 算法: self_prev_window（自身同期）
  生效时间: 2026-01-15 00:00 ｜ 选定人: 设备科 李工
  口径参数: 窗口 30 天 / 分母 valid_days / 对齐 weekday / 阈值 0.3 / 滚动 3 段 / 最长缺口 7 天
  变更留痕: 首次选定这一版口径（此前没有生效版本）
  说明: 首版口径：跟这台机器自己比
  审计链: data/baseline-selections/audit-chain.jsonl（1 条，可校验）

$ go run ./cmd/device-utilization-review select-baseline --list
口径档案: data/baseline-selections/audit-chain.jsonl
当前生效口径: bv-peer-window-2026-02-01 ｜ peer_window（同类设备同期）｜ 生效 2026-02-01 ｜ 选定人 设备科 王工
  口径参数: 窗口 60 天 / 分母 valid_days / 对齐 weekday / 阈值 0.25 / 滚动 3 段 / 最长缺口 7 天
已登记版本: 2 个
    bv-self-prev-window-2026-01-15 ｜ self_prev_window ｜ 生效 2026-01-15 ｜ 选定人 设备科 李工
  * bv-peer-window-2026-02-01 ｜ peer_window ｜ 生效 2026-02-01 ｜ 选定人 设备科 王工
口径变更留痕: 2 条
  #1 2026-01-15 00:00 ｜ 设备科 李工 ｜ baseline_selection（（无））→ self_prev_window（bv-self-prev-window-2026-01-15）｜ 首版口径：跟这台机器自己比
  #2 2026-02-01 00:00 ｜ 设备科 王工 ｜ baseline_selection（self_prev_window）→ peer_window（bv-peer-window-2026-02-01）｜ 改用同型号同科室设备池作参照
```

留痕落 `data/baseline-selections/audit-chain.jsonl`（追加式，一行一条）：每条把上一条的哈希写进
自己的哈希，改一条历史记录，后面所有条目的哈希都对不上 —— 篡改可被发现。

### 滚动中位数参照系（`baseline --algorithm rolling_median`）

```text
$ go run ./cmd/device-utilization-review baseline --algorithm rolling_median \
    --samples tests/samples/peers --window-days 14
基线算法: rolling_median（滚动中位数）｜ 近 3 段 14 天窗口 ｜ 对齐 weekday ｜ 分母 valid_days ｜ 阈值 0.3
共 7 台设备

基线可用 7 台 / 不可用 0 台

  ZC-P1（VN-P1）：滚动中位数基线日均 10.00 ｜ 近期日均 10.00 ｜ 阈值线 3.00
    近期窗口 2025-06-17 ~ 2025-06-30（参与中位数 3 段）
    窗口 2025-06-03 ~ 2025-06-16 日均 10.00（有效采样 14/14 天）
    窗口 2025-05-20 ~ 2025-06-02 日均 10.00（有效采样 14/14 天）
    窗口 2025-05-06 ~ 2025-05-19 日均 10.00（有效采样 14/14 天）
```

逐段窗口都列出来：哪几段进了中位数、每段日均多少、有效采样几天，一眼看得见。某段没数据
时它**不进中位数**（那段没数据 ≠ 那段用量是 0），并在输出里写明为什么不进。

### 三基线横向对比表（`baseline-compare` 子命令）

```text
$ go run ./cmd/device-utilization-review baseline-compare \
    --samples tests/samples/peers --out reports/baseline-compare.csv
三基线横向对比 ｜ 窗口 30 天 ｜ 对齐 weekday ｜ 分母 valid_days ｜ 阈值 0.3 ｜ 评估时点 2025-06-30T08:00:00Z
共 6 台设备（R6 排除 1 台不进对比）

  自身同期基线：判闲置 0 台 ｜ 判不闲置 6 台 ｜ 数据不全 0 台
  同类设备同期基线：判闲置 2 台 ｜ 判不闲置 3 台 ｜ 数据不全 1 台
  滚动中位数基线：判闲置 0 台 ｜ 判不闲置 0 台 ｜ 数据不全 6 台

结论相反设备数：2 台
  self_prev_window↔peer_window：2 台
  该用不该（前者判闲置、后者判不闲置）：0 台（按设备去重）｜ 0 次（按设备 × 算法对计）
  该不该用（前者判不闲置、后者判闲置）：2 台（按设备去重）｜ 2 次（按设备 × 算法对计）

  ZC-P3（VN-P3）：自身同期基线 判不闲置 ↔ 同类设备同期基线 判闲置
    自身同期基线 1.0000（阈值线 0.3000）｜ 同类设备同期基线 11.0000（阈值线 3.3000）｜ 滚动中位数基线 0.0000（阈值线 0.0000）
  ZC-P6（VN-P6）：自身同期基线 判不闲置 ↔ 同类设备同期基线 判闲置
    自身同期基线 2.0000（阈值线 0.6000）｜ 同类设备同期基线 20.0000（阈值线 6.0000）｜ 滚动中位数基线 0.0000（阈值线 0.0000）

对比表已落盘：reports/baseline-compare.csv
机器可读版本：reports/baseline-compare.json
```

落盘的对比表（`reports/baseline-compare.csv`）每行一台设备，二十列：窗口起止、近期日均，
三种基线各自的**基线值 / 阈值线 / 结论 / 依据说明**，最后三列是**结论是否相反**、
**相反的算法对**、**相反的类型**与人话说明。

```csv
device_code,asset_no,window_start,window_end,recent_avg,self_baseline,self_threshold_line,self_conclusion,self_reason,peer_baseline,peer_threshold_line,peer_conclusion,peer_reason,rolling_baseline,rolling_threshold_line,rolling_conclusion,rolling_reason,conclusions_opposite,opposite_pairs,opposite_types,opposite_detail
VN-P3,ZC-P3,2025-06-01,2025-06-30,1.0000,1.0000,0.3000,not_idle,,11.0000,3.3000,idle,,0.0000,0.0000,insufficient_data,滚动中位数历史不足：可用窗口 1 段 < 最低 2 段（只有一段时中位数等于那一段，等于退化成自身同期）,true,self_prev_window↔peer_window,should_not_idle,自身同期基线 判不闲置 ↔ 同类设备同期基线 判闲置
```

这张表读出三件事：

| 看什么 | 表里怎么写 | 为什么不能省 |
|--------|------------|--------------|
| 两种口径会不会打架 | `conclusions_opposite` 列 + 统计里的「结论相反设备数」 | 主管裁定口径时真正要看的就这几台；先把它们摆出来，不必逐台重算三遍 |
| 打架是哪个方向 | `opposite_types`（`should_idle` / `should_not_idle`）与人话说明 | 「自身同期判闲置、同类设备判不闲置」与反过来，是两种完全不同的分歧：前者是横向参照更狠，后者是纵向参照更狠 |
| 拿不出参照系的那些 | 结论列写 `insufficient_data`，依据列写明原因（池为空 / 池不足 / 历史不足 / 采集缺口） | **「数据不全」不参与相反判定** —— 拿不出参照系与算出了不同的答案不是一回事，混在一起会把「没数据」说成「口径分歧」 |

表本身可复现：同一份输入两次跑，CSV 与 JSON 都**逐字节一致**（行序按资产编号升序、
浮点固定 4 位小数、文件里不带生成时间）。这张表要进评审材料 —— 两次导出对不上，材料就引不动。

### 事实库与水位（`facts` 子命令）

```text
事实库: data/facts/facts.db
写入: 471 行（幂等去重 0 行，涉及 60 个日分片）
续跑: 0 个来源有水位记录，本轮跳过已消费 0 行，还需处理 477 行
库内事实总行数: 471
日分片:
  facts_20250502（2025-05-02 ~ 2025-05-02）8 行
  facts_20250503（2025-05-03 ~ 2025-05-03）8 行
  ...
  facts_20250630（2025-06-30 ~ 2025-06-30）7 行
水位（各来源已消费到的位置）:
  vendor_usage.csv：读到第 477 行（2026-11-26 13:11）
设备 ZC-2022-0308：窗口内 41 条事实
  最近一次使用：2025-06-30 08:00（量值 2.00，来源 vendor_usage.csv，证据行 vendor_usage.csv:310）
```

`--json` 给出机器可读版本（`written` / `duplicate` / `total_rows` / `shard_list` / `watermarks` /
`resume` / `device_query`），便于常驻服务定时落库时接监控。

**重启后重跑同一批**（同一份 `facts` 命令再执行一次）：水位已经记到文件末尾，
这一轮一行都不再处理 ——

```text
写入: 0 行（幂等去重 0 行，涉及 0 个日分片）
续跑: 1 个来源有水位记录，本轮跳过已消费 477 行，还需处理 0 行
库内事实总行数: 471
```

### 保留期清理计划（`retention` 子命令）

```text
事实库: data/facts/facts.db（后端 sqlite）
保留期: 180 天（保底留 2 片最新的）
安全水位线: 2025-06-30 08:00（最落后的来源 vendor_usage.csv）
参与判定的来源: [vendor_usage.csv]
计划删 58 片，保留 2 片
  留 facts_20250629（2025-06-29 ~ 2025-06-29）7 行 —— 保底留 2 片最新的：基线要跟上一期比，全清了就没得比
  留 facts_20250630（2025-06-30 ~ 2025-06-30）7 行 —— 水位还没走过这一片（最落后的来源 vendor_usage.csv 停在 2025-06-30）
（未加 --apply，只出计划，没有动数据）
```

| 保留原因码 | 含义 | 这一片怎么处理 |
|---|---|---|
| `no_watermark_recorded` | 还没记过水位 | 一片都不删 —— 来源还没消费过，删了补不回来 |
| `within_retention_window` | 还在保留期内 | 到期再清 |
| `watermark_not_passed` | 有来源还没消费到这一段 | 等那个来源跟上再清 |
| `min_keep_floor` | 保底片数 | 永远留着：基线要跟上一期比 |

### 容量用例（`capacity` 子命令）

真实规模（默认 200 台设备 × 90 天 × 3 家厂商字段名变体 × 每天 4 个采样点 = 21.6 万行）
写入与回查的实测数字：

```text
容量用例（后端 sqlite，库 data/capacity/facts.db）
规模: 200 台设备 × 90 天 × 3 家厂商字段名变体 × 每天 4 个采样点
生成事实行: 216000 行
写入: 216000 行（幂等去重 0 行），涉及 90 个日分片，耗时 1.49s（144275 行/秒）
回查: 200 个窗口（每台设备 30 天）取回 72000 行，耗时 846.76ms（85030 行/秒）
```

> 这组数字是**压力集**跑出来的，回答「跑不跑得动」，不回答「判得准不准」——
> 后者由 `tests/gold/` 的 80 例人工标注夹具回答。同一套数据在纯标准库的
> `file` 后端上写入约 3.2 万行/秒，但窗口回查慢一个量级（逐分片读索引），
> 院内量级大时优先用 `sqlite` 后端。

### 规则集体检表（`check-rules` 子命令）

规则集加载与校验的终端输出。**只加载、只校验，不求值** —— 这里没有任何判定结果。

```text
规则集目录: config/rules
规则集: 1 个 / 规则 2 条

规则集 idle-utilization
  版本: 2026-01-15 ｜ 生效时间: 2026-01-15 00:00 ｜ 文件: config/rules/idle-utilization.yaml
  说明: 近 N 天日均使用量低于同期基线一定比例，且连续若干天成立，判为闲置嫌疑
  规则 R5-idle
    判定式: avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3
    基线: self_prev_window（自身同期）｜ 阈值: 0.30 ｜ 持续: 7d
    排除态: 调拨在途 / 返修停机 / 季节性停用 / 观察期未满
    标签: basis=R5 / category=闲置嫌疑 / severity=warning
  规则 R5-idle-peer
    判定式: avg_over_time(usage_count[30d]) < baseline_peer(usage_count[90d]) * 0.25
    基线: peer_window（同类设备同期）｜ 阈值: 0.25 ｜ 持续: 14d
    排除态: 调拨在途 / 返修停机 / 季节性停用 / 观察期未满
    标签: basis=R5 / category=同类设备参照 / severity=info
```

写坏了长什么样（错误码 + 文件 + 字段路径 + 行号 + 怎么改）：

```text
错误: 装载规则集目录 /tmp/badrules 失败: RULE_SET_THRESHOLD_OUT_OF_RANGE
  [/tmp/badrules/idle-utilization.yaml/rules[0].threshold 第 36 行]
  阈值 1.5 不在合法区间（须 0 < 阈值 ≤ 1）：阈值是设备科书面选定的口径，不合法就不出结论
```

### 热更新闸门报告（`reload-rules` 子命令）

干跑（`--dry-run`）放行时：

```
闸门放行（干跑：没有换口径）：规则集 idle-utilization 版本 2026-01-15
  离线用例 28 条：通过 11 ／ 没过 0 ／ 未认领 17 ／ 已认领 11
```

真换时被挡下时（**旧版本保持不动**，逐条点名差在哪儿）：

```
热更新被拒绝：
离线用例 28 条：通过 0 ／ 没过 8 ／ 未认领 20 ／ 已认领 8
没过 R5-01（R5-idle）：候选规则集的口径与离线用例对不上
  · 口径不一致：规则 R5-idle 的阈值是 0.25，用例 R5-01 写的是 0.3；改口径要先改离线用例
错误: RULE_SET_TEST_FAILED [config/rules/idle-utilization.yaml] 离线规则用例集没过 8 条（共 28 条，已认领 8 条），新规则集拒绝热加载，在跑的旧版本保持不动
```

### 规则集版本档案（`rules-history` 子命令）

```
规则集版本档案: data/rule-versions

规则集 idle-utilization（当前生效: 2026-01-15）
→ 版本 2026-01-15 ｜ 生效 2026-01-15 00:00 ｜ 装入 2026-11-26 17:01 ｜ 设备科 李工
    说明: 首版口径：自身同期基线 × 0.3，连续 7 天
```

### 离线规则单测报告（`rulecheck` 子命令）

全绿时：

```text
用例集: tests/gold/rules/r1_r2_r4_scope.yaml / tests/gold/rules/r5_for_duration.yaml / tests/gold/rules/r6_exclusions.yaml / tests/gold/rules/r7_insufficient_data.yaml

规则集 idle-utilization（版本 2026-01-15）
  用例 28 条：通过 11 ／ 没过 0 ／ 未认领 17 ／ 已认领 11

合计: 用例 28 条 ／ 通过 11 ／ 没过 0 ／ 未认领 17
结论: 全绿 —— 这次口径改动可以合入
```

有一条没过时（把 `R5-01` 的期望阈值线从 3 改成 5）：

```text
规则集 idle-utilization（版本 2026-01-15）
  用例 28 条：通过 10 ／ 没过 1 ／ 未认领 17 ／ 已认领 11
  FAIL R5-01（R5-idle @ 2025-06-01T00:00:00Z，设备 VN-7001，规则 R5-idle）
       离线用例没过：候选规则集算出来的结论与用例写死的期望对不上
       · threshold_line：期望 5.0000，实际 3.0000

合计: 用例 28 条 ／ 通过 10 ／ 没过 1 ／ 未认领 17
结论: 有没过 —— 这次口径改动不能合入
```

> **未认领 17 条是什么**：R1 / R2 / R4 / R6 / R7 那几条用例考的是**规则集之外**的口径约束（实体键绑定、排除态、数据完备度），不由某一条声明式规则实现，所以没有对应规则是正常的。它们记「未认领」而不是「失败」—— 但会在报告里列出来，让人看得见覆盖面。

> **「未认领」不等于「没验过」**：R7 那七条「数据不全」的用例虽然不被任何闲置规则认领，但它们**受完备度口径约束**，报告里另有一段「完备度口径复核」逐条重算 —— 用候选规则集里的完备度口径把这七条重算一遍，结论翻了就是冲突。改完备度阈值时，这一段才是拦得住的那道闸：

```text
规则集 idle-utilization（版本 2026-03-01）
  用例 28 条：通过 11 ／ 没过 0 ／ 未认领 17 ／ 已认领 11
  完备度口径复核 7 条：冲突 1 条
    CONFLICT R7-02：期望 insufficient_data，按 cp-2026-03-01 复算是 idle
       完备度口径 cp-2026-03-01 下用例 R7-02 的结论从 insufficient_data 翻成 idle：口径改动推翻了当初设备科认下的判断，先看清这一条再决定是改口径还是改用例

合计: 用例 28 条 ／ 通过 11 ／ 没过 0 ／ 未认领 17
结论: 有没过 —— 这次口径改动不能合入
```

### 金标准对拍报告（`goldmatch` 子命令）

80 条人工标注全部对上时：

```text
金标准: tests/gold/cases.jsonl（80 条用例）
逐项全对 80 条 ／ 有差异 0 条（负样本 40 条里全对 40 条）

三个数: precision 1.0000（门槛 ≥ 0.90） ／ recall 1.0000（门槛 ≥ 0.85） ／ 拒判率 0.0000（门槛 ≤ 0.00，0 条）

混淆矩阵（行 = 人工认定的结论，列 = 产品算出来的结论）
人工 \ 产品                         idle          not_idle          excluded         ambiguous insufficient_data
idle                              40                 0                 0                 0                 0
not_idle                           0                 4                 0                 0                 0
excluded                           0                 0                24                 0                 0
ambiguous                          0                 0                 0                 6                 0
insufficient_data                  0                 0                 0                 0                 6

结论: 过门槛 —— 产品结论与设备科人工认下的判断一致
```

口径改坏时（阈值从 0.3 压到 0.02，一批闲置结论翻成「未闲置」）：退出码非 0，误判清单逐条给出用例编号、期望、实际与依据。

> **三个数怎么算的**：
>
> - **精确率** = 判成闲置且真该判闲置的条数 ÷ 全部判成闲置的条数。多报一台闲置，精确率就掉一截 —— 多报要派工单、要发到科室。
> - **召回率** = 判成闲置且真该判闲置的条数 ÷ 全部该判闲置的条数。漏判一台，召回率就掉一截 —— 漏判少发一张工单。
> - **拒判率** = 「人工标的数据不全 / 绑定歧义（应判不出）而产品给出了闲置或未闲置（给了结论）」的条数 ÷ 应判不出的用例总数。**门槛是 0**：错把「数据不全」判成「闲置」的代价远大于漏判 —— 前者会把一台还在用的设备报成闲置并派单出去。
>
> **对拍对象是产品判定内核**（`internal/rules/ruleset` 的判定复算），与热更新闸门、离线规则单测共用同一套判定语义 —— 口径只有一份，不另写一份「差不多」的算法给自己判卷。
>
> **金标准是人工标的**（设备管理员 2 人主标 + 临床科室设备联络员 1 人裁决 + 信息科数据工程师 1 人复核，分歧由设备科主管裁定），不是判定引擎自己产的 —— 生成器造的用例塞进来，这条链就变成自证循环。

### 运行环境体检表（`doctor` 子命令）

```text
配置
  [WARN] 配置文件               config/config.yaml 不存在，先按内置默认值体检；上线前请拷一份 config/config.example.yaml 过来
  [OK] 监听地址               127.0.0.1:8420（默认只听本机，对外暴露由院内反向代理承担）
  [WARN] 设备采集接口           未配置基址：这一路取数会落 CONFIG_PATH_NOT_FOUND；凭据位是 DEVICE_GATEWAY_TOKEN
  [OK] HIS 只读视图           视图 V_DEVICE_CHECK_COUNT（驱动 oracle）

目录
  [OK] 投递目录               ingest.usage_inbox_dir：data/usage-inbox
  [WARN] 事实存储目录           store.path 路径不存在：data/facts（服务启动时会自动创建；上级目录 data 可写）

存储
  [WARN] 事实存储目录可写       存储目录 data/facts 还不存在，服务启动时会建出来（上级目录 data 可写）

规则集
  [OK] 规则集目录             config/rules：1 个规则集 / 2 条规则
  [OK] idle-utilization       版本 2026-01-15 ｜ 生效 2026-01-15 ｜ 2 条规则

凭据位
  [WARN] 设备采集令牌           DEVICE_GATEWAY_TOKEN 未设置：这一路取数会落 CONFIG_MISSING_CREDENTIAL，接入前必须配上

合计: 6 项 ok ／ 12 项 warn ／ 0 项 fail
结论: 没有 fail 项，但有 warn 项 —— 跑得起来，接入前把 warn 项补上
```

> **凭据一栏只报「已设置 / 未设置」**：体检表是要贴进工单、发到群里的东西，里面出现令牌等于发事故。真值一个字节都不会出现在输出里。

### 派单台账与键冲突（`dispatch-log` 子命令）

派单台账是「哪些单真的派出去了」的唯一凭据：判定清单随时可以重算，**派没派过只有台账知道**。所以它要能脱离服务单独查 —— 服务没起来、机器刚重启，人也得查得到那张单到底出去没有。

```text
$ device-utilization-review dispatch-log --log data/dispatch/dispatch-log.json \
    --device VN-8821 --rule R5-idle --window-start 2026-10-20 --window-end 2026-11-18
派单台账: data/dispatch/dispatch-log.json
幂等键: 57014ff24a9e38277e394b107ab3d173007b2f9f4767c49252bba593a21ba995
状态: 已派单（工单号已取回）
工单号: ITSM-2026-000001
设备: VN-8821（资产 ZC-2021-0188）
规则: R5-idle（规则集 idle-utilization@v3）
窗口: 2026-10-20 ~ 2026-11-18
首次派单: 2026-11-19 10:22
最近尝试: 2026-11-19 10:22
重试次数: 0
确认人: 设备科 李工
```

幂等键 = `sha256(device_code|rule_id|window_start|window_end)`，**与时间戳、重试次数无关**：同一台设备、同一规则、同一窗口永远算出同一个键，重投不会产生第二张工单。台账里同一把键只占一行。

键冲突队列（两类冲突分开看：同一把键内容不同 / 上游拒绝了这张单）：

```text
$ device-utilization-review dispatch-log --log data/dispatch/dispatch-log.json \
    --all --conflicts data/dispatch/conflicts.json
键冲突队列: data/dispatch/conflicts.json
合计: 1 条（待裁决 1 条）
冲突 1｜幂等键 57014ff24a9e38277e394b107ab3d173007b2f9f4767c49252bba593a21ba995｜同一把幂等键上内容不同｜待裁决
  既有: 工单 ITSM-2026-000001｜规则集 idle-utilization@v3｜窗口 2026-10-20~2026-11-18
  新来: 规则 R5-idle（规则集 idle-utilization@v4）/ 窗口 2026-10-20~2026-11-18 / 阈值 0.3 / 基线 self-prev-window@v1 / 证据 2 行 / 建议 调拨至放射科二机房
派单台账: data/dispatch/dispatch-log.json
设备               规则             状态          工单号                  重试       窗口
VN-8821          R5-idle        dispatched  ITSM-2026-000001     0        2026-10-20~2026-11-18
合计: 1 条（已派 1 条 / 未拿到工单号 0 条）
```

### 工单派发（`dispatch-ticket` 子命令）

人工确认后真发一条工单。工单文案带设备标识、近期使用量与基线的对比、证据行摘要和命中条款来源 —— 临床科室在工单系统里不点进原始流水就能看明白依据。**不含违规问责字样**：这是内部核查建议，不是追责通知。

```text
$ device-utilization-review dispatch-ticket --device VN-8821 --asset ZC-2021-0188 \
    --rule R5-idle --rule-set-version idle-utilization@v3 \
    --window-start 2026-10-20 --window-end 2026-11-18 --confirmed-by "设备科 李工" \
    --suggested-action "核实实际使用情况；确认长期闲置后按设备科流程走调拨或报废" \
    --evidence "vendor_usage.csv:41,vendor_usage.csv:42,vendor_usage.csv:315" \
    --device-name "超声诊断仪" --dept-name "超声科" --recent-avg 1.2 --baseline-avg 10 \
    --threshold-line 3 --coverage-days 28 --window-days 30 \
    --basis-clause "国卫医发〔2018〕8 号 十、查对制度「设备设施运行」"
幂等键: 57014ff24a9e38277e394b107ab3d173007b2f9f4767c49252bba593a21ba995
设备: VN-8821（资产 ZC-2021-0188）｜规则 R5-idle｜窗口 2026-10-20~2026-11-18
确认人: 设备科 李工
工单已派出: ITSM-000001
幂等键: 57014ff24a9e38277e394b107ab3d173007b2f9f4767c49252bba593a21ba995
派单台账: data/dispatch/dispatch-log.json
```

同一把幂等键再跑一次 —— 复用既有工单，**不再发外呼**：

```text
复用既有工单（未再发外呼）: ITSM-000001
```

干跑（`--dry-run`）只把文案打出来，不发外呼、不落派单台账：

```text
--- 工单文案（干跑，未发出）---
设备使用情况核查建议（内部核查用，供临床科室与设备科核对）
设备：ZC-2021-0188（超声诊断仪）｜厂商编号 VN-8821｜科室 超声科
核查窗口：2026-10-20 ~ 2026-11-18（近 30 天）
使用情况：近期日均 1.20 次/天，同期基线 10.00 次/天，阈值线 3.00 次/天
采样覆盖：窗口内 28 天有流水
判定结论：近期使用量低于同期基线阈值线，列为闲置嫌疑，需临床科室核实实际使用情况
命中条款：国卫医发〔2018〕8 号 十、查对制度「设备设施运行」（规则 R5-idle）
证据行：vendor_usage.csv:41、vendor_usage.csv:42、vendor_usage.csv:315
建议动作：核实实际使用情况；确认长期闲置后按设备科流程走调拨或报废
规则集版本：idle-utilization@v3
发起人：设备科 李工
```

上游不收这张单时（HTTP 422）：**不重试**，挂进冲突队列等裁决；派单台账留一条失败记录，**没有工单号**。

```text
派单失败: TICKET_REJECTED [itsm/VN-9001] 上游拒绝这张工单（HTTP 422）：设备编号不在台账中（asset_not_found）
派单台账: data/dispatch/dispatch-log.json（失败记录已落盘，可查这次到底出去没有）
上游明确拒绝了这张工单，已挂进冲突队列待裁决: data/dispatch/conflicts.json
```

### 台账写回与撤回（`writeback` 子命令）

人工确认 → 回写台账 → 撤回，终端上看到的是这样：

```text
$ ... writeback confirm --device VN-8821 --asset ZC-2021-0188 ... --confirmed-by "设备科 李工" --status 闲置
已人工确认: 3bb1a2b0e0fe8b0968c66dc330c5041eb2e0f88d529b417d5be1107615d6e9f5 confirmed 台账状态=（未回写台账）（product_suggestion）
确认人: 设备科 李工
写回台账: data/dispatch/write-log.json

$ ... writeback apply --device VN-8821 --asset ZC-2021-0188 ... --ticket-no ITSM-000001 --status 闲置
状态: 已派出（工单已发，台账建议状态已写）
设备: VN-8821（资产 ZC-2021-0188）
规则: R5-idle（规则集 2026-01-15）
窗口: 2026-05-01 ~ 2026-05-30
台账状态: 闲置（来源 product_suggestion）
回写前的原状态: 在用
工单号: ITSM-000001
确认人: 设备科 李工（2026-11-26 10:30）
--- 状态迁移留痕 ---
  1. — → hit_pending｜2026-11-26 10:30｜判定引擎
  2. hit_pending → confirmed｜2026-11-26 10:30｜设备科 李工
  3. confirmed → dispatched｜2026-11-26 10:30｜设备科 李工
     台账状态: 在用 → 闲置
写回台账: data/dispatch/write-log.json
```

台账被设备科先改了（HTTP 409）时：**不覆盖别人的改动**，两个状态并排进冲突队列。

```text
回写台账失败: ASSET_WRITE_CONFLICT [asset_ledger/ZC-2021-0188] 台账已被他人改动，本次回写未生效（远端当前状态：返修）
台账已被他人改动，已挂进冲突队列待裁决: data/dispatch/conflicts.json

$ ... writeback status --device VN-8821 --rule R5-idle --window-start 2026-05-01 --window-end 2026-05-30
键冲突队列: data/dispatch/conflicts.json
合计: 1 条（待裁决 1 条）
冲突 1｜幂等键 3bb1a2b0…｜台账被他人改动（本地期望状态与远端当前状态对不上）｜待裁决
  资产: ZC-2021-0188
  本地期望状态: 闲置
  远端当前状态: 返修
```

撤回（结论被推翻）：**先关工单，再把台账状态退回回写前的值**，原因必填。

```text
$ ... writeback revert --device VN-8821 --asset ZC-2021-0188 ... --reason "经核实设备在正常使用" --by "设备科 李工"
状态: 已撤回（工单已关，台账状态已回退）
台账状态: 在用（来源 product_suggestion）
回写前的原状态: 在用
工单号: ITSM-000001
撤回原因: 经核实设备在正常使用（2026-11-26 10:30）
--- 状态迁移留痕 ---
  4. dispatched → reverted｜2026-11-26 10:30｜设备科 李工
     原因: 经核实设备在正常使用
     台账状态: 闲置 → 在用
```

### 审计链与轨迹回放（`audit` 子命令）

```console
$ go run ./cmd/device-utilization-review audit --chain data/audit/chain.jsonl --verify
审计链条目数: 11
链外锚点: data/audit/chain.jsonl.head.json
锚点记的链尾: 第 11 条（哈希 3e64a82ece4a）
校验结果: 完好（序号连续、哈希自洽、锚点对得上）

$ go run ./cmd/device-utilization-review audit --chain data/audit/chain.jsonl --device VN-8821
设备 VN-8821 的判定与派单轨迹（共 4 步）
规则 R5-窄口径直算｜规则集版本 2026-01-15
  #5  2026-11-27 07:33 verdict_cleared｜证据行 8 条
  #9  2026-11-27 07:33 confirmed（hit_pending→confirmed）｜确认人 设备科 李工｜证据行 2 条｜人工确认后请求派单
  #10 2026-11-27 07:33 dispatch_failed｜确认人 设备科 李工｜证据行 2 条｜派单未成功: ENDPOINT_NOT_FOUND [itsm/VN-8821] …
  #11 2026-11-27 07:33 dispatched（confirmed→dispatched）｜确认人 设备科 李工｜工单号 ITSM-000001｜证据行 2 条｜工单已派出，工单号 ITSM-000001
最终状态: dispatched
证据行: vendor_usage.csv:41, vendor_usage.csv:42
```

链文件本身是一行一条的 JSON（`data/audit/chain.jsonl`），链外另有一个头指针
（`data/audit/chain.jsonl.head.json`）记着链尾的序号与哈希：

```json
{"seq":11,"at":"2026-11-27T07:33:38.836836Z","event":"dispatched","device_code":"VN-8821",
 "asset_no":"ZC-2021-0188","rule_set_version":"2026-01-15","rule_id":"R5-idle",
 "expr":"avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3","for":"7d",
 "baseline_algorithm":"self_prev_window","threshold":0.3,
 "fact_row_refs":["vendor_usage.csv:41","vendor_usage.csv:42"],
 "state_transition":"confirmed→dispatched","confirmed_by":"设备科 李工",
 "ticket_no":"ITSM-000001","window_start":"2026-10-20","window_end":"2026-11-18",
 "prev_hash":"68e712fe…","hash":"3e64a82e…"}
```

### 判定对照报告（`benchmark` 子命令）

`reports/benchmark.md` 的开头几行（真实跑出来的数字，机器上略有出入）：

```markdown
# 设备使用强度判定 · 人工拼表 vs 本产品 对照报告

| 口径 | 耗时 | 说明 |
|------|------|------|
| 人工拼表（现有做法） | 2.36 小时（2h21m43s） | 成本模型推算值，参数见第三节 |
| 本产品首次判定 | 31 毫秒 | 本机实测（墙钟），含接入归一 / 实体键绑定 / 排除态 / 规则评估与证据生成 |
| 人工口径变更后重做 | 2.36 小时（2h21m43s） | 阈值或基线算法一改，整表重做（保守上界） |
| 本产品改阈值后重算 | 29 毫秒 | 本机实测，重跑同一条判定链路 |
| 本产品换基线算法后重算 | 34 毫秒 | 本机实测（三基线横向对照） |

**压缩倍数：人工拼表 ÷ 本产品判定 = 27.7 万倍**

- 识别差异：人工多报闲置 **0 台**，本产品多报闲置 **2 台**，两侧都报 **19 台**
- 相对基准集真值：人工误报 **5 台** / 漏报 **2 台**；本产品误报 **0 台** / 漏报 **0 台**
```

逐台差异清单长这样（`reports/benchmark-diff.csv` 同源，逐字节可复现）：

```markdown
### 人工口径的误报（多报了闲置）

| 厂商编号 | 资产编号 | 真值 | 人工 | 本产品 | 差在哪 |
|----------|----------|------|------|--------|--------|
| VN-BM-0036 | ZC-BM-0036 | excluded | idle | — | 真值应当弃判（按 R6 排除态应当弃判），人工口径仍判成闲置 |
| VN-BM-0056 | ZC-BM-0056 | incomplete | idle | insufficient_data | 真值应当弃判（数据不全应当弃判），人工口径仍判成闲置 |
```

> **人工侧的数字是推算值，不是实测工时**：耗时模型参数（每台设备 45 秒 / 每行 0.9 秒 /
> 编号对不上台账 120 秒 / 三项检查各 8–12 秒）逐项写在报告第三节，设备科不同意就改参数重跑；
> 报告第九节给出 5×3 组假设下的敏感度分析。产品侧是本机墙钟实测。

### 样例输入（`tests/samples/vendor_usage.csv`）
```text
厂商设备使用流水导出（样例·已脱敏）
统计口径: 按设备自然日汇总使用台次
asset_no,check_time,item_code,quantity,device_name
VN-8821,2025-05-02T09:30:00,IMG-DR,6,数字化X线摄影机
VN-8821,2025-05-03 08:00:00,IMG-DR,6,数字化X线摄影机
```

样例刻意包含说明行、重复表头、空数量、非法时间、非数字数量、缺设备号、多余字段、UTF-8 与 GB18030 混编、
厂商复用设备号与未知设备号；逐条说明见 `tests/samples/README.md`。

### 真实产物的三份留存证据

| 产物 | 位置 | 说明 |
|------|------|------|
| 真实终端会话 | [`docs/screenshots/final-terminal-session.txt`](docs/screenshots/final-terminal-session.txt) | 常驻服务起来 → 厂商投递一份流水 → 下一轮刷新出命中 → 导出月度清单，每一步都是命令真跑出来的输出 |
| 真实月度清单片段 | [`docs/screenshots/final-monthly-list-fragment.csv`](docs/screenshots/final-monthly-list-fragment.csv) | 2026-06 期真实导出（表头 36 列，此处留 13 列），每行带证据行引用可点回原始流水行 |
| 真实界面截图 | `docs/screenshots/final-*.png` | 发布前最后一轮采集：主屏满数据 / 空态 / 错态 / 加载态 / 四档宽度 / 证据抽屉 / 三个视图 |
