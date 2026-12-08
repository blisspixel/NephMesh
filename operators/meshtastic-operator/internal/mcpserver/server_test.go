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

package mcpserver

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	return m
}

func handle(t *testing.T, s *Server, msg string) (map[string]any, bool) {
	t.Helper()
	resp, ok := s.HandleMessage([]byte(msg))
	if !ok {
		return nil, false
	}
	return decode(t, resp), true
}

func TestInitializeNegotiatesSupportedVersion(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, ok := handle(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	require.True(t, ok)
	assert.EqualValues(t, 1, m["id"])
	res := m["result"].(map[string]any)
	assert.Equal(t, "2025-03-26", res["protocolVersion"], "a supported requested version is echoed")
	caps := res["capabilities"].(map[string]any)
	assert.Contains(t, caps, "tools")
	info := res["serverInfo"].(map[string]any)
	assert.Equal(t, "nephmesh-mcp", info["name"])
	instructions, _ := res["instructions"].(string)
	assert.Contains(t, instructions, "plan_intent")
	assert.Contains(t, instructions, "sense_spectrum")
}

func TestInitializeFallsBackToLatestForUnknownVersion(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, latestProtocolVersion(), res["protocolVersion"])
}

func TestInitializedNotificationHasNoResponse(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	_, ok := s.HandleMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	assert.False(t, ok, "a notification produces no response")
}

func TestPing(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, ok := handle(t, s, `{"jsonrpc":"2.0","id":"p","method":"ping"}`)
	require.True(t, ok)
	assert.Equal(t, "p", m["id"])
	assert.NotNil(t, m["result"])
}

func TestToolsListAdvertisesPlanIntent(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	res := m["result"].(map[string]any)
	tools := res["tools"].([]any)
	var planTool map[string]any
	for _, tl := range tools {
		if tl.(map[string]any)["name"] == "plan_intent" {
			planTool = tl.(map[string]any)
		}
	}
	require.NotNil(t, planTool, "plan_intent must be advertised")
	schema := planTool["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	assert.Contains(t, props, "intent")
}

func TestReportOnlyToolMetadata(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := m["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, item := range tools {
		tool := item.(map[string]any)
		names = append(names, tool["name"].(string))
		assert.NotEmpty(t, tool["title"], tool["name"])
		assert.Equal(t, map[string]any{"readOnlyHint": true, "openWorldHint": false}, tool["annotations"], tool["name"])
	}
	assert.ElementsMatch(t, []string{"plan_intent", "sense_spectrum"}, names)
}

func TestToolsCallPlanIntentString(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	// The intent is a JSON string containing YAML.
	yaml := "spec:\n  region: US\n  approvedModemPresets: [MEDIUM_SLOW]\n  expectedTraffic:\n    messagesPerMinutePerNode: 4\n  nodes:\n    - {name: relief-01, connection: {tcp: {host: 10.0.0.51}}}\n"
	args, err := json.Marshal(map[string]any{"name": "plan_intent", "arguments": map[string]any{"intent": yaml}})
	require.NoError(t, err)
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+string(args)+`}`)

	res := m["result"].(map[string]any)
	assert.Equal(t, false, res["isError"])
	content := res["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	// The text payload is the stable plan JSON.
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, true, out["feasible"])
	assert.Equal(t, "MEDIUM_SLOW", out["selectedPreset"])
}

func TestToolsCallPlanIntentRefusesDeviceAndCRDViolations(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	// The issue repro: several refusals in one bare spec. The first field
	// order violation is the region.
	combined := `{"name":"plan_intent","arguments":{"intent":{"region":"MARS","role":"OVERLORD","channels":[{"index":99,"name":"x"}],"nodes":[{"name":"a","connection":{"tcp":{"host":"h"}},"owner":{"shortName":"TOOLONG"}}],"approvedModemPresets":["LONG_FAST"]}}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":20,"method":"tools/call","params":`+combined+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, false, res["isError"], "infeasible is a verdict, not a tool error")
	out := planResult(t, res)
	assert.Equal(t, false, out["feasible"])
	assert.Equal(t, "InvalidRegion", out["reason"])

	shortName := `{"name":"plan_intent","arguments":{"intent":{"region":"US","approvedModemPresets":["LONG_FAST"],"nodes":[{"name":"a","connection":{"tcp":{"host":"h"}},"owner":{"shortName":"TOOLONG"}}]}}}`
	m, _ = handle(t, s, `{"jsonrpc":"2.0","id":21,"method":"tools/call","params":`+shortName+`}`)
	out = planResult(t, m["result"].(map[string]any))
	assert.Equal(t, false, out["feasible"])
	assert.Equal(t, "ShortNameTooLong", out["reason"])

	channel := `{"name":"plan_intent","arguments":{"intent":{"region":"US","approvedModemPresets":["LONG_FAST"],"channels":[{"index":99,"name":"x"}],"nodes":[{"name":"a","connection":{"tcp":{"host":"h"}}}]}}}`
	m, _ = handle(t, s, `{"jsonrpc":"2.0","id":22,"method":"tools/call","params":`+channel+`}`)
	out = planResult(t, m["result"].(map[string]any))
	assert.Equal(t, false, out["feasible"])
	assert.Equal(t, "ChannelIndexOutOfRange", out["reason"])
}

