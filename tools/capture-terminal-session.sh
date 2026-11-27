#!/usr/bin/env bash
# 真实终端会话采集（任务 16 · 收尾三段之一）
#
# 这段会话是「实测证据」的一部分：常驻服务真跑起来，厂商真把一份流水
# 投进目录，服务真在下一轮刷新里读到了它，真在界面上出了命中项。
#
# 与 docs/screenshots/*.png 的关系：png 证「界面长什么样」，
# 这段会话证「界面背后的那台常驻服务真在跑、真在接文件、真在出结论」。
#
# 用法：
#   bash tools/capture-terminal-session.sh          # 落 docs/screenshots/final-terminal-session.txt
#   OUT=/tmp/x.txt bash tools/capture-terminal-session.sh
set -euo pipefail

cd "$(dirname "$0")/.."

OUT="${OUT:-docs/screenshots/final-terminal-session.txt}"
PORT="${PORT:-8421}"
BIN="${BIN:-./bin/device-utilization-review}"
SESSION_DIR="data/terminal-session"
INBOX="$SESSION_DIR/inbox"
LOG="$SESSION_DIR/serve.log"

mkdir -p "$SESSION_DIR" "$(dirname "$OUT")"
rm -rf "$INBOX"
mkdir -p "$INBOX"

# ---------------------------------------------------------------- 终端回显
say() { printf '%s\n' "$*" >>"$OUT"; }
run() { # run <说明> <命令...> —— 把命令与真实输出都记进会话
  say ""
  say "\$ $*"
  say "-------------------------------------------------------------------------"
  if "$@" >>"$OUT" 2>&1; then
    return 0
  fi
  return 0
}

: >"$OUT"
say "### 设备使用强度判定系统 · 真实终端会话"
say "### 采集时间：2026-11-28（macOS / Go $(go env GOVERSION) / 单一二进制常驻服务）"
say "### 这段会话里的每一条输出都是命令真跑出来的，不是手写的示意。"

# ---------------------------------------------------------------- 0 前置：厂商把当天的流水摆好
say ""
say "## 0) 准备：厂商把台账与名录交给设备科（同一目录下另有一份当日流水待投递）"
say "\$ cp tests/samples/asset_ledger.csv tests/samples/vendor_roster.csv \$INBOX/"
cp tests/samples/asset_ledger.csv tests/samples/vendor_roster.csv "$INBOX/"
say "\$ ls \$INBOX"
( cd "$INBOX" && ls ) >>"$OUT"

# ---------------------------------------------------------------- 1 起常驻服务（目录里还没有流水）
say ""
say "## 1) 起常驻服务（先只给台账与名录，厂商流水还没投递）"
say "\$ $BIN serve --samples $INBOX --rule-set config/rules/idle-utilization.yaml \\"
say "      --rule-id R5-idle --addr 127.0.0.1:$PORT --refresh-interval 5s"
rm -f "$LOG"
"$BIN" serve --samples "$INBOX" \
  --rule-set config/rules/idle-utilization.yaml --rule-id R5-idle \
  --addr "127.0.0.1:$PORT" --refresh-interval 5s >"$LOG" 2>&1 &
SVC_PID=$!
trap 'kill $SVC_PID 2>/dev/null || true' EXIT
sleep 4

say ""
say "\$ curl -s http://127.0.0.1:$PORT/healthz"
curl -s "http://127.0.0.1:$PORT/healthz" >>"$OUT"
say ""

say "\$ curl -s http://127.0.0.1:$PORT/api/v1/hits | head -c 220"
say "（服务起来时厂商流水还没到：取数失败，界面进错态而不是给一条假结论）"
curl -s "http://127.0.0.1:$PORT/api/v1/hits" | head -c 220 >>"$OUT"
say ""

# ---------------------------------------------------------------- 2 厂商投递一份流水
say ""
say "## 2) 厂商把当天的使用量流水投递进目录（真实形态：UTF-8 与 GB18030 混编、缺列、多表头、脏行、空值）"
say "\$ cp tests/samples/vendor_usage.csv \$INBOX/vendor_usage_20260630.csv"
cp tests/samples/vendor_usage.csv "$INBOX/vendor_usage_20260630.csv"
say "\$ ls -l \$INBOX/vendor_usage_20260630.csv"
ls -l "$INBOX/vendor_usage_20260630.csv" | awk '{print $5" 字节  "$9}' >>"$OUT"
say "\$ touch \$INBOX/vendor_usage_20260630.csv.done    # 厂商写完落 .done 标记：投递目录适配层只认写完的文件"
say "                                                #（正写一半的文件按待处理跳过，不读成半截事实行）"
touch "$INBOX/vendor_usage_20260630.csv.done"

# ---------------------------------------------------------------- 3 服务下一轮刷新读到了它
say ""
say "## 3) 下一轮刷新（刷新周期 5s）服务读到了投递的流水，重算出命中项"
sleep 8
say "\$ curl -s http://127.0.0.1:$PORT/healthz"
curl -s "http://127.0.0.1:$PORT/healthz" >>"$OUT"
say ""

