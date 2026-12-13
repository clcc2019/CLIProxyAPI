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

func TestVertexImagenPredictUsesInstancesAndConvertsResponse(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "non_stream", true: "stream_fallback"}[stream], func(t *testing.T) {
			var gotPath string
			var sent []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Fatal(errRead)
				}
				sent = body
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"predictions":[{"bytesBase64Encoded":"aGVsbG8=","mimeType":"image/png"}]}`)
			}))
			defer server.Close()

			exec := NewGeminiVertexExecutor(&config.Config{})
			auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
			req := cliproxyexecutor.Request{Model: "imagen-3.0-generate-002", Payload: []byte(`{"contents":[{"role":"user","parts":[{"text":"a cat"}]}]}`)}
			opts := cliproxyexecutor.Options{Stream: stream, SourceFormat: sdktranslator.FormatGemini, ResponseFormat: sdktranslator.FormatGemini}

			var output []byte
			if stream {
				result, errStream := exec.ExecuteStream(context.Background(), auth, req, opts)
				if errStream != nil {
					t.Fatalf("ExecuteStream() error = %v", errStream)
				}
				for chunk := range result.Chunks {
					if chunk.Err != nil {
						t.Fatalf("stream error = %v", chunk.Err)
					}
					output = append(output, chunk.Payload...)
				}
			} else {
				resp, errExecute := exec.Execute(context.Background(), auth, req, opts)
				if errExecute != nil {
					t.Fatalf("Execute() error = %v", errExecute)
				}
				output = resp.Payload
			}

			if !strings.HasSuffix(gotPath, ":predict") {
				t.Fatalf("path = %q, want :predict", gotPath)
			}
			if gjson.GetBytes(sent, "contents").Exists() {
				t.Fatalf("Imagen request contains Gemini contents: %s", sent)
			}
			if got := gjson.GetBytes(sent, "instances.0.prompt").String(); got != "a cat" {
				t.Fatalf("prompt = %q, want a cat: %s", got, sent)
			}
			if !strings.Contains(string(output), "aGVsbG8=") {
				t.Fatalf("response lost Imagen bytes: %s", output)
			}
		})
	}
}

func TestVertexImagenPayloadRulesApplyAfterProtocolConversion(t *testing.T) {
	var sent []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"predictions":[{"bytesBase64Encoded":"aGVsbG8=","mimeType":"image/png"}]}`)
	}))
	defer server.Close()

	cfg := &config.Config{Payload: config.PayloadConfig{OverrideRaw: []config.PayloadRule{{
		Models: []config.PayloadModelRule{{Name: "imagen-3.0-generate-002"}},
		Params: map[string]any{"parameters": `{"sampleCount":2}`},
	}}}}
	exec := NewGeminiVertexExecutor(cfg)
	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	req := cliproxyexecutor.Request{Model: "imagen-3.0-generate-002", Payload: []byte(`{"contents":[{"role":"user","parts":[{"text":"a cat"}]}]}`)}
	if _, errExecute := exec.Execute(context.Background(), auth, req, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatGemini, ResponseFormat: sdktranslator.FormatGemini}); errExecute != nil {
		t.Fatal(errExecute)
	}
	if got := gjson.GetBytes(sent, "parameters.sampleCount").Int(); got != 2 {
		t.Fatalf("sampleCount = %d, want 2: %s", got, sent)
	}
	if gjson.GetBytes(sent, "contents").Exists() {
		t.Fatalf("payload rules reintroduced Gemini contents: %s", sent)
	}
}

func TestVertexAPIKeyModelsURLHonorsFullPublisherBase(t *testing.T) {
	tests := map[string]string{
		"https://example.test":    "https://example.test/v1/publishers/google/models/gemini-4-argon:generateContent",
		"https://example.test/v1": "https://example.test/v1/publishers/google/models/gemini-4-argon:generateContent",
		"https://example.test/v1/projects/p/locations/global/publishers/google/models":   "https://example.test/v1/projects/p/locations/global/publishers/google/models/gemini-4-argon:generateContent",
		"https://example.test/v1beta1/projects/p/locations/us/publishers/google/models/": "https://example.test/v1beta1/projects/p/locations/us/publishers/google/models/gemini-4-argon:generateContent",
	}
	for base, want := range tests {
		if got := vertexAPIKeyModelsURL(base, "gemini-4-argon", "generateContent"); got != want {
			t.Fatalf("vertexAPIKeyModelsURL(%q) = %q, want %q", base, got, want)
		}
	}
}
