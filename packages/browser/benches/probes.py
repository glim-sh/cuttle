# SPDX: MIT
"""Behavioural probes shared by realref.py (real Chrome) and detect.py (ours).

One definition, run on both sides, so every value in posture.json compares like
with like. Dependency-free on purpose: the Windows reference box runs realref.py
with a bare Python and must not need anything installed.

A probe is one PROBES entry: the source of an async JS function whose resolved
value is JSON-serialisable. `run(conn)` serves three origins on 127.0.0.1
(a secure context, so the gated APIs are live): the probe page on A, B for its
cross-origin requests and C for client hints. It navigates to A and evaluates
every probe there. `conn` is either script's CDP client; only `cmd(method,
params)` and `eval(expr, await_promise)` are used.

Nothing identifying is recorded: ports are rewritten to the origin labels A and
B, WebRTC addresses are reduced to a class unless they are documentation
addresses (which is what the smoke passes as a fake exit IP), and realref.py
writes the reference host's time zone as <host-zone> (detect.py's is the
persona's). Both scripts pass what they read off detector pages through `scrub`
for the same reason.
"""
from __future__ import annotations

import json
import re
import socket
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PROBE_TIMEOUT_MS = 25000  # under detect.py's 30s socket timeout

PROBES: dict[str, str] = {}

PROBES["canvas"] = r"""async () => {
  const h = d => { let v = 0x811c9dc5; for (let i = 0; i < d.length; i++) { v ^= typeof d === 'string' ? d.charCodeAt(i) : d[i]; v = Math.imul(v, 16777619) >>> 0; } return v.toString(16); };
  const TEXT = 'Cwm fjordbank glyphs vext quiz';
  const draw = c => { c.width = 220; c.height = 60; const x = c.getContext('2d'); x.textBaseline = 'top'; x.font = '18px Arial'; x.fillStyle = '#f60'; x.fillRect(10, 10, 100, 30); x.fillStyle = '#069'; x.fillText(TEXT, 4, 20); x.strokeStyle = 'rgba(102,204,0,0.7)'; x.beginPath(); x.arc(170, 30, 20, 0, Math.PI * 2); x.stroke(); return x; };
  const c = document.createElement('canvas'); const x = draw(c);
  const urls = [c.toDataURL(), c.toDataURL(), c.toDataURL()].map(h);
  const imgs = [0, 1, 2].map(() => h(x.getImageData(0, 0, c.width, c.height).data));
  const mt = () => { const m = x.measureText(TEXT); return [m.width, m.actualBoundingBoxLeft, m.actualBoundingBoxRight, m.actualBoundingBoxAscent, m.actualBoundingBoxDescent, m.fontBoundingBoxAscent, m.fontBoundingBoxDescent]; };
  const m1 = mt(), m2 = mt();
  // CreepJS's two lie triggers, in its context state: a fresh default-font context.
  const c2 = document.createElement('canvas'); c2.width = c2.height = 2; const x2 = c2.getContext('2d');
  const e = x2.measureText('');
  const empty = [e.actualBoundingBoxAscent, e.actualBoundingBoxDescent, e.actualBoundingBoxLeft, e.actualBoundingBoxRight, e.fontBoundingBoxAscent, e.fontBoundingBoxDescent];
  x2.fillStyle = '#000'; x2.fillRect(0, 0, 2, 2); x2.fillStyle = '#fff'; x2.fillRect(2, 2, 1, 1);
  x2.beginPath(); x2.arc(0, 0, 2, 0, 1, true); x2.closePath(); x2.fill();
  const lowEntropy = x2.getImageData(0, 0, 2, 2).data.join('');
  const c8 = document.createElement('canvas'); c8.width = c8.height = 8; const x8 = c8.getContext('2d');
  x8.fillStyle = '#08f'; x8.fillRect(0, 0, 8, 8); x8.clearRect(0, 0, 8, 8);
  const cleared = Math.max(...x8.getImageData(0, 0, 8, 8).data);
  const asUrl = b => new Promise(r => { const f = new FileReader(); f.onload = () => r(f.result); f.readAsDataURL(b); });
  const blob = await asUrl(await new Promise(r => c.toBlob(r, 'image/png')));
  const oc = new OffscreenCanvas(220, 60); draw(oc);
  const off = await asUrl(await oc.convertToBlob({type: 'image/png'}));
  const d = document.createElement('div');
  d.style.cssText = 'position:absolute;left:0;top:0;width:100px;height:100px;transform:rotate(45deg)';
  document.body.appendChild(d); const r = d.getClientRects()[0]; d.remove();
  return {
    toDataURL: urls[0], getImageData: imgs[0], measureTextWidth: m1[0],
    stable: {toDataURL: new Set(urls).size === 1, getImageData: new Set(imgs).size === 1, measureText: m1.join() === m2.join()},
    clearRectMax: cleared,
    emptyMeasureIntegers: empty.every(v => Number.isInteger(v || 0)), emptyMeasure: empty, lowEntropyImageData: lowEntropy,
    toBlobMatches: h(blob) === urls[0], convertToBlobHash: h(off), convertToBlobMatchesToBlob: off === blob,
    rotatedRect: [r.x, r.y, r.width, r.height],
  };
}"""

PROBES["shader"] = r"""async () => {
  const gl = document.createElement('canvas').getContext('webgl');
  if (!gl) return {error: 'no webgl'};
  const ext = gl.getExtension('WEBGL_debug_shaders');
  const out = {ext: !!ext};
  if (ext) {
    const dialect = s => /metal_stdlib|metal::|\[\[position\]\]/.test(s) ? 'msl'
      : /float4|SV_Position|: POSITION|static float/.test(s) ? 'hlsl'
      : /#version|gl_Position/.test(s) ? 'glsl' : (s ? 'other' : 'empty');
    const src = {
      vertex: [gl.VERTEX_SHADER, 'attribute vec4 p; varying vec2 v; void main() { v = p.xy; gl_Position = p; }'],
      fragment: [gl.FRAGMENT_SHADER, 'precision mediump float; varying vec2 v; uniform float t; void main() { gl_FragColor = vec4(v, sin(t), 1.0); }'],
    };
    for (const [k, [type, code]] of Object.entries(src)) {
      const s = gl.createShader(type); gl.shaderSource(s, code); gl.compileShader(s);
      const t = ext.getTranslatedShaderSource(s) || '';
      out[k] = {dialect: dialect(t), len: t.length, head: t.slice(0, 200)};
    }
  }
  const lose = gl.getExtension('WEBGL_lose_context'); if (lose) lose.loseContext();
  return out;
}"""

