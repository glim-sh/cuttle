# packages/browser - self-hosted stealth-Chromium build pipeline

Builds cuttle's stealth-Chromium binary ourselves instead of consuming clark's
prebuilt release. A patch series over ungoogled-chromium, built with stock
depot_tools/gn/ninja on an ephemeral Hetzner box, for two targets:

- **linux/x64** - Windows persona. What cuttle ships/runs on remote hosts.
- **linux/arm64** - macOS persona. So the image runs native (no Rosetta/QEMU)
  in Docker on Apple Silicon, with a coherent `architecture: arm` UA-CH hint.

Full rationale and phase plan: `docs/plans/2607-23-self-hosted-chromium-build-pipeline.md`.

## Layout

```
patches/          forked from clark @ chromium-v148.0.7778.96-stealth5, since
                  rebased onto 158 and owned here (clark is dormant at 148)
  000-shared/     cuttle_fingerprint_switches.{h,cc}, cuttle_seed.{h,cc} (wired in by build-linux.sh)
  00NN-*.patch    42 patches; applied with git apply (see "Patch-series contract")
build/
  Dockerfile.linux  ubuntu:24.04 build image + pinned sccache
  build-linux.sh    runs in-container: sync, apply patches, gn gen, ninja, package
  run-build.sh      docker driver on the Hetzner host (persistent /work volume)
  regen-patch.sh    regenerate a patch from base + edited files, prove it round-trips
  check-series.sh   apply the whole series to the clean files it touches (no build host)
hetzner/
  cloud-init.yaml   installs docker, mounts the cache volume at /work
  provision.sh      hcloud: create volume + server (idempotent, warm-cache safe)
  teardown.sh       hcloud: power off, snapshot, protect the snapshot, delete server
benches/
  detect.py         posture run: our binary vs the external detectors
  realref.py        the same measurements against REAL Chrome, for the baseline
  posture.json      committed checkpoint - the numbers the next upgrade diffs
validate/
  smoke.py          per-persona behavioral smoke (windows|macos)
  cdp-getter-probe.sh  the #50 console-getter probe through the bundled
                    playwright-cli (release step 9)
  parity.py         surface diff vs our own previous release (delta report,
                    no longer a gate - see "Validate")
  report.md         (generated, untracked) delta results
versions.env        single source of version truth
```

## Build (on the Hetzner box)

```bash
# 1. Restore the builder from the warm-cache snapshot (label purpose=cuttle-browser-build)
#    only once the series is final and passes build/check-series.sh locally (see
#    "Patch-series contract"): the server bills by the hour from creation.
#    The snapshot came from a ccx63's 960 GB root disk, so only ccx63 or larger fits.
export HCLOUD_TOKEN=...                      # never stored in-repo
hcloud server create --name cuttle-builder --type ccx63 --location nbg1 \
  --image <snapshot-id> --ssh-key <key>
ssh root@<ip>

# 2. Sync this package to /work/repo/packages/browser, then prep once and build
#    both targets concurrently (the tree is on the root disk, hence the override).
export BROWSER_ALLOW_UNMOUNTED_WORK=1
BROWSER_STAGE=prep                  packages/browser/build/run-build.sh foreground
BROWSER_STAGE=build TARGET_CPU=x64   packages/browser/build/run-build.sh background   # Windows persona
BROWSER_STAGE=build TARGET_CPU=arm64 packages/browser/build/run-build.sh background   # macOS persona
# artifacts + shas land in /work/dist/stealth-chromium-linux-<cpu>.tar.gz

# 3. As soon as the artifacts (and any gate run on the box) are off it, keep the
#    warm tree and stop billing: power off, snapshot labelled with the Chromium
#    version, protect the snapshot, then DELETE the server (Hetzner bills a
#    powered-off server in full). Delete the previous snapshot once this one builds.
packages/browser/hetzner/teardown.sh
```

`prep` does every write to the shared tree (source sync, both patch series,
toolchains, sysroots, and the CIPD deps our `.gclient` skips); `build` writes only
`out/<cpu>`, which is what makes the two targets safe to run at once. A full
prep from scratch takes minutes, so the snapshot's value is `out/` and sccache,
not the checkout. The exception is a version bump, whose fresh source sync takes
about 17 min (see "Version-bump sync gotchas"). The `hetzner/` volume scripts
describe the original volume layout, which the builds never actually used.

**Sizing.** A full two-target tree (checkout + `out/x64` + `out/arm64` + sccache)
measures ~40 GB. It lives on the server's root disk and travels in the snapshot,
so the disk is fixed by the server type the snapshot was taken on: it restores
only onto that type or a larger one (step 1). Keep `SCCACHE_CACHE_SIZE` below the
free space on that disk - sccache only evicts when it reaches its own cap, so a
cap larger than the free space fills the disk instead.

**Moving the cache to another volume.** Copy it as a filesystem, not as an
archive: `cp -a` (or `rsync -aHAX`) between two mounted volumes, then verify with
`rsync -aHAXn --itemize-changes <old>/ <new>/` and expect **empty** output.
`out/` staleness is decided by **mtime**, and `tar` truncates mtimes to 1-second
granularity by default while ninja records nanoseconds - a restored archive can
therefore look complete and still trigger a full rebuild of every target. Expect
the copy to be IOPS-bound rather than bandwidth-bound; the checkout is millions of
small files.

**Never run a different ninja version against an existing `out/`.** A newer ninja
prints `build log version is too old; starting over` and **rewrites `.ninja_log`**,
discarding the record that makes the tree incremental. If you want to inspect a
tree with an unknown ninja, mount it read-only first.

## Two caches, and which one actually matters

A warm rebuild is fast because of **two independent** caches. Confusing them
wastes hours:

1. **`out/<cpu>/` - ninja's built objects.** The primary incremental cache: ninja
   skips a target whose inputs are unchanged. It is invalidated by
   **mtime/command**, not content - so anything that rewrites a source file's
   mtime (a broad `git checkout -- .`, a `git clean`, a full re-apply of the
   patch series) makes ninja rebuild *everything*, even when the content is
   byte-identical.
2. **`/work/sccache` - sccache's compile cache.** Keyed on **content**
   (preprocessed source + flags). This is the safety net for case 1: if ninja
   recompiles a file whose content is unchanged, sccache returns the cached `.o`
   instantly. Without it, an mtime-invalidated rebuild is a real from-scratch
   compile.

So: keep `out/` warm by touching as little as possible, and keep sccache
**actually caching** so the times you do invalidate `out/` stay cheap.

