---
type: Finding
title: Launch and X-server tells a headed container adds on top of the browser
description: In cuttle's headed Linux container, four page-visible tells came from the X server and the launch, not the patched binary - Xvfb resets when its last client leaves and drops an uploaded keymap unless run with -noreset; --no-sandbox without --test-type shows an infobar that adds 56px of window chrome; Chrome's Linux custom frame adds 4px per side where real maximized Chrome has none; Chrome's X11 backend shrinks a window requested at exactly the display size by 1px, so only a WM maximize fills the screen - and only a probe of the browser the daemon itself launches sees them.
tags: [stealth, docker, xvfb, x11, keyboard, window, infobar, gates]
status: stable
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T20:07:49Z" }
sources:
  - id: measure
    resource: "Measurement on 2026-09-29: the stealth-Chromium 154 release binaries in per-persona test images, started through the image entrypoint, browser launched by cuttle serve, detect.py attached to serve's CDP endpoint; navigator.keyboard.getLayoutMap() and outerWidth/outerHeight minus innerWidth/innerHeight, before and after each fix"
    title: Daemon-level measurements of the 154 image
  - id: realref
    resource: "benches/realref.py on real Chrome 154.0.8037.58 on a Mac and on a Windows 11 PC (unlocked console), 2026-09-29"
    title: Real-Chrome 154 baselines
  - id: xserver
    resource: https://www.x.org/releases/current/doc/man/man1/Xserver.1.xhtml
    title: Xserver(1) - -noreset and server reset on last client disconnect
  - id: infobar
    resource: https://github.com/chromium/chromium/blob/9d414657c043ed805664bd3d0d9e3081ee3e13e2/chrome/browser/ui/startup/infobar_utils.cc
    title: infobar_utils.cc - startup infobars, including the bad-flags prompt, are skipped under --test-type or automation
  - id: entrypoint
    resource: /ops/docker/bin/docker-entrypoint.sh
    title: Image entrypoint (X server start, -noreset, keymap load)
  - id: keymap
    resource: /ops/docker/bin/xkb-persona-keymap.sh
    title: Per-persona IntlBackslash keymap, shared by the entrypoint and the gates
  - id: args
    resource: /packages/cuttle/internal/fingerprint/args.go
    title: getDefaultStealthArgs - --test-type next to --no-sandbox
  - id: pool
    resource: /packages/cuttle/internal/serve/pool.go
    title: Stock prefs seeding, including browser.custom_chrome_frame on every persona
  - id: dockerfile
    resource: /ops/docker/Dockerfile
    title: openbox rc.xml - no decoration or border; rc-maximized.xml adds a maximize rule
  - id: detect
    resource: /packages/browser/benches/detect.py
    title: detect.py - seeds serve's prefs and forces --fingerprint-webrtc-ip
  - id: x11window
    resource: https://github.com/chromium/chromium/blob/9d414657c043ed805664bd3d0d9e3081ee3e13e2/ui/ozone/platform/x11/x11_window.cc
    title: x11_window.cc - AdjustSizeForDisplay shrinks a display-sized request by 1px
---

# Launch and X-server tells a headed container adds on top of the browser

A stealth binary can be exact and the container still leak. On the 154
release, four tells a page can read came from how the image runs X and how
the browser is launched. Each was invisible to gates that launch their own
browser.[^measure]

## Xvfb drops an uploaded keymap unless it runs with -noreset

An X server started without `-noreset` resets when its last client
disconnects, and a reset reloads the default keymap.[^xserver] Straight after
the X server comes up, `xkbcomp` uploading the persona keymap is often the
only client. The upload succeeds, `xkbcomp` exits 0, the server resets, and
the keymap is gone. IntlBackslash stayed `<`, which neither real persona
reports.[^measure][^realref] Run the X server with
`-noreset`.[^entrypoint] The default us/pc105 map already matches real
Chrome in 47 of 48 keys, so `setxkbmap -model pc105 -layout us` changes
nothing; only IntlBackslash (`<LSGT>`) needs a per-persona override.[^keymap]

