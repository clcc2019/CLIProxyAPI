package executor

import (
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

const codexPinnedBetaFeaturesHeader = "X-Codex-Beta-Features"

func codexApplyCustomHeadersFromAuth(req *http.Request, auth *cliproxyauth.Auth) bool {
	if req == nil || auth == nil || len(auth.Attributes) == 0 {
		return false
	}
	attrs := auth.Attributes
	if pinned, _ := auth.Metadata[cliproxyauth.AuthFileCodexClientProfilePinnedKey].(bool); pinned {
		attrs = make(map[string]string, len(auth.Attributes))
		for key, value := range auth.Attributes {
			name, custom := strings.CutPrefix(key, "header:")
			if custom {
				switch strings.ToLower(strings.TrimSpace(name)) {
				case "user-agent", "originator", "version", "x-codex-beta-features", "x-codex-installation-id", "x-openai-subagent", "x-oai-attestation", "traceparent", "tracestate", "x-openai-internal-codex-residency", "x-openai-fedramp", "x-responsesapi-include-timing-metrics":
					continue
				}
			}
			attrs[key] = value
		}
	}
	util.ApplyCustomHeadersFromAttrs(req, attrs)
	return true
}

func codexAuthHeaderValue(auth *cliproxyauth.Auth, name string) string {
	name = strings.TrimSpace(name)
	if auth == nil || name == "" {
		return ""
	}
	if len(auth.Attributes) > 0 {
		for key, value := range auth.Attributes {
			headerName, ok := strings.CutPrefix(key, "header:")
			if !ok {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(headerName), name) && strings.TrimSpace(value) != "" {
				value = strings.TrimSpace(value)
				if value != "" {
					return value
				}
			}
		}
	}
	if len(auth.Metadata) == 0 {
		return ""
	}
	value := codexMetadataHeaderValue(auth.Metadata, name)
	return value
}

func codexMetadataHeaderValue(metadata map[string]any, name string) string {
	if len(metadata) == 0 {
		return ""
	}
	raw, ok := metadata["headers"]
	if !ok || raw == nil {
		return ""
	}
	switch headers := raw.(type) {
	case map[string]any:
		for key, value := range headers {
			if !strings.EqualFold(strings.TrimSpace(key), name) {
				continue
			}
			if typed, ok := value.(string); ok {
				return strings.TrimSpace(typed)
			}
		}
	case map[string]string:
		for key, value := range headers {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}
