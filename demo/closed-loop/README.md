# Three-witness radio bench

Can a second operator connect a declared preset change to a measurable change on the air? This experiment compares the model's time-on-air for a fixed frame, the radio's channel utilization, and the strongest frequency bin observed by a separate receiver. It also checks the starting preset again after restoration. The two-cluster test already measures delivery during normal operation before and after management-cluster deletion. This bench answers a different question.

## Replay without hardware

From the repository root, with Go and Python 3 on the path:

```sh
tools=$(mktemp -d)
(cd operators/meshtastic-operator && go build -o "$tools/bench-report" ./cmd/bench-report)
export BENCH_REPORT="$tools/bench-report"
sh demo/closed-loop/run.sh --replay demo/closed-loop/testdata/replay
```

The checked-in inputs are **synthetic**. CI exercises the report and failure paths. Example output:

```text
before LONG_FAST: 559.1 ms/40-byte frame, 1.00% channel utilization, peak -20.0 dB at 906.500 MHz
after LONG_MODERATE: 1642.5 ms/40-byte frame, 3.00% channel utilization, peak -20.0 dB at 902.500 MHz
Predicted slots match sweep peaks. Packet reception is unverified. Starting preset verified on the same radio.
```

The replay models automatic US slots with a blank primary name. The
[firmware calculation](https://github.com/meshtastic/firmware/blob/738cf607f4b28bcc9d2253948876c4c5fef9d7c7/src/mesh/RadioInterface.cpp#L1455-L1471)
predicts 906.875 MHz for LongFast and 902.6875 MHz for LongMod. Their
1 MHz bins center on 906.5 and 902.5 MHz. Set `primaryChannelName` in the
intent for a custom name. Declare the bin centers and minimum peak power
before capture. A prediction at either edge is ambiguous and fails the check.

The historical transcript below records a 903.5 MHz peak. Keep it as an
unattributed observation. Only independently timed reception can identify
traffic in an occupied bin. The physical comparison remains open in #47.

## Capture on an owned bench

Use the local serial handheld and a separate Linux host with a receive-only HackRF, `hackrf_sweep`, GNU `timeout` and batch-mode SSH. The handheld sends six test messages during each sweep and temporarily changes preset. Choose an authorized bench with an agreed traffic window. Install the repo's Meshtastic Python CLI dependencies in the Python environment used by the exporter. [Bench setup](../../docs/guides/spectrum-validation.md)

1. Record the Git revision and firmware version. Copy the example intent to a local file, then review the initial and target presets, region, band, expected 1 MHz bin centers and minimum active peak. Derive expected bins independently from the site's configured channels. The example uses the historical US bench. Preset, region and channel selection affect the radio frequency. [Meshtastic radio settings](https://meshtastic.org/docs/overview/radio-settings/)
2. Build the binaries and set the paths and device names. The exporter uses the reconcile tool's whitespace-separated argument convention. Use paths without spaces for its executable and script.
3. Run the capture. Keep gain, antenna placement, bin width and offered traffic comparable. Record background activity and the telemetry sampling interval alongside the capture. If the baseline is quiet, the script records that outcome and leaves the preset alone.
4. Preserve the directory printed at startup, including the effective `intent.json`, before/after sweep CSVs, three device exports, timestamped traffic submissions, and apply/restore logs. A successful submission records a CLI call. Independent packet reception is a separate measurement. Replay the directory with the first command above. Keep the raw directory private. Device exports can contain owner names, node identifiers, broker settings and channel fingerprints. Publish a sanitized report with the bench conditions.

```sh
# Continue in the shell used for replay.
(cd operators/meshtastic-operator && go build -o "$tools/reconcile-demo" ./cmd/reconcile-demo)
export RECONCILE_DEMO="$tools/reconcile-demo"
export EXPORTER="python3 $PWD/operators/meshtastic-operator/hack/mesh-export.py"
export SENSOR_SSH="user@sensor-host"
export COM_PORT="/dev/serial/by-id/your-handheld"
export BENCH_INTENT="/path/to/reviewed-intent.json"
sh demo/closed-loop/run.sh
```

The supported sweep range defaults to 902 through 928 MHz. Set `FREQ_MIN` and `FREQ_MAX` in MHz for another declared band. Existing `BAND`, `BUSY_PRESET`, `HOLD_PRESET` and `THRESHOLD_DBM` overrides are recorded in the effective intent. The threshold is relative receiver power in dB. Set `CAPTURE_PARENT` to an existing directory to choose where new captures are kept.

## How to interpret a result

- **Model.** The repository calculates time-on-air with the same 40-byte frame size for both presets. This predicts the direction of an airtime change at equal offered load. It is an estimate for that frame size.
- **Device.** A fresh export supplies the local node identity, region, preset and `channelUtilization`. The report requires utilization to move in the modeled direction. Zero is a valid reading. Missing telemetry, an unchanged reading or an opposite change cannot establish agreement. Channel utilization includes other channel users and can lag the configuration change. [Meshtastic telemetry](https://meshtastic.org/docs/configuration/module/telemetry/)
- **Receiver.** Each sweep must cover both declared bin centers. The unique strongest bin in the measured band must exceed the declared threshold and move to the expected bin. Sweep CSV contains frequency bins and received power. A peak alone cannot identify a transmitter or measure packet airtime. [HackRF sweep output fields](https://hackrf.readthedocs.io/en/latest/hackrf_tools.html#output-fields)

A failed application or second acquisition still triggers restoration. Restore failures return a failing exit status and leave the local evidence available for recovery. A completed verdict requires a fresh readback of the original preset and region on the same node. Fresh physical acceptance and any release promotion are tracked in [issue #47](https://github.com/blisspixel/NephMesh/issues/47).

## Historical physical capture

The following is a real run on the bench (2026-08-09), a HackRF Pro on the
Linux USB host sensing, and a Meshtastic handheld actuated by the operator over
USB serial:

```
=== SENSE: sweep 902-928 MHz with the mesh on the air ===
sensed ism-915-us: peak -17.2 dB at 906.500 MHz

=== DECIDE: is the channel active (peak > -35 dB)? ===
channel is active (peak -17.2 > -35 dB); ACTUATE: move the mesh to LONG_MODERATE.

=== ACTUATE: operator reconciles the T-Deck to LONG_MODERATE ===
  step 1  reachable=true  inSync=false rebootPending=true  ready=false  <- applied drift, device rebooting
  ...
  step 7  reachable=true  inSync=true  rebootPending=false ready=true   <- converged
converged: node <handheld-id>, config in sync, Ready=true

=== VERIFY: sense again; the mesh should have moved frequency ===
after actuation, ism-915-us peak is at 903.500 MHz (was 906.500 MHz)

=== RESTORE: return the node to LONG_FAST ===
  step 1  reachable=true  inSync=false rebootPending=true  ready=false  <- applied drift, device rebooting
  step 3  reachable=true  inSync=true  rebootPending=false ready=true   <- converged
converged: node <handheld-id>, config in sync, Ready=true
```


The August transcript predates the replay format. Its summary is preserved here as historical evidence.
