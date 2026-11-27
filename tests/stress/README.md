# 压力集（不参与通过判定）

> **压力集不参与通过判定。** 这里的每一行数据都是生成器造的，**没有任何人工标注的结论**，
> 因此**不得**用它算 precision / recall，也不得在 README、评审材料或验收报告里引用
> 它的准确率数字 —— 生成器按什么规则造数，规则当然全过，那是自证循环。

## 它管什么

| 用途 | 说明 |
|---|---|
| 规模与耗时 | 200 台设备 × 90 天 × 3 家厂商字段名变体，跑一遍看接入与判定是否撑得住 |
| 编码回退 | `vendor_b` 按 **GB18030** 落盘，验证编码探测与非法字节回退在真实体量下不崩 |
| 脏行鲁棒性 | 30 条脏行（缺列、空数量、非法数量、非法时间、空设备编号、重复表头、超长字段、整行缺列）分散投进三家厂商的导出里 |
| 字段名变体 | 三家厂商表头各写各的：`asset_no/check_time/item_code/quantity`、`device_no/ts/code/qty`、`设备编号/使用时间/项目编码/数量` |
| 多来源绑定 | 约 10% 的设备同时出现在两家厂商的导出里，验证一台设备多来源的绑定与去重 |
| 可复现 | 同种子两次生成**逐字节一致**（规模问题要能复现、才能交材料） |

## 生成方式

```bash
# 默认规模：200 台设备 × 90 天，30 条脏行，输出到 tests/stress/data/
go run ./tests/stress/cmd/gen -out tests/stress/data

# 调规模（压测用）
go run ./tests/stress/cmd/gen -out tests/stress/data -devices 500 -days 180 -dirty 60 -seed 42
```

输出目录在 `.gitignore` 的 `data/` 规则内，**不进版本库**；需要时用上面的命令重跑。

## 产出结构

```
tests/stress/data/
├── manifest.json                     # 规模清单（设备数 / 天数 / 行数 / 脏行数）
├── asset_ledger.csv                  # 资产台账（权威实体源，含 device_alias 列）
└── usage-inbox/2025-06-01/
    ├── vendor_a.csv                  # UTF-8，字段名 asset_no/check_time/item_code/quantity/device_name
    ├── vendor_b.csv                  # GB18030，字段名 device_no/ts/code/qty
    └── vendor_c.csv                  # UTF-8，中文表头 设备编号/使用时间/项目编码/数量/设备名称
```

## 用量形态

生成器造四类设备，用来压不同的分支：

| 形态 | 占比 | 用途 |
|---|---|---|
| `normal` | 约 57% | 日均稳定，压常规路径 |
| `idle` | 约 14% | 后半程归零，压闲置判定与基线窗口 |
| `sparse` | 约 14% | 每三天才有一次，压缺采样与覆盖度判定 |
| `seasonal` | 约 14% | 固定日子停用，压季节性排除与周末形态 |

台账 `status` 里同时混了 `在用 / 闲置 / 返修 / 调拨` 四种，用来压排除态分支。

## 自检

```bash
go test ./tests/stress/          # 确定性、规模、脏行条数、编码往返、隔离约定
```

隔离约定由 `stress_test.go` 守着：

- 生成器**不得**引用金标准目录、不得产出任何标签字段；
- `manifest.json` 里不得出现 `expected_verdict` / `expected_basis` 之类的字段。

> 判定质量只看 `tests/gold/`（人工标注）与 `tests/gold/rules/`（规则离线用例）。
> 两套的边界与门槛见 `../gold/README.md` 与 round 根 `spec.md`。
