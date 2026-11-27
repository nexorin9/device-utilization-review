# 正式对接规范 · 设备使用强度判定系统

> 本文件是**接入层与写回层的正式对接规范**：请求与响应字段、错误码、重试与幂等语义、
> 凭据来源都在这里定死。代码实现与本文件必须一致；改了字段先改本文件再改代码。

- **适用范围**：四个入站端点（设备采集接口 / 资产台账接口 / HIS 只读视图 / HIS 聚合计数接口）
  与四个出站端点（ITSM 工单 / 资产台账状态回写 / 台账状态回查 / 工单关闭）。厂商文件投递
  是第五种入站形态，它不走 HTTP，字段规范见 §3.5。
- **凭据**：一律来自环境变量，本文件与配置文件**只出现键名**，不出现真值。
- **替身边界**：`tests/` 下的脱敏样例与本地协议替身**只用于验证**，不是最终对接方式。

---

## 1. 端点一览

| 方向 | 端点 | 协议 | 用途 | 凭据位（键名） | 实现状态 |
|------|------|------|------|----------------|----------|
| 入站 | `GET {device_gateway_base_url}/api/v1/devices/{device_code}/usage` | HTTP/JSON | 单台设备使用量采样点 | `DEVICE_GATEWAY_TOKEN` | 已落地 |
| 入站 | `GET {asset_base_url}/api/v1/assets` | HTTP/JSON | 资产台账（**权威实体源**） | `ASSET_TOKEN` | 已落地 |
| 入站 | `SELECT … FROM {his_view}` | 只读 SQL（database/sql，驱动由部署方注册） | HIS 检查台次聚合计数 | `HIS_TOKEN` | 已落地 |
| 入站 | `GET {his_base_url}/api/v1/exams` | HTTP/JSON | HIS 检查台次聚合计数（视图不可用时的回退取法） | `HIS_TOKEN` | 已落地 |
| 出站 | `POST {itsm_base_url}/api/v1/tickets` | HTTP/JSON | 派设备工单（幂等） | `ITSM_TOKEN` | 已落地（`internal/dispatch/itsm.go`） |
| 出站 | `PATCH {asset_base_url}/api/v1/assets/{asset_no}` | HTTP/JSON | 回写台账状态（产品只建议，不推进） | `ASSET_TOKEN` | 已落地（`internal/dispatch/asset.go`） |
| 出站 | `GET {asset_base_url}/api/v1/assets/{asset_no}` | HTTP/JSON | 回查台账当前状态（回写前取原状态 / 回写后确认） | `ASSET_TOKEN` | 已落地（`internal/dispatch/asset.go`） |
| 出站 | `PATCH {itsm_base_url}/api/v1/tickets/{ticket_no}` | HTTP/JSON | 关闭工单（撤回路径） | `ITSM_TOKEN` | 已落地（`internal/dispatch/ticketclose.go`） |

> HIS 这一路有**两种取法**，产出必须逐字段相等：只读视图优先，视图不可用（连不上 /
> 无权限 / 视图不存在）时回退聚合计数接口，并在错误信息里注明回退原因与影响范围。

---

## 2. 入站端点一 · 设备采集接口

`GET {device_gateway_base_url}/api/v1/devices/{device_code}/usage`

**请求头**

| 头 | 值 | 说明 |
|----|----|------|
| `Authorization` | `Bearer $DEVICE_GATEWAY_TOKEN` | 真值只从环境变量读，不落盘、不进日志 |
| `Accept` | `application/json` | — |
| `User-Agent` | `device-utilization-review/1.0` | — |

**查询参数**

| 参数 | 必填 | 说明 |
|------|------|------|
| `from` | 否 | 窗口起，RFC3339。不传表示不限 |
| `to` | 否 | 窗口止，RFC3339。不传表示不限 |
| `step` | 否 | 采样步长，默认 `1d` |
| `limit` | 否 | 单页条数上限，默认 200 |
| `cursor` | 否 | 翻页游标，取自上一次响应的 `next_cursor` |

**响应字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `device_code` | string | 是 | 厂商侧设备编号（**非**权威实体键） |
| `dept_code` | string | 否 | 科室代码 |
| `points` | array | **是** | 采样点数组。**该键不存在 = 上游改了字段名**，报 `PAYLOAD_INVALID`；「存在但为空」= 这台设备这段时间真没用量，两者不得混为一谈 |
| `points[].metric_name` | string | 是 | 指标名，未登记的指标不进规则算子并单独计数 |
| `points[].value` | number | 是 | 量值。字段缺失与「值为 0」是两回事 |
| `points[].ts` | string \| number | 是 | 时间：RFC3339 字符串或 Unix 秒/毫秒 |
| `points[].dept_code` | string | 否 | 科室代码 |
| `next_cursor` | string | 否 | 空串表示取完 |

