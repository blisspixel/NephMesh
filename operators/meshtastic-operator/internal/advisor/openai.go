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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultOpenAIURL is the default localhost endpoint for a local OpenAI-compatible
// server such as llama.cpp's llama-server.
const DefaultOpenAIURL = "http://localhost:8080"

// OpenAIClient calls a local OpenAI-compatible chat completions endpoint
// (POST /v1/chat/completions), as exposed by llama-server, vLLM, LM Studio,
// or LocalAI. It stays local-only by default and requests a JSON-object reply
// at low temperature so the existing report-only recommendation envelope stays
// identical across local backends.
//
// Ollama-specific controls (such as num_gpu or Ollama's think toggle) are not
// part of the OpenAI chat-completions schema and do not apply to this client.
type OpenAIClient struct {
	BaseURL string
	Model   string
	HTTP    *http.Client
}

// NewOpenAI builds a client for the given local OpenAI-compatible server base
// URL (for example http://localhost:8080 or http://localhost:8000/v1) and model.
func NewOpenAI(baseURL, model string) *OpenAIClient {
	return &OpenAIClient{
		BaseURL: baseURL,
		Model:   model,
		HTTP:    &http.Client{Timeout: 180 * time.Second},
	}
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIResponseFormat struct {
	Type string `json:"type"`
}

type openAIRequest struct {
	Model          string               `json:"model"`
	Messages       []openAIMessage      `json:"messages"`
	Temperature    float64              `json:"temperature"`
	Stream         bool                 `json:"stream"`
	ResponseFormat openAIResponseFormat `json:"response_format"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func openAIChatCompletionsURL(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

// Complete sends the system and user prompts to /v1/chat/completions and
// returns the first choice's message content.
func (c *OpenAIClient) Complete(ctx context.Context, system, user string) (string, error) {
	payload := openAIRequest{
		Model: c.Model,
		Messages: []openAIMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Temperature:    0.2,
		Stream:         false,
		ResponseFormat: openAIResponseFormat{Type: "json_object"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openAIChatCompletionsURL(c.BaseURL), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 180 * time.Second}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("openai-compatible request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("openai-compatible status %d: %s", resp.StatusCode, truncate(string(data), 200))
	}
	var or openAIResponse
	if err := json.Unmarshal(data, &or); err != nil {
		return "", fmt.Errorf("decode openai-compatible response: %w", err)
	}
	if or.Error != nil && or.Error.Message != "" {
		return "", fmt.Errorf("openai-compatible error: %s", or.Error.Message)
	}
	if len(or.Choices) == 0 {
		return "", fmt.Errorf("openai-compatible response contained no choices")
	}
	return or.Choices[0].Message.Content, nil
}
