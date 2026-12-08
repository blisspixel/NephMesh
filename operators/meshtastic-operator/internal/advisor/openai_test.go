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

package advisor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAICompleteRoundTrip(t *testing.T) {
	var gotReq openAIRequest
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(body, &gotReq))
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"hold\",\"rationale\":\"quiet\",\"confidence\":\"high\"}"}}]}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "qwen3.5-2b")
	out, err := c.Complete(context.Background(), "sys", "user")
	require.NoError(t, err)
	assert.Equal(t, "/v1/chat/completions", gotPath)
	assert.Contains(t, out, `"action":"hold"`)
	assert.Equal(t, "qwen3.5-2b", gotReq.Model)
	assert.Equal(t, "json_object", gotReq.ResponseFormat.Type)
	assert.False(t, gotReq.Stream)
	require.Len(t, gotReq.Messages, 2)
	assert.Equal(t, "system", gotReq.Messages[0].Role)
	assert.Equal(t, "sys", gotReq.Messages[0].Content)
	assert.Equal(t, "user", gotReq.Messages[1].Role)
	assert.Equal(t, "user", gotReq.Messages[1].Content)
}

func TestOpenAIBaseURLWithV1SuffixDoesNotDuplicateV1(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"hold\",\"rationale\":\"ok\",\"confidence\":\"low\"}"}}]}`)
	}))
	defer srv.Close()

	_, err := NewOpenAI(srv.URL+"/v1/", "local").Complete(context.Background(), "s", "u")
	require.NoError(t, err)
	assert.Equal(t, "/v1/chat/completions", gotPath)
}

func TestOpenAINon200IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("loading model"))
	}))
	defer srv.Close()

	_, err := NewOpenAI(srv.URL, "m").Complete(context.Background(), "s", "u")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "503")
}

func TestOpenAIErrorFieldIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"error":{"message":"unknown model"}}`)
	}))
	defer srv.Close()

	_, err := NewOpenAI(srv.URL, "nope").Complete(context.Background(), "s", "u")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown model")
}

func TestOpenAIEmptyChoicesIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer srv.Close()

	_, err := NewOpenAI(srv.URL, "m").Complete(context.Background(), "s", "u")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no choices")
}

func TestAdviseThroughOpenAIEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"action\":\"change_preset\",\"targetPreset\":\"SHORT_TURBO\",\"rationale\":\"unapproved\",\"confidence\":\"high\"}"}}]}`)
	}))
	defer srv.Close()

	rec, _, err := New(NewOpenAI(srv.URL, "local")).Advise(context.Background(), sampleSituation())
	require.NoError(t, err)
	// The same report-only envelope validation applies to OpenAI-compatible servers.
	assert.Equal(t, ActionInvestigate, rec.Action)
	assert.Empty(t, rec.TargetPreset)
	assert.Contains(t, rec.Rationale, "outside the approved set")
}