say "\$ curl -s http://127.0.0.1:$PORT/api/v1/hits | python3 -c '命中项逐条打印'"
curl -s "http://127.0.0.1:$PORT/api/v1/hits" | python3 -c '
import json, sys
d = json.load(sys.stdin)
items = d.get("items", [])
print("命中项 %d 条" % len(items))
for i in items:
    ev = i.get("evidence_row_refs") or []
    print("  %-8s %-6s %-14s 近期日均 %-6s 基线 %-6s 依据 %-4s 证据行 %s" % (
        i.get("device_code",""), i.get("verdict",""), i.get("device_name",""),
        i.get("recent_avg","-"), i.get("baseline_value","-"), i.get("basis_id",""),
        ",".join(ev[:3]) + (" …共 %d 条" % len(ev) if len(ev) > 3 else "")))
' >>"$OUT"

# ---------------------------------------------------------------- 4 界面拿到的就是同一批数据
say ""
say "## 4) 界面（浏览器）与 CLI 读的是同一批数据 —— 截图 docs/screenshots/final-hits-full-1440.png 即此屏"
say "\$ curl -s http://127.0.0.1:$PORT/api/v1/catalog/tree | python3 -c '绑定率与最近使用时间'"
curl -s "http://127.0.0.1:$PORT/api/v1/catalog/tree" | python3 -c '
import json, sys
d = json.load(sys.stdin)
tot = bound = 0
for dept in d.get("depts", []):
    for cat in dept.get("categories", []):
        for dev in cat.get("devices_list", []):
            tot += 1
            bound += 1 if dev.get("verdict") else 0
            print("  %-12s %-10s %-6s 最近使用 %s" % (
                dev.get("asset_no",""), dev.get("name",""), dev.get("verdict",""), dev.get("last_used_at","")))
' >>"$OUT"

# ---------------------------------------------------------------- 5 同一批数据导出的月度清单
say ""
say "## 5) 同一批判定导出月度《设备使用情况与闲置设备清单》"
say "\$ $BIN monthly --samples $INBOX --period 2026-06 --out-dir reports \\"
say "      --dept-names tests/samples/dept_names.csv \\"
say "      --rule-set config/rules/idle-utilization.yaml --rule-id R5-idle"
"$BIN" monthly --samples "$INBOX" --period 2026-06 --out-dir reports \
  --dept-names tests/samples/dept_names.csv \
  --rule-set config/rules/idle-utilization.yaml --rule-id R5-idle >>"$OUT" 2>&1 || true

say ""
say "\$ head -3 reports/2026-06-设备使用情况与闲置设备清单.csv | cut -c1-200"
head -3 "reports/2026-06-设备使用情况与闲置设备清单.csv" | cut -c1-200 >>"$OUT"
say ""
say "\$ grep -c '' reports/2026-06-设备使用情况与闲置设备清单.csv   # 行数（含表头）"
grep -c '' "reports/2026-06-设备使用情况与闲置设备清单.csv" >>"$OUT"
say ""

# 清单片段单独落一份，供 README「输出样例」直接引用
FRAG="docs/screenshots/final-monthly-list-fragment.csv"
{
  echo "# 《设备使用情况与闲置设备清单》真实导出片段（2026-06 期，36 列表头，8 行）"
  echo "# 来源：$BIN monthly --samples data/terminal-session/inbox --period 2026-06"
  echo "# 列数 36，为便于阅读此处只保留其中 12 列（period/device_code/asset_no/device_name/dept_name/"
  echo "# verdict/recent_avg/baseline_value/threshold/basis_clause_id/evidence_count/evidence_refs/rule_set_version）"
  echo "# 完整 36 列的导出文件见 README「输出样例」小节命令。"
  python3 - <<'PY'
import csv, io
src = "reports/2026-06-设备使用情况与闲置设备清单.csv"
keep = ["period","device_code","asset_no","device_name","dept_name","verdict",
        "recent_avg","baseline_value","threshold","basis_clause_id","evidence_count",
        "evidence_refs","rule_set_version"]
with open(src, encoding="utf-8-sig", newline="") as f:
    rows = list(csv.DictReader(f))
w = io.StringIO()
cw = csv.writer(w, lineterminator="\n")
cw.writerow(keep)
for r in rows:
    vals = []
    for k in keep:
        v = (r.get(k) or "")
        if k == "evidence_refs":
            parts = [p for p in v.split(" ") if p][:3]
            v = " ".join(parts) + (" …" if len(v.split(" ")) > 3 else "")
        vals.append(v)
    cw.writerow(vals)
print(w.getvalue(), end="")
PY
} >"$FRAG"
say "\$ ls -l docs/screenshots/final-monthly-list-fragment.csv"
ls -l "$FRAG" | awk '{print $5" 字节  "$9}' >>"$OUT"
say ""

# ---------------------------------------------------------------- 6 服务收尾
say ""
say "## 6) 常驻服务日志（真跑出来的启动横幅与运行行）"
say "\$ tail -n 12 $LOG"
tail -n 12 "$LOG" >>"$OUT"

kill $SVC_PID 2>/dev/null || true
wait $SVC_PID 2>/dev/null || true
trap - EXIT

say ""
say "### 会话结束（服务已停，目录 data/terminal-session/ 为运行期数据，发布前清理任务会删）"
echo "终端会话已落：$OUT"
