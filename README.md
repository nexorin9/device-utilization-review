# 医学装备科设备使用强度判定系统

> 医学装备科把厂商流水与资产台账对一遍，系统按统一口径持续判定每台设备的近期使用强度，把「近期基本没动过」的设备连同**原始流水行号**一起列出来；管理员在浏览器上逐条确认后，幂等派设备工单并把建议状态写回台账。

设备科每个月要交的《设备使用情况与闲置设备清单》，现在靠三套口径手工拼表：科室上报的 Excel、厂商的开机日志、检查量导出。拼一次两三个小时，结论还不可回指——评审会上被问「你怎么知道这台设备没在用」，只能回去翻原始表。

本系统把这条口径固化成一条常驻跑着的判定流水线：**一张表进**（厂商投递的流水文件与资产台账导出，UTF-8 与 GB18030 混编、缺列、多表头、脏行都有）→ **一条判定线**（按「近 N 天日均使用量 < 自身同期基线 × 阈值」逐台评估，命中项都带原始流水行号与命中条款）→ **一个人工确认点**（命中项一律是待确认建议，确认后才幂等派工单、写回台账）→ **一份可交材料**（月度清单每行可点回证据行，被驳回的项不进清单）。

## 适用场景 / 目标岗位

| 岗位 | 什么时候用 | 得到什么 |
|------|------------|----------|
| 医学装备科设备管理员 | 每周核台账、每月出《设备使用情况与闲置设备清单》时 | 一张带证据行号的判定清单：哪台设备近期基本没动、依据是哪几行流水；月底一条命令导出评审要交的那份清单（设备名称、科室、结论、确认人、工单号都在表上） |
| 设备科主管 | 定口径、年度配置盘点前 | 口径写在规则里（窗口、阈值、基线算法），改口径先过离线单测，不用重新拼表；外加一张绑定率体检表，看这套口径覆盖了多少台设备 |
| 临床科室设备联络员 | 收到闲置提示要回执或申诉时 | 每条提示附原始流水行，能当场核对是不是自己科室真没开机 |
| 信息科 | 采集接口与工单接口联调、日常运维 | 结构化错误码、接入脏行统计与数据缺口提示，不用翻日志猜 |

## 能力要点

- **口径统一到一条线上**：厂商流水、资产台账、检查量导出三套口径归一成同一种事实行，设备编号对不上台账的行单独计数，不混进别的设备。
- **每条结论都能点回原始行**：判定清单里每行带 `文件名:行号`，评审时直接翻到那几行原始流水；证据附页把这条结论**实际参与计算**的原始行连同保真原文逐行摆开。
- **月底要交的那份清单，一条命令导出来**：《设备使用情况与闲置设备清单》带设备名称、科室、结论、依据条款、证据行引用与确认人 / 工单号 / 处置状态；Excel 双击打开不乱码，**同一份输入两次导出逐字节一致**。
- **每条结论都挂着依据条款**：清单里带命中条款号、判定表达式原文、依据出处（文件 + 文号 + 条款）与官方原文摘录，以及这期用的口径版本——「凭什么说它闲置」有出处可查。
- **「装了没开机」与「数据没进来」分得开**：厂商平台对在网设备每天投一行，未开机那天数量为 0；整段没有行才是采集缺口——采集缺口时只出「数据不全」，不出闲置结论。
- **「用得少」与「现在不该用」分得开，脏数据不静默吞掉**：正在调拨、返修停机、季节性停用、刚装上还没观察够的设备，这一期不进闲置判定，单独列一张排除清单并写明每台的理由；编码混编、缺列、重复表头、非法时间逐类计数。
- **改口径有人把关、结论先跟人工对过账**：新口径要在离线规则用例集上全绿才准换；80 条设备科人工标注的判断逐条重跑，出一张混淆矩阵和三个数（精确率 / 召回率 / 拒判率），**把「数据不全」判成「闲置」的条数必须是 0**。

## 快速开始

> **上手三步**：① 起常驻服务 → ② 浏览器打开 `http://127.0.0.1:8420/` 看设备目录首屏 → ③ 点「命中项」逐条看证据、确认后派单。下面的依赖 / 安装配置 / 验证是这三步的前置条件；命令行是运维与跑批通道，不是日常主路径。

### 依赖

- Go ≥ 1.22（开发验证用 Go 1.26）与一个现代浏览器；无需数据库、无需 Docker、无需外网；前端零构建、零 CDN、零外部字体，部署只交付单文件二进制
- 唯一第三方依赖 `golang.org/x/text`（GB18030 解码，纯 Go，无 cgo）

### 安装与配置

常驻服务走配置文件。复制样例并按院内实际改；**凭据真值只从环境变量读**，配置文件里只出现键名：

