package config

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/bcrypt"
)

// SanitizeProxyPool normalizes proxy-pool settings and removes duplicate proxy URLs.
func (cfg *Config) SanitizeProxyPool() {
	if cfg == nil {
		return
	}
	cfg.ProxyPool.StateStore = strings.ToLower(strings.TrimSpace(cfg.ProxyPool.StateStore))
	if cfg.ProxyPool.StateStore == "" {
		cfg.ProxyPool.StateStore = "redis"
	}
	if cfg.ProxyPool.ProxyFailureThreshold < 0 {
		cfg.ProxyPool.ProxyFailureThreshold = 0
	}
	cfg.ProxyPool.ProxyFailureCooldown = strings.TrimSpace(cfg.ProxyPool.ProxyFailureCooldown)
	if len(cfg.ProxyPool.Proxies) > 0 {
		seen := make(map[string]struct{}, len(cfg.ProxyPool.Proxies))
		out := make([]string, 0, len(cfg.ProxyPool.Proxies))
		for _, proxyURL := range cfg.ProxyPool.Proxies {
			proxyURL = strings.TrimSpace(proxyURL)
			if proxyURL == "" {
				continue
			}
			if _, ok := seen[proxyURL]; ok {
				continue
			}
			seen[proxyURL] = struct{}{}
			out = append(out, proxyURL)
		}
		cfg.ProxyPool.Proxies = out
	}
	if len(cfg.ProxyPool.Proxies) == 0 {
		cfg.ProxyPool.Enabled = false
	}
}

// SanitizePayloadRules validates raw JSON payload rule params and drops invalid rules.
func (cfg *Config) SanitizePayloadRules() {
	if cfg == nil {
		return
	}
	cfg.Payload.DefaultRaw = sanitizePayloadRawRules(cfg.Payload.DefaultRaw, "default-raw")
	cfg.Payload.OverrideRaw = sanitizePayloadRawRules(cfg.Payload.OverrideRaw, "override-raw")
	cfg.Payload.Replace = sanitizePayloadReplaceRules(cfg.Payload.Replace)
}

func sanitizePayloadReplaceRules(rules []PayloadReplaceRule) []PayloadReplaceRule {
	if len(rules) == 0 {
		return rules
	}
	out := make([]PayloadReplaceRule, 0, len(rules))
	for index := range rules {
		rule := rules[index]
		rule.Target.Role = strings.ToLower(strings.TrimSpace(rule.Target.Role))
		for i := range rule.Target.Paths {
			rule.Target.Paths[i] = strings.TrimSpace(rule.Target.Paths[i])
		}
		replacements := make([]PayloadReplacement, 0, len(rule.Replacements))
		for replacementIndex, replacement := range rule.Replacements {
			pattern, _, isRegex, ok := replacement.Resolve()
			if !ok {
				log.WithFields(log.Fields{
					"section":           "replace",
					"rule_index":        index + 1,
					"replacement_index": replacementIndex + 1,
				}).Warn("payload replacement dropped: invalid entry")
				continue
			}
			if isRegex {
				if _, errCompile := regexp.Compile(pattern); errCompile != nil {
					log.WithFields(log.Fields{
						"section":           "replace",
						"rule_index":        index + 1,
						"replacement_index": replacementIndex + 1,
					}).Warn("payload replacement dropped: invalid RE2 pattern")
					continue
				}
			}
			replacements = append(replacements, replacement)
		}
		rule.Replacements = replacements
		if errValidate := rule.Validate(); errValidate != nil {
			log.WithFields(log.Fields{
				"section":    "replace",
				"rule_index": index + 1,
			}).WithError(errValidate).Warn("payload replacement rule dropped")
			continue
		}
		out = append(out, rule)
	}
	return out
}

func sanitizePayloadRawRules(rules []PayloadRule, section string) []PayloadRule {
	if len(rules) == 0 {
		return rules
	}
	out := make([]PayloadRule, 0, len(rules))
	for i := range rules {
		rule := rules[i]
		if len(rule.Params) == 0 {
			continue
		}
		invalid := false
		for path, value := range rule.Params {
			raw, ok := payloadRawString(value)
			if !ok {
				continue
			}
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 || !json.Valid(trimmed) {
				log.WithFields(log.Fields{
					"section":    section,
					"rule_index": i + 1,
					"param":      path,
				}).Warn("payload rule dropped: invalid raw JSON")
				invalid = true
				break
			}
		}
		if invalid {
			continue
		}
		out = append(out, rule)
	}
	return out
}

func payloadRawString(value any) ([]byte, bool) {
	switch typed := value.(type) {
	case string:
		return []byte(typed), true
	case []byte:
		return typed, true
	default:
		return nil, false
	}
}

// SanitizeCodexHeaderDefaults trims surrounding whitespace from the
// configured Codex header fallback values.
func (cfg *Config) SanitizeCodexHeaderDefaults() {
	if cfg == nil {
		return
	}
	cfg.CodexHeaderDefaults.UserAgent = strings.TrimSpace(cfg.CodexHeaderDefaults.UserAgent)
	cfg.CodexHeaderDefaults.BetaFeatures = strings.TrimSpace(cfg.CodexHeaderDefaults.BetaFeatures)
}

