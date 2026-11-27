# 命令与配置参考

> 本文是 [README](../README.md) 的配套参考：全部子命令、配置项、接口端点、错误码与降级行为。
> 日常用法看 README；需要查某个参数、某个端点或某个错误码时查这里。

## 目录

- [常用命令速查](#常用命令速查)
- [关键配置项](#关键配置项)
- [CLI 子命令 / 接口端点](#cli-子命令--接口端点)
- [错误与降级](#错误与降级)
- [对接现有系统](#对接现有系统)

---

## 常用命令速查


```bash
# 跑一遍判定：厂商流水 → 事实行 → 实体绑定 → 判定 → 带证据的清单
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv

# 导出设备科每月要交的那份《设备使用情况与闲置设备清单》（与 report 同一批判定）
go run ./cmd/device-utilization-review monthly --samples tests/samples \
  --dept-names tests/samples/dept_names.csv --period 2025-06

# 导出这份清单的证据附页：每条命中一段原始流水行（xlsx 多表）
go run ./cmd/device-utilization-review appendix --samples tests/samples \
  --dept-names tests/samples/dept_names.csv --period 2025-06

# 复现某个历史时点的判定
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts-2025-06.csv --at 2025-06-30

# 换口径重算（阈值收紧到 20%）
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts-tight.csv --threshold 0.2

# 换观察期（新装设备观察 90 天才进闲置判定；0 = 不启用观察期过滤）
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv --observation-days 90

# 把这一期的判定写进审计链（只增不改；同一设备同一规则同一窗口不重复写）
go run ./cmd/device-utilization-review report --samples tests/samples \
  --out reports/verdicts.csv --audit-chain data/audit/chain.jsonl

# 回放一台设备的完整轨迹（命中 → 确认 → 派单 → 撤回），并校验链完整性
go run ./cmd/device-utilization-review audit --chain data/audit/chain.jsonl --device VN-8821
go run ./cmd/device-utilization-review audit --chain data/audit/chain.jsonl --verify

# 人工确认一条命中 → 把建议状态写回资产台账（幂等，不重复写）
go run ./cmd/device-utilization-review writeback confirm \
  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle --rule-set-version 2026-01-15 \
  --window-start 2026-05-01 --window-end 2026-05-30 \
  --confirmed-by "设备科 李工" --status 闲置 --evidence vendor_usage.csv:41

go run ./cmd/device-utilization-review writeback apply \
  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle --rule-set-version 2026-01-15 \
  --window-start 2026-05-01 --window-end 2026-05-30 \
  --ticket-no ITSM-000001 --status 闲置 --evidence vendor_usage.csv:41

# 结论被推翻 → 关工单 + 台账状态退回回写前的值（原因必填）
go run ./cmd/device-utilization-review writeback revert \
  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle --rule-set-version 2026-01-15 \
  --window-start 2026-05-01 --window-end 2026-05-30 \
  --reason "经核实设备在正常使用" --by "设备科 李工"

# 查这台设备这一期的写回台账（走到哪一步、台账状态是谁改的）
go run ./cmd/device-utilization-review writeback status \
  --device VN-8821 --rule R5-idle --window-start 2026-05-01 --window-end 2026-05-30

# 看这套口径覆盖了多少台设备（两个分母分开标注）
go run ./cmd/device-utilization-review bindrate --samples tests/samples

# 主管问「这套判定比人工拼表快多少、准多少」：跑对照，落 reports/benchmark.md
make benchmark

# 先把参照系摆出来：每台设备的同期基线、近期日均、阈值线、基线窗口缺了哪几天
go run ./cmd/device-utilization-review baseline --samples tests/samples

# 同一批事实从库里取数算基线（跑批口径；可换对齐方式与分母口径对照）
go run ./cmd/device-utilization-review baseline --store data/facts --alignment weekday --denominator valid_days

# 换一种参照系：跟同型号同科室的设备池横向比（补上「一直很闲、比不出来」的盲区）
go run ./cmd/device-utilization-review baseline --algorithm peer_window --samples tests/samples/peers

# 第三种参照系：跟本机历史滚动窗口的中位数比（抗单次异常尖峰）
go run ./cmd/device-utilization-review baseline --algorithm rolling_median --samples tests/samples/peers --window-days 14

# 三种参照系并排摆成一张表：同一份样例跑三遍，统计结论相反的设备数（主管裁定口径用）
go run ./cmd/device-utilization-review baseline-compare --samples tests/samples/peers --out reports/baseline-compare.csv

# 口径由设备科书面选定：登记并生效一版（版本号、生效时间、选定人一起归档）
go run ./cmd/device-utilization-review select-baseline --algorithm rolling_median --by "设备科 李工" --window-days 14 --threshold 0.3

# 看当前生效的是哪一版口径、历史留痕（不改任何东西）
go run ./cmd/device-utilization-review select-baseline --list

# 把厂商投递的流水落进事实库（按日分片），记水位，并回查某台设备最近一次使用
go run ./cmd/device-utilization-review facts --samples tests/samples --store data/facts --device ZC-2022-0308

# 看保留期清理打算删哪几片、为什么别的留下（只出计划，不动数据）
go run ./cmd/device-utilization-review retention --store data/facts --days 180

# 确认计划无误后真的删（删前必须确认水位已走过这一片）
go run ./cmd/device-utilization-review retention --store data/facts --days 180 --apply

# 跑真实规模的容量用例：写入行数、查询行数与耗时
go run ./cmd/device-utilization-review capacity --store data/capacity --out reports/capacity.json

# 改完规则 YAML 先自检：加载并校验声明式规则集（只加载不求值）
go run ./cmd/device-utilization-review check-rules --rules config/rules

# 改完口径先跑离线规则单测：逐条 pass / fail，有没过退出码非 0
go run ./cmd/device-utilization-review rulecheck --rules config/rules/idle-utilization.yaml --files tests/gold/rules

# 部署完先体检：配置、目录、凭据位、存储可写性、规则集能不能装（缺什么写什么）
go run ./cmd/device-utilization-review doctor --config config/config.yaml

# 改完口径先干跑一次闸门：离线规则用例集过不过（不换口径、不落档案）
go run ./cmd/device-utilization-review reload-rules --rules config/rules/idle-utilization.yaml --cases tests/gold/rules --by "设备科 李工" --dry-run

# 闸门全绿才真换：归档这一版（记谁改的、改了哪些字段）并设为生效版本
go run ./cmd/device-utilization-review reload-rules --rules config/rules/idle-utilization.yaml --cases tests/gold/rules --by "设备科 李工" --summary "阈值口径调整"

# 回看归档过的版本与变更留痕：哪一版在什么时候生效、谁改的、改了哪些字段
go run ./cmd/device-utilization-review rules-history --versions data/rule-versions

# 派工单前先干跑：把将要发出去的工单文案打出来看一眼（不发外呼、不落台账）
go run ./cmd/device-utilization-review dispatch-ticket --device VN-8821 --asset ZC-2021-0188 \
  --rule R5-idle --rule-set-version idle-utilization@v3 --window-start 2026-10-20 --window-end 2026-11-18 \
  --confirmed-by "设备科 李工" --suggested-action "核实实际使用情况" --evidence "vendor_usage.csv:41" --dry-run

# 人工确认后真派工单（令牌只从 ITSM_TOKEN 环境变量读）；同一把幂等键重跑不会多派一张
ITSM_TOKEN=$ITSM_TOKEN go run ./cmd/device-utilization-review dispatch-ticket --device VN-8821 \
  --asset ZC-2021-0188 --rule R5-idle --rule-set-version idle-utilization@v3 \
  --window-start 2026-10-20 --window-end 2026-11-18 --confirmed-by "设备科 李工" \
  --suggested-action "核实实际使用情况；确认长期闲置后按设备科流程走调拨或报废" \
  --evidence "vendor_usage.csv:41,vendor_usage.csv:42"

# 按配置真跑一轮取数（设备采集 / 资产台账 / HIS），看事实行与脏行统计
go run ./cmd/device-utilization-review collect --config config/config.yaml --source all

# 只校验配置与凭据位，不启动服务
go run ./cmd/device-utilization-review check-config --config config/config.example.yaml

# 查这台设备这一期派过单没有、工单号是多少；--all 列全部，--conflicts 列待裁决的冲突
go run ./cmd/device-utilization-review dispatch-log --log data/dispatch/dispatch-log.json --all

# 上游抖了没派出去的单：先干跑看待写回队列（不发外呼），到点再重投（同一把幂等键）
go run ./cmd/device-utilization-review dispatch-replay --pending data/dispatch/pending.json --dry-run
go run ./cmd/device-utilization-review dispatch-replay --pending data/dispatch/pending.json

# 金标准对拍：80 条人工标注逐条重跑，出混淆矩阵与 precision / recall / 拒判率
go run ./cmd/device-utilization-review goldmatch --cases tests/gold/cases.jsonl \
  --out reports/gold-matrix.json --md reports/gold-matrix.md --mistakes reports/gold-mistakes.jsonl

# 模拟改了口径之后，这批人工结论还成不成立（阈值压到 2%，退出码非 0）
go run ./cmd/device-utilization-review goldmatch --override /tmp/broken.yaml

# 让判定绑定到规则集的版本上（判定清单里能看到是哪一版口径算出来的）
go run ./cmd/device-utilization-review report --samples tests/samples --out reports/verdicts.csv --rule-set config/rules/idle-utilization.yaml

# 跑单测
go test ./...

# 起常驻服务，浏览器打开 http://127.0.0.1:8420/ 看主屏
go run ./cmd/device-utilization-review serve --addr 127.0.0.1:8420

# 用样例数据起服务（判定、界面、推流一起跑起来）
go run ./cmd/device-utilization-review serve --samples tests/samples \
  --dept-names tests/samples/dept_names.csv --addr 127.0.0.1:8420

# 界面上确认一条闲置提示 → 幂等派工单（令牌只从环境变量读）
export DUR_WEB_TOKEN=（部署时注入的界面令牌）
curl -X POST http://127.0.0.1:8420/api/v1/hits/confirm \
  -H "Authorization: Bearer $DUR_WEB_TOKEN" -H "Content-Type: application/json" \
  -d '{"device_code":"MD-0032","asset_no":"ZC-2022-0308","rule_id":"R5",
       "rule_set_version":"2026-01-15","window_start":"2025-06-01","window_end":"2025-06-30",
       "evidence":["vendor_usage.csv:60"],"suggested_action":"核实近期使用情况",
       "confirmed_by":"设备科 李工"}'
```

---

## 关键配置项

**凭据位（只从环境变量读，真值不落配置文件、不进版本库、不进日志）**

| 环境变量 | 默认值 | 说明 |
|----------|--------|------|
| `DEVICE_GATEWAY_TOKEN` | 无 | 设备采集接口凭据（本轮尚未接入） |
| `ASSET_TOKEN` | 无 | 资产台账接口凭据（本轮尚未接入） |
| `ITSM_TOKEN` | 无 | 工单系统凭据（本轮尚未接入） |
| `HIS_TOKEN` | 无 | HIS 只读接口凭据（本轮尚未接入） |

`.env.example` 只列这四个键名与用途说明；真值由院内信息科在部署环境注入。

**运行参数（`config/config.yaml`，样例见 `config/config.example.yaml`）**

| 配置项 | 默认值 | 说明 |
|--------|--------|------|
| `server.addr` | `127.0.0.1:8420` | 监听地址；默认只听本机，对外由院内反向代理承担 |
| `ingest.device_gateway_base_url` | 无（必填） | 设备采集接口基址 |
| `ingest.asset_base_url` | 无（必填） | 资产台账接口基址（权威实体源） |
| `ingest.itsm_base_url` | 无（必填） | 工单接口基址 |
| `ingest.his_base_url` / `ingest.his_view` | 无 | HIS 聚合计数接口基址 / 只读视图名 |
| `ingest.his_dsn` / `ingest.his_sql_driver` | 空 / `oracle` | HIS 只读视图连接串（`${ENV}` 占位在连接时从环境变量取真值）/ 数据库驱动名；视图不可用时自动回退聚合计数接口 |
| `ingest.usage_inbox_dir` | `data/usage-inbox` | 厂商文件投递目录 |
| `store.backend` | `sqlite` | 事实存储后端：`sqlite`（纯 Go 无 cgo，库文件落 `store.path/facts.db`）或 `file`（纯标准库 JSONL 分片，零依赖，内网装不上驱动时用；分片落 `store.path/facts_YYYYMMDD.jsonl`）—— 两套行为一致，切换不改业务代码 |
| `store.path` | `data/facts` | 事实存储路径（按日分片） |
| `store.shard_days` | `1` | 分片粒度（天）：1 = 按日分片，库表名带日期（`facts_20251119`） |
| `store.retention_days` | `180` | 分片保留期（天）：超出保留期的日分片待清理（删前还要确认水位已走过这一片） |
| `store.min_keep_shards` | `2` | 保底保留的最新分片数：基线要跟上一期比，全清了就没得算 |
| `evaluation.window_days` | `30` | 近期窗口天数（基线窗口等长） |
| `evaluation.threshold` | `0.3` | 闲置阈值比例：近期日均 < 基线 × 阈值 |
| `evaluation.for_days` | `7` | 持续天数下限：命中须连续满足才进 firing |
| `evaluation.baseline_algorithm` | 空（不启用） | 基线算法；留空表示闲置规则不启用 —— 口径不替科室选 |
| `evaluation.observation_days` | `60` | 新装设备观察期天数，未满不判闲置 |
| `rules.dir` | `config/rules` | 声明式规则集目录 |
| `report.out_dir` | `reports` | 月度清单与证据附页导出目录 |
| `dispatch.retry_attempts` | `3` | 写回层总尝试次数（含首次外呼）：5xx 与超时才重投；上游拒绝（422）与台账被改（409）不重投，直接进冲突队列等人裁决 |
| `dispatch.retry_base_delay` | `200ms` | 首次退避基数：第 n 次退避等 `base × 2^(n-1)` |
| `dispatch.retry_max_delay` | `2s` | 单次退避上限（指数增长的天花板） |
| `dispatch.retry_seed` | `20261126` | 抖动种子：同种子 → 同一条退避序列（可复现、可交材料）；换种子 → 换一条序列（把同时重投错开） |
| `dispatch.retry_jitter_ratio` | `0.2` | 抖动比例（相对本次退避时长，0 ~ 1）：0 = 不抖动 |
| `dispatch.pending_queue_path` | `data/dispatch/pending.json` | 待写回队列路径：重投用尽后请求落这里，等下一轮到点再投 |
| `dispatch.pending_queue_capacity` | `500` | 待写回队列容量上限（条）：满了报可重试错误且本条不受理，请求不丢 |

同一份配置跑多台机器时，可用 `DUR_*` 环境变量覆盖
（如 `DUR_SERVER_ADDR`、`DUR_EVALUATION_THRESHOLD`）；空值视为未设置，不覆盖。

**配置错误一律结构化报错，不 panic**：

| 错误码 | 含义 |
|--------|------|
| `CONFIG_FILE_NOT_FOUND` | 配置文件不存在 |
| `CONFIG_INVALID_YAML` | 配置文件不是合法 YAML |
| `CONFIG_UNKNOWN_FIELD` | 配置项名写错（不静默忽略） |
| `CONFIG_MISSING_FIELD` | 必填项缺失 |
| `CONFIG_INVALID_VALUE` | 取值越界（如阈值不在 `(0,1]`） |
| `CONFIG_PATH_NOT_FOUND` | 配置声明的目录不存在 |
| `CONFIG_MISSING_CREDENTIAL` | 凭据环境变量未设置或为空 |

**存储层错误码（事实库写不进去与上游取不到数是两回事，排查时先分清）**

| 错误码 | 含义 | 处理方式 |
|--------|------|----------|
| `STORE_UNAVAILABLE` | 事实库打不开（存储目录不存在、无写权限、库文件损坏到读不出来） | 修目录与权限后重试；不可重试 |
| `STORE_WRITE_FAILED` | 写入失败（磁盘写不进去、空间不足、库被锁） | 退避后重投；库被设为只读时不可重试 |
| `STORE_SHARD_CORRUPT` | 某个日分片结构不对（缺列 / 不是事实表） | 报出坏分片名，该分片要重建；整批已回滚，库里没有半批数据 |
| `STORE_BATCH_REJECTED` | 一批事实行被整批拒绝（字段不合法 / 事务中途失败回滚） | 一条都没落库；按错误信息里的行号修数据后重投 |
| `STORE_WATERMARK_INVALID` | 水位记录不合法（来源为空、文件型缺路径、游标型缺游标） | 补齐水位字段；不写库 |
| `STORE_QUERY_FAILED` | 查询失败（SQL 报错或某个分片读不出来） | 重投一次；持续失败要看分片是否损坏 |

**规则集错误码（规则 YAML 写坏了，指出哪个文件的哪个字段）**

| 错误码 | 含义 | 处理方式 |
|--------|------|----------|
| `RULE_SET_FILE_NOT_FOUND` | 规则集文件或目录不存在 | 核对 `rules.dir` 与部署目录 |
| `RULE_SET_INVALID_YAML` | 文件不是合法 YAML | 按报错行号改缩进与引号 |
| `RULE_SET_FIELD_MISSING` | 少了必填字段（含「键在但值为空」） | 按报错里的字段路径补上；**没有默认值**，缺就是缺 |
| `RULE_SET_FIELD_TYPE_INVALID` | 字段类型不对（该写数字的写了文本） | 按报错里的字段路径改类型 |
| `RULE_SET_FIELD_UNKNOWN` | 出现了不认识的字段（多半是拼错了） | 按报错点名的字段名改；拼错的字段等于没写 |
| `RULE_SET_THRESHOLD_OUT_OF_RANGE` | 阈值不在 `(0, 1]` | 回到设备科书面选定的口径改 |
| `RULE_SET_BASELINE_UNKNOWN` | 基线算法名未登记 | 换成 `self_prev_window` / `peer_window` / `rolling_median` 之一 |
| `RULE_SET_EXCLUSION_UNKNOWN` | 排除态未登记 | 只用「调拨在途 / 返修停机 / 季节性停用 / 观察期未满」四类 |
| `RULE_SET_FOR_INVALID` | 持续时长写坏了（写法不对或超过 365d） | 写成 `30d` / `72h` / `1w` 这类「数字+单位」 |
| `RULE_SET_ID_INVALID` / `RULE_SET_ID_DUPLICATE` | 规则 id / 规则集 id 不合法或重复 | 改 id；重复的 id 会让审计链分不清是哪条规则出的结论 |
| `RULE_SET_VERSION_INVALID` / `RULE_SET_EFFECTIVE_AT_INVALID` | 版本号或生效时间写坏了 | 版本号非空、生效时间用 RFC3339 |
| `RULE_SET_ID_MISMATCH` | 规则集 id 与文件名对不上 | 文件名即规则集 id，改一处就行 |
| `RULE_LEX_ERROR` / `RULE_SYNTAX_ERROR` | 判定表达式写坏了（带行列号） | 按报错行列号改表达式 |

## CLI 子命令 / 接口端点

| 命令或路径 | 用途 | 关键参数 |
|------------|------|----------|
| `report` | 跑判定流水线，产出带证据行号与命中条款的判定清单与排除清单 | `--samples` `--out` `--window-days` `--threshold` `--min-coverage` `--at` `--observation-days` `--ledger` `--roster` `--mapping` `--adjudications` `--adjudicate` `--adjudicated-by` `--rule-set` `--rule-id` `--include-ambiguous` |
| `monthly` | 导出设备科每月要交的那份《设备使用情况与闲置设备清单》：每行带设备名称、科室、结论中文、依据条款与证据行引用（点得回原始流水行），并把确认人、工单号、处置状态（待确认 / 已派单 / 已驳回）并上。UTF-8 + BOM 的 CSV，Excel 直接打开不乱码；**同一份输入两次导出逐字节一致**（排序确定、浮点定长、不含运行时刻），归档时说得清哪份算数。判定与 `report` 是同一批（同一套装配），口径不许漂 | `--samples` `--out`（缺省按期次生成 `<期次>-设备使用情况与闲置设备清单.csv`）`--out-dir` `--period`（YYYY-MM，缺省按判定窗口结束日推导）`--write-log`（写回台账路径，用来并上确认人 / 工单号 / 处置状态；文件不存在时全列为「无人处理」）`--dept-names`（科室代码→名称映射 CSV，可选）`--window-days` `--threshold` `--min-coverage` `--at` `--observation-days` `--ledger` `--roster` `--mapping` `--adjudications` `--adjudicate` `--adjudicated-by` `--rule-set` `--rule-id` `--include-ambiguous` |
| `appendix` | 导出月度清单的**证据附页**：每条命中一段（一个工作表），段里是这条结论背后**实际参与计算**的原始流水行 —— 来源文件、原始行号、事实时间、数量、归一后的维度，以及**保真不改写**的原始行文本；每段带**命中 id**（资产编号\|厂商编号\|规则 id\|窗口起\|窗口止，与派单幂等键同一把钥匙）与**清单行号**，能从附页点回清单那一行。未闲置、数据不全、被驳回的项**不进附页**。多表 xlsx（一张索引表 + 每命中一张表），Excel / WPS 直接打开；纯标准库写出，不引第三方依赖。判定与 `report` / `monthly` 是同一批，口径不许漂 | `--samples` `--out`（缺省按期次生成 `<期次>-设备使用强度证据附页.xlsx`）`--out-dir` `--period`（YYYY-MM，缺省按判定窗口结束日推导）`--write-log`（写回台账路径，用来并上确认人 / 工单号 / 处置状态）`--dept-names`（科室代码→名称映射 CSV，可选）`--max-rows-per-hit`（每段最多展开多少行原始流水，0 = 不限；超出的条数记进「清单未列出」）`--window-days` `--threshold` `--min-coverage` `--at` `--observation-days` `--ledger` `--roster` `--mapping` `--adjudications` `--adjudicate` `--adjudicated-by` `--rule-set` `--rule-id` `--include-ambiguous` |
| `bindrate` | 算绑定率（覆盖面）：绑定成功率按设备算、歧义率与拒收率按行算，两个分母分开标注；可按日落快照并与历史快照对比 | `--samples` `--ledger` `--roster` `--mapping` `--adjudications` `--snapshot-dir` `--date` `--compare-with` `--from` `--to` `--json` |
| `baseline` | 摆出判定用的参照系：逐台设备算同期基线（近期日均、基线日均、阈值线、基线窗口起止、有效采样天数、缺采样天数、最长连续缺口、是否截断）；两条取数路径（投递目录现算 / 事实库取数）；三种参照系（`--algorithm self_prev_window` 自身同期 / `peer_window` 同类设备同期（横向比同型号同科室的设备池）/ `rolling_median` 滚动中位数（近 N 段窗口日均的中位数，抗单次尖峰））；口径可从设备科选定的版本档案里取 | `--samples`（投递目录现算）`--store`（事实库取数）`--backend`（`sqlite` / `file`）`--device` `--metric` `--source` `--algorithm`（`self_prev_window` / `peer_window` / `rolling_median`）`--window-days` `--window-count`（滚动中位数取几段窗口）`--denominator`（`valid_days` / `natural_days`）`--alignment`（`weekday` / `adjacent`）`--min-sample-days` `--max-gap-days` `--threshold` `--at` `--peer-min-pool`（参照设备台数下限）`--peer-trim-quantile`（池内离群截尾分位数）`--peer-window-days`（参照窗口天数，0 = 与近期窗口同长）`--archive`（基线口径档案目录）`--selection-version`（指定用哪一版口径）`--observation-days` `--json` |
| `baseline-compare` | 三基线横向对比表：同一份样例上跑三种参照系，每台设备一行，给出三种基线值、三种结论，并统计**结论相反的设备数**（按算法对、按相反类型分组）；CSV 供评审引用、JSON 供界面展示。落盘不带墙钟时间：同一份输入两次跑逐字节一致 | `--samples`（投递目录现算）`--store`（事实库取数）`--backend` `--metric` `--source` `--window-days` `--window-count` `--denominator` `--alignment` `--threshold` `--min-coverage-days` `--min-sample-days` `--max-gap-days` `--peer-min-pool` `--peer-trim-quantile` `--peer-window-days` `--observation-days` `--at` `--out`（CSV 路径）`--json-out`（JSON 路径，缺省与 CSV 同名换后缀）`--json`（结果打到标准输出） |
| `select-baseline` | 登记并选定一版基线口径：算法、窗口天数、分母口径、对齐方式、阈值、滚动段数写进这一版，连同版本号、生效时间与选定人归档；换算法就是换版本，谁在什么时候从哪种改成哪种、哪些参数动了，全部落进可校验的追加式审计链。加 `--list` 只看当前生效版本与历史留痕 | `--algorithm`（`self_prev_window` / `peer_window` / `rolling_median`，必填）`--by`（选定人，必填）`--version`（版本号，缺省按生效日期自动生成）`--effective-at` `--window-days` `--window-count` `--denominator` `--alignment` `--threshold` `--min-sample-days` `--max-gap-days` `--summary` `--archive`（口径档案目录）`--list` |
| `facts` | 把厂商投递的流水落进本地事实库（按日分片 + 索引），记各来源读到第几行的水位与覆盖时点；重启后按水位续跑（已消费过的行不重复处理），并可按设备回查窗口内条数与最近一次使用 | `--samples` `--store` `--backend`（`sqlite` / `file`）`--config` `--device` `--window-days` `--resume` / `--no-resume` `--json` |
| `retention` | 保留期清理：先出计划（哪几片删、哪几片留、为什么留），加 `--apply` 才真删；没记过水位时一片都不删 | `--store` `--backend` `--config` `--days` `--min-keep` `--shard-days` `--apply` `--json` |
| `capacity` | 容量用例：按真实规模写入事实并按设备与窗口回查，打印写入行数、查询行数与耗时 | `--store` `--backend` `--devices` `--days` `--vendors` `--samples-per-day` `--out` `--json` |
| `serve` | 起常驻服务：浏览器打开即见主屏；单进程同时挂「三种取数 + 判定 + 界面 + 派单」，数据到了用 SSE 推给界面（不用守着页面按刷新） | `--config`（缺省 `config/config.yaml`）`--addr` `--read-timeout` `--samples`（厂商流水与台账目录，缺省取配置 `ingest.usage_inbox_dir`）`--ledger` `--roster` `--mapping` `--adjudications` `--dept-names`（科室代码→名称映射 CSV）`--rule-set` `--rule-id` `--refresh-interval`（判定刷新周期，缺省 60s）`--max-sse-conns`（推流连接数上限，缺省 32）|
| `check-rules` | 加载并校验声明式规则集目录：六类字段逐项校验，**只加载不求值**，打印口径体检表 | `--rules`（缺省 `config/rules`）`--baseline-archive`（基线口径档案目录；给了就核对规则集引用的口径版本是否登记过、算法对不对得上）`--json` |
| `reload-rules` | 改口径的入口：先过离线规则用例集闸门，全绿才归档并切换生效版本；不过就落 `RULE_SET_TEST_FAILED`，在跑的旧版本保持不动 | `--rules`（规则集文件）`--cases`（离线用例集目录）`--versions`（版本档案目录）`--baseline-archive`（基线口径档案目录；给了就核对规则集引用的口径版本）`--by`（署名，真换必填、干跑不用）`--summary` `--dry-run` `--json` |
| `rules-history` | 回看归档过的规则集版本与变更留痕（哪一版在什么时候生效、谁改的、改了哪些字段） | `--versions`（版本档案目录）`--set`（规则集 id）`--json` |
| `rulecheck` | 规则离线单测：把离线用例集在候选规则集上跑一遍，逐条 pass / fail，**退出码反映结果**（0 = 全绿，非 0 = 有没过）；没过时打印「哪条用例、哪台设备、哪个时点、哪个字段不同」 | `--rules`（规则集文件或目录）`--files`（用例集文件或目录，多个用逗号分隔；也可写位置参数）`--verbose`（逐条打印）`--json` |
| `goldmatch` | 金标准对拍：把 80 条**人工标注**的判断逐条用产品判定内核重跑，产出混淆矩阵与 precision / recall / 拒判率三个数；**退出码反映结果**（0 = 过门槛，非 0 = 没过）。判不过回改规则，不改门槛 | `--cases`（金标准用例集，缺省 `tests/gold/cases.jsonl`）`--out`（JSON 报告）`--md`（人读报告）`--mistakes`（误判清单 JSONL）`--override`（口径覆盖 YAML，模拟「改了口径这批人工结论还成不成立」）`--min-precision` `--min-recall` `--max-rejection-rate` `--quiet` `--json` |
| `doctor` | 运行环境体检：查配置、监听地址、上游基址、目录存在与可写、存储真写一次、规则集能否装、凭据位在不在，打印体检表（缺什么写什么，不猜） | `--config`（缺省 `config/config.yaml`）`--rules`（规则集目录，缺省取配置里的 `rules.dir`）`--json` |
| `collect` | 按配置真跑一轮取数：设备采集接口（使用事实）、资产台账接口（权威实体源）、HIS 只读视图（不可用时自动回退 HTTP 聚合计数）。三种形态产出同一内部结构的事实行；写队列满时返回可重试的 `QUEUE_FULL` 并把事实行落盘兜底，不丢不重 | `--config` `--source`（`all` / `device_gateway` / `asset_ledger` / `his`）`--devices` `--dept` `--category` `--from` `--to` `--queue-dir` `--queue-memory`（内存队列条数）`--queue-max-rows`（队列容量上限，超出报 `QUEUE_FULL`） |
| `check-config` | 只校验配置与凭据位，打印体检表后退出（**不启动服务**）：配置文件装不装得上、必填项齐不齐、凭据位在不在（只报在不在，不报真值） | `--config`（缺省 `config/config.yaml`，不存在则用内置默认值） |
| `dispatch-log` | 查派单台账与键冲突队列：按设备 + 规则 + 窗口算出幂等键，查这台设备这一期派过单没有、工单号是多少；`--all` 列全部记录；`--conflicts` 列待裁决的键冲突。判定清单随时能重算，**派没派过只有台账知道**，所以这条命令脱离服务也能查 | `--log`（派单台账路径，缺省 `data/dispatch/dispatch-log.json`）`--device` `--rule` `--window-start` `--window-end` `--all` `--conflicts`（冲突队列路径） |
| `dispatch-ticket` | **人工确认后的派单入口**：真发一条工单到工单系统，工单号落进派单台账。工单文案带设备标识、近期使用量与基线对比、证据行与命中条款来源，不含违规问责字样。同一台设备 + 同一规则 + 同一窗口永远算出同一把幂等键，重投复用既有工单、不再发外呼。`--dry-run` 只打印将要发出去的文案，不发外呼也不落台账 | `--config` `--device`（厂商编号，必填）`--asset`（台账资产编号，必填）`--rule`（规则 id，必填）`--rule-set-version`（必填）`--window-start` `--window-end`（必填）`--confirmed-by`（人工确认人，**必填**：人工确认是唯一入口）`--suggested-action`（建议动作，必填）`--evidence`（证据行，逗号分隔，必填）`--threshold` `--baseline-version` `--device-name` `--dept-name` `--recent-avg` `--baseline-avg` `--threshold-line` `--coverage-days` `--window-days` `--basis-clause`（以上四项是写进工单文案的数值与依据）`--log` `--conflicts` `--dry-run` |
| `dispatch-replay` | **重投待写回队列里到点的请求**：上游昨晚抖了一下没能派出去的单，退避重试用尽后落在待写回队列里，这条命令按退避时刻表到点再投，带的是**同一把幂等键** —— 上游据此保证不会派出第二张单。只投到点的（没到下一次可重投时刻的原样留着）；上游拒绝（422）与台账被改（409）不重投，等人裁决；`--dry-run` 只列出到点的任务，不发外呼 | `--config` `--log`（派单台账路径）`--conflicts`（冲突队列路径）`--pending`（待写回队列路径）`--dry-run` `--now`（按哪个时刻判断「到点」） |
| `writeback` | **把建议状态写回资产台账**：人工确认 → 真 PATCH 台账（幂等，同键不重复写）→ 取回远端状态确认。**产品只建议不推进** —— 回写时带 `status_source=product_suggestion`，台账五态由设备科改；设备科手工改的记 `ledger_admin`。结论被推翻时能撤回（关工单 + 台账状态退回回写前的值，原因必填）。台账被他人改动（409）不硬写，进冲突队列把「本地期望状态 / 远端当前状态」并排摆出来等裁决。非法状态迁移被拒并落 `INVALID_STATE_TRANSITION`，状态原样不动 | 动作：`confirm` / `apply` / `revert` / `dismiss` / `status`；公共参数 `--device`（厂商编号，必填）`--asset`（台账资产编号，必填）`--rule`（必填）`--rule-set-version`（必填）`--window-start` `--window-end`（必填）`--log`（写回台账路径）`--conflicts`（冲突队列路径）`--dry-run`（只打印请求体，不发外呼）；`confirm` 另需 `--confirmed-by`（必填）`--status`（建议状态）`--evidence`（证据行）；`apply` 另需 `--status`（目标状态）`--ticket-no` `--status-reason` `--status-source`；`revert` 另需 `--reason`（必填）`--by`（必填）`--status`（原状态没记下时指定退回到哪儿）；`dismiss` 另需 `--reason` `--by` |
| `benchmark` | **人工拼表 vs 本产品对照**：同一批设备流水上，把「设备科现在的 Excel 拼表」与本产品各跑一遍，比耗时、比识别出的设备数、比误报漏报差在哪几台，落 `reports/benchmark.md`（含三种耗时、逐台差异清单、耗时假设的敏感度分析）与 `reports/benchmark-diff.csv`（逐字节可复现）。人工侧耗时是**成本模型推算值**（每台 / 每行 / 对不上台账 / 三项检查的工时参数都可覆盖，报告里逐项列出），产品侧是**本机墙钟实测**；两类数字在报告里分开标注，不混着用 | `--samples` `--truth` `--out-dir` `--out` `--diff-out` `--window-days` `--threshold` `--min-coverage-days` `--observation-days` `--at` `--manual-seconds-per-device` `--manual-seconds-per-row` `--manual-seconds-per-unresolved` `--manual-rerun-factor` `--manual-seconds-per-completeness-check` `--manual-seconds-per-status-check` `--manual-seconds-per-observation-check` `--rerun-threshold` |
| `benchmark-gen` | 生成判定对照用的**基准集**：65 台设备 × 90 天流水 + 31 条脏行 + 31 条真值标签，十个档位（高频 / 中频 / 低频 / 边界 / 返修 / 季节停用 / 新装 / 采集缺口 / 别名写法漂移 / 台账查无此机）各若干台。确定性生成（固定种子的线性同余，不用 math/rand），同一份代码永远长成同一个样子。**基准集只用于计时与识别能力对照，不参与通过判定** | `--out`（输出目录，缺省 `tests/benchmark/data`） |
| `audit` | **查审计链**：校验完整性（链被截短 / 序号跳号 / 条目被改过都当场检出，退出码非 0）、按设备回放整条轨迹（命中 → 确认 → 派单 → 撤回）、按规则或时间窗列留痕。链只增不改，每条带规则 id、证据行引用与确认人 | `--chain`（审计链路径，缺省 `data/audit/chain.jsonl`）`--verify`（校验完整性）`--device`（按厂商编号或资产编号回放轨迹）`--rule` `--event` `--from` `--to` `--limit` `--json` |

### 常驻服务的 REST 接口与推流通道

`serve` 起的服务在同一个监听地址上同时提供下面这些端点。界面上看到的每一个数
都来自判定层算出来的那一份 —— 与命令行 `report` / `monthly` 是同一批算子，口径不许漂。

| 方法与路径 | 用途 | 关键参数 |
|------------|------|----------|
| `GET /healthz` | 健康检查：服务名、启动时刻、运行时长、当前推流连接数 | 无 |
| `GET /metrics` | 服务自身运行指标（Prometheus 文本格式）：运行时长、推流连接数、已发布 / 已丢弃事件数、这一期的设备数与绑定率、HTTP 请求计数 | 无 |
| `GET /api/v1/devices` | 设备目录：台账在册的每一台（含一条流水都没绑上的那台 —— 那是「覆盖缺口」，设备科最该看见的设备）；每行带采集状态（正常上报 / 采集中断 / 从未上报 / 本期排除）、最近一次使用时间与绑定状态 | `page` `page_size`（≤200）`sort`（`asset_no` / `name` / `dept_code` / `category` / `status` / `verdict` / `recent_avg` / `baseline_value` / `last_used_at` / `bound_rows`）`order`（`asc` / `desc`）`dept` `category` `status` `verdict` `ingest` `metric`（指标名，如 `usage_count`）`q`（关键字：资产编号 / 名称 / 型号 / 厂商编号） |
| `GET /api/v1/catalog/tree` | 三级浏览树（科室 → 类别 → 设备）：界面左栏的结构。每一层带设备台数、计入绑定率分母的台数、绑上流水的台数与绑定率 | 无 |
| `GET /api/v1/cardinality` | **维度基数**：科室 / 设备类别 / 厂商标识 / 指标名四个维度的取值数，与「同长窗口整体前移一日」的基线窗口比，给出异常暴涨提示（相对增幅 ≥ 50% 且绝对增量 ≥ 2 个取值）；每个取值带流水行数、设备台数、基线窗口行数与「是否新增」，界面上点取值即跳到筛好的设备目录 | 无 |
| `GET /api/v1/interruptions` | **采集中断**：该动没动的设备与中断时段（起点 / 终点 / 已持续天数）、最后一条流水日期、证据行引用，以及它在判定里的结论。**这一屏列出的每一行在判定里都是「数据不全」** —— 采集侧停了就不出闲置结论；另给「从未上报」的台数 | 无 |
| `GET /api/v1/hits` | 命中项（待人工确认的闲置嫌疑）：结论、依据条款出处与原文摘录、判定表达式、阈值线、两段窗口起止、证据行引用、完备度结论、处置状态 | `page` `page_size` `sort`（`device_code` / `asset_no` / `dept_code` / `verdict` / `recent_avg` / `baseline_value` / `threshold` / `confidence` / `basis_id` / `dispatch_state`）`order` `verdict` `dept` `state`（待确认 / 已派单 / 已驳回）`rule` |
| `GET /api/v1/evidence` | 证据查询：这条结论背后**实际参与计算**的原始流水行 —— 来源文件、原始行号、事实时间、量值、**保真不改写**的原始行文本 | `device`（厂商编号或资产编号，两者都认） |
| `POST /api/v1/hits/confirm` | **人工确认后派单**：唯一改变业务状态的入口。真发工单（带 `Idempotency-Key`）、工单号落派单台账、审计先于外呼 | 请求体：`device_code` `asset_no` `rule_id` `rule_set_version` `window_start` `window_end` `threshold` `evidence`（证据行，至少一条）`suggested_action` `confirmed_by`（**必填**：人工确认是唯一入口）；请求头 `Authorization: Bearer <界面令牌>` |
| `GET /api/v1/pending` | **待绑定区**：厂商流水与台账对不上号的编号（按编号聚合），每条带流水行数、原始行引用、二级归并结论与候选设备（按匹配度排序，附命中维度与差异说明）。**确认之前这批流水不属于任何设备**，不计入任何结论 | 无 |
| `GET /api/v1/ambiguity` | **歧义队列**：一个厂商编号命中了两台以上设备。全部候选连同候选理由都留着，人来挑；另给已裁决的条目（裁决到哪台、谁裁的、什么时候） | 无 |
| `POST /api/v1/hits/dismiss` | **人工驳回一条命中**：不发工单，只把处置状态从「待确认」推到「已驳回」，并把**驳回原因与驳回人**写进审计链。**原因必填** —— 一句「不是闲置」三个月后没人能复核 | 请求体：`device_code` `asset_no` `rule_id` `rule_set_version` `window_start` `window_end` `reason`（**必填**）`by`（**必填**：驳回人）；请求头 `Authorization: Bearer <界面令牌>` |
| `POST /api/v1/pending/confirm` | **人工确认绑定**：把某个厂商编号绑到某台台账设备。只改绑定关系，**不发外呼、不改台账状态**；确认记录进审计链，下一轮结论重算 | 请求体：`vendor_code` `asset_no` `by`（**必填**）`note`（核对依据）；请求头 `Authorization: Bearer <界面令牌>` |
| `POST /api/v1/ambiguity/adjudicate` | **人工裁决歧义**：在候选里选定一台设备。裁决前这批流水不属于任何一台；裁决后并入这一台并重算结论。同一编号重复裁决同一台只生效一次，裁决到别的设备被拒 | 请求体：`vendor_code` `asset_no` `by`（**必填**）`note`（裁决依据）；请求头 `Authorization: Bearer <界面令牌>` |
| `GET /api/v1/events` | 实时事件流（SSE，`text/event-stream`）：四类事件 —— `fact.arrived` 事实到达、`hit.created` 命中产生、`ingest.failed` 采集失败、`dispatch.result` 派单结果；另有 `stream.dropped` 告知这中间丢过事件（慢客户端背压，界面据此提示刷新）与 `stream.ready` 连接就绪 | 查询参数 `token`（浏览器 `EventSource` 不能自定义请求头，只这个端点认查询参数） |

界面上的六个视图各走各的路径（`/` 设备目录、`/hits` 命中项、`/cardinality` 维度基数、
`/interruptions` 采集中断、`/pending` 待绑定区、`/ambiguity` 歧义队列），链接可以直接
发给同事；筛选与排序落在 URL 上，刷新页面看到的是同一屏。

错误一律返回结构化 JSON：`{"error":{"code":"…","field":"…","message":"…","retryable":false}}`。
参数非法给 `400` + `INVALID_PARAMETER`（并指出是哪个参数）；令牌不对给 `401` + `UNAUTHORIZED`；
连接数超上限给 `503` + `SSE_CONNECTION_LIMIT`；数据源这一会儿给不出数据给 `503` +
`PROVIDER_UNAVAILABLE`；派单通道没就位给 `503` + `DISPATCH_NOT_AVAILABLE`。


## 错误与降级

| 场景 | 表现 | 处理方式 |
|------|------|----------|
| 月度清单的写回台账读不出来（文件坏了 / 格式不对） | 台账里存着「工单派出去了没有、谁确认的」 | **直接失败**并点名写回台账路径：导出一份确认人 / 工单号全空、看起来却很正常的清单，比导出失败危险得多 |
| 月度清单里某个单元格超长（依据出处特别长、证据行特别多） | Excel 单元格上限 32767 字符 | 自由文本截断并留「…（已截断）」尾标；证据引用按**条**裁（不切坏引用），被裁的条数记在 `evidence_omitted` 列 |
| 证据附页的写回台账读不出来（文件坏了 / 格式不对） | 台账里存着「这条结论被人处理到哪一步了」 | **直接失败**并点名写回台账路径：导出一份处置状态全是「无人处理」的附页，比导出失败危险得多 |
| 证据附页某一段的原始流水太多（一台用了半年的设备） | 附页体积暴涨 | 加 `--max-rows-per-hit` 限制每段展开的行数；超出的条数记在附页的「清单未列出」里并打印提示 —— 截断了必须说，否则看的人以为就这么多 |
| 厂商文件里混了 GB18030 编码 | 原始行文本解不出来 / 解出来是乱码 | 逐行回退 GB18030 解码；附页里按来源文件标注原始编码（`utf-8` / `utf-8+gb18030`），查不到写「未标注」，不猜 |
| 原始流水行里混进控制字符或坏字节 | 写进 xlsx 后 Excel 报「文件已损坏」 | 写出前去掉 XML 1.0 不允许的控制字符与非法 UTF-8 字节；原始行文本仍保真可读，只是剔掉不能进 XML 的那些字节 |
| 科室代码查不到对应科室名 | 映射表缺这一条 | 科室列留空，只给代码；不影响判定与导出 |
| 厂商文件用 GB18030 编码 | 单行不是合法 UTF-8 | 逐行回退 GB18030 解码，运行摘要报「GB18030 回退 N 行」 |
| 表头前有说明行、文件中部有重复表头 | 行对不上列 | 说明行与重复表头跳过并分别计数，不当成脏行 |
| 表头缺列（如没有 `quantity`） | 该列取值恒为空 | 缺列补空并计入「缺列」；必填列取空值的行按脏行跳过 |
| 时间无法解析、数量不是数字 | 单行取值坏掉 | 脏行跳过并按原因分类计数，不中断整批 |
| 厂商设备号在台账里查不到 | 命中 0 条 | 拒收并计数（按来源与设备键分组，可按时间窗聚合），该行不并入任何设备 |
| 厂商复用了设备号 | 命中 ≥2 条 | 进歧义队列待人工裁决，**确认前不并入任何设备**；队列给出全部候选与候选理由 |
| 裁决到已注销设备 | 台账状态为报废 / 注销 | 裁决被拒并说明台账状态，不把流水算到报废设备名下 |
| 审计链写不进去（磁盘满 / 目录没权限） | 派单前置留痕失败 | 报 `AUDIT_WRITE_FAILED`，**这张单不派** —— 先落审计再调外呼；宁可不派，也不派出一张查不到留痕的单 |
| 审计链被截短 / 序号跳号 / 条目被改过 | `audit --verify` 校验不过 | 逐条列出问题类型与位置（`truncated` / `seq_gap` / `hash_mismatch` / `head_missing`），退出码非 0，不静默接受 |
| 同一条歧义被重复裁决 | 第二次点确认 | 幂等：本次不重复并入，只返回既有裁决记录 |
| 近期窗口流水天数不足 | 数据有缺口 | 该设备本期判 `insufficient_data`（数据不全），不出闲置结论；原因写明「近 30 天仅 20 天有流水，低于最低覆盖 25 天」，能直接指向补采集 |
| 坏行占比超阈 | 采到了，但剩下的数字不可信 | 同样判 `insufficient_data`，原因写明坏行占比与阈值；覆盖度与可信度分开判 —— 每天都有一行不代表那一行可信 |
| 厂商设备号命中多台候选、还没裁决 | 这批流水可能落在别的设备上 | 候选设备这一期判 `insufficient_data`（等人裁决），歧义行本身不并入任何设备；裁决完自动恢复判定 |
| 同期基线窗口没有流水 | 没有可比的参照系 | 判 `insufficient_data`（样本不足），不拿 0 当基线去比 —— 「没采到数」和「真的一台没用」都判成闲置是冤案 |
| 改了完备度口径（最低覆盖天数 / 坏行上限 / 歧义开关） | 放宽一个阈值就等于放走一批闲置设备 | 拒绝热加载并落 `RULE_SET_COMPLETENESS_POLICY_CONFLICT`，点名哪条离线用例的结论翻了；改了口径也要换版本号，否则落 `RULE_SET_COMPLETENESS_VERSION_STALE` |
| 台账状态是调拨 / 返修 / 季节性停用 | 这台机器「用得少」是正常的 | 该设备这一期不进闲置判定，进排除清单并写明原因（`reports/exclusions.csv`） |
| 新装设备还没观察够（未满 `--observation-days`） | 使用量还没成形 | 同上，排除原因写 `观察期未满`，并附已观察天数与观察期天数 |
| 台账状态写法认不出来 | 不知道该不该排除 | 不排除（没证据），但计数并点名写法，提示补状态映射表 |
| 台账缺安装与购入日期 | 观察期判不了 | 不排除，单独计数 —— 「判不了」不等于「该排除」，这类设备改由数据完备度判定接手 |
| 文件后端某个日分片读不出来（磁盘坏 / 半截写入） | 该分片的数据算不得数 | 跳过该分片、计入告警，其余分片照常可读；命令打印「⚠ 分片 xxx 读不出来」并以非零退出码结束 —— 这一期数据不完整，不能据此出闲置结论 |
| 文件后端的索引与数据对不上 | 索引过期或被截断 | 以数据为准重建索引并计数；查询结果不受影响 |
| 文件后端提交写到一半失败 | 半批数据 | 整批回滚（分片截回写前大小），一条都不留；进程中途被杀则下次启动按回滚日志恢复 |
| 服务重启 / 发版后重跑取数 | 同一批流水可能被处理两遍 | 按水位续跑：已消费过的行跳过不处理（`facts` 默认开，`--no-resume` 才全量重跑）；水位没命中时由事实行幂等键兜底，库里不翻倍 |
| 保留期到了，但某个来源还没消费到那一段 | 删了就补不回来 | 一片都不删，逐片写明「水位还没走过（最落后的来源 X 停在 Y）」；等那个来源跟上再清 |
| 从没记过水位就要清理 | 不知道有没有来源欠数据 | 一片都不删（`no_watermark_recorded`），宁可不删，不可删错 |
| 清理正在跑，采集还在写 | 清理不能堵住收数据 | 删文件放在写锁外做；写同一片的请求等一小会儿，写别片的请求不受影响 |
| SQLite 后端某个日分片结构坏了（缺列） | 该分片的数据算不得数 | 跳过该分片、计入告警，其余分片照常可读；命令以非零退出码结束 —— 这一期数据不完整，不能据此出闲置结论 |
| 台账里查不到对应设备 | 绑定失败 | 绑定失败不阻塞主流程，未绑定的流水单独计数 |
| 改口径后离线规则用例集没过 | 新口径算出来的结论跟用例写死的期望对不上 | 拒绝热加载并落 `RULE_SET_TEST_FAILED`，逐条点名是哪几条用例、差在哪个字段；**在跑的旧版本保持不动**，被拒的口径不进版本档案 |
| 候选规则集把原来有离线用例覆盖的规则删了 | 规则覆盖率悄悄掉了 | 同样落 `RULE_SET_TEST_FAILED` 并点名被删的规则；删规则要连离线用例集一起改 |
| 规则集版本号重复 | 版本号是历史结论的回放锚点 | 拒绝归档并落 `RULE_SET_VERSION_DUPLICATE`；换一个版本号再装 |
| 离线规则用例集目录没配 / 目录里没有用例集 | 没有用例集的闸门等于没闸门 | 拒绝换口径并报 `RULE_SET_FILE_NOT_FOUND`，不静默放行 |
| 配置文件写错 | 服务起不来 | 报带错误码的结构化错误并指明出错的配置项，不静默退回默认值 |
| 工单系统拒绝了这张单（HTTP 422） | 上游不收这个内容（字段校验不过或业务规则不接受） | **不重试**（重投还是被拒），挂进冲突队列等设备科裁决，条目带上游原话；派单台账留一条 `failed` 记录 —— 派没派出去查得到 |
| 工单回执里没有工单号 | 派了但不知道派到哪张单 | 落 `TICKET_RECEIPT_MISSING`，**不算派单成功**；派单台账那条记录不带工单号；带同一把幂等键重投（上游不会因此多派一张） |
| 工单系统令牌不对 / 没授权（401、403） | 令牌错了或没授权 | 不重投，报 `AUTH_FAILED [itsm/<设备编号>]`；错误信息里只有环境变量键名，**没有令牌真值** |
| 工单系统超时 / 连不上 / 5xx | 上游临时不可用 | 按指数退避重投（基数 200ms，每次翻倍，单次上限 2s），**每次重投带同一把幂等键**，不会多派一张；退避序列可复现（种子写在配置里），同一段故障两次跑出来一模一样 |
| 工单系统返回的不是 JSON | 上游返回了别的东西（网关错误页） | 落 `PAYLOAD_INVALID`，不重投 |
| 派单请求体缺必填字段 | 少一项发出去也是被拒 | 落 `TICKET_REQUEST_INVALID` 并点名缺哪个字段，**不发请求** |
| 没给人工确认人 | 还没人确认 | 拒绝派单（`DISPATCH_NOT_CONFIRMED`），零次外呼 —— **人工确认是唯一入口** |
| 没给证据行 | 没有依据的单子发出去没人会认 | 拒绝派单并提示补证据行 |
| 凭据环境变量没注入 | 派单 / 回写时才发现 | 取凭据时即报 `CONFIG_MISSING_CREDENTIAL` 并指明缺哪个键 |
| 离线规则单测有一条没过 | 新口径的结论跟当初认下的用例对不上 | `rulecheck` 以**非零退出码**结束，逐条打印「哪条用例、哪台设备、哪个时点、哪个字段不同」（例：`threshold_line：期望 5.0000，实际 3.0000`）；口径不合入 |
| 离线规则单测一条用例都没被认领 | 这份规则集没有任何用例盯着 | 同样判不过并写明「没有任何一条离线用例认领这份规则集」—— 没跑过的单测不等于通过的单测 |
| 离线单测里规则阈值与用例写的对不上 | 改了口径忘了改用例 | 单独报 `rule_threshold` 差异（期望 0.3000 / 实际 0.2500），与「算错了」区分开 |
| 体检发现配置读不出来 | 服务起不来 | `doctor` 判 fail 并写明装载失败的原因与配置项；有 fail 项时以非零退出码结束 |
| 体检发现规则集目录缺失 | 部署不完整（规则集是随产品发布的） | 判 fail；运行期目录（投递 / 存储 / 导出）不存在只判 warn —— 服务启动时会自动建 |
| 体检发现存储目录写不进去 | 挂载只读 / 属主不对 / 磁盘满 | 判 fail（体检会真写一个临时文件再删掉，不是只看 `stat`）；临时文件删不掉只判 warn |
| 口径没选定就想算基线 | 不知道「跟谁比」 | 报 `BASELINE_NOT_SELECTED`（闲置规则不启用）—— 不替科室挑一种算法默默跑起来；先 `select-baseline` 登记并生效一版，或在规则 YAML 写 `baseline` / `baseline_version` |
| 一个规则集里写了两种基线算法 | 同一张清单上「跟谁比」逐行都不一样 | 拒绝加载并报 `RULE_SET_BASELINE_CONFLICT`，点名两种算法各用在哪些规则；拆成两个规则集分别出清单，或统一成同一种基线 |
| 规则集引用的基线口径版本没登记过 | 口径没被设备科书面选定过 | `reload-rules --baseline-archive` / `check-rules --baseline-archive` 核对时报 `RULE_SET_BASELINE_VERSION_UNKNOWN`；先用 `select-baseline` 登记那一版口径 |
| 规则集引用的口径版本与规则里写的基线对不上 | 规则集写着「用滚动中位数」、引用的却是上一版「自身同期」 | 报 `RULE_SET_BASELINE_CONFLICT` 并写明「这一版是哪种口径、那条规则写的是哪种」—— 结论不是声明的那种参照系，不能合入 |
| 滚动中位数可用窗口不足 2 段 | 历史不够，参照系撑不起来 | 报「滚动中位数历史不足」并把基线值与阈值线一并清零（不可用的基线不能看着像个可用数字） |
| 同一台设备同一窗口被确认了两次 | 派单重试、服务重启后重跑 | 幂等：第二次直接返回既有工单号，**不发第二次外呼**，派单台账里始终只有一行 |
| 同一把幂等键上出现内容不同的派单请求 | 口径版本、窗口、阈值或证据行变了 | 不硬发：报 `IDEMPOTENCY_KEY_CONFLICT` 并把两份内容一起进冲突队列等人工裁决；既有工单号原样保留（不抹掉那张单） |
| 派单请求没有人工确认人 | 程序自动派单 | 拒绝产生工单（`DISPATCH_NOT_CONFIRMED`）—— 人工确认是唯一入口 |
| 派单外呼失败（工单接口 5xx / 超时） | 单没派出去 | 台账落一条 `failed` 记录（失败原因 + 重试次数），**不静默丢**；退避重投时复用同一把幂等键，不会多派一张 |
| 工单回执里没有工单号 | 回执不完整 | 按失败处理，不记成「派成功了」 |
| 派单台账文件读不出来 | 里面存着「哪些单已经派出去了」 | 报 `DISPATCH_LOG_CORRUPT` 要人来修，**不当成空的** —— 读不出来就可能重复派单 |
| 台账回写时台账被设备科先改了（HTTP 409） | 我以为它是闲置、那边已经改成返修了 | **不覆盖别人的改动**：落 `ASSET_WRITE_CONFLICT`，不重试，进冲突队列等裁决；队列条目把「本地期望状态」与「远端当前状态」并排显示；台账没写成，状态不记成 `dispatched`，失败原因落进写回台账 |
| 台账接口拒绝这次回写（HTTP 422） | 状态取值不在台账五态内等 | 落 `ASSET_REJECTED`，**不重试**（重投还是被拒） |
| 台账回写回执里没有远端状态 | 写了但不知道写成什么样了 | 落 `ASSET_RECEIPT_MISSING`，**不算回写成功**；带同一把幂等键重投不会写两次 |
| 台账回写请求体缺必填字段（含缺 `status_reason` / `evidence_refs` / `status_source`） | 少一项发出去也是被拒 | 落 `ASSET_REQUEST_INVALID` 并点名缺哪个字段，**不发请求** |
| 台账令牌不对 / 没授权（401、403） | 令牌错了或没授权 | 不重投，报 `AUTH_FAILED [asset_ledger/<资产编号>]`；错误信息里只有环境变量键名，**没有令牌真值** |
| 台账接口超时 / 连不上 / 5xx | 上游临时不可用 | 按指数退避重投（基数 200ms，每次翻倍，单次上限 2s），**每次重投带同一把幂等键**，不会把台账写两次；退避序列可复现 |
| 重投次数用尽，上游还没恢复 | 这一轮确实派不出去 | 请求落进**待写回队列**（带同一把幂等键、证据行、下一次可重投时刻），**不算派单成功**；`dispatch-replay` 到点再投，不用人守着界面反复点 |
| 待写回队列也满了 | 这一轮积压太多 | 落 `DISPATCH_QUEUE_FULL`（**可重试**）且本条**不受理** —— 管理员手里仍有这条请求，退避后重投即可，写回请求不丢 |
| 重投用尽且没有待写回队列 | 没有兜底的地方可落 | 落 `DISPATCH_RETRY_EXHAUSTED`（不可重试）并写明「本条未写回，请人工重试」；请求仍在调用方手里，不静默丢 |
| 两个人同时点同一台设备 | 同一台设备同一期被确认两次 | 按幂等键分片的并发闸门把这段串起来：只发**一次**外呼、只落**一张**工单，后到的那个直接拿到同一个工单号 |
| 写回时取不到「回写前的原状态」 | 台账读接口当时不可用 | 照样写（不因为一次读失败挡住主路径），但把原因记进写回台账；撤回时**必须由人显式指定退回到哪个状态**（`--status`）—— 撤回要退回哪儿不能靠猜 |
| 撤回时没写原因 | 结论被推翻但没人说清为什么 | 拒绝撤回（`ASSET_REQUEST_INVALID`），工单不关、台账不退 |
| 撤回时关工单失败 | 工单还开着 | 中止撤回、**台账状态不动** —— 台账先退回去会让临床科室拿着一张指向「在用」设备的闲置核查单 |
| 撤回时台账里没有回写前的原状态 | 不知道该退回哪儿 | 拒绝撤回并提示用 `--status` 明确指定要退回的状态 |
| 写回状态机迁移表外的迁移（如没确认就回写 / 撤回后想复活） | 程序想跳过人工确认或让结论自己复活 | 拒绝并落 `INVALID_STATE_TRANSITION`，错误信息说清「现在是什么状态、想去哪个、允许去哪些」；**状态原样不动** |
| 同一台设备同一窗口被回写了两次 | 派单重试、服务重启后重跑 | 幂等：第二次直接返回既有结果，**不发第二次外呼**，写回台账里始终只有一行 |
| 写回台账文件读不出来 | 里面存着「台账状态被谁改成什么」 | 报 `DISPATCH_LOG_CORRUPT` 要人来修，**不当成空的** —— 当成空的下一次就会覆盖别人的改动 |

## 对接现有系统

已落地的对接面（请求与响应字段、错误码、重试与幂等语义见 `docs/interfaces.md`）：

| 对接位 | 方向 | 协议 | 凭据位（键名） | 本轮状态 |
|--------|------|------|----------------|----------|
| 设备采集接口 | 入站 | HTTP/JSON | `DEVICE_GATEWAY_TOKEN` | 已落地 |
| 资产台账接口（权威实体源） | 入站 | HTTP/JSON | `ASSET_TOKEN` | 已落地 |
| HIS 检查台次 | 入站 | 只读 SQL 视图优先，回退 HTTP 聚合计数 | `HIS_TOKEN` | 已落地 |
| 厂商文件投递 | 入站 | 目录投递（CSV / xlsx，UTF-8 与 GB18030 混编） | — | 已落地 |
| ITSM 工单派发 | 出站 | HTTP/JSON（带幂等键） | `ITSM_TOKEN` | **已落地**（真实协议 + 字段规范 + 幂等键 + 回执判据） |
| 资产台账状态回写 | 出站 | HTTP/JSON（带幂等键） | `ASSET_TOKEN` | **已落地**（真实协议 + 字段规范 + 幂等键 + 409 冲突处置 + 撤回回退） |
| 资产台账状态回查 | 出站 | HTTP/JSON | `ASSET_TOKEN` | **已落地**（回写前取原状态 / 回写后确认远端状态） |
| 工单关闭（撤回路径） | 出站 | HTTP/JSON | `ITSM_TOKEN` | **已落地**（原因必填；已关过按成功处理） |

凭据真值一律只从环境变量读，配置文件与本文件只出现键名；缺凭据时报
`CONFIG_MISSING_CREDENTIAL`（只含键名）并且**不发起任何请求**。

错误码在三条入站形态与两个出站客户端之间统一：同一个码在哪儿出现都是同一件事，
每条错误都带阶段（哪条接缝）与设备键（哪台设备）。写入侧队列满时返回可重试的
`QUEUE_FULL`，事实行不丢；一批里部分被拒时，成功部分照常入库，失败部分单独计数并可重放。

真实院内端点本轮**未实连**（无院内凭据），以协议兼容性测试与代表性样例验证；
`tests/` 下的脱敏样例与本地协议替身只用于验证，不是最终对接方式。