### Making sccache actually cache

`cc_wrapper = "sccache"` in `args.gn` is necessary but **not sufficient**. By
default gn emits two flag families sccache cannot cache, and it silently marks
every such compile "non-cacheable" - the cache stays near-empty and every build
is from scratch. `build-linux.sh` disables both (only when sccache is on):

| gn arg | removes | why it's non-cacheable | safe because |
|---|---|---|---|
| `clang_use_chrome_plugins = false` | `-Xclang -add-plugin` (blink-gc, find-bad-constructs) | sccache can't hash a compiler plugin's behavior | analysis-only checks, no codegen effect; Chromium's own `cc_wrapper.gni` documents disabling it for cache users |
| `use_clang_modules = false` | `-fmodules` + `-Xclang -fmodule*` (libc++ Clang modules) | sccache hard-codes `-fmodules` as `TooHardFlag` -> `CannotCache`, and bails on unknown `-Xclang` args | `docs/modules.md` calls it experimental + not recommended, and slower cold; textual includes emit identical code |
| `use_libcxx_modules = false` | the now-unused libc++ modulemap deps | not a compile flag - a per-target dep var, NOT the gate for `-fmodules` (setting it alone was a no-op) | dropping dead deps only |

`use_clang_modules` is the `declare_args()` that actually gates the `-fmodules`
blocks in `build/config/compiler/BUILD.gn`. Chromium already force-disables
modules for `use_reclient` and `cc_wrapper == "icecc"` but not for sccache, so we
set it explicitly. `chrome_pgo_phase = 0` (PGO off) is set for the same reason - a
PGO profile makes compiles non-cacheable too.

These are build-hygiene flags, not fingerprint flags: the emitted binary behaves
identically.

```bash
sccache --show-stats   # inside the build container, or wherever SCCACHE_DIR points
```

- **Healthy:** `Non-cacheable calls` ~0; on a warm rebuild `Cache hits` is the
  large majority of `Compile requests`.
- **Broken:** a big `Non-cacheable calls` with a `Non-cacheable reasons:` list
  (e.g. `-fmodules`, `-Xclang`) - a new default flag slipped in; add the gn arg
  that removes it to the table above.

### Incremental-rebuild gotchas

- **A changed or deleted patch is redone by itself, surgically.** Stage 4 keeps
  a copy of each patch as applied (`.browser-applied/<name>.<hash>.patch`). When
  a patch's content changes or it leaves the series, prep `git apply -R`s the
  recorded copy, then applies the new version, so only the files those patches
  touch change. A later patch that shares a file with a redone one is redone too.
  Never revert by hand: a whole-tree `git checkout -- .` bumps *every* patched
  file's mtime and forces ninja to rebuild all ~80k targets, and a hand-reverted
  file no longer matches its record, which makes prep refuse.
- **000-shared is copied only when its content changed**, since its header has
  ~25 includers. Never `cp -p` it: an old source mtime can hide an edit from ninja.
- `BROWSER_NO_SCCACHE=1` opts out of sccache (and of the two flags above).

### Version-bump sync gotchas

A new tag can move depot_tools and DEPS under the recovery sync (Stage 2b), so
expect the first sync of a bump to break. What broke on 154 -> 156 and
156 -> 158, and why, is in
[the knowledge finding](../../docs/knowledge/findings/chromium-bump-breaks-the-source-sync.md);
`build-linux.sh` now handles all but the 429 recovery:

