---
type: Finding
title: A background tab under focus emulation reads no window chrome
description: With the focus emulation cuttle pins on every page a driver attaches, a tab that is not its window's active tab reads outerWidth/outerHeight equal to innerWidth/innerHeight, a window with no tab strip or toolbar, which bot detectors flag; a Target.createTarget with focus:false puts a driver's tab there from birth, so the CDP proxy forwards createTarget as sent, Chrome opens the tab in front, and the daemon raises the front seed's window again afterwards.
tags: [stealth, cdp, window, tabs, focus-emulation, seeds, gates]
status: stable
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T17:17:15+00:00" }
sources:
  - id: measure
    resource: "Measurement on 2026-12-07: cuttle 0.17.16 with stealth Chromium 156.0.8078.47, a remote deployment on the Windows persona and local containers on the macOS persona, headed under Xvfb with the viewer on; outerWidth/outerHeight and innerWidth/innerHeight over CDP in the launch tab, in tabs from Target.createTarget through the daemon with each focus/background setting, in a Playwright newPage, and in a tab sent to the background, with one seed and two, before and after the fix"
    title: Window chrome of driver-opened and background tabs
  - id: targethandler
    resource: https://github.com/chromium/chromium/blob/156.0.8078.47/chrome/browser/devtools/protocol/target_handler.cc
    title: target_handler.cc - focus:false or background:true makes a NEW_BACKGROUND_TAB (lines 46-52, 125-127)
  - id: emulation
    resource: https://github.com/chromium/chromium/blob/156.0.8078.47/content/browser/devtools/protocol/emulation_handler.cc
    title: emulation_handler.cc - focus emulation adds a capturer with stay_hidden=false (lines 1042-1058)
  - id: rwhi
    resource: https://github.com/chromium/chromium/blob/156.0.8078.47/content/browser/renderer_host/render_widget_host_impl.cc
    title: render_widget_host_impl.cc - SendScreenRects skips only hidden widgets (lines 705-741), WasShown resends (line 984)
  - id: wsproxy
    resource: /packages/cuttle/internal/serve/wsproxy.go
    title: CDP proxy - focus emulation pin (pinPage) and newTabReplies
  - id: raise
    resource: /packages/cuttle/internal/serve/auth.go
    title: restoreFrontSeed - raising the front seed's window again
  - id: gate
    resource: /packages/browser/validate/daemon-gate.py
    title: daemon-gate session mode - window of a tab a driver opens
---

# A background tab under focus emulation reads no window chrome

Every tab an agent opened read `outerHeight == innerHeight` and
`outerWidth == innerWidth`: on a 1920x1080 Windows persona 1920x945 outer and
inner, where a maximized window reads 1920x1032 outer, 87px of tab strip and
toolbar above the page. Real desktop Chrome never reads equal outer and inner
heights, and a live detector flagged it as missing window chrome. The same
tab read 1920x1032 outer as soon as it was brought to the front.[^measure]

## Why a background tab reads it

The CDP proxy pins `Emulation.setFocusEmulationEnabled` on every page a driver
attaches, so a tab that is not in front keeps rendering. Chrome implements it
as a capturer with `stay_hidden=false`, so the background tab's widget is not
hidden and the page reads `visibilityState` visible.[^emulation][^wsproxy]
Chrome sends a widget its screen rects whenever it is not hidden, and skips
only hidden ones.[^rwhi] A tab behind the active one therefore still gets
rects, and the window rect it gets equals its own viewport: outer size equal
to inner size, as if the tab's view had no window around it.[^measure]
`screenX`/`screenY` are unaffected, since the stealth binary reports the
maximized position itself.

It is not about how the tab was created. The launch tab read 87px of chrome
while in front, 0 as soon as another tab came in front of it, and 87 again
once it was active.[^measure] Without focus emulation a background tab is
hidden, gets no rects and keeps the last ones it had.[^rwhi]

## A focus:false create puts the tab there from birth

Chrome reads `focus: false` on `Target.createTarget`, like `background: true`,
as a `NEW_BACKGROUND_TAB` that leaves the window alone.[^targethandler] A
proxy that adds `focus: false`, so that one seed's new tab cannot raise its
window over another seed's on the shared display, opens every driver tab
behind the launch tab: Playwright's `newPage`, so every MCP session's own tab
and every `cuttle pw tab-new`. Measured through such a proxy, the tab reads
0px of chrome, 87 with `focus: true` or `background: false`, and 87 once it is
brought to the front.[^measure]

## What cuttle does about it

The proxy forwards `createTarget` as the driver sent it. Chrome opens the
tab in front, the page reads 87px of chrome, and the screen, available area
and maximized window are unchanged.[^measure][^wsproxy] Opening in front also
activates and raises that seed's window, so once Chrome has answered, the
daemon raises the front seed (the one a viewer link was last redeemed for, or
main) again, unless the new tab was in that seed.[^raise] With two seeds the
other seed's window stays in front for 20-27ms, and its new tab keeps its
87px after main comes back over it.[^measure]

Within one seed, a driver's new tab covers the tab a person is looking
at in the viewer, as Chrome's own default does. A driver that asks for
`background: true` or `focus: false` still gets it, with the tell.

A tab that a driver keeps driving after another tab came in front of it still
reads no chrome until it is active again. Closing that gap would take a browser
change that sends no rects to a tab outside its window, not a daemon one.

## Gates

The launch tab is always in front, so a gate that reads only the launch tab
never sees this. The daemon gate's session mode also opens a tab through the
daemon with a bare `createTarget`, as Playwright does, and requires that tab
to read the launch tab's window.[^gate]

[^measure]: Window chrome of driver-opened and background tabs
[^targethandler]: target_handler.cc - focus:false or background:true makes a NEW_BACKGROUND_TAB
[^emulation]: emulation_handler.cc - focus emulation adds a capturer with stay_hidden=false
[^rwhi]: render_widget_host_impl.cc - SendScreenRects skips only hidden widgets, WasShown resends
[^wsproxy]: CDP proxy - focus emulation pin (pinPage) and newTabReplies
[^raise]: restoreFrontSeed - raising the front seed's window again
[^gate]: daemon-gate session mode - window of a tab a driver opens
