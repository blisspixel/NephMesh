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

package spectrum

import (
	"io"
	"math"
	"sort"
)

// Classification moves sensing from "the band is busy" to "busy with what". It
// reads a sweep's time structure (many passes over the same frequencies) rather
// than a single snapshot, so it can tell a packet-shaped emitter (a LoRa mesh:
// narrow and intermittent) from sustained or wideband interference (a carrier or
// a jammer: wide, or always on). It is deliberately a signature separation, not a
// jammer detector: it labels the time-frequency shape of energy with a confidence
// and an explicit unknown. Telling one mesh from another (mine versus a
// neighbor's) needs frame decode, which this does not do; that stays out of
// scope. The whole path is receive-only.

// EmissionClass is the time-frequency shape of a detected emission.
type EmissionClass string

const (
	// ClassPacket is narrow and intermittent: the shape of LoRa/Meshtastic
	// traffic (mine or a neighbor's; distinguishing them needs decode).
	ClassPacket EmissionClass = "packet"
	// ClassContinuous is narrow but sustained: a carrier or a narrowband
	// interferer that holds the frequency.
	ClassContinuous EmissionClass = "continuous"
	// ClassWideband spans many bins: broadband energy, the classic interference
	// or jamming shape when it is also sustained.
	ClassWideband EmissionClass = "wideband"
	// ClassUnknown is energy whose shape does not fall cleanly into the above.
	ClassUnknown EmissionClass = "unknown"
)

// BinSeries is one frequency bin's power over the whole capture: the time series
// classification reads to measure a bin's duty cycle.
type BinSeries struct {
	FreqHz float64
	Powers []float64
}

// Emission is a detected signal: a contiguous run of active frequency bins with
// its measured time-frequency features and a class.
type Emission struct {
	LowHz            float64       `json:"lowHz"`
	HighHz           float64       `json:"highHz"`
	BandwidthHz      float64       `json:"bandwidthHz"`
	PeakFreqHz       float64       `json:"peakFreqHz"`
	PeakDB           float64       `json:"peakDb"`
	DutyCyclePercent float64       `json:"dutyCyclePercent"`
	Class            EmissionClass `json:"class"`
	Confidence       float64       `json:"confidence"`
}

// ClassifyOptions tunes detection and the class boundaries.
type ClassifyOptions struct {
	Options
	// PresentDutyPercent is an optional minimum fraction of samples above
	// threshold for a bin to count as carrying an emitter. When PresenceAlpha
	// and FalseAlarmRate are set, a bin must also clear the Bonferroni-corrected
	// binomial presence bar P(Binomial(T, P_FA) >= c) <= alpha / B.
	PresentDutyPercent float64
	// PresenceAlpha is the family-wise false-alarm rate across the band's bins
	// for the binomial presence test (default 0.05). Set <= 0 to rely solely on
	// PresentDutyPercent.
	PresenceAlpha float64
	// SustainedDutyPercent is the duty above which a narrow emission is
	// continuous rather than packet-shaped.
	SustainedDutyPercent float64
	// WidebandHz is the bandwidth above which an emission is wideband regardless
	// of duty.
	WidebandHz float64
}

// DefaultClassifyOptions uses the Gamma(K, 1) margin for K=1 and P_FA=1%
// (~12.04 dB above the 25th-percentile floor) paired with a Bonferroni binomial
// presence bar (alpha = 0.05 across in-band bins). An emission wider than
// 1.5 MHz is wideband, and a narrow emission held above 60% duty is continuous
// rather than packet-shaped.
func DefaultClassifyOptions() ClassifyOptions {
	return ClassifyOptions{
		Options:              DefaultOptions(),
		PresenceAlpha:        DefaultPresenceAlpha,
		SustainedDutyPercent: 60,
		WidebandHz:           1_500_000,
	}
}