- **An absolute `gclient_gn_args_file`** (ungoogled's depot_tools patch) is
  rejected by newer depot_tools; the rewrite is dropped and the relative name is
  resolved from the checkout parent.
- **A GCS dep gated per object** (156's `third_party/llvm-libclang`) is fetched
  by each object's own condition.
- **A googlesource 429 mid-fetch** can leave a dep with no `FETCH_HEAD`, so every
  retry fails at `git reset --hard FETCH_HEAD`. The sync is shallow
  (`--no-history`, a fresh prep about 17 min), which makes this rarer. To
  recover, in the sleep between two sync attempts (never while one runs: gclient
  moves a dir it finds changed aside), check the dep out at its DEPS-pinned
  commit and fetch that commit once. If the dep is missing, `cp -a` it from the
  moved-aside old tree first when that holds the commit.

  ```bash
  git -C build/src/<dep> checkout -q --detach <sha>
  git -C build/src/<dep> fetch --depth=1 origin <sha>
  ```

- **depot_tools changes how it runs gsutil.** 158 runs it with depot_tools' own
  `sys.executable`, which lacks `gslib`, so every GCS dep failed. Stage 2b runs
  the venv gsutil on its own shebang for every known shape and fails loudly on an
  unknown one instead of reporting success.

**Overlap the cold compile with the rebase.** A bump's first build is cold (new
clang, new sources), and the ports take hours anyway. Once the new tree is
synced and the ungoogled series applies, start a cache-warming build of the
unpatched tree, then stop it whenever the ports land: `out/` and sccache keep
what it compiled, and the real prep only recompiles what the series touches.

```bash
BROWSER_ALLOW_EMPTY_PATCHES=1 BROWSER_STAGE=prep packages/browser/build/run-build.sh foreground
BROWSER_ALLOW_EMPTY_PATCHES=1 BROWSER_STAGE=build TARGET_CPU=x64 packages/browser/build/run-build.sh background
```

A warm build stops after ninja: it is neither smoked nor packaged, and it leaves
the artifacts already in `BROWSER_OUT_DIR` alone.

## Validate

The clark parity gate is **retired as of 151.** clark has been dormant since
2026-06-01 (last release `chromium-v148.0.7778.96-stealth5`, last commit
2026-06-22) and skipped 149, 150 and 151 entirely, so no reference tarball can
exist for any version we now ship. The gate had also become self-defeating: every
stealth improvement necessarily breaks byte-parity with a frozen 148 binary.

`validate/smoke.py` is now the pass/fail gate. `parity.py` is retained as a
**reviewed delta report** - point it at our own previous release rather than
clark's, so a bump answers "which fingerprint vectors moved between our N-1 and
our N", which is exactly what you want when reviewing a rebase.

```bash
# per-persona smoke
SMOKE_PROFILE=windows BROWSER_FONTS_DIR=/opt/personafonts \
  BROWSER_BINARY_PATH=/work/build/src/out/x64/chrome \
  python3 packages/browser/validate/smoke.py
SMOKE_PROFILE=macos \
  BROWSER_BINARY_PATH=/path/to/arm64/chrome \
  python3 packages/browser/validate/smoke.py   # runs on an arm64 host

# delta against our own previous release (downloads and sha-verifies it)
BROWSER_BINARY_PATH=/path/to/new/chrome \
  python3 packages/browser/validate/parity.py
```

**Both runs need a display** - see "A display is required" below; without one the
WebGL vector reads as two empty strings and the smoke reports a broken GPU spoof.

The build host packages arm64 **ungated** for a different reason: it cannot
execute a cross-built binary at all. Gate that artifact on an arm64 machine
instead. The published runtime image supplies the macOS font pack and a python3;
it has no pip, so unpack the pure-python `websocket-client` wheel and mount it:

```bash
repo=$(git rev-parse --show-toplevel)
docker run --rm --platform linux/arm64 --shm-size=2g \
  --sysctl 'net.ipv4.ip_local_port_range=49152 65535' \
  -v <extracted-build>:/opt/browser-new:ro -v <wheel-dir>:/pylibs:ro \
  -v "$repo/packages/browser/validate:/work/packages/browser/validate:ro" \
  -v "$repo/packages/browser/versions.env:/work/packages/browser/versions.env:ro" \
  -v "$repo/packages/cuttle/internal/fingerprint/testdata/golden.json:/golden.json:ro" \
  -e GOLDEN_JSON=/golden.json \
  -e PYTHONPATH=/pylibs -e BROWSER_BINARY_PATH=/opt/browser-new/chrome \
  -e BROWSER_FONTS_DIR=/opt/personafonts \
  --entrypoint bash ghcr.io/glim-sh/cuttle:latest -c \
  'Xvfb :99 -noreset -screen 0 1440x900x24 & sleep 1
   /usr/local/bin/xkb-persona-keymap.sh :99; export DISPLAY=:99
   python3 /work/packages/browser/validate/smoke.py'
```

`parity.py` writes its report to `validate/report.md` by default, or wherever
`PARITY_REPORT` points. That file is generated output and is not tracked. Under
the read-only validate mount above, mount a writable `/out` and pass
`-e PARITY_REPORT=/out/report.md`.

Both targets are now validated by internal coherence (macOS-persona smoke:
`architecture == "arm"`, frozen `Intel Mac OS X 10_15_7` UA, no `HeadlessChrome`
token, single-source brand version), plus the surface delta against our own
previous release.

## Verifying the stealth identity

What a healthy identity looks like, and the gotchas that look alarming but are
not. `validate/smoke.py` automates the per-persona coherence checks and
`packages/cuttle/test/smoke` (`go -C packages/cuttle run ./test/smoke`) covers
per-seed isolation; this section is what to check by hand against a running
seed.

Point any CDP client at a seed and evaluate in a page. Values are seed-derived,
so exact strings vary; what matters is that each is *coherent* with the platform
the seed claims.

| Surface | Good | Bad (investigate) |
|---|---|---|
| `navigator.webdriver` | `false` | `true` |
| `navigator.platform` | matches the UA platform (`Win32`) | mismatched (e.g. `Linux` under a Windows UA) |
| `navigator.userAgent` | the persona UA, no `HeadlessChrome` token | a `HeadlessChrome` token anywhere |
| WebGL renderer | a real desktop GPU string via **ANGLE / Direct3D11** | contains `SwiftShader`, `llvmpipe`, or `Mesa` |
| WebRTC ICE candidates | only the proxy exit IP, or none | a private/LAN IP (`10.*`, `192.168.*`, `172.16-31.*`) or the host IP |
| WebGPU (`navigator.gpu`) | absent, or an adapter matching the WebGL GPU | an adapter that contradicts the WebGL GPU |
| `speechSynthesis.getVoices()` | non-empty, with entries where `localService === false` and `voiceURI` starts with `Google` | **empty**, or no remote entries - a documented "this is not real Chrome" test |
| Worker vs main thread | `userAgent` and the unmasked WebGL vendor/renderer identical in both | any disagreement - spoofing only the main thread is the classic miss |

The series spoofs the WebGL GPU strings from a pool of real desktop GPUs, so the
renderer reads as a genuine ANGLE/Direct3D11 adapter **even though the host has
no GPU**. If WebGL reports `SwiftShader`/`llvmpipe`, the spoof is not engaging -
that is a real regression.

### Probe from a secure context, or the result is confident nonsense

Several high-value surfaces are gated on a **secure context** and do not exist on
`about:blank` or a plain `http://` page:

| API | On a non-secure page |
|---|---|
| `navigator.requestMediaKeySystemAccess` (EME/Widevine) | `TypeError` on every call |
| `navigator.mediaDevices` | **`undefined`** - so `enumerateDevices()` throws |
| `navigator.mediaCapabilities.decodingInfo` with a key system | `SecurityError` |
| `navigator.bluetooth`, `.usb`, `.serial`, `.hid` | **all absent** - indistinguishable from an unsupported build |
| `navigator.userAgentData` | **`undefined`** - every UA-CH probe reads as missing |

Each failure mode is indistinguishable from "the feature is missing", which is
exactly the conclusion a probe reaches. This has produced a false "no Widevine at
all" reading, a false "mediaDevices is broken" reading, and a false "all four
device APIs are missing" reading, on builds where every one was fine. The last
nearly sent a fix after three surfaces that were never broken - the real gap was
`navigator.bluetooth` alone, visible only from a secure context.

Probe over `https://` or `http://127.0.0.1` (localhost counts as secure).

### A display is required, or the probe lies to you

Without one, WebGL returns two empty strings, which reads exactly like a broken
GPU spoof. `Xvfb :99 -noreset -screen 0 1440x900x24 & sleep 1;
/usr/local/bin/xkb-persona-keymap.sh :99; export DISPLAY=:99` (the runtime image
ships the keymap script; `-noreset` keeps its persona map loaded). A previously
shipped binary reproducing the same empty result is the check that tells you it
is the harness, not the build - run that control before believing a WebGL
failure.

### Chrome log lines that are benign

| Log line | Why it's harmless |
|---|---|
| `Failed to connect to the bus` (dbus) | No system D-Bus in a container; Chrome logs and continues. |
| `Failed to adjust OOM score of renderer ... Permission denied` | Needs a capability the container doesn't grant; cosmetic. |
| `Failed to decode OID` (`ev_root_ca_metadata`) | Cert-metadata warning, unrelated to stealth. |
| `vkCreateInstance: Found no drivers` / `VK_ERROR_INCOMPATIBLE_DRIVER` | No Vulkan GPU on the host; expected. |
| `Automatic fallback to software WebGL ... --enable-unsafe-swiftshader` | See below - do **not** act on this one. |
| `GPU stall due to ReadPixels` | Performance note, not a correctness issue. |

### Do not add `--enable-unsafe-swiftshader`

Chrome nudges you toward it when WebGL falls back to software rendering.
**Passing it is a stealth regression, not a fix.** It forces the SwiftShader
software renderer, and a raw `SwiftShader`/`llvmpipe` WebGL string is a
well-known automation tell. The series instead spoofs a real GPU string on top of
whatever renders underneath. `--ignore-gpu-blocklist` (already in the base args)
is what lets WebGL work at all under software rendering; the patches make it
*look* real.

### JPEG XL stays on

156 defaults to `enable_jxl_decoder = true` with `kJXLImageFormat` enabled, and
the series overrides neither. Real Chrome 155+ advertises `image/jxl` in its
`Accept` header, so turning the decoder off would make ours disagree with the
version it claims.

### Canvas noise is detectable, and kept on purpose

CreepJS names our noise directly - `CanvasRenderingContext2D.getImageData`
"pixel data modified". That is accurate: `--fingerprinting-canvas-image-data-noise`
perturbs those pixels, and a detector comparing against a known-good render can
see it. Real Chrome reports no lies. Patch 0055 keys that noise on the seed, so
repeated reads and relaunches of one seed agree, toDataURL/toBlob/convertToBlob
match, and a cleared canvas stays exact: the per-call re-roll it replaces was a
draw-twice-and-compare tell of its own. Real Chrome on both platforms reads a
canvas's first getImageData (and any toDataURL) before its fallback to CPU
raster through the GPU, whose unpremultiply rounds a few .5 ties apart from the
CPU's: Ganesh on Windows, and on Mac Graphite's float32 shader for reads of
64x64 pixels or more. The Windows persona keeps the container's Ganesh path; on
the macOS persona 0055 reproduces Graphite's conversion byte for byte.
The noise is keyed on, and picks its pixels by, only alpha and the colour of
fully opaque pixels - bytes that rounding cannot move - so on both personas the
first read differs from the rest by the rounding alone (a few translucent bytes, each off
by 1), not by a second noise pattern. A channel near 255 is pushed down, never
wrapped to near black.

`--fingerprinting-canvas-measuretext-noise` is off. It scales every width by a
tiny per-seed factor, which knocks it off the 1/4096 grid real widths land on
(Arial 410.03154 against a real 410.03125) - a one-line tell, and CreepJS's
"metric noise detected". The persona font packs already measure exactly as real
Chrome does, and real machines with the same fonts measure identically.

Client-rects noise is the exception, and it is off. `Element.getClientRects`
"unknown rotate dimensions" is a known-geometry check that catches it however it
is seeded, and rects already differ per seed through each seed's own screen and
window size, the way identical real laptops differ. Rects and SVG `getBBox` now
agree un-noised.

Image-data noise stays on, and the reasoning matters more than the conclusion.
The noise is what makes each seed's canvas unique. Remove it and every seed
sharing the same font pack and GPU string renders a **byte-identical** canvas,
because the spoof is at the string level while rasterisation is the same software
path on the same host - so the seeds become trivially correlatable as one
operator. Trading "this canvas was modified" for "these thousand browsers are the
same machine" is a bad trade.

The genuine fix is neither: make the canvas differ because the *machine* differs.
That needs per-seed divergence in the rasterisation stack itself, not a
post-hoc perturbation, and it is a much larger project than the switch. Until
then this is a known, deliberate cost - do not "fix" it by dropping
`--fingerprinting-canvas-image-data-noise`.

### An exposed API must be furnished, or absence would have been safer

Patch #52 (speechSynthesis) and #53 (BarcodeDetector) exist for the same reason:
an interface that is *present but hollow* is a stronger tell than one that is
absent. Plenty of real browsers lack a given API, so absence is a plausible
platform. "Interface exposed, returns nothing" is a configuration that ships
nowhere on earth.

BarcodeDetector is enabled on the macOS persona only, because it is the single
feature separating CreepJS's Windows and Mac platform estimates - the other
discriminator, `hasTouch`, is a tautology on the Windows side. Real Chrome ships
it on Mac/Android/ChromeOS and nowhere else, so the Windows persona must not get
it; that was measured on real Windows hardware, not assumed.

Enabling it created the obligation. The Linux container has no shape-detection
backend, so the mojo pipe disconnects and the spec's error paths yield an empty
format list and a `detect()` that rejects with `NotSupportedError`. Patch #53
supplies macOS's real Vision format list (11 entries, ordered by the mojom
`BarcodeFormat` enum ordinal, which is how `base::flat_set` returns them) and
resolves `detect()` with `[]` - what a real Mac returns for a barcode-free image.

