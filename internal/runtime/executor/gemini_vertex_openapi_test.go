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

func TestVertexOpenAPIRoutesPartnerModel(t *testing.T) {
	var gotPath string
	var sent []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl_test","object":"chat.completion","model":"meta/llama-3.3-70b","choices":[{"index":0,"message":{"role":"assistant","content":"openapi-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	resp, err := NewGeminiVertexExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "publishers/meta/models/llama-3.3-70b",
		Payload: []byte(`{"model":"publishers/meta/models/llama-3.3-70b","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI, ResponseFormat: sdktranslator.FormatOpenAI})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if gotPath != "/v1/endpoints/openapi/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if got := gjson.GetBytes(sent, "model").String(); got != "meta/llama-3.3-70b" {
		t.Fatalf("upstream model = %q; body=%s", got, sent)
	}
	if got := gjson.GetBytes(resp.Payload, "choices.0.message.content").String(); got != "openapi-ok" {
		t.Fatalf("response = %s", resp.Payload)
	}
}

func TestVertexOpenAPIRejectsGoogleHostWithAPIKey(t *testing.T) {
	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "vertex", Attributes: map[string]string{"api_key": "test-key"}}
	_, err := NewGeminiVertexExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "meta/llama-3.3-70b",
		Payload: []byte(`{"model":"meta/llama-3.3-70b","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAI, ResponseFormat: sdktranslator.FormatOpenAI})
	if err == nil || !strings.Contains(err.Error(), "requires service account") {
		t.Fatalf("Execute() error = %v", err)
	}
}
