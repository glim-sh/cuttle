#!/usr/bin/env python3
# SPDX: MIT
"""Manual detector harness: run a built binary against external detectors.

Deliberately NOT a gate. These pages are third-party and change without notice,
and CreepJS deleted its trust score upstream in 2025, so there is no stable
number to assert. This exists to make step 7 of the release workflow repeatable
and attributable: one command per persona, output pasted into the release notes
beside the sha it describes.

The flag set is READ from packages/cuttle/internal/fingerprint/testdata/golden.json rather than
restated here. Hand-copied flag sets were the cause of two false findings during
the 151 rebase - a probe missing --enable-features=WebBluetooth "discovered" that
navigator.bluetooth was absent, and one missing --fingerprint-device-memory
"discovered" a memory incoherence. Both were the harness, not the browser. The
golden is what production emits, so deriving from it makes that class impossible.

Only abrahamjuliot.github.io is the genuine CreepJS; the creepjs.org/.com style
domains are flagged upstream as malicious mirrors.

What it runs, and why each one earns its place:

  persona basics      what production actually reports, from a secure origin
  probes              probes.py, the same JS realref.py runs on real Chrome, incl.
                      worker realm vs main thread - the classic spoof-only-the-
                      main-thread miss, which no external page reports cleanly
  driver-shaped CDP   console getter reads with Runtime enabled, the state every
                      driver runs in and every other section avoids (#50)
  CreepJS             persona coherence (platformEstimate reads the font pack)
                      and whether our OWN spoofs are named as lies
  are_you_a_bot       isAutomatedWithCDP and friends, over repeated loads
  CDP mouse leak      hasCDPMouseLeak from dabi's login form, filled in and
                      submitted on production's input path - the page scores
                      nothing until the form is submitted
  botstop             a live production verdict and, since v12, the signals
                      behind it
  rebrowser           driver-layer leaks (popup blocking, Runtime.enable, ...),
                      once with Runtime off and once on
  fingerprint-scan    the automation artifacts window.FINGERPRINT_SCAN reports,
                      and its drifting bot score
  pixelscan,          weak targets kept for continuity: verdict, masking and
  BrowserScan,        tampering fields recorded as data, never asserted
  IPHey, Fingerprint
  playground
  tcp/ip classify     the OS guess from our TCP SYN, which is structurally the
                      container's Linux and contradicts both personas

Every external section is isolated: a third-party page being down, slow or
restructured degrades one line and never fails the run. None of this is a gate.
Detector pages are read from an isolated world wherever the value is in the DOM,
and values that look like an IP address are withheld, because the metrics file
becomes the committed posture.json.

Usage: BROWSER_BINARY_PATH=... detect.py <windows|macos>   (needs DISPLAY)
"""
from __future__ import annotations

import json
import math
import os
import random
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

import probes

# --merge combines measurement files. It is pure JSON: no browser, no websocket,
# no display. Gating it behind the measurement preflight meant an operator could
# not assemble the checkpoint anywhere except a machine set up to run the probes,
# which is the one place they had already finished running them.
MERGING = "--merge" in sys.argv

if MERGING:
    websocket = None  # type: ignore[assignment]
else:
    try:
        import websocket  # type: ignore
    except ImportError:
        print("ERROR: pip install websocket-client", file=sys.stderr)
        sys.exit(2)

BINARY = os.environ.get("BROWSER_BINARY_PATH")
if not MERGING:
    if not BINARY or not Path(BINARY).exists():
        sys.exit(f"ERROR: BROWSER_BINARY_PATH not set or missing: {BINARY!r}")
    if not os.environ.get("DISPLAY"):
        sys.exit("ERROR: no DISPLAY. WebGL reads back as two empty strings without one, "
                 "which every detector scores as a broken GPU spoof.")

PERSONA = "windows" if MERGING else (sys.argv[1] if len(sys.argv) > 1 else "windows").lower()
if PERSONA not in ("windows", "macos"):
    sys.exit(f"ERROR: unknown persona {PERSONA!r} - expected windows or macos")
ARCH = {"windows": "amd64", "macos": "arm64"}[PERSONA]
def _default_golden() -> Path:
    here = Path(__file__).resolve()
    if len(here.parents) > 3:
        return here.parents[3] / "packages/cuttle/internal/fingerprint/testdata/golden.json"
    return Path("golden.json")


GOLDEN = Path(os.environ["GOLDEN_JSON"]) if os.environ.get("GOLDEN_JSON") else _default_golden()
if not GOLDEN.exists() and not MERGING:
    sys.exit(f"ERROR: golden not found at {GOLDEN}. Set GOLDEN_JSON to "
             "packages/cuttle/internal/fingerprint/testdata/golden.json - the flag set is derived "
             "from it so the tool cannot measure a browser we do not ship.")
# The Preferences the daemon seeds into every new profile (seedProfileDefaults in
# packages/cuttle/internal/serve/pool.go), snapshotted by a Go test. Launching on a
# bare profile measured ungoogled's defaults instead: canMakePayment true for
# basic-card, no <a ping>, and the bookmark bar in the chrome height.
PREFS = (Path(os.environ["PROFILE_PREFS_JSON"]) if os.environ.get("PROFILE_PREFS_JSON")
         else Path(__file__).resolve().parents[3]
         / "packages/cuttle/internal/serve/testdata/fresh-profile-prefs.json")
if not PREFS.exists() and not MERGING:
    sys.exit(f"ERROR: profile prefs not found at {PREFS}. Set PROFILE_PREFS_JSON to "
             "packages/cuttle/internal/serve/testdata/fresh-profile-prefs.json.")
# pool.go forces --fingerprint-webrtc-ip to the resolved exit IP on every launch
# whose geo resolves, direct or proxied, which turns on patch 0057's forced mode
# (one .local host candidate, STUN off, TURN over TCP/TLS only). The golden stops at ResolveWebRTCArgs and cannot carry it; a
# documentation-range IP stands in for the egress so none lands in a checkpoint.
WEBRTC_IP = "203.0.113.7"
PORT = int(os.environ.get("DETECT_CDP_PORT", "9971"))
DABI_URL = "https://deviceandbrowserinfo.com/are_you_a_bot"
DABI_LOADS = 5  # misses a check that flags 7 loads in 10 once in ~400 runs
DABI_INTERACTIONS_URL = "https://deviceandbrowserinfo.com/are_you_a_bot_interactions"
# A throwaway login the form's own validation accepts (a password of 8+ characters
# with one of > ! ? @ # $ &), typed only from characters key_of knows.
DABI_LOGIN = ("probe@example.com", "Harbor!lamp42")
REBROWSER_URL = "https://bot-detector.rebrowser.net/"


def _preflight_shm() -> None:
    """Warn on a 64MB /dev/shm.

    Chrome crashes under load without a large /dev/shm, and this repo already
    knows it: ops/helm/.../deployment.yaml mounts a Memory emptyDir there,
    docs/OPERATING.md documents --shm-size=2g, and packages/cuttle/internal/backend/local.go
    passes it on every container cuttle starts. A hand-written `docker run`
    inherits Docker's 64MB default instead, and the failure is the worst kind -
    intermittent. CreepJS died roughly half the time across three hosts, which
    cost several wrong diagnoses (slow host, then a suspected binary
    regression) before anyone looked at the container config.

    Fail loudly rather than emit a checkpoint built from flaky numbers.
    """
    try:
        st = os.statvfs("/dev/shm")
    except OSError:
        return  # not Linux, or no /dev/shm - nothing to assert
    mb = st.f_blocks * st.f_frsize // (1024 * 1024)
    if mb < 1024:
        print(f"NOTE: /dev/shm is {mb}MB. DAEMON_BASE_ARGS carries "
              "--disable-dev-shm-usage so Chrome falls back to /tmp rather than\n"
              "      crashing, but that is disk-backed here. --shm-size=2g matches "
              "what packages/cuttle/internal/backend/local.go passes in production.", file=sys.stderr)


