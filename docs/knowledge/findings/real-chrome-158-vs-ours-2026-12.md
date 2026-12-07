---
type: Finding
title: Real Chrome 158 vs our build, December 2026 - which differences the build causes and which CDP causes
description: Side-by-side probes of real Chrome 158.0.8127.108 on Windows 11 and macOS against our build under both personas - the 158 build removes the 156 build's Math.tanh host libm bits, gzip OS byte, Blob native endings, instant WebGL renderer reads, unavailable built-in AI, client hints that disagree with JS, macOS text-canvas first-read mismatch, unconnectable in-page WebRTC pair and missing WEBGL_shader_pixel_local_storage; the Windows persona's C:/x URL parse, a LanguageDetector.create() that never settles, the macOS stroked-shape first read, STUN silence, slower macOS GPU round trips and botstop's Widevine and shader-timing signals remain; the CDP-caused differences (empty window.onerror source under Runtime.enable, pointer pressure 0 without force, the CDP timezone and locale overrides) real Chrome shows too.
tags: [stealth, fingerprint, measurement, chrome-158, cdp, persona]
status: stable
stale_after: "2027-03-01T00:00:00+00:00"
generated: { by: claude-code/opus-5-5, at: "2026-12-07T21:30:00Z" }
sources:
  - id: probes
    resource: "/packages/browser/benches/probes.py (PROBES and the CDP-driven ACTIONS, run by probes.run) and /packages/browser/benches/realref.py"
    title: The probes that produced every number below
  - id: capture
    resource: "Measurement session on 2026-12-07 (session record): realref.py on real Chrome 158.0.8127.108 on an unlocked Windows 11 console and on a Mac, fresh profiles; the same probes on the cuttle release image with the 156 binary, Windows persona on linux/amd64 and macOS persona on linux/arm64"
    title: 2026-12-07 four-way capture
  - id: seeded
    resource: "Measurement on 2026-12-07 (session record): real Chrome 158.0.8127.108 on Windows 11 and on macOS, each launched once on a fresh profile and once on a fresh profile given a copy of the everyday profile's variations seed files (Local State, VariationsSeedV2, VariationsSafeSeedV2); and benches/realref.py on both with and without --no-seed"
    title: Seeded vs fresh real Chrome 158
  - id: posture
    resource: /packages/browser/benches/posture.json
    title: Posture checkpoint - real Chrome 158.0.8127.108 against the 158.0.8127.107 build, both personas
  - id: release
    resource: https://github.com/glim-sh/cuttle/releases/tag/browser-v158.0.8127.107-1
    title: browser-v158.0.8127.107-1 release - gates, changes since 156 and known limits
  - id: p16
    resource: /packages/browser/patches/0016-webgl-vendor-renderer-from-cli.patch
    title: Patch 0016 - spoofed WebGL answers still make the stock GPU query; pixel local storage on WebGL2
  - id: p55
    resource: /packages/browser/patches/0055-canvas-noise-seed-stable.patch
    title: Patch 0055 - the macOS persona reproduces Graphite's first-read conversion
  - id: p57
    resource: /packages/browser/patches/0057-webrtc-forced-loopback-ice.patch
    title: Patch 0057 - forced-mode loopback ICE, STUN and TURN over UDP off
  - id: p69
    resource: /packages/browser/patches/0069-variations-seed-parity.patch
    title: Patch 0069 - the variations seed's Topics, Attribution Reporting and Fenced Frames defaults
  - id: p70
    resource: /packages/browser/patches/0070-persona-os-build-tells.patch
    title: Patch 0070 - the persona's gzip OS byte and Blob native line endings
  - id: p71
    resource: /packages/browser/patches/0071-persona-math-tanh.patch
    title: Patch 0071 - the persona OS's Math.tanh bits on the measured inputs
  - id: p72
    resource: /packages/browser/patches/0072-persona-builtin-ai-availability.patch
    title: Patch 0072 - built-in AI availability() answers like real desktop Chrome
  - id: p73
    resource: /packages/browser/patches/0073-persona-client-hints.patch
    title: Patch 0073 - client hints carry the values JS reports
---

# Real Chrome 158 vs our build, December 2026

The same probes ran on real Chrome 158.0.8127.108 on Windows 11 and on macOS,
and on our build under the Windows and macOS personas: the 156 build in the
first capture, the 158 build (158.0.8127.107) in the posture checkpoint.[^probes][^capture][^posture]
A difference is only a tell if real Chrome does not show it too, so each
result below is sorted by cause.

## Caused by the build, fixed in 158

