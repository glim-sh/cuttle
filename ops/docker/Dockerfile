# syntax=docker/dockerfile:1
# cuttle: a browser for agents (stealth-Chromium CDP multiplexer).
#
# The CDP multiplexer (`cuttle serve`) spawns one stealth Chrome per fingerprint
# seed, routing per-seed identity (fingerprint, proxy, geoip) over CDP. The
# Chrome engine is our own FREE stealth-Chromium build (ungoogled-chromium + our
# patch series forked from clark's stealth5, built by packages/browser at the
# version pinned in its versions.env), baked in as a prebuilt binary selected via
# CUTTLE_BROWSER_BINARY. No proprietary binary.
#
# The daemon is a single static Go binary with no Python dependency of its own.
# The RUNTIME image is not Python-free, though: openbox (needed for headed mode)
# depends on python3-minimal, so python3 is present at runtime. Verified with
# `apt-cache rdepends --installed python3`.
# Multi-arch: linux/amd64 presents a Windows persona (the production/remote
# image); linux/arm64 presents a macOS persona so it runs native (no emulation)
# in Docker on Apple Silicon. Build per-arch via buildx (see the Justfile).

# --- Go builder: the static `cuttle` binary. -------------------------------
# Pin to the native build host ($BUILDPLATFORM) and let Go cross-compile to
# $TARGETARCH (CGO off) - so the arm64 image's binary builds natively instead of
# under QEMU emulation on an amd64 runner.
FROM --platform=$BUILDPLATFORM golang:1.27-trixie AS builder
WORKDIR /src
COPY packages/cuttle/go.mod packages/cuttle/go.sum ./
RUN go mod download
COPY packages/cuttle/ .
ARG VERSION=dev
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
      go build -trimpath \
      -ldflags="-s -w -X github.com/glim-sh/cuttle/internal/cli.version=${VERSION}" \
      -o /out/cuttle ./cmd/cuttle

# --- Browser engine download stages. ---------------------------------------
# Each engine lives in its own stage so its cache is keyed only on its own
# tag+checksum ARGs: it downloads in parallel with the apt/builder stages and an
# apt package bump never re-downloads a ~200MB browser. BuildKit fetches the URL
# itself (no curl in the stage) and verifies the pinned sha256 via --checksum.

# Our stealth-Chromium (ungoogled-chromium + the clark-derived patch series,
# built by packages/browser). One bundle per target arch, pulled from
# our GitHub release and pinned by sha256 (same ADD --checksum pattern the clark
# download used). BROWSER_URL_BASE is overridable so a local pre-publish build
# can point ADD at a file server serving <base>/<tag>/<asset> with the same sha.
# amd64 -> Windows persona; arm64 -> macOS persona (packages/cuttle/internal/fingerprint/args.go).
FROM debian:trixie-slim AS browser-amd64
ARG BROWSER_URL_BASE=https://github.com/glim-sh/cuttle/releases/download
ARG BROWSER_TAG=browser-v158.0.8127.107-3
ADD --checksum=sha256:97c84a09f66242452cb21a8090f939342c56229df90da79feceb933ab37b4f3c \
    ${BROWSER_URL_BASE}/${BROWSER_TAG}/stealth-chromium-linux-x64.tar.gz /tmp/browser.tgz
RUN mkdir -p /opt/browser && tar -xzf /tmp/browser.tgz -C /opt/browser && rm /tmp/browser.tgz \
    && test -x /opt/browser/chrome

FROM debian:trixie-slim AS browser-arm64
ARG BROWSER_URL_BASE=https://github.com/glim-sh/cuttle/releases/download
ARG BROWSER_TAG=browser-v158.0.8127.107-3
ADD --checksum=sha256:87cff2fcd764e782026bb7a18284ef71d5548d79f421cdd2055d09582481bf57 \
    ${BROWSER_URL_BASE}/${BROWSER_TAG}/stealth-chromium-linux-arm64.tar.gz /tmp/browser.tgz
RUN mkdir -p /opt/browser && tar -xzf /tmp/browser.tgz -C /opt/browser && rm /tmp/browser.tgz \
    && test -x /opt/browser/chrome

# Select the bundle matching the build's target arch (TARGETARCH is a BuildKit
# predefined arg, set from --platform / the host).
FROM browser-${TARGETARCH} AS browser

# The takeover viewer, Selkies, as the project's own Debian trixie .deb per
# arch (the runtime base), pinned by sha256 like the browser above. The sha256
# values are the release assets' digests (`gh release view <tag> -R
# selkies-project/selkies --json assets`); a bump changes the version and the
# sha256 in both stages.
FROM scratch AS selkies-amd64
ARG SELKIES_VERSION=2.2.1
ADD --checksum=sha256:c59c3e5a528778d80f09daa552faae9b0c0cfae853c3ebbb380d8e6a850eb43d \
    https://github.com/selkies-project/selkies/releases/download/${SELKIES_VERSION}/selkies-${SELKIES_VERSION}-debiantrixie-amd64.deb /selkies.deb

FROM scratch AS selkies-arm64
ARG SELKIES_VERSION=2.2.1
ADD --checksum=sha256:f5b422b470a05360e1f908b14f945c31f65c43e53bee43e4b0aceb887a334a0d \
    https://github.com/selkies-project/selkies/releases/download/${SELKIES_VERSION}/selkies-${SELKIES_VERSION}-debiantrixie-arm64.deb /selkies.deb

FROM selkies-${TARGETARCH} AS selkies


