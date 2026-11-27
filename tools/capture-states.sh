#!/usr/bin/env bash
# 七态 + 响应式四档 · 真实运行截图采集（任务 48）
#
# 这些截图是「实测证据」：每一张都是常驻服务真跑起来、headless Chrome
# 真点真按之后落的盘，不是设计稿。
#
# 前置条件（两条命令，另开一个终端）：
#
#   # 1) ITSM 协议替身（只用于验证，不是最终对接方式）
#   go run ./tests/itsmstub --addr 127.0.0.1:9101
#
#   # 2) 常驻服务（带规则集，命中项才有「确认派单」可按）
#   DUR_INGEST_ITSM_BASE_URL=http://127.0.0.1:9101 \
#   ITSM_TOKEN=stub-token-local-only \
#   go run ./cmd/device-utilization-review serve \
#     --samples tests/samples --dept-names tests/samples/dept_names.csv \
#     --rule-set config/rules/idle-utilization.yaml --rule-id R5-idle \
#     --addr 127.0.0.1:8420
#
# 用法：
#   bash tools/capture-states.sh            # 采集到 docs/screenshots/
#   BASE=http://127.0.0.1:8420 bash tools/capture-states.sh
set -euo pipefail

cd "$(dirname "$0")/.."

BASE="${BASE:-http://127.0.0.1:8420}"
OUT="docs/screenshots"
SHOT="python3 tools/shot.py"

mkdir -p "$OUT"

echo "== 七态 =="

# 1 默认态：满数据的命中项列表
$SHOT --url "$BASE/hits" --out "$OUT/state-default-1440.png" \
  --width 1440 --height 900 --wait-selector "#hit-rows tr"

# 2 悬停态：真鼠标停在第三行（血液透析机）
$SHOT --url "$BASE/hits" --out "$OUT/state-hover-1440.png" \
  --width 1440 --height 900 --wait-selector "#hit-rows tr" \
  --hover "#hit-rows tr:nth-child(3)"

# 3 按下态：点开第一条闲置判定，真按住「确认派单」不松开
$SHOT --url "$BASE/hits" --out "$OUT/state-press-1440.png" \
  --width 1440 --height 1500 --wait-selector "#hit-rows tr" \
  --eval "new Promise(r => { document.querySelector('#hit-rows tr:nth-child(1)').click(); setTimeout(() => { window.scrollTo(0, 0); r('drawer=' + document.getElementById('app').dataset.drawer); }, 900); })" \
  --press ".drawer-actions .btn-primary"

# 4 焦点可见态：连按 10 次 Tab，焦点落在搜索框
#   （搜索框自身 outline:none，焦点环画在外层 .search-box:focus-within 上 ——
#    这一张就是「焦点环没被悄悄干掉」的证据）
$SHOT --url "$BASE/hits" --out "$OUT/state-focus-1440.png" \
  --width 1440 --height 900 --wait-selector "#hit-rows tr" \
  --tab 10

# 5 禁用态：点开一条「未闲置」判定 —— 确认派单按钮禁用并写明原因
$SHOT --url "$BASE/hits" --out "$OUT/state-disabled-1440.png" \
  --width 1440 --height 1500 --wait-selector "#hit-rows tr" \
  --eval "new Promise(r => { document.querySelector('#hit-rows tr:nth-child(3)').click(); setTimeout(() => { const b=document.querySelector('.drawer-actions .btn-primary'); r('disabled=' + (b? b.disabled : 'n/a') + ' title=' + (b? b.title : '')); }, 900); })"

# 6 加载态：把 /api/v1/* 请求挂起不返回，界面停在骨架屏
$SHOT --url "$BASE/hits" --out "$OUT/state-loading-1440.png" \
  --width 1440 --height 900 --pause-api --wait-ms 2500

# 7 空态：处置=已驳回 本期没有 → 空态带两个下一步动作
$SHOT --url "$BASE/hits?state=dismissed" --out "$OUT/state-empty-1440.png" \
  --width 1440 --height 900 --wait-selector "#hit-rows" \
  --eval "new Promise(r => { const t=setInterval(()=>{const p=document.querySelector('.view-panel[data-view=\"hits\"]'); if(p && p.dataset.state==='empty'){clearInterval(t); r('state=empty');}},150); })"

# 8 错态：把 /api/v1/* 请求掐掉，界面给错误码与重试入口
$SHOT --url "$BASE/hits" --out "$OUT/state-error-1440.png" \
  --width 1440 --height 900 --block-api --wait-ms 2500

echo "== 响应式四档（抽屉打开，验「不遮主表」） =="

for w in 1440 1024 768 390; do
  $SHOT --url "$BASE/hits" --out "$OUT/responsive-${w}.png" \
    --width "$w" --height 1100 --wait-selector "#hit-rows tr" \
    --eval "new Promise(r => { document.querySelector('#hit-rows tr:nth-child(1)').click(); setTimeout(() => { window.scrollTo(0, 0); r('drawer=' + document.getElementById('app').dataset.drawer); }, 900); })"
done

echo
echo "截图已落 $OUT/ ："
ls -1 "$OUT"/state-*.png "$OUT"/responsive-*.png
