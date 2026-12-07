---
type: Finding
title: Container 2D canvas rasterizes like a Mac, not like Windows
description: In cuttle's container, 2D canvas runs Ganesh GL on ANGLE over Mesa llvmpipe and antialiases paths with 4x MSAA, which is what real Mac Chrome draws (CreepJS low-entropy arc 128/191/64); real Windows Chrome draws it with analytic AA (178/247/56), the path Chrome takes under its Intel msaa_is_slow driver workaround; passing --msaa_is_slow reproduces Windows exactly, and CPU Skia (192/244/53) matches neither. Readback differs too - real Mac Chrome's Graphite unpremultiplies on the CPU and every read of a canvas is identical, while Ganesh's first accelerated read rounds differently, so patch 0055 unpremultiplies on the CPU on the macOS persona only. Patch 0055 keys its noise on alpha plus the colour of opaque pixels only, so on the Windows persona the noise leaves that first-read rounding (4-5 bytes, each off by 1) as it is instead of re-keying on it.
tags: [stealth, canvas, skia, gpu, windows, macos, creepjs]
status: stable
stale_after: "2027-09-01T00:00:00+00:00"
generated: { by: claude-code/claude-opus-5-5, at: "2026-10-27T17:00:00+00:00" }
sources:
  - id: measure
    resource: "Measurement on 2026-09-29: stealth-Chromium 151 and 154 in the amd64 and arm64 images, browser launched by cuttle serve; CreepJS's low-entropy canvas (lowEntropyImageData) with and without --msaa_is_slow, and with GPU raster disabled; raster backend Ganesh GL on ANGLE over Mesa llvmpipe, maxMsaaSamples 4"
    title: Container canvas measurements
  - id: realref
    resource: "benches/realref.py on real Chrome 154.0.8037.58 on a Mac (Apple Silicon) and on a Windows 11 PC, 2026-09-29"
    title: Real-Chrome 154 baselines
  - id: sharedctx
    resource: https://github.com/chromium/chromium/blob/9d414657c043ed805664bd3d0d9e3081ee3e13e2/gpu/command_buffer/service/shared_context_state.cc
    title: SharedContextState - GrContextOptions.fAllowMSAAOnNewIntel = !MSAAIsSlow(workarounds)
  - id: skiautils
    resource: https://github.com/chromium/chromium/blob/9d414657c043ed805664bd3d0d9e3081ee3e13e2/gpu/command_buffer/service/skia_utils.cc
    title: skia_utils.cc - msaa_is_slow is true for all Intel GPUs
  - id: args
    resource: /packages/cuttle/internal/fingerprint/args.go
    title: --msaa_is_slow on the Windows persona only
  - id: p55
    resource: /packages/browser/patches/0055-canvas-noise-seed-stable.patch
    title: Patch 0055 - seed-stable canvas noise keyed on a stable pixel view; macOS-persona readback unpremultiplies on the CPU
  - id: i137
    resource: https://github.com/glim-sh/cuttle/issues/137
    title: "Issue #137 - canvas noise keyed on the pixels read re-keys on the first-readback rounding"
  - id: lane
    resource: "154 release review, 2026-09-29: canvas readback lane measured the first-read difference with noise off (3-4 bytes, each off by 1) and noted the noise amplifies it; Windows was judged to match real from the stable.getImageData boolean alone"
    title: 154 canvas readback lane
---

# Container 2D canvas rasterizes like a Mac, not like Windows

## What the container draws

With no GPU, cuttle's container runs 2D canvas as Ganesh GL on ANGLE over
Mesa llvmpipe, which offers 4x MSAA. Skia then draws antialiased paths such
as CreepJS's low-entropy arc with its MSAA path renderer.[^measure] The
resulting pixels (lowEntropyImageData 128/191/64) are exactly what real Mac
Chrome 154 produces, so the macOS persona needs nothing.[^realref] 151 had the
same result.[^measure]

## Why real Windows differs

Chrome marks every Intel GPU with the `msaa_is_slow` driver-bug
workaround,[^skiautils] and with it set, Ganesh is told not to use MSAA on
Intel (`fAllowMSAAOnNewIntel` is false).[^sharedctx] Skia then draws the
same arc with analytic AA, which is what real Windows Chrome 154 reads:
178/247/56.[^realref] The difference comes from the raster path, not from the
GPU vendor strings, so spoofing the renderer string cannot fix it.

## Readback: the first read must match the rest on macOS

Pixels are one half; reading them back is the other. Real Mac Chrome
rasterizes with Graphite, which unpremultiplies an accelerated readback on the
CPU, so repeated `getImageData` or `toDataURL` calls on an unchanged canvas
return identical bytes. The container's Ganesh unpremultiplies the first
accelerated read on the GPU with different rounding, then falls back to CPU,
so the first read differed from every later one - a draw-once, read-twice
tell. Patch 0055 unpremultiplies on the CPU on the macOS persona, as Graphite
does. Real Windows Chrome uses Ganesh and shows the same first-read behaviour,
so the Windows persona keeps it.[^p55]

## The noise must not amplify the Windows first-read rounding

The first read's rounding touches only translucent pixels and never their
alpha: with noise off, read 1 and read 2 differ by 4-5 bytes, each off by 1,
all on pixels with 0 < alpha < 255.[^i137] A noise keyed on every byte read
re-keys on those bytes, so the noise lands on different pixels with different
deltas and the reads differ by 17-21 bytes, up to 4 each - what patch 0055 did
until it changed.[^i137] Both platforms answer `stable.getImageData: false`,
which is why the 2026-09-29 review judged the persona already matched real; it
never compared the size of the difference.[^lane]

Patch 0055 therefore keys the noise, and judges which pixels qualify, on a
stable view of each pixel: alpha always, and colour only where alpha is 255,
since unpremultiplying cannot move alpha and is exact at 255. The noise stays
per-seed and per-content, and two reads differ only by the rounding real
Windows Chrome shows.[^p55] Any check of readback consistency should compare
the size of a difference, not only whether one exists.

## The fix and what does not work

`--msaa_is_slow` on the command line applies the same workaround. In the
container it reproduces the Windows pixels exactly, with no side effects on
WebGL, so cuttle passes it on the Windows persona only.[^measure][^args]
Turning off GPU raster (CPU Skia) is not an alternative: it draws 192/244/53,
which matches neither real platform.[^measure]

The workaround is Intel's, so the flag fits a persona that claims an Intel
GPU; for the Windows pool's AMD row, real Chrome's raster path is not
measured. Any change of X server or GL backend needs this probe re-run,
because the pixels follow whatever MSAA support the backend offers. VNC mode
no longer forces `--use-angle=swiftshader`, and since the Selkies viewer
replaced KasmVNC it runs on the same Xvfb as plain mode, so both modes take
the same ANGLE-on-llvmpipe path and draw the same pixels by
construction.[^measure]

[^measure]: Container canvas measurements
[^realref]: Real-Chrome 154 baselines
[^sharedctx]: SharedContextState - fAllowMSAAOnNewIntel = !MSAAIsSlow(workarounds)
[^skiautils]: skia_utils.cc - msaa_is_slow is true for all Intel GPUs
[^args]: --msaa_is_slow on the Windows persona only
[^p55]: Patch 0055 - seed-stable canvas noise keyed on a stable pixel view; macOS-persona readback unpremultiplies on the CPU
[^i137]: Issue #137 - canvas noise keyed on the pixels read re-keys on the first-readback rounding
[^lane]: 154 canvas readback lane