**翻页**：响应带非空 `next_cursor` 就继续拉，直到取完；游标重复出现判定为死循环并中止
（`UPSTREAM_PAGINATION_LOOP`），不静默截断。

---

## 3. 入站端点二 · 资产台账接口（权威实体源）

`GET {asset_base_url}/api/v1/assets`

**查询参数**

| 参数 | 必填 | 说明 |
|------|------|------|
| `dept` | 否 | 按科室筛选 |
| `category` | 否 | 按设备类别筛选 |
| `limit` | 否 | 单页条数上限，默认 200 |
| `cursor` | 否 | 翻页游标 |

**响应字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `items` | array | **是** | 台账条目数组。容器键缺失 → `PAYLOAD_INVALID`；存在但为空 → 合法（该科室确实没设备） |
| `items[].asset_no` | string | **是** | **权威实体键**。缺失的条目计入「缺权威实体键」，不并入任何设备 |
| `items[].name` | string | 否 | 设备名称 |
| `items[].model` | string | 否 | 型号（二级归并键维度之一） |
| `items[].reg_cert_no` | string | 否 | 注册证号（二级归并键维度之一） |
| `items[].udi_di` | string | 否 | UDI（二级归并键补充维度） |
| `items[].dept_code` | string | 否 | 科室代码（二级归并键维度之一） |
| `items[].status` | string | 否 | 台账状态（在用 / 闲置 / 调拨 / 返修 / 报废；厂商各套叫法归一，未登记取值单独计数） |
| `items[].purchase_date` | string | 否 | 购置日期（`YYYY-MM-DD`） |
| `items[].install_date` | string | 否 | 安装日期（新装观察期起算点） |
| `items[].device_alias` | string | 否 | 厂商侧编号别名，多个用 `;` 分隔 —— 一级实体键绑定靠它 |
| `next_cursor` | string | 否 | 翻页游标 |

> 同一台设备在「厂商 CSV 台账」与「台账接口」两路看到的 9 个台账字段与厂商侧编号必须
> 逐字段相等（一致性断言见 `internal/ingest/conformance_test.go`）。

### 3.5 入站形态 · 厂商文件投递（非 HTTP）

目录布局 `usage-inbox/<日期>/*.csv`（名录另为 `roster.xlsx`）。只处理已完整落盘的文件
（同名 `.done` 标记存在，或 mtime 静默超过 5 分钟）。

**列名规范**（厂商各自的写法归一到这套列名；缺列补空）

| 归一列名 | 含义 | 厂商常见写法 |
|----------|------|--------------|
| `asset_no` | 厂商侧设备编号 | 设备编号 / 设备编码 / 资产编号 / 机器编码 |
| `check_time` | 使用时间 | 使用时间 / 检查时间 / 统计时间 / 采集时间 |
| `item_code` | 指标码 | 项目代码 / 项目码 / 检查项目 / 统计项目 |
| `quantity` | 数量 | qty / 数量 / 台次 / 使用次数 / 使用量 |
| `dept_code` | 科室代码 | 科室代码 / 科室编码 / 科室 |
| `name` / `model` / `reg_cert_no` / `udi_di` / `status` / `purchase_date` / `install_date` / `device_alias` | 台账侧属性 | 名录（`roster.xlsx`）使用同一套列名 |

**编码**：UTF-8 优先；非法字节序列回退 GB18030；两种都解不出来时该行计脏行，
整份文件一行都解不出来时报 `ENCODING_UNSUPPORTED` 并把这份文件作废 ——
**不能当成「这段时间没有流水」**，那会让一批设备凭空变成闲置。

---

## 4. 入站端点三 · HIS 只读 SQL 视图

`SELECT {列} FROM {his_view}`（视图名默认 `V_DEVICE_CHECK_COUNT`）

**列名映射**（视图列名可配，默认如下）

| 归一列名 | 视图列名（默认） | 说明 |
|----------|------------------|------|
| `device_code` | `device_code` | 设备编号 |
| `check_time` | `check_time` | 检查时间 |
| `item_code` | `item_code` | 项目码 |
| `quantity` | `quantity` | 聚合计数 |
| `dept_code` | `dept_code` | 科室代码 |

**三条纪律**

