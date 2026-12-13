package helps

import (
	"context"
	"net/http"
	"testing"
	"time"

	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

func resetPerAuthTransportCacheForTest(t *testing.T) {
	t.Helper()
	cache := &perAuthTransportCache
	cache.mu.Lock()
	for key, entry := range cache.entries {
		if entry.transport != nil {
			entry.transport.CloseIdleConnections()
		}
		delete(cache.entries, key)
	}
	cache.clock = 0
	cache.mu.Unlock()
}

func TestPerAuthPooledTransportIsCredentialScoped(t *testing.T) {
	resetPerAuthTransportCacheForTest(t)
	enabled := true
	maxIdle := 7
	pool := &cliproxyauth.ProxyConnectionPoolOverride{
		Enabled:             &enabled,
		IdleConnTimeout:     "45s",
		MaxIdleConnsPerHost: &maxIdle,
	}
	first, firstKey, pooled := perAuthPooledTransport(&cliproxyauth.Auth{ID: "auth-a", ProxyConnectionPool: pool}, "")
	if !pooled || first == nil || firstKey == "" {
		t.Fatalf("first transport not pooled: pooled=%v key=%q transport=%T", pooled, firstKey, first)
	}
	again, againKey, _ := perAuthPooledTransport(&cliproxyauth.Auth{ID: "auth-a", ProxyConnectionPool: pool.Clone()}, "")
	if again != first || againKey != firstKey {
		t.Fatal("same credential and settings should reuse the same transport")
	}
	other, otherKey, _ := perAuthPooledTransport(&cliproxyauth.Auth{ID: "auth-b", ProxyConnectionPool: pool.Clone()}, "")
	if other == nil || other == first || otherKey == firstKey {
		t.Fatal("different credentials must not share a transport")
	}
	transport, ok := first.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", first)
	}
	if transport.MaxIdleConnsPerHost != maxIdle || transport.IdleConnTimeout != 45*time.Second {
		t.Fatalf("settings = maxIdle:%d idle:%s", transport.MaxIdleConnsPerHost, transport.IdleConnTimeout)
	}
}

func TestPerAuthPooledTransportHonorsExplicitDisable(t *testing.T) {
	resetPerAuthTransportCacheForTest(t)
	disabled := false
	transport, key, pooled := perAuthPooledTransport(&cliproxyauth.Auth{
		ID:                  "auth-disabled",
		ProxyConnectionPool: &cliproxyauth.ProxyConnectionPoolOverride{Enabled: &disabled},
	}, "")
	if pooled || transport != nil || key != "" {
		t.Fatalf("disabled pool returned pooled=%v key=%q transport=%T", pooled, key, transport)
	}
}

func TestPerAuthPooledTransportDisablesKeepAliveForNonPositiveBounds(t *testing.T) {
	resetPerAuthTransportCacheForTest(t)
	enabled := true
	zero := 0
	roundTripper, _, pooled := perAuthPooledTransport(&cliproxyauth.Auth{
		ID: "auth-no-keepalive",
		ProxyConnectionPool: &cliproxyauth.ProxyConnectionPoolOverride{
			Enabled:             &enabled,
			MaxIdleConnsPerHost: &zero,
		},
	}, "")
	if !pooled || roundTripper == nil {
		t.Fatal("expected a transport")
	}
	transport, ok := roundTripper.(*http.Transport)
	if !ok || !transport.DisableKeepAlives {
		t.Fatalf("transport = %#v, want DisableKeepAlives", roundTripper)
	}
}

func TestNewProxyAwareHTTPClientUsesPerAuthPool(t *testing.T) {
	resetPerAuthTransportCacheForTest(t)
	enabled := true
	authA := &cliproxyauth.Auth{ID: "client-a", ProxyConnectionPool: &cliproxyauth.ProxyConnectionPoolOverride{Enabled: &enabled}}
	authB := &cliproxyauth.Auth{ID: "client-b", ProxyConnectionPool: &cliproxyauth.ProxyConnectionPoolOverride{Enabled: &enabled}}
	clientA := NewProxyAwareHTTPClient(context.Background(), nil, authA, 0)
	clientAAgain := NewProxyAwareHTTPClient(context.Background(), nil, authA, 0)
	clientB := NewProxyAwareHTTPClient(context.Background(), nil, authB, 0)
	if clientA.Transport == nil || clientB.Transport == nil {
		t.Fatal("expected pooled transports")
	}
	if clientA.Transport != clientAAgain.Transport {
		t.Fatal("same auth should reuse its transport")
	}
	if clientA.Transport == clientB.Transport {
		t.Fatal("different auths must not share a transport")
	}
}