With `-noreset` and the per-persona remap, all 48 `getLayoutMap()` keys equal
real Chrome 154, in plain Xvfb and in VNC mode. IntlBackslash reads `\` on
Windows and the section sign (U+00A7) on macOS.[^measure][^realref]

## --no-sandbox needs --test-type, or an infobar shows

Headed Chrome started with `--no-sandbox` shows the "unsupported command-line
flag: --no-sandbox" infobar. Chrome skips its startup infobars, the bad-flags
prompt included, only when `--test-type` is set or automation is
enabled.[^infobar] The infobar is visible to a person on the viewer. A page
reads it as 56px of extra window chrome: outerHeight - innerHeight was 147.
`--test-type` belongs next to `--no-sandbox` on every launch, not only in one
entrypoint mode.[^args] With it, chromeHeight reads 91 on Chrome's own frame and
87 on the system frame below, which is what real Chrome 154 reads maximized on
both macOS and Windows.[^measure][^realref]

## Chrome's Linux custom frame is 4px per side

Chrome's own Linux frame adds a 4px border per side, so outerWidth -
innerWidth reads 8 and outerHeight - innerHeight 91 on both personas. Real
Chrome 154 maximized reads 0 and 87 on macOS and on Windows alike (a restored
Windows window reads 15 wide from its invisible resize borders, but the launch
is maximized).[^measure][^realref] The pref `browser.custom_chrome_frame=false`
switches to the system frame, and cuttle seeds it on every persona.[^pool] The
system frame alone is not enough: openbox draws a 1px border that squeezes a
screen-wide window to innerWidth - 2, so the image's openbox config leaves the
browser window undecorated with no border.[^dockerfile] With both, the window
measures 0 and 87 on both personas, in plain and VNC mode.[^measure]

## A display-sized window request comes back 1px short

Chrome's X11 backend shrinks any window requested at exactly the display size
by 1px (`AdjustSizeForDisplay`), so a window manager does not mistake it for
legacy fullscreen.[^x11window] A window sized to the seed's screen then reads
innerWidth 1727 against availWidth 1728, where real maximized Chrome reads
them equal.[^entrypoint] When the framebuffer is sized to the seed's screen (VNC
mode with a known geometry), the entrypoint starts openbox with a config that
maximizes the browser window: a WM maximize is not Chrome's own request, so it
lands on the exact size and outranks a placement saved in the
profile.[^entrypoint][^dockerfile] The Selkies viewer captures a framebuffer
whose width is a multiple of 8 and would otherwise grow the X screen, which
stretches that maximized window past the seed's screen (1712 against a 1710
MacBook Air); the entrypoint pads the display and gives openbox the padding as
a right margin, so the window keeps the screen's exact width.[^entrypoint]

## Gates must measure the browser the daemon launches

Harness gates that start their own Chrome and profile miss all of the above.
They also miss the prefs the daemon seeds into a fresh profile
(canMakePayment basicCard, `<a ping>` link auditing, the hidden bookmark bar)
and its `--fingerprint-webrtc-ip`.[^measure] detect.py now seeds the prefs
`serve` writes and passes `--fingerprint-webrtc-ip` as the pool does, and the
keymap script is shared with the gates.[^detect][^keymap] The authoritative check
is still a daemon-level probe: start the image through its entrypoint, let
`cuttle serve` launch the browser, and attach the detector to serve's CDP
endpoint. That probe reads the launch tab, and a tab a driver opens through
the daemon can read differently
([a background tab reads no window chrome](/findings/background-tab-reads-no-window-chrome.md)).

[^measure]: Daemon-level measurements of the 154 image
[^realref]: Real-Chrome 154 baselines
[^xserver]: Xserver(1) - -noreset and server reset on last client disconnect
[^infobar]: infobar_utils.cc - startup infobars skipped under --test-type or automation
[^entrypoint]: Image entrypoint (X server start, -noreset, keymap load)
[^keymap]: Per-persona IntlBackslash keymap, shared by the entrypoint and the gates
[^args]: getDefaultStealthArgs - --test-type next to --no-sandbox
[^pool]: Stock prefs seeding, including browser.custom_chrome_frame on every persona
[^dockerfile]: openbox rc.xml - no decoration or border; rc-maximized.xml adds a maximize rule
[^detect]: detect.py - seeds serve's prefs and forces --fingerprint-webrtc-ip
[^x11window]: x11_window.cc - AdjustSizeForDisplay shrinks a display-sized request by 1px
