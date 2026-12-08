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

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	meshv1alpha1 "github.com/blisspixel/nephmesh/api/mesh/v1alpha1"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/config"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/device"
	"github.com/blisspixel/nephmesh/operators/meshtastic-operator/internal/reconcile"
)

func testScheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	require.NoError(t, meshv1alpha1.AddToScheme(s))
	require.NoError(t, corev1.AddToScheme(s)) // Secrets, for the credential path
	return s
}

func newNode() *meshv1alpha1.MeshtasticNode {
	return &meshv1alpha1.MeshtasticNode{
		ObjectMeta: metav1.ObjectMeta{Name: "node1", Namespace: "default"},
		Spec: meshv1alpha1.MeshtasticNodeSpec{
			Connection: meshv1alpha1.ConnectionSpec{TCP: &meshv1alpha1.TCPConnection{Host: "h"}},
			Region:     "US",
		},
	}
}

func desiredUS() map[string]any {
	return map[string]any{"config": map[string]any{"lora": map[string]any{"region": "US"}}}
}

func reconcilerFor(t *testing.T, node *meshv1alpha1.MeshtasticNode, factory DeviceFactory) (*MeshtasticNodeReconciler, client.Client) {
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	return &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: factory}, c
}

func request() ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: "node1", Namespace: "default"}}
}

func TestIgnoreStatusOnlyPredicate(t *testing.T) {
	p := ignoreStatusOnly()
	old := newNode()
	old.Generation = 1
	old.Finalizers = []string{meshv1alpha1.Finalizer}

	statusOnly := old.DeepCopy()
	statusOnly.Status.NodeID = "!abcd1234"
	assert.False(t, p.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: statusOnly}),
		"a status-only write must not re-enqueue (that is the LastHeard hot loop)")

	specChange := old.DeepCopy()
	specChange.Generation = 2
	assert.True(t, p.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: specChange}))

	fin := old.DeepCopy()
	fin.Finalizers = nil
	assert.True(t, p.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: fin}),
		"finalizer removal must still reconcile")

	now := metav1.Now()
	del := old.DeepCopy()
	del.DeletionTimestamp = &now
	assert.True(t, p.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: del}),
		"deletion must still reconcile")
}

func TestApplyOutcomeThrottlesLastHeard(t *testing.T) {
	node := newNode()
	recent := metav1.NewTime(time.Now().Add(-time.Second))
	node.Status.LastHeard = &recent
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: "!x"}})
	assert.True(t, node.Status.LastHeard.Equal(&recent),
		"a LastHeard written a second ago must not be rewritten")

	stale := metav1.NewTime(time.Now().Add(-time.Minute))
	node.Status.LastHeard = &stale
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: "!x"}})
	assert.True(t, node.Status.LastHeard.After(stale.Time),
		"a LastHeard older than lastHeardMinInterval is refreshed")
}

func TestReconcileAddsFinalizerFirst(t *testing.T) {
	node := newNode()
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	})
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.Contains(t, got.Finalizers, meshv1alpha1.Finalizer,
		"the first pass adds the finalizer; the Update re-triggers reconcile via the watch")
}

func TestSpecChangeRetriesAfterDegraded(t *testing.T) {
	// A Degraded node whose spec then changes must be tried again, not left
	// stuck because ApplyAttempts is still at the bound.
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Generation = 2
	node.Status.ObservedGeneration = 1
	node.Status.ApplyAttempts = reconcile.MaxApplyAttempts
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(map[string]any{}, 0), nil // drifted from US
	})
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionRebootPending),
		"a spec change after Degraded must apply again")
	assert.Equal(t, int32(1), got.Status.ApplyAttempts)
	assert.False(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionDegraded))
}

func TestSecretChangeRetriesAfterDegraded(t *testing.T) {
	// A Degraded node whose MQTT Secret then changes must be tried again.
	// Secret data is not part of metadata.generation.
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Generation = 1
	node.Status.ObservedGeneration = 1
	node.Status.ApplyAttempts = reconcile.MaxApplyAttempts
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: true, Address: "10.0.0.5",
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "broker"}, Key: "password",
		},
	}
	node.Status.LastBoundSecretsRef = config.BoundSecretsRef(config.SecretBinding{
		Namespace: "default", Name: "broker", Key: "password", UID: "uid-1", ResourceVersion: "1",
	}, nil)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "broker", Namespace: "default", UID: "uid-1", ResourceVersion: "2"},
		Data:       map[string][]byte{"password": []byte("new-secret")},
	}
	live := desiredUS()
	live["module_config"] = map[string]any{"mqtt": map[string]any{
		"enabled": true, "address": "10.0.0.5",
		"json_enabled": false, "encryption_enabled": false, "tls_enabled": false,
	}}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(live, 0), nil
	}}
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionRebootPending),
		"a Secret-only change after Degraded must apply again")
	assert.Equal(t, int32(1), got.Status.ApplyAttempts)
	assert.False(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionDegraded))
}