PROBES["webgl_caps"] = r"""async () => {
  const P1 = ['VERSION', 'SHADING_LANGUAGE_VERSION', 'VENDOR', 'RENDERER',
    'MAX_TEXTURE_SIZE', 'MAX_CUBE_MAP_TEXTURE_SIZE', 'MAX_RENDERBUFFER_SIZE', 'MAX_VIEWPORT_DIMS',
    'MAX_VERTEX_ATTRIBS', 'MAX_VERTEX_UNIFORM_VECTORS', 'MAX_VARYING_VECTORS', 'MAX_FRAGMENT_UNIFORM_VECTORS',
    'MAX_TEXTURE_IMAGE_UNITS', 'MAX_VERTEX_TEXTURE_IMAGE_UNITS', 'MAX_COMBINED_TEXTURE_IMAGE_UNITS',
    'ALIASED_LINE_WIDTH_RANGE', 'ALIASED_POINT_SIZE_RANGE', 'RED_BITS', 'GREEN_BITS', 'BLUE_BITS',
    'ALPHA_BITS', 'DEPTH_BITS', 'STENCIL_BITS', 'SUBPIXEL_BITS', 'SAMPLES', 'SAMPLE_BUFFERS'];
  const P2 = P1.concat(['MAX_3D_TEXTURE_SIZE', 'MAX_ARRAY_TEXTURE_LAYERS', 'MAX_COLOR_ATTACHMENTS',
    'MAX_DRAW_BUFFERS', 'MAX_ELEMENT_INDEX', 'MAX_ELEMENTS_INDICES', 'MAX_ELEMENTS_VERTICES',
    'MAX_FRAGMENT_INPUT_COMPONENTS', 'MAX_FRAGMENT_UNIFORM_BLOCKS', 'MAX_FRAGMENT_UNIFORM_COMPONENTS',
    'MAX_PROGRAM_TEXEL_OFFSET', 'MIN_PROGRAM_TEXEL_OFFSET', 'MAX_SAMPLES', 'MAX_SERVER_WAIT_TIMEOUT',
    'MAX_TEXTURE_LOD_BIAS', 'MAX_TRANSFORM_FEEDBACK_INTERLEAVED_COMPONENTS',
    'MAX_TRANSFORM_FEEDBACK_SEPARATE_ATTRIBS', 'MAX_TRANSFORM_FEEDBACK_SEPARATE_COMPONENTS',
    'MAX_UNIFORM_BLOCK_SIZE', 'MAX_UNIFORM_BUFFER_BINDINGS', 'MAX_VARYING_COMPONENTS',
    'MAX_VERTEX_OUTPUT_COMPONENTS', 'MAX_VERTEX_UNIFORM_BLOCKS', 'MAX_VERTEX_UNIFORM_COMPONENTS',
    'MAX_COMBINED_UNIFORM_BLOCKS', 'MAX_COMBINED_FRAGMENT_UNIFORM_COMPONENTS',
    'MAX_COMBINED_VERTEX_UNIFORM_COMPONENTS', 'UNIFORM_BUFFER_OFFSET_ALIGNMENT', 'MAX_CLIENT_WAIT_TIMEOUT_WEBGL']);
  const AGREE = ['WEBGL_compressed_texture_astc', 'WEBGL_compressed_texture_etc',
    'WEBGL_compressed_texture_etc1', 'WEBGL_compressed_texture_pvrtc',
    'EXT_color_buffer_float', 'WEBGL_debug_shaders', 'OES_texture_float'];
  const val = v => (v && typeof v === 'object' && 'length' in v) ? Array.from(v) : v;
  const one = (kind, names) => {
    const gl = document.createElement('canvas').getContext(kind);
    if (!gl) return null;
    const params = {};
    for (const n of names) if (gl[n] !== undefined) params[n] = val(gl.getParameter(gl[n]));
    const dbg = gl.getExtension('WEBGL_debug_renderer_info');
    if (dbg) { params.UNMASKED_VENDOR_WEBGL = gl.getParameter(dbg.UNMASKED_VENDOR_WEBGL); params.UNMASKED_RENDERER_WEBGL = gl.getParameter(dbg.UNMASKED_RENDERER_WEBGL); }
    const an = gl.getExtension('EXT_texture_filter_anisotropic');
    if (an) params.MAX_TEXTURE_MAX_ANISOTROPY_EXT = gl.getParameter(an.MAX_TEXTURE_MAX_ANISOTROPY_EXT);
    const db = kind === 'webgl' && gl.getExtension('WEBGL_draw_buffers');
    if (db) { params.MAX_DRAW_BUFFERS_WEBGL = gl.getParameter(db.MAX_DRAW_BUFFERS_WEBGL); params.MAX_COLOR_ATTACHMENTS_WEBGL = gl.getParameter(db.MAX_COLOR_ATTACHMENTS_WEBGL); }
    const precision = {};
    for (const s of ['VERTEX_SHADER', 'FRAGMENT_SHADER'])
      for (const p of ['LOW_FLOAT', 'MEDIUM_FLOAT', 'HIGH_FLOAT', 'LOW_INT', 'MEDIUM_INT', 'HIGH_INT']) {
        const f = gl.getShaderPrecisionFormat(gl[s], gl[p]);
        precision[s + '.' + p] = f && [f.rangeMin, f.rangeMax, f.precision];
      }
    const extensions = (gl.getSupportedExtensions() || []).slice().sort();
    // Patch 0016 hides by name: a hidden extension must not be gettable either.
    const extAgree = AGREE.every(n => (gl.getExtension(n) !== null) === extensions.includes(n));
    const out = {params, precision, extensions, extAgree, attributes: gl.getContextAttributes()};
    const lose = gl.getExtension('WEBGL_lose_context'); if (lose) lose.loseContext();
    return out;
  };
  return {webgl: one('webgl', P1), webgl2: one('webgl2', P2)};
}"""

# deviceandbrowserinfo's hasInconsistentWebGLShaderLang: the dialect of
# WEBGL_debug_shaders' translation must match the backend the renderer string
# claims (Metal -> MSL, Direct3D -> HLSL). Patch 0059 answers the first shader;
# the second is one it does not know, which keeps the backend translation.
PROBES["shader_lang"] = r"""async () => {
  // deviceandbrowserinfo's classifier, verbatim.
  const lang = v => /register\(b\d+\)|cbuffer|dx_ViewAdjust/i.test(v) ? 'hlsl'
    : /metal_stdlib|\[\[stage_in\]\]|\[\[buffer\(/i.test(v) ? 'msl'
    : (/#version\s+\d/i.test(v) || /\bgl_Position\b|\battribute\b|\bvarying\b|\bgl_FragColor\b/.test(v))
      ? 'glsl' : 'unknown';
  const backend = r => /Metal/i.test(r) ? 'msl' : /Direct3D|D3D1[01]/i.test(r) ? 'hlsl' : /OpenGL/i.test(r) ? 'glsl' : null;
  const one = kind => {
    const gl = document.createElement('canvas').getContext(kind);
    if (!gl) return null;
    const ri = gl.getExtension('WEBGL_debug_renderer_info');
    const expected = backend(gl.getParameter(ri ? ri.UNMASKED_RENDERER_WEBGL : gl.RENDERER));
    const dbg = gl.getExtension('WEBGL_debug_shaders');
    let out = {ext: !!dbg, expected};
    if (dbg) {
      const tr = code => { const s = gl.createShader(gl.VERTEX_SHADER); gl.shaderSource(s, code); gl.compileShader(s); return dbg.getTranslatedShaderSource(s) || ''; };
      const v = tr('attribute vec4 p;void main(){gl_Position=p;}');
      const other = tr('attribute vec4 q;void main(){gl_Position=q*2.0;}');
      out = {...out, lang: lang(v), inconsistent: expected !== null && lang(v) !== expected,
        len: v.length, head: v.slice(0, 120), otherLang: lang(other), otherLen: other.length};
    }
    const lose = gl.getExtension('WEBGL_lose_context'); if (lose) lose.loseContext();
    return out;
  };
  return {webgl: one('webgl'), webgl2: one('webgl2')};
}"""

# forcedFallback: real Chrome on a GPU machine has no CPU adapter to hand out
# (null); patch 0060 keeps SwiftShader's from answering under a persona.
PROBES["webgpu"] = r"""async () => {
  if (!navigator.gpu) return {gpu: false};
  const request = opts => Promise.race([navigator.gpu.requestAdapter(opts), new Promise(r => setTimeout(() => r('timeout'), 8000))]);
  const info = a => { const i = a.info || {};
    return {isFallbackAdapter: i.isFallbackAdapter ?? a.isFallbackAdapter ?? null,
      info: {vendor: i.vendor, architecture: i.architecture, device: i.device, description: i.description,
        subgroupMinSize: i.subgroupMinSize, subgroupMaxSize: i.subgroupMaxSize}}; };
  const a = await request();
  const fb = await request({forceFallbackAdapter: true});
  const base = {gpu: true, preferredCanvasFormat: navigator.gpu.getPreferredCanvasFormat(),
    wgslLanguageFeatures: [...(navigator.gpu.wgslLanguageFeatures || [])].sort(),
    forcedFallback: fb === 'timeout' || !fb ? fb || null : info(fb)};
  if (a === 'timeout' || !a) return {...base, adapter: a || null};
  const limits = {}; for (const k in a.limits) limits[k] = a.limits[k];
  return {...base, adapter: {...info(a), features: [...a.features].sort(), limits}};
}"""

PROBES["webrtc"] = r"""async () => {
  const P = window.__probe;
  const cls = a => {
    if (!a) return a;
    if (a.endsWith('.local')) return 'mdns';
    if (a === '0.0.0.0' || /^(203\.0\.113|198\.51\.100|192\.0\.2)\./.test(a)) return a;
    if (a.includes(':')) return /^(fe80|fc|fd|::1)/i.test(a) ? 'ipv6-private' : 'ipv6-public';
    return /^(10\.|127\.|169\.254\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.)/.test(a) ? 'ipv4-private' : 'ipv4-public';
  };
  const gather = async (servers, ms) => {
    const pc = new RTCPeerConnection({iceServers: servers}); const c = [];
    pc.onicecandidate = e => e.candidate && e.candidate.candidate && c.push(e.candidate.candidate);
    pc.createDataChannel('p'); await pc.setLocalDescription(await pc.createOffer());
    await new Promise(r => { const t = setTimeout(r, ms); pc.onicegatheringstatechange = () => { if (pc.iceGatheringState === 'complete') { clearTimeout(t); r(); } }; });
    const state = pc.iceGatheringState; pc.close();
    return {state, candidates: c.map(s => { const f = s.split(' '); const ra = f.indexOf('raddr');
      return {type: f[7], protocol: f[2], address: cls(f[4]), raddr: ra > 0 ? cls(f[ra + 1]) : null, rport: ra > 0 ? f[ra + 3] : null}; })};
  };
  const stun = await gather([{urls: 'stun:stun.l.google.com:19302'}], 6000);
  const local = await gather([{urls: `stun:${P.udpHost}:${P.udpPort}`}], 3000);
  await new Promise(r => setTimeout(r, 500));
  const udp = (await (await fetch('/udp', {cache: 'no-store'})).json()).packets;
  return {...stun, types: [...new Set(stun.candidates.map(c => c.type))].sort(),
    hostIsMdns: stun.candidates.filter(c => c.type === 'host').every(c => c.address === 'mdns'),
    localStunPackets: udp, localStunTypes: local.candidates.map(c => c.type)};
}"""

