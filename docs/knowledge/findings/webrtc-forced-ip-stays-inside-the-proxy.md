---
type: Finding
title: Forced WebRTC exposes a local host candidate and keeps UDP on the host
description: With --fingerprint-webrtc-ip present, WebRTC exposes a .local host candidate, emits no public IP, and allows UDP only between live loopback sockets in the same execution context.
tags: [webrtc, proxy, dns, leak]
status: stable
generated: { by: codex/gpt-6, at: "2026-12-07T15:32:38Z" }
sources:
  - id: patch
    resource: /packages/browser/patches/0057-webrtc-fabricated-candidates.patch
    title: Patch 0057 - local-only WebRTC ICE
  - id: posture
    resource: /packages/browser/benches/posture.json
    title: Recorded WebRTC candidates and STUN listener packet counts
  - id: pool
    resource: /packages/cuttle/internal/serve/pool.go
    title: WebRTC flags and per-seed egress resolution
---

# Forced WebRTC exposes a local host candidate and keeps UDP on the host

A page that gathers ICE candidates with a STUN server sees a UDP host candidate
named `<uuid>.local`. The server receives zero Binding Requests and the page
gets zero server-reflexive (`srflx`) candidates. This costs the page its
WebRTC public IP, as when a network blocks outbound UDP. The earlier capture
explains the change. The silent listener counted four packets from each stock
Chrome reference and those gathers yielded only host candidates. With the old
patch the listener counted zero packets, yet both gathers also produced a
`srflx`.[^patch][^posture]

Two peer connections in one execution context share a random host name. Each
UDP socket binds to IPv4 loopback on its own port. The other connection can
resolve that name and port in memory and exchange ICE connectivity checks and
data there. The send path checks the numeric destination and the set of live
ports before passing a packet to the network service. Closing a socket or
receiving a socket error removes its port. A STUN listener on another local
port receives nothing. ICE-TCP and relay allocation are disabled, so forced
mode cannot connect to an off-host peer, including through TURN over TCP or
TLS.[^patch]

The presence of `--fingerprint-webrtc-ip` selects this behavior after the
WebRTC handling policy is applied. The browser does not parse the value.
The launcher still derives and passes an address on its existing launch
paths. A literal `auto` that reaches the renderer also enables forced
mode.[^patch][^pool]

WebRTC's system DNS lookups fail in forced mode. A proxied seed can also use
`--fingerprint-webrtc-no-local-dns` with `disable_non_proxied_udp` on its
own. In that configuration TURN over TCP or TLS can dial a hostname through
the proxy without a local DNS lookup.[^patch][^pool]

[^patch]: [Forced-mode ICE patch](../../../packages/browser/patches/0057-webrtc-fabricated-candidates.patch)
[^posture]: [Recorded candidate types and listener counts](../../../packages/browser/benches/posture.json)
[^pool]: [Seed launch and WebRTC flags](../../../packages/cuttle/internal/serve/pool.go)
