package helps

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

// IsVertexOpenAPIModel reports whether model targets a non-Google Vertex
// publisher served by the endpoints/openapi route.
func IsVertexOpenAPIModel(model string) bool {
	baseModel := strings.TrimSpace(thinking.ParseSuffix(model).ModelName)
	if baseModel == "" {
		return false
	}
	if publisher, modelID, ok := cutVertexPublisherResource(baseModel); ok {
		return !strings.EqualFold(publisher, "google") && !strings.Contains(modelID, "/")
	}
	publisher, modelID, ok := strings.Cut(baseModel, "/")
	publisher = strings.TrimSpace(publisher)
	modelID = strings.TrimSpace(modelID)
	if !ok || publisher == "" || modelID == "" || strings.Contains(modelID, "/") {
		return false
	}
	switch strings.ToLower(publisher) {
	case "google", "models", "publishers":
		return false
	default:
		return true
	}
}

// NormalizeVertexOpenAPIModel converts a Vertex publisher resource into the
// publisher/model form expected by endpoints/openapi while preserving suffixes.
func NormalizeVertexOpenAPIModel(model string) string {
	parsed := thinking.ParseSuffix(strings.TrimSpace(model))
	base := strings.TrimSpace(parsed.ModelName)
	if base == "" {
		return ""
	}
	if publisher, modelID, ok := cutVertexPublisherResource(base); ok {
		base = strings.ToLower(publisher) + "/" + modelID
	} else if lower := strings.ToLower(base); strings.HasPrefix(lower, "models/") {
		base = "google/" + strings.TrimSpace(base[len("models/"):])
	} else if publisher, modelID, ok := strings.Cut(base, "/"); ok {
		base = strings.TrimSpace(publisher) + "/" + strings.TrimSpace(modelID)
	} else {
		base = "google/" + base
	}
	if parsed.HasSuffix {
		return fmt.Sprintf("%s(%s)", base, parsed.RawSuffix)
	}
	return base
}

func cutVertexPublisherResource(model string) (publisher, modelID string, ok bool) {
	if !strings.HasPrefix(strings.ToLower(model), "publishers/") {
		return "", "", false
	}
	rest := strings.TrimSpace(model[len("publishers/"):])
	publisher, tail, found := strings.Cut(rest, "/")
	if !found || !strings.HasPrefix(strings.ToLower(tail), "models/") {
		return "", "", false
	}
	modelID = strings.TrimSpace(tail[len("models/"):])
	return strings.TrimSpace(publisher), modelID, publisher != "" && modelID != ""
}

// ShouldExecuteVertexOpenAPIForRequest resolves per-model and per-credential
// endpoint selection, then falls back to publisher-based auto-detection.
func ShouldExecuteVertexOpenAPIForRequest(cfg *config.Config, auth *cliproxyauth.Auth, model string, opts cliproxyexecutor.Options) bool {
	model = strings.TrimSpace(model)
	baseModel := strings.TrimSpace(thinking.ParseSuffix(model).ModelName)
	if strings.Contains(strings.ToLower(baseModel), "imagen") {
		return false
	}
	requestedModel := strings.TrimSpace(PayloadRequestedModel(opts, ""))
	if requestedModel == "" {
		requestedModel = strings.TrimSpace(VertexAuthPrefixStrippedModel(model, auth))
	}
	if entry := ResolveVertexCompatConfig(cfg, auth); entry != nil {
		for i := range entry.Models {
			configured := entry.Models[i]
			if configured.OpenAPI == nil {
				continue
			}
			if vertexModelRuleMatches(configured.Name, configured.Alias, model, requestedModel) {
				return *configured.OpenAPI
			}
		}
	}
	if setting, explicit := vertexOpenAPIExplicitSetting(auth); explicit {
		return setting
	}
	if entry := ResolveVertexCompatConfig(cfg, auth); entry != nil && entry.OpenAPI != nil {
		return *entry.OpenAPI
	}
	return IsVertexOpenAPIModel(model)
}