- **`Math.tanh` takes its last bits from the host libm.** V8 calls
  `std::tanh` for tanh alone; every other `Math` function is bit-identical in
  every capture. Of 104 probed inputs the 156 build differed on 10 from real
  Windows and on 12 from real Mac. Patch 0071 answers with the persona OS's
  bits on the measured inputs, and the 158 build differs on 0 of 104 on both;
  an input outside that table still gets glibc's bits.[^capture][^posture][^p71]
- **OS constants compiled in.** `CompressionStream('gzip')` wrote OS byte 3
  on both personas of the 156 build (real Windows 10, real Mac 19), and
  `new Blob(['a\nb'], {endings: 'native'})` was 3 bytes on the Windows persona
  (real 4). Patch 0070 takes both from the persona: the 158 build writes 10
  and 19, and its Windows persona's Blob is 4 bytes.[^capture][^posture][^p70]
- **Spoofed WebGL strings answered from memory.** On the 156 build
  `getParameter(UNMASKED_RENDERER_WEBGL)` ran at 1178-1947 calls/ms against
  11-22 on real Chrome. Patch 0016 makes the stock GPU query behind every
  spoofed answer, so on the 158 build's Windows persona the renderer reads at
  9.8-10.2 calls/ms (real 10.8-11.8), in step with the numeric caps that make
  the same round trip.[^capture][^posture][^p16]
- **Built-in AI.** The 156 build answered `unavailable` at once for
  Summarizer and LanguageModel, and LanguageDetector `downloadable`. Real
  Chrome 158 under its variations seed answers `downloadable` once its model
  check has run: on macOS the first query in the process takes 458-1021 ms,
  on Windows the check is done about 5.5 s after launch (a query 3 s after
  launch waited 2490 ms, one 20 s after launch took 1 ms), and later queries
  answer at once. A fresh profile without the seed is no stable target: it
  answered after about 2 s or never, run to run. Under patch 0072 the 158
  build answers the same way, `downloadable` after 933 ms on the macOS
  persona's first query and 1 ms on the Windows persona's, with
  LanguageDetector `available` on both, as an everyday profile that holds
  the detection model reads. Only `availability()` changed: before a user
  activation `create()` rejects with NotAllowedError as real Chrome does;
  after one it rejects with InvalidStateError at once where real Chrome would
  start the model download.[^seeded][^posture][^p72]
- **Client hints on the wire disagreed with JS.** The 156 build sent
  Device-Memory 32 against JS 16, RTT and Downlink from the real network
  estimator against the seeded `navigator.connection`, and on the macOS
  persona a navigation DPR of 1 against JS 2. Under patch 0073 every
  Device-Memory, RTT, Downlink, ECT and DPR hint the 158 build sends on a
  navigation, a fetch and an image equals what its JS reports, on both
  personas. Real Chrome's subresource hints equal its JS as well; a navigation
  rounds RTT and Downlink with the browser's own salt, so real Windows sent a
  navigation RTT 50 and Downlink 1.6 against JS 100 and 1.45.[^capture][^posture][^p73]
- **Canvas first read of text on macOS.** On real Mac 158 the first
  `getImageData` of a 2D canvas differs from every later read; the 156 build's
  macOS persona read stable. Patch 0055 reproduces Graphite's first-read
  conversion on the macOS persona, and the 158 build's text canvas flips as
  real Mac's does. Real Windows flips for text only, and the Windows persona
  matches it in both builds.[^capture][^posture][^p55]
- **In-page WebRTC.** Two peer connections in one page never connected on
  the 156 build (real 10-22 ms). Under forced WebRTC, patch 0057 gives each a
  loopback `.local` host candidate, and on the 158 build they connect in
  7-8 ms.[^capture][^posture][^p57]
- **WebGL2 `WEBGL_shader_pixel_local_storage`** is exposed by real 158 on
  both OSes; 156 hid it behind a flag. The 158 build exposes it on WebGL2
  under both personas.[^capture][^posture][^p16]

## Still different in 158

- **`new URL('C:/x').protocol`** is `c:` on the Windows persona (real
  `file:`): the drive-letter rule is compiled in, and no patch changes it.[^capture][^posture][^release]
- **Stroked shapes on the macOS first read.** Real Mac's first read of a
  text-free canvas with a stroked circle also differs from later reads; the
  macOS persona's reads stable. Real Graphite strokes the circle with
  analytic AA whose faint edge lands on the rounding ties, while the
  container strokes it with 4x MSAA, which does not; see
  [Container 2D canvas rasterizes like a Mac, not like Windows](/findings/container-canvas-raster-path.md).[^posture][^p55]