func TestApplyOutcomeDoesNotBlankNodeID(t *testing.T) {
	node := newNode()
	node.Status.NodeID = "!abcd1234"
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: ""}})
	assert.Equal(t, "!abcd1234", node.Status.NodeID, "an empty identity read must not wipe a previously good node id")
}

func TestReconcileConvergedSetsReady(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil // already matches desired
	})
	res, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, reconcile.DriftCheckInterval, res.RequeueAfter)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionReady))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionConfigInSync))
	assert.Equal(t, "!6e000001", got.Status.NodeID)
}

func TestReconcileDriftedSetsRebootPending(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(map[string]any{}, 2), nil // empty: drifted from US
	})
	res, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, reconcile.RebootWait, res.RequeueAfter)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionRebootPending))
	assert.False(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionReady))
}

func TestReconcileDeletionRemovesFinalizer(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	})
	// Deleting an object with a finalizer sets DeletionTimestamp rather than
	// removing it, so the next reconcile must clear the finalizer.
	require.NoError(t, c.Delete(context.Background(), node))
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)

	var got meshv1alpha1.MeshtasticNode
	err = c.Get(context.Background(), request().NamespacedName, &got)
	assert.True(t, err != nil, "with its finalizer removed, the object is gone")
}

func TestAirtimeHealthyConditionFromTelemetry(t *testing.T) {
	ch, tx := 12.0, 3.0
	node := newNode()
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: "!x", ChannelUtilization: &ch, AirUtilTx: &tx}})
	c := meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionTrue, c.Status)
	assert.Contains(t, c.Message, "channelUtilization 12.0%")

	// Over the channel-utilization ceiling: unhealthy, surfaced not swallowed.
	high := 40.0
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{ChannelUtilization: &high}})
	c = meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionFalse, c.Status)

	// No telemetry reported: no condition set (the metric is best-effort).
	fresh := newNode()
	applyOutcome(fresh, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: "!y"}})
	assert.Nil(t, meta.FindStatusCondition(fresh.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy))
}

func TestLastDeclarationRemovedWithActiveSecondary(t *testing.T) {
	node := &meshv1alpha1.MeshtasticNode{}
	applyChannelsInSync(node, nil, []config.ChannelState{{Index: 2, Name: "fixture", PSKHash: "private-fixture"}}, 3)
	cond := meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionChannelsInSync)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Contains(t, cond.Message, "channel[2].undeclared")
	assert.NotContains(t, cond.Message, "fixture")
	assert.EqualValues(t, 3, cond.ObservedGeneration)
}

func TestChannelsInSyncCondition(t *testing.T) {
	node := newNode()
	desired := []config.ChannelState{{Index: 0, Name: "ops", PSKHash: "h1"}}

	// Device matches the declared channel: in sync.
	applyChannelsInSync(node, desired, []config.ChannelState{{Index: 0, Name: "ops", PSKHash: "h1"}}, 1)
	c := meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionChannelsInSync)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionTrue, c.Status)

	// Device key differs: drift surfaced with the field path, not the key.
	applyChannelsInSync(node, desired, []config.ChannelState{{Index: 0, Name: "ops", PSKHash: "other"}}, 1)
	c = meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionChannelsInSync)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionFalse, c.Status)
	assert.Contains(t, c.Message, "channel[0].psk")
	assert.NotContains(t, c.Message, "h1", "the message reports the field, never the key material")

	// No declared channels: no condition, channel management stays invisible.
	fresh := newNode()
	applyChannelsInSync(fresh, nil, nil, 1)
	assert.Nil(t, meta.FindStatusCondition(fresh.Status.Conditions, meshv1alpha1.ConditionChannelsInSync))

	// Removing channels from a node that had the condition clears it, rather than
	// leaving a stale drift report.
	applyChannelsInSync(node, nil, nil, 1)
	assert.Nil(t, meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionChannelsInSync),
		"un-declaring channels drops the condition")
}

