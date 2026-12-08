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

// Package plan is the agent-facing core: it parses a CommunicationIntent and
// runs the report-only compiler, producing a stable, machine-readable verdict.
// It is the single shared implementation behind both the nephmeshctl CLI and the
// nephmesh-mcp MCP server, so an agent (Claude Code, Codex, a local LLM) gets the
// same answer whichever surface it calls, and that answer is exactly what the
// operator's controller would compute. It needs no cluster and no hardware: the
// compiler is pure, so this is a true offline dry-run.
package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	yamlv3 "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"

	intentv1alpha1 "github.com/blisspixel/nephmesh/api/intent/v1alpha1"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/airtime"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/intent"
)

// Output is the stable JSON contract an agent consumes. It is a dedicated type,
// not the internal compiler Result, so the wire shape is decoupled from the
// implementation and can be documented and versioned on its own terms.
type Output struct {
	// Feasible reports whether the intent can be compiled into node specs.
	Feasible bool `json:"feasible"`
	// Reason is a stable machine token for the feasibility verdict.
	Reason string `json:"reason"`
	// Message is a human-readable explanation of the verdict.
	Message string `json:"message"`
	// SelectedPreset is the modem preset chosen from the approved set, when feasible.
	SelectedPreset string `json:"selectedPreset,omitempty"`
	// NodeCount is how many nodes the intent renders to.
	NodeCount int `json:"nodeCount"`
	// Airtime is the fleet-wide airtime verdict (evaluated only when the intent
	// declares expectedTraffic).
	Airtime AirtimeOutput `json:"airtime"`
	// ProposedNodes is the rendered MeshtasticNode specs. Report-only: these are
	// what the operator would create, not created.
	ProposedNodes []intentv1alpha1.ProposedNode `json:"proposedNodes,omitempty"`
	// Warnings names fields the CRD schema does not define. The apiserver prunes
	// them; they do not by themselves make the plan infeasible.
	Warnings []string `json:"warnings,omitempty"`
}

// AirtimeOutput is the fleet airtime verdict. When Evaluated is false the intent
// declared no expectedTraffic (or the estimate could not be made) and
// WithinBudget is nil, which JSON encodes as null. When Evaluated is true,
// PredictedUtilizationPercent is a conservative floor at the declared rate if
// all nodes share one channel (mesh rebroadcast ignored), so WithinBudget false
// holds under those assumptions and true is advisory. A client must read
// Evaluated first: null is not an over-budget verdict.
type AirtimeOutput struct {
	Evaluated bool `json:"evaluated"`
	// WithinBudget is nil when airtime was not evaluated. The field is always
	// present in JSON so a client cannot mistake an absent bool for false.
	WithinBudget                *bool  `json:"withinBudget"`
	PredictedUtilizationPercent int    `json:"predictedUtilizationPercent"`
	Reason                      string `json:"reason,omitempty"`
	Message                     string `json:"message,omitempty"`
}

// ErrEmptyInput is returned when there is nothing to parse.
var ErrEmptyInput = errors.New("no intent provided")

// ParseSpec reads a CommunicationIntent from YAML or JSON bytes and returns its
// spec plus unknown-field warnings. It accepts either a full CommunicationIntent
// object (the same document an operator would apply, with a spec field) or a bare
// spec, so an agent can pass whichever it has. Unknown fields are warnings: a
// structural schema prunes them at admission rather than rejecting the object.
// Bounds, patterns, and the known Meshtastic region and role sets are enforced
// by intent.Compile, which is what makes an intent infeasible.
func ParseSpec(data []byte) (intentv1alpha1.CommunicationIntentSpec, []string, error) {
	var spec intentv1alpha1.CommunicationIntentSpec
	if len(trimSpace(data)) == 0 {
		return spec, nil, ErrEmptyInput
	}
	// sigs.k8s.io/yaml decodes only the first document and silently drops the rest,
	// so a file with several intents would get a partial verdict with no warning.
	// Count documents with a real YAML parser: a "---" inside a block or quoted
	// scalar is content, not a boundary. Plan evaluates one intent at a time.
	n, err := yamlDocumentCount(data)
	if err != nil {
		return spec, nil, fmt.Errorf("parse intent: %w", err)
	}
	if n > 1 {
		return spec, nil, errors.New("multiple YAML documents provided; plan evaluates one CommunicationIntent at a time")
	}

	// Detect a full object (has a top-level spec) versus a bare spec by probing
	// for the spec key. sigs.k8s.io/yaml converts YAML to JSON, so a JSON input
	// works through the same path.
	var probe map[string]any
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return spec, nil, fmt.Errorf("parse intent: %w", err)
	}
	if kind, _ := probe["kind"].(string); kind != "" && kind != "CommunicationIntent" {
		return spec, nil, fmt.Errorf("expected kind CommunicationIntent, got %s", kind)
	}
	if _, hasSpec := probe["spec"]; hasSpec {
		var obj intentv1alpha1.CommunicationIntent
		if err := yaml.Unmarshal(data, &obj); err != nil {
			return spec, nil, fmt.Errorf("parse CommunicationIntent: %w", err)
		}
		return obj.Spec, unknownFields(probe), nil
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return spec, nil, fmt.Errorf("parse CommunicationIntent spec: %w", err)
	}
	return spec, unknownFields(probe), nil
}

