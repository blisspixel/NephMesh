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

// Package reconcile holds the device convergence state machine, kept separate
// from the controller-runtime wiring so it can be unit-tested against a fake
// device with no cluster and no hardware. It never blocks: each call does one
// bounded unit of work and reports how long to wait before the next call, so
// the controller worker is never parked waiting on a rebooting device.
package reconcile

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	meshv1alpha1 "github.com/blisspixel/nephmesh/api/mesh/v1alpha1"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/config"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/device"
)

// Timing for the non-blocking loop. Reconnect is paced (not tight) because the
// device API is single-client and dislikes rapid reconnection; the reboot wait
// approximates how long a config-triggered reboot takes; the drift check is a
// slow steady-state poll.
const (
	ReconnectBackoff   = 10 * time.Second
	RebootWait         = 25 * time.Second
	DriftCheckInterval = 5 * time.Minute
	// MaxApplyAttempts bounds the apply-and-reboot loop. If the device has not
	// converged after this many consecutive applies, the desired state is very
	// likely unreachable (for example a field whose value the device never
	// echoes back in its export), so the node is marked Degraded and left
	// alone rather than rebooting every RebootWait forever.
	MaxApplyAttempts = 5
)

// Outcome is the result of one convergence step: the condition state to record
// and how long to wait before the next step. It is deliberately plain data so
// the controller can translate it into metav1.Condition writes and a
// ctrl.Result without the state machine knowing about Kubernetes.
type Outcome struct {
	Reachable     bool
	ConfigInSync  bool
	RebootPending bool
	Ready         bool
	Degraded      bool
	Reason        string
	Requeue       time.Duration
	// ApplyAttempts is the running count of consecutive non-converging applies,
	// to be persisted in status and fed back on the next step.
	ApplyAttempts int32
	// Info is populated when the device was reachable this step.
	Info device.Info
	// LiveChannels is the device's channel set as observed in this step's export
	// (empty when the device was unreachable). It is surfaced so the controller,
	// which owns Secret resolution, can compare it against the declared channels
	// and report drift, without a second export. Channels are not part of the
	// converging config diff (they apply through a distinct path), so this is
	// observability, not a gate.
	LiveChannels []config.ChannelState
	// CurrentModemPreset is the modem preset the device reports in this step's
	// export (empty when unreachable or not preset-based). It is surfaced so the
	// controller can predict the airtime effect of a declared preset change
	// against the radio's own measured utilization.
	CurrentModemPreset string
	// Drift is the list of declared fields still not matching the device this
	// step (dotted config paths and channel[i].field entries), so the controller
	// can name what has not converged in a condition message and a log line rather
	// than reporting a bare "not in sync".
	Drift []string
	// MQTTPasswordRef is the opaque Secret metadata reference for the desired
	// MQTT password to persist as last-applied (empty when no password is
	// declared). The controller writes it to status so a Secret-only rotation
	// is visible next step without storing any secret-derived value.
	MQTTPasswordRef string
	// ChannelsUnobserved is true when the export
	// did not include a complete channel set. Converge does not
	// treat that as missing-channel drift, which would apply-and-reboot forever.
	ChannelsUnobserved bool
	// UnobservedAttempts tracks consecutive ChannelsUnobserved outcomes so
	// polling backs off toward DriftCheckInterval instead of hammering the
	// single-client device API every ReconnectBackoff.
	UnobservedAttempts int32
}

// State is the reconcile memory Converge needs from the previous step: whether a
// reboot was pending, how many consecutive applies have not yet converged,
// consecutive unobserved channel reads, and the last-applied MQTT password
// Secret reference (write-only on the device).
type State struct {
	RebootPending      bool
	ApplyAttempts      int32
	UnobservedAttempts int32
	MQTTPasswordRef    string
}

// NextState is the State to feed the next Converge call.
func (o Outcome) NextState() State {
	return State{
		RebootPending:      o.RebootPending,
		ApplyAttempts:      o.ApplyAttempts,
		UnobservedAttempts: o.UnobservedAttempts,
		MQTTPasswordRef:    o.MQTTPasswordRef,
	}
}

// UnobservedBackoff returns the requeue delay for consecutive
// ChannelsUnobserved outcomes: starts at ReconnectBackoff (10s), doubles on
// each consecutive attempt up to DriftCheckInterval (5m), and adds up to 10%
// jitter for attempt >= 2.
func UnobservedBackoff(attempt int32) time.Duration {
	if attempt <= 1 {
		return ReconnectBackoff
	}
	return unobservedBackoffWithJitter(attempt, rand.Float64())
}