1. **只发 SELECT**：视图名与列名先过标识符白名单；设备编号与时间窗一律走**绑定参数**，
   配置里一个逗号不能把 SQL 拼成别的东西。
2. **账号只读**：连接后开只读事务（`TxOptions.ReadOnly`），全程不写。
3. **结构变了要报错**：视图被改名、列被改名、账号没权限各给可区分的错误码
   （`ENDPOINT_NOT_FOUND` / `PAYLOAD_INVALID` / `AUTH_FAILED`），不能变成「一台检查都没有」。

**计数为 NULL 不当 0 处理**：该行跳过并计入「计数为空」——把 NULL 记成 0 会凭空造出一批
「这台设备一次都没用过」的结论。

---

## 5. 入站端点四 · HIS 聚合计数接口（回退取法）

`GET {his_base_url}/api/v1/exams`

**查询参数**：`device`（设备编号，逗号分隔）、`from`、`to`、`limit`、`cursor`

**响应字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `items` | array | **是** | 台次条目数组。容器键缺失 → `PAYLOAD_INVALID` |
| `items[].device_code` | string | 是 | 设备编号 |
| `items[].check_time` | string | 是 | 检查时间 |
| `items[].item_code` | string | 是 | 项目码 |
| `items[].quantity` | number | 否 | 聚合计数 |
| `items[].exam_count` | number | 否 | 聚合计数的另一种写法。两个键都存在时**必须一致**，不一致报 `PAYLOAD_INVALID`（不猜） |
| `items[].dept_code` | string | 否 | 科室代码 |
| `next_cursor` | string | 否 | 翻页游标 |

---

## 6. 出站端点一 · ITSM 工单（幂等派单）

`POST {itsm_base_url}/api/v1/tickets`

**请求头**

| 头 | 值 | 说明 |
|----|----|------|
| `Authorization` | `Bearer $ITSM_TOKEN` | 真值只从环境变量读 |
| `Idempotency-Key` | `sha256(device_code\|rule_id\|window_start\|window_end)` | **与时间戳、重试次数无关**：同一台设备、同一规则、同一窗口永远算出同一个键，重投不会产生第二张工单 |
| `Content-Type` | `application/json` | — |

**请求体字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `device_code` | string | 是 | 厂商侧设备编号 |
| `asset_no` | string | 是 | 权威实体键（台账资产编号） |
| `rule_id` | string | 是 | 命中的规则编号 |
| `evidence_rows` | array | 是 | 证据行引用（原始文件行号或接口片段定位） |
| `suggested_action` | string | 是 | 建议动作 |
| `requested_by` | string | 是 | 发起人（人工确认人） |
| `rule_set_version` | string | 是 | 产出该判定的规则集版本 |
| `description` | string | 是 | 工单文案全文（设备标识 + 近期使用量与基线对比结论 + 证据行摘要 + 命中条款来源） |

**工单文案**：含设备标识、近期使用量与基线对比结论、证据行摘要与命中条款来源；
**不含违规问责字样** —— 这是内部核查建议，不是追责通知。守这一条的是
`internal/dispatch/ticket_text.go` 的 `BlameWords` 词表（违规 / 问责 / 追责 /
处罚 / 罚款 / 失职 / 严肃处理 / 应予撤除 / 配置不合理 / 配置不达标）。

**响应字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `ticket_no` | string | **是** | 工单号。缺失 → 落 `TICKET_RECEIPT_MISSING` 并进重试判断，**不算派单成功** |
| `created_at` | string | 否 | 创建时间（RFC3339 或 `2006-01-02 15:04:05`；认不出就当没有，不把整张回执判成坏） |

**状态码语义**：

| 状态码 | 错误码 | 可重试 | 动作 |
|--------|--------|--------|------|
| `2xx` | — | — | 解回执；缺 `ticket_no` 落 `TICKET_RECEIPT_MISSING` |
| `409` | — | — | 视为**成功**（同一幂等键已派过单）；回执里带得出 `ticket_no` 就用它，带不出按回执缺失处理 |
| `422` | `TICKET_REJECTED` | 否 | 上游拒绝这张单，**进冲突队列**人工裁决（`kind=ticket_rejected`，带上游原话） |
| `401` / `403` | `AUTH_FAILED` | 否 | 令牌错了或没授权，重投还是被拒 |
| `404` | `ENDPOINT_NOT_FOUND` | 否 | 端点被改名或路径写错，要人改配置 |
| `5xx` / 超时 / 连不上 | `UPSTREAM_5XX` / `UPSTREAM_TIMEOUT` / `UPSTREAM_UNAVAILABLE` | **是** | 确定性退避后重投，**每次重投带同一个 `Idempotency-Key`** |
| 响应非 JSON | `PAYLOAD_INVALID` | 否 | 上游返回了别的东西，重投还是别的东西 |