if not os.environ.get("DETECT_ALLOW_SMALL_SHM"):
    _preflight_shm()


def daemon_base_args(g: dict) -> list[str]:
    """The flags the daemon launches every Chrome with.

    READ from golden.json, never copied. The bench used to replay only the
    fingerprint args, so it silently dropped all of these - including
    --disable-dev-shm-usage, which is what makes cuttle immune to a small
    /dev/shm. Without it the renderer died partway through CreepJS on a default
    64MB container, intermittently, and that was misdiagnosed as a slow host, a
    binary regression and a flaky harness before anyone compared the argv.
    """
    args = g.get("base_chrome_args")
    if not args:
        sys.exit(f"ERROR: {GOLDEN} has no base_chrome_args. Regenerate it with "
                 "`just parity-golden` - without it this bench would launch a "
                 "browser the daemon never launches.")
    return list(args)


def production_args() -> list[str]:
    """The composed argv the daemon actually launches with, for this persona.

    ForkParityArgs is only one contributor. getDefaultStealthArgs supplies the
    --fingerprint seed (without which the seed-derived noise never engages, so a
    probe silently measures a different browser), and AppleSiliconArgs pins the
    Mac machine on arm64 only - which is why the Windows persona ships no
    hardware-concurrency or device-memory at all. Deduplicated by flag key with
    later contributors winning, mirroring BuildArgs.
    """
    g = json.loads(GOLDEN.read_text())
    parts: list[list[str]] = []
    for e in g["default_stealth_args"]:
        if e.get("arch") == ARCH:
            parts.append(e["output"])
            break
    for e in g["fork_parity_args"]:
        if e.get("arch") == ARCH and not e.get("locale") and not e.get("proxy"):
            parts.append(e["output"])
            break
    machine_key = "apple_silicon_args" if ARCH == "arm64" else "windows_machine_args"
    for e in g.get(machine_key, []):
        # A representative machine from the pool; production picks by seed.
        if e.get("arch") == ARCH and e.get("output"):
            parts.append(e["output"])
            break
    # ScreenArgs too - pool.go appends it on EVERY launch. Leaving it out let the
    # probe run on the binary's seed-default display while asserting the spoofed
    # screen and its media queries, which is exactly the "measured a browser we do
    # not ship" failure this whole function exists to prevent.
    for e in g.get("screen_args", []):
        if e.get("arch") == ARCH and e.get("output"):
            parts.append(e["output"])
            break
    if len(parts) < 2:
        sys.exit(f"ERROR: could not compose {ARCH} argv from {GOLDEN}")
    parts.append([f"--fingerprint-webrtc-ip={WEBRTC_IP}"])
    merged: dict[str, str] = {}
    for group in parts:
        for arg in group:
            merged[arg.split("=", 1)[0]] = arg
    return list(merged.values())


def persona_env(argv: list[str]) -> dict[str, str]:
    """TZ, LANGUAGE and LANG from the persona flags, as the daemon's chromeEnv sets them."""
    last = {k: v for k, _, v in (a.partition("=") for a in argv)
            if k in ("--fingerprint-timezone", "--fingerprint-locale")}
    env = {}
    if tz := last.get("--fingerprint-timezone"):
        env["TZ"] = tz
    if locale := last.get("--fingerprint-locale"):
        env["LANGUAGE"] = locale
        env["LANG"] = locale.replace("-", "_") + ".UTF-8"
    return env


