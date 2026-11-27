# 金标准夹具（设备使用强度判定）

> 本目录是判定质量的**唯一地基**：80 例人工标注用例（正 40 / 负 40，负样本 50%）+
> 28 条规则离线用例。判定内核、规则引擎、基线算法都在这批用例上对拍；
> **金标准没过，任何「跑得通」都不算数**。

## 目录结构

| 路径 | 内容 | 是否参与通过判定 |
|---|---|---|
| `cases.jsonl` | 80 例案例级人工标注用例（每行一例） | ✅ 参与 |
| `rules/r5_for_duration.yaml` | R5 持续天数 / 阈值 / 窗口边界用例（8 条） | ✅ 参与 |
| `rules/r6_exclusions.yaml` | R6 三类排除态 + 观察期边界用例（7 条） | ✅ 参与 |
| `rules/r7_insufficient_data.yaml` | R7 数据不完备四类情形 + 守卫用例（7 条） | ✅ 参与 |
| `rules/r1_r2_r4_scope.yaml` | R1 只认使用事实 / R2 归单台设备 / R4 不下配置面结论用例（6 条） | ✅ 参与 |
| `../stress/` | 生成器造的压力集（200 台设备 × 90 天 × 3 家厂商字段名变体 + 30 条脏行） | ❌ **不参与** |

## 用例格式（`cases.jsonl`，每行一个 JSON 对象）

| 字段 | 类型 | 说明 |
|---|---|---|
| `case_id` | string | `G001`–`G080`，全局唯一、连续 |
| `category` | string | 用例族：`idle_positive` / `exclude_transfer` / `exclude_repair` / `exclude_seasonal` / `exclude_observation` / `binding_ambiguous` / `dirty_or_missing` / `caliber_conflict` |
| `device_code` | string | 厂商侧设备编号（流水里的那一列） |
| `asset_no` | string | 权威实体键（资产台账 `asset_no`） |
| `window` | object | `{days, start, end, baseline_start, baseline_end}` —— 近期窗口与基线窗口的起止 |
| `baseline_algorithm` | string | `self_prev_window` / `peer_median` |
| `is_negative` | bool | 负样本标记（`true` = 该用例主要风险是「本不该判成闲置」） |
| `expected_verdict` | string | 见下方判定结论枚举 |
| `expected_reason` | string | 结论的具体原因（排除态原因 / 不完备原因 / 口径未满足原因） |
| `expected_basis` | string | 人工标注的依据原文：规则号 + 阈值 + 阈值线 + 基线值 + 日均值 + 持续天数 + 窗口 |
| `expect` | object | 人工标注的数值：`recent_avg` / `baseline_avg` / `threshold_line` / `trailing_below_days` / `coverage_days`（`-1` = 该结论下不适用） |
| `input.eval_time` | string | 评估时点（本批统一 `2025-06-01T00:00:00Z`） |
| `input.rule` | object | 判定参数：`metric` / `window_days` / `threshold` / `for_days` / `baseline_algorithm` / `min_coverage_days` / `dirty_ratio_threshold` / `observation_days` |
| `input.ledger` | object | 台账行：`asset_no` / `name` / `model` / `dept_code` / `status` / `purchase_date` / `install_date` / `aliases` |
| `input.binding` | object | 绑定结果：`status`（`resolved` / `ambiguous` / `unbound`）/ `source` / `candidates[]` |
| `input.candidate_ledger[]` | array | 歧义用例的候选台账行（`asset_no` / `model` / `dept_code` / `reg_cert_no` / `udi_di` / `status`） |
| `input.daily` | object | 日用量：`recent_start` + `recent[]`（14 或 21 个数）、`baseline_start` + `baseline[]`；**`null` 表示该天没有流水** |
| `input.ingest` | object | 接入质量：`dirty_rows` / `total_rows` / `encoding_errors` |
| `input.peers[]` | array | 同类设备池（仅 `peer_median` 用）：`asset_no` / `model` / `dept_code` / `recent_avg` |
| `annotator` | string[] | 标注人，顺序固定：[设备管理员甲, 设备管理员乙, 临床科室设备联络员丙, 信息科数据工程师丁] |
| `disagreement` | bool | 主标之间是否出现分歧 |
| `adjudicated_by` | string | 分歧裁定人（本批固定为「设备科主管」）；无分歧时为空串 |
| `note` | string | 这条用例在防什么坑 |

