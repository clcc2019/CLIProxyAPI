package synthesizer

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
)

func TestConfigSynthesizerCarriesCredentialConnectionPools(t *testing.T) {
	enabled := true
	groupMaxIdle := 10
	keyMaxIdle := 20
	synth := NewConfigSynthesizer()
	ctx := &SynthesisContext{
		Config: &config.Config{
			ClaudeKey: []config.ClaudeKey{{
				APIKey: "claude-key",
				ConnectionPool: &config.ProxyConnectionPoolConfig{
					Enabled:             &enabled,
					MaxIdleConnsPerHost: &keyMaxIdle,
				},
			}},
			OpenAICompatibility: []config.OpenAICompatibility{{
				Name:    "compat",
				BaseURL: "https://example.com",
				ConnectionPool: &config.ProxyConnectionPoolConfig{
					Enabled:             &enabled,
					MaxIdleConnsPerHost: &groupMaxIdle,
				},
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{{
					APIKey: "compat-key",
					ConnectionPool: &config.ProxyConnectionPoolConfig{
						MaxIdleConnsPerHost: &keyMaxIdle,
					},
				}},
			}},
		},
		Now:         time.Now(),
		IDGenerator: NewStableIDGenerator(),
	}

	auths, err := synth.Synthesize(ctx)
	if err != nil {
		t.Fatalf("Synthesize() error = %v", err)
	}
	if len(auths) != 2 {
		t.Fatalf("auths = %d, want 2", len(auths))
	}
	for _, auth := range auths {
		if auth.ProxyConnectionPool == nil || auth.ProxyConnectionPool.Enabled == nil || !*auth.ProxyConnectionPool.Enabled {
			t.Fatalf("%s connection pool = %+v", auth.Provider, auth.ProxyConnectionPool)
		}
		if auth.ProxyConnectionPool.MaxIdleConnsPerHost == nil || *auth.ProxyConnectionPool.MaxIdleConnsPerHost != keyMaxIdle {
			t.Fatalf("%s max idle = %+v, want %d", auth.Provider, auth.ProxyConnectionPool.MaxIdleConnsPerHost, keyMaxIdle)
		}
	}
}
