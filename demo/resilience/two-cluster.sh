#!/bin/sh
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

# Run from the repository root. All device addresses come from a fresh Docker
# bridge. The simulated radios live outside both single-node kind clusters.
set -eu
export MSYS_NO_PATHCONV=1 KIND_EXPERIMENTAL_PROVIDER=docker
for tool in docker kind kubectl go jq; do
    command -v "$tool" >/dev/null || { echo "Missing prerequisite: $tool" >&2; exit 1; }
done
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$(mktemp -d)
work=$(cd "$work" && { pwd -W 2>/dev/null || pwd; })
export KUBECONFIG="$work/config"
id=$(basename "$work" | tr '[:upper:]' '[:lower:]' | tr -cd 'a-z0-9')
base="nephmesh-$id"
management="$base-management"
workload="$base-workload"
client_image=$(awk '$1 == "image:" {print $2}' "$root/packages/meshtastic-operator/deployment.yaml")
node_image=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
sim_image=meshtastic/meshtasticd@sha256:23e92b1331a3a471eaef0c63cbca4365ca40b3111a9781cfdbe5a5114e5773d4

clusters=
radios=
network=
cleanup() {
    result=$?
    trap - EXIT
    for cluster in $clusters; do
        kind delete cluster --name "$cluster" --kubeconfig "$KUBECONFIG" || result=1
    done
    for radio in $radios; do docker rm -fv "$radio" >/dev/null || result=1; done
    if [ -n "$network" ]; then docker network rm "$network" >/dev/null || result=1; fi
    rm -rf "$work"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Register only resources this run owns. Keep kubeconfig private even on error.
existing=$(kind get clusters)
for cluster in "$management" "$workload"; do
    if printf '%s\n' "$existing" | grep -Fxq "$cluster"; then exit 1; fi
done
network=$(docker network create "$base" | tr -d '\r')
test -n "$network"
for site in 1 2; do
    radio=$(docker run -d --restart unless-stopped --network "$network" \
        -v /var/lib/meshtasticd --entrypoint meshtasticd "$sim_image" \
        -s -d /var/lib/meshtasticd -p 4403 -h "dc2c6e00000$site")
    radios="$radios $(printf '%s' "$radio" | tr -d '\r')"
done

k() { ctx=$1; shift; kubectl --context "kind-$ctx" "$@"; }
for cluster in "$management" "$workload"; do
    clusters="$clusters $cluster"
    kind create cluster --name "$cluster" --image "$node_image" --wait 180s --kubeconfig "$KUBECONFIG"
    docker network connect "$network" "$cluster-control-plane"
    k "$cluster" run client --image="$client_image" --restart=Never \
        --overrides='{"spec":{"automountServiceAccountToken":false}}' --command -- sleep infinity
    k "$cluster" wait --for=condition=Ready pod/client --timeout=180s
done
exec_m() { k "$management" exec client -- "$@"; }

arch=$(k "$management" get node -o jsonpath='{.items[0].status.nodeInfo.architecture}')
(cd "$root/operators/meshtastic-operator" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
    go build -o "$work/reconcile-demo" ./cmd/reconcile-demo)
k "$management" exec -i client -- sh -ec 'cat > /tmp/reconcile-demo && chmod 700 /tmp/reconcile-demo' < "$work/reconcile-demo"
# Docker returns one whitespace-free container ID per radio.
# shellcheck disable=SC2086
set -- $radios
address() { docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1" | tr -d '\r'; }
first=$(address "$1")
second=$(address "$2")
test -n "$first" && test -n "$second" && test "$first" != "$second" || exit 1
site=0
for radio in "$@"; do
    site=$((site + 1))
    ip=$(address "$radio")
    initial_boot=$(docker inspect -f '{{.RestartCount}}' "$radio")
    exec_m meshtastic --host "$ip" --set network.enabled_protocols 1
    exec_m /tmp/reconcile-demo -host "$ip" -owner "NephMesh Site $site" -owner-short "NM0$site" \
        -exporter 'python /usr/local/lib/nephmesh/mesh-export.py' > "$work/reconcile-$site.log" || {
            cat "$work/reconcile-$site.log"; exit 1;
        }
    grep -F 'applied drift' "$work/reconcile-$site.log"
    grep -F 'Ready=true' "$work/reconcile-$site.log"

    # The API can echo the new owner while a firmware reboot is still pending.
    # Require a later boot and read persisted settings over a fresh connection.
    tries=0
    while [ "$(docker inspect -f '{{.RestartCount}}' "$radio")" = "$initial_boot" ]; do
        tries=$((tries + 1))
        [ "$tries" -lt 45 ] || { echo "Site $site did not reboot" >&2; exit 1; }
        sleep 1
    done
    tries=0
    until exec_m python -c '
import sys
from meshtastic.tcp_interface import TCPInterface
with TCPInterface(hostname=sys.argv[1]) as radio:
    owner = radio.getMyUser() or {}
    udp = radio.localNode.localConfig.network.enabled_protocols
    if (owner.get("longName"), owner.get("shortName"), udp) != (sys.argv[2], sys.argv[3], 1):
        sys.exit("Owner or UDP transport readback mismatch")
' "$ip" "NephMesh Site $site" "NM0$site" > "$work/readback.log" 2>&1; do
        tries=$((tries + 1))
        [ "$tries" -lt 10 ] || { cat "$work/readback.log" >&2; exit 1; }
        sleep 2
    done
    echo "Site $site owner and UDP transport verified after reboot."
done

measure() {
    phase=$1
    for direction in forward reverse; do
        case "$direction" in
            forward) sender=$first; receiver=$second ;;
            reverse) sender=$second; receiver=$first ;;
        esac
        k "$workload" exec -i client -- python - --sender "$sender" --receivers "$receiver" \
            --count 8 --interval 3 < "$here/probe.py" > "$work/probe.log"
        sed -n 's/^SUMMARY //p' "$work/probe.log" | jq -es --arg s "$sender" --arg r "$receiver" \
            'length == 1 and (.[0] | .sender == $s and .receivers == [$r] and
             .sent == 8 and .expected == 8 and .delivered == 8)' >/dev/null || {
                cat "$work/probe.log"; return 1;
            }
        printf '%s %s: 8/8 delivered\n' "$phase" "$direction"
    done
}
management_nodes() { docker ps -aq --filter "label=io.x-k8s.kind.cluster=$management"; }
radio_state() { docker inspect --format '{{.Id}} {{.RestartCount}} {{.State.StartedAt}} {{.State.Running}}' "$@"; }
observer_uid() { k "$workload" get pod client -o jsonpath='{.metadata.uid}'; }
baseline=$(radio_state "$@")
observer=$(observer_uid)
nodes=$(management_nodes)
test -n "$nodes" && test -n "$observer" || { echo 'Incomplete baseline identity' >&2; exit 1; }
measure before
kind delete cluster --name "$management" --kubeconfig "$KUBECONFIG"
remaining=$(management_nodes)
test -z "$remaining" || { echo 'A management node still exists' >&2; exit 1; }
clusters=$workload
echo 'Management cluster deleted. Starting fresh probes on the workload cluster.'
measure after
final_radios=$(radio_state "$@")
test "$final_radios" = "$baseline" || { echo 'A simulated radio changed or restarted' >&2; exit 1; }
final_observer=$(observer_uid)
test "$final_observer" = "$observer" || { echo 'Workload observer changed' >&2; exit 1; }
echo 'Both radios and the workload observer survived. Delivery was 16/16 in each phase.'