# issue #50, patch 0056. Each count is how often a page getter fired around one
# console call (tableColumnSetter: a page setter), on the page and in a worker.
# Real Chrome with no debugger reads errorName 1, regexpFlag 1, tableColumn 1,
# tableColumnSetter 0, nodeListLength 0; with Runtime enabled, unpatched V8
# previews each argument and adds reads. run() evaluates it
# again with Runtime enabled; detect.py also runs it driver-shaped (auto-attach).
# A copy of validate/smoke.py's, since this file must stay standalone;
# TestCDPGetterProbeMatchesBench keeps the two equal.
CDP_GETTER_PROBE = r"""async () => {
  const probe = () => {
    const reads = (target, key, run) => {
      const saved = Object.getOwnPropertyDescriptor(target, key);
      let n = 0;
      Object.defineProperty(target, key, {configurable: true, get() {
        n++;
        return saved && ("value" in saved ? saved.value : saved.get.call(this));
      }});
      try { run(); } finally {
        if (saved) Object.defineProperty(target, key, saved); else delete target[key];
      }
      return n;
    };
    const writes = (target, key, run) => {
      const saved = Object.getOwnPropertyDescriptor(target, key);
      let n = 0;
      Object.defineProperty(target, key, {configurable: true, set() { n++; }});
      try { run(); } finally {
        if (saved) Object.defineProperty(target, key, saved); else delete target[key];
      }
      return n;
    };
    const columns = [];
    const out = {
      errorName: reads(Error.prototype, "name", () => console.debug(new Error(""))),
      regexpFlag: reads(RegExp.prototype, "global", () => console.debug(/x/g)),
      tableColumn: reads(columns, 0, () => console.table([{a: 1}], columns)),
      tableColumnSetter: writes(Array.prototype, 0, () => console.table({}, "x")),
    };
    if (typeof NodeList !== "undefined") {
      out.nodeListLength = reads(NodeList.prototype, "length",
                                 () => console.debug(document.querySelectorAll("p")));
    }
    return out;
  };
  const src = "self.onmessage = () => self.postMessage((" + probe + ")())";
  const w = new Worker(URL.createObjectURL(new Blob([src], {type: "text/javascript"})));
  const worker = await new Promise((resolve) => {
    w.onmessage = (e) => resolve(e.data);
    w.onerror = (e) => resolve({error: String(e.message)});
    setTimeout(() => resolve({error: "worker timeout"}), 8000);
    w.postMessage(0);
  });
  w.terminate();
  return {page: probe(), worker};
}"""
PROBES["cdp"] = CDP_GETTER_PROBE

# dabi hasInconsistentWorkerValues compares the first six with ===; the WebGL
# pair comes from OffscreenCanvas(1,1) in a Blob worker against a page canvas.
PROBES["worker"] = r"""async () => {
  const collect = () => {
    let vendor = 'NA', renderer = 'NA';
    try {
      const gl = (typeof document !== 'undefined' ? document.createElement('canvas') : new OffscreenCanvas(1, 1)).getContext('webgl');
      const e = gl && gl.getExtension('WEBGL_debug_renderer_info');
      if (e) { vendor = gl.getParameter(e.UNMASKED_VENDOR_WEBGL); renderer = gl.getParameter(e.UNMASKED_RENDERER_WEBGL); }
    } catch (err) {}
    const u = navigator.userAgentData;
    return {userAgent: navigator.userAgent, languages: JSON.stringify(navigator.languages), platform: navigator.platform,
      hardwareConcurrency: navigator.hardwareConcurrency, webGLVendor: vendor, webGLRenderer: renderer,
      deviceMemory: navigator.deviceMemory ?? null, userAgentData: u ? JSON.stringify([u.brands, u.mobile, u.platform]) : null,
      timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone};
  };
  const page = collect();
  const worker = await new Promise(res => {
    const w = new Worker(URL.createObjectURL(new Blob([`const collect = ${collect}; postMessage(collect());`], {type: 'text/javascript'})));
    w.onmessage = e => { res(e.data); w.terminate(); };
    w.onerror = e => res({error: String(e.message)});
    setTimeout(() => res({error: 'timeout'}), 8000);
  });
  const differ = Object.keys(page).filter(k => page[k] !== worker[k]).sort();
  return {differ, workerWebGLFailed: worker.webGLRenderer === 'NA' && page.webGLRenderer !== 'NA',
    page, worker: Object.fromEntries(differ.map(k => [k, worker[k]]))};
}"""

PROBES["keyboard"] = r"""async () => {
  if (!navigator.keyboard) return {error: 'no navigator.keyboard'};
  const m = await navigator.keyboard.getLayoutMap();
  const map = {}; for (const [k, v] of [...m.entries()].sort()) map[k] = v;
  return {size: m.size, map};
}"""

# Same offline graph and traps as the audio lane's smoke.py AUDIO_JS, plus the
# realtime context under every latencyHint.
PROBES["audio"] = r"""async () => {
  const oc = new OfflineAudioContext(1, 5000, 44100);
  const o = oc.createOscillator(); o.type = 'triangle'; o.frequency.value = 10000;
  const c = oc.createDynamicsCompressor(); c.threshold.value = -50; c.knee.value = 40; c.attack.value = 0;
  o.connect(c); c.connect(oc.destination); o.start(0);
  const b = await oc.startRendering();
  const data = b.getChannelData(0); const copy = new Float32Array(b.length); b.copyFromChannel(copy, 0);
  let sum = 0; for (const x of data) sum += Math.abs(x);
  const zc = new OfflineAudioContext(1, 100, 44100); const zo = zc.createOscillator(); zo.frequency.value = 0; zo.start(0);
  const silence = [...new Set((await zc.startRendering()).getChannelData(0))];
  const v = Math.fround(0.123456789);
  const ub = new AudioBuffer({length: 2000, sampleRate: 44100});
  for (const i of [300, 310, 320]) ub.getChannelData(0)[i] = v;
  const ucopy = new Float32Array(2000); ub.copyFromChannel(ucopy, 0);
  const written = [...ub.getChannelData(0)].every((x, i) => [300, 310, 320].includes(i) ? x === v : x === 0);
  const copied = [...ucopy].every((x, i) => x === ub.getChannelData(0)[i]);
  const ub2 = new AudioBuffer({length: 2000, sampleRate: 44100}); ub2.copyToChannel(new Float32Array(2000).fill(v), 0);
  const contexts = {};
  for (const [k, opts] of [['default', undefined], ['interactive', {latencyHint: 'interactive'}],
      ['balanced', {latencyHint: 'balanced'}], ['playback', {latencyHint: 'playback'}], ['sr44100', {sampleRate: 44100}],
      ['renderSizeHardware', {renderSizeHint: 'hardware'}]]) {
    try {
      const ac = new AudioContext(opts);
      await Promise.race([ac.resume(), new Promise(r => setTimeout(r, 1000))]);
      await new Promise(r => setTimeout(r, 1000));  // outputLatency settles after the first callbacks
      contexts[k] = {sampleRate: ac.sampleRate, baseLatency: ac.baseLatency, frames: Math.round(ac.baseLatency * ac.sampleRate),
        outputLatency: ac.outputLatency, maxChannelCount: ac.destination.maxChannelCount, state: ac.state,
        renderQuantumSize: ac.renderQuantumSize ?? null};
      await ac.close();
    } catch (e) { contexts[k] = {error: String(e)}; }
  }
  return {sum, readPathsAgree: data.every((x, i) => Object.is(x, copy[i])), silence,
    userBufferIntact: written && copied && ub2.getChannelData(0).every(x => x === v),
    sampleRate: contexts.default.sampleRate, baseLatency: contexts.default.baseLatency, contexts};
}"""

PROBES["heap"] = r"""async () => ({
  raw: performance.memory ? performance.memory.jsHeapSizeLimit : null,
  deviceMemory: navigator.deviceMemory ?? null, hardwareConcurrency: navigator.hardwareConcurrency,
})"""