class Session:
    def __init__(self, extra: list[str]) -> None:
        self.extra = extra
        self._launch()

    def _launch(self) -> None:
        self.profile = tempfile.mkdtemp()
        os.mkdir(os.path.join(self.profile, "Default"))
        shutil.copyfile(PREFS, os.path.join(self.profile, "Default", "Preferences"))
        argv = [BINARY, f"--remote-debugging-port={PORT}", f"--user-data-dir={self.profile}",
                "--no-sandbox", *daemon_base_args(json.loads(GOLDEN.read_text())),
                "--remote-allow-origins=*", *production_args(), *self.extra, "about:blank"]
        self.proc = subprocess.Popen(argv, env={**os.environ, **persona_env(argv)},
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
            self.close()
            sys.exit("ERROR: browser never exposed a CDP target")
        page = next(t for t in targets if t["type"] == "page")
        # Deliberately not generous. A detector page blocks the renderer for tens
        # of seconds, and callers retry on timeout - so a short timeout costs a
        # retry, while a long one hides a DEAD renderer behind minutes of waiting
        # that look identical to a busy one.
        self.ws = websocket.create_connection(page["webSocketDebuggerUrl"], timeout=30)
        self._id = 0

    def cmd(self, method: str, params: dict) -> dict:
        self._id += 1
        self.ws.send(json.dumps({"id": self._id, "method": method, "params": params}))
        while True:
            msg = json.loads(self.ws.recv())
            if msg.get("id") == self._id:
                return msg

    def eval(self, expr: str, await_promise: bool = False, context: int | None = None):
        params = {"expression": expr, "returnByValue": True, "awaitPromise": await_promise}
        if context is not None:
            params["contextId"] = context
        r = self.cmd("Runtime.evaluate", params)
        return r.get("result", {}).get("result", {}).get("value")

    def reconnect(self) -> None:
        """Re-attach after a socket timeout. The browser is still alive."""
        try:
            self.ws.close()
        except Exception:
            pass
        for _ in range(60):
            try:
                targets = json.load(urllib.request.urlopen(
                    f"http://127.0.0.1:{PORT}/json/list", timeout=2))
                page = next(t for t in targets if t["type"] == "page")
                self.ws = websocket.create_connection(
                    page["webSocketDebuggerUrl"], timeout=30)
                self._id = 0
                # Prove it before claiming success: create_connection succeeds
                # against a target that is already going away, and reporting a
                # dead socket as recovered is what let one failed section
                # poison every section after it.
                self.eval("1")
                return
            except Exception:
                time.sleep(1)
        raise RuntimeError("could not re-attach to the browser")

    def recover(self) -> None:
        """Re-attach, and relaunch the browser if re-attaching cannot work.

        A section that takes the renderer down used to poison the whole run:
        reconnect() only swaps the websocket, so once the page target had died
        with the renderer there was nothing left to attach to and every later
        section reported "socket is already closed". Recovery has to be able to
        replace the process, not just the connection.
        """
        try:
            self.reconnect()
            return
        except Exception as e:
            print(f"  re-attach failed ({type(e).__name__}); relaunching the browser")
        try:
            self.close()
        except Exception:
            pass
        self._launch()

    def close(self) -> None:
        try:
            ws = getattr(self, "ws", None)
            if ws is not None:
                ws.close()
        finally:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                # A Chrome that ignores SIGTERM otherwise outlives the harness and
                # keeps the CDP port bound for the next run. Same reasoning as
                # validate/smoke.py.
                self.proc.kill()
                self.proc.wait()
            shutil.rmtree(self.profile, ignore_errors=True)


def persona_basics(s: Session) -> None:
    """What production actually reports, as opposed to what the smoke passes in.

    The smoke supplies --fingerprint-hardware-concurrency and, on macOS,
    --fingerprint-device-memory. ForkParityArgs supplies neither on Windows, so
    the gate has never observed the shipped values for those two - the binary's
    own seed-derived pools decide them. Print them.
    """
    print(f"=== persona basics / {PERSONA} (production flags only) ===")
    # Secure context required: on about:blank the device APIs and userAgentData
    # all read as absent, which is indistinguishable from "the build lacks them".
    s.cmd("Page.navigate", {"url": f"http://127.0.0.1:{PORT}/json/version"})
    time.sleep(2)
    d = json.loads(s.eval(
        "JSON.stringify({ua: navigator.userAgent, platform: navigator.platform,"
        " hc: navigator.hardwareConcurrency, mem: navigator.deviceMemory,"
        " touch: navigator.maxTouchPoints, langs: navigator.languages,"
        " share: typeof navigator.share, bluetooth: typeof navigator.bluetooth,"
        " usb: typeof navigator.usb,"
        # barcode + the screen/DPR trio are what patches #53 and #54 changed.
        # realref.py reports the identical set, so the checkpoint compares like
        # with like rather than fields that exist on only one side.
        " barcode: 'BarcodeDetector' in window,"
        " scrH: screen.height, scrAvailH: screen.availHeight, dpr: devicePixelRatio,"
        " mmDevice: matchMedia(`(device-width: ${screen.width}px) and"
        " (device-height: ${screen.height}px)`).matches,"
        " mmRes: matchMedia(`(resolution: ${devicePixelRatio}dppx)`).matches,"
        " heapLimitGB: (performance.memory ? +(performance.memory.jsHeapSizeLimit/1073741824).toFixed(2) : null)})"))
    for k, v in d.items():
        print(f"  {k:12} {json.dumps(v)}")
    METRICS["basics"] = d
    if d.get("mem") and d.get("heapLimitGB") and d["heapLimitGB"] > d["mem"]:
        print(f"  !! deviceMemory {d['mem']}GB < JS heap limit {d['heapLimitGB']}GB"
              " - detectors flag this pair as incoherent")
    record("no HeadlessChrome token", "HeadlessChrome" not in (d.get("ua") or ""))
    record("deviceMemory exposed", d.get("mem") is not None,
           "real Chrome always exposes it" if d.get("mem") is None else f"{d.get('mem')}GB")
    record("device APIs present", d.get("bluetooth") == "object" and d.get("usb") == "object",
           f"bluetooth={d.get('bluetooth')} usb={d.get('usb')}")
    record("navigator.share present", d.get("share") == "function",
           "absent in unbranded Chromium; real desktop Chrome has it")
    # Patch #54. Both sides are read from the binary, so this can only pass if
    # the spoofed screen/DPR and CSS media evaluation resolve from one source.
    record("media queries agree with screen/DPR",
           d.get("mmDevice") is True and d.get("mmRes") is True,
           f"device-width/height={d.get('mmDevice')} resolution={d.get('mmRes')}")
    # Patch #53. Persona-gated on purpose: real Windows Chrome has no such
    # interface, real macOS Chrome does.
    record("BarcodeDetector matches the persona",
           d.get("barcode") is (PERSONA == "macos"),
           f"present={d.get('barcode')} (expected {PERSONA == 'macos'})")


def creepjs(s: Session) -> None:
    print(f"=== CreepJS / {PERSONA} persona ===")
    s.cmd("Page.navigate", {"url": "https://abrahamjuliot.github.io/creepjs/"})
    # POLL, do not blind-sleep, and do not re-attach. This section used to sleep
    # 45s through the measurement and then reconnect, on the theory that touching
    # a blocked renderer would kill the socket. It killed it instead: the Windows
    # persona timed out here on three hosts across two different binaries, so the
    # cause was never the browser. The predecessor harness (creeprun.py) polled a
    # live socket and worked, which is what this restores - a heavy page answers
    # an eval late, not never, and each poll that returns False is itself proof
    # the connection is fine.
    deadline = time.time() + 180
    ready = False
    while time.time() < deadline:
        try:
            if s.eval("typeof window.Fingerprint === 'object' && window.Fingerprint !== null") is True:
                ready = True
                break
        except websocket.WebSocketTimeoutException:
            pass  # renderer busy under the measurement - the next poll retries
        except websocket.WebSocketConnectionClosedException:
            # Not busy: gone. Raising lets run_section relaunch, so the sections
            # after this one still produce numbers.
            raise
        time.sleep(3)
    if not ready:
        print("  FAIL: window.Fingerprint never materialised within 180s")
        return
    fp = json.loads(s.eval(
        "JSON.stringify({h: window.Fingerprint.headless || {},"
        " lies: window.Fingerprint.lies || {}, trash: window.Fingerprint.trash || {}})"))
    h = fp["h"]
    for k in ("headlessRating", "stealthRating", "likeHeadlessRating"):
        if k in h:
            print(f"  {k:20} {h[k]}")
    print(f"  platformEstimate     {json.dumps(h.get('platformEstimate'))}")
    for bucket in ("headless", "stealth", "likeHeadless"):
        d = h.get(bucket)
        if isinstance(d, dict):
            hits = [k for k, v in d.items() if v]
            print(f"  {bucket:20} {len(hits)}/{len(d)}{': ' + ', '.join(hits) if hits else ''}")
    lies = fp["lies"].get("data", {})
    METRICS["creepjs"] = {
        "headlessRating": h.get("headlessRating"),
        "stealthRating": h.get("stealthRating"),
        "likeHeadlessRating": h.get("likeHeadlessRating"),
        "platformEstimate": (h.get("platformEstimate") or [{}])[0],
        "likeHeadless": sorted(k for k, v in (h.get("likeHeadless") or {}).items() if v),
        "lies": sorted(lies),
    }
    print(f"  lies                 {json.dumps(lies)}")
    print(f"  trash                {json.dumps([t.get('name') for t in fp['trash'].get('trashBin', [])])}")
    for bucket in ("headless", "stealth"):
        d = h.get(bucket)
        if isinstance(d, dict):
            hits = [k for k, v in d.items() if v]
            record(f"CreepJS {bucket} bucket clean", not hits,
                   ", ".join(hits) if hits else "")
    ref = REFERENCE.get(PERSONA)
    if ref:
        hits = {k for k, v in (h.get("likeHeadless") or {}).items() if v}
        compare("headlessRating", h.get("headlessRating"), ref["headlessRating"])
        compare("stealthRating", h.get("stealthRating"), ref["stealthRating"])
        compare("likeHeadlessRating", h.get("likeHeadlessRating"), ref["likeHeadlessRating"])
        extra = sorted(hits - ref["likeHeadless"])
        missing = sorted(ref["likeHeadless"] - hits)
        compare("likeHeadless keys ours-only", ", ".join(extra) or "none", "-")
        if missing:
            compare("likeHeadless keys real-only", "-", ", ".join(missing))
        compare("lies", ", ".join(sorted(lies)) or "none", "none")
    est = h.get("platformEstimate")
    if isinstance(est, list) and est and isinstance(est[0], dict):
        top = max(est[0], key=lambda k: est[0][k])
        want = {"windows": "Windows", "macos": "Mac"}[PERSONA]
        record("platformEstimate ranks the persona OS first", top == want,
               f"top={top} scores={json.dumps(est[0])}")
    # Informational: our own canvas pixel noise is what gets named
    # here, so a non-zero count is a known trade-off, not a regression.
    record("CreepJS lies", None, json.dumps(list(lies)) if lies else "none")


# Measured from real Chrome on real hardware, HEADED - because cuttle runs headed
# under Xvfb+openbox. A headless control is the wrong baseline: it scores
# headlessRating 67 where a real browser scores 0, fires noTaskbar that a real
# windowed browser passes, and so flatters us on exactly the signals that matter.
# The posture below is reported as a DELTA against these numbers, not against
# zero, because "6 likeHeadless hits" means nothing until you know a real browser
# fires 4 of them.
REFERENCE = {
    "macos": {
        "source": "real Chrome 156.0.8078.47 / macOS / headed",
        "headlessRating": 0,
        "stealthRating": 0,
        "likeHeadlessRating": 25,
        "platformTop": "Mac",
        "likeHeadless": {"hasKnownBgColor", "noContentIndex",
                         "noContactsManager", "noDownlinkMax"},
        "lies": set(),
    },
    "windows": {
        "source": "real Chrome 156.0.8078.47 / Windows 11 / headed",
        "headlessRating": 0,
        "stealthRating": 0,
        "likeHeadlessRating": 19,
        "platformTop": "Windows",
        "likeHeadless": {"noContactsManager", "noContentIndex", "noDownlinkMax"},
        "lies": set(),
    },
}


VERDICT: list[tuple[str, bool | None, str]] = []


DELTA: list[tuple[str, object, object]] = []
# Machine-readable record of this run, for packages/browser/benches/posture.json.
METRICS: dict = {}


def compare(name: str, ours: object, theirs: object) -> None:
    DELTA.append((name, ours, theirs))


def record(name: str, ok: bool | None, detail: str = "") -> None:
    """ok True/False asserts; None means informational or unavailable."""
    VERDICT.append((name, ok, detail))


def _json_from_body(txt: str) -> dict:
    """Pull the first JSON object out of a rendered page body, or {} if absent."""
    start, end = txt.find("{"), txt.rfind("}")
    if start < 0 or end <= start:
        return {}
    return json.loads(txt[start:end + 1])


def body_json(s: Session, url: str, settle: int = 8):
    """Navigate to a page that renders JSON and parse it out of the body."""
    s.cmd("Page.navigate", {"url": url})
    time.sleep(settle)
    txt = s.eval("document.body ? document.body.innerText : ''") or ""
    d = _json_from_body(txt)
    if not d:
        raise ValueError(f"no JSON in body ({len(txt)} chars)")
    return d


class NoResult(Exception):
    """A detector page never produced its answer; the message says what it showed."""


# The metrics file becomes posture.json in a public repo, and several detector
# pages print the exit IP in the same text a value is read from. N.0.0.0 is
# exempt: it is the reduced Chrome version every UA carries, never a host.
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


def unavailable(key: str, name: str, e: Exception) -> None:
    """Record a page that gave no answer, with what it showed instead as the value."""
    print(f"  UNAVAILABLE: {e}")
    METRICS[key] = {"unavailable": scrub(str(e))}
    record(name, None, scrub(str(e)))


def open_page(s: Session, url: str, isolated: bool = True) -> int | None:
    """Navigate, wait for the new document, and return an isolated world on it.

    That is the world the humanizer's probes and Playwright's utility scripts read
    from. Detector pages hook main-world natives to catch drivers - dabi wraps
    querySelector and keeps its callers' stacks, rebrowser wraps getElementById and
    getElementsByClassName - so a main-world read would score this harness. The wait
    keys on the navigation's own loaderId: a second load of one page looks loaded by
    URL before it has even committed.
    """
    nav = s.cmd("Page.navigate", {"url": url}).get("result", {})
    if nav.get("errorText"):
        raise NoResult(f"{url}: {nav['errorText']}")
    deadline = time.time() + 45
    while True:
        frame = s.cmd("Page.getFrameTree", {}).get("result", {}).get("frameTree", {}).get("frame", {})
        if frame.get("loaderId") == nav.get("loaderId") and s.eval("document.readyState") != "loading":
            break
        if time.time() > deadline:
            raise NoResult(f"{url} did not load within 45s")
        time.sleep(1)
    if not isolated:
        return None
    world = s.cmd("Page.createIsolatedWorld", {"frameId": frame["id"], "worldName": "detect"})
    return world["result"]["executionContextId"]


def poll(s: Session, js: str, timeout: int, context: int | None = None):
    """Evaluate js every 2s until it returns something other than null.

    A page that wants an account or refuses automation never answers; NoResult then
    carries the title it showed instead, which is the value worth recording.
    """
    deadline = time.time() + timeout
    while True:
        try:
            value = s.eval(js, context=context)
        except websocket.WebSocketTimeoutException:
            value = None  # renderer busy under the page's own probes
        if value is not None:
            return value
        if time.time() > deadline:
            raise NoResult(f"no result in {timeout}s; the page showed {s.eval('document.title')!r}")
        time.sleep(2)


def runtime_off_and_on(s: Session, load) -> dict:
    """load(s) with Runtime off, then again with it on, the state every driver leaves."""
    runs = {"runtimeOff": load(s)}
    s.cmd("Runtime.enable", {})
    try:
        runs["runtimeOn"] = load(s)
    finally:
        s.cmd("Runtime.disable", {})
    return runs


def behind_daemon(s: Session) -> bool:
    """daemon-gate.py attaches through `cuttle serve` instead of launching Chrome, and
    the daemon's humanizer already rewrites every Input command a driver sends."""
    return not isinstance(s.proc, subprocess.Popen)


def human_path(x0: float, y0: float, x1: float, y1: float):
    """The cursor samples the humanizer emits for one move, as (x, y, delay_s).

    planMouseMove in packages/cuttle/internal/serve/humanize.go, minus its tremor
    and overshoot: Fitts-timed, eased along a cubic Bezier with randomized control
    points, at fractional coordinates and log-normal gaps, ending on the target.
    """
    dx, dy = x1 - x0, y1 - y0
    dist = math.hypot(dx, dy)
    if dist < 1:
        yield x1, y1, 0.008
        return
    mt = min(max((0.075 + 0.105 * math.log2(dist / 18 + 1)) * random.lognormvariate(0, 0.22), 0.04), 2.0)
    steps = min(max(round(mt * 1000 / 12), 12), 120)
    nx, ny = -dy / dist, dx / dist
    (t1, o1), (t2, o2) = [(random.uniform(lo, lo + 0.2), random.gauss(0, 0.09 * dist)) for lo in (0.2, 0.6)]
    c1x, c1y = x0 + dx * t1 + nx * o1, y0 + dy * t1 + ny * o1
    c2x, c2y = x0 + dx * t2 + nx * o2, y0 + dy * t2 + ny * o2
    skew = random.uniform(0.85, 1.15)
    for i in range(1, steps + 1):
        pe = (i / steps) ** skew
        e = pe * pe * (3 - 2 * pe)
        u = 1 - e
        yield (u ** 3 * x0 + 3 * u * u * e * c1x + 3 * u * e * e * c2x + e ** 3 * x1,
               u ** 3 * y0 + 3 * u * u * e * c1y + 3 * u * e * e * c2y + e ** 3 * y1,
               mt / steps * random.lognormvariate(0, 0.28))


def click(s: Session, start: tuple[float, float], to: tuple[float, float]) -> tuple[float, float]:
    """Move from start to to and left-click there, as production input reaches Chrome.

    Through the daemon this sends Playwright's own move-down-up (crInput.ts) and the
    humanizer supplies the path, dwell and hold. A browser this harness launched has
    no humanizer, so it gets the humanizer's output instead: its path, then the
    driver's press and release at the target.
    """
    x, y = to
    daemon = behind_daemon(s)
    if daemon:
        s.cmd("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y, "button": "none",
                                           "buttons": 0, "modifiers": 0, "force": 0})
    else:
        for px, py, dt in human_path(*start, x, y):
            time.sleep(dt)
            s.cmd("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": px, "y": py})
        time.sleep(0.055 * random.lognormvariate(0, 0.40))
    press = {"x": x, "y": y, "button": "left", "clickCount": 1, "modifiers": 0}
    s.cmd("Input.dispatchMouseEvent", {"type": "mousePressed", **press, "buttons": 1, "force": 0.5})
    if not daemon:
        time.sleep(0.080 * random.lognormvariate(0, 0.35))
    s.cmd("Input.dispatchMouseEvent", {"type": "mouseReleased", **press, "buttons": 0})
    return to