Chromium's own ZXing-backed provider is not an option:
`services/shape_detection/features.gni` gates it on `is_chrome_branded`, i.e. the
proprietary Barhopper blob.

Two known limits, accepted deliberately: a probe supplying a *known* barcode
image would see `[]` where a real Mac decodes it, and `detect()` returns in ~0ms
where real Vision takes measurable time. Neither is read by anything observed in
the wild - of 20 deobfuscated commercial detector scripts (Akamai, DataDome,
PerimeterX, Forter, WhiteOps, Sift, ThreatMetrix, FingerprintJS, Arkose, Distil,
BotGuard) none reference the API at all, and CreepJS tests existence only.

### Spoofed values must reach CSS, not just JS

Patches #11 and #14 spoof `screen.*` and `window.devicePixelRatio`, but CSS media
evaluation kept reading the real display, so two lines caught the spoof:

```js
matchMedia(`(device-width: ${screen.width}px) and
            (device-height: ${screen.height}px)`).matches   // was false
matchMedia(`(resolution: ${devicePixelRatio}dppx)`).matches // was false on macOS
```

CreepJS runs exactly these and reported them as `Screen: failed matchMedia` (both
personas) and `Window.devicePixelRatio: lied dpr` (macOS only - the Windows
persona claims DPR 1, which already matched). Patch #54 routes the three
`MediaValues::Calculate*` helpers through the same `cuttle::seed` source the JS
getters use, which covers every media-query path because `MediaValuesDynamic` and
`MediaValuesCached` both funnel through them.