- **`LanguageDetector.create()`** never settles on ours: the persona
  reports the detection model as present, but ungoogled ships none. Real
  Chrome creates a detector within about 1 s when the model is present or
  downloads quickly, and rejects with NotAllowedError without a user
  activation when it is not.[^seeded][^p72]
- **STUN.** A page's STUN server sees 0 binding requests from ours (real 4)
  and the page gathers no server-reflexive candidate (real gathers one):
  forced WebRTC turns STUN off and lets UDP reach only the frame's own
  loopback sockets; see
  [Forced WebRTC gathers a loopback host candidate](/findings/webrtc-forced-ip-stays-inside-the-proxy.md).[^posture][^p57]
- **GPU round trips on the macOS persona.** Every `getParameter` that makes
  the round trip, the renderer string included, runs at 3.4-8 calls/ms
  against 17.4-23.2 on real Mac. The renderer is no slower than the numeric
  caps, so the gap is the round trip's speed, not an answer from memory.[^posture]
- **botstop v13.0** scores ours SUSPICIOUS where real Chrome 158 scores 0:
  18 on the Windows persona (`noWidevine`), 43 on the macOS persona
  (`noWidevine` 18, `softwareGpuTiming` 25). The build ships no Widevine CDM,
  and the shader-timing side channel times the arm64 container's software
  GPU.[^posture][^release]

## Caused by CDP, identical on real Chrome

- With a `Runtime.enable` client attached, an uncaught error from `eval`,
  `new Function` or a string timer reaches `window.onerror` with an empty
  source; without one the source is the page URL. Real Chrome does exactly
  the same, so only our own patch could remove it.[^capture][^posture]
- `Input.dispatchMouseEvent` without `force` gives `PointerEvent.pressure` 0
  on press and drag; `force: 0.5` gives what a real mouse reports.[^capture][^posture]
- The CDP timezone override leaves `document.lastModified` in the process's
  libc zone (a 300-minute gap in the test); setting `TZ` in the browser's
  environment closes it. The CDP locale override moves `Intl` but not form
  validation messages; `LANG`/`LANGUAGE` in the environment move both, while
  `--lang` alone moves neither on Linux.[^capture][^posture]

## Same as real Chrome in both builds

- **Topics and Fenced Frames names follow the variations seed.** Real Chrome
  158 with its variations seed hides `document.browsingTopics`, the
  `browsing-topics` and `interest-cohort` policy features, `Fence` and
  `HTMLFencedFrameElement`, on Windows and macOS alike, and so does the 158
  build under both personas through patch 0069. The same Chrome on a fresh
  profile, before any seed arrives, exposes them, so a reference captured on a
  fresh profile without the seed shows a difference real users do not. Every
  other window, navigator, document, feature-policy and permission name
  matches.[^seeded][^posture][^p69]

The Windows `Highlight` colour is 0,120,212, the reference PC's accent
colour, in the interactive captures and in ours; the two captures launched
from Task Scheduler read 0,120,215, which is why posture.json's reference
value differs from ours.[^seeded][^posture]

Also the same: `failIfMajorPerformanceCaveat` contexts, `navigator.globalPrivacyControl`
(absent on fresh profiles), and sample rate and base latency per persona.[^capture][^posture]
CreepJS rates the 158 build as it rates real Chrome 158: headless and
stealth 0, no lies, and likeHeadless 19 on Windows and 25 on macOS with the
same keys.[^posture]

[^probes]: The probes that produced every number below
[^capture]: 2026-12-07 four-way capture
[^posture]: Posture checkpoint - real Chrome 158.0.8127.108 against the 158.0.8127.107 build, both personas
[^release]: browser-v158.0.8127.107-1 release - gates, changes since 156 and known limits
[^p16]: Patch 0016 - spoofed WebGL answers still make the stock GPU query; pixel local storage on WebGL2
[^p55]: Patch 0055 - the macOS persona reproduces Graphite's first-read conversion
[^p57]: Patch 0057 - forced-mode loopback ICE, STUN and TURN over UDP off
[^seeded]: Seeded vs fresh real Chrome 158
[^p69]: Patch 0069 - the variations seed's Topics, Attribution Reporting and Fenced Frames defaults
[^p70]: Patch 0070 - the persona's gzip OS byte and Blob native line endings
[^p71]: Patch 0071 - the persona OS's Math.tanh bits on the measured inputs
[^p72]: Patch 0072 - built-in AI availability() answers like real desktop Chrome
[^p73]: Patch 0073 - client hints carry the values JS reports
