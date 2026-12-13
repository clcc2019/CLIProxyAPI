package auth

import (
	"context"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	"testing"
	"time"
)

func TestCooldownSurvivesOlderDispatchAndFileRefresh(t *testing.T) {
	for _, authWide := range []bool{false, true} {
		t.Run(map[bool]string{false: "model", true: "auth"}[authWide], func(t *testing.T) {
			ctx := context.Background()
			m := NewManager(nil, nil, nil)
			if _, err := m.Register(ctx, &Auth{ID: "sequenced", Provider: "gemini", Status: StatusActive}); err != nil {
				t.Fatal(err)
			}
			old := m.withExecutionSeq(ctx)
			m.withExecutionSeq(ctx)
			failure := Result{AuthID: "sequenced", Model: "gemini-test", AuthScoped: authWide, Error: &Error{HTTPStatus: 503, Message: "temporary"}}
			m.MarkResult(ctx, failure)
			m.MarkResult(old, Result{AuthID: "sequenced", Model: "gemini-test", Success: true})
			a := m.auths["sequenced"]
			if !a.ModelStates["gemini-test"].NextRetryAfter.After(time.Now()) {
				t.Fatal("old success cleared newer cooldown")
			}
			refreshed := &Auth{ID: a.ID, Provider: a.Provider, Status: StatusActive}
			preserveRuntimeState(a, refreshed)
			if !refreshed.ModelStates["gemini-test"].NextRetryAfter.Equal(a.ModelStates["gemini-test"].NextRetryAfter) {
				t.Fatal("file refresh lost model cooldown")
			}
			if authWide && !refreshed.NextRetryAfter.Equal(a.NextRetryAfter) {
				t.Fatal("file refresh lost auth cooldown")
			}
			fresh := m.withExecutionSeq(ctx)
			m.MarkResult(fresh, Result{AuthID: a.ID, Model: "gemini-test", Success: true})
			if !a.ModelStates["gemini-test"].NextRetryAfter.IsZero() {
				t.Fatal("new dispatch could not clear cooldown")
			}
		})
	}
}

func TestTruncatedStreamDoesNotCoolCredentialOrRetry(t *testing.T) {
	m := NewManager(nil, nil, nil)
	ctx := context.Background()
	if _, err := m.Register(ctx, &Auth{ID: "truncated", Provider: "gemini", Status: StatusActive}); err != nil {
		t.Fatal(err)
	}
	err := &Error{Code: ErrorCodeStreamTruncated, HTTPStatus: 502, Message: "upstream stream interrupted"}
	m.MarkResult(ctx, Result{AuthID: "truncated", Model: "gemini-test", Error: err})
	if a := m.auths["truncated"]; a.Unavailable || len(a.ModelStates) > 0 {
		t.Fatalf("credential cooled: %+v", a)
	}
	if !isRequestInvalidError(err) || !shouldSkipCredentialCooldown(err) {
		t.Fatal("truncation must stop failover without cooldown")
	}
}

func TestZeroOutputErrorDoesNotCoolCredential(t *testing.T) {
	err := &Error{Code: ErrorCodeZeroOutput, HTTPStatus: 502, Message: "upstream returned zero output", Retryable: true}
	if !shouldSkipCredentialCooldown(err) {
		t.Fatal("zero-output failure must not cool the credential")
	}
	if isRequestInvalidError(err) {
		t.Fatal("zero-output failure should remain eligible for credential failover")
	}
}

func TestTruncatedStreamNeverRetriesAcceptedGeneration(t *testing.T) {
	for _, bootstrap := range []bool{false, true} {
		t.Run(map[bool]string{false: "dispatch", true: "bootstrap"}[bootstrap], func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			m.SetRetryConfig(3, 0, 0)
			e := &authFallbackExecutor{id: "gemini"}
			m.RegisterExecutor(e)
			model := "truncation-backport-model"
			auths := registerFallbackTestAuths(t, m, "gemini", model, "aa-truncation-backport", "bb-truncation-backport")
			failures := map[string]error{}
			for _, a := range auths {
				failures[a.ID] = &Error{Code: ErrorCodeStreamTruncated, HTTPStatus: 502, Message: "upstream interrupted"}
			}
			if bootstrap {
				e.streamFirstErrors = failures
			} else {
				e.streamErrors = failures
			}
			stream, err := m.ExecuteStream(context.Background(), []string{"gemini"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{})
			if err == nil {
				for chunk := range stream.Chunks {
					if chunk.Err != nil {
						err = chunk.Err
					}
				}
			}
			if err == nil {
				t.Fatal("expected stream failure")
			}
			if calls := e.StreamCalls(); len(calls) != 1 {
				t.Fatalf("accepted generation retried: %v", calls)
			}
			for _, a := range auths {
				if current := m.auths[a.ID]; current.Unavailable || len(current.ModelStates) > 0 {
					t.Fatalf("credential cooled: %+v", current)
				}
			}
		})
	}
}

type backportDelayedStreamExecutor struct {
	authFallbackExecutor
	chunks chan cliproxyexecutor.StreamChunk
}

func (e *backportDelayedStreamExecutor) ExecuteStream(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return &cliproxyexecutor.StreamResult{Chunks: e.chunks}, nil
}

func TestStreamingCompletionRetainsDispatchSequence(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "wrapped", true: "direct"}[direct], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			m := NewManager(nil, nil, nil)
			e := &backportDelayedStreamExecutor{authFallbackExecutor: authFallbackExecutor{id: "gemini"}, chunks: make(chan cliproxyexecutor.StreamChunk, 1)}
			e.chunks <- cliproxyexecutor.StreamChunk{Payload: []byte(`{"text":"started"}`)}
			m.RegisterExecutor(e)
			model := "backport-stream-sequence"
			auths := registerFallbackTestAuths(t, m, "gemini", model, "backport-stream-sequence-auth")
			stream, err := m.ExecuteStream(ctx, []string{"gemini"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{DirectStream: direct})
			if err != nil {
				t.Fatal(err)
			}
			m.MarkResult(ctx, Result{AuthID: auths[0].ID, Model: model, Error: &Error{HTTPStatus: 429, Message: "quota exhausted"}})
			close(e.chunks)
			for _, chunk := range stream.Buffered {
				if stream.Observe != nil {
					stream.Observe(chunk)
				}
			}
			for chunk := range stream.Chunks {
				if chunk.Err != nil {
					t.Fatal(chunk.Err)
				}
				if stream.Observe != nil {
					stream.Observe(chunk)
				}
			}
			if stream.Finalize != nil {
				stream.Finalize(true)
			}
			m.mu.RLock()
			defer m.mu.RUnlock()
			if state := m.auths[auths[0].ID].ModelStates[model]; state == nil || !state.NextRetryAfter.After(time.Now()) {
				t.Fatal("stream completion cleared cooldown from a newer result")
			}
		})
	}
}
