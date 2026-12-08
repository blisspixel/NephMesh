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
	"math"
	"sort"
)

const (
	// DefaultFalseAlarmRate is the default per-sample false-alarm probability
	// (P_FA = 1%) used to derive the detection threshold margin from the
	// Gamma(K, 1) noise distribution.
	DefaultFalseAlarmRate = 0.01

	// DefaultAveragingCount is the default number of raw FFT passes averaged
	// per sample (K = 1 matches unaveraged hackrf_sweep rows).
	DefaultAveragingCount = 1

	// DefaultPresenceAlpha is the family-wise false-alarm rate (alpha = 0.05)
	// used for the Bonferroni-corrected binomial presence bar in Classify.
	DefaultPresenceAlpha = 0.05
)

// MarginDB returns the threshold margin in dB above the 25th-percentile noise
// floor that achieves per-sample false-alarm probability pfa when each sample
// is the linear-power mean of k independent exponential (single-FFT) noise
// samples: 10 * log10(G_k^-1(1 - pfa) / G_k^-1(0.25)), where G_k is the
// Gamma(k, 1) CDF.
func MarginDB(k int, pfa float64) float64 {
	return MarginDBAtPercentile(k, pfa, 25)
}

// MarginDBAtPercentile generalizes MarginDB to an arbitrary noise-floor
// percentile (0..100).
func MarginDBAtPercentile(k int, pfa, noisePercentile float64) float64 {
	if k < 1 {
		k = 1
	}
	if pfa <= 0 || pfa >= 1 {
		pfa = DefaultFalseAlarmRate
	}
	qFloor := noisePercentile / 100
	if qFloor <= 0 || qFloor >= 1 {
		qFloor = 0.25
	}
	hi := gammaQuantile(k, 1-pfa)
	lo := gammaQuantile(k, qFloor)
	if lo <= 0 || hi <= 0 {
		return 0
	}
	return 10 * math.Log10(hi/lo)
}

// gammaCDF returns the CDF of the Erlang/Gamma(k, 1) distribution at x >= 0:
// G_k(x) = 1 - exp(-x) * sum_{j=0}^{k-1} x^j / j!.
func gammaCDF(k int, x float64) float64 {
	if x <= 0 {
		return 0
	}
	if k <= 1 {
		return -math.Expm1(-x)
	}
	// Sum survival terms in log space so large k or x never overflow.
	logX := math.Log(x)
	surv := 0.0
	for j := 0; j < k; j++ {
		lg, _ := math.Lgamma(float64(j + 1))
		surv += math.Exp(float64(j)*logX - x - lg)
	}
	cdf := 1 - surv
	if cdf < 0 {
		return 0
	}
	if cdf > 1 {
		return 1
	}
	return cdf
}

// gammaQuantile inverts gammaCDF(k, x) = q by bisection.
func gammaQuantile(k int, q float64) float64 {
	if q <= 0 {
		return 0
	}
	if k <= 1 {
		return -math.Log1p(-q)
	}
	lo := 0.0
	hi := float64(k)
	for gammaCDF(k, hi) < q {
		hi *= 2
	}
	for i := 0; i < 80; i++ {
		mid := 0.5 * (lo + hi)
		if gammaCDF(k, mid) < q {
			lo = mid
		} else {
			hi = mid
		}
	}
	return 0.5 * (lo + hi)
}

// MinPresentCount returns the smallest count c (1 <= c <= samples+1) such that
// P(Binomial(samples, pfa) >= c) <= alpha / bins. For example, with samples=200,
// pfa=0.01, alpha=0.05, bins=26, c is 8.
func MinPresentCount(samples int, pfa, alpha float64, bins int) int {
	if samples <= 0 {
		return 1
	}
	if bins < 1 {
		bins = 1
	}
	if pfa <= 0 {
		return 1
	}
	if pfa >= 1 {
		return samples + 1
	}
	if alpha <= 0 || alpha >= 1 {
		alpha = DefaultPresenceAlpha
	}
	bar := alpha / float64(bins)
	// Accumulate upper tail from j = samples downward until adding j would
	// exceed bar; the previous j is the smallest c with tail <= bar.
	tail := 0.0
	best := samples + 1
	for j := samples; j >= 1; j-- {
		tail += spectrumBinomialPMF(samples, j, pfa)
		if tail <= bar {
			best = j
		} else {
			break
		}
	}
	return best
}

func spectrumBinomialPMF(n, k int, p float64) float64 {
	lgN, _ := math.Lgamma(float64(n + 1))
	lgK, _ := math.Lgamma(float64(k + 1))
	lgNK, _ := math.Lgamma(float64(n - k + 1))
	return math.Exp(lgN - lgK - lgNK + float64(k)*math.Log(p) + float64(n-k)*math.Log(1-p))
}

// LinearMeanDB converts dB power samples to linear power, takes the arithmetic
// mean, and converts back to dB. Shifts by the maximum dB value so extreme
// power levels never underflow or overflow.
func LinearMeanDB(powersDB []float64) float64 {
	if len(powersDB) == 0 {
		return 0
	}
	maxDB := powersDB[0]
	for _, p := range powersDB[1:] {
		if p > maxDB {
			maxDB = p
		}
	}
	sum := 0.0
	for _, p := range powersDB {
		sum += math.Pow(10, (p-maxDB)/10)
	}
	return maxDB + 10*math.Log10(sum/float64(len(powersDB)))
}

// AveragePasses groups each frequency bin's time series into non-overlapping
// blocks of k consecutive passes and replaces each complete block with its
// linear-domain mean in dB. When k <= 1, series is returned unchanged. Any
// trailing partial block shorter than k is dropped so every output sample has
// the same averaging count k.
func AveragePasses(series []BinSeries, k int) []BinSeries {
	if k <= 1 {
		return series
	}
	out := make([]BinSeries, 0, len(series))
	for _, s := range series {
		blocks := len(s.Powers) / k
		if blocks == 0 {
			continue
		}
		avg := make([]float64, blocks)
		for b := 0; b < blocks; b++ {
			avg[b] = LinearMeanDB(s.Powers[b*k : (b+1)*k])
		}
		out = append(out, BinSeries{FreqHz: s.FreqHz, Powers: avg})
	}
	return out
}

// averageBins groups flat sweep bins by rounded frequency into non-overlapping
// blocks of k samples averaged in the linear domain, returning frequency-sorted
// averaged bins. When k <= 1, bins is returned unchanged.
func averageBins(bins []Bin, k int) []Bin {
	if k <= 1 {
		return bins
	}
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
	keys := make([]int64, 0, len(byFreq))
	for key := range byFreq {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]Bin, 0, len(bins)/k)
	for _, key := range keys {
		s := byFreq[key]
		blocks := len(s.Powers) / k
		for b := 0; b < blocks; b++ {
			out = append(out, Bin{
				FreqHz:  s.FreqHz,
				PowerDB: LinearMeanDB(s.Powers[b*k : (b+1)*k]),
			})
		}
	}
	return out
}

func resolveMarginDB(opts Options) float64 {
	if opts.ThresholdMarginDB > 0 {
		return opts.ThresholdMarginDB
	}
	k := opts.AveragingCount
	if k < 1 {
		k = DefaultAveragingCount
	}
	pfa := opts.FalseAlarmRate
	if pfa <= 0 {
		pfa = DefaultFalseAlarmRate
	}
	return MarginDBAtPercentile(k, pfa, opts.NoiseFloorPercentile)
}
