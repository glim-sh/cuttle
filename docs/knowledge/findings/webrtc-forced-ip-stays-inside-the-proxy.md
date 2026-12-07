---
type: Finding
title: Forced WebRTC gathers a loopback host candidate and supports TURN over TCP or TLS
description: Forced ICE confines host UDP to loopback and gathers no server-reflexive candidate. A reachable TURN server over TCP or TLS can add a relay candidate through the configured proxy.
tags: [webrtc, proxy, dns, leak]
status: stable
generated: { by: codex/gpt-6, at: "2026-12-07T15:46:33Z" }
sources:
  - id: patch
    resource: /packages/browser/patches/0057-webrtc-fabricated-candidates.patch
    title: Patch 0057 - forced ICE gathering and local UDP send gate
  - id: turn
    resource: https://webrtc.googlesource.com/src/+/fb1c41a93d92d4188f068f437d80ef2c4b50c3a9/p2p/base/turn_port.cc
    title: TURN hostname fallback and relay candidate construction
  - id: proxy
    resource: https://chromium.googlesource.com/chromium/src/+/158.0.8127.107/services/network/proxy_resolving_client_socket.cc
    title: Chromium proxy selection and tunneling for TCP clients
  - id: posture
    resource: /packages/browser/benches/posture.json
    title: Recorded WebRTC candidates and STUN listener packet counts
  - id: pool
    resource: /packages/cuttle/internal/serve/pool.go
    title: WebRTC flags and per-seed egress resolution
---

# Forced WebRTC gathers a loopback host candidate and supports TURN over TCP or TLS

With default ICE gathering and only a STUN server configured, a page sees a UDP
host candidate named `<uuid>.local`. The STUN server receives no Binding
Requests, and the page gathers no server-reflexive (`srflx`) candidate. In the
earlier capture, the silent listener counted four packets from each stock
Chrome reference and those gathers yielded only host candidates. With the old
patch the listener counted zero packets, yet both gathers also produced a
`srflx`.[^patch][^posture]

Two peer connections in one execution context share a random host name. Each
UDP socket binds to IPv4 loopback on its own port. The other connection can
resolve that name and port in memory and exchange ICE connectivity checks and
data there. The send path checks the numeric destination and the set of live
ports before passing a packet to the network service. Closing a socket or
receiving a socket error removes its port. A STUN listener on another local
port receives nothing. ICE-TCP and TURN over UDP are disabled.[^patch]

A successful allocation with `turn:host:port?transport=tcp` or `turns:host:port`
adds a `relay` candidate at the address allocated by the TURN server. Its ICE
protocol is `udp`, and its `relayProtocol` is `tcp` or `tls` for the
browser-to-server hop. Under ordinary gathering its related address can
contain the mapped address seen by the TURN server (the proxy exit on a
proxied route). The relay can carry off-host media or data. Without a usable
TCP/TLS TURN server, only the loopback host path is available. Under
`iceTransportPolicy: "relay"` the page sees only successful relay allocations,
so without one it gathers no candidates.[^patch][^turn]

The presence of `--fingerprint-webrtc-ip` selects this behavior after the
WebRTC handling policy is applied. The browser does not parse the value.
The launcher still derives and passes an address on its existing launch
paths. A literal `auto` that reaches the renderer also enables forced
mode.[^patch][^pool]

In forced mode, WebRTC resolves only its own live loopback names in memory.
For a TURN hostname, the failed lookup passes the original name to Chromium's
proxy-resolving TCP client. An HTTP CONNECT or SOCKS5 proxy selected for that
destination resolves the name and dials the server. Chromium honors its usual
proxy rules, including a direct route when configured or bypassed. The
separate `--fingerprint-webrtc-no-local-dns` switch also fails WebRTC's own
lookups on a proxied seed using `disable_non_proxied_udp`.[^patch][^turn][^proxy][^pool]

[^patch]: [Forced-mode ICE patch](../../../packages/browser/patches/0057-webrtc-fabricated-candidates.patch)
[^posture]: [Recorded candidate types and listener counts](../../../packages/browser/benches/posture.json)
[^pool]: [Seed launch and WebRTC flags](../../../packages/cuttle/internal/serve/pool.go)
[^turn]: [WebRTC TURN port](https://webrtc.googlesource.com/src/+/fb1c41a93d92d4188f068f437d80ef2c4b50c3a9/p2p/base/turn_port.cc)
[^proxy]: [Chromium proxy-resolving client socket](https://chromium.googlesource.com/chromium/src/+/158.0.8127.107/services/network/proxy_resolving_client_socket.cc)
