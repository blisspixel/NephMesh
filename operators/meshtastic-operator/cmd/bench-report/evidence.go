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
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/airtime"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/spectrum"
	"gopkg.in/yaml.v3"
)

var errQuiet = errors.New("quiet baseline")

const sweepWidthHz = 1_000_000

func containsSlot(center, slot float64) bool {
	// A prediction on a bin boundary is ambiguous.
	return math.Abs(center-slot) < sweepWidthHz/2
}

type intent struct {
	PrimaryChannelName                      string
	Band, Region, BeforePreset, AfterPreset string
	BeforePeakHz, AfterPeakHz               float64
	MinimumPeakDB                           *float64 `json:"minimumPeakDb"`
}

func loadIntent(dir string) (intent, spectrum.Band, error) {
	var p intent
	b, err := os.ReadFile(filepath.Join(dir, "intent.json"))
	if err != nil {
		return p, spectrum.Band{}, err
	}
	if err = json.Unmarshal(b, &p); err != nil {
		return p, spectrum.Band{}, err
	}
	before, beforeKnown := airtime.PresetTimeOnAir(p.BeforePreset, airtime.RepresentativeFramePayloadBytes)
	after, afterKnown := airtime.PresetTimeOnAir(p.AfterPreset, airtime.RepresentativeFramePayloadBytes)
	for _, band := range spectrum.DefaultBands() {
		if band.Name == p.Band && p.Region != "" && p.MinimumPeakDB != nil && beforeKnown && afterKnown && before != after &&
			p.BeforePeakHz != p.AfterPeakHz && p.BeforePeakHz >= band.LowHz && p.BeforePeakHz < band.HighHz &&
			p.AfterPeakHz >= band.LowHz && p.AfterPeakHz < band.HighHz {
			for _, phase := range []struct {
				preset string
				center float64
			}{{p.BeforePreset, p.BeforePeakHz}, {p.AfterPreset, p.AfterPeakHz}} {
				slot, _, _, ok := airtime.ExpectedSlotHz(p.Region, phase.preset, p.PrimaryChannelName)
				if !ok || slot < band.LowHz || slot >= band.HighHz {
					return p, band, errors.New("unsupported intent for automatic slots in this band")
				}
				if !containsSlot(phase.center, slot) {
					return p, band, fmt.Errorf("intent %s bin %.0f Hz does not contain predicted slot %.0f Hz", phase.preset, phase.center, slot)
				}
			}
			return p, band, nil
		}
	}
	return p, spectrum.Band{}, errors.New("intent requires a known band, region, power threshold, two distinct bin centers and presets with different airtimes")
}

type readback struct {
	ID     string `yaml:"nodeId"`
	Config struct {
		LoRa struct {
			Preset    string `yaml:"modemPreset"`
			Region    string `yaml:"region"`
			UsePreset bool   `yaml:"usePreset"`
		} `yaml:"lora"`
	} `yaml:"config"`
	Metrics struct {
		Util *float64 `yaml:"channelUtilization"`
	} `yaml:"deviceMetrics"`
}

func readRadio(dir, phase, preset, region string) (readback, error) {
	var r readback
	data, err := os.ReadFile(filepath.Join(dir, phase+".yaml"))
	if err != nil {
		return r, err
	}
	if i := bytes.Index(data, []byte("# start of Meshtastic configure yaml")); i >= 0 {
		data = data[i:]
	}
	if err = yaml.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("%s: invalid radio export", phase)
	}
	if r.ID == "" || !r.Config.LoRa.UsePreset || r.Config.LoRa.Preset != preset || r.Config.LoRa.Region != region {
		return r, fmt.Errorf("%s: missing device identity or unexpected preset or region", phase)
	}
	return r, nil
}

type measurement struct {
	airtimeMS, utilization, peakHz, peakDB float64
}

func measure(dir, phase, preset string, expectedHz float64, r readback, p intent, band spectrum.Band) (measurement, error) {
	var m measurement
	u := r.Metrics.Util
	if u == nil || math.IsNaN(*u) || *u < 0 || *u > 100 {
		return m, fmt.Errorf("%s: invalid or missing channel utilization", phase)
	}
	data, err := os.ReadFile(filepath.Join(dir, phase+".csv"))
	if err != nil {
		return m, err
	}
	bins, err := spectrum.ParseSweepAtWidth(bytes.NewReader(data), sweepWidthHz)
	if err != nil {
		return m, err
	}
	stats := spectrum.Analyze(bins, []spectrum.Band{band}, spectrum.DefaultOptions())[0]
	present := map[float64]bool{}
	for _, bin := range bins {
		present[bin.FreqHz] = true
	}
	if !present[p.BeforePeakHz] || !present[p.AfterPeakHz] {
		return m, fmt.Errorf("%s: missing sweep coverage at a declared bin", phase)
	}
	if stats.MaxDB <= *p.MinimumPeakDB {
		if phase == "before" {
			return m, errQuiet
		}
		return m, fmt.Errorf("%s: peak below activity threshold", phase)
	}
	slot, _, _, _ := airtime.ExpectedSlotHz(p.Region, preset, p.PrimaryChannelName)
	if !containsSlot(stats.PeakFreqHz, slot) {
		return m, fmt.Errorf("%s: strongest bin %.3f MHz, expected %.3f MHz peak", phase, stats.PeakFreqHz/1e6, expectedHz/1e6)
	}
	for _, bin := range bins {
		if bin.FreqHz >= band.LowHz && bin.FreqHz < band.HighHz && bin.PowerDB == stats.MaxDB && bin.FreqHz != stats.PeakFreqHz {
			return m, fmt.Errorf("%s: ambiguous peak", phase)
		}
	}
	toa, _ := airtime.PresetTimeOnAir(preset, airtime.RepresentativeFramePayloadBytes)
	return measurement{float64(toa.Microseconds()) / 1000, *u, stats.PeakFreqHz, stats.MaxDB}, nil
}
