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

// Package airtime models LoRa time-on-air, the physical cost of every frame a
// mesh sends. Airtime, not node count, is what a LoRa mesh actually runs out
// of: the founding scaling study (Bor et al., MSWiM 2016) and the Meshtastic
// preset link-budget work both show a channel collapses from airtime and
// collisions, and the longest-range presets have the longest airtime and
// collapse a dense channel fastest. Governing airtime as declared, enforced
// budget is the clearest thing a declarative intent system can offer over
// hand-tuned per-device configuration; this package is that model's foundation.
//
// The calculation is the standard Semtech LoRa time-on-air formula (SX1276
// datasheet section 4.1.1.7): symbol time from the spreading factor and
// bandwidth, a preamble term, and a payload symbol count that accounts for the
// coding rate, an optional CRC, the header mode, and low-data-rate optimization.
package airtime

import (
	"math"
	"time"
)

// Params are the LoRa radio parameters that determine time-on-air.
type Params struct {
	SpreadingFactor int // 7..12
	BandwidthHz     int // e.g. 250000
	CodingRate      int // the x in 4/x, so 5 means 4/5
}

// MeshtasticPreamble is the preamble length (in symbols) Meshtastic uses.
const MeshtasticPreamble = 16

// meshtasticPresets maps each Meshtastic modem preset to its radio parameters,
// tracking the firmware preset table (modemPresetToParams in RadioInterface.cpp).
// Most presets use coding rate 4/5, but the two maximum-range presets,
// LONG_MODERATE and LONG_SLOW, use the stronger 4/8 coding rate, which lengthens
// their time-on-air; getting this wrong under-counts the airtime of exactly the
// presets most likely to saturate a channel. The default is LONG_FAST.
var meshtasticPresets = map[string]Params{
	"SHORT_TURBO":   {SpreadingFactor: 7, BandwidthHz: 500000, CodingRate: 5},
	"SHORT_FAST":    {SpreadingFactor: 7, BandwidthHz: 250000, CodingRate: 5},
	"SHORT_SLOW":    {SpreadingFactor: 8, BandwidthHz: 250000, CodingRate: 5},
	"MEDIUM_FAST":   {SpreadingFactor: 9, BandwidthHz: 250000, CodingRate: 5},
	"MEDIUM_SLOW":   {SpreadingFactor: 10, BandwidthHz: 250000, CodingRate: 5},
	"LONG_FAST":     {SpreadingFactor: 11, BandwidthHz: 250000, CodingRate: 5},
	"LONG_MODERATE": {SpreadingFactor: 11, BandwidthHz: 125000, CodingRate: 8},
	"LONG_SLOW":     {SpreadingFactor: 12, BandwidthHz: 125000, CodingRate: 8},
}

// TimeOnAir returns the LoRa time-on-air of one frame with the given radio
// parameters and payload, per the Semtech formula. explicitHeader and crc match
// Meshtastic's use (both true).
func TimeOnAir(p Params, payloadBytes, preambleSymbols int, explicitHeader, crc bool) time.Duration {
	sf := float64(p.SpreadingFactor)
	// Symbol time in seconds.
	tSym := math.Exp2(sf) / float64(p.BandwidthHz)

	// Low-data-rate optimization is mandated when a symbol lasts at least 16 ms,
	// which happens at the highest spreading factors and narrow bands. RadioLib
	// enables it at >= 16 ms; the boundary is immaterial for the eight Meshtastic
	// presets (none sits exactly at 16 ms) but matters for custom params.
	de := 0.0
	if tSym >= 0.016 {
		de = 1.0
	}
	ih := 0.0
	if !explicitHeader {
		ih = 1.0
	}
	crcBits := 0.0
	if crc {
		crcBits = 1.0
	}

	tPreamble := (float64(preambleSymbols) + 4.25) * tSym

	numerator := 8*float64(payloadBytes) - 4*sf + 28 + 16*crcBits - 20*ih
	denominator := 4 * (sf - 2*de)
	// The (CR+4) multiplier in the datasheet equals the coding-rate denominator
	// x (4/x), which is CodingRate here.
	payloadSymbols := 8 + math.Max(math.Ceil(numerator/denominator)*float64(p.CodingRate), 0)
	tPayload := payloadSymbols * tSym

	return time.Duration((tPreamble + tPayload) * float64(time.Second))
}

