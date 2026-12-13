package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestVertexNativeInteractionsEndpoint(t *testing.T) {
	for _, withProject := range []bool{false, true} {
		t.Run(map[bool]string{false: "api_key", true: "project"}[withProject], func(t *testing.T) {
			var gotPath, gotQuery string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"interaction_v","object":"interaction","status":"completed","steps":[{"type":"model_output","content":[{"text":"vertex-native"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
			}))
			defer server.Close()

			auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL, "interactions": "true"}}
			if withProject {
				auth.Metadata = map[string]any{"project_id": "project-1"}
			}
			resp, err := NewGeminiVertexExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
				Model:   "gemini-3.5-flash",
				Payload: []byte(`{"model":"gemini-3.5-flash","input":"hi"}`),
			}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatInteractions, ResponseFormat: sdktranslator.FormatInteractions})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			wantPath := "/v1beta1/interactions"
			if withProject {
				wantPath = "/v1beta1/projects/project-1/locations/global/interactions"
			}
			if gotPath != wantPath {
				t.Fatalf("path = %q, want %q", gotPath, wantPath)
			}
			if gotQuery != "" {
				t.Fatalf("query = %q, want empty for non-stream", gotQuery)
			}
			if got := gjson.GetBytes(resp.Payload, "steps.0.content.0.text").String(); got != "vertex-native" {
				t.Fatalf("response text = %q; body=%s", got, resp.Payload)
			}
		})
	}
}

func TestVertexNativeInteractionsStream(t *testing.T) {
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: step.delta\ndata: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"ok\"}}\n\n")
		_, _ = io.WriteString(w, "event: done\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL, "interactions": "1"}}
	stream, err := NewGeminiVertexExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"model":"gemini-3.5-flash","input":"hi","stream":true}`),
	}, cliproxyexecutor.Options{Stream: true, SourceFormat: sdktranslator.FormatInteractions, ResponseFormat: sdktranslator.FormatInteractions})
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
	if gotQuery != "alt=sse" {
		t.Fatalf("query = %q, want alt=sse", gotQuery)
	}
	if !strings.Contains(output.String(), `"text":"ok"`) || !strings.Contains(output.String(), "[DONE]") {
		t.Fatalf("stream output = %q", output.String())
	}
}