_SHIFTED_DIGITS = ")!@#$%^&*("


def key_of(ch: str) -> tuple[str, int, str, bool]:
    """(code, virtual key, unshifted character, needs Shift) on a US layout."""
    if ch.isalpha():
        return "Key" + ch.upper(), ord(ch.upper()), ch.lower(), ch.isupper()
    if ch.isdigit():
        return "Digit" + ch, ord(ch), ch, False
    if ch in _SHIFTED_DIGITS:
        digit = str(_SHIFTED_DIGITS.index(ch))
        return "Digit" + digit, ord(digit), digit, True
    if ch == ".":
        return "Period", 190, ".", False
    raise ValueError(f"no US-layout key for {ch!r}")


def type_text(s: Session, text: str) -> None:
    """Type into the focused field as production does.

    Through the daemon this is Playwright's fill, one Input.insertText the humanizer
    turns into keystrokes. Otherwise it is those keystrokes (typeKey in
    humanize.go): full key identity, Shift held for a shifted character, log-normal
    gaps and holds - so the page's keypress listeners see a typist, not a paste.
    """
    if behind_daemon(s):
        s.cmd("Input.insertText", {"text": text})
        return
    shift = {"key": "Shift", "code": "ShiftLeft", "windowsVirtualKeyCode": 16,
             "nativeVirtualKeyCode": 16, "location": 1}
    for ch in text:
        code, vk, base, shifted = key_of(ch)
        key = {"key": ch, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk,
               "modifiers": 8 if shifted else 0}
        time.sleep(0.085 * random.lognormvariate(0, 0.35))
        if shifted:
            s.cmd("Input.dispatchKeyEvent", {"type": "rawKeyDown", **shift, "modifiers": 8})
        s.cmd("Input.dispatchKeyEvent", {"type": "keyDown", **key, "text": ch, "unmodifiedText": base})
        time.sleep(0.024 * random.lognormvariate(0, 0.30))
        s.cmd("Input.dispatchKeyEvent", {"type": "keyUp", **key})
        if shifted:
            s.cmd("Input.dispatchKeyEvent", {"type": "keyUp", **shift})


