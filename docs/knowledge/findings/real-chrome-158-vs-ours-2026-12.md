---
type: Finding
title: Real Chrome 158 vs our build, December 2026 - which differences the build causes and which CDP causes
description: Side-by-side probes of real Chrome 158.0.8127.108 on Windows 11 and macOS against our 156 build under both personas found build-caused tells (Math.tanh host libm bits, gzip OS byte, Blob native endings, instant WebGL renderer reads, built-in AI answers, client hints on the wire, macOS canvas first read, an unconnectable in-page WebRTC pair) and CDP-caused ones real Chrome shows too (empty window.onerror source under Runtime.enable, pointer pressure 0 without force, the CDP timezone and locale overrides).
tags: [stealth, fingerprint, measurement, chrome-158, cdp, persona]
status: stable
stale_after: "2027-03-01T00:00:00+00:00"
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T16:40:00+00:00" }
sources:
  - id: probes
    resource: "/packages/browser/benches/probes.py (commit feat(benches): add 158 measurement probes to the posture harness) and /packages/browser/benches/realref.py"
    title: The probes that produced every number below
  - id: capture
    resource: "Measurement session on 2026-12-07 (session record): realref.py on real Chrome 158.0.8127.108 on an unlocked Windows 11 console and on a Mac, fresh profiles; the same probes on the cuttle release image with the 156 binary, Windows persona on linux/amd64 and macOS persona on linux/arm64"
    title: 2026-12-07 four-way capture
---

# Real Chrome 158 vs our build, December 2026

Four captures with the same probes: real Chrome 158.0.8127.108 on Windows 11
and on macOS, and our 156 build under the Windows and macOS personas.[^probes][^capture]
A difference is only a tell if real Chrome does not show it too, so each
result below is sorted by cause.

## Caused by the build

- **`Math.tanh` takes its last bits from the host libm.** Of 104 probed
  inputs, 10 differ from real Windows and 12 from real Mac; every other `Math`
  function is bit-identical on all four. V8 calls `std::tanh` for tanh alone.[^capture]
- **OS constants compiled in.** `CompressionStream('gzip')` writes OS byte 3
  (real Windows 10, real Mac 19); `new Blob(['a\nb'], {endings: 'native'})` is 3
  bytes on the Windows persona (real 4); `new URL('C:/x').protocol` is `c:` on
  the Windows persona (real `file:`).[^capture]
- **Spoofed WebGL strings answer from memory.** `getParameter(UNMASKED_RENDERER_WEBGL)`
  ran at 1178-1947 calls/ms against 11-22 on real Chrome; numeric caps that
  make the GPU round trip matched real rates.[^capture]
- **Built-in AI.** Real Windows answers `downloadable` for Summarizer and
  LanguageModel after about 2 s and real Mac never settles on a fresh profile;
  ours answered `unavailable` at once. LanguageDetector is `available` on real
  Chrome, `downloadable` on ours.[^capture]
- **Client hints on the wire disagree with JS.** Device-Memory 32 against JS
  16, RTT and Downlink from the real network estimator against the seeded
  `navigator.connection`, and on the macOS persona the navigation's DPR 1
  against JS 2. Real Chrome agrees on every hint.[^capture]
- **Canvas first read on macOS.** On real Mac 158 the first `getImageData` of
  a 2D canvas differs from every later read, for text and plain shapes; our
  macOS persona read stable. Real Windows flips for text only, and our Windows
  persona matches it.[^capture]
- **WebRTC.** A page's STUN server saw 0 binding requests from ours (real 4)
  and two peer connections in one page never connected (real 10-22 ms).[^capture]
- **WebGL2 `WEBGL_shader_pixel_local_storage`** is exposed by real 158 on both
  OSes; that one is version-derived (156 hid it behind a flag).[^capture]

## Caused by CDP, identical on real Chrome

- With a `Runtime.enable` client attached, an uncaught error from `eval`,
  `new Function` or a string timer reaches `window.onerror` with an empty
  source; without one the source is the page URL. Real Chrome does exactly
  the same, so only our own patch could remove it.[^capture]
- `Input.dispatchMouseEvent` without `force` gives `PointerEvent.pressure` 0
  on press and drag; `force: 0.5` gives what a real mouse reports.[^capture]
- The CDP timezone override leaves `document.lastModified` in the process's
  libc zone (a 300-minute gap in the test); setting `TZ` in the browser's
  environment closes it. The CDP locale override moves `Intl` but not form
  validation messages; `LANG`/`LANGUAGE` in the environment move both, while
  `--lang` alone moves neither on Linux.[^capture]

## Same on all four

`failIfMajorPerformanceCaveat` contexts, `navigator.globalPrivacyControl`
(absent on fresh profiles), sample rate and base latency per persona, and
every web-name difference once the 156-to-158 version changes are excused.[^capture]

[^probes]: The probes that produced every number below
[^capture]: 2026-12-07 four-way capture