func TestReconcileResolvesChannelPSKAndReportsInSync(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.Channels = []meshv1alpha1.ChannelSpec{{
		Index: 0, Name: "ops",
		PSKSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "ch0"}, Key: "psk",
		},
	}}
	psk := []byte{0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f, 0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ch0", Namespace: "default"},
		Data:       map[string][]byte{"psk": psk},
	}
	// The device exports channel 0 with the matching name and key hash, so the
	// resolved-from-Secret desired channel is in sync.
	live := desiredUS()
	live["channels"] = []any{map[string]any{
		"index": 0, "name": "ops", "pskHash": config.PSKHash(psk),
	}}

	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(live, 0), nil
	}}

	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	cond := meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionChannelsInSync)
	require.NotNil(t, cond, "a node declaring a channel gets the ChannelsInSync condition")
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
}

func TestSecretFailureClearsStaleDeviceConditions(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: true,
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "gone"}, Key: "password",
		},
	}
	// Pretend the last reconcile left a healthy device view.
	ch, tx := 5.0, 1.0
	applyOutcome(node, reconcile.Outcome{
		Reachable: true, ConfigInSync: true, Ready: true,
		Info: device.Info{NodeID: "!x", ChannelUtilization: &ch, AirUtilTx: &tx},
	})
	applyChannelsInSync(node, []config.ChannelState{{Index: 0, Name: "ops", PSKHash: "h"}}, []config.ChannelState{{Index: 0, Name: "ops", PSKHash: "h"}}, 1)

	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	})
	_, err := r.Reconcile(context.Background(), request())
	require.Error(t, err)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	ready := meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, meshv1alpha1.ReasonSecretMissing, ready.Reason)
	assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReachable),
		"stale Reachable must not survive a secret-resolution failure")
	assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionConfigInSync))
	assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionChannelsInSync))
	assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy))
}

func TestUnreachableClearsAirtimeHealthy(t *testing.T) {
	node := newNode()
	ch := 12.0
	applyOutcome(node, reconcile.Outcome{Reachable: true, Info: device.Info{NodeID: "!x", ChannelUtilization: &ch}})
	require.NotNil(t, meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy))

	applyOutcome(node, reconcile.Outcome{Reachable: false, Reason: meshv1alpha1.ReasonConnectFailed})
	assert.Nil(t, meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeHealthy),
		"an outage must not leave a stale AirtimeHealthy verdict")
}

func TestPasswordRotationPersistsHash(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: true, Address: "10.0.0.5",
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "broker"}, Key: "password",
		},
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "broker", Namespace: "default"},
		Data:       map[string][]byte{"password": []byte("rotated-secret")},
	}
	// Device already matches the echoed MQTT fields; only the password is new.
	live := desiredUS()
	live["module_config"] = map[string]any{"mqtt": map[string]any{
		"enabled": true, "address": "10.0.0.5",
		"json_enabled": false, "encryption_enabled": false, "tls_enabled": false,
	}}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	fakeDev := device.NewFake(live, 0)
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return fakeDev, nil
	}}

	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.NotEmpty(t, got.Status.LastAppliedMQTTPasswordRef, "the applied password ref is persisted")
	assert.Empty(t, got.Status.LastAppliedMQTTPasswordHash, "legacy password hash must remain cleared")
	assert.Empty(t, got.Status.LastBoundSecretsHash, "legacy bound secrets hash must remain cleared")
	assert.Equal(t, 1, fakeDev.Applies, "a password-only rotation must write the device")
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionRebootPending))

	// Same secret again: no second write.
	_, err = r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, 1, fakeDev.Applies, "an unchanged password is not reapplied")

	// Rotating only the Secret triggers exactly one new apply.
	var currentSec corev1.Secret
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "broker"}, &currentSec))
	currentSec.Data["password"] = []byte("rotated-secret-2")
	require.NoError(t, c.Update(context.Background(), &currentSec))
	_, err = r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, 2, fakeDev.Applies, "rotating only the Secret must trigger exactly one apply")

	// Reconciling again after rotation does not reapply.
	_, err = r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, 2, fakeDev.Applies, "after rotation settles, no further apply occurs")
}