PROBES["css"] = r"""async () => {
  const KW = ['AccentColor', 'AccentColorText', 'ActiveText', 'ButtonBorder', 'ButtonFace', 'ButtonText',
    'Canvas', 'CanvasText', 'Field', 'FieldText', 'GrayText', 'Highlight', 'HighlightText', 'LinkText',
    'Mark', 'MarkText', 'SelectedItem', 'SelectedItemText', 'VisitedText', 'ActiveBorder', 'ActiveCaption',
    'AppWorkspace', 'Background', 'ButtonHighlight', 'ButtonShadow', 'CaptionText', 'InactiveBorder',
    'InactiveCaption', 'InactiveCaptionText', 'InfoBackground', 'InfoText', 'Menu', 'MenuText', 'Scrollbar',
    'ThreeDDarkShadow', 'ThreeDFace', 'ThreeDHighlight', 'ThreeDLightShadow', 'ThreeDShadow', 'Window',
    'WindowFrame', 'WindowText', '-webkit-focus-ring-color'];
  const el = document.createElement('div'); document.body.appendChild(el);
  const colors = {};
  for (const k of KW) { el.style.backgroundColor = ''; el.style.backgroundColor = k; colors[k] = el.style.backgroundColor ? getComputedStyle(el).backgroundColor : null; }
  const systemFonts = {};
  for (const k of ['caption', 'icon', 'menu', 'message-box', 'small-caption', 'status-bar']) {
    el.style.font = ''; el.style.font = k; const cs = getComputedStyle(el);
    systemFonts[k] = [cs.fontFamily, cs.fontSize, cs.fontWeight];
  }
  el.remove();
  const mq = q => matchMedia(q).matches;
  const first = (f, vs) => vs.find(v => mq(`(${f}: ${v})`)) ?? null;
  const media = {
    colorGamut: first('color-gamut', ['rec2020', 'p3', 'srgb']),
    dynamicRange: first('dynamic-range', ['high', 'standard']),
    videoDynamicRange: first('video-dynamic-range', ['high', 'standard']),
    prefersColorScheme: first('prefers-color-scheme', ['dark', 'light']),
    prefersContrast: first('prefers-contrast', ['more', 'less', 'custom', 'no-preference']),
    forcedColors: first('forced-colors', ['active', 'none']),
    prefersReducedMotion: first('prefers-reduced-motion', ['reduce', 'no-preference']),
    prefersReducedTransparency: first('prefers-reduced-transparency', ['reduce', 'no-preference']),
    invertedColors: first('inverted-colors', ['inverted', 'none']),
    pointer: first('pointer', ['fine', 'coarse', 'none']), hover: first('hover', ['hover', 'none']),
    anyPointer: first('any-pointer', ['fine', 'coarse', 'none']), anyHover: first('any-hover', ['hover', 'none']),
    color: [16, 12, 10, 8, 6, 4, 1].find(n => mq(`(min-color: ${n})`)) ?? 0,
    monochrome: mq('(monochrome)'),
  };
  const s = screen;
  const scr = {width: s.width, height: s.height, availWidth: s.availWidth, availHeight: s.availHeight,
    availTop: s.availTop, availLeft: s.availLeft, colorDepth: s.colorDepth, pixelDepth: s.pixelDepth,
    isExtended: s.isExtended, orientation: s.orientation && s.orientation.type, dpr: devicePixelRatio,
    outerWidth, outerHeight, innerWidth, innerHeight, screenX, screenY};
  const TEXT = 'The quick brown fox jumps over the lazy dog 0123456789';
  const ctx = document.createElement('canvas').getContext('2d');
  const span = document.createElement('span'); span.textContent = TEXT; span.style.cssText = 'position:absolute;white-space:nowrap;font-size:16px';
  document.body.appendChild(span);
  const fontWidths = {};
  for (const f of ['system-ui', '-apple-system', 'BlinkMacSystemFont', 'Helvetica', 'Helvetica Neue', 'Segoe UI', 'Arial', 'Verdana', 'sans-serif']) {
    const fam = f.includes(' ') ? `"${f}"` : f;
    ctx.font = `16px ${fam}`; span.style.fontFamily = fam;
    fontWidths[f] = {measureText: ctx.measureText(TEXT).width, span: span.getBoundingClientRect().width};
  }
  span.remove();
  return {colors, systemFonts, media, screen: scr, fontWidths};
}"""

# Patch 0063 serves system-ui from the pack face sysui-q7k2 (macOS) or "Segoe
# UI" (Windows); by name that face must come back absent on every persona, as
# must the names real Chrome does not resolve. css.fontWidths has the widths.
PROBES["font_names"] = r"""async () => {
  const ctx = document.createElement('canvas').getContext('2d');
  const S = 'The quick brown fox jumps over the lazy dog 0123456789';
  const width = css => { ctx.font = css; return ctx.measureText(S).width; };
  const present = family => ['serif', 'sans-serif', 'monospace'].some(
    g => Math.abs(width(`16px ${family}, ${g}`) - width(`16px ${g}`)) > 0.5);
  const local = async name => {
    try { await new FontFace('t', `local(${JSON.stringify(name)})`).load(); return true; }
    catch (e) { return false; }
  };
  const names = ['sysui-q7k2', 'SYSUI Q7K2', 'SF Pro', '.SF NS', '-apple-system', 'BlinkMacSystemFont', 'blinkmacsystemfont'];
  return {presentByName: Object.fromEntries(names.map(f => [f, present(JSON.stringify(f))])),
    localFace: await local('sysui-q7k2'),
    localControl: await local(navigator.platform === 'MacIntel' ? 'Helvetica' : 'Arial')};
}"""

PROBES["referrer"] = r"""async () => {
  const P = window.__probe, A = location.origin, B = P.b;
  const norm = s => s == null ? s : s.split(A).join('A').split(B).join('B');
  const echo = async u => (await fetch(u, {cache: 'no-store'})).json();
  const frame = await new Promise(res => {
    const f = document.createElement('iframe');
    const h = e => { if (e.data && 'ref' in e.data) { removeEventListener('message', h); f.remove(); res(e.data); } };
    addEventListener('message', h); f.src = B + '/frame'; document.body.appendChild(f);
    setTimeout(() => res(null), 5000);
  });
  return {page: norm(location.href), policy: document.querySelector('meta[name=referrer]') ? 'meta' : 'default',
    fetchSameOrigin: norm((await echo(A + '/echo')).referer ?? null),
    fetchCrossOrigin: norm((await echo(B + '/echo')).referer ?? null),
    iframeCrossOriginHeader: frame && norm(frame.header), iframeCrossOriginDocument: frame && norm(frame.ref)};
}"""

PROBES["uach_headers"] = r"""async () => {
  const P = window.__probe;
  const pick = h => Object.fromEntries(Object.entries(h || {}).filter(([k]) => k.startsWith('sec-ch-') || k === 'user-agent').sort());
  const echo = async u => (await fetch(u, {cache: 'no-store'})).json();
  const ua = navigator.userAgentData;
  return {navigation: pick(P.nav), fetchSameOrigin: pick(await echo(location.origin + '/echo')),
    fetchCrossOrigin: pick(await echo(P.b + '/echo')),
    highEntropy: ua ? await ua.getHighEntropyValues(['architecture', 'bitness', 'model', 'platformVersion', 'fullVersionList', 'wow64', 'formFactors']) : null};
}"""

PROBES["prefs"] = r"""async () => {
  const out = {paymentRequest: typeof PaymentRequest};
  const timeout = p => Promise.race([p, new Promise(r => setTimeout(() => r('timeout'), 4000))]);
  const total = {total: {label: 't', amount: {currency: 'USD', value: '1.00'}}};
  const methods = {googlePay: {supportedMethods: 'https://google.com/pay'},
    basicCard: {supportedMethods: 'basic-card'}};
  for (const [k, m] of Object.entries(methods)) {
    try { out['canMakePayment.' + k] = await timeout(new PaymentRequest([m], total).canMakePayment()); } catch (e) { out['canMakePayment.' + k] = 'error:' + e.name; }
    try { out['hasEnrolledInstrument.' + k] = await timeout(new PaymentRequest([m], total).hasEnrolledInstrument()); } catch (e) { out['hasEnrolledInstrument.' + k] = 'error:' + e.name; }
  }
  Object.assign(out, {doNotTrack: navigator.doNotTrack, globalPrivacyControl: navigator.globalPrivacyControl ?? null,
    pdfViewerEnabled: navigator.pdfViewerEnabled, cookieEnabled: navigator.cookieEnabled,
    passwordCredential: typeof PasswordCredential, federatedCredential: typeof FederatedCredential,
    chromeHeight: outerHeight - innerHeight, chromeWidth: outerWidth - innerWidth,
    cpuPerformance: navigator.cpuPerformance ?? null});
  // Hyperlink auditing: ungoogled builds drop <a ping>, and the server sees it.
  const f = document.createElement('iframe'); f.name = 'pingframe'; document.body.appendChild(f);
  const a = document.createElement('a'); a.href = '/echo?nav'; a.ping = '/ping'; a.target = 'pingframe';
  document.body.appendChild(a); a.click();
  await new Promise(r => setTimeout(r, 1500));
  out.aPingSent = (await (await fetch('/udp', {cache: 'no-store'})).json()).pings > 0;
  a.remove(); f.remove();
  return out;
}"""

