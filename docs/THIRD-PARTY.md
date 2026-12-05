# Third-party licenses

cuttle redistributes (or, where noted, optionally builds with) the third-party
software below; their license terms are reproduced in full or linked. Portions
of `packages/cuttle/internal/fingerprint` and `cuttle serve` also derive from
the MIT-licensed `cloakbrowser`/`cloakserve`, used under the MIT license; no
third-party source or binary from them is redistributed.

---

## clark-browser (MIT)

Our baked stealth-Chromium binary (`/opt/browser/chrome`) is built by
`packages/browser` from a patch series that began as clark-browser's
MIT-licensed stealth patches and is now maintained here: rebased onto
ungoogled-chromium 154, with patches added, dropped and authored by us
(`packages/browser/README.md`, "Patch-series contract"). The inherited patches
remain MIT under clark's terms; cuttle-authored ones carry cuttle's.
We do not redistribute clark's prebuilt binary - we redistribute our own build
of their patches. The binary is downloaded and sha256-verified at image build
time from our GitHub release; see `ops/docker/Dockerfile` and `packages/browser/`.

```
MIT License

Copyright (c) 2026 Clark Labs Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

The resulting binary incorporates Chromium (BSD 3-Clause), ungoogled-chromium
(BSD 3-Clause), and Brave-derived farbling code (MPL-2.0); see those upstream
projects for the notices.

---

## Clearcote (BSD 3-Clause)

Patch `0057-webrtc-fabricated-candidates` in `packages/browser/patches` is based
on Clearcote's `100-webrtc-leak` patch, so the binary built from the series
carries code derived from it.

```
Copyright (c) 2026, Clearcote Labs and the Clearcote contributors

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this
   list of conditions and the following disclaimer.

2. Redistributions in binary form must reproduce the above copyright notice,
   this list of conditions and the following disclaimer in the documentation
   and/or other materials provided with the distribution.

3. Neither the name of the copyright holder nor the names of its
   contributors may be used to endorse or promote products derived from
   this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

---

## fingerprint-chromium (BSD 3-Clause)

The D3D11 WebGL capability table (`cuttle_webgl_caps.h`), which patch
`0016-webgl-vendor-renderer-from-cli` in `packages/browser/patches` creates and
`0058-webgl-persona-gpu-caps` extends, is ported from fingerprint-chromium's
`011-gpu-info` patch (`components/ungoogled/webgl_config_data.h`), so the binary
built from the series carries data derived from it. The notice is also kept in
the ported file's header.