// Run parses an intent and compiles it into the stable Output. It is the whole
// offline dry-run: parse, then the pure report-only compiler.
func Run(data []byte) (Output, error) {
	spec, warnings, err := ParseSpec(data)
	if err != nil {
		return Output{}, err
	}
	out := FromResult(intent.Compile(spec))
	out.Warnings = warnings
	return out, nil
}

// FromResult projects the internal compiler Result onto the stable wire Output.
func FromResult(r intent.Result) Output {
	return Output{
		Feasible:       r.Feasible,
		Reason:         r.Reason,
		Message:        r.Message,
		SelectedPreset: r.SelectedPreset,
		NodeCount:      len(r.Proposed),
		Airtime: AirtimeOutput{
			Evaluated:                   r.Airtime.Evaluated,
			WithinBudget:                withinBudgetPointer(r.Airtime.Evaluated, r.Airtime.WithinBudget),
			PredictedUtilizationPercent: r.Airtime.PredictedUtilizationPercent,
			Reason:                      r.Airtime.Reason,
			Message:                     r.Airtime.Message,
		},
		ProposedNodes: r.Proposed,
	}
}

// Text renders the verdict in plain words for a person. Reason codes stay on the
// JSON Output; this view does not print them. Colour, if any, is applied by the
// CLI to the verdict word only.
func (o Output) Text() string {
	var b strings.Builder
	ceiling := int(airtime.RecommendedChannelUtilizationPercent)
	if o.Feasible {
		region := ""
		if len(o.ProposedNodes) > 0 {
			region = o.ProposedNodes[0].Spec.Region
		}
		fmt.Fprintf(&b, "feasible: %s at %s in %s\n", countNoun(o.NodeCount, "node"), o.SelectedPreset, region)
	} else {
		fmt.Fprintf(&b, "infeasible: %s\n", o.Message)
	}
	switch {
	case !o.Airtime.Evaluated:
		fmt.Fprintf(&b, "airtime: not evaluated\n")
	case o.Airtime.withinBudget():
		fmt.Fprintf(&b, "airtime: within budget, about %d%% of the %d%% budget\n", o.Airtime.PredictedUtilizationPercent, ceiling)
	default:
		fmt.Fprintf(&b, "airtime: over budget, about %d%% of the %d%% budget\n", o.Airtime.PredictedUtilizationPercent, ceiling)
	}
	for _, n := range o.ProposedNodes {
		role := n.Spec.Role
		if role == "" {
			role = "-"
		}
		fmt.Fprintf(&b, "  %s  %s  %s  %s\n", n.Name, n.Spec.Region, n.Spec.ModemPreset, role)
	}
	for _, w := range o.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	return b.String()
}

// withinBudgetPointer is nil when airtime was not evaluated, so JSON emits
// null instead of a false over-budget verdict.
func withinBudgetPointer(evaluated, within bool) *bool {
	if !evaluated {
		return nil
	}
	v := within
	return &v
}

func (a AirtimeOutput) withinBudget() bool {
	return a.WithinBudget != nil && *a.WithinBudget
}

func countNoun(n int, singular string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %ss", n, singular)
}

// yamlDocumentCount reports how many YAML documents the input contains.
// Decoding (rather than scanning for a "---" line) keeps a separator inside a
// block, folded, or quoted scalar from looking like a second document. A
// leading "---" is the ordinary start of one document. A separator with a
// trailing comment is a real boundary.
func yamlDocumentCount(data []byte) (int, error) {
	dec := yamlv3.NewDecoder(bytes.NewReader(data))
	n := 0
	for {
		var node yamlv3.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return 0, err
		}
		n++
	}
}

// trimSpace reports the input with leading and trailing ASCII whitespace removed,
// without importing strings for one call in a hot-path-free helper.
func trimSpace(b []byte) []byte {
	start := 0
	for start < len(b) && isSpace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isSpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