## 判定结论枚举

| `expected_verdict` | 含义 | 是否可派工单 |
|---|---|---|
| `idle` | 闲置嫌疑（**待人工确认**） | 确认后可派 |
| `not_idle` | 使用强度正常 | 否 |
| `insufficient_data` | 数据不全，不出闲置结论 | 否 |
| `ambiguous` | 绑定歧义未决，事实行不并入任何设备 | 否 |
| `excluded` | R6 判定范围排除（调拨在途 / 返修停机 / 季节性停用 / 观察期未满） | 否 |
| `rejected` | 绑定命中 0 条，该行不并入任何设备（拒收并计数） | 否 |

> 约定：`idle` ⟺ `is_negative = false`；其余五种结论 ⟺ `is_negative = true`。本批 40 / 40。

## 关键口径（判定内核必须逐条对齐）

1. **近期日均** = 近期窗口内**已采到流水**的用量之和 ÷ 窗口自然天数。缺采样的日子计入分母并打标（不让采集断档把日均拉低）。
2. **基线**：
   - `self_prev_window`：紧邻的上一段等长窗口的日均；
   - `peer_median`：同型号同科室设备池（已排除 R6 排除态）各自近期日均的**中位数**。
3. **阈值线** = 基线 × 阈值（`threshold`）。判定用**严格小于**：日均等于阈值线不算低于。
4. **`for` 持续时长**：从窗口最后一天往前数，**连续「有流水且低于阈值线」**的天数；遇到缺采样的日子或回到阈值线以上的日子即中止。满 `for_days` 才算持续成立（与告警状态机的 pending → firing 语义一致）。
5. **覆盖天数** = 近期窗口内有流水的自然日数。低于 `min_coverage_days` 即判 `insufficient_data`。
6. **判定优先级**：R6 排除态 → R3 绑定歧义 / 拒收 → R7 数据完备度 → R5 阈值与持续天数。
7. **`peer_median` 与 `self_prev_window` 会得出相反结论**：本批 G077–G080 四条专门钉住「设备科书面选定的口径」，不是本产品替科室选。

## 负样本构成（与 `spec.md` 配额逐条对齐）

| 用例族 | 条数 | 期望结论 | 防的是什么坑 |
|---|---|---|---|
| 调拨在途 | 8 | `excluded` | 设备还没到使用环节，不是闲置 |
| 返修停机 | 6 | `excluded` | 维修期间没有使用记录是正常的 |
| 季节性停用 | 6 | `excluded` | 季节性停用不是闲置 |
| 新装未满观察期 | 4 | `excluded` | 误报的头号来源 |
| 绑定歧义应拒收 | 6 | `ambiguous` | 就近合并会把两台设备的量混成一台 |
| 缺列 / 脏行 / 编码异常 | 6 | `insufficient_data` | 把「没采到」当成「没开机」 |
| 口径不同结论相反 | 4 | `not_idle` | 口径没钉死，结论随口径漂移 |
| **负样本合计** | **40（50%）** | | |
| 正样本（闲置嫌疑） | 40 | `idle` | 采集覆盖 14/14 天、无排除态、绑定唯一 |

## 标注流程与裁决

1. **主标**：医学装备科设备管理员 2 人（甲、乙）分别独立标注 `expected_verdict` / `expected_basis` / `expect` 数值。
2. **数据可用性复核**：信息科数据工程师 1 人核对流水覆盖、脏行计数、绑定结果是否属实。
3. **临床裁决**：临床科室设备联络员 1 人复核负样本的排除理由（这台设备真没在用吗？还是在用但流水没进来）。
4. **分歧裁定**：主标结论不一致的用例（本批 6 条：`G004` / `G025` / `G061` / `G074` / `G077` / `G078`）由**设备科主管**裁定，裁定人写在 `adjudicated_by`。
5. **数值口径**：日均、阈值线、基线值、连续天数由标注人按 `input.daily` **手工算出**并写进 `expect`；`tests/gold/gold_test.go` 会用独立实现复算一遍并逐条比对——**标注数与数据对不上就是标注错误，不是引擎错误**。

