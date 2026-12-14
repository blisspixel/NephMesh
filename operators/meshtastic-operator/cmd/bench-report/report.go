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
	"errors"
	"fmt"
	"io"
)

func report(dir, stage string, w io.Writer) error {
	p, band, err := loadIntent(dir)
	if err != nil {
		return err
	}
	before, err := readRadio(dir, "before", p.BeforePreset, p.Region)
	if err != nil {
		return err
	}
	if stage == "initial" {
		return nil
	}
	if stage == "complete" || stage == "restored" {
		r, err := readRadio(dir, "restored", p.BeforePreset, p.Region)
		if err != nil {
			return err
		}
		if r.ID != before.ID {
			return errors.New("restored: device identity changed")
		}
		if stage == "restored" {
			return nil
		}
	}
	b, err := measure(dir, "before", p.BeforePreset, p.BeforePeakHz, before, p, band)
	if err != nil {
		return err
	}
	printMeasurement := func(phase, preset string, m measurement) error {
		_, err := fmt.Fprintf(w, "%s %s: %.1f ms/40-byte frame, %.2f%% channel utilization, peak %.1f dB at %.3f MHz\n", phase, preset, m.airtimeMS, m.utilization, m.peakDB, m.peakHz/1e6)
		return err
	}
	if err := printMeasurement("before", p.BeforePreset, b); err != nil {
		return err
	}
	if stage == "baseline" {
		return nil
	}
	after, err := readRadio(dir, "after", p.AfterPreset, p.Region)
	if err != nil {
		return err
	}
	if after.ID != before.ID {
		return errors.New("after: device identity changed")
	}
	a, err := measure(dir, "after", p.AfterPreset, p.AfterPeakHz, after, p, band)
	if err != nil {
		return err
	}
	if err := printMeasurement("after", p.AfterPreset, a); err != nil {
		return err
	}
	if a.utilization == b.utilization || (a.airtimeMS > b.airtimeMS) != (a.utilization > b.utilization) {
		return errors.New("model and utilization did not change in the same direction")
	}
	_, err = fmt.Fprintln(w, "Predicted slots match sweep peaks. Packet reception is unverified. Starting preset verified on the same radio.")
	return err
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: bench-report initial|baseline|restored|complete DIRECTORY")
		return 2
	}
	switch args[0] {
	case "initial", "baseline", "restored", "complete":
	default:
		_, _ = fmt.Fprintln(stderr, "unknown stage")
		return 2
	}
	if err := report(args[1], args[0], stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		if errors.Is(err, errQuiet) {
			return 3
		}
		return 1
	}
	return 0
}
