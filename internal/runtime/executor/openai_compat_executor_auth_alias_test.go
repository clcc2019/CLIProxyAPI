package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestOpenAICompatExecutorUsesSharedAuthAliasForExternalProvider(t *testing.T) {
	const (
		provider    = "openai"
		routeModel  = "gpt-6.1-sol"
		upstreamRaw = "gpt-6-luna"
	)
	var gotModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotModel = gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-6-luna","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		OpenAICompatibility: []config.OpenAICompatibility{{
			Name:    provider,
			BaseURL: server.URL + "/v1",
			Models:  []config.OpenAICompatibilityModel{{Name: routeModel}},
		}},
	}
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{
		"codex": {{Name: upstreamRaw, Alias: routeModel, Fork: true}},
	})
	manager.RegisterExecutor(NewOpenAICompatExecutor(provider, cfg))

	auth := &cliproxyauth.Auth{
		ID:       "external-provider-auth",
		Provider: provider,
		Status:   cliproxyauth.StatusActive,
		Attributes: map[string]string{
			"auth_kind":    "api_key",
			"api_key":      "test-key",
			"provider_key": provider,
			"compat_name":  provider,
			"base_url":     server.URL + "/v1",
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(auth.ID, provider, []*registry.ModelInfo{{ID: routeModel}})
	t.Cleanup(func() { modelRegistry.UnregisterClient(auth.ID) })
	manager.RefreshSchedulerEntry(auth.ID)

	_, errExecute := manager.Execute(context.Background(), []string{provider}, cliproxyexecutor.Request{
		Model:   routeModel,
		Payload: []byte(`{"model":"gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai")})
	if errExecute != nil {
		t.Fatalf("execute: %v", errExecute)
	}
	if gotModel != upstreamRaw {
		t.Fatalf("upstream model = %q, want auth alias target %q", gotModel, upstreamRaw)
	}
}

func TestOpenAICompatExecutorUsesProviderModelAlias(t *testing.T) {
	const (
		provider    = "nvidia"
		routeModel  = "glm-5.2"
		upstreamRaw = "z-ai/glm-5.2"
	)
	var gotModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotModel = gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"z-ai/glm-5.2","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		OpenAICompatibility: []config.OpenAICompatibility{{
			Name:    provider,
			BaseURL: server.URL + "/v1",
			Models:  []config.OpenAICompatibilityModel{{Name: upstreamRaw, Alias: routeModel}},
		}},
	}
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(NewOpenAICompatExecutor(provider, cfg))

	auth := &cliproxyauth.Auth{
		ID:       "nvidia-provider-auth",
		Provider: provider,
		Status:   cliproxyauth.StatusActive,
		Attributes: map[string]string{
			"auth_kind":    "api_key",
			"api_key":      "test-key",
			"provider_key": provider,
			"compat_name":  provider,
			"base_url":     server.URL + "/v1",
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(auth.ID, provider, []*registry.ModelInfo{{ID: routeModel, Name: upstreamRaw}})
	t.Cleanup(func() { modelRegistry.UnregisterClient(auth.ID) })
	manager.RefreshSchedulerEntry(auth.ID)

	_, errExecute := manager.Execute(context.Background(), []string{provider}, cliproxyexecutor.Request{
		Model:   routeModel,
		Payload: []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai")})
	if errExecute != nil {
		t.Fatalf("execute: %v", errExecute)
	}
	if gotModel != upstreamRaw {
		t.Fatalf("upstream model = %q, want provider alias target %q", gotModel, upstreamRaw)
	}
}
