#!/usr/bin/env sh
# Copyright 2026 The NephMesh Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Reproducible operator demo, hardware-free and $0. It stands up a simulated
# Meshtastic radio (real firmware, no RF), then runs the operator's real reconcile
# loop to bring the device to a declared intent, including a secure private
# channel, watches it detect drift, apply only what changed, reboot, and
# re-verify to Ready, and then proves idempotency by running it again with zero
# further writes.
#
# Prerequisites: docker, go (1.27.4 or newer), and the Meshtastic CLI plus library
# (`pip install "meshtastic[cli]"`). Override the CLI and python with MESH_BIN and
# NEPHMESH_PY if they are not `meshtastic` and `python` on your PATH.
#
# Run from the operator module directory:
#     sh ../../demo/operator/run.sh --simulate
set -eu

umask 077
if [ "$#" -gt 1 ]; then
    echo "Choose exactly one demo mode" >&2
    exit 2
fi
mode=${1:---replay}
if [ "$mode" = --replay ]; then
    here=$(CDPATH= cd -- "$(dirname -- "$0")/../closed-loop" && pwd)
    exec sh "$here/run.sh" --replay "$here/testdata/replay"
fi
if [ "$mode" != --simulate ]; then
    echo "Choose --replay or --simulate" >&2
    exit 2
fi
HOST=127.0.0.1:14403
IMAGE=${NEPHMESH_SIM_IMAGE:-}
digest=${IMAGE#meshtastic/meshtasticd@sha256:}
case "$digest" in
    *[!0-9a-f]*|'') echo "Expected a pinned simulator digest" >&2; exit 2 ;;
esac
if [ "$IMAGE" = "$digest" ] || [ "${#digest}" -ne 64 ]; then
    echo "Use meshtastic/meshtasticd@sha256: plus 64 lowercase hex digits" >&2
    exit 2
fi
# Keep compilation offline. Missing local dependencies stop the demo.
export GOPROXY=off GOTOOLCHAIN=local
PY="${NEPHMESH_PY:-python}"
CLI="${MESH_BIN:-meshtastic}"
EXPORTER="$PY hack/mesh-export.py"
APPLIER="$PY hack/mesh-apply.py"

# Git Bash rewrites in-container paths (--fsdir=/var/...) unless this is set.
export MSYS_NO_PATHCONV=1

# A remote daemon would bind its own loopback port while the reconciler
# talks to this machine. Refuse that split before creating anything.
endpoint=${DOCKER_HOST:-}
if [ -n "${DOCKER_CONTEXT:-}" ] || [ -z "$endpoint" ]; then
    endpoint=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
fi
case "$endpoint" in
    unix:///*|npipe:////./pipe/*) ;;
    *) echo "Simulation needs a local Docker socket" >&2; exit 2 ;;
esac
# The active context can change between create, start and cleanup.
unset DOCKER_CONTEXT
export DOCKER_HOST="$endpoint"
printf '%s\n' 'Simulation will start a cached container on 127.0.0.1:14403, reconcile it twice and remove it with its anonymous volumes.' >&2
# Docker assigns a unique name. Never reclaim another run's container.
cid=$(docker create --pull=never --restart=unless-stopped -p 127.0.0.1:14403:4403 "$IMAGE" \
  meshtasticd --sim --fsdir=/var/lib/meshtasticd --port=4403)
case "$cid" in *[!0-9a-f]*|'') echo "Invalid container identity" >&2; exit 1 ;; esac
[ "${#cid}" -eq 64 ] || { echo "Expected a full container ID" >&2; exit 1; }
cleanup() {
    result=$?
    trap - EXIT
    if docker rm -fv "$cid" >/dev/null; then
        printf '{"mode":"simulate","exit":%s,"cleanup":"removed"}\n' "$result" >&2
    else
        printf '{"mode":"simulate","exit":%s,"cleanup":"failed","container":"%s"}\n' "$result" "$cid" >&2
        exit 1
    fi
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
printf '{"mode":"simulate","created":"%s"}\n' "$cid" >&2
docker start "$cid" >/dev/null
printf "waiting for the device API"
i=0
ready=0
while [ "$i" -lt 30 ]; do
  if "$PY" -c "import socket; socket.create_connection(('127.0.0.1',14403),timeout=2).close()" 2>/dev/null; then
    ready=1
    break
  fi
  printf "."; sleep 1; i=$((i + 1))
done
if [ "$ready" -ne 1 ]; then
  echo " never became reachable"
  exit 1
fi
echo " ready"
sleep 6

echo
echo "== reconcile declared intent onto the device (region, preset, owner, and a secure channel) =="
MESH_BIN="$CLI" go run ./cmd/reconcile-demo \
  -host "$HOST" \
  -region US -preset MEDIUM_SLOW -owner "NephMesh Field 01" -owner-short NF01 \
  -exporter "$EXPORTER" -applier "$APPLIER" \
  -channel-name relief -channel-key "demo-relief-key!" -channel-index 1

echo
echo "== run it again: the device is already in the declared state, so nothing is written =="
MESH_BIN="$CLI" go run ./cmd/reconcile-demo \
  -host "$HOST" \
  -region US -preset MEDIUM_SLOW -owner "NephMesh Field 01" -owner-short NF01 \
  -exporter "$EXPORTER" -applier "$APPLIER" \
  -channel-name relief -channel-key "demo-relief-key!" -channel-index 1

echo
echo "== done. The operator declared intent, converged the radio (including a secure channel), and was idempotent on re-run. =="
