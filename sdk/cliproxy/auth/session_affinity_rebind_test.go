package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

func TestSessionAffinityRebindOnQuotaPreservesTransientBinding(t *testing.T) {
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: &RoundRobinSelector{},
		TTL:      time.Hour,
		RebindOn: SessionAffinityRebindOnQuota,
	})
	defer selector.Stop()

	now := time.Now()
	authA := &Auth{
		ID:       "auth-a",
		Provider: "test",
		Status:   StatusActive,
		ModelStates: map[string]*ModelState{
			"model": {
				Status:         StatusError,
				Unavailable:    true,
				NextRetryAfter: now.Add(time.Minute),
				LastError:      &Error{Code: "upstream_error", Message: "temporary", HTTPStatus: http.StatusServiceUnavailable},
			},
		},
	}
	authB := &Auth{ID: "auth-b", Provider: "test", Status: StatusActive}
	cacheKey := sessionAffinityCacheKey("test", "header:session-1", nil)
	selector.cache.Set(cacheKey, authA.ID)

	picked, err := selector.Pick(context.Background(), "test", "model", cliproxyexecutor.Options{
		Headers: http.Header{"X-Session-Id": []string{"session-1"}},
	}, []*Auth{authA, authB})
	if err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	if picked == nil || picked.ID != authB.ID {
		t.Fatalf("picked = %+v, want auth-b", picked)
	}
	if bound, ok := selector.cache.Get(cacheKey); !ok || bound != authA.ID {
		t.Fatalf("binding = %q ok=%v, want auth-a", bound, ok)
	}
}

func TestSessionAffinityRebindOnQuotaMovesBindingForQuotaFailure(t *testing.T) {
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: &RoundRobinSelector{},
		TTL:      time.Hour,
		RebindOn: SessionAffinityRebindOnQuota,
	})
	defer selector.Stop()

	now := time.Now()
	authA := &Auth{
		ID:       "auth-a",
		Provider: "test",
		Status:   StatusActive,
		ModelStates: map[string]*ModelState{
			"model": {
				Status:         StatusError,
				Unavailable:    true,
				NextRetryAfter: now.Add(time.Minute),
				Quota:          QuotaState{Exceeded: true, Reason: "quota", NextRecoverAt: now.Add(time.Minute)},
				LastError:      &Error{Code: "rate_limited", Message: "quota", HTTPStatus: http.StatusTooManyRequests},
			},
		},
	}
	authB := &Auth{ID: "auth-b", Provider: "test", Status: StatusActive}
	cacheKey := sessionAffinityCacheKey("test", "header:session-2", nil)
	selector.cache.Set(cacheKey, authA.ID)

	picked, err := selector.Pick(context.Background(), "test", "model", cliproxyexecutor.Options{
		Headers: http.Header{"X-Session-Id": []string{"session-2"}},
	}, []*Auth{authA, authB})
	if err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	if picked == nil || picked.ID != authB.ID {
		t.Fatalf("picked = %+v, want auth-b", picked)
	}
	if bound, ok := selector.cache.Get(cacheKey); !ok || bound != authB.ID {
		t.Fatalf("binding = %q ok=%v, want auth-b", bound, ok)
	}
}

func TestSessionAffinityRebindOnNeverRefusesTransientFailover(t *testing.T) {
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: &RoundRobinSelector{},
		TTL:      time.Hour,
		RebindOn: SessionAffinityRebindOnNever,
	})
	defer selector.Stop()

	now := time.Now()
	authA := &Auth{
		ID:       "auth-a",
		Provider: "test",
		Status:   StatusActive,
		ModelStates: map[string]*ModelState{
			"model": {
				Status:         StatusError,
				Unavailable:    true,
				NextRetryAfter: now.Add(time.Minute),
				LastError:      &Error{Code: "upstream_error", Message: "temporary", HTTPStatus: http.StatusServiceUnavailable},
			},
		},
	}
	authB := &Auth{ID: "auth-b", Provider: "test", Status: StatusActive}
	cacheKey := sessionAffinityCacheKey("test", "header:session-never", nil)
	selector.cache.Set(cacheKey, authA.ID)

	picked, err := selector.Pick(context.Background(), "test", "model", cliproxyexecutor.Options{
		Headers: http.Header{"X-Session-Id": []string{"session-never"}},
	}, []*Auth{authA, authB})
	if picked != nil {
		t.Fatalf("picked = %+v, want refusal", picked)
	}
	var authErr *Error
	if !errors.As(err, &authErr) || authErr.Code != "session_auth_retry" || authErr.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want session_auth_retry 503", err)
	}
	if bound, ok := selector.cache.Get(cacheKey); !ok || bound != authA.ID {
		t.Fatalf("binding = %q ok=%v, want auth-a", bound, ok)
	}
	selector.InvalidateAuth(authA.ID)
	if bound, ok := selector.cache.Get(cacheKey); !ok || bound != authA.ID {
		t.Fatalf("never mode binding was invalidated: %q ok=%v", bound, ok)
	}
}