```bash
cd device-utilization-review && make build   # 或 go build -o bin/device-utilization-review ./cmd/device-utilization-review
cp config/config.example.yaml config/config.yaml   # 改上游基址、目录、阈值；cp .env.example .env 填凭据
export DUR_SERVER_ADDR=127.0.0.1:8420              # 环境变量覆盖配置文件
```

| 配置项 | 默认值 | 说明 |
|--------|--------|------|
| `server.addr` | `127.0.0.1:8420` | 监听地址；默认只听本机，对外由院内反向代理承担 |
| `evaluation.window_days` / `threshold` | `30` / `0.3` | 近期窗口天数；闲置阈值比例（近期日均 < 基线 × 阈值） |
| `evaluation.for_days` / `observation_days` | `7` / `60` | 命中须连续满足的天数；新装设备观察期天数，未满不判闲置；`store.backend` = `sqlite`（或 `file` 零依赖后端）、`store.path` = `data/facts` |
| `rules.dir` / `dispatch.retry_seed` | `config/rules` / `20261126` | 声明式规则集目录；写回退避种子（同种子 → 同一串退避时刻，可复现） |

### 构建与验证

```bash
make test    # go test ./... 全部通过
make report  # 跑一遍竖切路径，产出 reports/verdicts.csv
```

### 启动服务，打开浏览器

```bash
# 起常驻服务：单进程同时挂「三种取数 + 判定 + 界面 + 派单」，数据到了用 SSE 推给界面
export DUR_WEB_TOKEN=$(openssl rand -hex 16)        # 界面令牌：没设时读接口开放、写接口拒绝
./bin/device-utilization-review serve --samples tests/samples --dept-names tests/samples/dept_names.csv --rule-set config/rules/idle-utilization.yaml --addr 127.0.0.1:8420
```

浏览器打开 `http://127.0.0.1:8420/`（带令牌的链接可以直接发给同事；筛选与排序落在 URL 上）：首屏是**设备目录**——左栏三级浏览树（科室 → 类别 → 设备），右上角绑定率与这一期的设备数，主表区是粘性表头的设备表（数值右对齐、每行带采集状态徽标）。点左栏「命中项」进第二屏，点任意一条命中，右栏摊开它的**原始流水行**（文件:行号 + 一字未改的原文）、命中的规则表达式与条款出处——看着证据再动手。其余视图：`/cardinality` 维度基数、`/interruptions` 采集中断、`/pending` 待绑定区、`/ambiguity` 歧义队列。

### 主命令速查

```bash
# 跑一遍判定：厂商流水 → 事实行 → 实体绑定 → 判定 → 带证据的清单
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv
# 导出月度清单与证据附页（与 report 同一批判定，口径不许漂）
go run ./cmd/device-utilization-review monthly --samples tests/samples --period 2025-06
# 看覆盖面 / 改完口径先跑离线单测（退出码反映结果）
go run ./cmd/device-utilization-review bindrate --samples tests/samples && go run ./cmd/device-utilization-review rulecheck --rules config/rules/idle-utilization.yaml --files tests/gold/rules
```

全部子命令、参数、接口端点与错误码见 **[docs/cli.md](docs/cli.md)**。

## 命令 / API / 配置说明

### 关键配置项

| 类别 | 项 | 说明 |
|------|----|------|
| 凭据位 | `DEVICE_GATEWAY_TOKEN` / `ASSET_TOKEN` / `ITSM_TOKEN` / `HIS_TOKEN` | 只从环境变量读，真值不落配置文件、不进版本库、不进日志；`.env.example` 只列键名 |
| 凭据位 | `DUR_WEB_TOKEN` | 界面令牌；**没设置时服务进入「本机模式」**——读接口开放，界面上不能派单（点「确认派单」得到 `DISPATCH_NOT_AVAILABLE`） |
| 完备度口径 | `completeness.min_coverage_days` / `dirty_ratio_threshold` / `require_adjudicated` | 「数据不全」怎么判，是一版要归档、要签字的口径，不在命令行参数里 |

### CLI 子命令 / 接口端点

