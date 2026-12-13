package executor

import (
	"net/http"
	"net/textproto"
	"sort"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/misc"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	"github.com/tidwall/gjson"
)

const codexRemoteCompactionV2Feature = cliproxyauth.CodexRemoteCompactionV2Feature

func codexApplyRoutingHintHeader(headers http.Header, auth *cliproxyauth.Auth, body []byte) {
	if headers == nil || auth == nil || codexIsAPIKeyAuth(auth) {
		return
	}
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if model == "" {
		return
	}
	hint := "model=" + model
	if tier := strings.TrimSpace(gjson.GetBytes(body, "service_tier").String()); tier != "" {
		hint += ";tier=" + tier
	}
	codexSetSingleHeaderValue(headers, codexHeaderRoutingHint, hint)
}

func codexRemoteCompactionV2Enabled(auth *cliproxyauth.Auth, cfg *config.Config, requestHeaders ...http.Header) bool {
	for _, headers := range requestHeaders {
		if value := trimHeaderValue(headers, codexPinnedBetaFeaturesHeader); value != "" {
			return codexBetaFeaturesContain(value, codexRemoteCompactionV2Feature)
		}
	}
	if value := codexAuthHeaderValue(auth, codexPinnedBetaFeaturesHeader); value != "" {
		return codexBetaFeaturesContain(value, codexRemoteCompactionV2Feature)
	}
	_, configured := codexHeaderDefaults(cfg, auth)
	return codexBetaFeaturesContain(configured, codexRemoteCompactionV2Feature)
}

func codexBetaFeaturesContain(value string, feature string) bool {
	for _, candidate := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if strings.EqualFold(candidate, feature) {
			return true
		}
	}
	return false
}

func applyCodexHeaders(r *http.Request, auth *cliproxyauth.Auth, token string, stream bool, cfg *config.Config) {
	requestKind := codexFinalUpstreamResponses
	if r != nil && r.URL != nil {
		requestKind = codexFinalUpstreamRequestKindForURL(r.URL.String())
	}
	applyCodexHeadersForRequestKind(r, auth, token, stream, cfg, requestKind)
}

func applyCodexHeadersForRequestKind(r *http.Request, auth *cliproxyauth.Auth, token string, stream bool, cfg *config.Config, requestKind codexFinalUpstreamRequestKind) {
	applyCodexHeadersForRequestKindWithGinHeaders(r, auth, token, stream, cfg, requestKind, codexGinHeadersFromContext(r.Context()))
}

// applyCodexHeadersForRequestKindWithGinHeaders follows the community forwarding
// policy. Client headers are request-scoped; they never update the credential.
func applyCodexHeadersForRequestKindWithGinHeaders(r *http.Request, auth *cliproxyauth.Auth, token string, stream bool, cfg *config.Config, requestKind codexFinalUpstreamRequestKind, ginHeaders http.Header) http.Header {
	headers := r.Header
	headers.Set("Content-Type", "application/json")
	if authorization := codexAuthorizationHeaderValue(auth, token); authorization != "" {
		headers.Set("Authorization", authorization)
	} else {
		headers.Del("Authorization")
	}
	if headerValueCaseInsensitive(headers, "X-Codex-Beta-Features") == "" {
		if value := headerValueCaseInsensitive(ginHeaders, "X-Codex-Beta-Features"); value != "" {
			codexSetSingleHeaderValue(headers, "X-Codex-Beta-Features", value)
		}
	}
	for _, key := range []string{"Version", "X-Codex-Turn-Metadata", "X-Codex-Turn-State", "X-Client-Request-Id", "X-Codex-Window-Id", "Thread-Id", "Session-Id", codexWireHeaderOpenAIInternalCodexResponsesLite} {
		misc.EnsureHeader(headers, ginHeaders, key, "")
	}
	ensureMultiValueHeader(headers, ginHeaders, "X-Codex-Exclude")
	ensureMultiValueHeader(headers, ginHeaders, "X-Codex-Exclude-Stream-Fields")
	userAgent, _ := codexHeaderDefaults(cfg, auth)
	ensureHeaderWithConfigPrecedence(headers, ginHeaders, "User-Agent", userAgent, codexUserAgent)
	if stream {
		headers.Set("Accept", "text/event-stream")
	} else {
		headers.Set("Accept", "application/json")
	}
	headers.Set("Connection", "Keep-Alive")
	if originator := strings.TrimSpace(ginHeaders.Get("Originator")); originator != "" {
		headers.Set("Originator", originator)
	} else if !codexIsAPIKeyAuth(auth) {
		headers.Set("Originator", codexOriginator)
	}
	if accountID := codexAccountID(auth, codexIsAPIKeyAuth(auth)); accountID != "" {
		headers.Set("Chatgpt-Account-Id", accountID)
	}
	codexApplyCustomHeadersFromAuth(r, auth)
	if codexIsAgentIdentityAuth(auth) {
		if authorization := codexAuthorizationHeaderValue(auth, token); authorization != "" {
			headers.Set("Authorization", authorization)
		}
	}
	return ginHeaders
}

