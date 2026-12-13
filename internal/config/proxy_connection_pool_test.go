package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProxyConnectionPoolConfigInheritance(t *testing.T) {
	raw := []byte(`
openai-compatibility:
  - name: test
    base-url: https://example.com
    connection-pool:
      enabled: true
      idle-conn-timeout: 5m
      max-idle-conns-per-host: 10
    api-key-entries:
      - api-key: key-a
        connection-pool:
          max-idle-conns-per-host: 20
      - api-key: key-b
        connection-pool:
          enabled: false
`)
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal() error = %v", err)
	}
	group := cfg.OpenAICompatibility[0].ConnectionPool
	resolvedA := ResolveProxyConnectionPool(group, cfg.OpenAICompatibility[0].APIKeyEntries[0].ConnectionPool)
	if resolvedA == nil || resolvedA.Enabled == nil || !*resolvedA.Enabled || resolvedA.IdleConnTimeout != "5m" || resolvedA.MaxIdleConnsPerHost == nil || *resolvedA.MaxIdleConnsPerHost != 20 {
		t.Fatalf("resolved key-a = %+v", resolvedA)
	}
	resolvedB := ResolveProxyConnectionPool(group, cfg.OpenAICompatibility[0].APIKeyEntries[1].ConnectionPool)
	if resolvedB == nil || resolvedB.Enabled == nil || *resolvedB.Enabled || resolvedB.IdleConnTimeout != "5m" {
		t.Fatalf("resolved key-b = %+v", resolvedB)
	}
	if group.MaxIdleConnsPerHost == nil || *group.MaxIdleConnsPerHost != 10 {
		t.Fatalf("group config was mutated: %+v", group)
	}
}

func TestProxyConnectionPoolConfigCloneIsIndependent(t *testing.T) {
	enabled := true
	maxIdle := 3
	source := &ProxyConnectionPoolConfig{Enabled: &enabled, IdleConnTimeout: "1m", MaxIdleConnsPerHost: &maxIdle}
	clone := source.Clone()
	*clone.Enabled = false
	*clone.MaxIdleConnsPerHost = 9
	if !*source.Enabled || *source.MaxIdleConnsPerHost != 3 {
		t.Fatalf("source changed through clone: %+v", source)
	}
}