| 命令或路径 | 用途 | 关键参数 |
|------------|------|----------|
| `serve` | 起常驻服务：浏览器打开即见主屏；单进程同时挂「三种取数 + 判定 + 界面 + 派单」，数据到了用 SSE 推给界面 | `--config` `--addr` `--samples` `--rule-set` `--refresh-interval` |
| `report` / `monthly` / `appendix` | 跑判定流水线出带证据的清单；导出月度清单（36 列，并上确认人 / 工单号 / 处置状态）与证据附页（每条命中一段原始流水行） | `--samples` `--out` `--threshold` `--at` `--period` `--write-log` |
| `baseline` / `baseline-compare` / `select-baseline` | 摆出参照系、三基线横向对比、登记并选定一版口径 | `--algorithm` `--window-days` `--denominator` `--by` `--list` |
| `bindrate` / `facts` / `retention` | 算绑定率（覆盖面，两个分母分开标注）；落事实库并记水位；保留期清理计划与执行 | `--snapshot-dir` `--compare-with` `--store` `--device` `--days` `--apply` |
| `check-rules` / `reload-rules` / `rulecheck` / `goldmatch` | 规则集加载校验（只加载不求值）、热更新闸门、离线规则单测、金标准对拍（混淆矩阵 + 三个数） | `--rules` `--cases` `--by` `--dry-run` `--files` `--out` `--override` |
| `dispatch-ticket` / `dispatch-log` / `dispatch-replay` / `writeback` | 人工确认后派工单、查派单台账与键冲突、待写回队列到点重投、把建议状态写回台账（`confirm` / `apply` / `revert` / `dismiss`） | `--device` `--asset` `--rule` `--confirmed-by` `--evidence` `--status` `--reason` `--dry-run` |
| `audit` / `doctor` / `check-config` / `collect` | 查审计链（校验完整性 + 按设备回放轨迹）、运行环境体检、只校验配置与凭据位、按配置真跑一轮取数 | `--chain` `--verify` `--device` `--config` `--source` `--json` |
| `GET /api/v1/devices` `/hits` `/evidence` `/cardinality` `/interruptions` `/pending` `/ambiguity` `/events` | 常驻服务的读接口与推流通道：界面上的每个数都来自判定层算出来的那一份 | `page` `sort` `dept` `verdict` `state` `q` |
| `POST /api/v1/hits/confirm` `/hits/dismiss` `/pending/confirm` `/ambiguity/adjudicate` | 写接口：**人工确认是唯一入口**，请求头带界面令牌 | 请求体带 `device_code` `asset_no` `rule_id` `evidence` `confirmed_by` / `reason` / `by` |

### 错误与降级

| 场景 | 表现 | 处理方式 |
|------|------|----------|
| 近期窗口流水天数不足 / 坏行占比超阈 | 数据有缺口，或采到了但剩下的数字不可信 | 该设备本期判 `insufficient_data`（数据不全），不出闲置结论；原因写明「近 30 天仅 20 天有流水，低于最低覆盖 25 天」，能直接指向补采集 |
| 厂商设备号在台账里查不到 / 被复用 | 命中 0 条 / 命中 ≥2 条 | 0 条拒收并计数，进待绑定区；≥2 条进歧义队列等人工裁决，**确认前不并入任何设备**；同期基线窗口没有流水时判 `insufficient_data`（样本不足），不拿 0 当基线去比 |
| 台账状态是调拨 / 返修 / 季节性停用 | 这台机器「用得少」是正常的 | 该设备这一期不进闲置判定，进排除清单并写明原因；台账标「闲置」的设备照常参与判定——它正是这套判定要找的对象 |
| 工单系统拒绝了这张单（HTTP 422）/ 审计链写不进去 | 上游对**内容**的判决，程序判不了；派单前置留痕失败 | 422 **不重试**，挂进冲突队列等设备科裁决，条目带上游原话；审计写不进去报 `AUDIT_WRITE_FAILED`，**这张单不派**——先落审计再调外呼 |
| 工单系统超时 / 连不上 / 5xx | 上游临时不可用 | 按指数退避重投（基数 200ms，每次翻倍，上限 2s），**每次重投带同一把幂等键**，不会多派一张；重投用尽落待写回队列，请求不丢 |
| 台账被设备科先改了（HTTP 409） | 我以为它是闲置、那边已经改成返修了 | **不覆盖别人的改动**：落 `ASSET_WRITE_CONFLICT`，进冲突队列把「本地期望状态」与「远端当前状态」并排摆出来等人裁决；台账没写成，状态就不记成 `dispatched` |

### 对接现有系统

已落地的对接面（请求与响应字段、错误码、重试与幂等语义见 [docs/interfaces.md](docs/interfaces.md)）：

| 对接位 | 方向 | 协议 | 凭据位（键名） | 本轮状态 |
|--------|------|------|----------------|----------|
| 设备采集接口 / 资产台账接口（权威实体源） | 入站 | HTTP/JSON | `DEVICE_GATEWAY_TOKEN` / `ASSET_TOKEN` | 已落地 |
| HIS 检查台次 | 入站 | 只读 SQL 视图优先，回退 HTTP 聚合计数 | `HIS_TOKEN` | 已落地 |
| 厂商文件投递 | 入站 | 目录投递（CSV / xlsx，UTF-8 与 GB18030 混编） | — | 已落地 |
| ITSM 工单派发 | 出站 | HTTP/JSON（带幂等键） | `ITSM_TOKEN` | **已落地**（真实协议 + 字段规范 + 幂等键 + 回执判据） |
| 资产台账状态回写 / 回查 | 出站 | HTTP/JSON（带幂等键） | `ASSET_TOKEN` | **已落地**（真实协议 + 409 冲突处置 + 撤回回退） |
| 工单关闭（撤回路径） | 出站 | HTTP/JSON | `ITSM_TOKEN` | **已落地**（原因必填；已关过按成功处理） |