PROBES["reportingobserver"] = r"""async () => {
  if (typeof ReportingObserver === 'undefined') return {present: false};
  const got = [];
  const ro = new ReportingObserver(rs => rs.forEach(r => got.push(r.type + ':' + (r.body && r.body.id))), {buffered: true});
  ro.observe();
  const x = new XMLHttpRequest(); x.open('GET', '/echo', false); x.send();  // a deprecation report on real Chrome
  await new Promise(r => setTimeout(r, 1500));
  ro.takeRecords().forEach(r => got.push(r.type + ':' + (r.body && r.body.id)));
  ro.disconnect();
  return {present: true, reports: [...new Set(got)].sort()};
}"""

# Clearcote window-globals-vs-baseline and friends: an interface Google Chrome
# ships and an unbranded build compiles out is scored by absence alone.
PROBES["names"] = r"""async () => {
  const own = o => Object.getOwnPropertyNames(o).sort();
  const PERMS = ['accelerometer', 'ambient-light-sensor', 'ar', 'background-fetch', 'background-sync',
    'bluetooth', 'camera', 'captured-surface-control', 'clipboard-read', 'clipboard-write', 'display-capture',
    'fullscreen', 'geolocation', 'gyroscope', 'handtracking', 'idle-detection', 'keyboard-lock', 'local-fonts',
    'local-network', 'local-network-access', 'loopback-network', 'magnetometer', 'microphone', 'midi', 'nfc',
    'notifications', 'payment-handler', 'periodic-background-sync', 'persistent-storage', 'pointer-lock', 'push',
    'screen-wake-lock', 'speaker-selection', 'storage-access', 'system-wake-lock', 'top-level-storage-access',
    'vr', 'web-app-installation', 'web-printing', 'window-management', 'window-placement'];
  const permissions = {};
  await Promise.all(PERMS.map(async n => {
    try { permissions[n] = (await Promise.race([navigator.permissions.query({name: n}),
      new Promise(r => setTimeout(() => r({state: 'never settled'}), 3000))])).state; }
    catch (e) { permissions[n] = 'error:' + e.name + ': ' + String(e.message).slice(0, 80); }
  }));
  const fp = document.featurePolicy;
  return {window: own(window).filter(n => n !== '__probe'), navigator: own(Navigator.prototype),
    document: own(Document.prototype),
    featurePolicy: fp ? fp.features().slice().sort() : null,
    featurePolicyAllowed: fp ? fp.allowedFeatures().slice().sort() : null,
    permissions: Object.fromEntries(Object.entries(permissions).sort())};
}"""

# Clearcote math-tanh-os-vs-ua: since V8 routes Math.tanh to std::tanh the last
# bits are the host libm's. Every unary Math function over CreepJS's inputs,
# Clearcote's, and a spread; exact bits, since these feed a persona lookup.
PROBES["math"] = r"""async () => {
  const f64 = new Float64Array(1), u32 = new Uint32Array(f64.buffer);
  const hx = v => { f64[0] = v; return u32[1].toString(16).padStart(8, '0') + u32[0].toString(16).padStart(8, '0'); };
  const M = Math, n = 0.123, bigN = 5.860847362277284e+38;
  const IN = [['0.7', 0.7], ['0.8', 0.8], ['0.9', 0.9],
    ['n', n], ['bigN', bigN], ['1e308', 1e308], ['-1e308', -1e308], ['1e300', 1e300], ['1e-310', 1e-310],
    ['PI', M.PI], ['E', M.E], ['LN2', M.LN2], ['LN10', M.LN10], ['LOG2E', M.LOG2E], ['LOG10E', M.LOG10E],
    ['SQRT1_2', M.SQRT1_2], ['SQRT2', M.SQRT2], ['1', 1], ['2', 2], ['100', 100], ['0.5', 0.5],
    ['13E', 13 * M.E], ['57E', 57 * M.E], ['34E', 34 * M.E], ['39E', 39 * M.E], ['6E', 6 * M.E],
    ['21LN2', 21 * M.LN2], ['51LN2', 51 * M.LN2], ['11LN2', 11 * M.LN2], ['35LN2', 35 * M.LN2], ['6LN2', 6 * M.LN2],
    ['21LOG2E', 21 * M.LOG2E], ['492LOG2E', 492 * M.LOG2E], ['43LOG2E', 43 * M.LOG2E], ['110LOG2E', 110 * M.LOG2E], ['10LOG2E', 10 * M.LOG2E],
    ['25SQRT2', 25 * M.SQRT2], ['502SQRT2', 502 * M.SQRT2], ['21SQRT2', 21 * M.SQRT2], ['17SQRT2', 17 * M.SQRT2],
    ['50SQRT1_2', 50 * M.SQRT1_2], ['21SQRT1_2', 21 * M.SQRT1_2], ['2SQRT1_2', 2 * M.SQRT1_2], ['35SQRT1_2', 35 * M.SQRT1_2], ['34SQRT1_2', 34 * M.SQRT1_2],
    ['17LOG10E', 17 * M.LOG10E], ['2LOG10E', 2 * M.LOG10E], ['7LOG10E', 7 * M.LOG10E], ['10LOG10E', 10 * M.LOG10E],
    ...[0.01, 0.05, 0.1, 0.2, 0.25, 0.3, 1 / 3, 0.4, 0.6, 0.75, 0.95, 0.99, 1.1, 1.25, 1.5, 1.75, 2.5, 3, 4, 5,
      7.5, 10, 15, 19, 20, 22, 30, 50, 1000, 12345.678, 1e6 + 0.1, 1e10, 1e15, 1e22, 1e-5, 1e-8, 1e-15, 1e-300,
      -0.7, -0.8, -0.5, -0.123, -2, -10, 0.0001, 3e-6, 0.69314, 2 ** 53, 0.987654321, 1.0000001].map(v => [String(v), v]),
    ['0', 0], ['-0', -0], ['Infinity', Infinity], ['-Infinity', -Infinity], ['NaN', NaN]];
  const xs = IN.map(([, v]) => v);
  const UNARY = Object.getOwnPropertyNames(M).filter(k => typeof M[k] === 'function' && M[k].length === 1 && k !== 'sumPrecise').sort();
  const unary = {};
  for (const k of UNARY) unary[k] = xs.map(x => hx(M[k](x)));
  const binary = {
    'atan2(x,2)': xs.map(x => hx(M.atan2(x, 2))), 'atan2(1,x)': xs.map(x => hx(M.atan2(1, x))),
    'pow(x,-100)': xs.map(x => hx(M.pow(x, -100))), 'pow(x,0.5)': xs.map(x => hx(M.pow(x, 0.5))),
    'pow(x,1/3)': xs.map(x => hx(M.pow(x, 1 / 3))), 'pow(x,2.5)': xs.map(x => hx(M.pow(x, 2.5))),
    'pow(2,x)': xs.map(x => hx(M.pow(2, x))), 'x**-100': xs.map(x => hx(x ** -100)),
    'hypot(x,3)': xs.map(x => hx(M.hypot(x, 3))), 'hypot(x,0.7x)': xs.map(x => hx(M.hypot(x, 0.7 * x))),
  };
  return {inputs: IN.map(([l]) => l), inputBits: xs.map(hx), functions: UNARY, unary, binary,
    tanhClearcote: [M.tanh(0.7), M.tanh(0.8), M.tanh(0.9)].map(String),
    creepjsPolyfill: hx(2e-3 ** -100)};
}"""

# Clearcote gzip-os-byte-vs-os, blob-native-endings-vs-ua, url-drive-letter-vs-os:
# compile-time OS constants that reach the page.
PROBES["os_oracles"] = r"""async () => {
  const gz = async fmt => new Uint8Array(await new Response(new Blob(['x']).stream()
    .pipeThrough(new CompressionStream(fmt))).arrayBuffer());
  const g = await gz('gzip');
  return {gzipHeader: Array.from(g.slice(0, 10)), gzipOS: g[9],
    blobNativeSize: new Blob(['a\nb'], {endings: 'native'}).size,
    blobTransparentSize: new Blob(['a\nb']).size,
    urlDriveLetter: (() => { try { return new URL('C:/x').protocol; } catch (e) { return 'error:' + e.name; } })()};
}"""

# Clearcote last-modified-vs-date-zone: with no Last-Modified header Blink formats
# "now" in the OS zone, while Date follows ICU (where a timezone spoof lands).
PROBES["last_modified"] = r"""async () => {
  const lm = document.lastModified, now = new Date();
  return {lastModified: lm, date: now.toString(), gapMinutes: Math.round((new Date(lm) - now) / 60000),
    offsetMinutes: now.getTimezoneOffset(), timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    temporal: typeof Temporal !== 'undefined' ? Temporal.Now.timeZoneId() : null};
}"""