It also patches `Document::DevicePixelRatio()`, so srcset / `image-set()`
selection, the DPR and Sec-CH-DPR client hints and the resource-width hint agree
with the number JS reports. Patching `MediaValues` alone would have made the
preload scanner pick the 2x candidate while `HTMLImageElement` picked 1x - a
double fetch and a console warning, a new tell created by the fix.

`LocalFrame::DevicePixelRatio()` is deliberately NOT patched. It also converts
IME bounds, autoscroll positions and highlight hit points between CSS and device
pixels; lying there puts CDP input at half coordinates. The two seams that *are*
patched cover every value that is reported or selected on, and none that geometry
or rasterisation depends on. Layout does move in two places on the macOS persona,
both toward what a real retina Mac does: `<input type=date>` sub-field width and
fenced-frame frozen size. Canvas is unaffected - `Document::DevicePixelRatio()`
reaches it only for the broken-canvas icon.

### The WebGL spoof reaches the capability table, not the backend

`deviceandbrowserinfo.com/are_you_a_bot` flagged `hasInconsistentWebGLShaderLang`
on the **macOS persona** while the identity strings were byte-identical to a
real Mac:

```
SHADING_LANGUAGE_VERSION  WebGL GLSL ES 3.00 (OpenGL ES GLSL ES 3.0 Chromium)
VERSION                   WebGL 2.0 (OpenGL ES 3.0 Chromium)
UNMASKED_VENDOR_WEBGL     Google Inc. (Apple)
UNMASKED_RENDERER_WEBGL   ANGLE (Apple, ANGLE Metal Renderer: Apple M<n>, ...)
```

The detector reads what is underneath: the dialect of `WEBGL_debug_shaders`'
translated source against the backend the renderer string claims (Metal means
MSL, Direct3D11 means HLSL). Ours is ANGLE over SwiftShader on Linux, so the
translation was SPIR-V notes, and every numeric cap read as SwiftShader too
(MAX_TEXTURE_SIZE 8192, 16-bit mediump, 64 combined texture units). The series
now spoofs that surface, keyed on the persona's `--fingerprint-gpu-renderer`:

- **0016** adds `modules/webgl/cuttle_webgl_caps.h`, a header-only table of
  real D3D11 and Apple Metal caps. The D3D11 rows are ported from
  fingerprint-chromium (BSD-3, notice kept in the header); the Metal rows were
  measured on a real Apple M1 Max under Chrome 154. MAX_SAMPLES is per device.
  **0058** extends it with the WebGL2 int64 caps. A renderer that is neither
  Direct3D11 nor Apple Metal keeps the backend's values.
- **0016** also serves the numeric `getParameter` caps from that table (in the
  `Get*Parameter` helpers, so extension-gated cases still gate), full 32-bit
  `getShaderPrecisionFormat`, and a hide-only extension filter in
  `ExtensionSupportedAndAllowed`, the one gate both `getSupportedExtensions`
  and `getExtension` pass through - a hidden extension is not gettable either.
  The old WebGL1-only allowlist is gone: it also hid a real Mac's ASTC/ETC and
  19 WebGL2 extensions.