## 防泄漏约定

- 样例来自**脱敏真实流水改写**与**人工构造的脏行**，**禁止**由规则生成器或判定引擎反向造数（自证循环：生成器按规则造数，规则当然全过）。
- 本目录的 `expect` 数值是**先写数、后写依据**，再由独立复算校验；不是跑引擎跑出来的。
- **生成数据只进 `tests/stress/`**：压力集由 `tests/stress/` 的生成器造（200 台设备 × 90 天 × 3 家厂商字段名变体 + 30 条脏行），只做规模与鲁棒性验证，**不参与通过判定**，任何准确率数字都不得引用压力集结果。
- 案例级用例（`cases.jsonl`）与规则级用例（`rules/*.yaml`）**物理分开**：前者按业务场景组织，后者按规则边界组织，两套都要全绿。

## 怎么用

| 消费方 | 用哪个文件 | 判定门槛 |
|---|---|---|
| 金标准对拍器（`reports/gold-matrix.*`） | `cases.jsonl` | precision ≥ 0.90、recall ≥ 0.85、**拒判率 = 0** |
| 离线规则单测 `rulecheck` | `rules/*.yaml` | 全绿，退出码 0 |
| 规模与鲁棒性 | `../stress/`（**不参与通过判定**） | 只看不崩、不超时、不重复 |

> 门槛写在 `spec.md` → 「金标准与判定门槛」。**未达标就回改规则，不改门槛。**

## 规则覆盖对照（案例集 ↔ 规则用例集）

规则用例集按**边界类型**分文件，案例集按**业务场景**分 —— 两套交叉覆盖同一条规则，
所以每条规则至少被两条用例钉住。下表「案例集条数」按 `cases.jsonl` 的 `expected_basis`
开头规则号统计，「规则集条数」按 `rules/*.yaml` 的 `exp_basis.rule_id` 统计。

| 规则 | 依据 | 案例集条数 | 规则集条数 | 合计 | 未覆盖？ | 钉住的是什么 |
|---|---|---|---|---|---|---|
| R1 使用量只认实际使用事实 | `domain/rules/医保违规负面清单.md` §3.6 | 0 | 2 | 2 | — | 台账写「在用」但没采到事实行 → 不得判使用正常；台账写「闲置」但事实行充足 → 不得判闲置 |
| R2 使用量可核算到单台设备 | `domain/rules/医保违规负面清单.md` §3.5 第 3 项 | 0 | 2 | 2 | — | 同型号同科室池内他机的用量不得并入本台算子；本台无事实行时不得借他机的量出结论 |
| R3 实体以资产台账为准 | 国卫医发〔2018〕8 号 十、查对制度 | 6 | 1 | 7 | — | 绑定命中 0 条 → 拒收计数；命中 ≥2 条 → 歧义队列，确认前不并入任何设备 |
| R4 不下「是否相适应」结论 | 国家医疗保障局令第 2 号 第九条（三） | 0 | 2 | 2 | — | 结论只给可核算的使用量事实与证据行，不出现配置面 / 问责字样 |
| R5 闲置判定阈值与持续天数 | **经验推断**（语料未收录，口径须设备科书面选定） | 44 | 11 | 55 | — | `for` 未满 / 恰满 / 复位后再 pending、阈值取等号不算低于、窗口长度、基线口径 |
| R6 判定范围排除 | **经验推断**（院内实操口径） | 24 | 5 | 29 | — | 调拨在途 / 返修停机 / 季节性停用 / 观察期未满；排除优先于数据不全 |
| R7 数据不全不出闲置结论 | 产品内一致性约束 | 6 | 5 | 11 | — | 采集缺口 / 脏行超阈 / 编码异常 / 基线为空 / 绑定歧义未决；数据齐全不得误报不完备 |
| **合计** | | **80** | **28** | **108** | **无未覆盖规则** | |

