package gemini

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor"
	_ "github.com/router-for-me/CLIProxyAPI/v7/internal/translator"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v7/sdk/config"
	"github.com/tidwall/gjson"
)

func TestParseInteractionsRequestTarget(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantModel string
		wantAgent string
		wantErr   bool
	}{
		{name: "model", body: `{"model":"gemini-3.5-flash","input":"hi"}`, wantModel: "gemini-3.5-flash"},
		{name: "agent", body: `{"agent":"agents/test-agent","input":"hi"}`, wantAgent: "agents/test-agent"},
		{name: "missing", body: `{"input":"hi"}`, wantErr: true},
		{name: "both", body: `{"model":"gemini-3.5-flash","agent":"agents/test-agent"}`, wantErr: true},
		{name: "stream string", body: `{"model":"gemini-3.5-flash","stream":"true"}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, errParse := parseInteractionsRequestTarget([]byte(tt.body))
			if tt.wantErr {
				if errParse == nil {
					t.Fatal("parseInteractionsRequestTarget() error = nil, want error")
				}
				return
			}
			if errParse != nil {
				t.Fatalf("parseInteractionsRequestTarget() error = %v", errParse)
			}
			if target.Model != tt.wantModel || target.Agent != tt.wantAgent {
				t.Fatalf("target = %#v, want model %q agent %q", target, tt.wantModel, tt.wantAgent)
			}
		})
	}
}

func TestInteractionsRoutesToGeminiGenerateContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	model := "gemini-3.5-flash"
	var upstreamBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":generateContent") {
			t.Fatalf("upstream path = %q, want generateContent", r.URL.Path)
		}
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Fatal(errRead)
		}
		upstreamBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"translated-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`))
	}))
	defer server.Close()

	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(executor.NewGeminiExecutor(&config.Config{}))
	auth := &coreauth.Auth{
		ID:       "interactions-gemini-auth",
		Provider: "gemini",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"api_key":  "test-key",
			"base_url": server.URL,
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("manager.Register(): %v", errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: model}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{"model":"`+model+`","input":"hi"}`))
	handler := NewGeminiAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager))
	handler.Interactions(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if gjson.GetBytes(upstreamBody, "input").Exists() {
		t.Fatalf("upstream still contains Interactions input: %s", upstreamBody)
	}
	if got := gjson.GetBytes(upstreamBody, "contents.0.parts.0.text").String(); got != "hi" {
		t.Fatalf("upstream text = %q, want hi; body=%s", got, upstreamBody)
	}
	if got := gjson.GetBytes(rec.Body.Bytes(), "steps.0.content.0.text").String(); got != "translated-ok" {
		t.Fatalf("response text = %q, want translated-ok; body=%s", got, rec.Body.String())
	}
}

func TestInteractionsNativeAuthUsesInteractionsEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	model := "gemini-3.5-flash"
	var gotPath string
	var upstreamBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, errRead := io.ReadAll(r.Body)
		if errRead != nil {
			t.Fatal(errRead)
		}
		upstreamBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"interaction_1","object":"interaction","status":"completed","steps":[{"type":"model_output","content":[{"text":"native-ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	defer server.Close()

	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(executor.NewGeminiInteractionsExecutor(&config.Config{}))
	auth := &coreauth.Auth{
		ID:       "native-interactions-auth",
		Provider: "gemini-interactions",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"api_key":  "test-key",
			"base_url": server.URL,
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("manager.Register(): %v", errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: model}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{"model":"`+model+`","input":"native"}`))
	handler := NewGeminiAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager))
	handler.Interactions(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1beta/interactions" {
		t.Fatalf("upstream path = %q, want /v1beta/interactions", gotPath)
	}
	if got := gjson.GetBytes(upstreamBody, "input").String(); got != "native" {
		t.Fatalf("upstream input = %q, want native; body=%s", got, upstreamBody)
	}
	if got := gjson.GetBytes(rec.Body.Bytes(), "steps.0.content.0.text").String(); got != "native-ok" {
		t.Fatalf("response text = %q, want native-ok; body=%s", got, rec.Body.String())
	}
}

func TestInteractionsAgentForcesNativeProvider(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"agent_1","object":"interaction","status":"completed","steps":[{"type":"model_output","content":[{"text":"agent-ok"}]}]}`))
	}))
	defer server.Close()

	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(executor.NewGeminiInteractionsExecutor(&config.Config{}))
	auth := &coreauth.Auth{
		ID:         "agent-interactions-auth",
		Provider:   "gemini-interactions",
		Status:     coreauth.StatusActive,
		Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("manager.Register(): %v", errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: interactionsAgentAuthSelectionModel}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{"agent":"agents/test-agent","input":"hi"}`))
	handler := NewGeminiAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager))
	handler.Interactions(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1beta/interactions" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	if got := gjson.GetBytes(rec.Body.Bytes(), "steps.0.content.0.text").String(); got != "agent-ok" {
		t.Fatalf("response text = %q, want agent-ok", got)
	}
}