// SanitizeClaudeHeaderDefaults trims surrounding whitespace from the
// configured Claude fingerprint baseline values.
func (cfg *Config) SanitizeClaudeHeaderDefaults() {
	if cfg == nil {
		return
	}
	cfg.ClaudeHeaderDefaults.UserAgent = strings.TrimSpace(cfg.ClaudeHeaderDefaults.UserAgent)
	cfg.ClaudeHeaderDefaults.PackageVersion = strings.TrimSpace(cfg.ClaudeHeaderDefaults.PackageVersion)
	cfg.ClaudeHeaderDefaults.RuntimeVersion = strings.TrimSpace(cfg.ClaudeHeaderDefaults.RuntimeVersion)
	cfg.ClaudeHeaderDefaults.OS = strings.TrimSpace(cfg.ClaudeHeaderDefaults.OS)
	cfg.ClaudeHeaderDefaults.Arch = strings.TrimSpace(cfg.ClaudeHeaderDefaults.Arch)
	cfg.ClaudeHeaderDefaults.Timeout = strings.TrimSpace(cfg.ClaudeHeaderDefaults.Timeout)
}

// SanitizeOAuthModelAlias normalizes and deduplicates global OAuth model name aliases.
// It trims whitespace, normalizes channel keys to lower-case, drops empty entries,
// allows multiple aliases per upstream name, and ensures aliases are unique within each channel.
// A Codex entry may use the same upstream and client-visible name when it has a
// reasoning-effort map; this represents an effort-only rewrite rather than a rename.
func (cfg *Config) SanitizeOAuthModelAlias() {
	if cfg == nil || len(cfg.OAuthModelAlias) == 0 {
		return
	}
	out := make(map[string][]OAuthModelAlias, len(cfg.OAuthModelAlias))
	for rawChannel, aliases := range cfg.OAuthModelAlias {
		channel := strings.ToLower(strings.TrimSpace(rawChannel))
		if channel == "" || len(aliases) == 0 {
			continue
		}
		seenAlias := make(map[string]struct{}, len(aliases))
		clean := make([]OAuthModelAlias, 0, len(aliases))
		for _, entry := range aliases {
			name := strings.TrimSpace(entry.Name)
			alias := strings.TrimSpace(entry.Alias)
			if name == "" || alias == "" {
				continue
			}
			reasoningEffort := sanitizeOAuthModelAliasReasoningEffort(entry.ReasoningEffort)
			effortOnly := strings.EqualFold(name, alias)
			if effortOnly && (channel != "codex" || len(reasoningEffort) == 0) {
				continue
			}
			aliasKey := strings.ToLower(alias)
			if _, ok := seenAlias[aliasKey]; ok {
				continue
			}
			seenAlias[aliasKey] = struct{}{}
			clean = append(clean, OAuthModelAlias{
				Name:            name,
				Alias:           alias,
				Fork:            entry.Fork && !effortOnly,
				ReasoningEffort: reasoningEffort,
			})
		}
		if len(clean) > 0 {
			out[channel] = clean
		}
	}
	cfg.OAuthModelAlias = out
}