```
Copyright (c) 2015-2026, The ungoogled-chromium Authors
All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this
   list of conditions and the following disclaimer.

2. Redistributions in binary form must reproduce the above copyright notice,
   this list of conditions and the following disclaimer in the documentation
   and/or other materials provided with the distribution.

3. Neither the name of the copyright holder nor the names of its
   contributors may be used to endorse or promote products derived from
   this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

---

## Selkies (MPL-2.0) and its bundled components

The Selkies 2.2.1 remote-desktop server and web client (pinned, installed at
build time from the project's GitHub releases as the upstream Debian trixie
`.deb`, with the source overlay in `ops/docker/selkies/`) are baked into the published image under `/opt/selkies`
and provide the human-takeover viewer. cuttle runs it as a separate process
and does not link against it. Full license text:
https://github.com/selkies-project/selkies/blob/main/LICENSE

The overlay modifies `stream_server.py` and `selkies_web/index.html`, preserving
upstream license notices, and adds `selkies_web/cuttle-keyboard.js` under MPL-2.0.
The readable overlay and build-time patcher are the corresponding modification
source. Its focus prediction and text-diff design follows
[Kernel's keyboard utilities](https://github.com/kernel/kernel-images/tree/main/images/chromium-headful/client/src/utils)
(Apache-2.0); no upstream source files are bundled.

The `.deb` carries its own Python virtual environment, whose packages ship
their license files in their `*.dist-info/licenses/` directories under
`/opt/selkies/lib/python3.13/site-packages/`:

- MPL-2.0: pixelflux (screen capture and encoding) and pcmflux (audio), both
  from the Selkies project.
- Apache-2.0: aiofiles, aiohttp (Apache-2.0 AND MIT, with the MIT llhttp
  parser), aiosignal, frozenlist, google-crc32c, msgpack, multidict,
  propcache, pyOpenSSL, watchdog, yarl; prometheus-client (Apache-2.0 AND
  BSD-2-Clause); cryptography (Apache-2.0 OR BSD-3-Clause).
- MIT: attrs, pip, pulsectl, pulsectl-asyncio, pyee, uvloop; cffi (MIT-0);
  Pillow (MIT-CMU).
- BSD: idna, psutil, pycparser, pylibsrtp (BSD-3-Clause), nvidia-ml-py (BSD).
- Others: dnspython (ISC), aiohappyeyeballs and typing-extensions (PSF-2.0).

pixelflux, pcmflux and Pillow bundle native libraries in their `*.libs/`
directories, among them x264 and x265 (GPL-2.0-or-later), libde265, libpulse,
libsndfile, libgcrypt, libsystemd and libdbus (LGPL), and libvpx, dav1d,
SVT-AV1, libjpeg-turbo, libwebp, libavif, libpng, libtiff, OpenJPEG, FreeType,
HarfBuzz, Little CMS, FLAC, Ogg/Vorbis, zstd, lz4, xz and brotli under their
own permissive licenses. Their notices are those of the upstream projects,
as distributed in the Selkies release.

---

## playwright-cli and playwright-core (Apache-2.0)

The bundled driver behind `cuttle pw` and `cuttle jev-browse` is Microsoft's
`@playwright/cli` 0.1.23, installed at image build time from npm (the `driver`
stage of `ops/docker/Dockerfile`) together with its two dependencies,
`playwright` and `playwright-core` (1.65.0-alpha-2026-10-30 at that pin). All
three declare `Apache-2.0` in their `package.json`, copyright Microsoft
Corporation. They ship unmodified under `/opt/playwright-cli` in the image, each
with its `LICENSE`; `playwright` and `playwright-core` also carry their `NOTICE`
(Puppeteer-derived code, Apache-2.0) and `ThirdPartyNotices.txt` alongside.
Full license text: https://www.apache.org/licenses/LICENSE-2.0

```
Playwright
Copyright (c) Microsoft Corporation

