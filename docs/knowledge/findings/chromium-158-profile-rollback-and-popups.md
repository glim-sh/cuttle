---
type: Finding
title: A Chromium 158 profile still opens on 156, and driver evaluate clicks still open popups
description: Measured on both personas against cuttle 0.17.16 (Chromium 156) - a profile 156 wrote keeps its cookies and localStorage after `up --recreate` onto Chromium 158 and still opens on 156 afterwards, so rolling the image back needs no profile restore; and with --disable-popup-blocking no longer passed, window.open from a driver's click or from a click run through Playwright's evaluate still opens a popup, because Playwright evaluates with a user gesture, so only a popup a page opens with no gesture is blocked.
tags: [profile, upgrade, rollback, popups, playwright, release]
status: stable
stale_after: "2027-03-01T00:00:00+00:00"
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T23:05:00+00:00" }
sources:
  - id: measure
    resource: "Measurement on 2026-12-07: cuttle 0.17.16 and the 0.18.0 release candidate (main fb38ea7) started with `cuttle up` on an arm64 host (macOS persona) and an amd64 host (Windows persona); a cookie and a localStorage marker written on 0.17.16, read after `up --recreate` onto the candidate, then read again with a second marker after recreating back onto 0.17.16; window.open from page.click and from page.evaluate(() => button.click()) on the candidate"
  - id: args
    resource: /packages/cuttle/internal/fingerprint/args.go
    title: baseChromeArgs - no --disable-popup-blocking since the Chromium 158 release
  - id: pw
    resource: https://github.com/microsoft/playwright/blob/main/packages/playwright-core/src/server/chromium/crExecutionContext.ts
    title: Playwright's Chromium evaluate calls Runtime.callFunctionOn with userGesture true
  - id: shot
    resource: https://github.com/glim-sh/cuttle/issues/193
    title: pw screenshot times out behind a page-opened popup
---

# Profile upgrade and rollback

A persistent profile that 0.17.16 (Chromium 156) wrote came up on Chromium 158
with its cookie and localStorage markers intact, and the same profile, now
written by 158, came up again on 0.17.16 with both markers and a marker added
under 158.[^measure] So a 156 to 158 rollback is an image change only: no
profile backup or restore is needed for it. This holds for this version pair;
re-measure it on the next Chromium bump, which may migrate the profile further.

# Popups after --disable-popup-blocking

cuttle stopped passing `--disable-popup-blocking` so that a page can see a
gesture-less `window.open` blocked, as in stock Chrome.[^args] What still opens
a popup:

- a driver's click (`page.click`, `cuttle pw click`, the MCP click tool), which
  is a real input event;
- a click run through Playwright's evaluate (`page.evaluate`, `cuttle pw eval`,
  and by inference the MCP evaluate tool, which uses it too), because
  Playwright evaluates with `userGesture: true`.[^pw]

Both were measured on both personas on Chromium 158.[^measure] A popup a page
opens with no gesture behind it at all, on a timer or on load, is blocked, as
stock Chrome blocks it.[^args] Agents that open sign-in popups by clicking
through evaluate keep working.

A popup the page opens comes to the front, and `cuttle pw screenshot` of the
opener then times out on 156 and 158 alike.[^shot]

[^measure]: Measurement on 2026-12-07, both personas
[^args]: /packages/cuttle/internal/fingerprint/args.go
[^pw]: Playwright crExecutionContext.ts
[^shot]: glim-sh/cuttle#193
