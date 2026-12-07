---
type: Finding
title: Stealth-Chromium peer survey, December 2026 - who moved since September
description: Re-survey on 2026-12-07 of the peers in the September survey plus new ones - two BSD-3 patch series already on 158 (Fury, Chromaphore), clearcote's open series on 151, apostate stopped at 155, ChromiumFish at 151, fingerprint-chromium at 150, clark still on 148, CloakBrowser shipping a closed 158 build - and the detector changes that matter to us (botstop lists every signal since v12, rebrowser added a popup-blocking test).
tags: [stealth, survey, peers, detectors, chrome-158]
status: stable
stale_after: "2027-03-01T00:00:00+00:00"
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T16:40:00+00:00" }
sources:
  - id: survey
    resource: "Research session on 2026-12-07 (session record): one subagent each for CloakBrowser, open-source peers, upstream Chromium 157/158, public detectors, open cuttle issues and past sessions"
    title: 2026-12-07 survey
  - id: cloak
    resource: https://github.com/CloakHQ/CloakBrowser
    title: CloakBrowser - wrappers MIT, C++ patches proprietary
  - id: clearcote
    resource: https://github.com/clearcotelabs/clearcote-browser
    title: clearcote open series (BSD-3)
  - id: botstop
    resource: https://incolumitas.com/2026/11/10/the-machine-behind-the-browser
    title: botstop.io v12 write-up - every signal listed, with field false-positive rates
  - id: rebrowser
    resource: https://github.com/rebrowser/rebrowser-bot-detector
    title: rebrowser-bot-detector
  - id: ug4080
    resource: https://github.com/ungoogled-software/ungoogled-chromium/issues/4080
    title: ungoogled-chromium #4080 - canvas noise wraps near-white channels
---

# Stealth-Chromium peer survey, December 2026

Follows [the September survey](/findings/stealth-chromium-peer-survey-2026-09.md);
re-run it rather than trusting it after `stale_after`.

## Peers

- Two new open series are already on 158 and portable with the notice kept:
  Fury (BSD-3, 48 patches on 158.0.8127.89, each with its own verify script)
  and Chromaphore (BSD-3, 62 patches on 158.0.8127.36, aimed at a Linux build
  passing as Windows). Fury's coverage-only, absolute-coordinate canvas noise
  is the strongest candidate design for our next noise rewrite.[^survey]
- clearcote's open series moved to 151 with 26 new BSD-3 patches.[^clearcote]
  apostate stopped at 155, ChromiumFish at 151, fingerprint-chromium at 150;
  clark changed only packaging and stays on 148.[^survey]
- CloakBrowser ships a closed 158 build (patch count 87 to 108 since
  September) and remains an idea source only. Its user reports show the binary
  is ungoogled-based, so its "stock Chrome behaviour restored" items (built-in
  AI, payments, popup blocking) name gaps every ungoogled build inherits.[^cloak]
- ungoogled-chromium #4080 reports the near-white wrap in its own canvas
  noise, the same bug our 0055 carried until the 158 port.[^ug4080]

## Detectors

- botstop.io lists every signal with its value since v12 (2026-11) and added
  hardware side channels on 2026-10-30, including a shader-timing probe no
  browser patch can satisfy on a GPU-less host.[^botstop]
- rebrowser-bot-detector added a popup-blocking test (2026-10-19) that a
  launch with `--disable-popup-blocking` fails.[^rebrowser]
- CreepJS, FingerprintJS, BotD and brotector had no relevant change.[^survey]

[^survey]: 2026-12-07 survey
[^cloak]: CloakBrowser - wrappers MIT, C++ patches proprietary
[^clearcote]: clearcote open series (BSD-3)
[^botstop]: botstop.io v12 write-up
[^rebrowser]: rebrowser-bot-detector
[^ug4080]: ungoogled-chromium #4080