# --- playwright-cli driver: the bundled agent driver + its Node runtime. ----
# An npm package with no standalone binary, so Node ships with it. Deliberately
# NOT pinned to $BUILDPLATFORM like the Go builder: the node binary is copied
# into the runtime image, so it has to be the TARGET arch. The version is a
# duplicated literal (a Dockerfile ARG cannot read packages/browser/versions.env);
# a Go test fails if the two drift.
FROM node:22-trixie-slim AS driver
ARG PLAYWRIGHT_CLI_VERSION=0.1.23
ARG PLAYWRIGHT_CORE_VERSION=1.65.0
# No playwright browser is ever downloaded, here or at runtime: the only browser
# is our stealth-Chromium, which the driver reaches over CDP.
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 NO_UPDATE_NOTIFIER=1
# Replace the CLI's prerelease dependency until it ships the Node-side settle wait.
# Install in its own tree so both the CLI and the MCP child resolve the fixed core.
RUN npm install -g --prefix=/opt/playwright-cli \
      @playwright/cli@${PLAYWRIGHT_CLI_VERSION} \
    && npm install --prefix=/opt/playwright-cli/lib/node_modules/@playwright/cli --save-exact --omit=dev \
      playwright@${PLAYWRIGHT_CORE_VERSION} playwright-core@${PLAYWRIGHT_CORE_VERSION} \
    && npm cache clean --force \
    && /opt/playwright-cli/bin/playwright-cli --version \
    && test -f /opt/playwright-cli/lib/node_modules/@playwright/cli/node_modules/playwright/cli.js