> 出站层不 import 入站层的 HTTP 骨架：入站三条形态是 GET 取数，出站是 POST 写回，
> 还额外要处理幂等键、409 与 422 —— 这些入站骨架没有的概念硬塞进同一个包只会让两边都变形。

---

## 7. 出站端点二 · 资产台账状态回写

`PATCH {asset_base_url}/api/v1/assets/{asset_no}`

**请求头**

| 请求头 | 必填 | 说明 |
|--------|------|------|
| `Authorization` | 是 | `Bearer $ASSET_TOKEN`（真值只从环境变量读，只进请求头，不进错误信息与日志） |
| `Idempotency-Key` | 是 | `sha256(device_code\|rule_id\|window_start\|window_end\|status_source\|status)`（见 §9.2） |
| `Content-Type` | 是 | `application/json` |

**请求体字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `status` | string | 是 | 建议的台账状态（在用 / 闲置 / 调拨 / 返修 / 报废） |
| `status_reason` | string | 是 | 状态变更原因。缺这一项就不发请求 —— 没有原因的台账改动没人敢认 |
| `evidence_refs` | array | 是 | 证据行引用 |
| `rule_set_version` | string | 是 | 产出该判定的规则集版本 |
| `status_source` | string | 是 | `product_suggestion`（产品建议）或 `ledger_admin`（设备科手工改） |

> **产品只建议不推进**：台账五态由设备科推进，本产品回写的是「建议状态」，
> 并在 `status_source` 里标明来源，界面上与设备科手工改的状态分开显示。
> 默认来源是 `product_suggestion`；`status_reason` 里也要写明「本条为产品建议，
> 设备科确认后再推进台账」，这样台账上单独看一条记录也知道它是建议不是结论。

**响应字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `status` | string | **是** | 远端确认的当前状态。缺失 → 落 `ASSET_RECEIPT_MISSING` 并进重试判断，**不算回写成功** |
| `asset_no` | string | 否 | 资产编号 |
| `status_source` | string | 否 | 远端记录的这次状态来源 |
| `updated_at` | string | 否 | 更新时间（RFC3339 或 `2006-01-02 15:04:05`；认不出就当没有） |

**状态码语义**

| 状态码 | 错误码 | 可重试 | 动作 |
|--------|--------|--------|------|
| `2xx` | — | — | 解回执；缺 `status` 落 `ASSET_RECEIPT_MISSING` |
| `409` | `ASSET_WRITE_CONFLICT` | 否 | 台账被他人改动；**不覆盖别人的改动**，进冲突队列人工裁决，界面上把本地期望状态与远端当前状态并列显示 |
| `422` | `ASSET_REJECTED` | 否 | 上游拒绝这次写法（状态取值不在台账五态内等）；重投还是被拒 |
| `401` / `403` | `AUTH_FAILED` | 否 | 令牌错了或没授权，重投还是被拒 |
| `404` | `ENDPOINT_NOT_FOUND` | 否 | 端点被改名或路径写错，要人改配置 |
| `5xx` / 超时 / 连不上 | `UPSTREAM_5XX` / `UPSTREAM_TIMEOUT` / `UPSTREAM_UNAVAILABLE` | **是** | 确定性退避后重投，**每次重投带同一个 `Idempotency-Key`** |

**409 响应体**：上游最好带上远端当前状态（本产品读 `current_status` 或 `status`），
产品据此把「本地期望状态」与「远端当前状态」并排写进冲突队列。取不到时显示「未知」——
不拿空字符串冒充「远端状态是空」。

### 7.1 出站端点二配套 · 台账状态回查

`GET {asset_base_url}/api/v1/assets/{asset_no}`

**响应字段**：`asset_no` / `status` / `status_source` / `updated_at`（同响应字段表）。

**两个用途**：

1. **回写前取「回写前的原状态」**：撤回时台账要退回到这个值。取不到就把原因记进
   写回台账（`previous_status_note`），撤回时必须由人显式指定退回到哪个状态 ——
   撤回要退回哪儿不能靠猜。
2. **回写后取回确认**：上游回 `2xx` 不等于远端真写成这样了；把远端状态取回来
   跟本地期望状态对一下，对不上就不算「写成功了」。

### 7.2 出站端点三 · 工单关闭（撤回路径）