凭据真值一律只从环境变量读；缺凭据时报 `CONFIG_MISSING_CREDENTIAL`（只含键名）并且**不发起任何请求**。真实院内端点本轮**未实连**（无院内凭据），以协议兼容性测试与代表性样例验证；`tests/` 下的脱敏样例与本地协议替身只用于验证，不是最终对接方式。

## 典型场景

### 场景 1：设备管理员月底在浏览器上逐条过一遍闲置提示

1. 打开 `http://127.0.0.1:8420/hits`，这一期每条判定建议一行，带近期日均、同期基线、阈值、**规则集版本**与处置状态；先按「结论 = 闲置嫌疑」筛一遍。
2. 点一行，右栏摊开它的**原始流水行**（文件:行号 + 保真原文）、命中的规则表达式与条款出处——结论只是建议，原始行才是不用信人也能复核的东西。
3. 看着证据确实不对：点「忽略这条」，**写明原因**并署名，处置状态当场变成「已驳回」，驳回不发工单但写进审计链。看着证据没问题：点「确认派单」填确认人，工单真发出去、工单号当场回显（**幂等**：再点一次不会多派一张）。

等价 CLI 一行备选（运维 / 跑批通道）：`go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv`

### 场景 2：主管改判定口径 —— 裁定基线、自检、闸门、热加载

1. 先跑**三基线横向对比表**：同一份样例上跑自身同期 / 同类设备同期 / 滚动中位数，每台一行，三种基线值 + 三种结论 + 结论是否相反并列；看「结论相反设备数」——裁定就落在这几台上。「数据不全」不参与相反判定：拿不出参照系与算出了不同的答案不是一回事。口径定下来后**登记成一版口径**（版本号 + 生效时间 + 选定人），写进规则 YAML。
2. 改完先跑 `check-rules`（只加载不求值，规则写坏了当场看见错在哪个文件的哪个字段），再跑一次闸门干跑：新口径在离线规则用例集上全不过就**不许换**，闸门逐条点名差在哪个字段。干跑放行才真换并归档；换不过来的话，**在跑的旧版本原样不动**。

等价 CLI 一行备选：`go run ./cmd/device-utilization-review baseline-compare --samples tests/samples/peers --out reports/baseline-compare.csv`

### 场景 3：主管想确认「这套判定跟当初人工认下的那批是不是一回事」

1. 跑金标准对拍：80 条人工标注逐条用产品判定内核重跑，比结论、理由归类与数值依据；出三个数——**精确率**（判成闲置的里有多少真该判闲置）、**召回率**（该判闲置的抓到了多少）、**拒判率**（人工标的数据不全 / 绑定歧义，产品却给出了结论的占比——这一条必须是 0）。对不上就翻误判清单：逐条给出用例编号、期望、实际、命中的条款与依据原文，回去改规则；**判不过回改规则，不改门槛**。

等价 CLI 一行备选：`go run ./cmd/device-utilization-review goldmatch --cases tests/gold/cases.jsonl --out reports/gold-matrix.json --md reports/gold-matrix.md`

### 场景 4：设备管理员确认一条后派工单，并把建议状态写回台账

1. 确认前先干跑一次，看清楚这张单子发出去长什么样（不发外呼、不落台账）；确认后派单：真发一条工单到工单系统，文案带设备标识、近期日均与基线的对比、证据行摘要和命中条款来源——临床科室不点进原始流水就能看明白依据，而且**不写违规问责字样**。
2. 工单派出去了，**台账上的状态还是「在用」**：回写台账时带 `status_source=product_suggestion`，标明是系统建议不是设备科拍板。台账五态由设备科改，本产品只建议不推进。结论被推翻时撤回：先关工单、再把台账状态退回回写前的值，**原因必填**。

等价 CLI 一行备选：`go run ./cmd/device-utilization-review dispatch-ticket --device VN-8821 --asset ZC-2021-0188 --rule R5-idle --confirmed-by "设备科 李工" --evidence "vendor_usage.csv:41" --dry-run`

### 场景 5：临床科室质疑一条闲置提示

1. 科室从工单或清单里看到某台设备被判闲置，点开工单里带的证据行摘要。
2. 设备科按 `evidence_row_refs` 里的 `文件名:行号`，直接翻到原始流水那几行——附页里那段原始行文本一字未改，可以逐字对；若显示设备在正常使用，科室在回执里写明行号，设备科复核后驳回该条（写明原因）或改口径重算。

等价 CLI 一行备选：`grep 'ZC-2021-0188' reports/verdicts.csv && sed -n '337,340p' tests/samples/vendor_usage.csv`

### 场景 6：评审会上被追问「这台凭什么说它闲置」

