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

package airtime

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTimeOnAirMatchesSemtechFormula(t *testing.T) {
	// A hand-computed reference point from the Semtech formula: SF7, BW125 kHz,
	// CR 4/5, 20-byte payload, 8-symbol preamble, explicit header, CRC on.
	// tSym = 2^7/125000 = 1.024 ms; preamble = 12.25*tSym; payload symbols = 43;
	// total = 56.576 ms.
	got := TimeOnAir(Params{SpreadingFactor: 7, BandwidthHz: 125000, CodingRate: 5}, 20, 8, true, true)
	assert.InDelta(t, 56.576, float64(got)/float64(time.Millisecond), 0.05,
		"time-on-air must match the Semtech reference calculation")
}

func TestLowDataRateOptimizationKicksInAtHighSF(t *testing.T) {
	// SF12/BW125 has a symbol time above 16 ms, so low-data-rate optimization
	// applies and a 40-byte frame is well over a second on air, the physical
	// reason the longest-range presets collapse a dense channel fastest.
	toa, ok := PresetTimeOnAir("LONG_SLOW", 40)
	assert.True(t, ok)
	assert.Greater(t, toa, time.Second, "SF12 narrow-band frames are seconds long")
}

func TestRangeTradesOffAgainstAirtime(t *testing.T) {
	// Longer-range presets cost strictly more airtime for the same payload,
	// which is the tension an airtime budget has to govern.
	shortFast, _ := PresetTimeOnAir("SHORT_FAST", 40)
	mediumSlow, _ := PresetTimeOnAir("MEDIUM_SLOW", 40)
	longFast, _ := PresetTimeOnAir("LONG_FAST", 40)
	assert.Less(t, shortFast, mediumSlow)
	assert.Less(t, mediumSlow, longFast)
}

func TestLargerPayloadCostsMoreAirtime(t *testing.T) {
	small, _ := PresetTimeOnAir("LONG_FAST", 16)
	large, _ := PresetTimeOnAir("LONG_FAST", 200)
	assert.Less(t, small, large)
}

func TestUnknownPresetReported(t *testing.T) {
	_, ok := PresetTimeOnAir("NOT_A_PRESET", 40)
	assert.False(t, ok)
}

func TestHealthyRespectsCeilings(t *testing.T) {
	assert.True(t, Healthy(10, 2), "well under both ceilings")
	assert.True(t, Healthy(RecommendedChannelUtilizationPercent, RecommendedAirUtilTxPercent), "at the ceilings is still healthy")
	assert.False(t, Healthy(40, 2), "channel utilization over ceiling")
	assert.False(t, Healthy(10, 15), "transmit airtime over ceiling")
}

func TestDutyCyclePercent(t *testing.T) {
	// A 1-second frame once every 10 seconds is 10% of the channel.
	assert.InDelta(t, 10.0, DutyCyclePercent(time.Second, 10*time.Second), 1e-9)
	assert.Equal(t, 0.0, DutyCyclePercent(time.Second, 0), "a zero period is guarded")
}

func TestPredictedChannelUtilizationScalesWithTimeOnAir(t *testing.T) {
	// Switching from a fast preset to a slower, longer-range one multiplies
	// per-frame time-on-air, so predicted utilization rises by the same ratio.
	slowToa, _ := PresetTimeOnAir("LONG_SLOW", RepresentativeFramePayloadBytes)
	fastToa, _ := PresetTimeOnAir("SHORT_FAST", RepresentativeFramePayloadBytes)
	ratio := float64(slowToa) / float64(fastToa)

	got, ok := PredictedChannelUtilizationPercent("SHORT_FAST", "LONG_SLOW", 5.0)
	assert.True(t, ok)
	assert.InDelta(t, 5.0*ratio, got, 1e-9, "predicted utilization scales by the time-on-air ratio")
	assert.Greater(t, got, 5.0, "a slower, longer-range preset raises utilization")

	// The reverse direction lowers it.
	down, ok := PredictedChannelUtilizationPercent("LONG_SLOW", "SHORT_FAST", 20.0)
	assert.True(t, ok)
	assert.Less(t, down, 20.0, "a faster preset lowers utilization")
}

func TestPredictedChannelUtilizationUnknownPreset(t *testing.T) {
	_, ok := PredictedChannelUtilizationPercent("NOPE", "LONG_FAST", 5.0)
	assert.False(t, ok, "an unknown current preset yields no prediction")
	_, ok = PredictedChannelUtilizationPercent("LONG_FAST", "NOPE", 5.0)
	assert.False(t, ok, "an unknown desired preset yields no prediction")
}

