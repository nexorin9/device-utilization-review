#!/usr/bin/env python3
"""界面截图工具（开发期视觉验收用，不参与运行时）。

为什么不用 `chrome --headless --screenshot=...`：
那个开关要等「页面加载完成」才落盘，而本产品的界面**订阅着服务端推流**
（SSE 长连接）。连接一直开着，页面就永远不算加载完 —— headless 会一直
等着，截不出来。任务 3 的骨架截图能成，是因为那时还没接推流。

所以这里改走 Chrome DevTools Protocol：自己控制「什么时候截」，
不等加载完成，只等「要截的东西出现了」。

用法：

    python3 tools/shot.py --url http://127.0.0.1:8420/ \\
        --out docs/screenshots/catalog-1440.png --width 1440 --height 900 \\
        --wait-selector "#device-rows tr"

七态截图（任务 48）：悬停 / 按下 / 焦点可见这三个是浏览器自己触发的
伪类，只能用真实的鼠标与键盘事件制造 —— 写脚本改 class 是假的。

    --hover "#hit-rows tr:nth-child(2)"   真鼠标移上去，截的是真悬停态
    --press "#hit-rows tr:nth-child(2)"   真按下不松开，截的是真按下态
    --tab 3                              连按三次 Tab，焦点落在第三个可聚焦元素
    --pause-api                          把 /api/v1/* 请求挂起不返回 → 界面停在加载态
    --block-api                          把 /api/v1/* 请求直接掐掉 → 界面进错态

依赖：只用 Python 标准库（WebSocket 握手与帧编解码自己实现）。
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

CHROME_CANDIDATES = [
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
    shutil.which("google-chrome") or "",
    shutil.which("chromium") or "",
]


def find_chrome() -> str:
    for path in CHROME_CANDIDATES:
        if path and os.path.exists(path):
            return path
    raise SystemExit("找不到 Chrome/Chromium：请安装后重试，或把可执行文件路径传给 --chrome")


# --------------------------------------------------------------------------
# 极简 WebSocket 客户端（只够跟 CDP 说话：握手 + 文本帧收发）
# --------------------------------------------------------------------------
class WS:
    def __init__(self, url: str, timeout: float = 30.0):
        assert url.startswith("ws://")
        rest = url[len("ws://"):]
        hostport, _, path = rest.partition("/")
        host, _, port = hostport.partition(":")
        self.sock = socket.create_connection((host, int(port or 80)), timeout=timeout)
        self.sock.settimeout(timeout)
        key = base64.b64encode(os.urandom(16)).decode()
        handshake = (
            f"GET /{path} HTTP/1.1\r\n"
            f"Host: {hostport}\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            "Sec-WebSocket-Version: 13\r\n\r\n"
        )
        self.sock.sendall(handshake.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise RuntimeError("WebSocket 握手失败：服务端提前关闭连接")
            buf += chunk
        if b"101" not in buf.split(b"\r\n", 1)[0]:
            raise RuntimeError("WebSocket 握手失败：" + buf.split(b"\r\n", 1)[0].decode(errors="replace"))

    def send(self, payload: str) -> None:
        data = payload.encode()
        header = bytearray([0x81])
        mask = os.urandom(4)
        n = len(data)
        if n < 126:
            header.append(0x80 | n)
        elif n < (1 << 16):
            header.append(0x80 | 126)
            header += struct.pack(">H", n)
        else:
            header.append(0x80 | 127)
            header += struct.pack(">Q", n)
        header += mask
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
        self.sock.sendall(bytes(header) + masked)

    def _read(self, n: int) -> bytes:
        out = b""
        while len(out) < n:
            chunk = self.sock.recv(n - len(out))
            if not chunk:
                raise RuntimeError("WebSocket 连接被关闭")
            out += chunk
        return out

    def recv(self) -> str:
        payload = b""
        while True:
            head = self._read(2)
            fin = head[0] & 0x80
            opcode = head[0] & 0x0F
            masked = head[1] & 0x80
            length = head[1] & 0x7F
            if length == 126:
                length = struct.unpack(">H", self._read(2))[0]
            elif length == 127:
                length = struct.unpack(">Q", self._read(8))[0]
            mask = self._read(4) if masked else b""
            data = self._read(length)
            if masked:
                data = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
            if opcode == 0x8:  # close
                raise RuntimeError("服务端关闭了 WebSocket")
            if opcode == 0x9:  # ping → 回 pong
                continue
            payload += data
            if fin:
                return payload.decode(errors="replace")

    def close(self) -> None:
        try:
            self.sock.close()
        except OSError:
            pass


class CDP:
    def __init__(self, ws_url: str):
        self.ws = WS(ws_url)
        self.seq = 0

    def call(self, method: str, params: dict | None = None, timeout: float = 30.0) -> dict:
        self.seq += 1
        msg_id = self.seq
        self.ws.send(json.dumps({"id": msg_id, "method": method, "params": params or {}}))
        deadline = time.time() + timeout
        while time.time() < deadline:
            msg = json.loads(self.ws.recv())
            if msg.get("id") == msg_id:
                if "error" in msg:
                    raise RuntimeError(f"{method} 失败：{msg['error']}")
                return msg.get("result", {})
        raise TimeoutError(f"{method} 超时")

    def close(self) -> None:
        self.ws.close()


def http_json(url: str, timeout: float = 10.0):
    with urllib.request.urlopen(url, timeout=timeout) as resp:
        return json.loads(resp.read().decode())


# --------------------------------------------------------------------------
# 交互动作：制造真实的 :hover / :active / :focus-visible
# --------------------------------------------------------------------------
def element_center(cdp: "CDP", selector: str):
    """取元素视口坐标；找不到就返回 None。"""
    expr = (
        "(() => {const el = document.querySelector(%s);"
        "if (!el) return null;"
        "const r = el.getBoundingClientRect();"
        "return {x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height};})()"
        % json.dumps(selector)
    )
    res = cdp.call("Runtime.evaluate", {"expression": expr, "returnByValue": True})
    return res.get("result", {}).get("value")


def mouse_move(cdp: "CDP", x: float, y: float) -> None:
    cdp.call("Input.dispatchMouseEvent", {
        "type": "mouseMoved", "x": x, "y": y, "buttons": 0,
    })


def mouse_press(cdp: "CDP", x: float, y: float) -> None:
    cdp.call("Input.dispatchMouseEvent", {
        "type": "mousePressed", "x": x, "y": y,
        "button": "left", "buttons": 1, "clickCount": 1,
    })


def mouse_release(cdp: "CDP", x: float, y: float) -> None:
    cdp.call("Input.dispatchMouseEvent", {
        "type": "mouseReleased", "x": x, "y": y,
        "button": "left", "buttons": 0, "clickCount": 1,
    })


def press_tab(cdp: "CDP", times: int) -> None:
    """连按 Tab：键盘焦点移动 → 目标元素命中 :focus-visible。"""
    for _ in range(times):
        for kind in ("rawKeyDown", "keyUp"):
            cdp.call("Input.dispatchKeyEvent", {
                "type": kind,
                "windowsVirtualKeyCode": 9,
                "nativeVirtualKeyCode": 9,
                "key": "Tab",
                "code": "Tab",
            })
        time.sleep(0.05)


def focused_selector(cdp: "CDP") -> str:
    """当前焦点元素的路径描述（截图后回报用，证明焦点确实落在哪）。"""
    expr = (
        "(() => {const el = document.activeElement; if (!el) return '';"
        "const id = el.id ? '#' + el.id : '';"
        "const cls = el.className && typeof el.className === 'string'"
        " ? '.' + el.className.trim().split(/\\s+/).join('.') : '';"
        "return el.tagName.toLowerCase() + id + cls;})()"
    )
    res = cdp.call("Runtime.evaluate", {"expression": expr, "returnByValue": True})
    return res.get("result", {}).get("value") or ""


def hover_state(cdp: "CDP", selector: str):
    """真鼠标悬停；返回元素坐标，调用方负责后续截图与移开。"""
    center = element_center(cdp, selector)
    if not center:
        raise SystemExit(f"悬停失败：找不到元素 {selector}")
    mouse_move(cdp, center["x"], center["y"])
    time.sleep(0.3)
    # 自证：悬停态真的挂上了吗？读回计算样式，截图里看不出就白截了。
    probe = (
        "(() => {const el = document.querySelector(%s); if (!el) return 'no-element';"
        "const target = el.tagName === 'TR' ? (el.querySelector('td') || el) : el;"
        "return getComputedStyle(target).backgroundColor;})()"
        % json.dumps(selector)
    )
    res = cdp.call("Runtime.evaluate", {"expression": probe, "returnByValue": True})
    print(f"悬停处计算背景色：{res.get('result', {}).get('value')}")
    return center


def press_state(cdp: "CDP", selector: str):
    """真按下不松开；截图后调用方负责 mouse_release。"""
    center = element_center(cdp, selector)
    if not center:
        raise SystemExit(f"按下失败：找不到元素 {selector}")
    mouse_move(cdp, center["x"], center["y"])
    time.sleep(0.15)
    mouse_press(cdp, center["x"], center["y"])
    time.sleep(0.25)
    return center


def wait_devtools(port: int, timeout: float = 30.0) -> str:
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            return http_json(f"http://127.0.0.1:{port}/json/version")["webSocketDebuggerUrl"]
        except Exception as exc:  # noqa: BLE001 - 启动竞态，重试即可
            last = exc
            time.sleep(0.25)
    raise SystemExit(f"Chrome 调试端口没起来：{last}")


def main() -> int:
    ap = argparse.ArgumentParser(description="用 CDP 给界面截图")
    ap.add_argument("--url", required=True, help="要截的页面地址")
    ap.add_argument("--out", required=True, help="输出 PNG 路径")
    ap.add_argument("--width", type=int, default=1440)
    ap.add_argument("--height", type=int, default=900)
    ap.add_argument("--wait-selector", default="", help="等到这个选择器出现再截（默认等固定时长）")
    ap.add_argument("--eval", default="", help="截图前先在页面里跑这段 JS（验证点击联动时用）")
    ap.add_argument("--eval-after", dest="eval_after", default="",
                    help="交互动作（悬停/按下/键盘）之后再跑这段 JS，用于回读交互后的状态")
    ap.add_argument("--wait-ms", type=int, default=1500, help="固定等待时长（毫秒）")
    ap.add_argument("--chrome", default="", help="Chrome 可执行文件路径")
    ap.add_argument("--port", type=int, default=0, help="调试端口（0 = 随机）")
    ap.add_argument("--hover", default="", help="截图前把真鼠标移到该元素上（制造悬停态）")
    ap.add_argument("--press", default="", help="截图前真按下该元素不松开（制造按下态）")
    ap.add_argument("--tab", type=int, default=0, help="截图前连按 N 次 Tab（制造键盘焦点态）")
    ap.add_argument("--pause-api", action="store_true", help="把 /api/v1/* 请求挂起不返回（界面停在加载态）")
    ap.add_argument("--block-api", action="store_true", help="把 /api/v1/* 请求掐掉（界面进错态）")
    args = ap.parse_args()

    chrome = args.chrome or find_chrome()
    port = args.port or (9222 + (os.getpid() % 500))
    profile = tempfile.mkdtemp(prefix="dur-shot-")
    proc = subprocess.Popen(
        [
            chrome,
            "--headless=new",
            "--disable-gpu",
            "--no-sandbox",
            "--no-first-run",
            "--no-default-browser-check",
            "--disable-extensions",
            "--disable-background-networking",
            "--hide-scrollbars",
            f"--user-data-dir={profile}",
            f"--remote-debugging-port={port}",
            "about:blank",
        ],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    cdp = None
    try:
        wait_devtools(port)
        # /json/new 在新版 Chrome 里要 PUT；用 urllib 的 Request(method="PUT")。
        req = urllib.request.Request(f"http://127.0.0.1:{port}/json/new?{args.url}", method="PUT")
        with urllib.request.urlopen(req, timeout=15) as resp:
            target = json.loads(resp.read().decode())
        cdp = CDP(target["webSocketDebuggerUrl"])
        cdp.call("Page.enable")

        # 接口挂起 / 掐断要在导航之前生效：页面起来后第一次取数就该停住，
        # 界面才会停在加载态或进错态，而不是先渲染一遍满数据再改。
        if args.pause_api:
            cdp.call("Fetch.enable", {"patterns": [{"urlPattern": "*/api/v1/*", "requestStage": "Request"}]})
        if args.block_api:
            cdp.call("Network.enable")
            cdp.call("Network.setBlockedURLs", {"urls": ["*/api/v1/*"]})

        cdp.call("Emulation.setDeviceMetricsOverride", {
            "width": args.width,
            "height": args.height,
            "deviceScaleFactor": 1,
            "mobile": False,
        })
        cdp.call("Page.navigate", {"url": args.url})
        time.sleep(0.8)

        if args.wait_selector:
            deadline = time.time() + 20
            found = False
            while time.time() < deadline:
                res = cdp.call("Runtime.evaluate", {
                    "expression": f"!!document.querySelector({json.dumps(args.wait_selector)})",
                    "returnByValue": True,
                })
                if res.get("result", {}).get("value"):
                    found = True
                    break
                time.sleep(0.25)
            if not found:
                print(f"警告：等到超时也没等到选择器 {args.wait_selector}", file=sys.stderr)

        # 截图前跑一段 JS：验证「点取值跳设备目录」这类联动时用。
        if args.eval:
            res = cdp.call("Runtime.evaluate", {
                "expression": args.eval,
                "returnByValue": True,
                "awaitPromise": True,
            })
            value = res.get("result", {}).get("value")
            if value is not None:
                print(f"页面脚本返回：{value}")

        # 真鼠标悬停：制造 :hover 态（写脚本改 class 造的是假的）。
        if args.hover:
            hover_state(cdp, args.hover)
            print(f"已悬停：{args.hover}")

        # 真键盘焦点：连按 Tab，命中 :focus-visible。
        if args.tab:
            press_tab(cdp, args.tab)
            print(f"已按 Tab ×{args.tab}，当前焦点：{focused_selector(cdp)}")

        # 真按下不松开：制造 :active 态（截图后再松开）。
        release = None
        if args.press:
            release = press_state(cdp, args.press)
            print(f"已按下：{args.press}")

        time.sleep(args.wait_ms / 1000.0)

        # 交互之后再回读状态：悬停/按下/焦点这些伪类只有算样式能自证。
        if args.eval_after:
            res = cdp.call("Runtime.evaluate", {
                "expression": args.eval_after,
                "returnByValue": True,
                "awaitPromise": True,
            })
            value = res.get("result", {}).get("value")
            if value is not None:
                print(f"交互后回读：{value}")

        # 塌没塌：页面级横向溢出（表格自己在 .table-scroll 里滚，不算塌）。
        overflow = cdp.call("Runtime.evaluate", {
            "expression": (
                "JSON.stringify({scrollW: document.documentElement.scrollWidth,"
                " innerW: window.innerWidth})"
            ),
            "returnByValue": True,
        })
        print(f"页面横向宽度：{overflow.get('result', {}).get('value')}")

        shot = cdp.call("Page.captureScreenshot", {"format": "png", "captureBeyondViewport": False})
        os.makedirs(os.path.dirname(os.path.abspath(args.out)), exist_ok=True)
        with open(args.out, "wb") as fh:
            fh.write(base64.b64decode(shot["data"]))
        print(f"已截图：{args.out}（{args.width}x{args.height}）")

        if release:
            mouse_release(cdp, release["x"], release["y"])
        return 0
    finally:
        if cdp is not None:
            cdp.close()
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
        shutil.rmtree(profile, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