`PATCH {itsm_base_url}/api/v1/tickets/{ticket_no}`

**请求体字段**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `close_reason` | string | 是 | 关闭原因（撤回原因原文）。缺这一项就拒 —— 没原因的撤回等于把一条结论悄悄抹掉 |
| `closed_by` | string | 否 | 撤回人 |

**状态码语义**：`2xx` 关闭成功；`409` 视为成功（这张单已经关过了 —— 撤回重试不重复报错）；
`422` 不重试；`401/403` 不重试；`5xx` 与超时退避重投。

> **撤回顺序**：先关工单，再回退台账。反过来的话，工单还开着而台账已经退回「在用」，
> 临床科室收到的是一张指向一台「在用」设备的闲置核查单。

---

## 8. 统一错误码表

同一个码在哪儿出现都是同一件事。表在代码里：`internal/errcode`（登记 + 阶段域 + 可重试标记）。

| 错误码 | 阶段 | 可重试 | 含义 |
|--------|------|--------|------|
| `CONFIG_MISSING_CREDENTIAL` | 配置 | 否 | 凭据环境变量未设置或为空；补上凭据才能继续 |
| `AUTH_FAILED` | 入站 / 出站 | 否 | 上游拒绝凭据（401 / 403） |
| `ENDPOINT_NOT_FOUND` | 入站 / 出站 | 否 | 端点不存在或被改名（404） |
| `UPSTREAM_TIMEOUT` | 入站 / 出站 | **是** | 上游超时；退避后重投 |
| `UPSTREAM_5XX` | 入站 / 出站 | **是** | 上游服务端错误；退避后重投 |
| `UPSTREAM_4XX` | 入站 / 出站 | 否（429 除外） | 上游其他 4xx；429 限流可重试 |
| `UPSTREAM_UNAVAILABLE` | 入站 | **是** | 连不上上游（连接拒绝 / DNS 失败） |
| `UPSTREAM_BODY_TOO_LARGE` | 入站 | 否 | 响应体超过上限 |
| `UPSTREAM_PAGINATION_LOOP` | 入站 | 否 | 分页游标重复，判定死循环并中止 |
| `PAYLOAD_INVALID` | 入站 | 否 | 响应不是合法 JSON，或关键字段缺失 / 改名 |
| `ENCODING_UNSUPPORTED` | 入站 | 否 | 文件编码无法识别（UTF-8 与 GB18030 均解不出） |
| `QUEUE_FULL` | 写入侧 | **是** | 写入队列已满；退避后重投，事实行不丢 |
| `PARTIAL_SUCCESS` | 写入侧 | **是** | 一批里部分成功部分失败；成功的照常入库，失败的单独计数并可重放 |
| `IDEMPOTENCY_KEY_CONFLICT` | 写回 | 否 | 同一幂等键上出现内容不同的派单请求（口径版本 / 窗口 / 阈值 / 证据行变了）；进冲突队列人工裁决 |
| `IDEMPOTENCY_KEY_INVALID` | 写回 | 否 | 算幂等键的输入缺字段（设备编号 / 规则 id / 窗口起止） |
| `DISPATCH_NOT_CONFIRMED` | 写回 | 否 | 派单请求没有人工确认人；人工确认是唯一入口 |
| `DISPATCH_LOG_WRITE_FAILED` | 写回 | **是** | 派单台账写不下去（磁盘 / 空间 / 权限）；退避后重投 |
| `DISPATCH_LOG_CORRUPT` | 写回 | 否 | 派单台账文件读不出来；里面存着「哪些单已经派出去了」，读不出来就可能重复派单 |
| `DISPATCH_QUEUE_FULL` | 写回 | **是** | 待写回队列已满；本条不受理并报可重试错误，管理员手里仍有这条请求，退避后重投即可 |
| `DISPATCH_RETRY_EXHAUSTED` | 写回 | 否 | 重投次数用尽仍失败且没有待写回队列；本条未写回，请人工重试（请求仍在调用方手里，不静默丢） |
| `TICKET_REQUEST_INVALID` | 写回 | 否 | 工单请求体缺必填字段；补齐字段才能派，重投还是缺同一批字段 |
| `TICKET_REJECTED` | 写回 | 否 | 上游拒绝这张工单（HTTP 422：字段校验不过或业务规则不接受）；进冲突队列人工裁决 |
| `TICKET_RECEIPT_MISSING` | 写回 | **是** | 工单回执里没有工单号；带同一把幂等键重投不会多派一张单 |
| `ASSET_REQUEST_INVALID` | 写回 | 否 | 台账回写请求体缺必填字段（或撤回缺原因）；补齐字段才能写，重投还是缺同一批字段 |
| `ASSET_WRITE_CONFLICT` | 写回 | 否 | 台账被他人改动（HTTP 409）：本地期望状态与远端当前状态对不上；进冲突队列人工裁决 |
| `ASSET_REJECTED` | 写回 | 否 | 上游拒绝这次台账回写（HTTP 422）；重投还是被拒 |
| `ASSET_RECEIPT_MISSING` | 写回 | **是** | 台账回写回执里没有远端状态；带同一把幂等键重投不会写两次 |
| `INVALID_STATE_TRANSITION` | 写回 / 规则 | 否 | 非法状态迁移（写回状态机或规则 `for` 持续时长状态机）；迁移表外的迁移说明调用方写错了，状态原样不动 |
| `CONFIG_FILE_NOT_FOUND` / `CONFIG_INVALID_YAML` / `CONFIG_UNKNOWN_FIELD` / `CONFIG_MISSING_FIELD` / `CONFIG_INVALID_VALUE` / `CONFIG_PATH_NOT_FOUND` | 配置 | 否 | 配置层结构化错误，每个都带出问题的字段路径 |