func sanitizeOAuthModelAliasReasoningEffort(efforts map[string]string) map[string]string {
	if len(efforts) == 0 {
		return nil
	}

	keys := make([]string, 0, len(efforts))
	for source := range efforts {
		keys = append(keys, source)
	}
	sort.Strings(keys)

	out := make(map[string]string, len(efforts))
	for _, rawSource := range keys {
		source := strings.ToLower(strings.TrimSpace(rawSource))
		target := strings.ToLower(strings.TrimSpace(efforts[rawSource]))
		if source == "" || target == "" {
			continue
		}
		if _, exists := out[source]; exists {
			continue
		}
		out[source] = target
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SanitizeOpenAICompatibility removes OpenAI-compatibility provider entries that are
// not actionable, specifically those missing a BaseURL. It trims whitespace before
// evaluation and preserves the relative order of remaining entries.
func (cfg *Config) SanitizeOpenAICompatibility() {
	if cfg == nil || len(cfg.OpenAICompatibility) == 0 {
		return
	}
	out := make([]OpenAICompatibility, 0, len(cfg.OpenAICompatibility))
	for i := range cfg.OpenAICompatibility {
		e := cfg.OpenAICompatibility[i]
		e.Name = strings.TrimSpace(e.Name)
		e.Prefix = normalizeModelPrefix(e.Prefix)
		e.BaseURL = strings.TrimSpace(e.BaseURL)
		e.Headers = NormalizeHeaders(e.Headers)
		e.Models = normalizeOpenAICompatibilityModels(e.Models)
		for j := range e.APIKeyEntries {
			keyEntry := &e.APIKeyEntries[j]
			keyEntry.APIKey = strings.TrimSpace(keyEntry.APIKey)
			keyEntry.ProxyURL = strings.TrimSpace(keyEntry.ProxyURL)
			keyEntry.Models = normalizeOpenAICompatibilityModels(keyEntry.Models)
		}
		if e.BaseURL == "" {
			// Skip providers with no base-url; treated as removed
			continue
		}
		out = append(out, e)
	}
	cfg.OpenAICompatibility = out
}

// normalizeOpenAICompatibilityModels trims model names and aliases while
// preserving the configured model order.
func normalizeOpenAICompatibilityModels(models []OpenAICompatibilityModel) []OpenAICompatibilityModel {
	if models == nil {
		return nil
	}
	out := make([]OpenAICompatibilityModel, 0, len(models))
	for i := range models {
		model := models[i]
		model.Name = strings.TrimSpace(model.Name)
		model.Alias = strings.TrimSpace(model.Alias)
		if model.Name == "" && model.Alias == "" {
			continue
		}
		out = append(out, model)
	}
	return out
}

// SanitizeCodexKeys removes Codex API key entries missing a BaseURL.
// It trims whitespace and preserves order for remaining entries.
func (cfg *Config) SanitizeCodexKeys() {
	if cfg == nil || len(cfg.CodexKey) == 0 {
		return
	}
	out := make([]CodexKey, 0, len(cfg.CodexKey))
	for i := range cfg.CodexKey {
		e := cfg.CodexKey[i]
		e.Prefix = normalizeModelPrefix(e.Prefix)
		e.BaseURL = strings.TrimSpace(e.BaseURL)
		e.Headers = NormalizeHeaders(e.Headers)
		e.ExcludedModels = NormalizeExcludedModels(e.ExcludedModels)
		if e.BaseURL == "" {
			continue
		}
		out = append(out, e)
	}
	cfg.CodexKey = out
}

// SanitizeClaudeKeys normalizes headers for Claude credentials.
func (cfg *Config) SanitizeClaudeKeys() {
	if cfg == nil || len(cfg.ClaudeKey) == 0 {
		return
	}
	for i := range cfg.ClaudeKey {
		entry := &cfg.ClaudeKey[i]
		entry.Prefix = normalizeModelPrefix(entry.Prefix)
		entry.Headers = NormalizeHeaders(entry.Headers)
		entry.ExcludedModels = NormalizeExcludedModels(entry.ExcludedModels)
	}
}

// SanitizeGeminiKeys normalizes and deduplicates Gemini API key credentials.
func (cfg *Config) SanitizeGeminiKeys() {
	if cfg == nil {
		return
	}
	cfg.GeminiKey = sanitizeGeminiKeyEntries(cfg.GeminiKey)
}

// SanitizeInteractionsKeys normalizes and deduplicates native Interactions API keys.
func (cfg *Config) SanitizeInteractionsKeys() {
	if cfg == nil {
		return
	}
	cfg.InteractionsKey = sanitizeGeminiKeyEntries(cfg.InteractionsKey)
}

func sanitizeGeminiKeyEntries(entries []GeminiKey) []GeminiKey {
	seen := make(map[string]struct{}, len(entries))
	out := entries[:0]
	for _, entry := range entries {
		entry.APIKey = strings.TrimSpace(entry.APIKey)
		if entry.APIKey == "" {
			continue
		}
		entry.Prefix = normalizeModelPrefix(entry.Prefix)
		entry.BaseURL = strings.TrimSpace(entry.BaseURL)
		entry.ProxyURL = strings.TrimSpace(entry.ProxyURL)
		entry.Headers = NormalizeHeaders(entry.Headers)
		entry.ExcludedModels = NormalizeExcludedModels(entry.ExcludedModels)
		key := entry.APIKey + "|" + entry.BaseURL
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, entry)
	}
	return out
}

func normalizeModelPrefix(prefix string) string {
	trimmed := strings.TrimSpace(prefix)
	trimmed = strings.Trim(trimmed, "/")
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "/") {
		return ""
	}
	return trimmed
}

// looksLikeBcrypt returns true if the provided string appears to be a bcrypt hash.
func looksLikeBcrypt(s string) bool {
	return len(s) > 4 && (s[:4] == "$2a$" || s[:4] == "$2b$" || s[:4] == "$2y$")
}

// NormalizeHeaders trims header keys and values and removes empty pairs.
func NormalizeHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	clean := make(map[string]string, len(headers))
	for k, v := range headers {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || val == "" {
			continue
		}
		clean[key] = val
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}

// NormalizeExcludedModels trims, lowercases, and deduplicates model exclusion patterns.
func NormalizeExcludedModels(models []string) []string {
	return NormalizeModelPatternList(models)
}

// NormalizeOAuthExcludedModels cleans provider -> excluded models mappings by normalizing provider keys
// and applying model exclusion normalization to each entry.
func NormalizeOAuthExcludedModels(entries map[string][]string) map[string][]string {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string][]string, len(entries))
	for provider, models := range entries {
		key := strings.ToLower(strings.TrimSpace(provider))
		if key == "" {
			continue
		}
		normalized := NormalizeExcludedModels(models)
		if len(normalized) == 0 {
			continue
		}
		out[key] = normalized
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// hashSecret hashes the given secret using bcrypt.
func hashSecret(secret string) (string, error) {
	// Use default cost for simplicity.
	hashedBytes, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hashedBytes), nil
}
