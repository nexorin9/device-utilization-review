# 规则集目录

声明式规则 YAML 放这里。一个规则集一个文件，**文件名即规则集 id**
（如 `idle-utilization.yaml`）。加载与热更新闸门见 `internal/rules/ruleset`。

**规则集与运行配置分开放**：`config/config.yaml` 管「怎么跑」
（地址、周期、窗口长度、存储路径），本目录管「按什么口径判」
（表达式、持续天数、基线算法、阈值、排除态、标签）。

## 文件结构

```yaml
rule_set_id: "idle-utilization"      # 必填，须与文件名一致
version: "2026-01-15"                 # 必填，规则集版本号（历史结论按版本回放）
effective_at: "2026-01-15T00:00:00Z"  # 必填，RFC3339
description: "闲置嫌疑判定口径"        # 选填，一句话说明
rules:                                # 必填，至少一条
  - rule_id: "R5-idle"                # 必填，稳定规则 id（审计链与工单文案引用它）
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions:
      - "调拨在途"
      - "返修停机"
      - "季节性停用"
      - "观察期未满"
    labels:
      severity: "warning"
      category: "闲置嫌疑"
```

## 每条规则六类字段

| 字段 | 必填 | 取值口径 | 写错时的错误码 |
|---|---|---|---|
| `expr` | 是 | 设备域判定表达式（标签选择器 + 窗口 / 基线函数 + 比较算子） | `RULE_LEX_ERROR` / `RULE_SYNTAX_ERROR` |
| `for` | 是 | 持续时长（`30d` / `72h` / `1w`；`0d` = 命中即成立；上限 365d） | `RULE_SET_FOR_INVALID` |
| `baseline` | 是 | 基线算法名，见下表 | `RULE_SET_BASELINE_UNKNOWN` |
| `threshold` | 是 | 闲置阈值比例（`0 < 阈值 ≤ 1`） | `RULE_SET_THRESHOLD_OUT_OF_RANGE` |
| `exclusions` | 是 | 排除态列表（可为空列表 `[]`），见下表 | `RULE_SET_EXCLUSION_UNKNOWN` |
| `labels` | 是 | 标签表（可为空表 `{}`），键为小写字母开头的短横线无关标识 | `RULE_SET_FIELD_TYPE_INVALID` |

**没有默认值**：缺字段就是缺（`RULE_SET_FIELD_MISSING`），不拿默认值顶 ——
「看着配了、其实没生效」是这类系统最难查的一类问题。

**登记在册的基线算法**（口径要设备科书面选定，产品不替科室选）：

| 名字 | 中文 | 含义 |
|---|---|---|
| `self_prev_window` | 自身同期 | 与本台设备上一段等长同期窗口比 |
| `peer_window` | 同类设备同期 | 与同型号同科室设备池同期比（他机的量只作参照） |
| `rolling_median` | 滚动中位数 | 与本台设备历史滚动窗口的中位数比 |

**登记在册的排除态**（与实体层的排除原因同一份词表，两边不许各抄一份）：
`调拨在途` / `返修停机` / `季节性停用` / `观察期未满`。

## 完备度口径段（`completeness`）

「数据不全」怎么判，是**一版要归档、要签字的口径**，写在本目录规则集的
`completeness` 段里（选填；不写就用内置默认口径）：

```yaml
completeness:
  version: "cp-2026-01-20"      # 必填；改了任何一项阈值就要换号
  min_coverage_days: 25         # 选填，近期窗口最少有效天数；不足判采集缺口
  min_baseline_days: 0          # 选填，基线窗口最少有效天数；0 = 不设下限
  max_gap_days: 0               # 选填，允许的最长连续采集缺口；0 = 不限制
  dirty_ratio_threshold: 0.25   # 选填，单来源坏行占比上限（0.25 = 25%）
  require_adjudicated: true     # 选填，歧义未决时判数据不全（默认 true）
```

| 字段 | 取值 | 写坏时的错误码 |
|---|---|---|
| `version` | 口径版本号（与规则集版本号一样：改了就要换号） | `RULE_SET_VERSION_INVALID` |
| `min_coverage_days` | ≥ 0 的整数 | `RULE_SET_FIELD_TYPE_INVALID` |
| `min_baseline_days` | ≥ 0 的整数 | `RULE_SET_FIELD_TYPE_INVALID` |
| `max_gap_days` | ≥ 0 的整数 | `RULE_SET_FIELD_TYPE_INVALID` |
| `dirty_ratio_threshold` | (0, 1] 区间 | `RULE_SET_THRESHOLD_OUT_OF_RANGE` |
| `require_adjudicated` | true / false | `RULE_SET_FIELD_TYPE_INVALID` |

**这一段比别的字段更要紧**：它决定「哪些设备这一期**不出**闲置结论」。把
`dirty_ratio_threshold` 从 0.25 放宽到 0.5，看着只是松了一点，实际上会让一批
设备从「数据不全」翻成「闲置嫌疑」—— 这批结论要发到临床科室、要派工单、
要回写资产台账。

所以改这一段要过**两道**闸门：

1. 换了口径却沿用旧规则集版本号 → `RULE_SET_COMPLETENESS_VERSION_STALE`；
2. 换了口径之后，离线用例集里那七条「数据不全」的用例会被**用新口径重算一遍**
   （`tests/gold/rules/r7_insufficient_data.yaml`，每条都写了
   `completeness_policy: "cp-2026-01-20"`）—— 结论翻了 →
   `RULE_SET_COMPLETENESS_POLICY_CONFLICT`，热更新被拒，在跑的旧版本原样不动。

## 改口径的规矩

阈值与基线属于**设备科口径**，须由设备科书面选定后写入本目录；
改动后先跑离线规则用例集，**不全绿不允许热加载到在跑的规则集**。
历史结论按规则集版本回放，改口径不会让已出的结论悄悄变形。

**改完先自检**：

```bash
make rules     # 加载并校验规则集，只加载不求值
```

校验会指出**哪个文件的哪个字段**错成什么样：缺字段、类型错、字段名拼错、
阈值越界、基线算法未登记，各给一个错误码。一个文件坏了整目录不装 ——
宁可保持旧规则集不动，也不要半新半旧的两版口径混着跑。

**自检过了还要过闸门**：

```bash
# 干跑：只看离线规则用例集过不过，不换口径、不落档案
go run ./cmd/device-utilization-review reload-rules \
  --rules config/rules/idle-utilization.yaml \
  --cases tests/gold/rules --by "设备科 李工" --dry-run

# 全绿才真换：归档这一版（记谁改的、改了哪些字段）并设为生效版本
go run ./cmd/device-utilization-review reload-rules \
  --rules config/rules/idle-utilization.yaml \
  --cases tests/gold/rules --by "设备科 李工" --summary "闲置阈值调整"

# 回看归档过的版本与变更留痕
go run ./cmd/device-utilization-review rules-history --versions data/rule-versions
```

闸门拦下来的时候，它会逐条点名是哪些用例没过、差在哪个字段，例：
「规则 R5-idle 的阈值是 0.25，用例 R5-01 写的是 0.3；改口径要先改离线用例」。
**被拦下的口径不归档、不生效，在跑的旧版本原样不动。**

改口径的顺序是：改 YAML → `make rules` 自检 → `reload-rules --dry-run` 干跑闸门
→ `reload-rules` 真换 → `rules-history` 回看留痕。