func TestToolsCallPlanIntentWithinBudgetNullWhenNotEvaluated(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	params := `{"name":"plan_intent","arguments":{"intent":{"region":"US","approvedModemPresets":["LONG_FAST"],"nodes":[{"name":"a","connection":{"tcp":{"host":"h"}}}]}}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":23,"method":"tools/call","params":`+params+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, false, res["isError"])
	out := planResult(t, res)
	assert.Equal(t, true, out["feasible"])
	air := out["airtime"].(map[string]any)
	assert.Equal(t, false, air["evaluated"])
	assert.Nil(t, air["withinBudget"])
	assert.Equal(t, "NoExpectedTraffic", air["reason"])
}

func planResult(t *testing.T, res map[string]any) map[string]any {
	t.Helper()
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out
}

func TestToolsCallPlanIntentInlineObject(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	// The intent is an inlined JSON object, not a string.
	params := `{"name":"plan_intent","arguments":{"intent":{"spec":{"region":"US","approvedModemPresets":["LONG_FAST"],"nodes":[{"name":"n1","connection":{"tcp":{"host":"10.0.0.1"}}}]}}}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":`+params+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, false, res["isError"])
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, "LONG_FAST")
}

func TestToolsCallBadIntentIsToolError(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	params := `{"name":"plan_intent","arguments":{"intent":"region: US\n\tbad: : :"}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":`+params+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, true, res["isError"], "a bad intent is a tool error result, not a protocol error")
	assert.Nil(t, m["error"])
}

func TestToolsListAdvertisesSenseSpectrum(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := m["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	assert.True(t, names["plan_intent"], "plan_intent is advertised")
	assert.True(t, names["sense_spectrum"], "sense_spectrum is advertised")
}

func TestToolsCallSenseSpectrum(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	sweep := "2026-08-08, 12:00:00, 911000000, 920000000, 1000000, 20, -95.1, -94.0, -95.4, -93.8, -55.2, -48.6, -94.3, -95.5, -96.0\n"
	args, err := json.Marshal(map[string]any{"name": "sense_spectrum", "arguments": map[string]any{"sweep": sweep}})
	require.NoError(t, err)
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":`+string(args)+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, false, res["isError"])
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	// The text payload is the per-band stats JSON.
	var stats []map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &stats))
	assert.NotEmpty(t, stats)
}

func TestToolsCallSenseSpectrumMissingSweepIsToolError(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	params := `{"name":"sense_spectrum","arguments":{}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":`+params+`}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, true, res["isError"])
}

func TestToolsCallUnknownToolIsProtocolError(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	params := `{"name":"do_something_else","arguments":{}}`
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":`+params+`}`)
	e := m["error"].(map[string]any)
	assert.EqualValues(t, codeInvalidParams, e["code"])
}

func TestUnknownMethodIsMethodNotFound(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"2.0","id":7,"method":"resources/list"}`)
	e := m["error"].(map[string]any)
	assert.EqualValues(t, codeMethodNotFound, e["code"])
}

func TestParseErrorForMalformedJSON(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, ok := handle(t, s, `{not json`)
	require.True(t, ok)
	e := m["error"].(map[string]any)
	assert.EqualValues(t, codeParseError, e["code"])
}

func TestWrongJSONRPCVersionRejected(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	m, _ := handle(t, s, `{"jsonrpc":"1.0","id":8,"method":"ping"}`)
	e := m["error"].(map[string]any)
	assert.EqualValues(t, codeInvalidRequest, e["code"])
}

func TestServeLoopHandlesMultipleMessages(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	require.NoError(t, s.Serve(strings.NewReader(in), &out))

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// Two responses: initialize and tools/list. The notification yields none.
	require.Len(t, lines, 2)
	first := decode(t, []byte(lines[0]))
	assert.EqualValues(t, 1, first["id"])
	second := decode(t, []byte(lines[1]))
	assert.EqualValues(t, 2, second["id"])
}

func TestLargeIntegerIDEchoedVerbatim(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	// An id beyond 2^53 must round-trip byte-for-byte; decoding through float64
	// would corrupt it, so assert on the raw response bytes.
	resp, ok := s.HandleMessage([]byte(`{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`))
	require.True(t, ok)
	assert.Contains(t, string(resp), "9007199254740993", "the id must be echoed verbatim, not through float64")
	assert.NotContains(t, string(resp), "9007199254740992", "a corrupted id would appear here")
}

func TestStringIDEchoedVerbatim(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	resp, ok := s.HandleMessage([]byte(`{"jsonrpc":"2.0","id":"abc-123","method":"ping"}`))
	require.True(t, ok)
	assert.Contains(t, string(resp), `"id":"abc-123"`)
}

func TestSuccessResponseAlwaysHasResult(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	// A client wrongly sends the initialized notification WITH an id, so it is a
	// request. The success response must still carry a result member (null), never
	// neither result nor error.
	resp, ok := s.HandleMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`))
	require.True(t, ok)
	var m map[string]any
	require.NoError(t, json.Unmarshal(resp, &m))
	_, hasResult := m["result"]
	assert.True(t, hasResult, "a success response must include a result member")
	assert.Nil(t, m["error"], "and no error member")
}

func TestParseErrorIDIsNull(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	resp, ok := s.HandleMessage([]byte(`{not json`))
	require.True(t, ok)
	assert.Contains(t, string(resp), `"id":null`, "a parse error uses a null id")
}

func TestEmptyLineIgnored(t *testing.T) {
	s := New("nephmesh-mcp", "test")
	_, ok := s.HandleMessage([]byte("   \n"))
	assert.False(t, ok)
}