> **未覆盖规则：无。** R1 / R2 / R4 在案例集里条数为 0 是有意为之 —— 这三条不是「场景」，
> 而是「算之前先要钉住的口径」，按业务场景切不出独立用例，因此单独成
> `rules/r1_r2_r4_scope.yaml` 一份，把口径边界逐条钉死。

## 规则用例集的字段（`rules/*.yaml`）

用例格式借鉴源仓库离线规则单测的用例结构（`eval_time` / `group_name` / `alertname` /
`exp_alerts` / `exp_annotations`），**只借鉴格式、不复制代码**，本轮同构为设备域字段。

| 字段 | 类型 | 说明 |
|---|---|---|
| `case_id` | string | 规则用例编号（`R5-01` / `R6-03` / `R7-02` / `R1-01` …），全局唯一 |
| `eval_time` | string | 评估时点（本批统一 `2025-06-01T00:00:00Z`） |
| `group_name` | string | 分组名（本轮恒为 `device`） |
| `alertname` | string | 规则名（如 `R5-idle` / `R6-excluded` / `R7-insufficient`） |
| `device_code` | string | 设备编号 |
| `metric` | string | 指标名（本轮 `usage_count`） |
| `rule` | object | 判定参数：`window_days` / `threshold` / `for_days` / `baseline_algorithm` / `min_coverage_days` / `dirty_ratio_threshold` / `observation_days` |
| `window` | object | **窗口起止**：`days` / `start` / `end` / `baseline_start` / `baseline_end`；必须与 `daily` 和 `eval_time` 自洽 |
| `ledger` | object | 台账行：`status` / `install_date`（+ 可选 `model` / `dept_code` / `category`） |
| `peers` | array | 同类设备池（仅 `peer_median` 用）：`asset_no` / `model` / `dept_code` / `recent_avg` |
| `daily` | object | 日用量：`recent_start` + `recent[]`、`baseline_start` + `baseline[]`；**`null` 表示该天没有流水** |
| `ingest` | object | 接入质量（仅 R7 需要）：`dirty_rows` / `total_rows` / `encoding_errors` |
| `exp_alerts` | array | 期望结论：`verdict` / `basis_rule` / （按结论类型）`recent_avg` / `baseline_avg` / `threshold_line` / `exclusion_reason` / `reason` |
| `exp_basis` | object | **期望依据**：`rule_id` / `metric` / `baseline_algorithm` / `threshold` / `threshold_line` / `trailing_below_days` / `basis`（依据原文） |
| `exp_annotations` | object | 依据说明 + 案例集引用：`basis`（与 `exp_basis.basis` 同一句，两处必须一致）/ `ref_case`（指向 `cases.jsonl` 里真实存在的用例） |
| `must_not_conclude` | array | 该结论**不得**出现的字样（仅 R4 用）；用于把「不下配置面结论」钉成可执行断言 |

> `exp_basis` 里的 `threshold_line` 与 `trailing_below_days` 必须能被 `gold_test.go` 的独立
> 复算实现**重算出来** —— 这是「依据可核对」的地基，不是注释。

## 夹具自检

```bash
go test ./tests/gold/          # 夹具自身的完整性校验（规模 / 字段 / 算术复算 / 覆盖 / 隔离）
go test ./tests/stress/        # 压力集：确定性 / 规模 / 脏行 / 编码往返 / 隔离
```

`gold_test.go` 做六件事，**都是校验夹具本身**，不是判定内核的替身：

1. 用例集规模与负样本配额（80 例 / 负样本 50% / 七族逐条对齐）；
2. 字段齐全（每例都有依据、标注人、窗口、口径）；
3. **独立复算**标注数值（日均 / 基线 / 阈值线 / 连续天数 / 覆盖天数），与标注不符即报错；
4. 结论与数据自洽（`idle` ⟺ 非负样本；`excluded` 必须落在排除态；`insufficient_data` 必须真有缺口）；
5. 规则用例集的 `window` / `exp_basis` 与 `daily` 自洽，阈值线与连续天数能被复算；
6. 每条规则 R1–R7 覆盖 ≥2 条；R4 不得出现配置面字样；压力集与金标准无反向依赖。