// PresetTimeOnAir returns the time-on-air of one frame for a Meshtastic modem
// preset and payload size, using Meshtastic's defaults (16-symbol preamble,
// explicit header, CRC on). ok is false for an unknown preset.
func PresetTimeOnAir(preset string, payloadBytes int) (toa time.Duration, ok bool) {
	p, ok := meshtasticPresets[preset]
	if !ok {
		return 0, false
	}
	return TimeOnAir(p, payloadBytes, MeshtasticPreamble, true, true), true
}

// DutyCyclePercent returns the fraction of the channel one frame of the given
// time-on-air consumes when sent once per period, as a percentage. It is the
// unit an airtime budget is expressed in (for example the EU 10% ISM cap).
func DutyCyclePercent(toa, period time.Duration) float64 {
	if period <= 0 {
		return 0
	}
	return float64(toa) / float64(period) * 100
}

// Recommended airtime ceilings, as percentages. These are heuristics, not hard
// limits: Meshtastic mesh delivery degrades as channel utilization climbs
// (community guidance treats sustained use above ~25% as saturating), and a
// node's own transmit airtime should stay under the tightest regional duty
// cycle (the EU 10% ISM cap is the conservative default). The airtime-budget
// plan (docs/plans/airtime-budget.md) makes these region-aware and enforceable.
const (
	RecommendedChannelUtilizationPercent = 25.0
	RecommendedAirUtilTxPercent          = 10.0
)

// Healthy reports whether measured airtime utilization (the radio's own
// channelUtilization and airUtilTx telemetry) is within the recommended
// ceilings. It is the ground-truth check the operator surfaces as a condition.
func Healthy(channelUtilizationPercent, airUtilTxPercent float64) bool {
	return channelUtilizationPercent <= RecommendedChannelUtilizationPercent &&
		airUtilTxPercent <= RecommendedAirUtilTxPercent
}

// RepresentativeFramePayloadBytes is a typical Meshtastic application payload,
// used as a point estimate when comparing presets by time-on-air. The ratio of
// two presets' time-on-air varies by up to ~35% across frame sizes (from
// MinOnAirFrameBytes to MaxOnAirFrameBytes on air, because LoRa preamble
// overhead and coding-rate steps differ across spreading factors), so callers
// that surface a point prediction should pair it with PresetTimeOnAirRatioRange
// or state the frame-size assumption.
const RepresentativeFramePayloadBytes = 40

// MinOnAirFrameBytes and MaxOnAirFrameBytes bound the on-air LoRa frame size
// (MeshFrameHeaderBytes plus application payload) used when computing the
// time-on-air ratio range between two modem presets.
const (
	MinOnAirFrameBytes = 20
	MaxOnAirFrameBytes = 253
)

// MeshFrameHeaderBytes is the on-air Meshtastic packet header (see
// internal/meshframe.HeaderSize). Fleet estimates add this to the declared
// application payload so the floor is not below the originated frame's PHY size.
const MeshFrameHeaderBytes = 16

// PresetTimeOnAirRatioRange returns the minimum and maximum time-on-air ratio
// (desired / current) across on-air frame sizes from MinOnAirFrameBytes to
// MaxOnAirFrameBytes. ok is false if either preset is unknown.
func PresetTimeOnAirRatioRange(currentPreset, desiredPreset string) (minRatio, maxRatio float64, ok bool) {
	if _, ok1 := meshtasticPresets[currentPreset]; !ok1 {
		return 0, 0, false
	}
	if _, ok2 := meshtasticPresets[desiredPreset]; !ok2 {
		return 0, 0, false
	}
	minRatio = math.Inf(1)
	maxRatio = 0
	for n := MinOnAirFrameBytes; n <= MaxOnAirFrameBytes; n++ {
		cur, _ := PresetTimeOnAir(currentPreset, n)
		des, _ := PresetTimeOnAir(desiredPreset, n)
		if cur <= 0 {
			return 0, 0, false
		}
		r := float64(des) / float64(cur)
		if r < minRatio {
			minRatio = r
		}
		if r > maxRatio {
			maxRatio = r
		}
	}
	return minRatio, maxRatio, true
}

