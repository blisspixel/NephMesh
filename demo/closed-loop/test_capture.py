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

"""Exercise live orchestration with stand-ins only at the hardware boundaries."""

import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import capture


class CaptureTest(unittest.TestCase):
    def exercise(self, fault=""):
        fixture = capture.HERE / "testdata/replay"
        restored = []
        state = "before"
        real_command = capture.command

        def adapter(args, **kw):
            nonlocal state
            if args[0] == "export-device":
                kw["stdout"].write((fixture / (state + ".yaml")).read_bytes())
            elif args[0] == "apply-preset":
                restored.append(args[-1])
                state = "after" if args[-1] == "LONG_MODERATE" else "restored"
                if fault == "restore" and state == "restored":
                    raise RuntimeError("restore failed")
            else:
                return real_command(args, **kw)

        def sensor(folder, phase, *_):
            if phase == "after" and fault == "sense":
                raise RuntimeError("sensor failed after apply")
            csv = (fixture / (phase + ".csv")).read_text()
            if fault == "quiet":
                csv = csv.replace("-20", "-90")
            (folder / (phase + ".csv")).write_text(csv)

        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {
            "COM_PORT":"fixture", "SENSOR_SSH":"fixture", "EXPORTER":"export-device",
            "RECONCILE_DEMO":"apply-preset", "BENCH_INTENT":str(fixture / "intent.json"),
        }), patch.object(capture, "command", adapter), patch.object(capture, "sense", sensor):
            folder = Path(tmp)
            if fault in ("restore", "sense"):
                with self.assertRaisesRegex(RuntimeError, "failed"):
                    capture.live(folder)
            else:
                capture.live(folder)
            self.assertEqual(restored, [] if fault == "quiet" else ["LONG_MODERATE","LONG_FAST"])
            self.assertEqual((folder / "restored.yaml").exists(), fault not in ("quiet","restore"))

    def test_outcomes(self):
        for fault in ("", "quiet", "sense", "restore"):
            with self.subTest(fault=fault):
                self.exercise(fault)

    def test_window(self):
        # Each phase must start a new stream, submit every message, and see
        # the timed acquisition finish after the final submission.
        for result in (124, 1):
            with self.subTest(result=result), tempfile.TemporaryDirectory() as tmp, \
                 patch.object(capture.subprocess, "Popen") as start, patch.object(capture, "command") as send:
                def stream(args, stdout):
                    stdout.write((capture.HERE / "testdata/replay/before.csv").read_bytes())
                    stdout.flush()
                    return start.return_value
                start.side_effect = stream
                child = start.return_value.__enter__.return_value
                child.poll.return_value = None
                child.wait.return_value = result
                if result == 124:
                    capture.sense(Path(tmp), "before", "sensor", ["meshtastic"], (902,928))
                else:
                    with self.assertRaisesRegex(RuntimeError, "timed sweep"):
                        capture.sense(Path(tmp), "before", "sensor", ["meshtastic"], (902,928))
                self.assertEqual(send.call_count, 6)


if __name__ == "__main__":
    unittest.main()