1. 设备科先出月度清单（结论），再出**证据附页**（结论背后的原始流水行）。
2. 附页是一份多表 xlsx：第一张是索引表（哪几段命中、各自对应清单第几行），其后每个命中一张表，段里逐行摆着这一条结论实际参与计算的原始流水行——来源文件、原始行号、事实时间、数量、归一后的维度，以及**一字未改**的原始行文本。
3. 评审时按命中 id 或清单行号定位到那一段，逐行核对：哪天开始掉的、掉到多少、当天厂商记的是几条，不用再去翻 CSV 找行号。已驳回的结论不进附页，「数据不全」的设备进清单但不进附页。

等价 CLI 一行备选：`go run ./cmd/device-utilization-review appendix --samples tests/samples --period 2025-06`

## 输出样例

全量产物样例（28 类）见 **[docs/examples.md](docs/examples.md)**。下面是三份代表性的。

### 判定清单与月度清单（`report` / `monthly` 子命令）

一条判定要能回答四个问题：结论是什么、凭什么这么说、拿哪几行算的、哪一版口径算的。下面两行是真实样例跑出来的（`vendor_usage.csv` 为脱敏样例）：

```csv
device_code,asset_no,verdict,basis_rule,basis_expr,basis_threshold,baseline_algorithm,baseline_value,recent_avg,window_start,window_end,evidence_row_refs
MD-0032,ZC-2022-0308,idle,R5-窄口径直算,avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3000,0.3000,self_prev_window,12.0000,2.0000,2025-06-01,2025-06-30,vendor_usage.csv:60 vendor_usage.csv:61 vendor_usage.csv:62 vendor_usage.csv:63
MD-0033,ZC-2021-0188,insufficient_data,R7-数据不全,coverage(usage_count[30d]) < 25,0.3000,self_prev_window,8.0000,0.0000,2025-06-01,2025-06-30,vendor_usage.csv:90 vendor_usage.csv:91 vendor_usage.csv:92 vendor_usage.csv:93
```

《设备使用情况与闲置设备清单》36 列表头，UTF-8 + BOM（Excel 双击打开不乱码），同一份输入两次导出逐字节一致。下面是 2026-06 期真实导出片段（为便于阅读只保留 13 列）：

```csv
period,device_code,asset_no,device_name,dept_name,verdict,recent_avg,baseline_value,threshold,basis_clause_id,evidence_count,evidence_refs,rule_set_version
2026-06,MD-0036,ZC-2019-0044,超声骨密度仪,骨密度室,not_idle,1.0333,2.0000,0.3000,R5,61,vendor_usage_20260630.csv:150 vendor_usage_20260630.csv:151 …,2026-01-20
2026-06,MD-0033,ZC-2021-0188,64排螺旋CT,影像科,insufficient_data,0.0000,8.0000,0.3000,R7,60,vendor_usage_20260630.csv:90 vendor_usage_20260630.csv:91 …,2026-01-20
```

### 终端运行摘要与真实运行证据留存

跑一次 `report` 打印的摘要——判定条数、结论分布、每条依据、脏行与编码回退计数、绑定率两个分母、排除理由都在里面：

```text
绑定率: 成功率 88.89%（8/9 台设备）｜歧义率 0.84%（4/477 行）｜拒收率 0.42%（2/477 行）；覆盖缺口 1 台（ZC-2020-0091）
判定: 8 条（闲置嫌疑 3 / 未闲置 3 / 数据不全 2 / 待裁决 0）
  闲置嫌疑 ZC-2022-0308（MD-0032）近期日均 2.00 / 基线 12.00，依据 R5；证据行 vendor_usage.csv:60 …63（另有 52 行因超出上限未列出）
排除(R6): 1 台设备这一期不进闲置判定 → ZC-2020-0091（MD-0035）台账状态 返修
```

真实运行证据留存：终端会话 [`docs/screenshots/final-terminal-session.txt`](docs/screenshots/final-terminal-session.txt)（服务起来 → 厂商投递 → 重算 → 导出清单，每步输出带真实错误码与行号引用，`bash tools/capture-terminal-session.sh` 可复现）、月度清单片段 [`docs/screenshots/final-monthly-list-fragment.csv`](docs/screenshots/final-monthly-list-fragment.csv)、界面截图 `docs/screenshots/final-*.png`。

## 概念 / 实测对照

### 视觉目标

结构化视觉目标卡见 [docs/concepts/visual-target.md](docs/concepts/visual-target.md)：深色监控台基调（高密度表格、粘性表头、`tabular-nums`、零装饰性动效），一屏一个主角是设备目录，主角自己那一下是**点开一条判定，右栏摊开它的原始流水行**。本项目运行环境不具备图像生成能力，`docs/concepts/` 内只有结构化视觉目标卡，没有伪造的效果图。

### 实测证据