- **0059** answers `getTranslatedShaderSource` in the persona's dialect for the
  exact shaders detectors are known to compile (deviceandbrowserinfo's vertex
  shader and the `shader` probe's pair): real Chrome 154's MSL, captured on an
  M1 Max, or HLSL derived from the 154 ANGLE translator and matched against a
  real Windows capture's head and length. Any other shader keeps the backend's
  own translation.
- **0060** makes WebGPU's `requestAdapter` resolve null for a CPU adapter under
  a persona (as real Chrome does with no usable GPU, and including
  `forceFallbackAdapter`), and reports `bgra8unorm` as the preferred canvas
  format - the Linux build's `rgba8unorm` is a tell even with no adapter -
  except under the Linux persona, which keeps `rgba8unorm` as real Linux Chrome
  does.

It is still a table over a different implementation, with known edges. 0059
deceives only the known shapes: a detector compiling its own shader sees the
SPIR-V notes. `getInternalformatParameter(SAMPLES)` is not spoofed.
On the macOS persona SwiftShader cannot back `WEBGL_compressed_texture_pvrtc` or
`WEBGL_render_shared_exponent`, so both stay absent (the 156 build also lacked
the ASTC and ETC formats). A cap
above what SwiftShader supports is reported but can still fail a real
allocation near the limit. `smoke.py` asserts the caps, precision, extension
agreement, dialect and WebGPU surface per persona, and the `webgl_caps`,
`shader_lang` and `webgpu` probes put the same values next to real Chrome in
`benches/posture.json`.

### Challenge cold-clear depends on the exit IP, not the fingerprint

Whether a seed clears an escalated anti-bot challenge is dominated by the
**reputation of that seed's proxy exit IP**, not by the browser fingerprint. A
coherent identity on a clean exit clears in seconds; the same identity on a
flagged exit will not clear no matter how many reloads. For a CDP client: on a
*persistent* challenge, rotate to a fresh seed (which draws a new exit) rather
than retrying. Budget one cheap same-exit retry for a transient challenge, then
rotate.

## Upgrade and release workflow

The whole point of cuttle: collapse a multi-upstream hand-reconciliation into one
procedure. This is that procedure - follow it top to bottom for any Chromium bump
or patch-series change. Budget ~80 GB disk and ~32 GB RAM on the build host; a
warm cache volume keeps a rebuild to minutes.

1. **Pin the new engine.** Set `CHROMIUM_VERSION` and `UC_TAG` in `versions.env`
   to the new ungoogled tag. `CHROMIUM_VERSION` is the single source of every
   version string cuttle emits - the validate harness reads it directly and
   `packages/cuttle/internal/fingerprint` keeps one matching literal, guarded by
   `TestChromiumVersionPin`.

   On a warm snapshot, move `build/` and `ungoogled-chromium/` aside and let prep
   clone fresh: Stage 2 clones Chromium only into an empty `build/src` and never
   upgrades an existing tree. Keep the old tree until the sync completes; see
   "Version-bump sync gotchas" for what to expect.

2. **Rebase the patch series** in `patches/` onto the new tag, fixing drift patch
   by patch. The build hard-fails on a patch that does not apply. Read the
   patch-series contract below first - a clean apply is not evidence the result
   compiles, let alone behaves.

   Triage needs no full prep: build a sparse tree of only the files the series
   touches (the new tag's content, `v8/` and `third_party/webrtc/` at their
   DEPS-pinned revisions, with the ungoogled series applied) and `git apply` our
   series in order. On 158, 29 of 38 applied: `0001` (vendor moved to
   `NavigatorID`), `0005`, `0007`, `0055`, `0057` and `0064` drifted, `0056`
   followed V8's inspector rewrite, `0062` the `ColorThemeInfo` signature, and
   `0068` was retired because ungoogled 158 removes the same caller. On 156, 30
   of 37 applied; `0007`, `0026`, `0055`, `0057`,
   `0061`, `0063` and `0067` needed ports. The notable upstream changes: `0055`
   now calls the 2-arg `ShuffleSubchannelColorData` and passes
   `ReadbackImagePixels` its new `source_size` argument; `0061` follows the
   `RendererWebAudioDeviceImpl` `HandleDeviceStatus` refactor and leaves silent
   sinks at stock sizing, as real 156 does. A clean apply still says nothing
   about ungoogled's own series: on 156 it dropped
   `managed_profile_creation_controller.cc` from the build while a new test-only
   caller stayed, and only the final `chrome` link failed. `0068` dropped
   that caller on 156 only; ungoogled 158 removes it itself.

3. **Build both targets** (see Build above). x64 is gated on the build host by
   `validate/smoke.py` before it is packaged; arm64 cannot be executed there at
   all, so it is packaged ungated and **must** be gated separately on an arm64
   machine before release.

4. **Gate both personas.** `validate/smoke.py` per persona, with a display up. A
   binary that has not passed its own persona's smoke does not get published.

5. **Review the surface delta.** `validate/parity.py` against the previous
   release. Every diff is either version-derived (the harness excuses those and
   says so) or a change someone must consciously accept. Treat a surviving diff
   as a review item, not a failure to route around.

6. **Reconcile the Go side if the flag dialect moved.** Does the new binary still
   honour the `--fingerprint-*` flags `cuttle serve` emits? Watch for new CDP
   quirks (Chrome 148 shipped an empty service_worker `browserContextId`). The
   load-bearing pieces are `packages/cuttle/internal/serve/wsproxy.go` and
   `packages/cuttle/internal/fingerprint/args.go`; any argv/proxy/geoip change must land as a
   reviewed `packages/cuttle/internal/fingerprint/testdata/golden.json` diff (`just parity-golden`).

7. **Run the external detectors by hand and record the result.** These are not
   gates - they are third-party pages that change without notice, and CreepJS in
   particular removed its trust score entirely, so there is no stable number to
   assert.

   `benches/detect.py <windows|macos>` runs all of them in one pass and prints a
   posture summary. It composes its flag set from `golden.json` exactly as the
   daemon does, so it cannot measure a browser we do not ship - hand-written flag
   sets produced three false findings during the 151 rebase before this existed.
   Each external section is isolated, so a page being down or restructured
   degrades one line instead of failing the run, and assertions are kept separate
   from scores that drift.

   **Run it once per persona, each on its matching arch.** The persona is
   arch-locked - the arm64 build reports `architecture: arm` - so pointing the
   macOS persona at the x64 binary measures a machine that does not exist. In
   practice: the Windows run on the amd64 build host, the macOS run on an arm64
   machine, same split as the smoke.

   ```bash
   BROWSER_BINARY_PATH=/path/to/chrome DISPLAY=:99 \
     python3 packages/browser/benches/detect.py windows --json ours-windows.json

   # the reference half: real Chrome, run ON a real Mac and a real Windows box
   python3 packages/browser/benches/realref.py --json real-windows.json
   ```

   Four measurements - real and ours, on each platform - combine into
   `benches/posture.json`, which is committed. That file is the checkpoint: the
   next upgrade diffs its new numbers against it to see what moved, and that diff
   goes in the release notes. A score with nothing to compare it against is not a
   result - it took a real-Chrome baseline to discover that our macOS persona was
   scoring as Windows.

   What each target is for:
   - [CreepJS](https://abrahamjuliot.github.io/creepjs/) - read
     `window.Fingerprint` rather than the page. The trust score, the lies panel
     and the crowd-blending comparison were all deleted upstream in 2025, so any
     "CreepJS grade" claim dated after that is describing a page that no longer
     renders; the object still carries the data. Record `headless` and `stealth`
     (raw booleans, 3 and 5 keys) and **`platformEstimate`**, which scores
     Windows/Mac/Linux from fonts and feature detection and is therefore a direct
     read on whether the persona font pack is working. Weigh `likeHeadless` against a
     real browser rather than against zero - a genuine headless Chrome on a real
     Mac fires 5 of those keys, including `noTaskbar` and `noContentIndex`. We
     fire 6, and only two of them are ours: `prefersLightColor` and `noWebShare`.
     We actually *pass* `noTaskbar` (`--fingerprint-taskbar-height` makes
     `availHeight` differ from `height`) and `hasSwiftShader` (the worker-scope
     renderer is spoofed), both of which a real headless Mac fails.
     **Only `abrahamjuliot.github.io` is the real thing** - upstream's README
     flags the `creepjs.org` / `creepjs.com` style domains as malicious mirrors.
   - [deviceandbrowserinfo.com/are_you_a_bot](https://deviceandbrowserinfo.com/are_you_a_bot) -
     names CDP directly. Returns JSON with `isAutomatedWithCDP`,
     `isAutomatedWithCDPInWebWorker`, `isWebGLInconsistent` and
     `isHeadlessChrome`; the
     [interactions variant](https://deviceandbrowserinfo.com/are_you_a_bot_interactions)
     adds `hasCDPMouseLeak`. That last one is live against real Chromium and is
     the one that matters here, because cuttle dispatches input over raw CDP. The
     page scores nothing until its login form is submitted, so `detect.py` clicks
     into the fields, types the login and submits it with production-shaped
     input: through the daemon's humanizer when one is in the path, otherwise the
     humanizer's output sent by the harness itself (its cursor path minus tremor
     and overshoot, a press off the field's centre drawn as the humanizer draws
     it, and its keystroke timing). Then it reads `#jsonResult`. The response
     carries only the verdict, so it also applies the page's own rule locally - a
     leak is any of the first six mouse events with `screenX === pageX` and
     `screenY === pageY` - and records how far each click landed from the field's
     centre.
   - [rebrowser-bot-detector](https://bot-detector.rebrowser.net/) - driver-layer
     leaks, not persona plausibility. Its probes must be triggered from the
     driver; results land in `#detections-json`.
   - [botstop.io](https://botstop.io/) - a live production detector used as a
     pass/fail oracle. Since v12 it lists every signal it checks, with the points
     each triggered one adds, so it now tells you *why* as well as *whether*. The
     prose names HUMAN and AUTOMATED whatever the verdict, so `detect.py` and
     `realref.py` wait for `#allTestsDone` (the page's own "tests finished"
     marker) and read the version, verdict, score and triggered signals from their
     elements. The author re-weights signals between versions, which is why the
     version is recorded with them.

   Weak targets, kept only for continuity: `bot.sannysoft.com` is the 2018 Intoli
   and fpscanner checks unchanged, so passing it means you did not fail 2018;
   `bot.incolumitas.com` self-reports v0.6.3 (June 2024) and its author moved on
   to botstop; `browserscan.net` and `pixelscan.net` carry paid placements for the
   antidetect browsers they grade, and at least one of their checks moves on a
   single flag; `iphey.com` scores against its own vendor's database; and
   Fingerprint's playground (`demo.fingerprint.com`) deliberately runs a reduced,
   older model. Do not treat a green score from those as evidence.

8. **Publish the browser release.** Tag `browser-v<CHROMIUM_VERSION>-<N>`, both
   tarballs, and the verification block from steps 4-7 in the body. Then pin it:
   `BROWSER_RELEASE_TAG` + both `BROWSER_SHA256_*` in `versions.env`, and the
   matching `ARG BROWSER_TAG` / `ADD --checksum` literals in
   `ops/docker/Dockerfile`. The Dockerfile is what the image actually pulls, so
   the two must agree - `TestReleaseTagMatchesChromiumVersion` enforces the
   versions.env half and `TestDockerfilePinsMatchVersionsEnv` the Dockerfile half. Do all of this in
   one commit: a persona whose version disagrees with its own binary is the exact
   split this pipeline exists to prevent.

9. **Build the image and validate in two layers.** They cover different risks:
   - **`packages/cuttle/test/smoke` (`go -C packages/cuttle run ./test/smoke`,
     fast, local).** Confirms the binary
     still applies fingerprints, isolates seeds (distinct canvas), looks stealthy,
     and connects cleanly under cold cycling. It is client-agnostic raw CDP, so it
     **cannot** observe a CDP quirk that crashes a playwright client.
   - **Real amd64 deployment (the gate).** The actual playwright-core consumer
     path against live sites on a real amd64 host. Only this surfaces a
     playwright-crashing CDP quirk and confirms real challenge clears. The local
     arm64 image is a different persona, fine for a smoke but never the gate.
   - **`validate/cdp-getter-probe.sh` against the new image.** The console-
     preview getter probe (patch 0056) through the bundled playwright-cli, whose
     Runtime.enable is the state every driver leaves on. smoke.py covers raw CDP;
     only this covers the driver we ship.
   - **`validate/daemon-gate.sh <image> <windows|macos>` (the daemon gate).**
     Starts `cuttle serve` from the image in pool and session mode, each on Xvfb
     and with `CUTTLE_VNC=1`, and measures the browser the daemon launched rather
     than one a harness launched: pool runs every detect.py section through the
     daemon's CDP port; session checks canvas readback and the keymap against
     `benches/posture.json` (the Windows low-entropy arc against real Chrome on
     an Intel GPU), maximized window geometry in the launch tab and in a tab a
     driver opens, notification permission and are_you_a_bot over 5 loads with
     the bundled playwright-cli attached.
     Needs `PYLIBS` (the unpacked websocket-client wheel, as above); run each
     persona on its own arch. Exits non-zero on a failed assertion; detector
     scores are info.

10. **Publish the image.** A `vX.Y.Z` release cuts `ghcr.io/glim-sh/cuttle` (see
    AGENTS.md "Releasing"), then bump the consumed digest wherever cuttle is deployed.

## Patch-series contract

We forked clark's patch series and now own it. We do NOT continuously re-pull.

**Our series applies with `git apply` (no fuzz); ungoogled's with `patch -F3`.**
That split is deliberate and load-bearing. On the 148 -> 151 rebase, `-F3` let
`0013-window-outer-and-dpr` apply with a green exit while landing its hunks in
the *wrong functions* (`outerHeight`'s body inside `confirm()`, a `return int`
inside `prompt()`), because 151 braced the `if (!GetFrame())` guards and killed
the leading context. `outerWidth`/`outerHeight` would have shipped unpatched with
the build reporting success. Three ungoogled patches genuinely need fuzz and are
upstream-authored for the exact tag, so they keep `-F3`; ours must never fuzz.
`git apply` is also atomic per patch - a failed apply writes nothing - and the
applied copy it records is what lets a warm prep reverse a patch exactly. It
resolves paths inside the nested `v8/` and `third_party/webrtc/` repos from
`build/src`, forward and reverse, so no `-C v8` is needed.

**Do not hand-write hunk headers.** Context arithmetic is easy to get wrong three
times in a row. Generate hunks mechanically with `build/regen-patch.sh <patch>
<base-dir> <new-dir> <path>...`: it writes the `diff -u` hunks (keeping the
patch's header comment), applies them to a copy of the base with `git apply`,
`cmp`s the result against the edited files, reverses it back to the base, and
prints the identifiers added and dropped against the committed version.

**Patch work does not need the build host.** `build/check-series.sh <patches>
<clean-src>` applies the whole series in build order to a copy of the clean
files it touches and prints OK or FAIL per patch. Once per Chromium version,
on the build host after prep, export those files from a clean tree with
`SPARSE_OUT=src-<version>-sparse.tgz` (under a megabyte) and keep the tarball
locally: it is both the series check's `<clean-src>` and the base tree for
`regen-patch.sh`. Restore the build host only when the series is final.

**A clean apply proves nothing about a context-free insertion.** A hunk written
`@@ -192,0 +197,94 @@` carries no context lines at all. `patch` inserts it
blindly at the recorded line number at *any* fuzz level - on the 151 rebase that
put `0016`'s GPU-pool helpers inside the body of a multi-line macro, and only the
compiler caught it - and `git apply` moves it to the end of the file and reports
success. `git apply` does refuse a zero-context hunk that replaces lines. So
`just patch-lint` (in `just check` and CI) and stage 4 both reject any
`@@ -N,0` hunk with N > 0; a `@@ -0,0` new-file hunk is fine. Regenerate an
offender with real context, then confirm it by **compiling**.

**After regenerating a patch, diff its added identifiers against the original.**
Rebuilding `0016` from a reverted base silently dropped one hunk - the whole
`UNMASKED_VENDOR/RENDERER` spoof - which would have shipped a single space as the
WebGL renderer string. Nothing failed; a `-Wunused-function` warning on the now
unreferenced helper was the only signal. `regen-patch.sh` prints the dropped
set; confirm each one, and read the build log for unused-symbol warnings.

**A failed apply needs no reset**: fix the patch and re-run prep. A tree changed
by hand, which no longer reverses against its records, does need the full reset
prep prints (`rm -f build/src/.ungoogled-applied` and `.browser-applied`).
Stage 3 then does: `git reset --hard`, then `git submodule foreach` reset (three
ungoogled patches edit files inside the `v8` and `third_party/devtools-frontend`
submodules, which a top-level reset does not reach), then `git clean -fd -e
uc_staging` (never `-x`, which would delete ~19 GB of gclient-managed
`third_party`).

**Switches added by the series.** Beyond clark's `--fingerprint-*` set, patch 0052
adds `--fingerprint-voices`. It is an opt-*out*: the persona voice list is on by
default and is disabled with `--fingerprint-voices=false` (or `=0`). The value is
required - a bare `--fingerprint-voices` reads as an empty string, which is
neither, so the list stays on.

**stealth5 delta.** The series was forked from clark's stealth5 (24 patches) and
is now 42. Added: `0027-analyser-node-noise`, cherry-picked during the 151
rebase once retiring the parity gate removed the reason not to, the
cuttle-authored `0052`, `0053` and `0054` (hence their `Cuttle*` symbols), and
with 154 every patch from `0055` to `0065`: canvas noise, the CDP preview guard,
WebRTC candidates, the WebGL caps table, shader dialect and WebGPU adapter
(`0058`-`0060`), the WebAudio output device, system colours, the `system-ui`
persona font (`0063`), the heap limit and the CPU performance tier, and `0066`,
which keeps a Runtime-enabled driver's stack capture from making `new Error`
cost grow with call depth, and `0067`, the persona's generic-font defaults and
Mac ascent; with 158, `0069`, which switches off what real Chrome's variations
seed switches off (Topics, Attribution Reporting, Fenced Frames), `0070`,
the persona's gzip OS byte and Blob native line endings, `0071`, the persona
OS's `Math.tanh` bits on measured inputs, `0072`, the built-in AI
`availability()` answers real desktop Chrome gives, and `0073`, client hints
that carry the values JS reports. Dropped: `0068` (an ungoogled-compat fix for
156 that ungoogled 158 made unnecessary), `0041-chrome-stealth-defaults` (see
the build-pipeline plan, L2), `0036-storage-estimate-from-cli` (stock 154 already
reports a static quota, and the override created the tell it was meant to hide),
and `0002-headless-window-chrome` and `0045-headless-user-agent` after the 154
rebase. Those two patched `headless/lib/{renderer,browser}`, which only the
`headless_shell` executable links; the `chrome` target never compiles them, so
they were dead in every build we ship, as was `0007`'s `headless/lib/browser`
hunk, removed for the same reason. The headed `chrome` binary has
`window.chrome` and a `Chrome/` UA token natively. `0047-suppress-cdc-globals`
was evaluated and **deliberately not taken** for the same reason - its V8
extension lives in `headless_content_renderer_client.cc` - and the `cdc_`
globals it strips are chromedriver artifacts anyway; we drive raw CDP.

**ungoogled's `flags.gn` is merged into `args.gn`, not ignored.** Its patch
series is authored against those flags: `fix-building-without-mdns-and-service-discovery.patch`
strips `service_discovery_client_` from `dns_sd_registry.h`, so building with
`enable_service_discovery` at its default `true` fails ~30k targets in. Writing
`args.gn` from scratch also silently shipped default Google API keys and
field-trial testing config for the whole life of the pipeline before 151.

## macOS-persona fonts (arm64 image)

Baked into the image at `/opt/personafonts` by the `personafonts-arm64` stage,
the same way the Windows pack is built for amd64: free fonts with their `name`
table rewritten to the macOS family names, and - for the families with no
metric-compatible free equivalent - Apple's advance widths and vertical metrics
stamped on from `ops/docker/macfonts/metrics.json`. Renaming alone is not
enough: a detector compares `measureText` widths against the CSS generics, so a
renamed font keeping its own metrics still reads as a substitute.

No Apple font software is redistributed. The metrics table holds integers only
(advance widths, hhea/OS-2, per-size tracking), which is the basis on which
Liberation and Nimbus were built; regenerate it on a Mac with
`scripts/extract-font-metrics.py`.

Deliberately NOT faked by name: SF Pro, SF Mono, New York. Stock macOS exposes
those only as hidden `.SFNS-*` system faces, so a real Mac answers "absent" when
a page probes for them - shipping them would create a tell rather than remove
one. Real Chrome does not recognise `-apple-system` either, so nothing maps it.

CSS `system-ui` (and `BlinkMacSystemFont`) is SF Pro on a real Mac. The pack
serves it from `sysui-q7k2`: Inter re-widthed to SF Pro Text, the optical size
Chrome uses up to 17px, plus SF's per-size `trak` tracking, into which the
extraction folds the narrower advances of the larger optical sizes. It matches
real Chrome 154 within 0.05% at 13px and 16px, and stays within about 3.5% at
72px. Patch `0063` points `system-ui` at that internal family on the macOS
persona and answers "absent" to any direct request for it. On the Windows
persona it points `system-ui` at "Segoe UI", which the amd64 pack ships by name
with Segoe UI's own advances and kerning (`ops/docker/winfonts/README.md`).

Because the pack is baked, every host presents the same macOS font surface -
Apple Silicon, Linux arm64 and CI alike. No host bind-mount, no Docker
file-sharing prerequisite. Only the pack matching the image's arch is copied in,
so neither image carries the other persona's fonts.

## Widevine / EME

`enable_widevine = true` is in the generated `args.gn` (Stage 6 of
`build/build-linux.sh`), so both arches compile the Widevine key-system support.
`bundle_widevine_cdm` stays false: we ship no proprietary CDM, and the image
does not fetch one either, so `requestMediaKeySystemAccess('com.widevine.alpha')`
still rejects until a CDM is sideloaded. Google's component-update endpoint
serves an official CDM for both linux-x64 and, since M149, linux-arm64; what
remains open is persona coherence - see `docs/plans/2607-23-arm64-widevine-spike.md`.