// ParseSweepSeries reads rtl_power/hackrf_sweep CSV into per-frequency time
// series. Each bin center collects one power sample per sweep pass that covered
// it, preserving the time structure that ParseSweep flattens away. Non-finite
// samples are dropped. Bins are returned sorted by frequency.
func ParseSweepSeries(r io.Reader) ([]BinSeries, error) {
	bins, err := ParseSweep(r)
	if err != nil {
		return nil, err
	}
	// Group by rounded center frequency; hackrf_sweep uses a stable bin grid
	// across passes, so the same center recurs each sweep.
	byFreq := make(map[int64]*BinSeries)
	for _, b := range bins {
		key := int64(math.Round(b.FreqHz))
		s, ok := byFreq[key]
		if !ok {
			s = &BinSeries{FreqHz: b.FreqHz}
			byFreq[key] = s
		}
		s.Powers = append(s.Powers, b.PowerDB)
	}
	out := make([]BinSeries, 0, len(byFreq))
	for _, s := range byFreq {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FreqHz < out[j].FreqHz })
	return out, nil
}

// binFeature is a per-bin intermediate: its duty cycle and peak.
type binFeature struct {
	freqHz  float64
	duty    float64 // percent of samples above the bin's own threshold
	peakDB  float64
	present bool
}

// Classify detects emissions within a band from a time-resolved sweep and labels
// each by its time-frequency shape. It computes each bin's own noise floor and
// duty cycle, groups adjacent present bins into emissions, and classifies each by
// bandwidth and duty. A band with too little data yields no emissions rather than
// a guess.
func Classify(series []BinSeries, band Band, opts ClassifyOptions) []Emission {
	if opts.AveragingCount > 1 {
		series = AveragePasses(series, opts.AveragingCount)
	}
	inBand := make([]BinSeries, 0, len(series))
	for _, s := range series {
		if s.FreqHz < band.LowHz || s.FreqHz >= band.HighHz || len(s.Powers) == 0 {
			continue
		}
		inBand = append(inBand, s)
	}
	if len(inBand) == 0 {
		return nil
	}

	// Band noise floor from the requested low percentile across all in-band
	// frequency-time samples. Pooling every sample keeps the floor estimate
	// unbiased for the Gamma(K, 1) noise distribution (unlike taking a low
	// percentile of per-bin low percentiles, which biases the threshold downward
	// on single-FFT noise and inflates false alarms) while staying anchored to
	// quiet samples as long as fewer than (100 - NoiseFloorPercentile)% of
	// frequency-time cells carry signal. A continuous emitter covering more than
	// that share of the band leaves no quiet reference; relative thresholding
	// cannot detect that, and it is a documented limit.
	totalSamples := 0
	for _, s := range inBand {
		totalSamples += len(s.Powers)
	}
	pooled := make([]float64, 0, totalSamples)
	for _, s := range inBand {
		pooled = append(pooled, s.Powers...)
	}
	threshold := percentile(pooled, opts.NoiseFloorPercentile) + resolveMarginDB(opts.Options)

	useBinomial := opts.PresenceAlpha > 0 && opts.FalseAlarmRate > 0
	feats := make([]binFeature, 0, len(inBand))
	for _, s := range inBand {
		above := 0
		peak := s.Powers[0]
		for _, p := range s.Powers {
			if p > threshold {
				above++
			}
			if p > peak {
				peak = p
			}
		}
		duty := float64(above) / float64(len(s.Powers)) * 100
		present := true
		if useBinomial {
			minCount := MinPresentCount(len(s.Powers), opts.FalseAlarmRate, opts.PresenceAlpha, len(inBand))
			present = above >= minCount
		}
		if opts.PresentDutyPercent > 0 {
			present = present && duty >= opts.PresentDutyPercent
		} else if !useBinomial {
			present = above > 0
		}
		feats = append(feats, binFeature{
			freqHz:  s.FreqHz,
			duty:    duty,
			peakDB:  peak,
			present: present,
		})
	}
	step := gridStep(feats)
	// feats are already frequency-sorted (series is). Group contiguous present
	// bins into emissions.
	var emissions []Emission
	i := 0
	for i < len(feats) {
		if !feats[i].present {
			i++
			continue
		}
		j := i
		for j+1 < len(feats) && feats[j+1].present && feats[j+1].freqHz-feats[j].freqHz <= 1.5*step {
			j++
		}
		emissions = append(emissions, buildEmission(feats[i:j+1], opts))
		i = j + 1
	}
	return emissions
}