每条错误都带**阶段**（哪条接缝）与**设备键**（哪台设备 / 哪条台账记录），
渲染成 `错误码 [阶段/设备键] 说明`，可直接贴进工单或日志。

---

## 9. 重试、退避与幂等语义

### 9.1 重试矩阵

| 情形 | 错误码 | 动作 |
|------|--------|------|
| 上游 5xx / 超时 / 连不上 | `UPSTREAM_5XX` / `UPSTREAM_TIMEOUT` / `UPSTREAM_UNAVAILABLE` | 指数退避重投，次数可配（默认 3） |
| 上游 429 限流 | `UPSTREAM_4XX` | 退避后重投 |
| 401 / 403 / 404 / 422 / 字段改名 | `AUTH_FAILED` / `ENDPOINT_NOT_FOUND` / `UPSTREAM_4XX` / `PAYLOAD_INVALID` | **不重投**，报错并留人工处理 |
| 凭据缺失 | `CONFIG_MISSING_CREDENTIAL` | **不发请求**，直接报错（错误信息只含键名） |
| 写入队列满 | `QUEUE_FULL` | **不受理这批**，报错让调用方退避后重投；本批数据仍在调用方手里，重投不产生重复 |
| 一批里部分被拒 | `PARTIAL_SUCCESS` | 成功的照常入库；被拒的单独计数并写重放文件，**只重放失败的那部分** |
| 待写回队列满（写回腿） | `DISPATCH_QUEUE_FULL` | **不受理这条**，报可重试错误；管理员手里仍有这条请求，退避后重投即可，写回请求不丢 |
| 重投次数用尽且没有待写回队列 | `DISPATCH_RETRY_EXHAUSTED` | 报**不可重试**错误并点名「本条未写回，请人工重试」；请求仍在调用方手里，不静默丢 |

**退避序列可复现**：第 n 次重投前等待 `base × 2^(n-1)`（封顶 `max_delay`），
再叠加一段由 (种子, 第几次退避) 哈希出来的**抖动**（比例 `jitter_ratio`，
默认 0.2，即本次时长的 0 ~ 20%）。

- **不引入随机源**：抖动量由种子哈希出来，同一颗种子必然给出同一条序列 ——
  同一段故障序列两次运行必须得到完全相同的退避时间，否则故障没法复现、
  也没法交材料。
- **抖动不是装饰**：几十台设备被同一波抖动打中时，齐步走的重投会把刚恢复的
  上游再压一遍；错开几十毫秒就没这个问题。换种子即换一条序列。
- **重投次数上限可配**：设备科按上游实际情况拍板（默认 3 次，含首次外呼）。

退避参数落在 `dispatch` 配置节（也可由 `DUR_DISPATCH_*` 环境变量覆盖）：

| 配置项 | 默认值 | 说明 |
|--------|--------|------|
| `dispatch.retry_attempts` | `3` | 总尝试次数（含首次外呼）；1 = 不重投 |
| `dispatch.retry_base_delay` | `200ms` | 首次退避基数 |
| `dispatch.retry_max_delay` | `2s` | 单次退避上限（指数增长的天花板） |
| `dispatch.retry_seed` | `20261126` | 抖动种子：同种子 → 同序列，换种子 → 换序列 |
| `dispatch.retry_jitter_ratio` | `0.2` | 抖动比例（相对本次退避时长，0 ~ 1） |
| `dispatch.pending_queue_path` | `data/dispatch/pending.json` | 待写回队列路径（重投用尽后请求落这里） |
| `dispatch.pending_queue_capacity` | `500` | 待写回队列容量上限（条）；满了报 `DISPATCH_QUEUE_FULL`（可重试） |

