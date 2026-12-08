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

package advisor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/spectrum"
)

// stubLLM returns a canned reply and records the prompts it was given.
type stubLLM struct {
	reply        string
	err          error
	system, user string
}

func (s *stubLLM) Complete(_ context.Context, system, user string) (string, error) {
	s.system, s.user = system, user
	return s.reply, s.err
}

func sampleSituation() Situation {
	return Situation{
		Band:                  spectrum.BandStats{Band: spectrum.Band{Name: "ism-915-us", LowHz: 902e6, HighHz: 928e6}, BinCount: 26, OccupancyPercent: 34, NoiseFloorDB: -69, MaxDB: -17, PeakFreqHz: 906.5e6},
		Emissions:             []spectrum.Emission{{Class: spectrum.ClassPacket, PeakFreqHz: 906.5e6, BandwidthHz: 250e3, DutyCyclePercent: 12, PeakDB: -17, Confidence: 0.8}},
		CurrentPreset:         "LONG_FAST",
		Region:                "US",
		ApprovedPresets:       []string{"LONG_FAST", "MEDIUM_SLOW"},
		ChannelCeilingPercent: 25,
	}
}

func TestBuildPromptIncludesTheSituation(t *testing.T) {
	p := buildPrompt(sampleSituation())
	for _, want := range []string{"ism-915-us", "occupancy 34", "packet", "906.5", "LONG_FAST", "MEDIUM_SLOW", "JSON"} {
		assert.Contains(t, p, want)
	}
}

func TestBuildPromptSeparatesBandOccupancyFromChannelGuideline(t *testing.T) {
	p := buildPrompt(sampleSituation())
	want := "Sensed spectrum for band ism-915-us (902-928 MHz):\n" +
		"  band occupancy 34.0% (fraction of frequency-time cells above threshold across the whole band), noise floor -69.0 dB, peak -17.0 dB at 906.500 MHz.\n" +
		"Classified emissions (packet = LoRa-like mesh traffic, continuous/wideband = possible interference):\n" +
		"  - packet at 906.500 MHz, 250 kHz wide, duty 12%, peak -17.0 dB, confidence 0.80\n" +
		"Current modem preset: LONG_FAST. Region: US. Approved presets: LONG_FAST, MEDIUM_SLOW.\n" +
		"Single-channel LoRa utilization guideline: <= 25% (applies to one LoRa channel's device channelUtilization, not whole-band occupancy).\n\n" +
		"Recommend one action. Reply with JSON only:\n" +
		`{"action":"hold|change_preset|investigate","targetPreset":"<an approved preset, only if action is change_preset>","rationale":"<one or two sentences>","confidence":"low|medium|high"}`
	assert.Equal(t, want, p)
	assert.NotContains(t, p, "recommended ceiling")
}

func TestAdviseParsesAValidRecommendation(t *testing.T) {
	llm := &stubLLM{reply: `{"action":"hold","rationale":"packet traffic within budget","confidence":"high"}`}
	rec, raw, err := New(llm).Advise(context.Background(), sampleSituation())
	require.NoError(t, err)
	assert.Equal(t, ActionHold, rec.Action)
	assert.Equal(t, ConfidenceHigh, rec.Confidence)
	assert.NotEmpty(t, raw)
	// The model was handed the report-only framing.
	assert.Contains(t, llm.system, "only propose")
}

func TestParseHandlesFencedAndProseWrappedJSON(t *testing.T) {
	fenced := "Here is my answer:\n```json\n{\"action\":\"hold\",\"rationale\":\"quiet\",\"confidence\":\"medium\"}\n```\nthanks"
	rec, err := parseRecommendation(fenced, []string{"LONG_FAST"})
	require.NoError(t, err)
	assert.Equal(t, ActionHold, rec.Action)
	assert.Equal(t, ConfidenceMedium, rec.Confidence)
}

func TestParseHandlesBracesInProseBeforeJSON(t *testing.T) {
	// The model wraps the answer in prose that itself contains braces before the
	// real object; the extractor must skip the stray braces and find the JSON.
	in := `The options are {change} or {hold}. My answer: {"action":"hold","rationale":"quiet","confidence":"high"}`
	rec, err := parseRecommendation(in, nil)
	require.NoError(t, err)
	assert.Equal(t, ActionHold, rec.Action)
	assert.Equal(t, ConfidenceHigh, rec.Confidence)
}

func TestChangePresetToApprovedIsKept(t *testing.T) {
	reply := `{"action":"change_preset","targetPreset":"MEDIUM_SLOW","rationale":"reduce airtime","confidence":"medium"}`
	rec, err := parseRecommendation(reply, []string{"LONG_FAST", "MEDIUM_SLOW"})
	require.NoError(t, err)
	assert.Equal(t, ActionChangePreset, rec.Action)
	assert.Equal(t, "MEDIUM_SLOW", rec.TargetPreset)
}

func TestChangePresetToUnapprovedIsDowngraded(t *testing.T) {
	// A hallucinated preset outside the approved set must never survive as an
	// actionable change.
	reply := `{"action":"change_preset","targetPreset":"SHORT_TURBO","rationale":"faster","confidence":"high"}`
	rec, err := parseRecommendation(reply, []string{"LONG_FAST", "MEDIUM_SLOW"})
	require.NoError(t, err)
	assert.Equal(t, ActionInvestigate, rec.Action, "an out-of-set preset is downgraded, not obeyed")
	assert.Empty(t, rec.TargetPreset)
	assert.Contains(t, rec.Rationale, "outside the approved set")
}

func TestUnknownActionDefaultsToHold(t *testing.T) {
	rec, err := parseRecommendation(`{"action":"launch_missiles","rationale":"x","confidence":"high"}`, []string{"LONG_FAST"})
	require.NoError(t, err)
	assert.Equal(t, ActionHold, rec.Action)
}

func TestInvalidConfidenceDefaultsToLow(t *testing.T) {
	rec, err := parseRecommendation(`{"action":"hold","rationale":"x","confidence":"absolutely"}`, nil)
	require.NoError(t, err)
	assert.Equal(t, ConfidenceLow, rec.Confidence)
}

func TestParseNoJSONIsError(t *testing.T) {
	_, err := parseRecommendation("I cannot help with that.", nil)
	assert.Error(t, err)
}

func TestExtractJSONObjectHandlesNestedAndStrings(t *testing.T) {
	// Braces inside a string must not end the object early.
	in := `prefix {"a":"has } brace","b":{"c":1}} suffix`
	assert.Equal(t, `{"a":"has } brace","b":{"c":1}}`, extractJSONObject(in))
}
