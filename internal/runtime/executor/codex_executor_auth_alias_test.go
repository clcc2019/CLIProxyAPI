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

func TestCodexOAuthExecutorUsesChannelModelAlias(t *testing.T) {
	const (
		routeModel  = "gpt-6.1-sol"
		upstreamRaw = "gpt-6-luna"
	)
	var gotModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotModel = gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]},\"output_index\":0}\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":0,\"status\":\"completed\",\"model\":\"gpt-6-luna\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"))
	}))
	defer server.Close()

	cfg := &config.Config{}
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{
		"codex": {{Name: upstreamRaw, Alias: routeModel, Fork: true}},
	})
	manager.RegisterExecutor(NewCodexExecutor(cfg))

	auth := &cliproxyauth.Auth{
		ID:       "codex-oauth-auth",
		Provider: "codex",
		Status:   cliproxyauth.StatusActive,
		Attributes: map[string]string{
			"auth_kind": "oauth",
			"base_url":  server.URL,
		},
		Metadata: map[string]any{
			"access_token": "test-token",
			"email":        "user@example.com",
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: routeModel, Name: upstreamRaw}})
	t.Cleanup(func() { modelRegistry.UnregisterClient(auth.ID) })
	manager.RefreshSchedulerEntry(auth.ID)

	_, errExecute := manager.Execute(context.Background(), []string{"codex"}, cliproxyexecutor.Request{
		Model:   routeModel,
		Payload: []byte(`{"model":"gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai")})
	if errExecute != nil {
		t.Fatalf("execute: %v", errExecute)
	}
	if gotModel != upstreamRaw {
		t.Fatalf("upstream model = %q, want channel alias target %q", gotModel, upstreamRaw)
	}
}

func TestCodexAPIKeyExecutorInheritsChannelModelAlias(t *testing.T) {
	const (
		routeModel  = "gpt-6.2-sol"
		upstreamRaw = "gpt-6-luna"
	)
	var gotModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotModel = gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]},\"output_index\":0}\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":0,\"status\":\"completed\",\"model\":\"gpt-6-luna\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"))
	}))
	defer server.Close()

	cfg := &config.Config{}
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.SetOAuthModelAlias(map[string][]config.OAuthModelAlias{
		"codex": {{Name: upstreamRaw, Alias: routeModel, Fork: true}},
	})
	manager.RegisterExecutor(NewCodexExecutor(cfg))

	auth := &cliproxyauth.Auth{
		ID:       "codex-api-key-auth",
		Provider: "codex",
		Status:   cliproxyauth.StatusActive,
		Attributes: map[string]string{
			"auth_kind": "apikey",
			"base_url":  server.URL,
			"api_key":   "test-key",
		},
	}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: routeModel}})
	t.Cleanup(func() { modelRegistry.UnregisterClient(auth.ID) })
	manager.RefreshSchedulerEntry(auth.ID)

	_, errExecute := manager.Execute(context.Background(), []string{"codex"}, cliproxyexecutor.Request{
		Model:   routeModel,
		Payload: []byte(`{"model":"gpt-6.2-sol","messages":[{"role":"user","content":"hi"}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai")})
	if errExecute != nil {
		t.Fatalf("execute: %v", errExecute)
	}
	if gotModel != upstreamRaw {
		t.Fatalf("upstream model = %q, want inherited channel alias target %q", gotModel, upstreamRaw)
	}
}