func TestReconcileEmptyChannelSecretIsRefused(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.Channels = []meshv1alpha1.ChannelSpec{{
		Index: 1, Name: "ops",
		PSKSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "ch"}, Key: "psk",
		},
	}}
	// The referenced Secret exists but its value is empty: must be refused, not
	// silently downgraded to the public default key.
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ch", Namespace: "default"},
		Data:       map[string][]byte{"psk": {}},
	}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	}}

	_, err := r.Reconcile(context.Background(), request())
	require.Error(t, err, "an empty PSK secret must not silently become the public default key")
	assert.Contains(t, err.Error(), "empty")

	// The failure is surfaced on the object (Ready=False, SecretMissing), not
	// frozen at a stale healthy state.
	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	cond := meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReady)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, meshv1alpha1.ReasonSecretMissing, cond.Reason)
}

func TestReconcileMissingChannelSecretIsSurfaced(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.Channels = []meshv1alpha1.ChannelSpec{{
		Index: 1, Name: "ops",
		PSKSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "absent"}, Key: "psk",
		},
	}}
	r, _ := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	})
	_, err := r.Reconcile(context.Background(), request())
	require.Error(t, err, "a declared channel whose PSK Secret is missing is surfaced, not silently ignored")
	assert.Contains(t, err.Error(), "absent")
}

func TestAirtimeBudgetCondition(t *testing.T) {
	busy := 12.0 // measured channel utilization at the current (fast) preset

	// A slower, longer-range preset on an already-busy channel is predicted to
	// exceed the ceiling: condition False, with the numbers.
	node := newNode()
	node.Spec.ModemPreset = "LONG_SLOW"
	applyAirtimeBudget(node, "SHORT_FAST", device.Info{ChannelUtilization: &busy}, 1)
	c := meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeBudget)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionFalse, c.Status)
	assert.Equal(t, meshv1alpha1.ReasonAirtimeBudgetExceeded, c.Reason)
	assert.Contains(t, c.Message, "SHORT_FAST to LONG_SLOW")
	assert.Contains(t, c.Message, "40-byte payload")
	assert.Contains(t, c.Message, "20-253 on-air bytes")

	// Once that change converges (current == desired), the stale False is cleared,
	// not left lingering.
	applyAirtimeBudget(node, "LONG_SLOW", device.Info{ChannelUtilization: &busy}, 1)
	assert.Nil(t, meta.FindStatusCondition(node.Status.Conditions, meshv1alpha1.ConditionAirtimeBudget),
		"the AirtimeBudget condition is dropped once no preset change is pending")

	// A faster preset lowers utilization: within budget.
	ok := newNode()
	ok.Spec.ModemPreset = "SHORT_FAST"
	applyAirtimeBudget(ok, "LONG_SLOW", device.Info{ChannelUtilization: &busy}, 1)
	c = meta.FindStatusCondition(ok.Status.Conditions, meshv1alpha1.ConditionAirtimeBudget)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionTrue, c.Status)

	// No change declared, or no telemetry: no condition at all.
	noChange := newNode()
	noChange.Spec.ModemPreset = "LONG_FAST"
	applyAirtimeBudget(noChange, "LONG_FAST", device.Info{ChannelUtilization: &busy}, 1)
	assert.Nil(t, meta.FindStatusCondition(noChange.Status.Conditions, meshv1alpha1.ConditionAirtimeBudget))

	noTelemetry := newNode()
	noTelemetry.Spec.ModemPreset = "LONG_SLOW"
	applyAirtimeBudget(noTelemetry, "SHORT_FAST", device.Info{}, 1)
	assert.Nil(t, meta.FindStatusCondition(noTelemetry.Status.Conditions, meshv1alpha1.ConditionAirtimeBudget))
}

func TestReconcileInvalidPSKLengthIsRefused(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.Channels = []meshv1alpha1.ChannelSpec{{
		Index: 1, Name: "ops",
		PSKSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "ch"}, Key: "psk",
		},
	}}
	// 24 ASCII bytes: the common mistake of storing the base64 text of a
	// 16-byte key. Must fail now, not apply-and-reboot until Degraded.
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ch", Namespace: "default"},
		Data:       map[string][]byte{"psk": []byte("1PG7OiApB1nwvP+rz05pAQ==")},
	}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	}}

	_, err := r.Reconcile(context.Background(), request())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "24 bytes")

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	cond := meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReady)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, meshv1alpha1.ReasonSecretMissing, cond.Reason)
}

