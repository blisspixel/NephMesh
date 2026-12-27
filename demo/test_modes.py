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

"""Synthetic demo mode tests. All external device and container commands are fakes."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parent
CID = "a" * 64
IMAGE = "meshtastic/meshtasticd@sha256:" + "b" * 64


class Modes(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.log = self.root / "calls"
        self.env = {
            "PATH": f"{self.root}:/usr/bin:/bin",
            "TMPDIR": tmp.name,
            "HOME": tmp.name,
            "LOG": str(self.log),
            "CID": CID,
            "NEPHMESH_SIM_IMAGE": IMAGE,
            "COM_PORT": "synthetic",
            "EXPORTER": "fixture-export",
            "BENCH_REPORT": str(self.root / "bench-report"),
        }
        for name in ["docker", "reconcile-demo", "meshtastic", "go", "python", "sleep", "bench-report"]:
            tool = self.root / name
            tool.write_text("""#!/bin/sh
printf '%s %s\\n' "${0##*/}" "$*" >> "$LOG"
case "${0##*/} $1" in
    'docker context') echo "${CONTEXT_SOCKET:-unix:///var/run/docker.sock}" ;;
    'docker '*)
        [ -z "${DOCKER_CONTEXT:-}" ] || exit 20
        [ "$DOCKER_HOST" = "${EXPECTED_SOCKET:-unix:///var/run/docker.sock}" ] || exit 21
        if [ "$1" = create ]; then echo "$CID"; fi ;;
esac
if [ "$1" = "${FAIL_ON:-unused}" ]; then exit 9; fi
""")
            tool.chmod(0o700)

    def invoke(self, folder, *args, **extra):
        return subprocess.run(
            ["sh", str(ROOT / folder / "run.sh"), *args],
            env={**self.env, **extra}, cwd=self.root, timeout=10,
            text=True, capture_output=True, check=False,
        )

    def test_default_is_synthetic_even_with_device_environment(self):
        for folder in ["operator", "meshtoad-gateway"]:
            result = self.invoke(folder, DO_CHANNELS="1")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.log.read_text().splitlines(), [
                f"bench-report complete {ROOT / 'closed-loop/testdata/replay'}"
            ])
            self.log.unlink()

    def test_refusals_precede_device_access(self):
        for args in [("--unknown",), ("--observe", "--transmit"), ("--transmit-and-channels",)]:  # transmit-ok: Refusal test with fake devices.
            self.assertEqual(self.invoke("meshtoad-gateway", *args).returncode, 2)
        self.assertEqual(self.invoke("meshtoad-gateway", "--transmit", DO_CHANNELS="1").returncode, 2)  # transmit-ok: Refusal test with fake devices.
        for value in ["", "meshtastic/meshtasticd:beta-debian", "other@sha256:" + CID, IMAGE[:-1]]:
            self.assertEqual(self.invoke("operator", "--simulate", NEPHMESH_SIM_IMAGE=value).returncode, 2)
        self.assertEqual(self.invoke("operator", "--simulate", DOCKER_HOST="tcp://example.invalid").returncode, 2)
        self.assertFalse(self.log.exists())

    def test_observation_has_no_transmit_or_write(self):
        result = self.invoke("meshtoad-gateway", "--observe")
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.log.read_text().splitlines()
        self.assertEqual(len(calls), 2)
        self.assertTrue(all(line.startswith("reconcile-demo ") and line.endswith(" -observe") for line in calls))
        self.assertFalse(json.loads(result.stdout.splitlines()[-1])["transmit"])

    def test_conflict_and_identity_failure(self):
        for overrides in [{"FAIL_ON": "create"}, {"CID": "foreign-name"}]:
            result = self.invoke("operator", "--simulate", **overrides)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("docker rm", self.log.read_text())
            self.assertNotIn("docker start", self.log.read_text())

    def test_context_is_resolved_once(self):
        result = self.invoke("operator", "--simulate", DOCKER_CONTEXT="local",
                             DOCKER_HOST="tcp://example.invalid")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.log.read_text().count("docker context"), 1)
        self.log.unlink()
        result = self.invoke("operator", "--simulate", CONTEXT_SOCKET="npipe:////server/pipe/docker_engine")
        self.assertEqual(result.returncode, 2)
        self.assertNotIn("docker create", self.log.read_text())

    def test_cleanup_only_owned_container(self):
        for fail in ["start", "run", "rm", "none"]:
            result = self.invoke("operator", "--simulate", FAIL_ON=fail)
            self.assertEqual(result.returncode == 0, fail == "none", result.stderr)
            calls = self.log.read_text().splitlines()
            self.assertIn("--pull=never", calls[1])
            self.assertIn(IMAGE, calls[1])
            self.assertNotIn("--name", calls[1])
            self.assertEqual(calls[2], f"docker start {CID}")
            self.assertEqual(calls[-1], f"docker rm -fv {CID}")
            preview, created, final = result.stderr.splitlines()
            self.assertIn("127.0.0.1:14403", preview)
            self.assertEqual(json.loads(created)["created"], CID)
            receipt = json.loads(final)
            self.assertEqual(receipt["cleanup"], "failed" if fail == "rm" else "removed")
            self.assertEqual(receipt["exit"], 9 if fail in ("start", "run") else 0)
            if fail == "rm":
                self.assertEqual(receipt["container"], CID)
            self.log.unlink()


if __name__ == "__main__":
    unittest.main()