func TestWithinChannelBudget(t *testing.T) {
	assert.True(t, WithinChannelBudget(RecommendedChannelUtilizationPercent))
	assert.True(t, WithinChannelBudget(10.0))
	assert.False(t, WithinChannelBudget(RecommendedChannelUtilizationPercent+0.1))
}

func TestFleetChannelUtilizationMatchesHandCalculation(t *testing.T) {
	// SHORT_FAST (SF7, BW250k, CR4/5), 40-byte application payload plus the
	// 16-byte Meshtastic header, 16-symbol preamble. Ten nodes at 6 messages/min
	// is 60 frames/min. The expected percent is computed from the same ToA
	// function so a formula change is caught by TestTimeOnAirMatchesSemtechFormula.
	toa, ok := PresetTimeOnAir("SHORT_FAST", 40+MeshFrameHeaderBytes)
	assert.True(t, ok)
	want := 60 * float64(toa) / float64(time.Minute) * 100
	got, ok := FleetChannelUtilizationPercent("SHORT_FAST", 10, 6, 40)
	assert.True(t, ok)
	assert.InDelta(t, want, got, 1e-9, "fleet utilization must include the on-air header")
	assert.Greater(t, got, 4.5, "header bytes must raise the floor above the 40-byte-only figure")
}

func TestFleetChannelUtilizationScalesWithFleetAndRate(t *testing.T) {
	base, _ := FleetChannelUtilizationPercent("MEDIUM_SLOW", 10, 6, 40)
	moreNodes, _ := FleetChannelUtilizationPercent("MEDIUM_SLOW", 20, 6, 40)
	moreRate, _ := FleetChannelUtilizationPercent("MEDIUM_SLOW", 10, 12, 40)
	assert.InDelta(t, 2*base, moreNodes, 1e-9, "doubling the fleet doubles the floor")
	assert.InDelta(t, 2*base, moreRate, 1e-9, "doubling the message rate doubles the floor")
}

func TestFleetChannelUtilizationTripsBudgetForDenseFleet(t *testing.T) {
	// A large fleet on a long-range preset exceeds the recommended ceiling even by
	// the conservative floor, so infeasibility is certain.
	got, ok := FleetChannelUtilizationPercent("LONG_FAST", 100, 12, 40)
	assert.True(t, ok)
	assert.False(t, WithinChannelBudget(got), "a dense fleet on a slow preset is over budget by the floor alone")
}

func TestFleetChannelUtilizationGuards(t *testing.T) {
	_, ok := FleetChannelUtilizationPercent("NOT_A_PRESET", 10, 6, 40)
	assert.False(t, ok, "an unknown preset yields no estimate")
	got, ok := FleetChannelUtilizationPercent("LONG_FAST", 0, 6, 40)
	assert.True(t, ok, "a known preset with no nodes is a valid zero, not an error")
	assert.Equal(t, 0.0, got)
	got, ok = FleetChannelUtilizationPercent("LONG_FAST", 10, 0, 40)
	assert.True(t, ok)
	assert.Equal(t, 0.0, got, "no offered traffic is zero utilization")
}

func TestLongPresetsUseCodingRate48(t *testing.T) {
	// LONG_MODERATE and LONG_SLOW use 4/8 coding (per the Meshtastic firmware
	// preset table), which lengthens their time-on-air versus 4/5. Pin LONG_SLOW
	// (SF12, BW125k, CR4/8, 40-byte payload): ~3023 ms. A regression to 4/5 would
	// compute ~2236 ms, well below the assertion.
	toa, ok := PresetTimeOnAir("LONG_SLOW", 40)
	assert.True(t, ok)
	ms := float64(toa.Microseconds()) / 1000
	assert.InDelta(t, 3022.8, ms, 5.0, "LONG_SLOW time-on-air must reflect 4/8 coding")
	assert.Greater(t, ms, 2900.0, "a regression to 4/5 coding (~2236 ms) would fail this")
}

func TestFleetChannelUtilizationPerHourMatchesDefaultFleet(t *testing.T) {
	// 64 nodes on LONG_FAST at 1 message per hour per node with 40-byte payloads
	// (~56 bytes on air) is about 1.2% of the channel and within budget.
	got, ok := FleetChannelUtilizationPercentPerHour("LONG_FAST", 64, 1, 40)
	assert.True(t, ok)
	assert.InDelta(t, 1.2, got, 0.1)
	assert.True(t, WithinChannelBudget(got))

	// 60 messages per hour equals 1 message per minute.
	perMin, ok := FleetChannelUtilizationPercent("LONG_FAST", 64, 1, 40)
	assert.True(t, ok)
	perHour, ok := FleetChannelUtilizationPercentPerHour("LONG_FAST", 64, 60, 40)
	assert.True(t, ok)
	assert.InDelta(t, perMin, perHour, 1e-9)

	// Unknown preset and zero-traffic guards.
	_, ok = FleetChannelUtilizationPercentPerHour("NOPE", 64, 1, 40)
	assert.False(t, ok)
	zero, ok := FleetChannelUtilizationPercentPerHour("LONG_FAST", 64, 0, 40)
	assert.True(t, ok)
	assert.Equal(t, 0.0, zero)
}