func TestReconcileDeviceErrorClearsStaleReady(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	applyOutcome(node, reconcile.Outcome{Reachable: true, ConfigInSync: true, Ready: true, Info: device.Info{NodeID: "!x"}})
	boom := errors.New("parsing exported config: yaml: broken")
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return errExportClient{err: boom}, nil
	})
	_, err := r.Reconcile(context.Background(), request())
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	ready := meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, meshv1alpha1.ReasonDeviceError, ready.Reason)
	assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, meshv1alpha1.ConditionReachable),
		"stale Reachable must not survive an unexpected device error")
}

// errExportClient fails ExportConfig with a non-unreachable error.
type errExportClient struct{ err error }

func (e errExportClient) ExportConfig(context.Context) (map[string]any, error) { return nil, e.err }
func (e errExportClient) Apply(context.Context, map[string]any) error          { return e.err }
func (e errExportClient) Reboot(context.Context) error                         { return e.err }
func (e errExportClient) Info(context.Context) (device.Info, error)            { return device.Info{}, e.err }
func (e errExportClient) ApplyChannels(context.Context, []device.ChannelWrite) error {
	return e.err
}

func TestReconcileMissingObjectIsNoOp(t *testing.T) {
	r, _ := reconcilerFor(t, newNode(), func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return device.NewFake(desiredUS(), 0), nil
	})
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gone", Namespace: "default"}})
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, res)
}

func TestStatusContainsNoHashOfSecretMaterial(t *testing.T) {
	sentinelPassword := "sentinel-mqtt-password-do-not-hash"
	sentinelPSK := []byte("0123456789abcdef")

	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: true, Address: "10.0.0.5",
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "broker"}, Key: "password",
		},
	}
	node.Spec.Channels = []meshv1alpha1.ChannelSpec{{
		Index: 1, Name: "ops",
		PSKSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "ch-psk"}, Key: "psk",
		},
	}}
	pwSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "broker", Namespace: "default", UID: "pw-uid-1", ResourceVersion: "10"},
		Data:       map[string][]byte{"password": []byte(sentinelPassword)},
	}
	chSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ch-psk", Namespace: "default", UID: "ch-uid-1", ResourceVersion: "20"},
		Data:       map[string][]byte{"psk": sentinelPSK},
	}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, pwSec, chSec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	fakeDev := device.NewFake(desiredUS(), 0)
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return fakeDev, nil
	}}

	for i := 0; i < 3; i++ {
		_, err := r.Reconcile(context.Background(), request())
		require.NoError(t, err)
	}

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.NotEmpty(t, got.Status.LastAppliedMQTTPasswordRef)
	assert.NotEmpty(t, got.Status.LastBoundSecretsRef)
	assert.Empty(t, got.Status.LastAppliedMQTTPasswordHash)
	assert.Empty(t, got.Status.LastBoundSecretsHash)

	statusJSON, err := json.Marshal(got.Status)
	require.NoError(t, err)
	statusText := string(statusJSON)

	pwSum := sha256.Sum256([]byte(sentinelPassword))
	pskSum := sha256.Sum256(sentinelPSK)
	legacyFingerprint := sha256.New()
	_, _ = legacyFingerprint.Write([]byte(hex.EncodeToString(pwSum[:])))
	_, _ = legacyFingerprint.Write([]byte{0})
	legacySum := legacyFingerprint.Sum(nil)

	for _, forbidden := range []string{
		sentinelPassword,
		hex.EncodeToString(pwSum[:]),
		base64.StdEncoding.EncodeToString(pwSum[:]),
		hex.EncodeToString(pskSum[:]),
		base64.StdEncoding.EncodeToString(pskSum[:]),
		hex.EncodeToString(legacySum),
		base64.StdEncoding.EncodeToString(legacySum),
	} {
		assert.NotContains(t, statusText, forbidden, "status must never contain secret values or secret-derived SHA-256 digests")
	}
}

