package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestCodexForwardingKeepsClientFeaturesRequestScoped(t *testing.T) {
	for _, transport := range []string{"http", "compact", "websocket"} {
		t.Run(transport, func(t *testing.T) {
			auth := &cliproxyauth.Auth{ID: "same-account", Provider: "codex", Metadata: map[string]any{"account_id": "account-1"}}
			original, _ := json.Marshal(auth)
			for _, client := range []string{"codex_cli_rs/0.110.0", "codex_vscode/2.0.0"} {
				incoming := http.Header{}
				incoming.Set("User-Agent", client)
				incoming.Set("Version", "0.110.0")
				incoming.Set("Originator", "caller-origin")
				incoming.Set("X-Codex-Beta-Features", "caller-beta")
				incoming.Set("X-Codex-Turn-Metadata", `{"turn_id":"caller-turn"}`)
				incoming.Set("X-Client-Request-Id", "caller-request")
				incoming.Set("Session-Id", "caller-session")
				before := incoming.Clone()
				ctx := contextWithGinHeaders(map[string]string{})
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/responses", nil)
				headers := req.Header
				if transport == "websocket" {
					// Cache the same incoming map used by HTTP so both paths are exercised.
					ctx = context.WithValue(ctx, codexGinHeadersCtxKey{}, incoming)
					headers = applyCodexWebsocketHeaders(ctx, headers, auth, "token", &config.Config{})
				} else {
					kind := codexFinalUpstreamResponses
					if transport == "compact" {
						kind = codexFinalUpstreamCompact
					}
					applyCodexHeadersForRequestKindWithGinHeaders(req, auth, "token", true, &config.Config{}, kind, incoming)
				}
				for key, want := range map[string]string{"User-Agent": client, "Version": "0.110.0", "Originator": "caller-origin", "X-Codex-Beta-Features": "caller-beta", "X-Codex-Turn-Metadata": `{"turn_id":"caller-turn"}`, "X-Client-Request-Id": "caller-request", "Authorization": "Bearer token"} {
					if got := headers.Get(key); got != want {
						t.Errorf("%s = %q, want %q", key, got, want)
					}
				}
				for _, key := range []string{codexHeaderInstallationID, codexHeaderWindowID, codexHeaderOAIAttestation, codexHeaderOpenAIFedramp} {
					if value := headers.Get(key); value != "" {
						t.Errorf("unexpected generated %s = %q", key, value)
					}
				}
				if !reflect.DeepEqual(incoming, before) {
					t.Fatal("forwarding mutated caller headers")
				}
				current, _ := json.Marshal(auth)
				if !bytes.Equal(current, original) {
					t.Fatal("forwarding mutated credential metadata")
				}
			}
		})
	}
}

func TestCodexForwardingUsesCommunityHeaderPrecedence(t *testing.T) {
	for _, apiKey := range []bool{false, true} {
		for _, websocket := range []bool{false, true} {
			for _, existing := range []bool{false, true} {
				auth := &cliproxyauth.Auth{Provider: "codex", Metadata: map[string]any{"account_id": "account-1"}}
				if apiKey {
					auth.Attributes = map[string]string{"api_key": "key"}
				}
				cfg := &config.Config{CodexHeaderDefaults: config.CodexHeaderDefaults{UserAgent: "configured-client", BetaFeatures: "configured-beta"}}
				req, _ := http.NewRequest(http.MethodPost, "https://example.com/responses", nil)
				if existing {
					req.Header.Set("User-Agent", "existing-client")
				}
				headers := req.Header
				if websocket {
					headers = applyCodexWebsocketHeaders(context.Background(), headers, auth, "token", cfg)
				} else {
					applyCodexHeaders(req, auth, "token", true, cfg)
				}
				want := "configured-client"
				if apiKey {
					if websocket {
						want = ""
					} else {
						want = codexUserAgent
					}
				}
				if existing {
					want = "existing-client"
				}
				if got := headers.Get("User-Agent"); got != want {
					t.Errorf("apiKey=%v websocket=%v existing=%v: UA=%q, want %q", apiKey, websocket, existing, got, want)
				}
				for _, key := range []string{"Version", codexHeaderInstallationID, codexHeaderTurnMetadata, "X-Client-Request-Id"} {
					if got := headers.Get(key); got != "" {
						t.Errorf("%s must not be synthesized: %q", key, got)
					}
				}
				if apiKey && (headers.Get("Originator") != "" || headers.Get("Chatgpt-Account-Id") != "") {
					t.Fatal("API-key request inherited OAuth identity")
				}
			}
		}
	}
}