def run_probes(s: Session) -> None:
    print(f"\n=== probes / {PERSONA} persona ===")
    METRICS["probes"] = probes.run(s)
    for name, v in METRICS["probes"].items():
        print(f"  {name:20} {json.dumps(v, sort_keys=True)[:160]}")
    # Worker realm vs main thread: CreepJS hasHeadlessWorkerUA / hasBadWebGL and
    # dabi hasInconsistentWorkerValues - the classic spoof-only-the-main-thread miss.
    w = METRICS["probes"].get("worker", {})
    record("worker realm matches main thread", not w.get("differ") and "error" not in w,
           "differs: " + ", ".join(w.get("differ", [])) if w.get("differ") else w.get("error", ""))


def are_you_a_bot(s: Session) -> None:
    """isAutomatedWithCDP and friends - the CDP-specific detector."""
    print(f"\n=== deviceandbrowserinfo / are_you_a_bot ===")
    try:
        d = body_json(s, DABI_URL, settle=10)
    except Exception as e:
        print(f"  UNAVAILABLE: {e}")
        record("are_you_a_bot", None, "unavailable")
        return
    is_bot = d.get("isBot")
    details = d.get("details", d)
    print(f"  isBot {json.dumps(is_bot)}")
    flagged = [k for k, v in details.items() if v is True] if isinstance(details, dict) else []
    for k in sorted(details) if isinstance(details, dict) else []:
        print(f"    {'FLAG' if details[k] is True else '    '} {k}: {json.dumps(details[k])}")
    METRICS["are_you_a_bot"] = {"isBot": is_bot, "flagged": flagged,
                                "workerValues": s.eval(probes.DABI_WORKER_JS)}
    record("are_you_a_bot isBot", is_bot is not True,
           f"flagged: {', '.join(flagged)}" if flagged else "nothing flagged")

    # Again with Runtime on, as every driver runs, and repeated: its timing check
    # (hasInconsistentTimingResolution, patch 0066) is a noisy fit that one lucky
    # load once passed on a browser it flags 7 loads in 10. Real Chrome: 0 in 10.
    bot, valid = [], 0
    s.cmd("Runtime.enable", {})
    try:
        for _ in range(DABI_LOADS):
            try:
                d = body_json(s, DABI_URL, settle=10)
            except Exception:
                continue
            valid += 1
            if d.get("isBot") is True:
                bot.append(",".join(k for k, v in d.get("details", d).items() if v is True))
    finally:
        s.cmd("Runtime.disable", {})
    print(f"  Runtime on: isBot on {len(bot)}/{valid} loads {bot}")
    METRICS["are_you_a_bot"]["runtimeOn"] = {"loads": valid, "isBot": len(bot), "flagged": bot}
    record(f"are_you_a_bot isBot, Runtime on ({len(bot)}/{valid} loads)",
           not bot if valid else None, "; ".join(bot) if valid else "unavailable")


# The page's own rules (collectAsyncInteractions in its device_info.min.js), applied
# locally because the response carries only the verdict: a leak is any of the first
# six mouse events with screenX === pageX and screenY === pageY, and a click within
# 1px of the field's rounded centre is "exact centre". Returns the click targets.
DABI_WATCH_JS = r"""(() => {
  const form = document.getElementById('loginForm');
  if (!form) return null;
  const box = form.getBoundingClientRect();
  if (box.top < 0 || box.bottom > innerHeight) form.scrollIntoView({block: 'center'});
  const seen = window.__detect = {events: [], offsets: {},
    window: {screenX, screenY, chromeHeight: outerHeight - innerHeight, scrollY}};
  for (const t of ['click', 'mousedown', 'mouseup', 'mousemove'])
    document.addEventListener(t, e => {
      if (seen.events.length < 6) seen.events.push(e.screenX === e.pageX && e.screenY === e.pageY);
    }, true);
  const at = {};
  for (const [name, sel] of [['email', '#email'], ['password', '#password'], ['submit', '[type=submit]']]) {
    const el = form.querySelector(sel);
    const centre = () => { const r = el.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; };
    at[name] = centre();
    el.addEventListener('click', e => {
      const [x, y] = centre();
      seen.offsets[name] = Math.max(Math.abs(e.clientX - Math.round(x)), Math.abs(e.clientY - Math.round(y)));
    }, true);
  }
  return at;
})()"""