下列截图由 headless Chrome 真跑 `serve` 子命令采集（`tools/shot.py` 走 Chrome DevTools Protocol，自己控制「什么时候截」——界面订阅着服务端推流的长连接，等「页面加载完」的截法在这里永远等不到），不是设计稿；七态（默认 / 悬停 / 按下 / 焦点可见 / 禁用 / 加载 / 空 / 错）的截图在 `docs/screenshots/state-*.png`，采集脚本 `bash tools/capture-states.sh` 可复现，悬停 / 按下 / 焦点三态是用真实鼠标与键盘事件制造的。

| 画面 | 截图 |
|------|------|
| 主屏满数据（命中项视图：8 条判定、粘性表头、数值右对齐、每行带证据行数与规则集版本） | ![主屏满数据](docs/screenshots/final-hits-full-1440.png) |
| **证据抽屉**：点开一条判定，右栏摊开原始流水行（行号 + 原文）、判定表达式、条款出处与窗口起止 | ![证据抽屉](docs/screenshots/final-evidence-drawer-1440.png) |
| 空态（处置筛「已驳回」本期为空，给「看设备目录」与「重新取数」两个下一步动作） | ![空态](docs/screenshots/final-hits-empty-1440.png) |
| 错态与加载态（取数掐断给错误码与「重试」入口；取数挂起停在骨架屏，都不给假结论） | ![错态](docs/screenshots/final-hits-error-1440.png) ![加载态](docs/screenshots/final-hits-loading-1440.png) |
| 四档宽度（抽屉打开时不遮主表）：1440 / 1024 / 768 / 390 | ![1440](docs/screenshots/final-hits-1440.png) ![1024](docs/screenshots/final-hits-1024.png) ![768](docs/screenshots/final-hits-768.png) ![390](docs/screenshots/final-hits-390.png) |
| 设备目录 / 维度基数 / 采集中断三视图（`/` `/cardinality` `/interruptions`） | ![设备目录](docs/screenshots/final-catalog-1440.png) ![维度基数](docs/screenshots/final-cardinality-1440.png) ![采集中断](docs/screenshots/final-interruptions-1440.png) |

> **诚实标注**：视觉目标是设计意图，上表是真实运行画面。目标描述的「点开一条判定，右栏摊开它的原始流水行与命中条款」这一形态**已经落地**：抽屉摊开的是判定层算出来的那一份证据行（原始行号 + 保真原文），条款出处与表达式原文一并摆出，确认派单与忽略在同一屏完成，Esc 关抽屉、焦点回到触发行。仍有差距的两条：一是证据行按上限截断（超出部分只给条数，完整展开要看 `appendix` 导出的证据附页）；二是工单系统接口在本机环境里**没有真实对接**——截图里的工单号来自本地协议替身（`tests/itsmstub`，仅用于验证），正式对接方式见「对接现有系统」与 `docs/interfaces.md`。

## 架构与数据流

```text
  厂商投递目录 / 设备采集接口 / 资产台账 / HIS 只读视图（视图不可用时回退聚合计数接口）
              │  四种入站形态 → 同一内部结构 FactRow{EntityKey,Metric,TS,Value,Source,RowRef}
              ▼
  ┌──────────────────────────────────────────────────────────┐
  │ internal/ingest → normalize → entity                    │
  │  编码探测·脏行计数 │ UTC/指标码归一 │ 一级键四路          │
  │  asset_no 为权威键；0 条→待绑定区  ≥2 条→歧义队列         │
  │  R6 排除态（调拨/返修/季节性停用/观察期未满）→ 不进判定   │
  └────────────────────────┬─────────────────────────────────┘
                           ▼
  ┌─────────────────────────────┐  ┌────────────────────────────┐
  │ internal/store               │  │ internal/verdict          │
  │ 按日分片 facts_YYYYMMDD       │  │ 近期窗口 vs 同期基线      │
  │ 幂等去重/整批回滚/水位        │  │ 覆盖度检查 + for 持续天数 │
  └─────────────────────────────┘  └────────────┬───────────────┘
                           reports/verdicts.csv（每行带证据行引用）
                           reports/exclusions.csv（每台为什么没判）
                              │ 同一批判定 + 同一批事实行
                              ▼
      reports/<期次>-设备使用情况与闲置设备清单.csv（36 列，BOM+UTF-8，可复现）
      reports/<期次>-设备使用强度证据附页.xlsx（一索引表 + 每命中一张表）
                              │ 人工逐条确认（唯一入口）│
                              ▼
       ITSM POST /api/v1/tickets（工单号落派单台账）
       PATCH /api/v1/assets/{asset_no}（写回建议状态）/ PATCH /api/v1/tickets/{no}（撤回关单）
```

详细的数据流、for 状态机迁移表、审计链字段表与三段边界见 [docs/architecture.md](docs/architecture.md)。

### 关键不变量