func TestUpgradeClearsLegacyStatusHashesWithoutRebootLoop(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Generation = 1
	node.Status.ObservedGeneration = 1
	node.Status.LastAppliedMQTTPasswordHash = "legacy-unsalted-password-sha256"
	node.Status.LastBoundSecretsHash = "legacy-bound-secrets-sha256"
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: true, Address: "10.0.0.5",
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "broker"}, Key: "password",
		},
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "broker", Namespace: "default", UID: "pw-uid-1", ResourceVersion: "1"},
		Data:       map[string][]byte{"password": []byte("pw")},
	}
	live := desiredUS()
	live["module_config"] = map[string]any{"mqtt": map[string]any{
		"enabled": true, "address": "10.0.0.5",
		"json_enabled": false, "encryption_enabled": false, "tls_enabled": false,
	}}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(node, sec).
		WithStatusSubresource(&meshv1alpha1.MeshtasticNode{}).
		Build()
	fakeDev := device.NewFake(live, 0)
	r := &MeshtasticNodeReconciler{Client: c, Reader: c, NewDevice: func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return fakeDev, nil
	}}

	// First reconcile after upgrade: missing new ref applies once and clears legacy fields.
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.Empty(t, got.Status.LastAppliedMQTTPasswordHash)
	assert.Empty(t, got.Status.LastBoundSecretsHash)
	assert.NotEmpty(t, got.Status.LastAppliedMQTTPasswordRef)
	assert.NotEmpty(t, got.Status.LastBoundSecretsRef)
	assert.Equal(t, 1, fakeDev.Applies)

	// Subsequent reconciles converge and do not reboot-loop.
	for i := 0; i < 3; i++ {
		_, err = r.Reconcile(context.Background(), request())
		require.NoError(t, err)
	}
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionReady))
	assert.Equal(t, 1, fakeDev.Applies, "upgraded node must not reboot-loop after clearing legacy hashes")
}

func TestDisabledMQTTIgnoresMissingPasswordSecret(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Spec.MQTT = &meshv1alpha1.MQTTSpec{
		Enabled: false,
		PasswordSecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "deleted-broker-secret"}, Key: "password",
		},
	}
	fakeDev := device.NewFake(desiredUS(), 0)
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return fakeDev, nil
	})
	_, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err, "disabled MQTT must not fail when an unused password Secret is missing")
	assert.Equal(t, 1, fakeDev.Applies)

	var got meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &got))
	assert.Empty(t, got.Status.LastAppliedMQTTPasswordRef)
	assert.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, meshv1alpha1.ConditionRebootPending))
}

// unobservedChannelsClient returns a scalar-converged export with no channels key.
type unobservedChannelsClient struct{ live map[string]any }

func (c unobservedChannelsClient) ExportConfig(context.Context) (map[string]any, error) {
	return c.live, nil
}
func (c unobservedChannelsClient) Apply(context.Context, map[string]any) error { return nil }
func (c unobservedChannelsClient) Reboot(context.Context) error                { return nil }
func (c unobservedChannelsClient) Info(context.Context) (device.Info, error) {
	return device.Info{NodeID: "!6e000001"}, nil
}
func (c unobservedChannelsClient) ApplyChannels(context.Context, []device.ChannelWrite) error {
	return nil
}

func TestChannelsUnobservedBackoffResetsOnGenerationChange(t *testing.T) {
	node := newNode()
	node.Finalizers = []string{meshv1alpha1.Finalizer}
	node.Generation = 1
	node.Status.ObservedGeneration = 1
	node.Status.LastBoundSecretsRef = config.BoundSecretsRef(config.SecretBinding{}, nil)
	// Pretend ChannelsInSync has been Unknown/ChannelsUnobserved for 3 minutes.
	node.Status.Conditions = []metav1.Condition{{
		Type:               meshv1alpha1.ConditionChannelsInSync,
		Status:             metav1.ConditionUnknown,
		Reason:             meshv1alpha1.ReasonChannelsUnobserved,
		ObservedGeneration: 1,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-3 * time.Minute)),
	}}
	r, c := reconcilerFor(t, node, func(context.Context, *meshv1alpha1.MeshtasticNode) (device.Client, error) {
		return unobservedChannelsClient{live: desiredUS()}, nil
	})
	res, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Greater(t, res.RequeueAfter, reconcile.ReconnectBackoff,
		"repeated ChannelsUnobserved must back off beyond ReconnectBackoff")
	assert.LessOrEqual(t, res.RequeueAfter, reconcile.DriftCheckInterval+reconcile.DriftCheckInterval/10)

	// A spec generation change resets the backoff to ReconnectBackoff.
	var updated meshv1alpha1.MeshtasticNode
	require.NoError(t, c.Get(context.Background(), request().NamespacedName, &updated))
	updated.Generation = 2
	require.NoError(t, c.Update(context.Background(), &updated))
	res2, err := r.Reconcile(context.Background(), request())
	require.NoError(t, err)
	assert.Equal(t, reconcile.ReconnectBackoff, res2.RequeueAfter,
		"a generation change must reset the ChannelsUnobserved backoff")
}