**重投带同一把幂等键**：写回腿上的每一次重投都用**算好的那一把**键
（`sha256(device_code|rule_id|window_start|window_end)`），不随重投次数变化 ——
上游据此保证「重投不产生第二张工单」。台账回写那一路多带 `status_source`
与 `status` 两个字段，理由见 §9.2。

**重投用尽不丢请求**：重投次数用尽后请求落进**待写回队列**（带同一把键、
证据行与下一次可重投时刻），由 `dispatch-replay` 到点再投；队列满时报
`DISPATCH_QUEUE_FULL`（可重试）且本条不受理。落队列**不算派单成功** ——
调用方必须看「已落队列」这个结论，否则会拿着一张不存在的工单去催临床科室。

### 9.2 幂等

| 场景 | 幂等键 | 语义 |
|------|--------|------|
| 派工单 | `sha256(device_code\|rule_id\|window_start\|window_end)` | 同一键重投**不产生第二张工单**；上游回 `409` 视为成功。键相同但内容不同（规则版本或窗口变了）报 `IDEMPOTENCY_KEY_CONFLICT`，进冲突队列人工裁决 |
| 写回台账 | `sha256(device_code\|rule_id\|window_start\|window_end\|status_source\|status)` | 同一件事重投**不会把台账写两次**；命中同键直接返回既有结果，不发外呼。多出 `status_source` 与 `status` 两个字段是刻意的：派工单、回写台账、撤回回退是三件事，目标状态各不相同，用同一把键上游会把撤回当重复请求吞掉、退不回去了 |
| 事实行入库 | `(EntityKey, Metric, TS, Source)` | 重复写入按这四元组去重 |
| 队列满后重投 | — | 未受理的批次不留在队列里，重投不会重复 |

**键与内容指纹分工**：幂等键只吃四个字段，回答「是不是同一件事」；内容指纹
（规则 id / 规则集版本 / 窗口 / 阈值 / 基线版本 / 证据行 / 建议动作）回答
「内容有没有变」。键相同而指纹不同 → `IDEMPOTENCY_KEY_CONFLICT`，既有工单号
原样保留，冲突进队列等人工裁决。**确认人不进指纹** —— 换一个设备科的人确认
同一条结论属二次确认，复用既有工单。

**落库顺序**：外呼之前先把幂等键占位写进 `dispatch_log`（`pending`），拿到
回执后再结算（`dispatched` + 工单号）。这样「工单派出去了但台账里查不到」
不可能发生 —— 崩在中间只会留下一条 `pending` 记录，重启后重投不会多派一张。

### 9.3 背压与部分成功

- **队列满**：内存装不下的先落盘兜底（按序号命名，先进先出）；总量超上限时报
  `QUEUE_FULL`（可重试）且**这批不受理** —— 调用方手里仍有数据，重投不重不丢。
- **部分成功**：下游能逐条给结果时，一批里成功的照常入库，被拒的单独计数、写入
  `replay.jsonl` 重放文件（带原始行引用、错误码与原因），不静默改数据。
- **不静默丢数据**是硬要求：取不到数据与「这台设备没用量」必须分开表达 ——
  前者报 `UPSTREAM_*` / `PAYLOAD_INVALID`，后者才是「真没用量」。

---

## 10. 凭据来源

| 用途 | 环境变量键名（默认） | 配置项（可改键名，不写真值） |
|------|----------------------|------------------------------|
| 设备采集接口 | `DEVICE_GATEWAY_TOKEN` | `credentials.device_gateway_token_env` |
| 资产台账接口（读 + 状态回写） | `ASSET_TOKEN` | `credentials.asset_token_env` |
| ITSM 工单 | `ITSM_TOKEN` | `credentials.itsm_token_env` |
| HIS（只读视图 / 聚合计数） | `HIS_TOKEN` | `credentials.his_token_env` |

- 凭据**只在启动时从环境变量读一次**，留在内存里，不落盘、不进日志、不进错误信息。
- 配置与本文件只出现键名；键名可改（用 `DUR_*` 变量或改配置文件），真值永远只来自环境变量。
- 缺凭据时报 `CONFIG_MISSING_CREDENTIAL`（只含键名），并且**不发起任何请求**。

---