- **权威实体键唯一**：事实行的 `EntityKey` 只能是资产台账的 `asset_no`；厂商编号只作入口，不当身份。
- **歧义不合并**：命中 ≥2 条候选的流水不并入任何设备，进歧义队列等人工裁决——就近合并会把两台设备的使用量混成一台。
- **缺口不出结论**：近期窗口有效天数不足时只出「数据不全」，不产生闲置结论。
- **失败不静默改数据**：脏行只跳过并分类计数，不改写取值、不补零、不猜值；一批事实要么全落要么全不落。
- **证据可回指**：每条判定携带 `文件名:行号`，指向未经改写的原始行；清单列出的证据引用在附页里一条不少。
- **重投永远用同一把幂等键**：键在重投入口一次算好，不随重投次数变化——上游据此保证「重投不产生第二张工单」；重投用尽落待写回队列，请求不丢。
- **先写审计再外呼、产品只建议不推进**：审计落不下去就不发外呼，链只增不改；回写台账的是「建议状态」，台账五态由设备科推进。

## 安全与合规边界

- 判定结果是**待确认建议**：未经设备管理员逐条确认，不产生任何工单，也不改动台账状态；台账五态（在用 / 闲置 / 调拨 / 返修 / 报废）由设备科推进，本系统只提建议，不替科室改状态、不替科室定性。
- 工单正文里不写「违规 / 问责 / 追责」这类字样——这是内部核查建议，不是追责通知；本系统只提供可核算的使用量事实与证据行，不对「设备配置是否与实际服务功能相适应」下结论。

## 验收与自检

| 验收项 | 命令 | 期望结果 |
|--------|------|----------|
| 单元测试 | `go test ./...` | 全部通过（接入、编码、绑定、判定、导出可复现） |
| 端到端竖切跑通 | `go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv` | 判定 8 条（闲置嫌疑 3 / 未闲置 3 / 数据不全 2），摘要打印脏行 5 / 说明行 2 / 重复表头 1 / GB18030 回退 60 行；绑定率两个分母不混用：成功率 88.89%（8/9 台设备）、歧义率 0.84%（4/477 行）、拒收率 0.42%（2/477 行） |
| 月度清单导得出 | `go run ./cmd/device-utilization-review monthly --samples tests/samples --period 2025-06 --out /tmp/monthly.csv` | 落 36 列 CSV（表头 + 8 行数据），打印「清单 8 行：闲置嫌疑 3 / 数据不全 2」「证据引用共 64 条」 |
| Excel 打开不乱码 / 两次导出逐字节一致 | `head -c 3 /tmp/monthly.csv \| xxd`；同一命令导出两文件后 `cmp` | 前三字节 `ef bb bf`（UTF-8 BOM）；两份文件完全一致（排序定死、浮点定长四位、不含运行时刻） |
| 证据可点回原始流水 | `go test ./cmd/device-utilization-review/ -run TestAppendixCommandExportsEvidenceAppendix -v`；`grep 'ZC-2021-0188' reports/verdicts.csv` 后按行号 `sed -n '337,340p' tests/samples/vendor_usage.csv` | 附页每行的原始行号都 ≤ `vendor_usage.csv` 真实行数、原始行文本与原文件那一行**逐字相同**；清单里点回去看到的正是该设备的原始流水行 |
| 人工标注对得上 | `go run ./cmd/device-utilization-review goldmatch --cases tests/gold/cases.jsonl; echo $?` | 退出码 0；打印「逐项全对 80 条 ／ 有差异 0 条」与 precision 1.0000 / recall 1.0000 / 拒判率 0.0000 |
| 离线规则单测拦得住 | 把 `tests/gold/rules/r5_for_duration.yaml` 里 `R5-01` 的 `threshold_line` 改坏再跑 `rulecheck` | 退出码非 0，打印 `FAIL R5-01 …` 与「期望 5.0000，实际 3.0000」 |
| 改口径先过闸门 | `go run ./cmd/device-utilization-review reload-rules --rules config/rules/idle-utilization.yaml --cases tests/gold/rules --by "设备科 李工" --dry-run` | 用例没过就不换口径；在跑的旧版本原样不动 |
| 派单幂等 / 键冲突进队列 | `go test ./internal/dispatch/ -run 'TestSameKeyTwiceProducesOneLogRow\|TestSameKeyDifferentContentIsConflict' -v` | 同键派两次单：外呼 1 次、台账 1 行、第二次返回同一个工单号；同键不同内容报 `IDEMPOTENCY_KEY_CONFLICT` 进冲突队列，既有工单号原样保留 |
| 台账被改了不硬写 | 替身加 `--conflict-status` 后重跑 `writeback apply` | 报 `ASSET_WRITE_CONFLICT`，冲突队列 1 条待裁决，「本地期望状态」与「远端当前状态」并排；状态**不是** `dispatched`（台账没写成就不记成已派单） |
| 撤回能退回来 | `go run ./cmd/device-utilization-review writeback revert ... --reason "经核实设备在正常使用" --by "设备科 李工"` | 打印「已撤回（工单已关，台账状态已回退）」，远端台账状态回到 `在用` |
| 审计链可校验 | `go run ./cmd/device-utilization-review audit --chain data/audit/chain.jsonl --verify` | 打印「校验结果: 完好」；人为截短链文件后报 `truncated` 并以非 0 退出 |
| 人工拼表 vs 本产品 | `make benchmark` | 打印「人工拼表 2.36 小时 → 本产品 31 毫秒」「人工误报 5 台 / 漏报 2 台；本产品误报 0 台 / 漏报 0 台」 |

