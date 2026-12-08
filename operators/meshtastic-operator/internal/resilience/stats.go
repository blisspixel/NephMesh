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

package resilience

import (
	"fmt"
	"math"
)

const (
	// DefaultAlpha is the two-sided significance level for exact binomial
	// confidence intervals (0.05 = 95% confidence).
	DefaultAlpha = 0.05

	// EvidenceSufficient reports that the confidence interval for the
	// after-minus-before message-delivery difference lies entirely inside or
	// entirely outside the configured tolerance.
	EvidenceSufficient = "sufficient"

	// EvidenceInsufficient reports that the confidence interval for the
	// after-minus-before message-delivery difference straddles the tolerance
	// boundary, so the sample is too small to confirm or rule out a drop.
	EvidenceInsufficient = "insufficient"
)

// BinomialInterval is an exact Clopper-Pearson two-sided confidence interval
// for a binomial proportion delivered/sent.
type BinomialInterval struct {
	Delivered int     `json:"delivered"`
	Sent      int     `json:"sent"`
	Ratio     float64 `json:"ratio"`
	Lower     float64 `json:"lower"`
	Upper     float64 `json:"upper"`
}

// DifferenceInterval bounds the after-minus-before message-delivery difference
// using Newcombe's square-and-add combination of the two exact phase intervals.
type DifferenceInterval struct {
	Difference float64 `json:"difference"`
	Lower      float64 `json:"lower"`
	Upper      float64 `json:"upper"`
}

// ClopperPearson returns the exact two-sided (1 - alpha) binomial confidence
// interval [lower, upper] for delivered successes in sent independent trials.
// When sent <= 0, both bounds are 0.
func ClopperPearson(delivered, sent int, alpha float64) (lower, upper float64) {
	if sent <= 0 {
		return 0, 0
	}
	if alpha <= 0 || alpha >= 1 {
		alpha = DefaultAlpha
	}
	if delivered < 0 {
		delivered = 0
	}
	if delivered > sent {
		delivered = sent
	}
	halfAlpha := alpha / 2

	if delivered == 0 {
		lower = 0
	} else if delivered == sent {
		lower = math.Pow(halfAlpha, 1.0/float64(sent))
	} else {
		// Solve P(Binomial(sent, p) >= delivered) = alpha/2 on [0, 1].
		lo, hi := 0.0, 1.0
		for i := 0; i < 64; i++ {
			mid := 0.5 * (lo + hi)
			if binomialUpperTail(sent, delivered, mid) < halfAlpha {
				lo = mid
			} else {
				hi = mid
			}
		}
		lower = 0.5 * (lo + hi)
	}

	if delivered == sent {
		upper = 1
	} else if delivered == 0 {
		upper = 1 - math.Pow(halfAlpha, 1.0/float64(sent))
	} else {
		// Solve P(Binomial(sent, p) <= delivered) = alpha/2 on [0, 1].
		lo, hi := 0.0, 1.0
		for i := 0; i < 64; i++ {
			mid := 0.5 * (lo + hi)
			if binomialLowerTail(sent, delivered, mid) > halfAlpha {
				lo = mid
			} else {
				hi = mid
			}
		}
		upper = 0.5 * (lo + hi)
	}
	return lower, upper
}

// BinomialCI builds a BinomialInterval for delivered/sent at significance alpha.
// Returns nil when sent <= 0.
func BinomialCI(delivered, sent int, alpha float64) *BinomialInterval {
	if sent <= 0 {
		return nil
	}
	lo, hi := ClopperPearson(delivered, sent, alpha)
	return &BinomialInterval{
		Delivered: delivered,
		Sent:      sent,
		Ratio:     float64(delivered) / float64(sent),
		Lower:     lo,
		Upper:     hi,
	}
}