// PredictedChannelUtilizationPercent estimates what a node's channel utilization
// would become if its modem preset changed from current to desired, given the
// utilization the radio measures today at the current preset. Channel time is
// scaled by the two presets' time-on-air ratio at RepresentativeFramePayloadBytes;
// call PresetTimeOnAirRatioRange for the sensitivity across 20..253 on-air bytes.
// It is a prediction, not a measurement: it assumes the offered traffic is
// unchanged and cannot see a neighbor's mesh, which is exactly why the measured
// AirtimeHealthy condition remains the ground-truth check. ok is false if either
// preset is unknown or the current time-on-air is zero.
func PredictedChannelUtilizationPercent(currentPreset, desiredPreset string, measuredUtilizationPercent float64) (predicted float64, ok bool) {
	cur, ok1 := PresetTimeOnAir(currentPreset, RepresentativeFramePayloadBytes)
	des, ok2 := PresetTimeOnAir(desiredPreset, RepresentativeFramePayloadBytes)
	if !ok1 || !ok2 || cur <= 0 {
		return 0, false
	}
	return measuredUtilizationPercent * float64(des) / float64(cur), true
}

// WithinChannelBudget reports whether a (measured or predicted) channel
// utilization is within the recommended ceiling.
func WithinChannelBudget(utilizationPercent float64) bool {
	return utilizationPercent <= RecommendedChannelUtilizationPercent
}

// FleetChannelUtilizationPercent estimates the share of a shared channel that a
// fleet occupies: nodeCount nodes each originating messagesPerMinutePerNode
// frames of payloadBytes (application payload; the on-air size adds
// MeshFrameHeaderBytes) at the given preset. This is the fleet-wide view only
// the intent layer has; the per-node reconcile sees one radio, never the whole
// channel.
//
// It is a conservative floor at the declared rate if all nodes share one
// channel. It counts each originated frame once and ignores mesh rebroadcast
// amplification: Meshtastic floods, so a frame is retransmitted by relaying
// nodes up to the hop limit, and real channel utilization on a shared channel
// at the declared rate is higher than this number. A within-budget result is
// necessary but not sufficient, which is why the measured AirtimeHealthy
// condition stays the ground truth. ok is false for an unknown preset.
func FleetChannelUtilizationPercent(preset string, nodeCount, messagesPerMinutePerNode, payloadBytes int) (percent float64, ok bool) {
	return fleetChannelUtilization(preset, nodeCount, messagesPerMinutePerNode, payloadBytes, time.Minute)
}

// FleetChannelUtilizationPercentPerHour is the hourly-rate counterpart to
// FleetChannelUtilizationPercent, for fleets whose per-node traffic is below
// one message per minute (for example Meshtastic's default telemetry and
// position intervals). ok is false for an unknown preset.
func FleetChannelUtilizationPercentPerHour(preset string, nodeCount, messagesPerHourPerNode, payloadBytes int) (percent float64, ok bool) {
	return fleetChannelUtilization(preset, nodeCount, messagesPerHourPerNode, payloadBytes, time.Hour)
}

func fleetChannelUtilization(preset string, nodeCount, messagesPerPeriodPerNode, payloadBytes int, period time.Duration) (percent float64, ok bool) {
	// payloadBytes is the application payload; the originated on-air frame is
	// that plus the clear-text Meshtastic header.
	phyBytes := payloadBytes
	if payloadBytes > 0 {
		phyBytes = payloadBytes + MeshFrameHeaderBytes
	}
	toa, ok := PresetTimeOnAir(preset, phyBytes)
	if !ok || nodeCount <= 0 || messagesPerPeriodPerNode <= 0 || period <= 0 {
		return 0, ok
	}
	framesPerPeriod := float64(nodeCount) * float64(messagesPerPeriodPerNode)
	airtimePerPeriod := framesPerPeriod * float64(toa)
	return airtimePerPeriod / float64(period) * 100, true
}

