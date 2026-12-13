package config

// ProxyConnectionPoolConfig configures credential-isolated upstream connection
// reuse for an API-key entry. Writing the block opts the credential in; only an
// explicit enabled:false disables it.
type ProxyConnectionPoolConfig struct {
	Enabled             *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	IdleConnTimeout     string `yaml:"idle-conn-timeout,omitempty" json:"idle-conn-timeout,omitempty"`
	MaxIdleConnsPerHost *int   `yaml:"max-idle-conns-per-host,omitempty" json:"max-idle-conns-per-host,omitempty"`
}

// Clone returns an independent snapshot.
func (c *ProxyConnectionPoolConfig) Clone() *ProxyConnectionPoolConfig {
	if c == nil {
		return nil
	}
	out := &ProxyConnectionPoolConfig{IdleConnTimeout: c.IdleConnTimeout}
	if c.Enabled != nil {
		enabled := *c.Enabled
		out.Enabled = &enabled
	}
	if c.MaxIdleConnsPerHost != nil {
		maxIdle := *c.MaxIdleConnsPerHost
		out.MaxIdleConnsPerHost = &maxIdle
	}
	return out
}

// ResolveProxyConnectionPool merges a per-key override onto a provider group
// default. Nil fields inherit the group value.
func ResolveProxyConnectionPool(group, override *ProxyConnectionPoolConfig) *ProxyConnectionPoolConfig {
	if group == nil && override == nil {
		return nil
	}
	out := group.Clone()
	if out == nil {
		out = &ProxyConnectionPoolConfig{}
	}
	if override == nil {
		return out
	}
	if override.Enabled != nil {
		enabled := *override.Enabled
		out.Enabled = &enabled
	}
	if override.IdleConnTimeout != "" {
		out.IdleConnTimeout = override.IdleConnTimeout
	}
	if override.MaxIdleConnsPerHost != nil {
		maxIdle := *override.MaxIdleConnsPerHost
		out.MaxIdleConnsPerHost = &maxIdle
	}
	return out
}