// DifferenceCI combines the before and after phase intervals into a confidence
// interval for (after.Ratio - before.Ratio) using Newcombe's hybrid method
// (Method 10, substituting the exact Clopper-Pearson phase bounds).
func DifferenceCI(before, after *BinomialInterval) *DifferenceInterval {
	if before == nil || after == nil || before.Sent <= 0 || after.Sent <= 0 {
		return nil
	}
	diff := after.Ratio - before.Ratio
	dl := math.Hypot(after.Ratio-after.Lower, before.Upper-before.Ratio)
	du := math.Hypot(after.Upper-after.Ratio, before.Ratio-before.Lower)
	lo := diff - dl
	if lo < -1 {
		lo = -1
	}
	hi := diff + du
	if hi > 1 {
		hi = 1
	}
	return &DifferenceInterval{
		Difference: diff,
		Lower:      lo,
		Upper:      hi,
	}
}

// EvidenceForDrop reports EvidenceSufficient when the confidence interval for
// (after - before) lies entirely inside [-tolerance, +1] (confirming delivery
// held within tolerance) or entirely below -tolerance (confirming a drop worse
// than tolerance). Otherwise it reports EvidenceInsufficient.
func EvidenceForDrop(diff *DifferenceInterval, tolerance float64) string {
	if diff == nil {
		return EvidenceInsufficient
	}
	if diff.Lower >= -tolerance || diff.Upper < -tolerance {
		return EvidenceSufficient
	}
	return EvidenceInsufficient
}

// RequiredMessagesPerPhase computes the per-phase message count required for a
// one-sided two-proportion non-inferiority test at significance alpha and power
// (for example, expectedDelivery=0.98, margin=0.05, alpha=0.05, power=0.80
// yields 97 messages per phase). Returns 0 for invalid inputs.
func RequiredMessagesPerPhase(expectedDelivery, margin, alpha, power float64) int {
	if expectedDelivery <= 0 || expectedDelivery >= 1 || margin <= 0 || margin >= 1 ||
		alpha <= 0 || alpha >= 0.5 || power <= 0.5 || power >= 1 {
		return 0
	}
	zAlpha := normalQuantile(1 - alpha)
	zBeta := normalQuantile(power)
	z := zAlpha + zBeta
	n := z * z * 2 * expectedDelivery * (1 - expectedDelivery) / (margin * margin)
	return int(math.Ceil(n))
}

// FormatSampleSize formats the per-phase sample-size guidance for a chosen
// baseline delivery ratio, drop margin, one-sided alpha, and power.
func FormatSampleSize(expectedDelivery, margin, alpha, power float64) string {
	n := RequiredMessagesPerPhase(expectedDelivery, margin, alpha, power)
	if n == 0 {
		return "invalid sample-size parameters"
	}
	return fmt.Sprintf("%d messages per phase (expected %.0f%% delivery, %.2f margin, one-sided %.0f%% alpha, %.0f%% power)",
		n, expectedDelivery*100, margin, alpha*100, power*100)
}

func normalQuantile(p float64) float64 {
	return math.Sqrt2 * math.Erfinv(2*p-1)
}

func binomialUpperTail(n, k int, p float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n || p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	sum := 0.0
	for j := k; j <= n; j++ {
		sum += binomialPMF(n, j, p)
	}
	if sum > 1 {
		return 1
	}
	return sum
}

func binomialLowerTail(n, k int, p float64) float64 {
	if k >= n {
		return 1
	}
	if k < 0 || p >= 1 {
		return 0
	}
	if p <= 0 {
		return 1
	}
	sum := 0.0
	for j := 0; j <= k; j++ {
		sum += binomialPMF(n, j, p)
	}
	if sum > 1 {
		return 1
	}
	return sum
}

func binomialPMF(n, k int, p float64) float64 {
	lgN, _ := math.Lgamma(float64(n + 1))
	lgK, _ := math.Lgamma(float64(k + 1))
	lgNK, _ := math.Lgamma(float64(n - k + 1))
	logProb := lgN - lgK - lgNK + float64(k)*math.Log(p) + float64(n-k)*math.Log(1-p)
	return math.Exp(logProb)
}