// unobservedBackoffWithJitter computes deterministic backoff given a jitter
// sample in [0, 1) so tests can verify both the doubling curve and the cap.
func unobservedBackoffWithJitter(attempt int32, jitterSample float64) time.Duration {
	if attempt <= 1 {
		return ReconnectBackoff
	}
	delay := ReconnectBackoff
	for i := int32(1); i < attempt && delay < DriftCheckInterval; i++ {
		delay *= 2
		if delay > DriftCheckInterval {
			delay = DriftCheckInterval
		}
	}
	if jitterSample < 0 {
		jitterSample = 0
	}
	if jitterSample > 1 {
		jitterSample = 1
	}
	jitter := time.Duration(float64(delay) * 0.1 * jitterSample)
	return delay + jitter
}

// UnobservedAttemptsFromElapsed maps the elapsed time since a node entered
// ChannelsUnobserved to the corresponding consecutive attempt count so a
// stateless controller can back off using the condition's LastTransitionTime.
func UnobservedAttemptsFromElapsed(elapsed time.Duration) int32 {
	if elapsed < 0 {
		return 0
	}
	var attempts int32 = 1
	step := ReconnectBackoff
	spent := time.Duration(0)
	for attempts < 30 {
		spent += step
		if elapsed < spent {
			break
		}
		attempts++
		if step < DriftCheckInterval {
			step *= 2
			if step > DriftCheckInterval {
				step = DriftCheckInterval
			}
		}
	}
	return attempts
}

// DesiredChannels is what Converge needs to reconcile channels: the comparable
// state to detect drift (Compare) and the write payload to apply it (Write). The
// controller builds both together from the spec and the resolved Secrets, so
// Converge stays free of Kubernetes and Secret handling. An empty value means the
// node declares no channels, and channel reconciliation is a no-op.
type DesiredChannels struct {
	Compare []config.ChannelState
	Write   []device.ChannelWrite
}