// regionBand defines a Meshtastic regulatory band's frequency bounds and channel
// spacing/padding parameters (in MHz), matching Meshtastic firmware develop
// commit 738cf60 (src/mesh/RadioInterface.cpp).
type regionBand struct {
	freqStartMHz float64
	freqEndMHz   float64
	spacingMHz   float64
	paddingMHz   float64
}

var meshtasticRegionBands = map[string]regionBand{
	"US":     {freqStartMHz: 902.0, freqEndMHz: 928.0, spacingMHz: 0, paddingMHz: 0},
	"EU_868": {freqStartMHz: 869.4, freqEndMHz: 869.65, spacingMHz: 0, paddingMHz: 0},
	"EU_433": {freqStartMHz: 433.0, freqEndMHz: 434.0, spacingMHz: 0, paddingMHz: 0},
	"ANZ":    {freqStartMHz: 915.0, freqEndMHz: 928.0, spacingMHz: 0, paddingMHz: 0},
}

// presetDefaultChannelName maps each Meshtastic modem preset to the display
// name hashed when the primary channel name is empty, matching Meshtastic
// firmware develop commit 738cf60 (src/mesh/Channels.cpp,
// src/DisplayFormatters.cpp).
var presetDefaultChannelName = map[string]string{
	"SHORT_TURBO":   "ShortTurbo",
	"SHORT_FAST":    "ShortFast",
	"SHORT_SLOW":    "ShortSlow",
	"MEDIUM_FAST":   "MediumFast",
	"MEDIUM_SLOW":   "MediumSlow",
	"LONG_FAST":     "LongFast",
	"LONG_MODERATE": "LongMod",
	"LONG_SLOW":     "LongSlow",
}

// djb2Hash matches Meshtastic RadioInterface::hash (develop 738cf60).
func djb2Hash(s string) uint32 {
	var h uint32 = 5381
	for i := 0; i < len(s); i++ {
		h = ((h << 5) + h) + uint32(s[i])
	}
	return h
}

// ExpectedSlotHz computes the center frequency (Hz), zero-based slot index,
// and total slot count for a Meshtastic region, modem preset, and primary
// channel name, matching Meshtastic firmware develop commit 738cf60
// (src/mesh/RadioInterface.cpp). When primaryChannelName is empty, the preset's
// default display name is hashed. ok is false for an unknown region or preset,
// or if the preset bandwidth does not fit a slot in the region.
func ExpectedSlotHz(region, preset, primaryChannelName string) (freqHz float64, slot int, numSlots int, ok bool) {
	rb, ok := meshtasticRegionBands[region]
	if !ok {
		return 0, 0, 0, false
	}
	params, ok := meshtasticPresets[preset]
	if !ok {
		return 0, 0, 0, false
	}
	bwMHz := float64(params.BandwidthHz) / 1e6
	widthMHz := rb.spacingMHz + 2*rb.paddingMHz + bwMHz
	if widthMHz <= 0 {
		return 0, 0, 0, false
	}
	// Firmware: numChannels = round((freqEnd - freqStart + spacing) / (spacing + 2*padding + bw))
	numSlots = int(math.Round((rb.freqEndMHz - rb.freqStartMHz + rb.spacingMHz) / widthMHz))
	if numSlots <= 0 {
		return 0, 0, 0, false
	}
	name := primaryChannelName
	if name == "" {
		name = presetDefaultChannelName[preset]
	}
	slot = int(djb2Hash(name) % uint32(numSlots))
	freqMHz := rb.freqStartMHz + bwMHz/2 + rb.paddingMHz + float64(slot)*widthMHz
	return freqMHz * 1e6, slot, numSlots, true
}
