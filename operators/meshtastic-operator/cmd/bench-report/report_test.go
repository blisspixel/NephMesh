/*
Copyright 2026 The NephMesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReplay(t *testing.T) {
	demo := "../../../../demo/closed-loop"
	for _, tc := range []struct{ name, file, old, replacement, want string }{
		{name: "complete"},
		{"wrong declaration", "intent.json", "902500000", "903500000", "902687500"},
		{"adjacent signal", "after.csv", "-20, -91", "-91, -20", "peak"},
		{"wrong grid", "after.csv", "1000000, 20", "500000, 20", "width"},
		{"invalid plan", "intent.json", "LONG_FAST", "UNSUPPORTED", "intent"},
		{"ambiguous peak", "after.csv", "-20, -91", "-20, -20", "peak"},
		{"weak changed peak", "after.csv", "-20", "-75", "threshold"},
		{"missing peak coverage", "after.csv", "902000000", "920000000", "coverage"},
		{"malformed sweep", "after.csv", "1000000, 20", "oops, 20", "sweep"},
		{"invalid export", "before.yaml", "usePreset: true", "usePreset: [", "invalid radio export"},
		{"wrong restore identity", "restored.yaml", "!00000001", "!00000002", "identity"},
		{"out-of-range telemetry", "after.yaml", "3.0", "101", "utilization"},
		{"absent sweep", "after.csv", "", "", "coverage"},
		{"unchanged peak", "after.csv", "-20, -91, -91, -91, -91", "-91, -91, -91, -91, -20", "peak"},
		{"missing telemetry", "after.yaml", "channelUtilization", "absent", "utilization"},
		{"flat telemetry", "after.yaml", "3.0", "1.0", "direction"},
		{"wrong device", "after.yaml", "!00000001", "!00000002", "identity"},
		{"wrong restore", "restored.yaml", "LONG_FAST", "LONG_SLOW", "preset"},
		{"quiet", "before.csv", "-20", "-80", "quiet"},
		{"wrong initial mode", "before.yaml", "true", "false", "preset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"intent.json", "before.yaml", "before.csv", "after.yaml", "after.csv", "restored.yaml"} {
				src := filepath.Join(demo, "testdata/replay", name)
				data, err := os.ReadFile(src)
				require.NoError(t, err)
				if name == tc.file {
					if tc.old == "" {
						data = nil
					} else {
						require.Contains(t, string(data), tc.old)
						data = []byte(strings.Replace(string(data), tc.old, tc.replacement, 1))
					}
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0600))
			}
			err := report(dir, "complete", io.Discard)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestCommand(t *testing.T) {
	dir := "../../../../demo/closed-loop/testdata/replay"
	for _, stage := range []string{"initial", "baseline", "restored", "complete"} {
		var output bytes.Buffer
		require.Equal(t, 0, run([]string{stage, dir}, &output, io.Discard))
		if stage == "complete" {
			require.Contains(t, output.String(), "559.1 ms")
			require.Contains(t, output.String(), "1642.5 ms")
			require.Contains(t, output.String(), "Starting preset verified")
		}
	}
	require.Equal(t, 2, run(nil, io.Discard, io.Discard))
	require.Equal(t, 2, run([]string{"unknown", dir}, io.Discard, io.Discard))
	require.Equal(t, 1, run([]string{"complete", t.TempDir()}, io.Discard, io.Discard))
}

func TestBinEdge(t *testing.T) {
	if containsSlot(902500000, 903000000) || containsSlot(903500000, 903000000) {
		t.Fatal("ambiguous edge")
	}
}