// Converge performs one non-blocking step toward making the device match
// desired. The prior State carries the RebootPending condition (so a device
// unreachable right after an apply is reported as still rebooting, not as a
// fresh connection failure) and the apply-attempt count (so the reboot loop is
// bounded). It returns an error only for genuinely unexpected failures (which
// the controller should retry with backoff); an unreachable device is a normal
// requeue, not an error.
func Converge(ctx context.Context, dev device.Client, desired map[string]any, chans DesiredChannels, desiredPasswordRef string, prior State) (Outcome, error) {
	live, err := dev.ExportConfig(ctx)
	if errors.Is(err, device.ErrUnsupported) {
		return Outcome{
			Reachable:       false,
			Reason:          meshv1alpha1.ReasonUnsupportedTransport,
			Requeue:         DriftCheckInterval,
			ApplyAttempts:   prior.ApplyAttempts,
			MQTTPasswordRef: prior.MQTTPasswordRef,
		}, nil
	}
	if isTransientDeviceDrop(err) {
		reason := meshv1alpha1.ReasonConnectFailed
		if prior.RebootPending {
			reason = meshv1alpha1.ReasonConfigApplied
		}
		return unreachableOutcome(prior, reason), nil
	}
	if err != nil {
		return Outcome{ApplyAttempts: prior.ApplyAttempts, MQTTPasswordRef: prior.MQTTPasswordRef}, err
	}

	// Read telemetry once, up front. It carries the node id for status and the
	// radio's measured channel utilization, which the airtime prediction needs
	// even when the config is drifted (a pending preset change is exactly when the
	// prediction matters). If the single-client device dropped between the export
	// and this call (it is mid-reboot), treat the step as unreachable rather than
	// reporting a converged, Ready state with no identity.
	// Prefer the local node's identity and airtime telemetry from the export
	// itself: the exporter reads them from the library's own local-node view,
	// which is reliable on a multi-node mesh, unlike scanning --info for the first
	// "!id" and the first metric (which may belong to a neighbor). Fall back to
	// --info only when the export did not carry them (the CLI --export-config path
	// with no exporter configured).
	info := infoFromExport(live)
	if info.NodeID == "" {
		var infoErr error
		info, infoErr = dev.Info(ctx)
		if isTransientDeviceDrop(infoErr) {
			reason := meshv1alpha1.ReasonConnectFailed
			if prior.RebootPending {
				reason = meshv1alpha1.ReasonConfigApplied
			}
			return unreachableOutcome(prior, reason), nil
		}
		if infoErr != nil {
			// An unexpected --info failure (not a mid-reboot drop): surface it for
			// a rate-limited retry rather than proceeding with empty identity and
			// possibly reporting a converged, Ready state built on nothing.
			return Outcome{ApplyAttempts: prior.ApplyAttempts, MQTTPasswordRef: prior.MQTTPasswordRef}, infoErr
		}
	}
	liveChannels := config.LiveChannels(live)
	currentPreset := liveModemPreset(live)
	scalarDrift := config.Drift(config.ForComparison(desired), live)
	// A Secret-only MQTT password rotation is invisible in the live export
	// (write-only). Compare the desired Secret metadata ref to the last-applied ref.
	writeOnlyDrift := desiredPasswordRef != "" && desiredPasswordRef != prior.MQTTPasswordRef
	if writeOnlyDrift {
		scalarDrift = append(scalarDrift, "module_config.mqtt.password")
	}
	channelsUnknown := liveChannels == nil
	var channelDrift []string
	if !channelsUnknown {
		channelDrift = config.ChannelDrift(chans.Compare, liveChannels)
	}
	scalarConverged := len(scalarDrift) == 0
	undeclared := config.UndeclaredSecondaryChannels(chans.Compare, liveChannels)
	channelsConverged := !channelsUnknown && len(channelDrift) == 0 && len(undeclared) == 0
	allDrift := append(append(scalarDrift, channelDrift...), undeclared...)

	if scalarConverged && channelsConverged {
		if info.NodeID == "" {
			// Config is converged but neither the export nor the --info fallback
			// carried a node id (parseInfo never errors, so an empty read reaches
			// here). Do not report a Ready state on no identity, and do not let the
			// controller blank a previously-good status node id: requeue for a fresh
			// read as if mid-reboot. This only guards the Ready path; the apply and
			// reboot flow below runs regardless of identity.
			reason := meshv1alpha1.ReasonConnectFailed
			if prior.RebootPending {
				reason = meshv1alpha1.ReasonConfigApplied
			}
			return unreachableOutcome(prior, reason), nil
		}
		return Outcome{
			Reachable: true, ConfigInSync: true, Ready: true,
			Reason: meshv1alpha1.ReasonInSync, Info: info, Requeue: DriftCheckInterval,
			ApplyAttempts:      0, // converged: reset the counter
			LiveChannels:       liveChannels,
			CurrentModemPreset: currentPreset,
			MQTTPasswordRef:    desiredPasswordRef,
		}, nil
	}

	// The export had no complete channel set: do not apply
	// channels (that would reboot-loop against stock --export-config) and do
	// not report Ready. Handle this before the apply bound: unobserved is not
	// an apply, so a leftover attempt count must not hide it as Degraded.
	if channelsUnknown && scalarConverged {
		nextUnobserved := prior.UnobservedAttempts + 1
		return Outcome{
			Reachable: true, ConfigInSync: true, Ready: false,
			Reason:             meshv1alpha1.ReasonChannelsUnobserved,
			Requeue:            UnobservedBackoff(nextUnobserved),
			ApplyAttempts:      prior.ApplyAttempts,
			UnobservedAttempts: nextUnobserved,
			Info:               info,
			LiveChannels:       liveChannels,
			CurrentModemPreset: currentPreset,
			MQTTPasswordRef:    prior.MQTTPasswordRef,
			ChannelsUnobserved: true,
		}, nil
	}

	// Undeclared active slots are report-only. Applying the declared slots
	// would leave the extra slot active and repeatedly reboot the device.
	if scalarConverged && len(channelDrift) == 0 && len(undeclared) > 0 {
		return Outcome{
			Reachable: true, Reason: meshv1alpha1.ReasonUndeclaredChannels,
			Requeue: DriftCheckInterval, Info: info, LiveChannels: liveChannels,
			CurrentModemPreset: currentPreset, Drift: allDrift, MQTTPasswordRef: desiredPasswordRef,
		}, nil
	}

	// Drift remains (scalar config, channels, or both). If we have already applied
	// MaxApplyAttempts times without converging, stop: the desired state is very
	// likely something the device will not echo back, so rebooting again would
	// loop forever. Surface it.
	if prior.ApplyAttempts >= MaxApplyAttempts {
		return Outcome{
			Reachable: true, ConfigInSync: scalarConverged && channelsConverged, Degraded: true,
			Reason: meshv1alpha1.ReasonApplyFailed, ApplyAttempts: prior.ApplyAttempts,
			Requeue:            DriftCheckInterval,
			Info:               info,
			LiveChannels:       liveChannels,
			CurrentModemPreset: currentPreset,
			Drift:              allDrift,
			MQTTPasswordRef:    prior.MQTTPasswordRef,
			ChannelsUnobserved: channelsUnknown,
		}, nil
	}

	// Apply the surface that drifted. Scalar config (including a write-only
	// password rotation) goes first: it carries the module config whose reboot
	// also settles the device, and only when the scalar config already matches
	// do we apply channels (their own distinct, key-bearing path). Either apply
	// reboots the device.
	var applyErr error
	if !scalarConverged {
		applyErr = dev.Apply(ctx, desired)
	} else {
		applyErr = dev.ApplyChannels(ctx, chans.Write)
	}
	if applyErr != nil {
		if isTransientDeviceDrop(applyErr) {
			// The session dropped. The write may or may not have landed (export
			// succeeded, then Apply never connected). Count the attempt so a
			// never-echoed field is still bounded, but do not advance the
			// write-only password ref: committing it here would report Ready
			// with the broker password never on the radio.
			return Outcome{
				Reachable: false, RebootPending: true,
				ApplyAttempts:   prior.ApplyAttempts + 1,
				Reason:          meshv1alpha1.ReasonConfigApplied,
				Requeue:         RebootWait,
				MQTTPasswordRef: prior.MQTTPasswordRef,
			}, nil
		}
		return Outcome{ApplyAttempts: prior.ApplyAttempts, MQTTPasswordRef: prior.MQTTPasswordRef}, applyErr
	}
	// The MQTT module thread starts only at boot, and a channel write reboots the
	// device on its own, so reboot explicitly to make activation deterministic.
	// The device may already be rebooting from the apply (unreachable, or any
	// other reboot error after a successful write). Record reboot-pending so
	// the attempt count is persisted; the controller used to discard Outcome
	// on a reboot error and the apply bound never advanced.
	_ = dev.Reboot(ctx)

	appliedRef := prior.MQTTPasswordRef
	if !scalarConverged {
		appliedRef = desiredPasswordRef
	}
	return Outcome{
		Reachable: true, ConfigInSync: false, RebootPending: true,
		Reason: meshv1alpha1.ReasonConfigApplied, Requeue: RebootWait,
		ApplyAttempts:      prior.ApplyAttempts + 1,
		Info:               info,
		LiveChannels:       liveChannels,
		CurrentModemPreset: currentPreset,
		Drift:              allDrift,
		MQTTPasswordRef:    appliedRef,
		ChannelsUnobserved: channelsUnknown,
	}, nil
}

