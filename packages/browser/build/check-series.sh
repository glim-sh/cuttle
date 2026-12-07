#!/usr/bin/env bash
# Apply the whole patch series, in build order, to a copy of the clean files it touches.
#
# Usage: check-series.sh <patches-dir> <clean-src>
#
#   <clean-src>  clean Chromium src with ungoogled applied and no stealth patch: the
#                full tree on the build host, or a .tgz of only the files the series
#                touches. Make that .tgz from the full tree once per Chromium version
#                with SPARSE_OUT=<file.tgz>, so patch edits are checked without the
#                build host. A file the series starts touching later is missing from
#                it: re-export.
#
# Prints OK or FAIL per patch and exits non-zero when any patch fails.
set -euo pipefail
export LC_ALL=C

if (( $# != 2 )); then
  sed -n '4,13p' "$0" >&2
  exit 2
fi
patches=$(cd "$1" && pwd) src=$2
series=("$patches"/0*.patch)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/src"

if [[ -f "$src" ]]; then
  tar -xzf "$src" -C "$tmp/src"
else
  for p in "${series[@]}"; do git apply --numstat "$p" | cut -f3; done | sort -u |
    while read -r f; do
      [[ -e "$src/$f" ]] || continue
      mkdir -p "$tmp/src/$(dirname "$f")"
      cp "$src/$f" "$tmp/src/$f"
    done
  if [[ -n "${SPARSE_OUT:-}" ]]; then
    tar -czf "$SPARSE_OUT" -C "$tmp/src" .
    echo "[check-series] wrote $SPARSE_OUT"
  fi
fi

cd "$tmp/src"
fail=0
for p in "${series[@]}"; do
  if err=$(git apply "$p" 2>&1); then
    echo "OK   ${p##*/}"
  else
    fail=1
    echo "FAIL ${p##*/}: $(grep -m2 'error:' <<<"$err" | tr '\n' ' ')"
  fi
done
exit "$fail"