# Clearcote intl-is-a-chrome-ui-locale / validation-message-vs-intl: the renderer's
# resource bundle (validationMessage) and ICU's default (Intl) must agree.
PROBES["locale"] = r"""async () => {
  const i = document.createElement('input'); i.required = true;
  const e = document.createElement('input'); e.type = 'email'; e.value = 'x';
  return {intl: Intl.DateTimeFormat().resolvedOptions().locale, number: new Intl.NumberFormat().resolvedOptions().locale,
    collator: new Intl.Collator().resolvedOptions().locale, requiredMessage: i.validationMessage,
    emailMessage: e.validationMessage, language: navigator.language, languages: navigator.languages,
    dateString: new Date(0).toLocaleDateString(), numberString: (1234567.891).toLocaleString(),
    timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone};
}"""

# botstop F3 / Clearcote builtin-ai-vs-chrome-branding: Google Chrome settles
# availability() quickly; a build without the optimization guide never settles.
PROBES["builtin_ai"] = r"""async () => {
  const names = ['LanguageDetector', 'Summarizer', 'Translator', 'LanguageModel', 'Writer', 'Rewriter', 'Proofreader'];
  const args = {Translator: [{sourceLanguage: 'en', targetLanguage: 'de'}]};
  const one = async n => {
    const api = self[n], t0 = performance.now();
    if (!api) return {type: typeof api};
    if (typeof api.availability !== 'function') return {type: typeof api, availability: 'no method'};
    let v;
    try {
      v = await Promise.race([api.availability(...(args[n] || [])).then(x => x, e => 'rejected:' + e.name),
        new Promise(r => setTimeout(() => r('never settled'), 5000))]);
    } catch (e) { v = 'threw:' + e.name; }
    return {type: typeof api, availability: v, ms: Math.round(performance.now() - t0)};
  };
  const r = await Promise.all(names.map(one));
  return Object.fromEntries(names.map((n, i) => [n, r[i]]));
}"""

# Clearcote webgl-performance-caveat-vs-renderer and webgl-getparameter-gpu-roundtrip:
# a software rasteriser refuses the caveat context; a spoof answered from memory
# runs getParameter far faster than a GPU-process round trip.
PROBES["webgl_extra"] = r"""async () => {
  const caveat = kind => { const gl = document.createElement('canvas').getContext(kind, {failIfMajorPerformanceCaveat: true});
    const ok = !!gl; if (gl) { const l = gl.getExtension('WEBGL_lose_context'); if (l) l.loseContext(); } return ok; };
  const out = {failIfMajorPerformanceCaveat: {webgl: caveat('webgl'), webgl2: caveat('webgl2')}};
  for (const kind of ['webgl', 'webgl2']) {
    const gl = document.createElement('canvas').getContext(kind);
    if (!gl) { out[kind] = null; continue; }
    const ext = gl.getSupportedExtensions() || [];
    const ri = gl.getExtension('WEBGL_debug_renderer_info');
    const rate = p => { const r = []; for (let k = 0; k < 7; k++) { let n = 0; const t = performance.now();
      while (performance.now() - t < 5) { gl.getParameter(p); n++; } r.push(n / 5); } return r.sort((a, b) => a - b)[3]; };
    out[kind] = {pixelLocalStorage: ext.includes('WEBGL_shader_pixel_local_storage'), extensionCount: ext.length,
      callsPerMs: {UNMASKED_RENDERER_WEBGL: ri ? rate(ri.UNMASKED_RENDERER_WEBGL) : null, RENDERER: rate(gl.RENDERER),
        RED_BITS: rate(gl.RED_BITS), DEPTH_BITS: rate(gl.DEPTH_BITS), SAMPLES: rate(gl.SAMPLES),
        ALIASED_LINE_WIDTH_RANGE: rate(gl.ALIASED_LINE_WIDTH_RANGE), MAX_TEXTURE_SIZE: rate(gl.MAX_TEXTURE_SIZE)}};
    const l = gl.getExtension('WEBGL_lose_context'); if (l) l.loseContext();
  }
  return out;
}"""

PROBES["gpc"] = r"""async () => {
  const echo = await (await fetch('/echo', {cache: 'no-store'})).json();
  return {inNavigator: 'globalPrivacyControl' in navigator, inPrototype: 'globalPrivacyControl' in Navigator.prototype,
    value: navigator.globalPrivacyControl ?? null, fetchSecGpc: echo['sec-gpc'] ?? null,
    navigationSecGpc: window.__probe.nav['sec-gpc'] ?? null};
}"""

# Whether the realtime context's clock runs at wall-clock speed: a fake audio sink
# on a timer can drift from performance.now().
PROBES["audio_clock"] = r"""async () => {
  const ac = new AudioContext();
  await Promise.race([ac.resume(), new Promise(r => setTimeout(r, 2000))]);
  const t0 = performance.now();
  while (ac.currentTime === 0 && performance.now() - t0 < 3000) await new Promise(r => setTimeout(r, 10));
  const a0 = ac.currentTime, p0 = performance.now();
  await new Promise(r => setTimeout(r, 3000));
  const a1 = ac.currentTime, p1 = performance.now();
  const ts = ac.getOutputTimestamp ? ac.getOutputTimestamp() : {};
  const out = {state: ac.state, sampleRate: ac.sampleRate, baseLatency: ac.baseLatency, outputLatency: ac.outputLatency,
    startDelayMs: Math.round(p0 - t0), audioSeconds: a1 - a0, wallSeconds: (p1 - p0) / 1000,
    ratio: (a1 - a0) / ((p1 - p0) / 1000),
    outputTimestampLagMs: ts.performanceTime ? +(p1 - ts.performanceTime).toFixed(2) : null};
  await ac.close();
  return out;
}"""

# C1 (botstop, 2026-11-10): with a Runtime session attached Blink takes the
# location of an error in eval'd code from the captured stack, whose URL is ''.
# run() evaluates it again with Runtime enabled.
PROBES["onerror"] = r"""async () => {
  const A = location.origin;
  const norm = s => typeof s === 'string' ? s.split(A).join('A') : s ?? null;
  const once = trigger => new Promise(res => {
    const prev = window.onerror; let ev = null, done = false;
    const h = e => { ev = {message: e.message, filename: norm(e.filename), lineno: e.lineno, colno: e.colno,
      error: e.error ? e.error.name : null}; };
    const finish = v => { if (done) return; done = true; window.onerror = prev; removeEventListener('error', h); res(v); };
    addEventListener('error', h);
    window.onerror = (m, src, line, col, err) => {
      setTimeout(() => finish({sourceEmpty: src === '', onerror: {message: m, source: norm(src), lineno: line, colno: col,
        error: err ? err.name : null}, event: ev}), 0);
      return true;
    };
    trigger();
    setTimeout(() => finish({timeout: true, event: ev}), 3000);
  });
  // A DOM-inserted inline script compiles with no URL (DevTools shows it as VMnn);
  // the page's own parser-inserted script carries the document URL.
  const s = document.createElement('script');
  s.textContent = 'window.__cuttleCb = function () { throw new Error("cb"); };';
  document.body.appendChild(s); s.remove();
  const out = {
    eval: await once(() => setTimeout(() => eval('__cuttle_probe_eval__'), 0)),
    newFunction: await once(() => setTimeout(() => new Function('__cuttle_probe_fn__')(), 0)),
    timeoutString: await once(() => setTimeout('__cuttle_probe_str__', 0)),
    timeoutDomScriptCallback: await once(() => setTimeout(window.__cuttleCb, 0)),
    timeoutPageScriptCallback: await once(() => setTimeout(window.__probe.thrower, 0)),
  };
  delete window.__cuttleCb;
  return out;
}"""

# Repeated reads of one drawing: per read, the index of the first read that
# produced the same hash, so [0,1,1,1] is "first read differs" and [0,0,0,0] stable.
PROBES["canvas_stability"] = r"""async () => {
  const h = d => { let v = 0x811c9dc5; for (let i = 0; i < d.length; i++) { v ^= typeof d === 'string' ? d.charCodeAt(i) : d[i]; v = Math.imul(v, 16777619) >>> 0; } return v.toString(16); };
  const draw = (c, opts, text) => { c.width = 220; c.height = 60; const x = c.getContext('2d', opts); x.fillStyle = '#f60'; x.fillRect(10, 10, 100, 30);
    if (text) { x.textBaseline = 'top'; x.font = '18px Arial'; x.fillStyle = '#069'; x.fillText('Cwm fjordbank glyphs vext quiz', 4, 20); }
    x.strokeStyle = 'rgba(102,204,0,0.7)'; x.beginPath(); x.arc(170, 30, 20, 0, Math.PI * 2); x.stroke(); return x; };
  const N = 10;
  const pattern = a => ({distinct: new Set(a).size, seq: a.map(v => a.indexOf(v))});
  const series = (opts, text) => {
    const c = document.createElement('canvas'), x = draw(c, opts, text);
    return {sameImageData: pattern(Array.from({length: N}, () => h(x.getImageData(0, 0, 220, 60).data))),
      sameDataURL: pattern(Array.from({length: N}, () => h(c.toDataURL()))),
      freshImageData: pattern(Array.from({length: N}, () => { const c2 = document.createElement('canvas'); return h(draw(c2, opts, text).getImageData(0, 0, 220, 60).data); })),
      freshDataURL: pattern(Array.from({length: N}, () => { const c2 = document.createElement('canvas'); draw(c2, opts, text); return h(c2.toDataURL()); }))};
  };
  return {text: series(undefined, true), shapes: series(undefined, false),
    textWillReadFrequently: series({willReadFrequently: true}, true)};
}"""