// gridStep infers the sweep's bin spacing from the median positive gap between
// consecutive in-band bins, so run-grouping works at any sweep resolution rather
// than assuming a fixed 1 MHz grid (a coarser grid would otherwise break every
// run into single bins). The median, not the minimum, is used deliberately: a
// single sub-grid gap (overlapping or mis-tiled hackrf_sweep segments, a
// fractional final tile, or two rows with different bin widths) would otherwise
// shrink the step and collapse every run into single bins, misreading one
// wideband emitter as many narrow ones. A lone bin has no spacing; default to
// 1 MHz. Runs are then extended across bins within 1.5 grid steps, so a real
// frequency gap or an intervening below-duty bin ends the run.
func gridStep(feats []binFeature) float64 {
	gaps := make([]float64, 0, len(feats))
	for i := 1; i < len(feats); i++ {
		if g := feats[i].freqHz - feats[i-1].freqHz; g > 0 {
			gaps = append(gaps, g)
		}
	}
	if len(gaps) == 0 {
		return 1_000_000
	}
	sort.Float64s(gaps)
	return gaps[len(gaps)/2]
}

func buildEmission(run []binFeature, opts ClassifyOptions) Emission {
	low := run[0].freqHz
	high := run[len(run)-1].freqHz
	// Occupied width is the run's own spacing: (n-1) gaps plus one bin. Using
	// the global grid step here is wrong when quiet bins sit far away (median
	// gap becomes several MHz and a one-bin carrier looks wideband). A single
	// bin has no measured width and is not called wideband.
	var bandwidth float64
	if len(run) >= 2 {
		binWidth := (high - low) / float64(len(run)-1)
		bandwidth = high - low + binWidth
	}
	var maxDuty, peak, peakFreq float64
	peak = run[0].peakDB
	peakFreq = run[0].freqHz
	for _, f := range run {
		if f.duty > maxDuty {
			maxDuty = f.duty
		}
		if f.peakDB > peak {
			peak = f.peakDB
			peakFreq = f.freqHz
		}
	}
	class, conf := classify(bandwidth, maxDuty, len(run), opts)
	return Emission{
		LowHz:            low,
		HighHz:           high,
		BandwidthHz:      bandwidth,
		PeakFreqHz:       peakFreq,
		PeakDB:           peak,
		DutyCyclePercent: maxDuty,
		Class:            class,
		Confidence:       conf,
	}
}

// classify labels an emission from its bandwidth and peak duty cycle. Wide energy
// is wideband; narrow energy is continuous when it is held above the sustained
// threshold and packet-shaped when it is intermittent. Confidence falls near the
// decision boundaries and when a single bin makes the width ambiguous.
func classify(bandwidthHz, dutyPercent float64, binCount int, opts ClassifyOptions) (EmissionClass, float64) {
	if bandwidthHz >= opts.WidebandHz {
		// Confidence reflects both evidence strength (duty relative to sustained)
		// and bandwidth past the wideband threshold, so weak marginal runs never
		// report 1.00 solely from width.
		sustained := opts.SustainedDutyPercent
		if sustained <= 0 {
			sustained = 60
		}
		dutyFactor := clamp(dutyPercent/sustained, 0.1, 1)
		widthFactor := clamp(bandwidthHz/(2*opts.WidebandHz), 0.5, 1)
		return ClassWideband, dutyFactor * widthFactor
	}
	// A single-bin emission has no measured width, so narrow-band shape is less
	// certain; cap its confidence.
	widthConf := 1.0
	if binCount <= 1 {
		widthConf = 0.6
	}
	if dutyPercent >= opts.SustainedDutyPercent {
		conf := clamp((dutyPercent-opts.SustainedDutyPercent)/(100-opts.SustainedDutyPercent), 0.5, 1) * widthConf
		return ClassContinuous, conf
	}
	// Packet-shaped: intermittent and narrow. Confidence is higher the further
	// below the sustained boundary the duty sits.
	conf := clamp((opts.SustainedDutyPercent-dutyPercent)/opts.SustainedDutyPercent, 0.5, 1) * widthConf
	return ClassPacket, conf
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
