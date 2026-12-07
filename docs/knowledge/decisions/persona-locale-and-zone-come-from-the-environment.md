---
type: Decision
title: The persona's locale and time zone reach Chrome through its environment, not CDP
description: The daemon sets TZ, LANGUAGE and LANG from --fingerprint-timezone and --fingerprint-locale when it spawns Chrome, and no longer pins Emulation.setLocaleOverride, because on Linux the environment is the only input Chrome reads for its UI locale and libc zone, and it reaches every process, attached or not; Intl's default is now Chrome's matched UI locale (de-DE gives de, en-AU gives en-GB).
tags: [stealth, locale, timezone, cdp, persona, serve]
status: stable
stale_after: "2027-06-01T00:00:00+00:00"
generated: { by: claude-code/claude-opus-5-5, at: "2026-12-07T16:38:00+00:00" }
sources:
  - id: env
    resource: "/packages/cuttle/internal/serve/pool.go chromeEnv (commit feat(serve): set the persona locale through LANG/LANGUAGE, drop the CDP locale pin)"
    title: chromeEnv at spawn
  - id: measure
    resource: /docs/knowledge/findings/real-chrome-158-vs-ours-2026-12.md
    title: Real Chrome 158 vs our build - the CDP timezone and locale overrides
  - id: l10n
    resource: "Chromium 158.0.8127.107 ui/base/l10n/l10n_util.cc (GetCandidates reads LANGUAGE, LC_ALL, LC_MESSAGES, LANG under USE_GLIB; GetPreferredTag ignores --lang there; GetApplicationLocale sets the ICU default) and base/i18n/language_tag_matcher.cc (en-001 and en-CA match en-GB)"
    title: 158 locale resolution on Linux
  - id: collision
    resource: /docs/2608-18-improvements-issues-research/README.md
    title: Section 8b - the locale-override collision
---

# The persona's locale and zone come from Chrome's environment

**Decision.** `cuttle serve` sets `TZ`, `LANGUAGE=<locale>` and
`LANG=<ll_CC>.UTF-8` from the last `--fingerprint-timezone` and
`--fingerprint-locale` when it spawns Chrome. It no longer sends
`Emulation.setLocaleOverride`.[^env] The validate and bench launchers set the same
three variables.

**Why.** On Linux, Chrome 158 takes its UI locale only from `LANGUAGE`, `LC_ALL`,
`LC_MESSAGES` and `LANG`, ignores `--lang`, and makes the matched locale ICU's
default.[^l10n] Measured on our image, the environment moves both `Intl` and
`validationMessage`, the CDP override moves `Intl` only, and the CDP timezone
override leaves `document.lastModified` in the libc zone, which `TZ`
fixes.[^measure] The environment also reaches workers, out-of-process frames and
pages no client attaches to, and it ends the per-session claim collision the CDP
pin produced.[^collision]

**Consequence.** `Intl`'s default locale is Chrome's matched UI locale, not the
raw persona tag: a `de-DE` seed reports `de`, and `en-AU`, `en-CA`, `en-IE`,
`en-IN`, `en-NZ` and `en-ZA` seeds report `en-GB`.[^l10n] `navigator.language` is
unchanged. A baseline that recorded the old `Intl` values shows a diff.

[^env]: chromeEnv at spawn
[^measure]: Real Chrome 158 vs our build - the CDP timezone and locale overrides
[^l10n]: 158 locale resolution on Linux
[^collision]: Section 8b - the locale-override collision
