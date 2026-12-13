package helps

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/proxyutil"
	log "github.com/sirupsen/logrus"
)

const perAuthTransportCacheLimit = 512

type perAuthTransportCacheEntry struct {
	transport *http.Transport
	lastUsed  uint64
}

type perAuthTransportCacheState struct {
	mu      sync.Mutex
	clock   uint64
	entries map[string]perAuthTransportCacheEntry
}

var perAuthTransportCache perAuthTransportCacheState

type perAuthPoolSettings struct {
	idleTimeout      time.Duration
	maxIdlePerHost   int
	disableKeepAlive bool
}

func perAuthPooledTransport(auth *cliproxyauth.Auth, proxyURL string) (http.RoundTripper, string, bool) {
	if auth == nil || auth.ProxyConnectionPool == nil {
		return nil, "", false
	}
	override := auth.ProxyConnectionPool
	if override.Enabled != nil && !*override.Enabled {
		return nil, "", false
	}
	settings, ok := resolvePerAuthPoolSettings(override)
	if !ok {
		return nil, "", false
	}
	scope := perAuthPoolScope(auth)
	if scope == "" {
		return nil, "", false
	}
	cacheKey := scope + "|" + perAuthProxyCacheKey(proxyURL) + "|" + settings.cacheKey()
	return cachedPerAuthTransport(cacheKey, proxyURL, settings), cacheKey, true
}

func resolvePerAuthPoolSettings(override *cliproxyauth.ProxyConnectionPoolOverride) (perAuthPoolSettings, bool) {
	settings := perAuthPoolSettings{
		idleTimeout:    proxyutil.DefaultIdleConnTimeout,
		maxIdlePerHost: proxyutil.DefaultMaxIdleConnsPerHost,
	}
	if override.IdleConnTimeout != "" {
		parsed, errParse := time.ParseDuration(strings.TrimSpace(override.IdleConnTimeout))
		if errParse != nil {
			log.WithError(errParse).Warn("ignoring invalid per-auth connection-pool idle timeout")
			return perAuthPoolSettings{}, false
		}
		if parsed <= 0 {
			settings.disableKeepAlive = true
		} else {
			settings.idleTimeout = parsed
		}
	}
	if override.MaxIdleConnsPerHost != nil {
		settings.maxIdlePerHost = *override.MaxIdleConnsPerHost
		if settings.maxIdlePerHost <= 0 {
			settings.disableKeepAlive = true
		}
	}
	return settings, true
}

func (s perAuthPoolSettings) cacheKey() string {
	if s.disableKeepAlive {
		return "disabled"
	}
	return s.idleTimeout.String() + ":" + strconv.Itoa(s.maxIdlePerHost)
}

func cachedPerAuthTransport(key, proxyURL string, settings perAuthPoolSettings) *http.Transport {
	cache := &perAuthTransportCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.clock++
	if cache.entries == nil {
		cache.entries = make(map[string]perAuthTransportCacheEntry)
	}
	if entry, ok := cache.entries[key]; ok {
		entry.lastUsed = cache.clock
		cache.entries[key] = entry
		return entry.transport
	}

	transport := buildPerAuthPoolTransport(proxyURL, settings)
	if transport == nil {
		return nil
	}
	if len(cache.entries) >= perAuthTransportCacheLimit {
		oldestKey := ""
		oldestUse := ^uint64(0)
		for candidate, entry := range cache.entries {
			if entry.lastUsed < oldestUse {
				oldestKey = candidate
				oldestUse = entry.lastUsed
			}
		}
		if oldestKey != "" {
			if evicted, ok := cache.entries[oldestKey]; ok && evicted.transport != nil {
				evicted.transport.CloseIdleConnections()
			}
			delete(cache.entries, oldestKey)
		}
	}
	cache.entries[key] = perAuthTransportCacheEntry{transport: transport, lastUsed: cache.clock}
	return transport
}

func buildPerAuthPoolTransport(proxyURL string, settings perAuthPoolSettings) *http.Transport {
	var transport *http.Transport
	if strings.TrimSpace(proxyURL) != "" {
		built, _, errBuild := proxyutil.BuildHTTPTransport(proxyURL)
		if errBuild != nil {
			log.WithError(errBuild).Warn("ignoring per-auth connection pool for invalid proxy URL")
			return nil
		}
		transport = built
	}
	if transport == nil {
		if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
			transport = base.Clone()
		} else {
			transport = &http.Transport{}
		}
	}
	transport.MaxIdleConns = proxyutil.DefaultMaxIdleConns
	transport.MaxConnsPerHost = 0
	transport.ForceAttemptHTTP2 = true
	if settings.disableKeepAlive {
		transport.DisableKeepAlives = true
		transport.MaxIdleConns = 0
		transport.MaxIdleConnsPerHost = 0
		transport.IdleConnTimeout = -time.Second
		return transport
	}
	transport.DisableKeepAlives = false
	transport.MaxIdleConnsPerHost = settings.maxIdlePerHost
	transport.IdleConnTimeout = settings.idleTimeout
	return transport
}

func perAuthPoolScope(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	if id := strings.TrimSpace(auth.ID); id != "" {
		return "id:" + id
	}
	for _, candidate := range []struct {
		prefix string
		value  string
	}{
		{prefix: "key:", value: auth.Attributes["api_key"]},
		{prefix: "refresh:", value: metadataString(auth.Metadata, "refresh_token")},
		{prefix: "token:", value: metadataString(auth.Metadata, "access_token")},
		{prefix: "path:", value: auth.Attributes["path"]},
		{prefix: "source:", value: auth.Attributes["source"]},
	} {
		value := strings.TrimSpace(candidate.value)
		if value == "" {
			continue
		}
		digest := sha256.Sum256([]byte(value))
		return candidate.prefix + hex.EncodeToString(digest[:8])
	}
	return ""
}

func perAuthProxyCacheKey(proxyURL string) string {
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL == "" {
		return "inherit"
	}
	digest := sha256.Sum256([]byte(proxyURL))
	return "proxy:" + hex.EncodeToString(digest[:8])
}

func metadataString(metadata map[string]any, key string) string {
	if len(metadata) == 0 {
		return ""
	}
	value, _ := metadata[key].(string)
	return value
}