def cdp_mouse_leak(s: Session) -> None:
    """hasCDPMouseLeak, from dabi's interactions page.

    The page scores nothing until its login form is submitted, so this fills it in
    and submits it, with input shaped as production sends it (click, type_text):
    integer CDP teleports would measure a path cuttle never ships.
    """
    print("\n=== deviceandbrowserinfo / CDP mouse leak (login form) ===")
    try:
        ctx = open_page(s, DABI_INTERACTIONS_URL)
        at = poll(s, DABI_WATCH_JS, 30, ctx)
        cursor = (0.0, 0.0)  # where the humanizer's cursor starts
        for field, text in zip(("email", "password"), DABI_LOGIN):
            cursor = click(s, cursor, at[field])
            type_text(s, text)
        click(s, cursor, at["submit"])
        d = json.loads(poll(s, "(document.getElementById('jsonResult') || {}).textContent || null", 45, ctx))
        seen = s.eval("window.__detect", context=ctx) or {}
    except NoResult as e:
        unavailable("cdp_mouse_leak", "hasCDPMouseLeak", e)
        return
    det = d.get("details", d)
    leak = det.get("hasCDPMouseLeak")
    flagged = sorted(k for k, v in det.items() if v is True)
    local = {"leak": any(seen.get("events", [])), "clickOffsetPx": seen.get("offsets", {}),
             "window": seen.get("window")}
    path = "daemon humanizer" if behind_daemon(s) else "humanizer-shaped, sent by this harness"
    print(f"  input: {path}")
    print(f"  hasCDPMouseLeak {json.dumps(leak)}   isBot {json.dumps(d.get('isBot'))}   "
          f"flagged [{', '.join(flagged)}]")
    print(f"  page rules applied locally: {json.dumps(local, sort_keys=True)}")
    METRICS["cdp_mouse_leak"] = {"hasCDPMouseLeak": leak, "isBot": d.get("isBot"),
                                 "flagged": flagged, "local": local, "input": path}
    # The rule fires whenever the screen offset equals the scroll offset, so a
    # window with no browser chrome at the screen origin leaks with real input too.
    record("hasCDPMouseLeak", None if leak is None else leak is not True,
           f"window {json.dumps(local['window'], sort_keys=True)}" if leak else "")
    exact = sorted(f for f, px in local["clickOffsetPx"].items() if px <= 1)
    record("click offset from the field centre", None,
           f"exact centre: {', '.join(exact)}" if exact else json.dumps(local["clickOffsetPx"]))


# Waits for #allTestsDone, which the page adds once its refine pass is over and
# names as the signal automation should wait for. Signal cards whose weight reads
# "+N pts" or "info (0 pts)" are the triggered ones, the latter recorded unscored.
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


def botstop(s: Session) -> None:
    """A live production verdict, and since v12 the signals behind it.

    The page now explains every signal in prose, so the words HUMAN and AUTOMATED
    appear in its body whatever the verdict; only the verdict element is read. The
    triggered signals are data: the author re-weights them between versions, which
    is why the version tag is recorded with them.
    """
    print("\n=== botstop.io ===")
    try:
        d = scrub(poll(s, BOTSTOP_JS, 90, open_page(s, "https://botstop.io/")))
    except NoResult as e:
        unavailable("botstop", "botstop verdict", e)
        return
    if d.get("error"):
        unavailable("botstop", "botstop verdict", NoResult(f"the page reported: {d['error']}"))
        return
    print(f"  {d['version']}  verdict {d['verdict']}  score {d['score']}")
    for f in d["triggered"]:
        print(f"    {f['points']:>4} pts  {f['id']}: {f['label']}")
    for g in d["signals"]:
        print(f"    {g['points']:>4} pts  {g['name']}: {g['value']}")
    METRICS["botstop"] = d
    verdict = d.get("verdict")
    record("botstop verdict", verdict == "HUMAN" if verdict in ("HUMAN", "SUSPICIOUS", "AUTOMATED") else None,
           f"{verdict} {d.get('score')}/100 ({d.get('version')})")
    record("botstop triggered signals", None,
           ", ".join(f"{f['id']} {f['points']}" for f in d["triggered"]) or "none")


REBROWSER_JS = "(document.getElementById('detections-json') || {}).value || null"


def rebrowser_load(s: Session) -> dict:
    ctx = open_page(s, REBROWSER_URL)
    poll(s, REBROWSER_JS, 30, ctx)
    # The probes the page leaves for a driver to trip (its README): reach a
    # main-world object, call a wrapped native from the main world so sourceUrlLeak
    # reads our stack, and query from the isolated world, which must go unseen.
    s.eval("window.dummyFn && window.dummyFn()")
    s.eval("document.getElementById('detections-json') && null")
    s.eval("document.getElementsByClassName('div').length", context=ctx)
    time.sleep(12)  # storagePartitioning gives its cross-site frames up to 10s
    return {d["type"]: d["rating"] for d in json.loads(poll(s, REBROWSER_JS, 10, ctx))}


def rebrowser(s: Session) -> None:
    """Driver-layer leaks, not persona plausibility: rating 1 is red, 0.5 yellow."""
    print("\n=== rebrowser-bot-detector ===")
    try:
        runs = runtime_off_and_on(s, rebrowser_load)
    except NoResult as e:
        unavailable("rebrowser", "rebrowser", e)
        return
    METRICS["rebrowser"] = runs
    for state, det in runs.items():
        red = sorted(t for t, r in det.items() if r == 1)
        yellow = sorted(t for t, r in det.items() if r == 0.5)
        print(f"  {state}: {len(det)} detections, red [{', '.join(red)}], yellow [{', '.join(yellow)}]")
        record(f"rebrowser: no red detection ({state})", not red, ", ".join(red))
        if yellow:
            record(f"rebrowser yellow ({state})", None, ", ".join(yellow))


FPSCAN_JS = r"""(() => { const f = window.FINGERPRINT_SCAN;
  return f && f.status === 'COLLECT_SUCCESSFUL'
    ? {botScore: f.botScore, reasons: f.reasons || [], botSignals: (f.signals || {}).botSignals || {}} : null; })()"""


def fingerprint_scan_load(s: Session) -> dict:
    open_page(s, "https://fingerprint-scan.com/", isolated=False)
    return poll(s, FPSCAN_JS, 60)  # a page global, so read in the main world


def fingerprint_scan(s: Session) -> None:
    """fingerprint-scan.com's public result object (window.FINGERPRINT_SCAN).

    Its botSignals are automation artifacts (webdriver, CDP stack checks, launch
    flags) and are asserted; botScore also weighs the exit network, so it is data.
    """
    print("\n=== fingerprint-scan.com ===")
    try:
        runs = scrub(runtime_off_and_on(s, fingerprint_scan_load))
    except NoResult as e:
        unavailable("fingerprint_scan", "fingerprint-scan", e)
        return
    METRICS["fingerprint_scan"] = runs
    for state, d in runs.items():
        hits = sorted(k for k, v in d["botSignals"].items()
                      if v is True or (isinstance(v, dict) and v.get("detected") is True))
        reasons = ", ".join(f"{r.get('category')} {r.get('level')} {r.get('score')}" for r in d["reasons"])
        print(f"  {state}: botScore {d['botScore']} [{reasons}]  artifacts [{', '.join(hits)}]")
        record(f"fingerprint-scan: no automation artifact ({state})", not hits, ", ".join(hits))
        record(f"fingerprint-scan botScore ({state})", None, f"{d['botScore']} [{reasons}]")


