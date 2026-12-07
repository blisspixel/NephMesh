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

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSecretVersionRefUsesMetadataOnly(t *testing.T) {
	assert.Empty(t, SecretVersionRef(SecretBinding{}), "zero binding produces an empty ref")

	base := SecretBinding{
		Namespace:       "default",
		Name:            "broker",
		Key:             "password",
		UID:             "uid-1",
		ResourceVersion: "10",
	}
	ref := SecretVersionRef(base)
	assert.NotEmpty(t, ref)
	assert.Contains(t, ref, secretRefPrefix)
	assert.Equal(t, ref, SecretVersionRef(base), "ref is deterministic")

	rvChanged := base
	rvChanged.ResourceVersion = "11"
	assert.NotEqual(t, ref, SecretVersionRef(rvChanged), "rotating resourceVersion changes the ref")

	uidChanged := base
	uidChanged.UID = "uid-2"
	assert.NotEqual(t, ref, SecretVersionRef(uidChanged), "recreating Secret UID changes the ref")

	keyChanged := base
	keyChanged.Key = "alt-password"
	assert.NotEqual(t, ref, SecretVersionRef(keyChanged), "changing key changes the ref")
}

func TestBoundSecretsRefChangesWithMetadataAndIgnoresOrder(t *testing.T) {
	empty := BoundSecretsRef(SecretBinding{}, nil)
	pw := BoundSecretsRef(SecretBinding{Namespace: "default", Name: "broker", Key: "password", UID: "u1", ResourceVersion: "1"}, nil)
	ch := BoundSecretsRef(SecretBinding{}, []ChannelSecretBinding{{
		Index: 1, Name: "ops", UplinkEnabled: true,
		Secret: SecretBinding{Namespace: "default", Name: "ch", Key: "psk", UID: "u2", ResourceVersion: "3"},
	}})
	assert.NotEqual(t, empty, pw)
	assert.NotEqual(t, empty, ch)
	assert.NotEqual(t, pw, ch)
	assert.Contains(t, ch, secretRefPrefix)

	a := BoundSecretsRef(
		SecretBinding{Namespace: "default", Name: "broker", Key: "password", UID: "u1", ResourceVersion: "1"},
		[]ChannelSecretBinding{
			{Index: 1, Name: "ops", Secret: SecretBinding{Name: "s1", Key: "k", ResourceVersion: "2"}},
			{Index: 0, Name: "primary", UplinkEnabled: false, DownlinkEnabled: true},
		},
	)
	b := BoundSecretsRef(
		SecretBinding{Namespace: "default", Name: "broker", Key: "password", UID: "u1", ResourceVersion: "1"},
		[]ChannelSecretBinding{
			{Index: 0, Name: "primary", UplinkEnabled: false, DownlinkEnabled: true},
			{Index: 1, Name: "ops", Secret: SecretBinding{Name: "s1", Key: "k", ResourceVersion: "2"}},
		},
	)
	assert.Equal(t, a, b, "channel declaration order must not change the bound secrets ref")
}
