#!/usr/bin/env python3
# SPDX: MIT
"""Measure REAL Chrome on this machine, in the shape detect.py emits.

The reference half of the posture checkpoint: run this on a real Mac and a real
Windows box, run detect.py against our binary for the matching persona, and the
four results combine into packages/browser/posture.json.

Headed on purpose. cuttle runs headed under Xvfb, and a headless reference scores
headlessRating 67 where a real browser scores 0 - measuring against it flatters
us on exactly the signals that decide the outcome.

Dependency-free: the raw CDP websocket is hand-rolled because the Windows
reference box has no websocket-client and should not need one.

Usage: realref.py [--json out.json]

Copy probes.py alongside it: the probe JS is shared with detect.py.
"""
from __future__ import annotations

import base64
import json
import os
import re
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

import probes

CANDIDATES = [
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    r"C:\Program Files\Google\Chrome\Application\chrome.exe",
    r"C:\Program Files (x86)\Google\Chrome\Application\chrome.exe",
]
PORT = 9614

# detect.py's BOTSTOP_JS, copied because realref cannot import detect.py (its
# import-time checks need our binary). Waits for #allTestsDone, which the page adds
# once its refine pass is over and names as the signal automation should wait for.
# Signal cards whose weight reads "+N pts" or "info (0 pts)" are the triggered
# ones, the latter recorded unscored.
BOTSTOP_JS = r"""(() => {
  const txt = (sel, root) => {
    const e = (root || document).querySelector(sel);
    return e ? e.textContent.trim() : null;
  };
  const pts = w => { const m = /(-?\d+) pts/.exec(w || ''); return m ? +m[1] : null; };
  if ((document.getElementById('checker') || {dataset: {}}).dataset.state === 'error') return {error: txt('#status')};
  if (!document.getElementById('allTestsDone')) return null;
  return {
    version: txt('.brand-version'),
    verdict: txt('#verdictLabel'),
    score: +txt('#verdictScore'),
    triggered: [...document.querySelectorAll('#triggeredList li')].map(li => ({
      id: txt('.flag-code', li), label: txt('.flag-label', li), level: txt('.flag-level', li),
      points: pts(txt('.flag-weight', li))})),
    signals: [...document.querySelectorAll('#categoriesRoot .sig-card')]
      .filter(c => /^(\+|info \()/.test(txt('.sig-weight', c) || ''))
      .map(c => ({name: txt('.sig-name', c), probe: txt('.sig-code', c),
                  points: pts(txt('.sig-weight', c)), value: txt('.sig-val', c)})),
  };
})()"""

# Values that look like an IP address are withheld, as detect.py does: the
# metrics file becomes the committed posture.json.
_ADDRESS = re.compile(r"\b(?!\d{1,3}\.0\.0\.0\b)(?:\d{1,3}\.){3}\d{1,3}\b"
                      r"|\b(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{1,4}\b", re.I)


def scrub(value):
    if isinstance(value, str):
        return _ADDRESS.sub("<ip>", value)
    if isinstance(value, list):
        return [scrub(v) for v in value]
    if isinstance(value, dict):
        return {k: scrub(v) for k, v in value.items()}
    return value


def find_chrome() -> str:
    for c in CANDIDATES:
        if os.path.exists(c):
            return c
    sys.exit("real Chrome not found")


