# MeshToad gateway bench

The default is the [synthetic fixture replay](../closed-loop/README.md) using a prebuilt bench-report and Python 3. It needs no hardware. Live modes operate a two-radio bench: the operator observes a Linux-native
`meshtasticd` gateway (CH341 USB-SPI) and a USB handheld, then sends one
application text each way over LoRa. Plan:
[`docs/plans/meshtoad-gateway-bench.md`](../../docs/plans/meshtoad-gateway-bench.md).

## What it is, and what it is not

It **is** a hand-run check that the gateway and the handheld still hear each
other on US LongFast, and that `reconcile-demo` can still read both.

It **is not** a cluster install, a Porch apply, or autonomy. The gateway API
stays on the sensor host's localhost 4403; this script talks to it through an
SSH tunnel. The SDR is not required.

## Preconditions

Set these. Do not commit their values.

```sh
export SENSOR_SSH="user@linux-usb-host"
export COM_PORT="COMn"   # or /dev/ttyACM0
export MESH_HOST="127.0.0.1:14403"
export EXPORTER="python operators/meshtastic-operator/hack/mesh-export.py"
export RECONCILE_DEMO="reconcile-demo"
```

- Sensor host is running `meshtasticd` as in the bench plan. Do not reboot
  that host or disturb unrelated services (including a local LLM).
- Tunnel: `ssh -N -L 14403:127.0.0.1:4403 "$SENSOR_SSH"`
- Handheld on `COM_PORT`
- `meshtastic` on PATH

```sh
sh demo/meshtoad-gateway/run.sh --observe
```

Observation opens the device connections only. It sends no application texts. Separately confirm the two devices, test messages and permission to transmit before choosing `--transmit`. The independent `--transmit-and-channels` mode also applies and deletes gateway channel slot 1 and can reboot it. Use only on a disposable, owned test configuration with a verified empty slot, recovery plan and explicit approval for both actions. Set `APPLIER` to the reviewed applier. A failed operation can leave changes behind. The old environment toggle alone never enables channel changes.

## What a passing run shows

- Both radios Ready under `reconcile-demo -observe`.
- One text each way, receiver log contains the payload (LoRa, not an IP
  shortcut).
- Destructive channel apply is optional and must restore.