PIXELSCAN_JS = r"""(() => {
  const t = e => e ? e.textContent.replace(/\s+/g, ' ').trim() : null;
  const status = document.querySelector('.status-text');
  if (!status || /scanning/i.test(status.textContent) || !/consistent/i.test(status.textContent)) return null;
  return {status: t(status), checks: [...document.querySelectorAll('pxlscn-checker-card .checker-card')].map(c => ({
    check: t(c.querySelector('.checker-card__label')),
    failed: c.classList.contains('checker-card--failed'),
    value: c.closest('pxlscn-location-masking') ? null : t(c.querySelector('.checker-card__value-wrapper'))}))};
})()"""

# window.__BROWSER_SCAN__ is the page's own state. Its hardware pass never marked
# itself complete in a probe of the live page, so only browser and software gate.
BROWSERSCAN_JS = r"""(() => {
  const st = (window.__BROWSER_SCAN__ || {}).state || {};
  const done = st.$scomplete || {};
  const m = /authenticity:\s*(\d+)%/i.exec((document.getElementById('anchor_progress') || {}).textContent || '');
  if (!m || !done.browser || !done.software) return null;
  const failed = [];
  for (const k of ['browserSummary', 'hardwareSummary', 'softwareSummary', 'experimental',
                   'locationSummary', 'ipSummary'])
    for (const [n, v] of Object.entries(st['$s' + k] || {}))
      if (v === false) failed.push(k.replace('Summary', '') + '.' + n);
  const hw = st.$shardware || {};
  return {authenticity: +m[1], failed, incomplete: Object.keys(done).filter(k => !done[k]),
          antidetectNamed: [hw.competitor, hw.webglCompetitor, hw.canvasCompetitor].filter(Boolean)};
})()"""

BROWSERSCAN_BOT_JS = r"""(() => {
  const label = [...document.querySelectorAll('strong')].find(e => e.textContent.trim() === 'Test Results:');
  return label && label.parentElement.textContent.replace('Test Results:', '').trim() || null; })()"""

IPHEY_JS = r"""(() => {
  const t = e => e ? e.textContent.replace(/\s+/g, ' ').trim() : null;
  const hero = document.getElementById('hero-status');
  const level = hero && /hero-status--(\w+)/.exec(hero.className);
  if (!level || /load|pend|check|scan/.test(level[1]) || !t(hero)) return null;
  const items = [...document.querySelectorAll('article[data-section] .detail-item')];
  const mx = items.find(i => t(i.querySelector('.detail-label')) === 'MX Score');
  return {verdict: t(hero), level: level[1], mxScore: mx ? +t(mx.querySelector('.detail-value')) : null,
    flagged: items
      .filter(i => { const d = i.querySelector('.detail-dot'); return d && !d.classList.contains('detail-dot--good'); })
      .map(i => { const section = i.closest('article').dataset.section;
        return {section, label: t(i.querySelector('.detail-label')),
                level: (/detail-dot--(\w+)/.exec(i.querySelector('.detail-dot').className) || [])[1],
                value: /network|location/.test(section) ? null : t(i.querySelector('.detail-value'))}; })};
})()"""

FINGERPRINT_PRO_JS = r"""(() => {
  const v = n => { const e = document.querySelector(`[data-test-property-name="${n}"]`);
    return e ? e.textContent.replace(/[^\x20-\x7e]/g, '').replace(/\s+/g, ' ').trim() : null; };
  if (!v('suspect_score')) return null;
  return Object.fromEntries(['bot', 'tampering', 'developer_tools', 'virtual_machine', 'incognito', 'privacy_settings',
    'vpn', 'proxy', 'high_activity_device', 'rare_device', 'suspect_score'].map(n => [n, v(n)]));
})()"""

# Kept for continuity only (README step 7): pixelscan and BrowserScan carry paid
# placements for the antidetect browsers they grade, IPHey scores against its own
# vendor's database, and Fingerprint's playground deliberately runs a reduced,
# older model. Their verdict, masking and tampering fields are data, never asserted.
WEAK_DETECTORS = (
    ("pixelscan", "https://pixelscan.net/fingerprint-check", PIXELSCAN_JS, True),
    ("browserscan", "https://www.browserscan.net/", BROWSERSCAN_JS, False),
    ("browserscan_bot", "https://www.browserscan.net/bot-detection", BROWSERSCAN_BOT_JS, True),
    ("iphey", "https://iphey.com/", IPHEY_JS, True),
    ("fingerprint_pro", "https://demo.fingerprint.com/playground", FINGERPRINT_PRO_JS, True),
)


def weak_detector(key: str, url: str, js: str, isolated: bool):
    def section(s: Session) -> None:
        print(f"\n=== {key} ===")
        try:
            d = scrub(poll(s, js, 60, open_page(s, url, isolated)))
        except NoResult as e:
            unavailable(key, key, e)
            return
        print(f"  {json.dumps(d, sort_keys=True)}")
        METRICS[key] = d
        record(key, None, json.dumps(d, sort_keys=True)[:160])
    return section


def tcp_os(s: Session) -> None:
    """The OS guess from our TCP SYN. Structurally the container's Linux."""
    print(f"\n=== tcpip.incolumitas.com / classify ===")
    try:
        d = body_json(s, "https://tcpip.incolumitas.com/classify?detail=1", settle=8)
    except Exception as e:
        print(f"  UNAVAILABLE: {e}")
        record("tcp/ip OS", None, "unavailable")
        return
    details = d.get("details", {}) if isinstance(d, dict) else {}
    scores = d.get("avg_score_os_class", {}) if isinstance(d, dict) else {}
    top = details.get("os_highest_class", "?")
    print(f"  egress IP withheld  ->  {top}  {json.dumps(scores)}")
    print("  NOTE: this measures the HOST this run executed on, not the binary.")
    print("  A run from a laptop reports that laptop's stack and will look fine")
    print("  for a macOS persona; production runs in the Linux container, where")
    print("  the same probe reports Chromium OS against a Windows claim.")
    # Informational by construction: no Chromium patch reaches the TCP stack, so
    # this can never be made to agree with the persona from inside the browser.
    # It belongs to the deployment gate and must be re-measured per environment.
    record("tcp/ip OS (host, not binary)", None,
           f"this host reads as {top}; re-measure per deployment")