## 11. 替身与未实连范围

| 范围 | 状态 |
|------|------|
| 三个入站 adapter 与统一错误码表 | 本轮**真实实现**，按本文件的字段规范发真实 HTTP 请求 |
| 出站客户端一：ITSM 工单（`internal/dispatch/itsm.go`） | 本轮**真实实现**：真实协议、真实字段规范、凭据从环境变量读；`409` 视为成功、`422` 进冲突队列、回执缺号不算派单成功 |
| 出站客户端二：资产台账状态回写（`internal/dispatch/`） | 字段规范已定（本文件 §7），客户端实现落在写回状态机那条任务（id 40） |
| `tests/` 下的脱敏样例与本地协议替身（`tests/itsmstub`） | **只用于验证**，不是最终对接方式；产品代码里没有任何地方引用它 |
| 真实院内端点 | 本轮**未实连**（无院内凭据）：以协议兼容性测试与本地协议替身实跑验证，接入条件 = 院内提供基址、只读账号与四个令牌环境变量 |

---

## 12. 导出产物的格式选型（本地文件 · 不走 HTTP）

导出层不新增对外端点 —— 月度清单与证据附页都是本地文件。但「附页用什么
格式」要在本文件里定死，否则下次做导出的人会各选各的。

| 产物 | 格式选型 | 理由 | 实现 |
|---|---|---|---|
| 月度《设备使用情况与闲置设备清单》 | **单表 CSV**（UTF-8 + BOM + CRLF） | 一行一台设备，列多（36 列），是「一列一属性」的宽表；CSV 用 Excel / WPS 直接打开不乱码，字段规范在 §12.1 | `internal/report/report.go` |
| 证据附页 | **多表 xlsx**（一张索引表 + 每个命中一张表） | 「每个命中一段」= 多张工作表；打开一个文件就能翻，不用开八个窗口、不会发错；本项目已有纯标准库的 xlsx **读**取实现（厂商名录 `roster.xlsx`），写一个最小可用的多表写出器**不引第三方依赖** —— 院内离线环境装包是真实约束 | `internal/report/appendix_xlsx.go` + `internal/xlsx/` |

### 12.1 月度清单的列规范

- 列序固定（36 列，见 `internal/report/report.go` 的 `Header`），分四组：
  「这台设备是谁」「判了什么」「凭什么判」「处理到哪一步」；
- UTF-8 **带 BOM** + CRLF：Excel 认 BOM 才按 UTF-8 解码，没有它中文名在
  Excel 里是乱码，而且乱得很隐蔽 —— 双击打开看不出问题，复制到别的表里才炸；
- 单元格上限 32767 字符（Excel 硬限）：自由文本截断留尾标；**证据引用按条
  裁，不切字符** —— 半截的「文件名:行号」指不回任何原始行；
- **没有「导出时间」列**：期次是口径的一部分，不是跑批的时刻。同一份输入
  两次导出逐字节一致（归档要签字，两份不一样的文件说不清哪份算数）。

### 12.2 证据附页的工作簿规范

| 项 | 规范 |
|---|---|
| 工作表 | 第一张固定叫「附页索引」（命中 id / 清单行号 / 工作表 / 资产编号 / 厂商编号 / 设备名称 / 科室 / 结论），其后每个命中一张表，名字 `命中NN <资产编号>` |
| 表名约束 | ≤31 字符，不含 `: \ / ? * [ ]`；重名**报错**不静默改名（表名带命中 id，改名等于把「哪张表是哪条命中」弄丢了） |
| 单元格 | 文本用内联字符串（不建共享字符串表）；数值写数值（能被 Excel 求和）；数值收敛到四位小数（与清单同一口径，避免出现 3.5999999999999996 这种浮点尾数） |
| 每段内容 | 前 8 行是这段结论的依据（命中 id / 清单行号 / 期次 / 规则集版本 / 设备 / 结论 / 依据 / 窗口 / 阈值 / 数值 / 依据出处 / 证据条数 / 原始编码），第 10 行是表头，其后是原始流水行 |
| 原始行文本 | **保真不改写**，且不裁剪；归一后的维度另列一栏；原始编码有混编的按来源文件标注（`utf-8` / `utf-8+gb18030`），查不到写「未标注」 |
| 写出前处理 | 去掉 XML 1.0 不允许的控制字符与非法 UTF-8 字节 —— 带着它们写进 xlsx，Excel 会报「文件已损坏」 |

附页**不含凭据真值**，也不含患者信息：只有设备标识、科室、量值、原始流水行
与操作人。