// ResolveVertexCompatConfig finds the vertex-api-key entry belonging to auth.
func ResolveVertexCompatConfig(cfg *config.Config, auth *cliproxyauth.Auth) *config.VertexCompatKey {
	if cfg == nil || auth == nil {
		return nil
	}
	key, base := "", ""
	if auth.Attributes != nil {
		key = strings.TrimSpace(auth.Attributes["api_key"])
		base = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range cfg.VertexCompatAPIKey {
		entry := &cfg.VertexCompatAPIKey[i]
		if key != "" && strings.EqualFold(strings.TrimSpace(entry.APIKey), key) {
			if base == "" || strings.EqualFold(strings.TrimSpace(entry.BaseURL), base) {
				return entry
			}
		}
		if key == "" && base != "" && strings.EqualFold(strings.TrimSpace(entry.BaseURL), base) {
			return entry
		}
	}
	return nil
}

func vertexModelRuleMatches(name, alias, model, requestedModel string) bool {
	base := func(value string) string {
		return strings.TrimSpace(thinking.ParseSuffix(strings.TrimSpace(value)).ModelName)
	}
	match := func(value, rule string) bool {
		value, rule = strings.TrimSpace(value), strings.TrimSpace(rule)
		return value != "" && rule != "" && (strings.EqualFold(value, rule) || strings.EqualFold(base(value), base(rule)))
	}
	return match(model, name) || match(model, alias) || match(requestedModel, name) || match(requestedModel, alias)
}

// VertexAuthPrefixStrippedModel removes the credential prefix from a model name.
func VertexAuthPrefixStrippedModel(model string, auth *cliproxyauth.Auth) string {
	if auth == nil {
		return strings.TrimSpace(model)
	}
	prefix := strings.Trim(strings.TrimSpace(auth.Prefix), "/")
	if prefix == "" && auth.Attributes != nil {
		prefix = strings.Trim(strings.TrimSpace(auth.Attributes["prefix"]), "/")
	}
	name := strings.TrimSpace(model)
	if prefix != "" && strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)+"/") {
		return strings.TrimSpace(name[len(prefix)+1:])
	}
	return name
}

func vertexOpenAPIExplicitSetting(auth *cliproxyauth.Auth) (bool, bool) {
	if auth == nil {
		return false, false
	}
	if auth.Attributes != nil {
		if value, ok := parseVertexOpenAPIBool(auth.Attributes["openapi"]); ok {
			return value, true
		}
	}
	if auth.Metadata != nil {
		for _, key := range []string{"openapi", "vertex_openapi", "vertex-openapi"} {
			if value, ok := parseVertexOpenAPIBool(auth.Metadata[key]); ok {
				return value, true
			}
		}
	}
	return false, false
}

func parseVertexOpenAPIBool(raw any) (bool, bool) {
	switch value := raw.(type) {
	case bool:
		return value, true
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	}
	return false, false
}

// VertexExplicitOpenAPILocation returns a location explicitly configured for auth.
func VertexExplicitOpenAPILocation(cfg *config.Config, auth *cliproxyauth.Auth) string {
	if entry := ResolveVertexCompatConfig(cfg, auth); entry != nil {
		if location := strings.TrimSpace(entry.OpenAPILocation); location != "" {
			return location
		}
	}
	if auth != nil {
		if auth.Attributes != nil {
			if location := strings.TrimSpace(auth.Attributes["openapi_location"]); location != "" {
				return location
			}
		}
		if auth.Metadata != nil {
			for _, key := range []string{"openapi_location", "openapi-location"} {
				if location, ok := auth.Metadata[key].(string); ok && strings.TrimSpace(location) != "" {
					return strings.TrimSpace(location)
				}
			}
		}
	}
	return ""
}

// VertexOpenAPILocation resolves the effective OpenAPI region.
func VertexOpenAPILocation(auth *cliproxyauth.Auth, defaultLocation string) string {
	if auth != nil && auth.Metadata != nil {
		if location, ok := auth.Metadata["location"].(string); ok && strings.TrimSpace(location) != "" {
			return strings.TrimSpace(location)
		}
	}
	if location := strings.TrimSpace(defaultLocation); location != "" {
		return location
	}
	return "global"
}