func TestPresetTimeOnAirRatioRange(t *testing.T) {
	// Pin the five reference on-air frame sizes (20, 36, 56, 90, 253 B) and
	// verify PresetTimeOnAirRatioRange across every size in 20..253 B.
	sizes := []int{20, 36, 56, 90, 253}
	cases := []struct {
		desired      string
		sampleRatios []float64
		wantMin      float64
		wantMax      float64
	}{
		{"LONG_MODERATE", []float64{2.83, 2.92, 3.18, 3.32, 3.75}, 2.83, 3.75},
		{"LONG_SLOW", []float64{4.99, 5.83, 5.97, 6.08, 6.76}, 4.99, 6.79},
		{"MEDIUM_SLOW", []float64{0.55, 0.54, 0.53, 0.54, 0.55}, 0.50, 0.564},
	}
	for _, tc := range cases {
		t.Run(tc.desired, func(t *testing.T) {
			for i, sz := range sizes {
				cur, ok1 := PresetTimeOnAir("LONG_FAST", sz)
				des, ok2 := PresetTimeOnAir(tc.desired, sz)
				assert.True(t, ok1 && ok2)
				assert.InDelta(t, tc.sampleRatios[i], float64(des)/float64(cur), 0.01)
			}
			minR, maxR, ok := PresetTimeOnAirRatioRange("LONG_FAST", tc.desired)
			assert.True(t, ok)
			assert.InDelta(t, tc.wantMin, minR, 0.01)
			assert.InDelta(t, tc.wantMax, maxR, 0.01)
			assert.LessOrEqual(t, minR, maxR)
		})
	}
	_, _, ok := PresetTimeOnAirRatioRange("NOPE", "LONG_FAST")
	assert.False(t, ok)
	_, _, ok = PresetTimeOnAirRatioRange("LONG_FAST", "NOPE")
	assert.False(t, ok)
}

func TestExpectedSlotHzMatchesFirmwareTable(t *testing.T) {
	// Reference table from Meshtastic firmware develop 738cf60
	// (src/mesh/RadioInterface.cpp, US 902-928 MHz, empty primary channel name).
	cases := []struct {
		preset   string
		numSlots int
		slot     int
		freqHz   float64
	}{
		{"LONG_FAST", 104, 19, 906.875e6},
		{"LONG_MODERATE", 208, 5, 902.6875e6},
		{"LONG_SLOW", 208, 26, 905.3125e6},
		{"MEDIUM_SLOW", 104, 51, 914.875e6},
		{"MEDIUM_FAST", 104, 44, 913.125e6},
	}
	for _, tc := range cases {
		t.Run(tc.preset, func(t *testing.T) {
			freqHz, slot, numSlots, ok := ExpectedSlotHz("US", tc.preset, "")
			assert.True(t, ok)
			assert.Equal(t, tc.numSlots, numSlots)
			assert.Equal(t, tc.slot, slot)
			assert.InDelta(t, tc.freqHz, freqHz, 1.0)
		})
	}

	// EU_868 has 1 slot at 250 kHz centered at 869.525 MHz.
	freqHz, slot, numSlots, ok := ExpectedSlotHz("EU_868", "LONG_FAST", "")
	assert.True(t, ok)
	assert.Equal(t, 1, numSlots)
	assert.Equal(t, 0, slot)
	assert.InDelta(t, 869.525e6, freqHz, 1.0)

	// Custom primary channel name hashes that name instead of the preset name.
	customHz, customSlot, customTotal, ok := ExpectedSlotHz("US", "LONG_FAST", "relief")
	assert.True(t, ok)
	assert.Equal(t, 104, customTotal)
	assert.NotEqual(t, 19, customSlot)
	assert.GreaterOrEqual(t, customHz, 902e6)
	assert.Less(t, customHz, 928e6)

	// Unknown region or preset returns ok=false.
	_, _, _, ok = ExpectedSlotHz("MARS", "LONG_FAST", "")
	assert.False(t, ok)
	_, _, _, ok = ExpectedSlotHz("US", "NOPE", "")
	assert.False(t, ok)
}
