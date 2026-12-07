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
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"sort"
)

const (
	secretRefPrefix            = "secretref/v1:"
	secretRefDomain            = "nephmesh/secret-ref/v1"
	boundSecretsRefDomain      = "nephmesh/bound-secrets-ref/v1"
	secretBindingFieldCount    = 5
	channelMetadataFieldPrefix = "ch"
)

// SecretBinding identifies one Kubernetes Secret key using object metadata
// only. It carries no secret bytes, so any token derived from it cannot serve
// as an offline guessing oracle for the underlying credential.
type SecretBinding struct {
	Namespace       string
	Name            string
	Key             string
	UID             string
	ResourceVersion string
}

// IsZero reports whether no Secret is bound.
func (b SecretBinding) IsZero() bool {
	return b.Namespace == "" && b.Name == "" && b.Key == "" && b.UID == "" && b.ResourceVersion == ""
}

// ChannelSecretBinding captures one declared channel's non-secret attributes
// together with the object metadata of its optional PSK Secret.
type ChannelSecretBinding struct {
	Index           int32
	Name            string
	UplinkEnabled   bool
	DownlinkEnabled bool
	Secret          SecretBinding
}

// SecretVersionRef returns a fixed-size opaque token identifying a single
// Secret key revision from object metadata alone, or "" when binding is zero.
func SecretVersionRef(b SecretBinding) string {
	if b.IsZero() {
		return ""
	}
	h := sha256.New()
	writeFramed(h, secretRefDomain)
	writeSecretBinding(h, b)
	return secretRefPrefix + hex.EncodeToString(h.Sum(nil))
}

// BoundSecretsRef returns a stable digest over the referenced Secret metadata
// and non-secret channel declarations. Because it never receives passwords or
// PSK bytes, no status field built from it can be tested against secret guesses.
func BoundSecretsRef(mqttPassword SecretBinding, channels []ChannelSecretBinding) string {
	h := sha256.New()
	writeFramed(h, boundSecretsRefDomain)
	writeSecretBinding(h, mqttPassword)

	sorted := append([]ChannelSecretBinding(nil), channels...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })
	var countBuf [4]byte
	binary.BigEndian.PutUint32(countBuf[:], uint32(len(sorted)))
	_, _ = h.Write(countBuf[:])
	for _, ch := range sorted {
		writeFramed(h, channelMetadataFieldPrefix)
		var idxBuf [4]byte
		binary.BigEndian.PutUint32(idxBuf[:], uint32(ch.Index))
		_, _ = h.Write(idxBuf[:])
		writeFramed(h, ch.Name)
		writeBool(h, ch.UplinkEnabled)
		writeBool(h, ch.DownlinkEnabled)
		writeSecretBinding(h, ch.Secret)
	}
	return secretRefPrefix + hex.EncodeToString(h.Sum(nil))
}

func writeSecretBinding(h hash.Hash, b SecretBinding) {
	var fields [secretBindingFieldCount]string
	fields[0] = b.Namespace
	fields[1] = b.Name
	fields[2] = b.Key
	fields[3] = b.UID
	fields[4] = b.ResourceVersion
	for _, f := range fields {
		writeFramed(h, f)
	}
}

func writeFramed(h hash.Hash, s string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(s))
}

func writeBool(h hash.Hash, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
		return
	}
	_, _ = h.Write([]byte{0})
}