def cdp_driver_shaped_getter_reads(s: Session) -> None:
    """Console-preview getter reads with Runtime enabled, as every driver has it.

    Every other section evaluates with Runtime off, which is the one state no
    driver runs in (issue #50, patch 0056). Enables it on the page and, through
    auto-attach, in a worker, then turns both back off so the external sections
    below measure the same browser as before.
    """
    print(f"\n=== driver-shaped CDP: console getter reads / {PERSONA} persona ===")
    s.cmd("Page.navigate", {"url": f"http://127.0.0.1:{PORT}/json/version"})
    time.sleep(1)

    def call(method: str, params: dict | None = None, session: str | None = None) -> dict:
        # Draws from s._id, so a late child-session reply cannot match a later s.cmd.
        s._id += 1
        msg_id = s._id
        msg: dict = {"id": msg_id, "method": method, "params": params or {}}
        if session:
            msg["sessionId"] = session
        s.ws.send(json.dumps(msg))
        if session:
            return {}
        while True:
            msg = json.loads(s.ws.recv())
            if msg.get("method") == "Target.attachedToTarget":
                child = msg["params"]["sessionId"]
                call("Runtime.enable", session=child)
                call("Runtime.runIfWaitingForDebugger", session=child)
            elif msg.get("id") == msg_id and "sessionId" not in msg:
                return msg

    def probe() -> dict:
        r = call("Runtime.evaluate", {"expression": f"({probes.CDP_GETTER_PROBE})()",
                                      "returnByValue": True, "awaitPromise": True})
        return r.get("result", {}).get("result", {}).get("value") or {"error": r}

    before = probe()
    try:
        call("Target.setAutoAttach", {"autoAttach": True, "waitForDebuggerOnStart": True,
                                      "flatten": True})
        call("Runtime.enable")
        after = probe()
    finally:
        call("Runtime.disable")
        call("Target.setAutoAttach", {"autoAttach": False, "waitForDebuggerOnStart": False})
    print(f"  Runtime off {json.dumps(before, sort_keys=True)}")
    print(f"  Runtime on  {json.dumps(after, sort_keys=True)}")
    # Its own key: probes.cdp is the same probe as realref.py measures on real Chrome.
    METRICS.setdefault("probes", {})["cdp_driver_shaped"] = {"runtimeOff": before, "runtimeOn": after}
    moved = [realm for realm in ("page", "worker") if after.get(realm) != before.get(realm)]
    record("console getter reads unchanged by Runtime.enable",
           not moved and (before.get("page") or {}).get("errorName") == 1,
           f"moved in: {', '.join(moved)}" if moved else "")


def run_section(s: Session, name: str, fn) -> None:
    """No single section may end the run - that is the whole point of the tool."""
    try:
        fn(s)
    except Exception as e:
        print(f"\n  SECTION FAILED ({name}): {type(e).__name__}: {e}")
        record(name, None, f"section failed: {type(e).__name__}")
        try:
            s.recover()
        except Exception as re:
            print(f"  could not recover the browser: {re}")


def summary() -> int:
    print("\n" + "=" * 64)
    print(f"POSTURE / {PERSONA} persona")
    print("=" * 64)
    ref = REFERENCE.get(PERSONA)
    if not ref:
        print("  NO REFERENCE for this persona - real hardware has not been")
        print("  measured, so the numbers below carry no verdict.\n")
    else:
        print(f"  baseline: {ref['source']}\n")
        for name, ours, theirs in DELTA:
            if ours == theirs:
                print(f"  [same] {name}: {ours}")
            else:
                print(f"  [DIFF] {name}: ours={ours} real={theirs}")
        print()
    failed = 0
    for name, ok, detail in VERDICT:
        mark = "PASS" if ok is True else ("FAIL" if ok is False else "info")
        failed += ok is False
        print(f"  [{mark}] {name}{'  - ' + detail if detail else ''}")
    print("\n  Not covered by any of the above, and not fixable from inside the")
    print("  browser: the TCP/IP fingerprint is the container's Linux under both")
    print("  personas, and nothing here exercises a real armed challenge. For that")
    print("  put a Turnstile widget or Bot Fight Mode on a zone you own.")
    print(f"\n  {failed} assertion(s) failed; scores above are informational.")
    return failed


def merge(out: str, inputs: list[str]) -> int:
    """Combine per-run metric files into the committed checkpoint.

    Four runs make a checkpoint: real Chrome and our binary, on each platform.
    Keyed by platform then by which browser produced it, so a diff against the
    previous checkpoint reads as "what moved, and did it move toward or away from
    the real browser".
    """
    posture: dict = {"chromium_version": "", "real_chrome_version": "", "platforms": {}}
    versions = Path(__file__).resolve().parents[1] / "versions.env"
    if versions.exists():
        for line in versions.read_text().splitlines():
            if line.startswith("CHROMIUM_VERSION="):
                posture["chromium_version"] = line.split("=", 1)[1].split("#")[0].strip()
    for path in inputs:
        data = json.loads(Path(path).read_text())
        persona = data.pop("persona", "?")
        # realref.py reports persona "real"; the platform comes from the filename
        # so one reference script can serve both machines.
        stem = Path(path).stem.lower()
        platform = "macos" if "mac" in stem else "windows"
        who = "real" if persona == "real" else "ours"
        if who == "real":
            brands = (data.get("probes", {}).get("uach_headers", {}).get("highEntropy", {})
                      .get("fullVersionList") or [])
            posture["real_chrome_version"] = next(
                (b["version"] for b in brands if b.get("brand") == "Google Chrome"), "")
        posture["platforms"].setdefault(platform, {})[who] = data
    Path(out).write_text(json.dumps(posture, indent=2, sort_keys=True) + "\n")
    print(f"[detect] checkpoint -> {out}")
    for platform, sides in sorted(posture["platforms"].items()):
        real = (sides.get("real") or {}).get("creepjs", {})
        ours = (sides.get("ours") or {}).get("creepjs", {})
        if not real or not ours:
            print(f"  {platform}: incomplete ({', '.join(sorted(sides))})")
            continue
        for key in ("headlessRating", "stealthRating", "likeHeadlessRating"):
            mark = "same" if real.get(key) == ours.get(key) else "DIFF"
            print(f"  {platform} {key}: ours={ours.get(key)} real={real.get(key)} [{mark}]")
    return 0


def harness_ref() -> str:
    """The git ref this harness came from: the SYNCED_REF stamp beside benches/
    (written by out-of-repo tooling that copies the harness to a gate host), else
    a checkout's git HEAD. Empty when neither exists."""
    ref = Path(__file__).resolve().parents[1] / "SYNCED_REF"
    if ref.exists():
        return ref.read_text().strip()
    try:
        return subprocess.run(["git", "-C", str(Path(__file__).parent), "rev-parse", "HEAD"],
                              capture_output=True, text=True).stdout.strip()
    except OSError:
        return ""


def main() -> int:
    if "--merge" in sys.argv:
        i = sys.argv.index("--merge")
        return merge(sys.argv[i + 1], sys.argv[i + 2:])
    emit = None
    if "--json" in sys.argv:
        emit = sys.argv[sys.argv.index("--json") + 1]
    print(f"binary : {BINARY}")
    print(f"flags  : {len(production_args())} from {GOLDEN.name} ({ARCH})")
    s = Session([])
    try:
        for name, fn in (("persona basics", persona_basics),
                         ("probes", run_probes),
                         ("driver-shaped CDP", cdp_driver_shaped_getter_reads),
                         ("CreepJS", creepjs),
                         ("are_you_a_bot", are_you_a_bot),
                         ("CDP mouse leak", cdp_mouse_leak),
                         ("botstop", botstop),
                         ("rebrowser", rebrowser),
                         ("fingerprint-scan", fingerprint_scan),
                         *((key, weak_detector(key, url, js, isolated))
                           for key, url, js, isolated in WEAK_DETECTORS),
                         ("tcp/ip classify", tcp_os)):
            run_section(s, name, fn)
    finally:
        s.close()
    rc = summary()
    if emit:
        METRICS["persona"] = PERSONA
        METRICS["binary"] = Path(BINARY).name
        METRICS["binary_version"] = subprocess.run(
            [BINARY, "--version"], capture_output=True, text=True).stdout.strip()
        METRICS["harness_ref"] = harness_ref()
        Path(emit).write_text(json.dumps(METRICS, indent=2, sort_keys=True) + "\n")
        print(f"\n[detect] metrics -> {emit}")
    return rc


if __name__ == "__main__":
    sys.exit(main())
