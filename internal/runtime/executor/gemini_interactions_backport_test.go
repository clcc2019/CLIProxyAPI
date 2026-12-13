package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	_ "github.com/router-for-me/CLIProxyAPI/v7/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestGeminiInteractionsExecutorNativeStream(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if _, errRead := io.ReadAll(r.Body); errRead != nil {
			t.Fatal(errRead)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: step.delta\ndata: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"ok\"}}\n\n")
		_, _ = io.WriteString(w, "event: done\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{
		ID:       t.Name(),
		Provider: "gemini-interactions",
		Attributes: map[string]string{
			"api_key":  "test-key",
			"base_url": server.URL,
		},
	}
	stream, err := NewGeminiInteractionsExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","input":"hi","stream":true}`),
	}, cliproxyexecutor.Options{
		Stream:         true,
		SourceFormat:   sdktranslator.FormatInteractions,
		ResponseFormat: sdktranslator.FormatInteractions,
	})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var output strings.Builder
	for chunk := range stream.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream error = %v", chunk.Err)
		}
		output.Write(chunk.Payload)
	}
	if gotPath != "/v1beta/interactions" {
		t.Fatalf("upstream path = %q, want /v1beta/interactions", gotPath)
	}
	if !strings.Contains(output.String(), `"text":"ok"`) || !strings.Contains(output.String(), "[DONE]") {
		t.Fatalf("native stream output = %q", output.String())
	}
}

func TestGeminiInteractionsFallsBackToGeminiAPIAndConvertsStream(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if _, errRead := io.ReadAll(r.Body); errRead != nil {
			t.Fatal(errRead)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1,\"totalTokenCount\":2}}\n\n")
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{
		ID:       t.Name(),
		Provider: "gemini",
		Attributes: map[string]string{
			"api_key":  "test-key",
			"base_url": server.URL,
		},
	}
	stream, err := NewGeminiExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","input":"hi","stream":true}`),
	}, cliproxyexecutor.Options{
		Stream:         true,
		SourceFormat:   sdktranslator.FormatInteractions,
		ResponseFormat: sdktranslator.FormatInteractions,
	})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var output strings.Builder
	for chunk := range stream.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream error = %v", chunk.Err)
		}
		output.Write(chunk.Payload)
	}
	if !strings.Contains(gotPath, ":streamGenerateContent") {
		t.Fatalf("upstream path = %q, want streamGenerateContent", gotPath)
	}
	if !strings.Contains(output.String(), "event: step.delta") || !strings.Contains(output.String(), "event: done") {
		t.Fatalf("converted interactions stream = %q", output.String())
	}
}

func TestGeminiInteractionsNativeAuthTranslatesOpenAIChat(t *testing.T) {
	var sentBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/interactions" {
			t.Fatalf("path = %q, want /v1beta/interactions", r.URL.Path)
		}
		sentBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"interaction_2","object":"interaction","status":"completed","steps":[{"type":"model_output","content":[{"text":"openai-ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini-interactions", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	resp, err := NewGeminiInteractionsExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI, ResponseFormat: sdktranslator.FormatOpenAI})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if gjson.GetBytes(sentBody, "messages").Exists() {
		t.Fatalf("OpenAI messages leaked to Interactions: %s", sentBody)
	}
	if !strings.Contains(string(sentBody), `"input"`) || !strings.Contains(string(sentBody), `"hi"`) {
		t.Fatalf("translated Interactions body missing input: %s", sentBody)
	}
	if got := gjson.GetBytes(resp.Payload, "choices.0.message.content").String(); got != "openai-ok" {
		t.Fatalf("response content = %q, want openai-ok; body=%s", got, resp.Payload)
	}
}

func TestGeminiInteractionsNativeAuthTranslatesOpenAIStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, errRead := io.ReadAll(r.Body); errRead != nil {
			t.Fatal(errRead)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: step.delta\ndata: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"stream-ok\"}}\n\n")
		_, _ = io.WriteString(w, "event: interaction.completed\ndata: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"i1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini-interactions", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	stream, err := NewGeminiInteractionsExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{Stream: true, SourceFormat: sdktranslator.FormatOpenAI, ResponseFormat: sdktranslator.FormatOpenAI})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var output strings.Builder
	for chunk := range stream.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream error = %v", chunk.Err)
		}
		output.Write(chunk.Payload)
	}
	if !strings.Contains(output.String(), "stream-ok") {
		t.Fatalf("converted OpenAI stream lost text: %s", output.String())
	}
}

func TestGeminiInteractionsNativeAuthTranslatesClaudeMessages(t *testing.T) {
	var sentBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"interaction_3","object":"interaction","status":"completed","steps":[{"type":"model_output","content":[{"text":"claude-ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini-interactions", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	resp, err := NewGeminiInteractionsExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, ResponseFormat: sdktranslator.FormatClaude})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if gjson.GetBytes(sentBody, "messages").Exists() {
		t.Fatalf("Claude messages leaked to Interactions: %s", sentBody)
	}
	if got := gjson.GetBytes(resp.Payload, "content.0.text").String(); got != "claude-ok" {
		t.Fatalf("Claude response text = %q, want claude-ok; body=%s", got, resp.Payload)
	}
}

func TestGeminiInteractionsAppliesThinkingSuffix(t *testing.T) {
	var sentBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"interaction_4","object":"interaction","status":"completed","steps":[]}`)
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini-interactions", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	if _, err := NewGeminiInteractionsExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash(high)",
		Payload: []byte(`{"model":"gemini-3.5-flash","input":"hi"}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatInteractions, ResponseFormat: sdktranslator.FormatInteractions}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := gjson.GetBytes(sentBody, "generation_config.thinking_level").String(); got != "high" {
		t.Fatalf("thinking_level = %q, want high: %s", got, sentBody)
	}
	if got := gjson.GetBytes(sentBody, "model").String(); got != "gemini-3.5-flash" {
		t.Fatalf("model = %q, want suffix stripped: %s", got, sentBody)
	}
}