// infoFromExport reads the local node id and airtime telemetry the exporter
// emits, so the reliable local-node values are used without a separate --info
// call. NodeID is empty when the export did not carry it (the CLI export path).
func infoFromExport(live map[string]any) device.Info {
	var info device.Info
	if id, ok := live["nodeId"].(string); ok {
		info.NodeID = id
	}
	if dm, ok := live["deviceMetrics"].(map[string]any); ok {
		info.AirUtilTx = floatFromAny(dm["airUtilTx"])
		info.ChannelUtilization = floatFromAny(dm["channelUtilization"])
	}
	return info
}

func floatFromAny(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case float32:
		f := float64(n)
		return &f
	case int:
		f := float64(n)
		return &f
	case int64:
		f := float64(n)
		return &f
	default:
		return nil
	}
}

// isTransientDeviceDrop reports a dropped session that should requeue, not a
// hard failure. DeadlineExceeded is included because a hung CLI killed by the
// client timeout is the same reboot window as ErrUnreachable; Canceled is not
// (shutdown must surface).
func isTransientDeviceDrop(err error) bool {
	return errors.Is(err, device.ErrUnreachable) || errors.Is(err, context.DeadlineExceeded)
}

// unreachableOutcome is a device that did not answer this step. A node that
// already hit the apply bound stays Degraded rather than flickering recovered
// while it is offline.
func unreachableOutcome(prior State, reason string) Outcome {
	return Outcome{
		Reachable:       false,
		RebootPending:   prior.RebootPending,
		ApplyAttempts:   prior.ApplyAttempts,
		Degraded:        prior.ApplyAttempts >= MaxApplyAttempts,
		Reason:          reason,
		Requeue:         ReconnectBackoff,
		MQTTPasswordRef: prior.MQTTPasswordRef,
	}
}

// liveModemPreset reads the modem preset from a device export, or "" when absent.
func liveModemPreset(live map[string]any) string {
	cfg, ok := live["config"].(map[string]any)
	if !ok {
		return ""
	}
	lora, ok := cfg["lora"].(map[string]any)
	if !ok {
		return ""
	}
	preset, _ := lora["modemPreset"].(string)
	return preset
}
