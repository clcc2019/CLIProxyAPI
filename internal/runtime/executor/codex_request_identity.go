package executor

import (
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/misc"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

// Defaults from the community request executor; independent of the proxy host.
const codexUserAgent = misc.CodexCLIUserAgent
const codexOriginator = misc.CodexCLIOriginator

func codexIsAPIKeyAuth(auth *cliproxyauth.Auth) bool {
	if auth == nil || auth.Attributes == nil {
		return false
	}
	if codexIsAgentIdentityAuth(auth) {
		return false
	}
	apiKey := strings.TrimSpace(auth.Attributes["api_key"])
	if apiKey == "" {
		return false
	}
	if authKind := codexAuthKindHint(auth); authKind != "" {
		switch authKind {
		case "apikey", "api_key":
			return true
		case "oauth", "chatgpt", "chatgpt_auth_tokens", "agent_identity":
			return false
		}
	}
	if accessToken := strings.TrimSpace(metadataString(auth.Metadata, "access_token", "accessToken")); accessToken != "" && (apiKey == accessToken || codexMetadataHasOAuthIdentity(auth.Metadata)) {
		return false
	}
	return true
}

func codexAuthKindHint(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	if auth.Attributes != nil {
		if authKind := codexAuthKind(auth.Attributes["auth_kind"]); authKind != "" {
			return authKind
		}
	}
	return codexAuthKind(metadataString(auth.Metadata, "auth_kind", "authKind", "auth_mode", "authMode"))
}

func codexAuthKind(authKind string) string {
	authKind = strings.TrimSpace(authKind)
	if authKind == "" {
		return ""
	}
	switch {
	case strings.EqualFold(authKind, "apikey"):
		return "apikey"
	case strings.EqualFold(authKind, "api_key"):
		return "api_key"
	case strings.EqualFold(authKind, "oauth"), strings.EqualFold(authKind, "access_token"), strings.EqualFold(authKind, "accessToken"):
		return "oauth"
	case strings.EqualFold(authKind, "chatgpt"):
		return "chatgpt"
	case strings.EqualFold(authKind, "chatgpt_auth_tokens"):
		return "chatgpt_auth_tokens"
	case strings.EqualFold(authKind, "agent_identity"), strings.EqualFold(authKind, "agentIdentity"):
		return "agent_identity"
	default:
		return strings.ToLower(authKind)
	}
}

func codexMetadataHasOAuthIdentity(metadata map[string]any) bool {
	return metadataString(
		metadata,
		"account_id",
		"accountId",
		"chatgpt_account_id",
		"chatgptAccountId",
		"email",
		"id_token",
		"idToken",
		"refresh_token",
		"refreshToken",
	) != ""
}

func codexSetSessionIdentityHeaders(target http.Header, sessionID string, threadID string, requestID string) {
	if target == nil {
		return
	}
	// codex-rs accepts legacy underscore spellings on input, but emits only
	// the standard hyphenated session headers. Drop any inbound legacy values
	// here so the upstream request has the same observable header shape.
	target.Del(codexHeaderSessionID)
	target.Del(codexHeaderThreadID)
	if requestID != "" {
		codexSetTripleSingleHeaderValues(
			target,
			codexHeaderOfficialSessionID, sessionID,
			codexHeaderOfficialThreadID, threadID,
			"X-Client-Request-Id", requestID,
		)
		return
	}
	codexSetPairedSingleHeaderValues(target, codexHeaderOfficialSessionID, sessionID, codexHeaderOfficialThreadID, threadID)
}

// codexSessionIdentityHeaderValue and codexThreadIdentityHeaderValue accept
// historical inbound aliases, but prefer the wire spelling emitted by
// codex-rs. Use them after request preparation so internal follow-on state
// (window IDs, cache keys, and metadata) does not depend on removed legacy
// headers.
func codexSessionIdentityHeaderValue(headers http.Header) string {
	for _, key := range []string{codexHeaderOfficialSessionID, codexHeaderSessionID, "session_id", "X-Session-ID"} {
		if value := strings.TrimSpace(codexHeaderGet(headers, key)); value != "" {
			return value
		}
	}
	return ""
}

func codexThreadIdentityHeaderValue(headers http.Header) string {
	for _, key := range []string{codexHeaderOfficialThreadID, codexHeaderThreadID, "X-Thread-ID"} {
		if value := strings.TrimSpace(codexHeaderGet(headers, key)); value != "" {
			return value
		}
	}
	return ""
}

func firstNonEmptyHeaderValue(target http.Header, source http.Header, key string) string {
	if target != nil {
		if value := strings.TrimSpace(codexHeaderGet(target, key)); value != "" {
			return value
		}
	}
	if source != nil {
		if value := strings.TrimSpace(codexHeaderGet(source, key)); value != "" {
			return value
		}
	}
	return ""
}