func TestCodexHeaderPassthroughPreservesRepeatedExcludeHeaders(t *testing.T) {
	for _, transport := range []string{"http", "websocket"} {
		for _, operatorBeta := range []string{"", "operator-beta"} {
			name := transport
			if operatorBeta != "" {
				name += "/operator-override"
			}
			t.Run(name, func(t *testing.T) {
				incoming := http.Header{
					"x-codex-beta-features":         []string{"caller-beta"},
					"x-codex-exclude":               []string{"trace", "", " cache "},
					"X-CODEX-EXCLUDE-STREAM-FIELDS": []string{"field-a", "field-b"},
				}
				before := incoming.Clone()
				ctx := context.WithValue(context.Background(), codexGinHeadersCtxKey{}, incoming)
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/responses", nil)
				if operatorBeta != "" {
					req.Header.Set("X-Codex-Beta-Features", operatorBeta)
				}
				headers := req.Header
				auth := &cliproxyauth.Auth{Provider: "codex", Metadata: map[string]any{"account_id": "account-1"}}
				if transport == "websocket" {
					headers = applyCodexWebsocketHeaders(ctx, headers, auth, "token", &config.Config{})
				} else {
					applyCodexHeadersForRequestKindWithGinHeaders(req, auth, "token", true, &config.Config{}, codexFinalUpstreamResponses, incoming)
				}

				wantBeta := operatorBeta
				if wantBeta == "" {
					wantBeta = "caller-beta"
				}
				if got := headers.Get("X-Codex-Beta-Features"); got != wantBeta {
					t.Fatalf("X-Codex-Beta-Features = %q, want %q", got, wantBeta)
				}
				if got, want := headers.Values("X-Codex-Exclude"), []string{"trace", "cache"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("X-Codex-Exclude = %#v, want %#v", got, want)
				}
				if got, want := headers.Values("X-Codex-Exclude-Stream-Fields"), []string{"field-a", "field-b"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("X-Codex-Exclude-Stream-Fields = %#v, want %#v", got, want)
				}
				if !reflect.DeepEqual(incoming, before) {
					t.Fatal("header passthrough mutated caller headers")
				}
			})
		}
	}
}

func TestCodexPreparedRequestsPreserveCallerMetadata(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[],"client_metadata":{"x-codex-installation-id":"caller-installation","fiber_run_id":"fiber-1"}}`)
	req := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: body}
	auth := &cliproxyauth.Auth{Provider: "codex"}
	call, err := NewCodexExecutor(&config.Config{}).prepareCodexHTTPCall(context.Background(), auth, sdktranslator.FromString("openai-response"), "", "https://example.com/responses", req, body, "token", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := NewCodexWebsocketsExecutor(&config.Config{}).prepareCodexWebsocketRequest(context.Background(), auth, req, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai-response")}, body, "token", "https://example.com/responses")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.unlockSession()
	for _, payload := range [][]byte{call.prepared.body, ws.wsReqBody} {
		metadata := gjson.GetBytes(payload, "client_metadata")
		if got := len(metadata.Map()); got != 2 {
			t.Fatalf("unexpected injected metadata: %s", metadata.Raw)
		}
		if metadata.Get("x-codex-installation-id").String() != "caller-installation" || metadata.Get("fiber_run_id").String() != "fiber-1" {
			t.Fatalf("caller metadata changed: %s", metadata.Raw)
		}
	}
	if got := gjson.GetBytes(ws.wsReqBody, "type").String(); got != "response.create" {
		t.Fatalf("WebSocket request type = %q", got)
	}
}

func TestCodexForwardingDoesNotReplayCapturedAuthProfile(t *testing.T) {
	auth := &cliproxyauth.Auth{
		Provider: "codex",
		Metadata: map[string]any{cliproxyauth.AuthFileCodexClientProfilePinnedKey: true},
		Attributes: map[string]string{
			"header:User-Agent":              "old-client",
			"header:Version":                 "0.100.0",
			"header:X-Codex-Installation-Id": "old-installation",
			"header:X-Operator-Option":       "explicit-option",
		},
	}
	for _, ws := range []bool{false, true} {
		incoming := http.Header{"User-Agent": []string{"current-client"}, "Version": []string{"0.110.0"}}
		ctx := context.WithValue(context.Background(), codexGinHeadersCtxKey{}, incoming)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/responses", nil)
		headers := req.Header
		if ws {
			headers = applyCodexWebsocketHeaders(ctx, headers, auth, "token", &config.Config{})
		} else {
			applyCodexHeaders(req, auth, "token", true, &config.Config{})
		}
		if headers.Get("User-Agent") != "current-client" || headers.Get("Version") != "0.110.0" || headers.Get(codexHeaderInstallationID) != "" {
			t.Fatalf("captured profile replayed: %v", headers)
		}
		if headers.Get("X-Operator-Option") != "explicit-option" {
			t.Fatal("explicit custom header was lost")
		}
	}
}