# --- Font pack builder: Windows-family fonts (discarded from the runtime). --
# A Windows persona must expose Windows font FAMILY NAMES to enumeration probes
# (canvas measureText / CSS matching) while still rendering real glyphs - incl.
# color emoji and CJK, whose pixel output aggressive anti-bot sites (Kasada/
# Akamai) hash and compare against real browsers. So we take free, metric- or
# coverage-compatible fonts and rewrite their `name` table to the Windows family
# they stand in for (Liberation->Arial/Times New Roman/Courier New, Carlito->
# Calibri/Segoe UI italics, Selawik->Segoe UI, Caladea->Cambria, Noto Color
# Emoji->Segoe UI Emoji, WenQuanYi Zen Hei->Microsoft YaHei, IPAGothic->Yu
# Gothic/MS Gothic, Loma->Leelawadee UI).
# Families with no metric-compatible free font are also re-widthed to the real
# font's advances, vertical metrics and kerning (--metrics; see
# ops/docker/winfonts/README.md for the full mapping).
# Renaming needs python3+fonttools, kept entirely in this stage so the font
# toolchain does not ship. (This does not make the runtime Python-free - openbox
# pulls in python3-minimal regardless; see the note at the top of this file.) Also builds `cuttle-null`, a glyphless sink font that
# 50-block-linux-aliases.conf points the Linux family names at (see that file).
FROM --platform=$BUILDPLATFORM debian:trixie-slim AS fontbase
RUN apt-get update && apt-get install -y --no-install-recommends \
      python3 python3-fonttools fontconfig \
      fonts-liberation2 fonts-crosextra-carlito fonts-crosextra-caladea \
      fonts-dejavu-core fonts-inter fonts-comic-neue \
      fonts-noto-color-emoji fonts-wqy-zenhei fonts-ipafont-gothic fonts-tlwg-loma-otf \
    && rm -rf /var/lib/apt/lists/*
COPY scripts/rename-fonts.py /tmp/rename-fonts.py
COPY scripts/make-null-font.py /tmp/make-null-font.py
COPY ops/docker/macfonts/metrics.json /tmp/macfonts-metrics.json
# Each persona's pack is built in its own stage writing the SAME path, and only
# the matching one is copied into the image. Building both into one stage and
# copying both shipped the other persona's pack as dead weight - measured 45.8 MB
# in the arm64 image and 76.5 MB in the amd64 one, unreachable either way because
# args.go picks the dir from GOARCH.
FROM fontbase AS personafonts-amd64
# "Segoe UI" is also CSS system-ui on Windows (patch 0063), so it carries Segoe
# UI's own advance widths, vertical metrics and kerning pairs (integers only, see
# scripts/extract-font-metrics.py). Regular and Bold come from Selawik,
# Microsoft's OFL Segoe UI stand-in (same Latin advances, Segoe-like outlines);
# Selawik has no italics, so those are Carlito re-widthed.
ADD --checksum=sha256:3f62c51e05e3b5a1e6241cf92a371f0be2ea1183aa87b30718bbd40832a8d423 \
    https://github.com/microsoft/Selawik/releases/download/1.01/Selawik_Release.zip /tmp/selawik.zip
COPY ops/docker/winfonts/metrics.json /tmp/winfonts-metrics.json
# Stand-ins for the rest of a stock Windows 10/11 core font set (families every
# install has; a checker that knows that set reads a missing one as "not Windows").
# Build-stage only, like fontbase: only the renamed copies below ship.
# Every family gets its own Latin metrics: real fonts never share them, and a
# checker that finds two families measuring alike counts one as a substitute.
# The real fonts for minority scripts carry Latin as well; Noto's script faces do
# not, so each is merged onto a different Latin face (rescaled to their 1000 upem)
# before the rename. The -ExtB families exist for CJK Extension B, which no free
# font here covers, so they keep the Latin of a distinct CJK font only. These
# stand-ins keep their source metrics: winfonts/metrics.json has no entries for them.
RUN apt-get update && apt-get install -y --no-install-recommends \
      fonts-noto-core fonts-lato fonts-open-sans fonts-roboto-unhinted fonts-texgyre fonts-dejavu-extra \
      fonts-sil-gentiumplus fonts-sil-charis fonts-sil-andika fonts-sil-abyssinica fonts-sil-padauk \
      fonts-linuxlibertine fonts-nanum fonts-vlgothic fonts-ipafont-mincho \
      fonts-arphic-uming fonts-arphic-ukai fonts-wqy-microhei \
    && rm -rf /var/lib/apt/lists/*
RUN set -e; mkdir -p /opt/personafonts; \
    W=/tmp/winfonts-metrics.json; \
    L="$(dirname "$(fc-list | grep -m1 -i LiberationSans-Regular | cut -d: -f1)")"; \
    X="$(dirname "$(fc-list | grep -m1 -i Carlito-Regular | cut -d: -f1)")"; \
    D="$(dirname "$(fc-list | grep -m1 -i DejaVuSans.ttf | cut -d: -f1)")"; \
    C="$(dirname "$(fc-list | grep -m1 -i ComicNeue-Regular | cut -d: -f1)")"; \
    for s in Regular Bold Italic BoldItalic; do \
      python3 /tmp/rename-fonts.py "$L/LiberationSans-$s.ttf"  "Arial"           "/opt/personafonts/arial-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$L/LiberationSerif-$s.ttf" "Times New Roman" "/opt/personafonts/times-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$L/LiberationMono-$s.ttf"  "Courier New"     "/opt/personafonts/cour-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"         "Calibri"         "/opt/personafonts/calibri-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$X/Caladea-$s.ttf"         "Cambria"         "/opt/personafonts/cambria-$s.ttf"; \
    done; \
    python3 -m zipfile -e /tmp/selawik.zip /tmp/selawik; \
    python3 /tmp/rename-fonts.py /tmp/selawik/selawk.ttf  "Segoe UI" /opt/personafonts/segoeui-Regular.ttf    --metrics $W --metrics-key "Segoe UI"; \
    python3 /tmp/rename-fonts.py /tmp/selawik/selawkb.ttf "Segoe UI" /opt/personafonts/segoeui-Bold.ttf       --metrics $W --metrics-key "Segoe UI Bold"; \
    python3 /tmp/rename-fonts.py "$X/Carlito-Italic.ttf"     "Segoe UI" /opt/personafonts/segoeui-Italic.ttf     --metrics $W --metrics-key "Segoe UI Italic"; \
    python3 /tmp/rename-fonts.py "$X/Carlito-BoldItalic.ttf" "Segoe UI" /opt/personafonts/segoeui-BoldItalic.ttf --metrics $W --metrics-key "Segoe UI Bold Italic"; \
    for s in Regular Bold; do \
      b=; [ $s = Bold ] && b=-Bold; \
      python3 /tmp/rename-fonts.py "$D/DejaVuSans$b.ttf"      "Verdana"       "/opt/personafonts/verdana-$s.ttf"  --metrics $W --metrics-key "Verdana${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"        "Tahoma"        "/opt/personafonts/tahoma-$s.ttf"   --metrics $W --metrics-key "Tahoma${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"        "Trebuchet MS"  "/opt/personafonts/trebuc-$s.ttf"   --metrics $W --metrics-key "Trebuchet MS${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$X/Caladea-$s.ttf"        "Georgia"       "/opt/personafonts/georgia-$s.ttf"  --metrics $W --metrics-key "Georgia${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$D/DejaVuSansMono$b.ttf"  "Consolas"      "/opt/personafonts/consola-$s.ttf"  --metrics $W --metrics-key "Consolas${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$C/ComicNeue-$s.otf"      "Comic Sans MS" "/opt/personafonts/comic-$s.otf"    --metrics $W --metrics-key "Comic Sans MS${b:+ Bold}"; \
    done; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSansMono.ttf"  "Lucida Console"  /opt/personafonts/lucon.ttf    --metrics $W; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSans-Bold.ttf" "Impact"          /opt/personafonts/impact.ttf   --metrics $W; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSans.ttf"      "Segoe UI Symbol" /opt/personafonts/seguisym.ttf --metrics $W; \
    python3 /tmp/rename-fonts.py /usr/share/fonts/truetype/noto/NotoColorEmoji.ttf "Segoe UI Emoji" /opt/personafonts/segoeuiemoji.ttf; \
    python3 /tmp/rename-fonts.py /usr/share/fonts/truetype/wqy/wqy-zenhei.ttc     "Microsoft YaHei" /opt/personafonts/msyahei.ttf --ttc-index 0; \
    python3 /tmp/rename-fonts.py /usr/share/fonts/opentype/ipafont-gothic/ipagp.ttf "Yu Gothic" /opt/personafonts/yugothic.ttf; \
    python3 /tmp/rename-fonts.py /usr/share/fonts/opentype/ipafont-gothic/ipag.ttf  "MS Gothic" /opt/personafonts/msgothic.ttf; \
    for f in Loma:Regular Loma-Bold:Bold Loma-Oblique:Italic Loma-BoldOblique:BoldItalic; do \
      python3 /tmp/rename-fonts.py "/usr/share/fonts/opentype/tlwg/${f%%:*}.otf" "Leelawadee UI" "/opt/personafonts/leelawadeeui-${f##*:}.otf"; \
    done; \
    N=/usr/share/fonts/truetype/noto; G=/usr/share/texmf/fonts/opentype/public/tex-gyre; T=/usr/share/fonts/truetype; \
    O=/opt/personafonts; R="python3 /tmp/rename-fonts.py"; \
    $R "$D/DejaVuMathTeXGyre.ttf"                                       "Cambria Math"         $O/cambriamath.ttf; \
    $R "$T/lato/Lato-Regular.ttf"                                       "Candara"              $O/candara.ttf; \
    $R "$T/gentiumplus/GentiumPlus-Regular.ttf"                         "Constantia"           $O/constan.ttf; \
    $R "$T/open-sans/OpenSans-Regular.ttf"                              "Corbel"               $O/corbel.ttf; \
    $R "$T/abyssinica/AbyssinicaSIL-Regular.ttf"                        "Ebrima"               $O/ebrima.ttf; \
    $R "$G/texgyreheroscn-regular.otf"                                  "Franklin Gothic"      $O/framd.otf; \
    $R /usr/share/fonts/opentype/linux-libertine/LinLibertine_R.otf     "Gabriola"             $O/gabriola.otf; \
    $R "$T/roboto/unhinted/RobotoTTF/Roboto-Regular.ttf"                "Lucida Sans Unicode"  $O/l_10646.ttf; \
    $R "$T/vlgothic/VL-PGothic-Regular.ttf"                             "MS PGothic"           $O/mspgothic.ttf; \
    $R "$T/nanum/NanumBarunGothic.ttf"                                  "MS UI Gothic"         $O/msuigothic.ttf; \
    $R "$T/nanum/NanumGothic.ttf"                                       "Malgun Gothic"        $O/malgun.ttf; \
    $R "$T/wqy/wqy-microhei.ttc" "Microsoft JhengHei"    $O/msjh.ttf   --ttc-index 0; \
    $R "$T/wqy/wqy-microhei.ttc" "Microsoft JhengHei UI" $O/msjhui.ttf --ttc-index 1; \
    $R "$N/NotoSans-Regular.ttf"                                        "Microsoft Sans Serif" $O/micross.ttf; \
    $R "$T/arphic/uming.ttc"                                            "SimSun"               $O/simsun.ttf --ttc-index 0; \
    $R "$G/texgyrepagella-regular.otf"                                  "Palatino Linotype"    $O/pala.otf; \
    $R "$T/andika/Andika-Regular.ttf"                                   "Segoe Print"          $O/segoepr.ttf; \
    $R "$G/texgyrechorus-mediumitalic.otf"                              "Segoe Script"         $O/segoesc.otf; \
    $R "$T/charis/CharisSIL-Regular.ttf"                                "Sitka Small"          $O/sitka.ttf; \
    $R "$D/DejaVuSerif.ttf"                                             "Sylfaen"              $O/sylfaen.ttf; \
    $R "$D/DejaVuSans.ttf"                                              "Symbol"               $O/symbol.ttf; \
    $R "$T/padauk/Padauk-Regular.ttf"                                   "Myanmar Text"         $O/mmrtext.ttf; \
    $R "$T/roboto/unhinted/RobotoCondensed-Regular.ttf"                 "Bahnschrift"          $O/bahnschrift.ttf; \
    for e in "SimSun-ExtB|simsunb|$T/nanum/NanumMyeongjo.ttf|0" "MingLiU-ExtB|mingliub|$T/nanum/NanumSquareR.ttf|0" \
             "PMingLiU-ExtB|pmingliub|/usr/share/fonts/opentype/ipafont-mincho/ipamp.ttf|0" "MingLiU_HKSCS-ExtB|mingliub-hk|$T/arphic/ukai.ttc|1"; do \
      fam=${e%%|*}; rest=${e#*|}; file=${rest%%|*}; rest=${rest#*|}; src=${rest%%|*}; i=${rest#*|}; \
      python3 -m fontTools.subset "$src" --font-number="$i" --unicodes=U+0020-007E,U+00A0-00FF \
        --layout-features='*' --name-IDs='*' --output-file="/tmp/$file.ttf"; \
      $R "/tmp/$file.ttf" "$fam" "$O/$file.ttf"; \
    done; \
    merge() { out=$1; shift; python3 -c 'import sys; from fontTools.ttLib import TTFont; from fontTools.ttLib.scaleUpem import scale_upem; from fontTools.merge import Merger, Options; b = TTFont(sys.argv[2]); b["head"].unitsPerEm == 1000 or scale_upem(b, 1000); b.save("/tmp/merge-base.ttf"); Merger(options=Options(drop_tables=["vhea", "vmtx", "kern", "MATH"])).merge(["/tmp/merge-base.ttf"] + sys.argv[3:]).save(sys.argv[1])' "$out" "$@"; }; \
    for m in "mvboli|MV Boli|$N/NotoSansDisplay-Regular.ttf|NotoSansThaana" "msyi|Microsoft Yi Baiti|$D/DejaVuSansCondensed.ttf|NotoSansYi" \
             "monbaiti|Mongolian Baiti|$D/DejaVuSerifCondensed.ttf|NotoSansMongolian" "taile|Microsoft Tai Le|$N/NotoSerifDisplay-Regular.ttf|NotoSansTaiLe" \
             "ntailu|Microsoft New Tai Lue|$N/NotoSansDisplay-Bold.ttf|NotoSansNewTaiLue" "phagspa|Microsoft PhagsPa|$N/NotoSans-Bold.ttf|NotoSansPhagsPa" \
             "javatext|Javanese Text|$T/gentiumplus/GentiumBookPlus-Regular.ttf|NotoSansJavanese" \
             "gadugi|Gadugi|$N/NotoSerifDisplay-Bold.ttf|NotoSansCherokee NotoSansCanadianAboriginal" \
             "himalaya|Microsoft Himalaya|$D/DejaVuSans-ExtraLight.ttf|NotoSerifTibetan" \
             "webdings|Webdings|$N/NotoSerif-Bold.ttf|NotoSansSymbols2" "marlett|Marlett|$N/NotoSerif-Regular.ttf|NotoSansSymbols2"; do \
      file=${m%%|*}; rest=${m#*|}; fam=${rest%%|*}; rest=${rest#*|}; base=${rest%%|*}; scripts=${rest#*|}; \
      set -- "$base"; for f in $scripts; do set -- "$@" "$N/$f-Regular.ttf"; done; \
      merge "/tmp/$file.ttf" "$@"; $R "/tmp/$file.ttf" "$fam" "$O/$file.ttf"; \
    done; \
    python3 /tmp/make-null-font.py /opt/personafonts/cuttle-null.ttf; \
    echo "persona fonts (windows):"; fc-scan --format='%{family[0]}\n' /opt/personafonts/* | sort -u


FROM fontbase AS personafonts-arm64
# The macOS counterpart of the pack above, for the arm64/macOS persona. Apple's
# fonts are not redistributable (and their EULA forbids use on a non-Apple OS at
# all), so the families a macOS fingerprint exposes are rebuilt from the same free
# fonts, renamed, and - for the families with no metric-compatible free
# equivalent - RE-WIDTHED to Apple's advance widths from the checked-in metrics
# table (integers only, see scripts/extract-font-metrics.py). Without the
# re-widthing a detector's measureText comparison still separates them.
#
# Avenir, Avenir Next and Futura are Inter re-widthed the same way; Verdana is
# DejaVu Sans, the closest free face in design (all re-widthed to the real font).
# The loop near the end adds Mac Chrome's cursive/fantasy/math defaults and the
# faces font-detection scripts probe for (FingerprintJS by rendered width,
# CreepJS by local() full name), each re-widthed and carrying the real face's
# full and PostScript names.
#
# Menlo <- DejaVu Sans Mono is a freebie: Menlo derives from Bitstream Vera Sans
# Mono, DejaVu's ancestor, so the two are already metric-identical.
#
# Not faked by name: SF Pro / SF Mono / New York. Stock macOS exposes those only
# as hidden ".SFNS-*" system faces, so a real Mac answers "absent" for them -
# shipping them would CREATE a tell. Real Chrome does not recognise
# -apple-system either; it falls back like any unknown family.
#
# CSS system-ui (and BlinkMacSystemFont) is SF Pro on a real Mac. It is served
# by sysui-q7k2: Inter re-widthed to SF Pro Text (the optical size Chrome uses
# up to 17px), carrying SF's per-size tracking. The name is internal - patch
# 0063 maps system-ui onto it and answers "absent" to any direct request for it.
RUN set -e; mkdir -p /opt/personafonts; \
    M=/tmp/macfonts-metrics.json; \
    L="$(dirname "$(fc-list | grep -m1 -i LiberationSans-Regular | cut -d: -f1)")"; \
    X="$(dirname "$(fc-list | grep -m1 -i Carlito-Regular | cut -d: -f1)")"; \
    D="$(dirname "$(fc-list | grep -m1 -i DejaVuSans.ttf | cut -d: -f1)")"; \
    C="$(dirname "$(fc-list | grep -m1 -i ComicNeue-Regular | cut -d: -f1)")"; \
    I=/usr/share/fonts/opentype/inter; \
    for s in Regular Bold Italic BoldItalic; do \
      python3 /tmp/rename-fonts.py "$L/LiberationSans-$s.ttf"  "Arial"           "/opt/personafonts/arial-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$L/LiberationSerif-$s.ttf" "Times New Roman" "/opt/personafonts/timesnr-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$L/LiberationMono-$s.ttf"  "Courier New"     "/opt/personafonts/couriernew-$s.ttf"; \
    done; \
    for s in Italic BoldItalic; do \
      python3 /tmp/rename-fonts.py "$L/LiberationSerif-$s.ttf" "Times"           "/opt/personafonts/times-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$L/LiberationMono-$s.ttf"  "Courier"         "/opt/personafonts/courier-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"         "Tahoma"          "/opt/personafonts/tahoma-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"         "Trebuchet MS"    "/opt/personafonts/trebuchet-$s.ttf"; \
      python3 /tmp/rename-fonts.py "$X/Caladea-$s.ttf"         "Georgia"         "/opt/personafonts/georgia-$s.ttf"; \
    done; \
    for s in Regular Bold; do \
      b=; [ $s = Bold ] && b=-Bold; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"         "Tahoma"          "/opt/personafonts/tahoma-$s.ttf"    --metrics $M --metrics-key "Tahoma${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$X/Carlito-$s.ttf"         "Trebuchet MS"    "/opt/personafonts/trebuchet-$s.ttf" --metrics $M --metrics-key "Trebuchet MS${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$X/Caladea-$s.ttf"         "Georgia"         "/opt/personafonts/georgia-$s.ttf"   --metrics $M --metrics-key "Georgia${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$D/DejaVuSans$b.ttf"       "Verdana"         "/opt/personafonts/verdana-$s.ttf"   --metrics $M --metrics-key "Verdana${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$L/LiberationSerif-$s.ttf" "Times"           "/opt/personafonts/times-$s.ttf"     --metrics $M --metrics-key "Times${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$L/LiberationMono-$s.ttf"  "Courier"         "/opt/personafonts/courier-$s.ttf"   --metrics $M --metrics-key "Courier${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$L/LiberationSans-$s.ttf"  "Helvetica"       "/opt/personafonts/helvetica$b.ttf"  --metrics $M --metrics-key "Helvetica${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$L/LiberationSans-$s.ttf"  "Helvetica Neue"  "/opt/personafonts/helveticaneue$b.ttf" --metrics $M --metrics-key "Helvetica Neue${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$D/DejaVuSans$b.ttf"       "Lucida Grande"   "/opt/personafonts/lucidagrande$b.ttf" --metrics $M --metrics-key "Lucida Grande${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$I/Inter-$s.otf"           "Avenir"          "/opt/personafonts/avenir$b.otf"     --metrics $M --metrics-key "Avenir${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$I/Inter-$s.otf"           "Avenir Next"     "/opt/personafonts/avenirnext$b.otf" --metrics $M --metrics-key "Avenir Next${b:+ Bold}"; \
      python3 /tmp/rename-fonts.py "$I/Inter-$s.otf"           "Futura"          "/opt/personafonts/futura$b.otf"     --metrics $M --metrics-key "Futura${b:+ Bold}"; \
    done; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSans.ttf"             "Geneva"         /opt/personafonts/geneva.ttf         --metrics $M; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSansMono.ttf"         "Menlo"          /opt/personafonts/menlo.ttf          --metrics $M; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSansMono-Bold.ttf"    "Menlo"          /opt/personafonts/menlo-Bold.ttf; \
    python3 /tmp/rename-fonts.py "$D/DejaVuSansMono.ttf"         "Monaco"         /opt/personafonts/monaco.ttf         --metrics $M; \
    python3 /tmp/rename-fonts.py "$I/Inter-Regular.otf" "sysui-q7k2" /opt/personafonts/sysui.otf      --metrics $M --metrics-key "SF Pro Text"; \
    python3 /tmp/rename-fonts.py "$I/Inter-Bold.otf"    "sysui-q7k2" /opt/personafonts/sysui-Bold.otf --metrics $M --metrics-key "SF Pro Text Bold"; \
    python3 /tmp/rename-fonts.py /usr/share/fonts/truetype/noto/NotoColorEmoji.ttf "Apple Color Emoji" /opt/personafonts/applecoloremoji.ttf; \
    for e in \
      "Apple Chancery|Apple Chancery|$X/Caladea-Italic.ttf|applechancery.ttf" \
      "Papyrus|Papyrus|$D/DejaVuSans.ttf|papyrus.ttf" \
      "STIX Two Math|STIX Two Math|$L/LiberationSerif-Regular.ttf|stixtwomath.ttf" \
      "STIX Two Text|STIX Two Text|$L/LiberationSerif-Regular.ttf|stixtwotext.ttf" \
      "Arial Unicode MS|Arial Unicode MS|$L/LiberationSans-Regular.ttf|arialuni.ttf" \
      "Gill Sans|Gill Sans|$X/Carlito-Regular.ttf|gillsans.ttf" \
      "Kohinoor Devanagari Medium|Kohinoor Devanagari|$D/DejaVuSans.ttf|kohinoordevanagari.ttf" \
      "Luminari|Luminari|$X/Caladea-Regular.ttf|luminari.ttf" \
      "American Typewriter Semibold|American Typewriter|$X/Caladea-Bold.ttf|americantypewriter.ttf" \
      "SignPainter-HouseScript Semibold|SignPainter|$C/ComicNeue-Bold.otf|signpainter.otf" \
      "InaiMathi Bold|InaiMathi|$D/DejaVuSans-Bold.ttf|inaimathi.ttf" \
      "Galvji|Galvji|$D/DejaVuSans.ttf|galvji.ttf" \
      "MuktaMahee Regular|Mukta Mahee|$D/DejaVuSans.ttf|muktamahee.ttf" \
      "Noto Sans Gunjala Gondi|Noto Sans Gunjala Gondi|$D/DejaVuSans.ttf|notosansgunjalagondi.ttf" \
      "Noto Sans Masaram Gondi|Noto Sans Masaram Gondi|$D/DejaVuSans.ttf|notosansmasaramgondi.ttf" \
      "Noto Serif Yezidi|Noto Serif Yezidi|$L/LiberationSerif-Regular.ttf|notoserifyezidi.ttf" \
      "Apple SD Gothic Neo ExtraBold|Apple SD Gothic Neo|$D/DejaVuSans-Bold.ttf|applesdgothicneo.ttf"; do \
      IFS='|'; set -- $e; unset IFS; \
      python3 /tmp/rename-fonts.py "$3" "$2" "/opt/personafonts/$4" --metrics $M --metrics-key "$1"; \
    done; \
    for f in "PingFang SC:pingfangsc" "PingFang TC:pingfangtc" "PingFang HK:pingfanghk" "Hiragino Sans:hiraginosans"; do \
      python3 /tmp/rename-fonts.py /usr/share/fonts/truetype/wqy/wqy-zenhei.ttc "${f%%:*}" "/opt/personafonts/${f##*:}.ttf" --ttc-index 0; \
    done; \
    python3 /tmp/make-null-font.py /opt/personafonts/cuttle-null.ttf; \
    echo "persona fonts (macos):"; fc-scan --format='%{family[0]}\n' /opt/personafonts/* | sort -u


# Select the pack matching the build's target arch.
FROM personafonts-${TARGETARCH} AS personafonts

# --- Runtime: stealth-Chromium multiplexer. ---------------------------------
# Base is Debian trixie (same OS as golang:1.27-trixie and python:3.12-slim), so
# the Selkies trixie .deb and the font families match across stages.
FROM debian:trixie-slim

# Chromium system libs + headed-mode stack (Xvfb/openbox: headed Chrome is
# REQUIRED to clear escalated anti-bot challenges) + fontconfig
# + X debug tools (xwininfo/xdpyinfo/scrot: verify window
# mapping and grab the :99 display in-container) + bash (the entrypoint script).
# No nodejs from apt: the Node runtime for the bundled playwright-cli is copied
# from the `driver` stage below. Python is present only because openbox depends
# on python3-minimal (see the note at the top of this file); the daemon itself
# is a static Go binary and uses none of it. Deliberately NO system
# font packages: every glyph the persona is allowed to expose ships in the
# /opt/personafonts pack (built in the `personafonts-*` stages), and fontconfig is
# restricted to that dir below - so no Linux family name (Liberation/DejaVu/
# Noto/WenQuanYi/IPAGothic/Loma/Carlito/Caladea) can leak to font-enumeration.
RUN apt-get update && apt-get install -y --no-install-recommends \
      libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libcups2 \
      libdbus-1-3 libdrm2 libxkbcommon0 libatspi2.0-0 libxcomposite1 \
      libxdamage1 libxfixes3 libxrandr2 libgbm1 libpango-1.0-0 \
      libcairo2 libasound2 libx11-xcb1 libfontconfig1 libx11-6 \
      libxcb1 libxext6 libxshmfence1 libglib2.0-0 libgtk-3-0 \
      libpangocairo-1.0-0 libcairo-gobject2 libgdk-pixbuf-2.0-0 \
      libxss1 libxtst6 \
      fontconfig \
      xvfb xdotool openbox \
      x11-utils scrot bash tini \
      curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Openbox ships 4 virtual desktops and switches between them on scroll-over-root
# and pointer-at-screen-edge (rc.xml Desktop mousebinds + screenEdgeWarpTime). In
# the single-window takeover viewer that means a stray trackpad scroll or edge nudge
# strands the human on an empty desktop - a "black screen" while the browser is
# still running on desktop 1. Collapse to ONE desktop (nothing to switch to, so
# the switch binds become no-ops) and disable edge-warp. The greps fail the build
# if either tag ever moves, so an openbox update cannot silently restore the trap.
#
# The browser window is shared between the person in the viewer and every agent
# attached over CDP, so the window manager offers no way to close (or hide) it:
# the titlebar keeps only the icon and title (no iconify/maximize/close buttons),
# Alt+F4 is unbound, and the client menu (which has Close) is removed from every
# binding. Closing the last TAB still exits Chrome - the daemon relaunches it to a
# blank tab - but nothing in the viewer can end the process by accident.
#
# The browser window itself gets no decoration at all, border included. The
# daemon runs Chrome on the system frame (custom_chrome_frame=false), and any
# frame openbox draws around it is subtracted from innerWidth/innerHeight: its
# 1px border read outerWidth - innerWidth 2 where real maximized Chrome reads 0.
#
# rc-maximized.xml is the same config plus a maximize rule for tabbed browser
# windows (role "browser", so window.open popups keep their requested size). The
# entrypoint uses it only when the framebuffer is sized to the session window,
# writing the viewer's display padding into its one right margin.
RUN sed -i -E \
      -e 's#<number>[0-9]+</number>#<number>1</number>#' \
      -e 's#<screenEdgeWarpTime>[0-9]+</screenEdgeWarpTime>#<screenEdgeWarpTime>0</screenEdgeWarpTime>#' \
      -e 's#<titleLayout>[A-Z]+</titleLayout>#<titleLayout>NL</titleLayout>#' \
      -e 's#<keepBorder>yes</keepBorder>#<keepBorder>no</keepBorder>#' \
      -e 's#^</applications>#<application class="Chromium-browser"><decor>no</decor></application></applications>#' \
      -e '/<keybind key="A-F4">/,/<\/keybind>/d' \
      -e '/<action name="ShowMenu"><menu>client-menu<\/menu><\/action>/d' \
      /etc/xdg/openbox/rc.xml \
    && grep -q '<number>1</number>' /etc/xdg/openbox/rc.xml \
    && grep -q '<screenEdgeWarpTime>0</screenEdgeWarpTime>' /etc/xdg/openbox/rc.xml \
    && grep -q '<titleLayout>NL</titleLayout>' /etc/xdg/openbox/rc.xml \
    && grep -q '<keepBorder>no</keepBorder>' /etc/xdg/openbox/rc.xml \
    && grep -q '<application class="Chromium-browser"><decor>no</decor></application></applications>' /etc/xdg/openbox/rc.xml \
    && ! grep -q 'A-F4' /etc/xdg/openbox/rc.xml \
    && ! grep -q 'client-menu' /etc/xdg/openbox/rc.xml \
    && sed 's#</applications>#<application class="Chromium-browser" role="browser"><maximized>yes</maximized></application></applications>#' \
      /etc/xdg/openbox/rc.xml > /etc/xdg/openbox/rc-maximized.xml \
    && grep -q '<application class="Chromium-browser" role="browser"><maximized>yes</maximized></application></applications>' /etc/xdg/openbox/rc-maximized.xml \
    && [ "$(grep -c '<right>0</right>' /etc/xdg/openbox/rc-maximized.xml)" = 1 ]

# --- Takeover viewer (Selkies, runtime-gated by CUTTLE_VNC). ---------------
# Above the browser COPY, so a Chrome bump does not reinstall it.
# For the login-handoff flow: a person opens the viewer in a browser tab to see
# and drive the live stealth Chromium (sign in, solve a captcha) on the SAME
# session the agent drives over CDP. Selkies captures the :99 Xvfb display,
# streams it as H.264 over one WebSocket and injects input as XTEST events, so
# every remote event is isTrusted. Installed always, started only when
# CUTTLE_VNC=1, so a plain container never runs it. The upstream .deb carries
# its own Python venv under /opt/selkies; apt pulls the shared libraries it
# names. Mounted, not copied, so the .deb never lands in a layer. Why Selkies,
# and why each flag the entrypoint passes:
# docs/knowledge/decisions/selkies-is-the-takeover-viewer.md.
RUN --mount=type=bind,from=selkies,source=/selkies.deb,target=/tmp/selkies.deb \
    apt-get update \
    && apt-get install -y --no-install-recommends /tmp/selkies.deb \
    && rm -rf /var/lib/apt/lists/* \
    && command -v selkies

WORKDIR /app

# --- Browser engine (baked prebuilt, selected by CUTTLE_BROWSER_BINARY). ---
# Extracted per-arch in the browser stage above. No proprietary binary.
COPY --from=browser /opt/browser /opt/browser

# --- Font pack + font-enumeration lockdown (per persona) ---
# amd64/Windows persona: the renamed Windows-family fonts (built in the
# `personafonts-amd64` stage) are the ONLY fonts fontconfig may see, so font-enumeration reports a
# Windows list. No proprietary Microsoft or Apple font software is included -
# free fonts with their `name` table rewritten and, for macfonts and Segoe UI,
# the real font's metrics and kerning stamped on. The image carries only the
# pack matching its arch, at a single path (/opt/personafonts), which
# fontconfig reads.
#
# The pack is baked, so every host presents the same font surface - Apple
# Silicon, Linux arm64 and CI alike. No host bind-mount, no Docker file-sharing
# prerequisite.
COPY --from=personafonts /opt/personafonts /opt/personafonts
# 50-block-linux-aliases.conf neutralises the ONE leak fonts alone can't: Chromium/
# Skia (SkFontConfigInterface_direct) hardcodes a metric-compatible equivalence
# table, so a probe for a Linux family (e.g. "Liberation Sans") is accepted against
# our renamed "Arial" - it compares the REQUESTED family to the MATCHED font, which
# no fontconfig alias can intercept. The conf instead rewrites those names to the
# glyphless `cuttle-null` sink so the browser finds no glyphs and falls through to
# the CSS generic, exactly as a real Chrome on that OS (no such family) would. Both
# personas need it: the trigger is renamed fonts, which macfonts now ships too.
COPY ops/docker/50-block-linux-aliases.conf /etc/fonts/conf.d/50-block-linux-aliases.conf
ARG TARGETARCH
# Register ONLY the persona's font dir, drop the system font dirs from fonts.conf,
# and remove 30-metric-aliases.conf (its Arial<->Liberation Sans / Calibri<->Carlito
# / Cambria<->Caladea aliases would otherwise resolve Linux names to our fonts).
RUN set -e; \
    printf '<?xml version="1.0"?>\n<!DOCTYPE fontconfig SYSTEM "fonts.dtd">\n<fontconfig><dir>/opt/personafonts</dir></fontconfig>\n' > /etc/fonts/conf.d/00-personafonts.conf; \
    rm -f /etc/fonts/conf.d/30-metric-aliases.conf; \
    sed -i \
        -e '\#<dir>/usr/share/fonts</dir>#d' \
        -e '\#<dir>/usr/local/share/fonts</dir>#d' \
        -e '\#<dir prefix="xdg">fonts</dir>#d' \
        -e '\#<dir>~/.fonts</dir>#d' \
        /etc/fonts/fonts.conf; \
    fc-cache -f; \
    echo "persona fonts (arch=$TARGETARCH):"; fc-list : family | sort -u

# The static Go daemon. `cuttle serve` is the multiplexer: it strips inline proxy
# creds and answers the proxy 407 over CDP (Fetch.continueWithAuth) so the fork
# binaries can use an authenticated residential proxy; stamps a synthetic
# browserContextId on service_worker CDP targets so CDP clients do not crash on
# them; and replicates the fork's launch flag set (UA, canvas/rects noise,
# brand/platform-version, Windows fonts dir).
COPY --from=builder /out/cuttle /usr/local/bin/cuttle

# --- Bundled playwright-cli driver (`cuttle pw`). --------------------------
# Node plus the installed package only - npm stays behind, nothing in the image
# installs anything. Same Debian trixie in both stages, so the node binary's
# glibc matches. The `node --version` call is the tripwire that it does.
COPY --from=driver /usr/local/bin/node /usr/local/bin/node
COPY --from=driver /opt/playwright-cli /opt/playwright-cli
RUN ln -s /opt/playwright-cli/bin/playwright-cli /usr/local/bin/playwright-cli \
    && node --version

# The viewer's phone-keyboard overlay (ops/docker/selkies/). Late and mounted, so
# an edit rebuilds only this layer and the sources never land in the image.
RUN --mount=type=bind,source=ops/docker/selkies,target=/tmp/cuttle-selkies \
    /opt/selkies/bin/python /tmp/cuttle-selkies/apply.py

# Headed-mode entrypoint (Xvfb + openbox), then the user command.
COPY ops/docker/bin/docker-entrypoint.sh /entrypoint.sh
COPY ops/docker/bin/xkb-persona-keymap.sh /usr/local/bin/xkb-persona-keymap.sh
RUN chmod +x /entrypoint.sh /usr/local/bin/xkb-persona-keymap.sh

# 9222: CDP (agent). 6080: the Selkies takeover viewer (only served when CUTTLE_VNC=1).
EXPOSE 9222 6080
ENV DISPLAY=:99
ENV CUTTLE_BROWSER_BINARY=/opt/browser/chrome

# Attach is the driver's only mode: with a cdpEndpoint set from any source every
# browser acquisition goes through connectOverCDP, so it can never launch one of
# its own. The fixed session name makes separate `cuttle pw` invocations share
# one daemon; the last two keep every invocation off the network.
ENV PLAYWRIGHT_MCP_CDP_ENDPOINT=http://127.0.0.1:9222
ENV PLAYWRIGHT_CLI_SESSION=cuttle
ENV NO_UPDATE_NOTIFIER=1
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1

ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/entrypoint.sh"]
CMD ["cuttle", "serve", "--headless=false"]
