// Copyright 2026 Clark Labs Inc. SPDX-License-Identifier: BSD-3-Clause
//
// cuttle-stealth-chromium - seed-derived defaults.
//
// Many fingerprint vectors take a default value when their specific
// --fingerprint-* switch is absent. These defaults must be:
//   1. Deterministic - same --fingerprint=<seed> -> same values across runs
//   2. Coherent - defaults for related vectors must form a plausible
//      profile (a screen of 1920x1080 should pair with availHeight ~1032
//      on Windows, not 880).
//   3. Cross-platform safe - defaults for --fingerprint-platform=windows
//      pick a Windows GPU pool, not an Apple one.
//
// This file owns the deterministic mapping seed -> per-vector default.
// All consumers MUST go through these helpers; no one rolls their own
// hash-of-seed logic in a patch.
//
// Design: use SipHash (already available in BoringSSL under
// `third_party/boringssl/src/include/openssl/siphash.h`) to convert seed
// string + per-vector key string into a uint64_t, then map to the
// vector's value space.

#ifndef CHROME_COMMON_CUTTLE_SEED_H_
#define CHROME_COMMON_CUTTLE_SEED_H_

#include <cstdint>
#include <string>
#include <string_view>

namespace cuttle::seed {

enum class Persona { kNone, kWindows, kMacOS, kLinux };

// The persona named by --fingerprint-platform, memoized per process.
// kNone when the switch is absent or names no known persona.
Persona GetPersona();

// Internal switch through which patch #50 hands every renderer the browser's
// random draw when --fingerprint has no value, so all processes share a seed.
inline constexpr char kBrowserSeedSwitch[] = "cuttle-browser-seed";

// Returns the seed string set via --fingerprint, else the browser process's
// random draw (kBrowserSeedSwitch in a renderer).
std::string Get();

// Deterministic 64-bit hash of (seed, key). `key` is a per-vector
// constant chosen by the consumer (e.g. "hwc", "devmem", "screen.w").
uint64_t Hash(std::string_view key);

// Convenience: pick one element from a constant array deterministically.
template <typename T, size_t N>
const T& Pick(const T (&choices)[N], std::string_view key) {
  return choices[Hash(key) % N];
}

// --- Per-vector defaults (used when the specific switch is unset). ---

// navigator.hardwareConcurrency - one of {4, 6, 8, 12, 16}.
uint32_t HardwareConcurrency();

// navigator.deviceMemory: --fingerprint-device-memory, else one of
// {16.0, 32.0}. Patch #64 derives the persona heap limit from it.
double DeviceMemoryGB();

// screen.width x screen.height - one of a small list of common pairs:
//   1920x1080, 1536x864, 2560x1440, 1366x768, 1440x900
struct ScreenSize { uint32_t width; uint32_t height; };
ScreenSize Screen();

// Device pixel ratio for the persona, keyed by --fingerprint-platform:
// macos -> 2.0 (retina), windows/linux -> 1.0. Returns 0 when the switch is
// absent or unrecognized, meaning "no persona is active, use the real display's ratio".
// Every site that reports or selects on DPR must go through this so
// window.devicePixelRatio, @media (resolution) and srcset can never disagree.
double DevicePixelRatio();

// Taskbar height - Win=48, Mac=95, Linux=0, picked from
// --fingerprint-platform (or "windows" default).
uint32_t TaskbarHeight();

// Menu bar height on the macOS persona: the top band of TaskbarHeight() that
// macOS reserves (screen.availTop, and the y of a maximized window), 0 on every
// other persona. Keyed on the persona screen, which identifies the model.
uint32_t MenuBarHeight();

// navigator.connection defaults. Values are deterministic for the same
// --fingerprint seed and are shaped by --fingerprint-network-profile when set.
// rtt and downlink are raw estimates that callers pass through Blink's
// RoundRtt()/RoundMbps(); effective_type follows Chrome's rtt thresholds.
struct NetworkQuality {
  const char* connection_type;
  const char* effective_type;
  uint32_t rtt_msec;
  double downlink_mbps;
};
NetworkQuality Network();

// An opt-out switch is enabled unless its value is "0" or ASCII "false"
// (case-insensitive).
bool OptOutSwitchEnabled(std::string_view name);

// Whether canvas/WebGL/audio noise is enabled (default true). False if
// --fingerprint-noise=false explicitly.
bool NoiseEnabled();

// --fingerprint-brand-version when it is a well-formed Chrome version (a bare
// major, or major.minor.build.patch) with a major of 1..999, else "". Every UA
// surface reads the switch through here, so a malformed value falls back to the
// binary's own version everywhere instead of differently per consumer.
std::string BrandVersion();

}  // namespace cuttle::seed

#endif  // CHROME_COMMON_CUTTLE_SEED_H_