func codexRequestRemoteCompactionV2Enabled(headers ...http.Header) bool {
	for _, header := range headers {
		if value := trimHeaderValue(header, codexPinnedBetaFeaturesHeader); value != "" {
			return codexBetaFeaturesContain(value, codexRemoteCompactionV2Feature)
		}
	}
	return false
}

func codexApplyRequestScopedRemoteCompactionV2(headers http.Header, enabled bool) {
	if headers == nil || !enabled {
		return
	}
	value := trimHeaderValue(headers, codexPinnedBetaFeaturesHeader)
	if codexBetaFeaturesContain(value, codexRemoteCompactionV2Feature) {
		return
	}
	if value == "" {
		codexSetSingleHeaderValue(headers, codexPinnedBetaFeaturesHeader, codexRemoteCompactionV2Feature)
		return
	}
	codexSetSingleHeaderValue(headers, codexPinnedBetaFeaturesHeader, value+","+codexRemoteCompactionV2Feature)
}

func codexAuthorizationHeaderValue(auth *cliproxyauth.Auth, credential string) string {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return ""
	}
	if codexIsAgentIdentityAuth(auth) {
		if strings.HasPrefix(strings.ToLower(credential), "agentassertion ") {
			return credential
		}
		return "AgentAssertion " + credential
	}
	if strings.HasPrefix(strings.ToLower(credential), "bearer ") {
		return credential
	}
	return "Bearer " + credential
}

// trimHeaderValue returns the TrimSpace'd value for a header key without
// panicking on a nil http.Header. Having this helper avoids the
// `if h != nil { strings.TrimSpace(h.Get(k)) }` pattern repeated across the
// Codex request preparation code.
func trimHeaderValue(h http.Header, key string) string {
	if h == nil {
		return ""
	}
	return strings.TrimSpace(codexHeaderGet(h, key))
}

func codexApplyResponsesLiteHeader(headers http.Header, baseModel string, auth *cliproxyauth.Auth) {
	if headers == nil {
		return
	}
	capabilities, ok := codexClientModelCapabilitiesForAuth(auth, baseModel)
	if ok && capabilities.UseResponsesLite {
		headers.Set(codexWireHeaderOpenAIInternalCodexResponsesLite, "true")
		return
	}
	headers.Del(codexWireHeaderOpenAIInternalCodexResponsesLite)
}

func codexSetHeaderCasePreserved(headers http.Header, key string, value string) {
	if headers == nil {
		return
	}
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" || value == "" {
		return
	}
	for existingKey := range headers {
		if strings.EqualFold(existingKey, key) {
			if existingKey == key {
				continue
			}
			delete(headers, existingKey)
		}
	}
	codexSetSingleHeaderValue(headers, key, value)
}

// ensureMultiValueHeader copies all non-empty values for key from source into
// target under the canonical header name, preserving repeated header lines.
func ensureMultiValueHeader(target http.Header, source http.Header, key string) {
	key = strings.TrimSpace(key)
	if target == nil || source == nil || key == "" {
		return
	}
	canonicalKey := textproto.CanonicalMIMEHeaderKey(key)
	matchingKeys := make([]string, 0, 1)
	for existingKey := range source {
		if strings.EqualFold(existingKey, key) {
			matchingKeys = append(matchingKeys, existingKey)
		}
	}
	if len(matchingKeys) == 0 {
		return
	}
	sort.Slice(matchingKeys, func(i, j int) bool {
		if matchingKeys[i] == matchingKeys[j] {
			return false
		}
		if matchingKeys[i] == canonicalKey {
			return true
		}
		if matchingKeys[j] == canonicalKey {
			return false
		}
		return matchingKeys[i] < matchingKeys[j]
	})
	values := make([]string, 0, len(source[matchingKeys[0]]))
	for _, existingKey := range matchingKeys {
		for _, raw := range source[existingKey] {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				values = append(values, trimmed)
			}
		}
	}
	if len(values) == 0 {
		return
	}
	for existingKey := range target {
		if strings.EqualFold(existingKey, key) {
			delete(target, existingKey)
		}
	}
	for _, value := range values {
		target.Add(canonicalKey, value)
	}
}

func codexAccountID(auth *cliproxyauth.Auth, apiKeyAuth bool) string {
	if apiKeyAuth || auth == nil || auth.Metadata == nil {
		return ""
	}
	accountID, ok := auth.Metadata["account_id"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(accountID)
}

func codexParseBoolLike(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return false, false
		}
		parsed, err := strconv.ParseBool(trimmed)
		if err != nil {
			return false, false
		}
		return parsed, true
	default:
		return false, false
	}
}