PROBES["webrtc_loopback"] = r"""async () => {
  const cls = a => !a ? a ?? null : a.endsWith('.local') ? 'mdns' : /^(203\.0\.113|198\.51\.100|192\.0\.2)\./.test(a) ? a
    : a.includes(':') ? 'ipv6' : /^127\./.test(a) ? 'loopback' : 'ipv4';
  const a = new RTCPeerConnection({iceServers: []}), b = new RTCPeerConnection({iceServers: []});
  const types = {a: [], b: []};
  a.onicecandidate = e => { if (e.candidate && e.candidate.candidate) { types.a.push(e.candidate.type); b.addIceCandidate(e.candidate).catch(() => {}); } };
  b.onicecandidate = e => { if (e.candidate && e.candidate.candidate) { types.b.push(e.candidate.type); a.addIceCandidate(e.candidate).catch(() => {}); } };
  const dc = a.createDataChannel('x');
  const opened = new Promise(r => { dc.onopen = () => r(true); });
  const t0 = performance.now();
  await a.setLocalDescription(await a.createOffer()); await b.setRemoteDescription(a.localDescription);
  await b.setLocalDescription(await b.createAnswer()); await a.setRemoteDescription(b.localDescription);
  const connected = await Promise.race([opened, new Promise(r => setTimeout(() => r(false), 8000))]);
  const ms = Math.round(performance.now() - t0);
  let pair = null;
  const stats = await a.getStats();
  stats.forEach(s => { if (s.type === 'candidate-pair' && s.state === 'succeeded' && !pair) {
    const l = stats.get(s.localCandidateId), r = stats.get(s.remoteCandidateId);
    pair = {local: l ? [l.candidateType, l.protocol, cls(l.address)] : null, remote: r ? [r.candidateType, r.protocol, cls(r.address)] : null}; } });
  const out = {connected, ms, connectionState: a.connectionState, iceConnectionState: a.iceConnectionState,
    candidateTypes: {a: [...new Set(types.a)].sort(), b: [...new Set(types.b)].sort()}, pair};
  a.close(); b.close();
  return out;
}"""

# Read after the client-hints navigations (see _client_hints): what JS reports for
# the values the request headers carry.
CLIENT_HINTS_JS = r"""async () => {
  await fetch('/ch/fetch', {cache: 'no-store'});
  const c = navigator.connection;
  const u = navigator.userAgentData;
  return {dpr: devicePixelRatio, deviceMemory: navigator.deviceMemory ?? null, innerWidth,
    connection: c ? {rtt: c.rtt, downlink: c.downlink, effectiveType: c.effectiveType, saveData: c.saveData} : null,
    highEntropy: u ? await u.getHighEntropyValues(['platformVersion', 'fullVersionList']) : null};
}"""

ACCEPT_CH = ("Sec-CH-UA-Full-Version-List, Sec-CH-UA-Platform-Version, Device-Memory, Sec-CH-Device-Memory, "
             "DPR, Sec-CH-DPR, Viewport-Width, Sec-CH-Viewport-Width, RTT, Downlink, ECT")
_CH_HEADERS = ("dpr", "device-memory", "viewport-width", "width", "rtt", "downlink", "ect", "save-data")

# A zone that is neither UTC (the container's) nor a likely host zone.
PERSONA_TIMEZONE = "America/New_York"


# Evaluated on deviceandbrowserinfo.com/are_you_a_bot once it has rendered: the
# page's own main-thread and worker values behind hasInconsistentWorkerValues.
DABI_WORKER_JS = (
    "(() => { const f = window.fingerprint, w = f && f.workerData; if (!w) return null;"
    " return {ua: [f.userAgent, w.userAgent], plat: [navigator.platform, w.platform],"
    " hc: [navigator.hardwareConcurrency, w.hardwareConcurrency],"
    " langs: [JSON.stringify(navigator.languages), JSON.stringify(w.languages)],"
    " v: [f.webGLVendor, w.webGLVendor], r: [f.webGLRenderer, w.webGLRenderer]}; })()")

# Evaluated on botstop.io. Waits for #allTestsDone, which the page adds once its
# refine pass is over and names as the signal automation should wait for. Signal
# cards whose weight reads "+N pts" or "info (0 pts)" are the triggered ones, the
# latter recorded unscored. A value the page does not show is null, never 0.
BOTSTOP_JS = r"""(() => {
  const txt = (sel, root) => {
    const e = (root || document).querySelector(sel);
    return e ? e.textContent.trim() : null;
  };
  const num = t => t && !isNaN(+t) ? +t : null;
  const pts = w => { const m = /(-?\d+) pts/.exec(w || ''); return m ? +m[1] : null; };
  if ((document.getElementById('checker') || {dataset: {}}).dataset.state === 'error') return {error: txt('#status')};
  if (!document.getElementById('allTestsDone')) return null;
  return {
    version: txt('.brand-version'),
    verdict: txt('#verdictLabel'),
    score: num(txt('#verdictScore')),
    triggered: [...document.querySelectorAll('#triggeredList li')].map(li => ({
      id: txt('.flag-code', li), label: txt('.flag-label', li), level: txt('.flag-level', li),
      points: pts(txt('.flag-weight', li))})),
    signals: [...document.querySelectorAll('#categoriesRoot .sig-card')]
      .filter(c => /^(\+|info \()/.test(txt('.sig-weight', c) || ''))
      .map(c => ({name: txt('.sig-name', c), probe: txt('.sig-code', c),
                  points: pts(txt('.sig-weight', c)), value: txt('.sig-val', c)})),
  };
})()"""

# The metrics file becomes posture.json in a public repo, and several detector
# pages print the exit IP in the same text a value is read from. N.0.0.0 is
# exempt: it is the reduced Chrome version every UA carries, never a host. IPv6
# needs all eight groups or a `::`, so clock times such as 16:38:00 survive.
_ADDRESS = re.compile(
    r"\b(?!\d{1,3}\.0\.0\.0\b)(?:\d{1,3}\.){3}\d{1,3}\b"
    r"|\b(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}\b"
    r"|(?<![\w:])(?=:*[0-9a-f])(?:[0-9a-f]{1,4}(?::[0-9a-f]{1,4}){0,6})?::"
    r"(?:[0-9a-f]{1,4}(?::[0-9a-f]{1,4}){0,6})?(?![\w:]|\.\d)", re.I)


def scrub(value):
    if isinstance(value, str):
        return _ADDRESS.sub("<ip>", value)
    if isinstance(value, list):
        return [scrub(v) for v in value]
    if isinstance(value, dict):
        return {k: scrub(v) for k, v in value.items()}
    return value


def open_page(conn, url: str, world: str | None) -> int | None:
    """Navigate, wait for the new document, and return an isolated world named
    world on it, or None when world is None.

    Detector pages hook main-world natives to catch drivers - dabi wraps
    querySelector and keeps its callers' stacks, rebrowser wraps getElementById and
    getElementsByClassName - so a main-world read would score the reader. The wait
    keys on the navigation's own loaderId: a second load of one page looks loaded
    by URL before it has even committed. Raises RuntimeError when the navigation
    fails or the document does not load within 45s.
    """
    nav = conn.cmd("Page.navigate", {"url": url}).get("result", {})
    if nav.get("errorText"):
        raise RuntimeError(f"{url}: {nav['errorText']}")
    deadline = time.time() + 45
    while True:
        frame = conn.cmd("Page.getFrameTree", {}).get("result", {}).get("frameTree", {}).get("frame", {})
        if frame.get("loaderId") == nav.get("loaderId") and conn.eval("document.readyState", False) != "loading":
            break
        if time.time() > deadline:
            raise RuntimeError(f"{url} did not load within 45s")
        time.sleep(1)
    if world is None:
        return None
    created = conn.cmd("Page.createIsolatedWorld", {"frameId": frame["id"], "worldName": world})
    return created["result"]["executionContextId"]


_KEEP_HEADERS = ("user-agent", "referer", "origin", "accept-language")