class Conn:
    def __init__(self, url: str) -> None:
        hp, path = url.split("://", 1)[1].split("/", 1)
        host, port = hp.split(":")
        self.s = socket.create_connection((host, int(port)), timeout=240)
        key = base64.b64encode(os.urandom(16)).decode()
        self.s.sendall((f"GET /{path} HTTP/1.1\r\nHost: {hp}\r\nUpgrade: websocket\r\n"
                        f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\n"
                        f"Sec-WebSocket-Version: 13\r\n\r\n").encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            buf += self.s.recv(4096)
        self.id = 0

    def _send(self, obj: dict) -> None:
        data = json.dumps(obj).encode()
        mask = os.urandom(4)
        n = len(data)
        hdr = b"\x81" + (bytes([0x80 | n]) if n < 126 else b"\xfe" + struct.pack(">H", n))
        self.s.sendall(hdr + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    def _recv(self) -> dict:
        def rd(n: int) -> bytes:
            b = b""
            while len(b) < n:
                b += self.s.recv(n - len(b))
            return b
        _, b2 = rd(2)
        ln = b2 & 127
        if ln == 126:
            ln = struct.unpack(">H", rd(2))[0]
        elif ln == 127:
            ln = struct.unpack(">Q", rd(8))[0]
        return json.loads(rd(ln))

    def cmd(self, method: str, params: dict) -> dict:
        self.id += 1
        mine = self.id
        self._send({"id": mine, "method": method, "params": params})
        while True:
            msg = self._recv()
            if msg.get("id") == mine:
                return msg

    def eval(self, expr: str, await_promise: bool = True, context: int | None = None):
        params = {"expression": expr, "returnByValue": True, "awaitPromise": await_promise}
        if context is not None:
            params["contextId"] = context
        r = self.cmd("Runtime.evaluate", params)
        return r.get("result", {}).get("result", {}).get("value")


def open_isolated(c: Conn, url: str) -> int:
    """Navigate, wait for the new document, and return an isolated world on it.

    Detector pages hook main-world natives to catch drivers, so detect.py reads
    them from an isolated world; the reference reads them the same way. The wait
    keys on the navigation's own loaderId, as detect.py's open_page does.
    """
    nav = c.cmd("Page.navigate", {"url": url}).get("result", {})
    if nav.get("errorText"):
        raise RuntimeError(nav["errorText"])
    deadline = time.time() + 45
    while True:
        frame = c.cmd("Page.getFrameTree", {}).get("result", {}).get("frameTree", {}).get("frame", {})
        if frame.get("loaderId") == nav.get("loaderId") and c.eval("document.readyState", False) != "loading":
            break
        if time.time() > deadline:
            raise TimeoutError(f"{url} did not load within 45s")
        time.sleep(1)
    world = c.cmd("Page.createIsolatedWorld", {"frameId": frame["id"], "worldName": "realref"})
    return world["result"]["executionContextId"]


def main() -> int:
    out = None
    if "--json" in sys.argv:
        out = sys.argv[sys.argv.index("--json") + 1]
    chrome = find_chrome()
    profile = tempfile.mkdtemp()
    proc = subprocess.Popen(
        [chrome, f"--remote-debugging-port={PORT}", f"--user-data-dir={profile}",
         "--no-first-run", "--no-default-browser-check", "--remote-allow-origins=*",
         # The primary display: screen, availTop, gamut and HDR follow the
         # window's display, and a secondary monitor is not the laptop baseline.
         "--window-position=0,0", "about:blank"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    targets = None
    for _ in range(120):
        try:
            targets = json.load(urllib.request.urlopen(
                f"http://127.0.0.1:{PORT}/json/list", timeout=1))
            break
        except Exception:
            time.sleep(0.5)
    if not targets:
        sys.exit("real Chrome never exposed a CDP target")
    c = Conn(next(t for t in targets if t["type"] == "page")["webSocketDebuggerUrl"])
    # The exact build, on both OSes: chrome.exe has no --version.
    version = json.load(urllib.request.urlopen(f"http://127.0.0.1:{PORT}/json/version", timeout=5))
    metrics: dict = {"persona": "real", "binary": Path(chrome).name,
                     "binary_version": version.get("Browser", "")}

    # Secure context: several of these are gated on it.
    c.cmd("Page.navigate", {"url": f"http://127.0.0.1:{PORT}/json/version"})
    time.sleep(2)
    metrics["basics"] = json.loads(c.eval(
        "JSON.stringify({ua: navigator.userAgent, platform: navigator.platform,"
        " hc: navigator.hardwareConcurrency, mem: navigator.deviceMemory,"
        " touch: navigator.maxTouchPoints, langs: navigator.languages,"
        " share: typeof navigator.share, bluetooth: typeof navigator.bluetooth,"
        " usb: typeof navigator.usb, barcode: 'BarcodeDetector' in window,"
        " scrH: screen.height, scrAvailH: screen.availHeight, dpr: devicePixelRatio,"
        # Same three the persona side reports, so the checkpoint compares like
        # with like. On real hardware these are true by definition - which is
        # the point: it records what "agreeing" looks like on a real machine.
        " mmDevice: matchMedia(`(device-width: ${screen.width}px) and"
        " (device-height: ${screen.height}px)`).matches,"
        " mmRes: matchMedia(`(resolution: ${devicePixelRatio}dppx)`).matches,"
        " heapLimitGB: (performance.memory ? +(performance.memory.jsHeapSizeLimit/1073741824).toFixed(2) : null)})"))

    metrics["probes"] = probes.run(c)

    c.cmd("Page.navigate", {"url": "https://abrahamjuliot.github.io/creepjs/"})
    time.sleep(50)
    for _ in range(30):
        if c.eval("typeof window.Fingerprint === 'object' && window.Fingerprint !== null") is True:
            break
        time.sleep(3)
    fp = json.loads(c.eval(
        "JSON.stringify({h: window.Fingerprint.headless || {},"
        " lies: Object.keys((window.Fingerprint.lies||{}).data || {})})") or "{}")
    h = fp.get("h", {})
    metrics["creepjs"] = {
        "headlessRating": h.get("headlessRating"),
        "stealthRating": h.get("stealthRating"),
        "likeHeadlessRating": h.get("likeHeadlessRating"),
        "platformEstimate": (h.get("platformEstimate") or [{}])[0],
        "likeHeadless": sorted(k for k, v in (h.get("likeHeadless") or {}).items() if v),
        "lies": sorted(fp.get("lies", [])),
    }

    try:
        c.cmd("Page.navigate", {"url": "https://deviceandbrowserinfo.com/are_you_a_bot"})
        time.sleep(10)
        txt = c.eval("document.body ? document.body.innerText : ''", False) or ""
        d = json.loads(txt[txt.find("{"):txt.rfind("}") + 1])
        det = d.get("details", d)
        metrics["are_you_a_bot"] = {
            "isBot": d.get("isBot"),
            "flagged": sorted(k for k, v in det.items() if v is True) if isinstance(det, dict) else [],
            "workerValues": c.eval(probes.DABI_WORKER_JS, False),
        }
    except Exception as e:
        metrics["are_you_a_bot"] = {"error": f"{type(e).__name__}"}

    # The page explains every signal in prose, so HUMAN and AUTOMATED appear in its
    # body whatever the verdict: read the verdict element, as detect.py does.
    try:
        ctx = open_isolated(c, "https://botstop.io/")
        deadline = time.time() + 90
        d = None
        while d is None:
            d = c.eval(BOTSTOP_JS, False, context=ctx)
            if d is None:
                if time.time() > deadline:
                    raise TimeoutError("botstop gave no result in 90s")
                time.sleep(2)
        metrics["botstop"] = scrub(d)
    except Exception as e:
        metrics["botstop"] = {"error": f"{type(e).__name__}: {scrub(str(e))}"}

    proc.terminate()
    print(json.dumps(metrics, indent=2, sort_keys=True))
    if out:
        Path(out).write_text(json.dumps(metrics, indent=2, sort_keys=True) + "\n")
        print(f"\n[realref] metrics -> {out}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