// VertexAuthBaseURL extracts a custom base URL from a Vertex credential.
func VertexAuthBaseURL(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	if auth.Attributes != nil {
		if value := strings.TrimSpace(auth.Attributes["base_url"]); value != "" {
			return value
		}
	}
	if auth.Metadata != nil {
		for _, key := range []string{"base_url", "base-url"} {
			if value, ok := auth.Metadata[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

// VertexAuthProjectID extracts the configured project identifier.
func VertexAuthProjectID(auth *cliproxyauth.Auth) string {
	if auth == nil || auth.Metadata == nil {
		return ""
	}
	for _, key := range []string{"project_id", "project"} {
		if value, ok := auth.Metadata[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// VertexOpenAPIHostBaseURL returns the regional, REP, or global Vertex host.
func VertexOpenAPIHostBaseURL(location string) string {
	location = strings.TrimSpace(location)
	switch {
	case location == "", strings.EqualFold(location, "global"):
		return "https://aiplatform.googleapis.com"
	case strings.EqualFold(location, "us"), strings.EqualFold(location, "eu"):
		return fmt.Sprintf("https://aiplatform.%s.rep.googleapis.com", strings.ToLower(location))
	default:
		return fmt.Sprintf("https://%s-aiplatform.googleapis.com", location)
	}
}

// VertexServiceAccountOpenAPIBaseURL builds a service-account endpoints/openapi URL.
func VertexServiceAccountOpenAPIBaseURL(baseURL, version, projectID, location string) string {
	explicitLocation := strings.TrimSpace(location)
	location = explicitLocation
	if location == "" {
		location = "global"
	}
	if strings.TrimSpace(version) == "" {
		version = "v1"
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = VertexOpenAPIHostBaseURL(location)
	}
	if strings.HasSuffix(base, "/endpoints/openapi") {
		return rewriteVertexOpenAPILocation(strings.TrimSuffix(base, "/endpoints/openapi"), explicitLocation) + "/endpoints/openapi"
	}
	if index := strings.Index(base, "/publishers/"); index >= 0 {
		return rewriteVertexOpenAPILocation(base[:index], explicitLocation) + "/endpoints/openapi"
	}
	if strings.Contains(base, "/projects/") && strings.Contains(base, "/locations/") {
		return rewriteVertexOpenAPILocation(base, explicitLocation) + "/endpoints/openapi"
	}
	if !vertexOpenAPIHasVersionSegment(base) {
		base += "/" + version
	}
	built := fmt.Sprintf("%s/projects/%s/locations/%s/endpoints/openapi", base, strings.TrimSpace(projectID), location)
	return rewriteVertexOpenAPILocation(built, explicitLocation)
}

// VertexAPIKeyOpenAPIBaseURL builds a third-party endpoints/openapi URL.
func VertexAPIKeyOpenAPIBaseURL(baseURL, version, projectID, location string) string {
	if strings.TrimSpace(version) == "" {
		version = "v1"
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ""
	}
	location = strings.TrimSpace(location)
	if strings.HasSuffix(base, "/endpoints/openapi") {
		return rewriteVertexOpenAPILocation(strings.TrimSuffix(base, "/endpoints/openapi"), location) + "/endpoints/openapi"
	}
	if index := strings.Index(base, "/publishers/"); index >= 0 {
		return rewriteVertexOpenAPILocation(base[:index], location) + "/endpoints/openapi"
	}
	if strings.Contains(base, "/projects/") && strings.Contains(base, "/locations/") {
		return rewriteVertexOpenAPILocation(base, location) + "/endpoints/openapi"
	}
	if strings.TrimSpace(projectID) != "" {
		return VertexServiceAccountOpenAPIBaseURL(base, version, projectID, location)
	}
	if !vertexOpenAPIHasVersionSegment(base) {
		base += "/" + version
	}
	return rewriteVertexOpenAPILocation(base, location) + "/endpoints/openapi"
}

func rewriteVertexOpenAPILocation(base, location string) string {
	location = strings.TrimSpace(location)
	if location == "" {
		return base
	}
	rewritten := base
	const marker = "/locations/"
	if index := strings.Index(rewritten, marker); index >= 0 {
		start := index + len(marker)
		end := len(rewritten)
		if slash := strings.IndexByte(rewritten[start:], '/'); slash >= 0 {
			end = start + slash
		}
		rewritten = rewritten[:start] + location + rewritten[end:]
	}
	if parsed, err := url.Parse(rewritten); err == nil && IsGoogleVertexHost(rewritten) {
		if target, errTarget := url.Parse(VertexOpenAPIHostBaseURL(location)); errTarget == nil {
			parsed.Scheme = target.Scheme
			parsed.Host = target.Host
			return parsed.String()
		}
	}
	return rewritten
}

// IsGoogleVertexHost reports whether baseURL targets a Google Vertex host.
func IsGoogleVertexHost(baseURL string) bool {
	if strings.TrimSpace(baseURL) == "" {
		return false
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "aiplatform.googleapis.com" || strings.HasSuffix(host, "-aiplatform.googleapis.com") || strings.Contains(host, ".rep.googleapis.com") && strings.HasPrefix(host, "aiplatform.")
}

func vertexOpenAPIHasVersionSegment(base string) bool {
	if strings.Contains(base, "/v1/") || strings.Contains(base, "/v1beta1/") {
		return true
	}
	segment := base[strings.LastIndexByte(base, '/')+1:]
	if len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	hasDigit := false
	for i := 1; i < len(segment); i++ {
		switch char := segment[i]; {
		case char >= '0' && char <= '9':
			hasDigit = true
		case char == '_' || char == '-' || char >= 'a' && char <= 'z':
		default:
			return false
		}
	}
	return hasDigit
}
