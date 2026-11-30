#!/usr/bin/env python3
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

"""Capture the declared bench experiment and keep its inputs for offline replay."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time


HERE = Path(__file__).resolve().parent


def command(args, **kwargs):
    return subprocess.run(args, timeout=120, check=True, **kwargs)


def sense(folder, phase, sensor, radio_args, freq):
    # SSH streams a bounded acquisition into a fresh local file. Wait for data
    # before sending, and require the sweep to span the complete traffic burst.
    remote = f"timeout 30 hackrf_sweep -f {freq[0]}:{freq[1]} -w 1000000"
    path = folder / (phase + ".csv")
    with path.open("xb") as output, subprocess.Popen(
        ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "--", sensor, remote],
        stdout=output,
    ) as sweep:
        try:
            deadline = time.monotonic() + 15
            while path.stat().st_size == 0:
                if sweep.poll() is not None or time.monotonic() >= deadline:
                    raise RuntimeError("sensor did not start streaming sweep data")
                time.sleep(0.1)
            with (folder / (phase + "-traffic.log")).open("x") as traffic:
                for seq in range(1, 7):
                    command([*radio_args, "--sendtext", f"closed-loop-sense-{seq}"])
                    print(datetime.now(timezone.utc).isoformat(), "submitted", seq,
                          file=traffic, flush=True)
            if sweep.poll() is not None:
                raise RuntimeError("sweep ended before the burst completed")
            if sweep.wait(timeout=45) != 124:
                raise RuntimeError("sensor did not complete its timed sweep")
        finally:
            if sweep.poll() is None:
                sweep.kill()


def live(folder):
    env = os.environ
    serial, sensor = env["COM_PORT"], env["SENSOR_SSH"]
    exporter = env["EXPORTER"]
    radio_args = [env.get("MESH_CLI", "meshtastic"), "--port", serial]
    reconcile = [env.get("RECONCILE_DEMO", "reconcile-demo"), "-serial", serial,
                 "-bin", radio_args[0], "-exporter", exporter]
    reducer = env.get("BENCH_REPORT", "bench-report")
    profile = json.loads(Path(env.get("BENCH_INTENT", HERE / "testdata/replay/intent.json")).read_text())
    for key, field in (("BUSY_PRESET", "afterPreset"), ("HOLD_PRESET", "beforePreset"), ("BAND", "band")):
        if key in env:
            profile[field] = env[key]
    if "THRESHOLD_DBM" in env:
        profile["minimumPeakDb"] = float(env["THRESHOLD_DBM"])
    freq = (int(env.get("FREQ_MIN", "902")), int(env.get("FREQ_MAX", "928")))
    if not 0 < freq[0] < freq[1] or not all(
        freq[0]*1e6 < profile[key] < freq[1]*1e6 for key in ("beforePeakHz", "afterPeakHz")
    ):
        raise ValueError("sweep range must contain both declared bin centers")
    (folder / "intent.json").write_text(json.dumps(profile, indent=2) + "\n")

    def snapshot(phase):
        # Match the existing reconcile-demo exporter argument convention.
        with (folder / (phase + ".yaml")).open("wb") as out:
            command([*exporter.split(), "--serial", serial], stdout=out)

    def apply(preset, log):
        with (folder / log).open("xb") as out:
            command([*reconcile, "-preset", preset], stdout=out, stderr=subprocess.STDOUT)

    snapshot("before")
    command([reducer, "initial", folder])
    sense(folder, "before", sensor, radio_args, freq)
    snapshot("before")
    result = subprocess.run([reducer, "baseline", folder], timeout=120)
    if result.returncode == 3:
        print("Quiet baseline. No preset change requested.")
        return
    result.check_returncode()

    try:
        apply(profile["afterPreset"], "apply.log")
        sense(folder, "after", sensor, radio_args, freq)
        snapshot("after")
    finally:
        print("Restoring the starting preset.", flush=True)
        apply(profile["beforePreset"], "restore.log")
        snapshot("restored")
        command([reducer, "restored", folder])
    command([reducer, "complete", folder])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--replay", type=Path, metavar="DIRECTORY")
    args = parser.parse_args()
    if args.replay:
        command([os.environ.get("BENCH_REPORT", "bench-report"), "complete", args.replay])
        return
    for key in ("COM_PORT", "SENSOR_SSH", "EXPORTER"):
        if not os.environ.get(key):
            parser.error(f"set {key} for the physical bench or use --replay")
    os.umask(0o077)
    folder = Path(tempfile.mkdtemp(prefix="nephmesh-witness-", dir=os.environ.get("CAPTURE_PARENT")))
    print(f"Capture directory: {folder.resolve()}", flush=True)

    def interrupted(signum, frame):
        raise InterruptedError("bench run interrupted")

    signal.signal(signal.SIGTERM, interrupted)
    live(folder)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as exc:
        sys.exit(str(exc))