class _Server:
    """Origins A and B on 127.0.0.1, a STUN packet counter and an <a ping> counter.

    Origin C is the client-hints origin: its Accept-CH persists for the origin, so
    it must not be A, whose uach_headers numbers would then move.
    """

    def __enter__(self) -> "_Server":
        self.udp_packets = 0
        self.pings = 0
        self.ch_log: list[tuple[str, dict]] = []
        self.udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.udp.bind(("0.0.0.0", 0))
        self.udp.settimeout(0.5)
        self.udp_host = _primary_ip()
        self._stop = False
        srv = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a) -> None:
                pass

            def _send(self, body: str, ctype: str, extra: dict | None = None) -> None:
                data = body.encode()
                self.send_response(200)
                self.send_header("Content-Type", ctype)
                for k, v in (extra or {}).items():
                    self.send_header(k, v)
                self.send_header("Access-Control-Allow-Origin", "*")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_POST(self) -> None:
                if self.path.split("?")[0] == "/ping":
                    srv.pings += 1
                self._send("", "text/plain")

            def do_GET(self) -> None:
                hdrs = {k.lower(): v for k, v in self.headers.items()
                        if k.lower().startswith("sec-") or k.lower() in _KEEP_HEADERS}
                path = self.path.split("?")[0]
                if path.startswith("/ch"):
                    srv.ch_log.append((self.path, dict(sorted(
                        (k.lower(), v) for k, v in self.headers.items()
                        if k.lower().startswith("sec-ch-") or k.lower() in _CH_HEADERS))))
                    if path == "/ch":
                        self._send('<!doctype html><title>ch</title><body><img src="/ch/img"></body>',
                                   "text/html", {"Accept-CH": ACCEPT_CH})
                    else:
                        self._send("", "text/plain")
                elif path == "/echo":
                    self._send(json.dumps(hdrs), "application/json")
                elif path == "/udp":
                    self._send(json.dumps({"packets": srv.udp_packets, "pings": srv.pings}), "application/json")
                elif path == "/frame":
                    ref = json.dumps(hdrs.get("referer"))
                    self._send("<!doctype html><script>parent.postMessage({ref: document.referrer,"
                               f" header: {ref}}}, '*')</script>", "text/html")
                else:
                    cfg = json.dumps({"b": srv.origin_b, "nav": hdrs,
                                      "udpHost": srv.udp_host, "udpPort": srv.udp.getsockname()[1]})
                    self._send(f"<!doctype html><title>probe</title><body><script>window.__probe = {cfg};"
                               "\nwindow.__probe.thrower = function () { throw new Error('page'); };"
                               "</script></body>", "text/html")

        self.http = [ThreadingHTTPServer(("127.0.0.1", 0), H) for _ in range(3)]
        self.origin_a, self.origin_b, self.origin_c = (f"http://127.0.0.1:{s.server_address[1]}" for s in self.http)
        self.threads = [threading.Thread(target=s.serve_forever, daemon=True) for s in self.http]
        self.threads.append(threading.Thread(target=self._count_udp, daemon=True))
        for t in self.threads:
            t.start()
        return self

    def _count_udp(self) -> None:
        while not self._stop:
            try:
                self.udp.recvfrom(2048)
                self.udp_packets += 1
            except OSError:
                pass

    def __exit__(self, *exc) -> None:
        self._stop = True
        for s in self.http:
            s.shutdown()
            s.server_close()
        self.udp.close()


def _primary_ip() -> str:
    """The address a WebRTC host candidate would use; connect() on UDP sends nothing."""
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.connect(("192.0.2.1", 9))
        return s.getsockname()[0]
    except OSError:
        return "127.0.0.1"
    finally:
        s.close()


def _eval(conn, name: str, src: str):
    expr = (f"(async () => {{ const t = new Promise((_, j) => setTimeout(() => j(new Error('timeout')), {PROBE_TIMEOUT_MS}));"
            f" try {{ return JSON.stringify(await Promise.race([({src})(), t])); }}"
            " catch (e) { return JSON.stringify({error: String(e)}); } })()")
    try:
        # userGesture: an AudioContext only starts, and reports outputLatency,
        # after activation - as it would once a person has clicked the page.
        r = conn.cmd("Runtime.evaluate", {"expression": expr, "returnByValue": True,
                                          "awaitPromise": True, "userGesture": True})
        raw = r.get("result", {}).get("result", {}).get("value")
    except Exception as e:
        return {"error": f"{type(e).__name__}: {e}"}
    if not isinstance(raw, str):
        return {"error": f"no value from {name}"}
    return json.loads(raw)


def _goto(conn, url: str, ready: str = "true") -> None:
    conn.cmd("Page.navigate", {"url": url})
    for _ in range(40):
        try:
            if conn.eval(f"document.readyState === 'complete' && location.href === {json.dumps(url)}"
                         f" && ({ready})", True) is True:
                return
        except Exception:
            pass
        time.sleep(0.25)


def _with_runtime(conn, name: str):
    """The probe again with a Runtime session attached, as every driver has one."""
    conn.cmd("Runtime.enable", {})
    try:
        return _eval(conn, name, PROBES[name])
    finally:
        conn.cmd("Runtime.disable", {})


def _with_override(conn, method: str, on: dict, off: dict, name: str):
    """The probe under a CDP emulation override, the way a driver would pin it."""
    r = conn.cmd(method, on)
    if "error" in r:
        return {"error": f"{method}: {r['error'].get('message')}"}
    try:
        return _eval(conn, name, PROBES[name])
    finally:
        conn.cmd(method, off)


def _pointer(conn, srv) -> dict:
    """PointerEvent pressure for CDP-injected presses (pointer-pressure-on-press).

    CDP's `force` defaults to 0, a hardware mouse reports 0.5 with a button down,
    and Playwright sends force 0.5; each case is a separate list of events.
    """
    conn.eval("window.__pe = []; for (const t of ['pointerdown', 'pointermove', 'pointerup'])"
              " addEventListener(t, e => __pe.push([e.type, e.pointerType, e.buttons, e.pressure]), true); 1", False)

    def mouse(kind: str, x: int, y: int, buttons: int, force: float | None) -> None:
        p = {"type": kind, "x": x, "y": y, "buttons": buttons,
             "button": "left" if kind != "mouseMoved" else "none",
             "clickCount": 1 if kind != "mouseMoved" else 0}
        if force is not None:
            p["force"] = force if buttons else 0
        conn.cmd("Input.dispatchMouseEvent", p)

    out = {}
    for name, force in (("click", None), ("clickForce05", 0.5), ("drag", None), ("dragForce05", 0.5)):
        conn.eval("__pe.length = 0", False)
        mouse("mouseMoved", 40, 40, 0, force)
        mouse("mousePressed", 40, 40, 1, force)
        if name.startswith("drag"):
            for i in range(1, 4):
                mouse("mouseMoved", 40 + 15 * i, 40 + 8 * i, 1, force)
        mouse("mouseReleased", 40 + (45 if name.startswith("drag") else 0),
              40 + (24 if name.startswith("drag") else 0), 0, force)
        out[name] = json.loads(conn.eval("JSON.stringify(__pe)", False) or "[]")
    conn.eval("delete window.__pe", False)
    return out


def _client_hints(conn, srv) -> dict:
    """Clearcote client-hints-wire-vs-js: what the request headers carry after
    Accept-CH, for the follow-up navigation and its subresources, next to what JS
    reports. Navigates away from origin A, so it runs last."""
    srv.ch_log.clear()
    _goto(conn, srv.origin_c + "/ch?first")
    _goto(conn, srv.origin_c + "/ch?second")
    js = _eval(conn, "client_hints", CLIENT_HINTS_JS)
    time.sleep(0.5)
    log = {path: hdrs for path, hdrs in srv.ch_log}
    return {"acceptCH": ACCEPT_CH, "firstNavigation": log.get("/ch?first"),
            "navigation": log.get("/ch?second"), "img": log.get("/ch/img"),
            "fetch": log.get("/ch/fetch"), "js": js}


# CDP-driven probes, after every PROBES entry and in this order. Keyed into the
# same result dict, and selectable through run()'s `names` like a probe.
ACTIONS = {
    "cdp_runtime_enabled": lambda c, s: _with_runtime(c, "cdp"),
    "onerror_runtime_enabled": lambda c, s: _with_runtime(c, "onerror"),
    "pointer": _pointer,
    "last_modified_tz_override": lambda c, s: _with_override(
        c, "Emulation.setTimezoneOverride", {"timezoneId": PERSONA_TIMEZONE}, {"timezoneId": ""}, "last_modified"),
    "locale_override": lambda c, s: _with_override(
        c, "Emulation.setLocaleOverride", {"locale": "de-DE"}, {}, "locale"),
    "client_hints": _client_hints,
}


def run(conn, names: list[str] | None = None) -> dict:
    """Every probe, then the CDP-driven ACTIONS.

    `names` runs only the probes and actions it lists.
    """
    out: dict = {}
    with _Server() as srv:
        _goto(conn, srv.origin_a + "/probe/page?q=1", "!!window.__probe")
        for name, src in PROBES.items():
            if names is None or name in names:
                out[name] = _eval(conn, name, src)
        for name, fn in ACTIONS.items():
            if names is None or name in names:
                try:
                    out[name] = fn(conn, srv)
                except Exception as e:
                    out[name] = {"error": f"{type(e).__name__}: {e}"}
    return out