## 项目结构

```text
device-utilization-review/
├── cmd/device-utilization-review/   # 入口层：全部子命令的装配（report / monthly / appendix / serve / dispatch-ticket / writeback / audit / goldmatch / rulecheck …）
│   ├── main.go / evaluation.go      #   子命令分发与运行摘要 / 判定主路径共用装配（report 与 monthly 跑同一批判定，口径不许漂）
│   ├── monthly.go / appendix.go     #   月度清单导出 / 证据附页导出
│   ├── serve.go / collect.go        #   常驻服务入口 / 按配置真跑一轮取数
│   ├── dispatchticket.go / writeback.go / dispatchlog.go / dispatchreplay.go / baseline*.go
│   │                                #   派单 / 写回状态机 / 派单台账 / 待写回队列重投 / 参照系与口径归档
│   └── rulecheck.go / goldmatch.go / audit.go / doctor.go / rules.go / reload.go
│                                    #   离线规则单测 / 金标准对拍 / 审计链 / 体检 / 规则集校验与热更新
├── internal/
│   ├── ingest/                      # 取数：事实行结构、CSV 读取、四个 adapter（文件投递 / 设备采集 / 资产台账 / HIS）、背压队列、部分成功
│   ├── normalize/                   # 时间戳与数量归一、厂商指标码映射、模板改写
│   ├── entity/                      # 权威实体键绑定（一级键 / 二级归并 / 歧义队列 / 拒收）、台账状态映射、R6 排除态、绑定率聚合与日快照
│   ├── store/                       # 事实存储：Store 接口 + SQLite 后端 + 纯标准库文件后端（按日分片、幂等去重、整批回滚、水位、保留期清理）
│   ├── verdict/ / report/ / baseline/ / rules/
│   │                                #   窄口径判定与证据行引用 / 月度清单与证据附页装配 / 同期基线三种参照系 / 规则引擎（DeviceQL、版本化、热更新闸门、for 持续天数状态机）
│   ├── dispatch/ / audit/           # 出站写回：幂等键、台账、冲突队列、退避重投、并发闸门 / 审计链：哈希链、链外锚点、轨迹回放
│   └── goldmatch/ rulecheck/ doctor/ benchmark/ xlsx/ errcode/ config/ web/
│                                    #   金标准对拍 / 离线规则单测 / 环境体检 / 人工拼表对照 / xlsx 写出器 / 统一错误码 / 配置装载 / 常驻服务浏览器面
├── web/static/                      # 界面资源（go:embed 进二进制，部署只交付单文件）：index.html / styles.css / app.js + icons/lucide.svg 本地图标 sprite
├── design-system/tokens.css / assets.go   # 设计令牌唯一真源（深色默认 + 浅色组）/ go:embed 把令牌与 web/static 编译进二进制
├── tests/
│   ├── samples/ / gold/ / stress/   # 脱敏样例（厂商流水含脏行与混编 + 台账导出 + 名录 + 科室映射）/ 金标准夹具（80 条人工标注 + 28 条规则用例集，参与通过判定）/ 压力集（不参与通过判定）
│   └── itsmstub/ assetstub/         # 协议替身：只用于验证，不是最终对接方式
├── docs/
│   ├── cli.md / examples.md         # 命令与配置参考 / 28 类产物的真实输出样例
│   ├── interfaces.md                # 正式对接规范：四入站 + 四出站端点字段表、错误码表、重试与幂等语义
│   ├── architecture.md              # 主路径数据流、for 状态机迁移表、审计链字段表、三段边界
│   ├── DESIGN.md / ui-stack.md      # 令牌清单与字号阶梯 / UI 六项技术选型决策
│   └── concepts/ / screenshots/     # 结构化视觉目标卡 / 真实运行截图（headless Chrome 真跑采集）
├── config/ / tools/                 # 运行参数样例 + 声明式规则集目录 / 采集脚本（截图、七态、终端会话）
├── .env.example / qrcode.jpg        # 凭据位键名（只列键名与用途，不写真值）/ 关注公众号二维码
├── go.mod / go.sum / Makefile       # 依赖、构建与验证入口
└── README.md
```

## License

MIT

---

## 关注我们

欢迎扫码关注公众号，获取项目更新与交流加群：

![关注我们](qrcode.jpg)