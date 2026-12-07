#!/usr/bin/env bash
# Keep the warm tree and stop paying: power off the build server, snapshot it
# (labelled with the Chromium version it built), protect the snapshot, then
# DELETE the server - Hetzner bills a powered-off server in full. Run it as the
# last step of a build, once the artifacts are off the box.
#
# Auth: an hcloud context or HCLOUD_TOKEN in the environment (never written anywhere).
#
# Usage: ./teardown.sh            (FORCE=1 skips the running-build check)
set -euo pipefail

SERVER_NAME="${SERVER_NAME:-cuttle-builder}"
here=$(cd "$(dirname "$0")" && pwd)
chromium=$(sed -n 's/^CHROMIUM_VERSION=\([^ #]*\).*/\1/p' "$here/../versions.env")

if [[ -z "${HCLOUD_TOKEN:-}" ]] && ! hcloud context active >/dev/null 2>&1; then
  echo "ERROR: set HCLOUD_TOKEN or select an hcloud context first." >&2
  exit 1
fi
if ! hcloud server describe "$SERVER_NAME" >/dev/null 2>&1; then
  echo "[teardown] Server $SERVER_NAME already gone."
  exit 0
fi

if [[ "${FORCE:-0}" != "1" ]]; then
  # ssh failing is NOT evidence that no build is running.
  IP="$(hcloud server ip "$SERVER_NAME")"
  if ! running="$(ssh -o StrictHostKeyChecking=accept-new -o ConnectTimeout=5 "root@$IP" \
      'docker ps --filter name=stealth-chromium-build --format "{{.Names}}"')"; then
    echo "ERROR: could not reach $SERVER_NAME to check for a running build. FORCE=1 to go on." >&2
    exit 1
  fi
  if [[ -n "$running" ]]; then
    echo "ERROR: a build container is still running on $SERVER_NAME: $running" >&2
    exit 1
  fi
fi

hcloud server poweroff "$SERVER_NAME"
image=$(hcloud server create-image --type snapshot \
  --label purpose=cuttle-browser-build --label "chromium=$chromium" \
  --description "cuttle-builder: chromium $chromium tree + out/ + warm sccache, $(date -u +%F)" \
  "$SERVER_NAME" | sed -n 's/^Image \([0-9][0-9]*\) created.*/\1/p')
if [[ -z "$image" ]]; then
  echo "ERROR: no snapshot id from create-image; the server is kept (powered off)." >&2
  exit 1
fi
hcloud image enable-protection "$image" delete
hcloud server delete "$SERVER_NAME"
echo "[teardown] snapshot $image (chromium=$chromium, delete-protected); server deleted."
echo "[teardown] older build snapshots, delete by hand once this one is proven:"
hcloud image list --type snapshot --selector purpose=cuttle-browser-build -o columns=id,description,created
