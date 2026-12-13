package executor

import (
	"net/http"
	"testing"

	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

func TestCodexRequestHeaderArenaKeepsValuesIndependent(t *testing.T) {
	headers := codexNewRequestHeader(3, 3)
	codexSetSingleHeaderValue(headers, "First", "one")
	codexSetSingleHeaderValue(headers, "Second", "two")

	headers.Add("First", "three")
	if got := headers.Values("First"); len(got) != 2 || got[0] != "one" || got[1] != "three" {
		t.Fatalf("First values = %v, want [one three]", got)
	}
	if got := headers.Get("Second"); got != "two" {
		t.Fatalf("Second = %q, want two", got)
	}

	codexFinalizeRequestHeaders(headers)
	if _, exists := headers[codexHeaderValueArenaKey]; exists {
		t.Fatal("private header arena escaped request preparation")
	}
}

func TestCodexApplyRoutingHintHeader(t *testing.T) {
	oauth := &cliproxyauth.Auth{Attributes: map[string]string{"auth_kind": "oauth"}}
	headers := http.Header{}
	codexApplyRoutingHintHeader(headers, oauth, []byte(`{"model":"gpt-5.6-sol","service_tier":"priority"}`))
	if got := headers.Get(codexHeaderRoutingHint); got != "model=gpt-5.6-sol;tier=priority" {
		t.Fatalf("routing hint = %q", got)
	}

	headers = http.Header{}
	codexApplyRoutingHintHeader(headers, &cliproxyauth.Auth{Attributes: map[string]string{"auth_kind": "apikey", "api_key": "sk-test"}}, []byte(`{"model":"gpt-5.6-sol"}`))
	if got := headers.Get(codexHeaderRoutingHint); got != "" {
		t.Fatalf("API-key routing hint = %q, want empty", got)
	}
}

func TestCodexAuthHeaderValueUsesPersistedRemoteCompactionV2(t *testing.T) {
	auth := &cliproxyauth.Auth{
		Attributes: map[string]string{
			"header:X-Codex-Beta-Features": "remote_compaction_v2",
		},
		Metadata: map[string]any{
			"headers": map[string]any{"X-Codex-Beta-Features": "feature-a"},
		},
	}

	if got := codexAuthHeaderValue(auth, "X-Codex-Beta-Features"); got != "remote_compaction_v2" {
		t.Fatalf("codexAuthHeaderValue() = %q, want persisted remote_compaction_v2", got)
	}
}