This software contains code derived from the Puppeteer project (https://github.com/puppeteer/puppeteer),
available under the Apache 2.0 license (https://github.com/puppeteer/puppeteer/blob/master/LICENSE).
```

---

## Node.js (MIT, plus bundled dependencies)

The driver is a Node package, so the image ships the `node` binary from the
official `node:22-trixie-slim` image (`/usr/local/bin/node`; npm is not
copied). Node.js is MIT-licensed; the binary also statically includes V8,
OpenSSL, ICU, libuv, llhttp, zlib and other dependencies under their own
permissive licenses. The image carries the binary only, not Node's `LICENSE`
file; the full text, with every bundled dependency's license, is at
https://github.com/nodejs/node/blob/v22.x/LICENSE

---

## Persona font packs

Each image ships the font pack of its persona under `/opt/personafonts`
(amd64 = Windows, arm64 = macOS). The packs are built at image build time in the
`personafonts-*` stages of `ops/docker/Dockerfile` from Debian trixie font
packages and one pinned release of Selawik: `scripts/rename-fonts.py` rewrites
only the family, full, PostScript and unique-ID `name` records to the family
each font stands in for, and for most families stamps the real font's advance
widths, vertical metrics, kerning pairs and tracking (integers only) from
`ops/docker/macfonts/metrics.json` or `ops/docker/winfonts/metrics.json`,
rescaling the free font to the real font's units-per-em first. The fonts'
copyright and license records are left as shipped. No proprietary Microsoft or
Apple font software is included, and no renamed font uses its source's Reserved
Font Name. The Windows mapping and provenance are in
`ops/docker/winfonts/README.md`.

| Source font (Debian package) | Stands in for | License (Debian `copyright`) |
|---|---|---|
| Liberation Sans/Serif/Mono (`fonts-liberation2`) | Arial, Times New Roman, Courier New; macOS also Times, Courier, Helvetica, Helvetica Neue, Arial Unicode MS, STIX Two Math, STIX Two Text, Noto Serif Yezidi | SIL OFL 1.1 |
| Carlito (`fonts-crosextra-carlito`) | Windows: Calibri, Segoe UI Italic and Bold Italic, Tahoma, Trebuchet MS; macOS: Tahoma, Trebuchet MS, Gill Sans | SIL OFL 1.1 |
| Selawik 1.01 ([microsoft/Selawik](https://github.com/microsoft/Selawik/releases/tag/1.01) release zip, sha256-pinned) | Segoe UI Regular and Bold (Windows only) | SIL OFL 1.1, Reserved Font Name "Selawik" |
| Caladea (`fonts-crosextra-caladea`) | Windows: Cambria, Georgia; macOS: Georgia, Apple Chancery, Luminari, American Typewriter | SIL OFL 1.1 |
| Noto Color Emoji (`fonts-noto-color-emoji`) | Segoe UI Emoji; macOS: Apple Color Emoji | SIL OFL 1.1 |
| WenQuanYi Zen Hei (`fonts-wqy-zenhei`) | Microsoft YaHei; macOS: PingFang SC/TC/HK, Hiragino Sans | GPL-2 with font embedding exception, and the M+ FONTS License |
| IPAGothic, IPAPGothic (`fonts-ipafont-gothic`) | MS Gothic, Yu Gothic (Windows only) | IPA Font License 1.0 |
| Loma (`fonts-tlwg-loma-otf`) | Leelawadee UI (Windows only) | GPL-2+ with font exception |
| DejaVu Sans, DejaVu Sans Mono (`fonts-dejavu-core`) | Verdana; Windows: Consolas, Lucida Console, Impact, Segoe UI Symbol; macOS: Lucida Grande, Geneva, Menlo, Monaco, Papyrus, Kohinoor Devanagari, InaiMathi, Galvji, Mukta Mahee, Noto Sans Gunjala Gondi, Noto Sans Masaram Gondi, Apple SD Gothic Neo | Bitstream Vera Fonts license (DejaVu changes public domain) |
| Inter (`fonts-inter`) | macOS only: Avenir, Avenir Next, Futura, and the system-ui face under an internal family name | SIL OFL 1.1 |
| Comic Neue (`fonts-comic-neue`) | Comic Sans MS (Windows); macOS: SignPainter | SIL OFL 1.1 |
| Lato (`fonts-lato`) | Candara (Windows only) | SIL OFL 1.1 |
| Gentium Plus, Gentium Book Plus (`fonts-sil-gentiumplus`) | Constantia; the Latin of Javanese Text (Windows only) | SIL OFL 1.1, Reserved Font Name "Gentium" |
| Open Sans (`fonts-open-sans`) | Corbel (Windows only) | Apache-2.0 |
| Roboto, Roboto Condensed (`fonts-roboto-unhinted`) | Lucida Sans Unicode, Bahnschrift (Windows only) | Apache-2.0 |
| Abyssinica SIL (`fonts-sil-abyssinica`) | Ebrima (Windows only) | SIL OFL 1.1, Reserved Font Name "Abyssinica" |
| Andika (`fonts-sil-andika`) | Segoe Print (Windows only) | SIL OFL 1.1, Reserved Font Name "Andika" |
| Charis SIL (`fonts-sil-charis`) | Sitka Small (Windows only) | SIL OFL 1.1, Reserved Font Name "Charis" |
| Padauk (`fonts-sil-padauk`) | Myanmar Text (Windows only) | SIL OFL 1.1 |
| TeX Gyre Heros Cn, Pagella, Chorus (`fonts-texgyre`) | Franklin Gothic, Palatino Linotype, Segoe Script (Windows only) | GUST Font License |
| Linux Libertine O (`fonts-linuxlibertine`) | Gabriola (Windows only) | SIL OFL 1.1 or GPL-2+ with font exception |
| VL PGothic (`fonts-vlgothic`) | MS PGothic (Windows only) | BSD-3-Clause and the M+ FONTS License |
| IPAPMincho (`fonts-ipafont-mincho`) | the Latin of PMingLiU-ExtB (Windows only) | IPA Font License 1.0 |
| NanumGothic, NanumBarunGothic, NanumMyeongjo, NanumSquare (`fonts-nanum`) | Malgun Gothic, MS UI Gothic; the Latin of SimSun-ExtB, MingLiU-ExtB (Windows only) | SIL OFL 1.1 |
| WenQuanYi Micro Hei, Micro Hei Mono (`fonts-wqy-microhei`) | Microsoft JhengHei, Microsoft JhengHei UI (Windows only) | Apache-2.0 |
| AR PL UMing CN (`fonts-arphic-uming`), AR PL UKai HK (`fonts-arphic-ukai`) | SimSun; the Latin of MingLiU_HKSCS-ExtB (Windows only) | Arphic Public License |
| Noto Sans, Noto Serif, Noto Sans/Serif Display and the Noto Sans Thaana, Yi, Mongolian, Tai Le, New Tai Lue, PhagsPa, Javanese, Cherokee, Canadian Aboriginal, Symbols 2 and Noto Serif Tibetan faces (`fonts-noto-core`) | Microsoft Sans Serif, and merged into MV Boli, Microsoft Yi Baiti, Mongolian Baiti, Microsoft Tai Le, Microsoft New Tai Lue, Microsoft PhagsPa, Javanese Text, Gadugi, Microsoft Himalaya, Webdings, Marlett (Windows only) | SIL OFL 1.1 |
| DejaVu Sans/Serif Condensed, DejaVu Sans ExtraLight, DejaVu Math TeX Gyre (`fonts-dejavu-extra`); DejaVu Serif and DejaVu Sans (`fonts-dejavu-core`) | Cambria Math; Sylfaen, Symbol; the Latin of Microsoft Yi Baiti, Mongolian Baiti, Microsoft Himalaya (Windows only) | Bitstream Vera Fonts license; DejaVu Math TeX Gyre: GUST Font License |

Both packs also carry `cuttle-null`, a glyphless sink font generated by
`scripts/make-null-font.py` (cuttle's own, MIT).

License texts:

- SIL Open Font License 1.1: https://openfontlicense.org
- GPL-2 with the font embedding exception, and the M+ FONTS License:
  https://sources.debian.org/src/fonts-wqy-zenhei/0.9.45-8/debian/copyright/
- IPA Font License 1.0: https://opensource.org/license/ipafont-html
- GPL-2+ with font exception (TLWG):
  https://sources.debian.org/src/fonts-tlwg/1:0.7.3-1/debian/copyright/
- Bitstream Vera Fonts license (DejaVu):
  https://dejavu-fonts.github.io/License.html
- Apache License 2.0: https://www.apache.org/licenses/LICENSE-2.0
- GUST Font License (TeX Gyre): https://www.gust.org.pl/projects/e-foundry/licenses
- Arphic Public License:
  https://sources.debian.org/src/fonts-arphic-uming/0.2.20080216.2-11/debian/copyright/
- VL Gothic (BSD-3-Clause and M+ FONTS License):
  https://sources.debian.org/src/fonts-vlgothic/20220612-1/debian/copyright/

---

## Debian packages

The runtime image is `debian:trixie-slim` plus Debian packages (Chromium's
system libraries, Xvfb, openbox, fontconfig, tini, curl and others, listed in
`ops/docker/Dockerfile`). Each is used unmodified under its own license, and
its copyright file ships in the image at `/usr/share/doc/<package>/copyright`.