func TestSessionAffinityRebindOnNeverRefusesQuotaFailover(t *testing.T) {
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: &RoundRobinSelector{},
		TTL:      time.Hour,
		RebindOn: SessionAffinityRebindOnNever,
	})
	defer selector.Stop()

	now := time.Now()
	authA := &Auth{
		ID:       "auth-a",
		Provider: "test",
		Status:   StatusActive,
		ModelStates: map[string]*ModelState{
			"model": {
				Status:         StatusError,
				Unavailable:    true,
				NextRetryAfter: now.Add(time.Minute),
				Quota:          QuotaState{Exceeded: true, Reason: "quota", NextRecoverAt: now.Add(time.Minute)},
				LastError:      &Error{Code: "rate_limited", Message: "quota", HTTPStatus: http.StatusTooManyRequests},
			},
		},
	}
	authB := &Auth{ID: "auth-b", Provider: "test", Status: StatusActive}
	cacheKey := sessionAffinityCacheKey("test", "header:session-never-quota", nil)
	selector.cache.Set(cacheKey, authA.ID)

	picked, err := selector.Pick(context.Background(), "test", "model", cliproxyexecutor.Options{
		Headers: http.Header{"X-Session-Id": []string{"session-never-quota"}},
	}, []*Auth{authA, authB})
	if picked != nil {
		t.Fatalf("picked = %+v, want refusal", picked)
	}
	var authErr *Error
	if !errors.As(err, &authErr) || authErr.Code != "session_auth_unavailable" || authErr.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("err = %v, want session_auth_unavailable 429", err)
	}
	if bound, ok := selector.cache.Get(cacheKey); !ok || bound != authA.ID {
		t.Fatalf("binding = %q ok=%v, want auth-a", bound, ok)
	}
}

func TestManagerSessionAffinityNeverDoesNotFailOver(t *testing.T) {
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: &RoundRobinSelector{},
		TTL:      time.Hour,
		RebindOn: SessionAffinityRebindOnNever,
	})
	defer selector.Stop()
	manager := NewManager(nil, selector, nil)
	executor := &authFallbackExecutor{
		id: "test",
		executeErrors: map[string]error{
			"auth-a": &Error{Code: "upstream_error", Message: "temporary", HTTPStatus: http.StatusServiceUnavailable},
		},
	}
	manager.RegisterExecutor(executor)

	model := "never-model"
	authA := &Auth{ID: "auth-a", Provider: "test", Status: StatusActive}
	authB := &Auth{ID: "auth-b", Provider: "test", Status: StatusActive}
	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(authA.ID, "test", []*registry.ModelInfo{{ID: model}})
	modelRegistry.RegisterClient(authB.ID, "test", []*registry.ModelInfo{{ID: model}})
	t.Cleanup(func() {
		modelRegistry.UnregisterClient(authA.ID)
		modelRegistry.UnregisterClient(authB.ID)
	})
	if _, errRegister := manager.Register(context.Background(), authA); errRegister != nil {
		t.Fatalf("register auth-a: %v", errRegister)
	}
	if _, errRegister := manager.Register(context.Background(), authB); errRegister != nil {
		t.Fatalf("register auth-b: %v", errRegister)
	}
	cacheKey := sessionAffinityCacheKey("test", "header:never-exec", nil)
	selector.cache.Set(cacheKey, authA.ID)

	_, errExecute := manager.Execute(context.Background(), []string{"test"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{
		Headers: http.Header{"X-Session-Id": []string{"never-exec"}},
	})
	var authErr *Error
	if !errors.As(errExecute, &authErr) || authErr.Code != "session_auth_retry" {
		t.Fatalf("execute error = %v, want session_auth_retry", errExecute)
	}
	calls := executor.ExecuteCalls()
	if len(calls) != 1 || calls[0] != authA.ID {
		t.Fatalf("execute calls = %v, want only auth-a", calls)
	}
}
