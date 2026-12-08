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

// Package intent lowers an outcome-level CommunicationIntent into the concrete
// MeshtasticNode specs that satisfy it. This is the compiler at the heart of the
// intent layer (ADR 0001): MeshtasticNode is the compiled output of a higher-level
// intent, not the source of truth. The compiler is pure and report-only, it
// renders and reports feasibility, it never creates a resource or writes to a
// device. Actuation is a later, deliberately gated step (ADR 0002).
package intent

import (
	"fmt"
	"math"

	intentv1alpha1 "github.com/blisspixel/nephmesh/api/intent/v1alpha1"
	meshv1alpha1 "github.com/blisspixel/nephmesh/api/mesh/v1alpha1"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/airtime"
)

// Result is the report-only output of compiling a CommunicationIntent: whether it
// can be rendered, the reason and message, the preset selected from the approved
// set, and the proposed MeshtasticNode specs. It actuates nothing.
type Result struct {
	Feasible       bool
	Reason         string
	Message        string
	SelectedPreset string
	Proposed       []intentv1alpha1.ProposedNode

	// Airtime is the fleet-wide airtime estimate, populated only when the intent
	// declares expectedTraffic. It is separate from Feasible: renderability and
	// fitting the airtime commons are distinct questions.
	Airtime AirtimeResult
}

// AirtimeResult is the fleet airtime verdict. Evaluated is false when the intent
// declares no expectedTraffic. When evaluated, PredictedUtilizationPercent is a
// conservative floor at the declared rate if all nodes share one channel
// (rebroadcast ignored), so WithinBudget=false holds under those assumptions
// and WithinBudget=true is advisory.
type AirtimeResult struct {
	Evaluated                   bool
	WithinBudget                bool
	PredictedUtilizationPercent int
	Reason                      string
	Message                     string
}

// Compile lowers a CommunicationIntent to proposed MeshtasticNode specs, or
// reports why it cannot. It is pure and side-effect-free. Following the doctrine's
// lexicographic order, it first rejects an intent that cannot be satisfied: a
// field the CRD would refuse, a region or role no Meshtastic device accepts, no
// target nodes, no approved preset, or an approved set with no preset the airtime
// model recognizes. It then renders. The selected preset is the first approved one
// that is a known Meshtastic modem preset, so the strategic layer owns the
// approved SET and the compiler owns the selection. Infeasibility is a reported
// verdict, not an error. The first violation is the reason.
func Compile(spec intentv1alpha1.CommunicationIntentSpec) Result {
	if reason, message := validate(spec); reason != "" {
		return Result{Reason: reason, Message: message}
	}

	// Select the first approved preset the airtime model recognizes, so a typo'd
	// or unknown preset is caught here instead of failing to converge on a device.
	selected := ""
	for _, p := range spec.ApprovedModemPresets {
		if _, ok := airtime.PresetTimeOnAir(p, 1); ok {
			selected = p
			break
		}
	}
	if selected == "" {
		return Result{
			Reason:  intentv1alpha1.ReasonUnknownPreset,
			Message: fmt.Sprintf("none of the approved presets %v is a known Meshtastic modem preset", spec.ApprovedModemPresets),
		}
	}

	proposed := make([]intentv1alpha1.ProposedNode, 0, len(spec.Nodes))
	for _, n := range spec.Nodes {
		proposed = append(proposed, intentv1alpha1.ProposedNode{
			Name: n.Name,
			Spec: meshv1alpha1.MeshtasticNodeSpec{
				Region:         spec.Region,
				ModemPreset:    selected,
				Role:           spec.Role,
				Channels:       spec.Channels,
				Connection:     n.Connection,
				Owner:          n.Owner,
				DeletionPolicy: meshv1alpha1.DeletionPolicyRetain,
			},
		})
	}
	return Result{
		Feasible:       true,
		Reason:         intentv1alpha1.ReasonRenderable,
		SelectedPreset: selected,
		Message:        fmt.Sprintf("renders %d node(s) at preset %s in region %s", len(proposed), selected, spec.Region),
		Proposed:       proposed,
		Airtime:        evaluateAirtime(spec, selected, len(proposed)),
	}
}

// evaluateAirtime estimates whether the rendered fleet fits the channel's airtime
// budget. It runs only when the intent declares expectedTraffic; otherwise it
// reports NotEvaluated rather than guessing at the offered load. The estimate is
// the conservative floor from the airtime model at the declared rate if all
// nodes share one channel (rebroadcast ignored), so a within-budget verdict is
// advisory and the device's measured airtime stays the ground truth.
func evaluateAirtime(spec intentv1alpha1.CommunicationIntentSpec, preset string, nodeCount int) AirtimeResult {
	if spec.ExpectedTraffic == nil {
		return AirtimeResult{
			Reason:  intentv1alpha1.ReasonAirtimeNotEvaluated,
			Message: "no expectedTraffic declared; fleet airtime not evaluated",
		}
	}
	perMin := spec.ExpectedTraffic.MessagesPerMinutePerNode
	perHour := spec.ExpectedTraffic.MessagesPerHourPerNode
	// validate already rejects missing, conflicting, or non-positive rates. Keep
	// the guard so a missed check cannot fall through to a reassuring "0%".
	if (perMin <= 0 && perHour <= 0) || (perMin > 0 && perHour > 0) {
		return AirtimeResult{
			Reason:  intentv1alpha1.ReasonAirtimeNotEvaluated,
			Message: "expectedTraffic must declare exactly one positive rate (messagesPerMinutePerNode or messagesPerHourPerNode); fleet airtime not evaluated",
		}
	}

	payload := spec.ExpectedTraffic.PayloadBytes
	if payload <= 0 {
		payload = airtime.RepresentativeFramePayloadBytes
	}
	var percent float64
	var ok bool
	if perHour > 0 {
		percent, ok = airtime.FleetChannelUtilizationPercentPerHour(preset, nodeCount, perHour, payload)
	} else {
		percent, ok = airtime.FleetChannelUtilizationPercent(preset, nodeCount, perMin, payload)
	}
	if !ok {
		// The preset was already validated as known above, so this is unreachable
		// in practice; report it rather than claim a spurious verdict.
		return AirtimeResult{
			Reason:  intentv1alpha1.ReasonAirtimeNotEvaluated,
			Message: "fleet airtime could not be estimated for the selected preset",
		}
	}

	rounded := int(math.Round(percent))
	within := airtime.WithinChannelBudget(percent)
	res := AirtimeResult{
		Evaluated:                   true,
		WithinBudget:                within,
		PredictedUtilizationPercent: rounded,
	}
	if within {
		res.Reason = intentv1alpha1.ReasonWithinBudget
		res.Message = fmt.Sprintf(
			"estimated channel utilization floor is %.1f%% (ceiling %.0f%%); this ignores mesh rebroadcast, so actual utilization is higher and the device's measured airtime remains the ground truth",
			percent, airtime.RecommendedChannelUtilizationPercent)
	} else {
		res.Reason = intentv1alpha1.ReasonOverBudget
		res.Message = fmt.Sprintf(
			"estimated channel utilization floor is %.1f%%, exceeding the %.0f%% ceiling at the declared rate if all nodes share one channel (rebroadcast ignored); reduce nodes or message rate, or choose a faster preset",
			percent, airtime.RecommendedChannelUtilizationPercent)
	}
	return res
}
