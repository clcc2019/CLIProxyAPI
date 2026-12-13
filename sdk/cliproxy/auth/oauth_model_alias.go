package auth

import (
	"encoding/json"
	"sort"
	"strings"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

const oauthModelAliasesAttributeKey = "model_aliases"

type modelAliasEntry interface {
	GetName() string
	GetAlias() string
}

type oauthModelAliasTable struct {
	// reverse maps channel -> alias (lower) -> upstream routing rule.
	reverse map[string]map[string]oauthModelAliasRule
}

type oauthModelAliasRule struct {
	upstreamModel   string
	reasoningEffort map[string]string
}

func compileOAuthModelAliasTable(aliases map[string][]internalconfig.OAuthModelAlias) *oauthModelAliasTable {
	if len(aliases) == 0 {
		return &oauthModelAliasTable{}
	}
	out := &oauthModelAliasTable{
		reverse: make(map[string]map[string]oauthModelAliasRule, len(aliases)),
	}
	for rawChannel, entries := range aliases {
		channel := strings.ToLower(strings.TrimSpace(rawChannel))
		if channel == "" || len(entries) == 0 {
			continue
		}
		if rev := compileOAuthModelAliasRules(channel, entries); len(rev) > 0 {
			out.reverse[channel] = rev
		}
	}
	if len(out.reverse) == 0 {
		out.reverse = nil
	}
	return out
}

func (m *Manager) lookupSharedOAuthModelAliasRule(requestedModel string) (oauthModelAliasRule, thinking.SuffixResult, string, bool) {
	if m == nil || strings.TrimSpace(requestedModel) == "" {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, "", false
	}
	raw := m.oauthModelAlias.Load()
	table, _ := raw.(*oauthModelAliasTable)
	if table == nil || len(table.reverse) == 0 {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, "", false
	}

	channels := make([]string, 0, len(table.reverse))
	for channel := range table.reverse {
		channels = append(channels, channel)
	}
	sort.Strings(channels)

	var (
		selectedRule     oauthModelAliasRule
		selectedSuffix   thinking.SuffixResult
		selectedChannel  string
		selectedResolved string
		found            bool
	)
	for _, channel := range channels {
		rule, requestResult, ok := lookupOAuthModelAliasRules(table.reverse[channel], requestedModel)
		if !ok {
			continue
		}
		resolved := resolveOAuthModelAliasRule(&Auth{Provider: channel}, rule, requestResult)
		if strings.TrimSpace(resolved) == "" {
			continue
		}
		if found && !strings.EqualFold(strings.TrimSpace(selectedResolved), strings.TrimSpace(resolved)) {
			return oauthModelAliasRule{}, thinking.SuffixResult{}, "", false
		}
		if !found {
			selectedRule = rule
			selectedSuffix = requestResult
			selectedChannel = channel
			selectedResolved = resolved
			found = true
		}
	}
	if !found {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, "", false
	}
	return selectedRule, selectedSuffix, selectedChannel, true
}

func (m *Manager) resolveSharedOAuthModelAlias(requestedModel string) (string, bool) {
	rule, requestResult, channel, ok := m.lookupSharedOAuthModelAliasRule(requestedModel)
	if !ok {
		return "", false
	}
	resolved := resolveOAuthModelAliasRule(&Auth{Provider: channel}, rule, requestResult)
	if strings.TrimSpace(resolved) == "" {
		return "", false
	}
	return resolved, true
}

func inheritsSharedAuthModelAlias(auth *Auth) bool {
	if auth == nil {
		return false
	}
	if isOpenAICompatAPIKeyAuth(auth) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") && isAPIKeyAuth(auth)
}

func (m *Manager) applySharedAuthModelAlias(auth *Auth, requestedModel string) string {
	if !inheritsSharedAuthModelAlias(auth) {
		return requestedModel
	}
	if resolved, ok := m.resolveSharedOAuthModelAlias(requestedModel); ok {
		return resolved
	}
	return requestedModel
}

func compileOAuthModelAliasRules(channel string, entries []internalconfig.OAuthModelAlias) map[string]oauthModelAliasRule {
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel == "" || len(entries) == 0 {
		return nil
	}
	rev := make(map[string]oauthModelAliasRule, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		alias := strings.TrimSpace(entry.Alias)
		if name == "" || alias == "" {
			continue
		}
		reasoningEffort := cloneOAuthModelAliasReasoningEffort(entry.ReasoningEffort)
		if strings.EqualFold(name, alias) && (channel != "codex" || len(reasoningEffort) == 0) {
			continue
		}
		aliasKey := strings.ToLower(alias)
		if _, exists := rev[aliasKey]; exists {
			continue
		}
		rev[aliasKey] = oauthModelAliasRule{
			upstreamModel:   name,
			reasoningEffort: reasoningEffort,
		}
	}
	if len(rev) == 0 {
		return nil
	}
	return rev
}

func cloneOAuthModelAliasReasoningEffort(efforts map[string]string) map[string]string {
	if len(efforts) == 0 {
		return nil
	}
	out := make(map[string]string, len(efforts))
	for rawSource, rawTarget := range efforts {
		source := strings.ToLower(strings.TrimSpace(rawSource))
		target := strings.ToLower(strings.TrimSpace(rawTarget))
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

func (r oauthModelAliasRule) targetReasoningEffort(source string) string {
	source = strings.ToLower(strings.TrimSpace(source))
	if source != "" {
		return strings.TrimSpace(r.reasoningEffort[source])
	}
	return strings.TrimSpace(r.reasoningEffort["default"])
}

// SetOAuthModelAlias updates the OAuth model name alias table used during execution.
// The alias is applied per-auth channel to resolve the upstream model name while keeping the
// client-visible model name unchanged for translation/response formatting.
func (m *Manager) SetOAuthModelAlias(aliases map[string][]internalconfig.OAuthModelAlias) {
	if m == nil {
		return
	}
	table := compileOAuthModelAliasTable(aliases)
	// atomic.Value requires non-nil store values.
	if table == nil {
		table = &oauthModelAliasTable{}
	}
	m.oauthModelAlias.Store(table)
	m.clearRouteAwareCaches()
}

// SetOAuthModelAliasesAttribute stores sanitized per-auth model aliases on an
// auth record. Per-auth aliases take precedence over channel-level aliases.
func SetOAuthModelAliasesAttribute(auth *Auth, aliases []internalconfig.OAuthModelAlias) {
	if auth == nil {
		return
	}
	aliases = normalizeOAuthModelAliases(aliases)
	if len(aliases) == 0 {
		if auth.Attributes != nil {
			delete(auth.Attributes, oauthModelAliasesAttributeKey)
		}
		return
	}
	data, errMarshal := json.Marshal(aliases)
	if errMarshal != nil {
		return
	}
	if auth.Attributes == nil {
		auth.Attributes = make(map[string]string)
	}
	auth.Attributes[oauthModelAliasesAttributeKey] = string(data)
}

// OAuthModelAliasesFromAttributes returns per-auth OAuth model aliases stored
// in the auth attribute bag. Both name and alias are required.
func OAuthModelAliasesFromAttributes(attributes map[string]string) []internalconfig.OAuthModelAlias {
	if len(attributes) == 0 {
		return nil
	}
	raw := strings.TrimSpace(attributes[oauthModelAliasesAttributeKey])
	if raw == "" {
		return nil
	}
	var aliases []internalconfig.OAuthModelAlias
	if errUnmarshal := json.Unmarshal([]byte(raw), &aliases); errUnmarshal != nil {
		return nil
	}
	return normalizeOAuthModelAliases(aliases)
}

func normalizeOAuthModelAliases(aliases []internalconfig.OAuthModelAlias) []internalconfig.OAuthModelAlias {
	if len(aliases) == 0 {
		return nil
	}
	out := make([]internalconfig.OAuthModelAlias, 0, len(aliases))
	seen := make(map[string]struct{}, len(aliases))
	for _, entry := range aliases {
		entry.Name = strings.TrimSpace(entry.Name)
		entry.Alias = strings.TrimSpace(entry.Alias)
		entry.ReasoningEffort = cloneOAuthModelAliasReasoningEffort(entry.ReasoningEffort)
		if entry.Name == "" || entry.Alias == "" {
			continue
		}
		if strings.EqualFold(entry.Name, entry.Alias) {
			if len(entry.ReasoningEffort) == 0 {
				continue
			}
			entry.Fork = false
		}
		key := strings.ToLower(entry.Alias)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func oauthModelAliasesForAuth(auth *Auth) []internalconfig.OAuthModelAlias {
	if auth == nil {
		return nil
	}
	if aliases := OAuthModelAliasesFromAttributes(auth.Attributes); len(aliases) > 0 {
		return aliases
	}
	return oauthModelAliasesFromMetadata(auth.Metadata)
}

func oauthModelAliasesFromMetadata(metadata map[string]any) []internalconfig.OAuthModelAlias {
	if len(metadata) == 0 {
		return nil
	}
	raw, ok := metadata[oauthModelAliasesAttributeKey]
	if !ok {
		raw, ok = metadata["model-aliases"]
	}
	if !ok || raw == nil {
		return nil
	}
	return decodeOAuthModelAliases(raw)
}

type authFileModelAlias struct {
	Name                     string            `json:"name"`
	Alias                    string            `json:"alias"`
	Fork                     bool              `json:"fork"`
	ReasoningEffort          map[string]string `json:"reasoning_effort"`
	ReasoningEffortLegacy    map[string]string `json:"reasoning-effort"`
	ReasoningEffortCamelCase map[string]string `json:"reasoningEffort"`
}

func decodeOAuthModelAliases(raw any) []internalconfig.OAuthModelAlias {
	if raw == nil {
		return nil
	}
	data, errMarshal := json.Marshal(raw)
	if errMarshal != nil {
		return nil
	}
	var decoded []authFileModelAlias
	if errUnmarshal := json.Unmarshal(data, &decoded); errUnmarshal != nil {
		return nil
	}
	aliases := make([]internalconfig.OAuthModelAlias, 0, len(decoded))
	for _, entry := range decoded {
		effort := entry.ReasoningEffort
		if len(effort) == 0 {
			effort = entry.ReasoningEffortLegacy
		}
		if len(effort) == 0 {
			effort = entry.ReasoningEffortCamelCase
		}
		aliases = append(aliases, internalconfig.OAuthModelAlias{
			Name:            entry.Name,
			Alias:           entry.Alias,
			Fork:            entry.Fork,
			ReasoningEffort: effort,
		})
	}
	return normalizeOAuthModelAliases(aliases)
}

func applyOAuthModelAliasesFromMetadata(auth *Auth) {
	if auth == nil || len(auth.Metadata) == 0 {
		return
	}
	_, canonical := auth.Metadata[oauthModelAliasesAttributeKey]
	_, legacy := auth.Metadata["model-aliases"]
	if !canonical && !legacy {
		return
	}
	SetOAuthModelAliasesAttribute(auth, oauthModelAliasesFromMetadata(auth.Metadata))
}

// applyOAuthModelAlias resolves the upstream model from OAuth model alias.
// If an alias exists, the returned model is the upstream model.
func (m *Manager) applyOAuthModelAlias(auth *Auth, requestedModel string) string {
	upstreamModel := m.resolveOAuthUpstreamModel(auth, requestedModel)
	if upstreamModel == "" && isOpenAICompatAPIKeyAuth(auth) {
		upstreamModel, _ = m.resolveSharedOAuthModelAlias(requestedModel)
	}
	if upstreamModel == "" {
		upstreamModel = resolveBuiltinCodexOAuthModelAlias(auth, requestedModel)
	}
	if upstreamModel == "" {
		return requestedModel
	}
	return upstreamModel
}

func resolveBuiltinCodexOAuthModelAlias(auth *Auth, requestedModel string) string {
	if auth == nil || !strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		return ""
	}
	if modelAliasChannel(auth) == "" {
		return ""
	}
	requestResult, candidates := modelAliasLookupCandidates(requestedModel)
	for _, candidate := range candidates {
		if strings.EqualFold(strings.TrimSpace(candidate), "gpt-5.6") {
			return preserveResolvedModelSuffix("gpt-5.6-sol", requestResult)
		}
	}
	return ""
}

func modelAliasLookupCandidates(requestedModel string) (thinking.SuffixResult, []string) {
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		return thinking.SuffixResult{}, nil
	}
	requestResult := thinking.ParseSuffix(requestedModel)
	base := requestResult.ModelName
	if base == "" {
		base = requestedModel
	}
	// Prefer an exact suffix-qualified alias when one is configured. The base
	// model remains a fallback so a general alias still covers unlisted efforts.
	candidates := make([]string, 0, 2)
	if base != requestedModel {
		candidates = append(candidates, requestedModel)
	}
	candidates = append(candidates, base)
	return requestResult, candidates
}

func preserveResolvedModelSuffix(resolved string, requestResult thinking.SuffixResult) string {
	resolved = strings.TrimSpace(resolved)
	if resolved == "" {
		return ""
	}
	if thinking.ParseSuffix(resolved).HasSuffix {
		return resolved
	}
	if requestResult.HasSuffix && requestResult.RawSuffix != "" {
		return resolved + "(" + requestResult.RawSuffix + ")"
	}
	return resolved
}

func resolveModelAliasPoolFromConfigModels(requestedModel string, models []modelAliasEntry) []string {
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		return nil
	}
	if len(models) == 0 {
		return nil
	}

	requestResult, candidates := modelAliasLookupCandidates(requestedModel)
	if len(candidates) == 0 {
		return nil
	}

	out := make([]string, 0)
	seen := make(map[string]struct{})
	for i := range models {
		name := strings.TrimSpace(models[i].GetName())
		alias := strings.TrimSpace(models[i].GetAlias())
		for _, candidate := range candidates {
			if candidate == "" || alias == "" || !strings.EqualFold(alias, candidate) {
				continue
			}
			resolved := candidate
			if name != "" {
				resolved = name
			}
			resolved = preserveResolvedModelSuffix(resolved, requestResult)
			key := strings.ToLower(strings.TrimSpace(resolved))
			if key == "" {
				break
			}
			if _, exists := seen[key]; exists {
				break
			}
			seen[key] = struct{}{}
			out = append(out, resolved)
			break
		}
	}
	if len(out) > 0 {
		return out
	}

	for i := range models {
		name := strings.TrimSpace(models[i].GetName())
		for _, candidate := range candidates {
			if candidate == "" || name == "" || !strings.EqualFold(name, candidate) {
				continue
			}
			return []string{preserveResolvedModelSuffix(name, requestResult)}
		}
	}
	return nil
}

func resolveModelAliasFromConfigModels(requestedModel string, models []modelAliasEntry) string {
	resolved := resolveModelAliasPoolFromConfigModels(requestedModel, models)
	if len(resolved) > 0 {
		return resolved[0]
	}
	return ""
}

// resolveOAuthUpstreamModel resolves the upstream model name from OAuth model alias.
// If an alias exists, returns the original (upstream) model name that corresponds
// to the requested alias.
//
// If the requested model contains a thinking suffix (e.g., "gpt-5(high)"),
// the suffix is preserved in the returned model name. A configured
// reasoning-effort mapping for a Codex alias instead applies the target effort
// through request metadata and leaves the upstream model name clean.
func (m *Manager) resolveOAuthUpstreamModel(auth *Auth, requestedModel string) string {
	if aliases := oauthModelAliasesForAuth(auth); len(aliases) > 0 {
		channel := modelAliasChannel(auth)
		if channel == "" {
			channel = strings.ToLower(strings.TrimSpace(auth.Provider))
		}
		if channel == "" {
			channel = "auth"
		}
		if rule, requestResult, ok := lookupOAuthModelAliasRules(compileOAuthModelAliasRules(channel, aliases), requestedModel); ok {
			return resolveOAuthModelAliasRule(auth, rule, requestResult)
		}
	}
	return resolveUpstreamModelFromAliasTable(m, auth, requestedModel, modelAliasChannel(auth))
}

func (m *Manager) lookupOAuthModelAliasRule(auth *Auth, requestedModel, channel string) (oauthModelAliasRule, thinking.SuffixResult, bool) {
	if m == nil || auth == nil {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, false
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel == "" {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, false
	}

	raw := m.oauthModelAlias.Load()
	table, _ := raw.(*oauthModelAliasTable)
	if table == nil || table.reverse == nil {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, false
	}
	rev := table.reverse[channel]
	if rev == nil {
		return oauthModelAliasRule{}, thinking.SuffixResult{}, false
	}

	return lookupOAuthModelAliasRules(rev, requestedModel)
}

func lookupOAuthModelAliasRules(rev map[string]oauthModelAliasRule, requestedModel string) (oauthModelAliasRule, thinking.SuffixResult, bool) {
	requestResult, candidates := modelAliasLookupCandidates(requestedModel)

	for _, candidate := range candidates {
		key := strings.ToLower(strings.TrimSpace(candidate))
		if key == "" {
			continue
		}
		rule, exists := rev[key]
		if !exists || strings.TrimSpace(rule.upstreamModel) == "" {
			continue
		}
		return rule, requestResult, true
	}

	return oauthModelAliasRule{}, requestResult, false
}

func resolveUpstreamModelFromAliasTable(m *Manager, auth *Auth, requestedModel, channel string) string {
	rule, requestResult, ok := m.lookupOAuthModelAliasRule(auth, requestedModel, channel)
	if !ok {
		return ""
	}
	return resolveOAuthModelAliasRule(auth, rule, requestResult)
}

func resolveOAuthModelAliasRule(auth *Auth, rule oauthModelAliasRule, requestResult thinking.SuffixResult) string {
	original := strings.TrimSpace(rule.upstreamModel)

	// If config already has suffix, it takes priority.
	if thinking.ParseSuffix(original).HasSuffix {
		return original
	}

	// A configured Codex effort map owns the translated effort. When a legacy
	// suffix selects a mapped source effort, do not propagate that suffix to the
	// upstream model name; the execution path will apply the configured target.
	if strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") && rule.targetReasoningEffort(requestResult.RawSuffix) != "" {
		return original
	}

	// Preserve the caller's suffix for aliases without an effort override.
	if requestResult.HasSuffix && requestResult.RawSuffix != "" {
		return original + "(" + requestResult.RawSuffix + ")"
	}
	return original
}

func (m *Manager) oauthModelAliasReasoningEffort(auth *Auth, requestedModel, sourceEffort string) string {
	if auth != nil {
		if aliases := oauthModelAliasesForAuth(auth); len(aliases) > 0 {
			channel := modelAliasChannel(auth)
			if channel == "" {
				channel = strings.ToLower(strings.TrimSpace(auth.Provider))
			}
			if channel == "" {
				channel = "auth"
			}
			if rule, _, ok := lookupOAuthModelAliasRules(compileOAuthModelAliasRules(channel, aliases), requestedModel); ok {
				if thinking.ParseSuffix(rule.upstreamModel).HasSuffix {
					return ""
				}
				return rule.targetReasoningEffort(sourceEffort)
			}
		}
	}
	if inheritsSharedAuthModelAlias(auth) {
		if rule, _, _, ok := m.lookupSharedOAuthModelAliasRule(requestedModel); ok && !thinking.ParseSuffix(rule.upstreamModel).HasSuffix {
			return rule.targetReasoningEffort(sourceEffort)
		}
	}
	if auth == nil || !strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		return ""
	}
	rule, _, ok := m.lookupOAuthModelAliasRule(auth, requestedModel, modelAliasChannel(auth))
	if !ok || thinking.ParseSuffix(rule.upstreamModel).HasSuffix {
		return ""
	}
	return rule.targetReasoningEffort(sourceEffort)
}

func (m *Manager) withOAuthModelAliasReasoningEffort(req cliproxyexecutor.Request, auth *Auth, routeModel string, opts cliproxyexecutor.Options) cliproxyexecutor.Request {
	routeModel = rewriteModelForAuth(routeModel, auth)
	if routeModel == "" {
		routeModel = req.Model
	}
	sourceEffort := reasoningEffortFromOptions(opts)
	if sourceEffort == "" {
		sourceEffort = thinking.ExtractReasoningEffort(req.Payload, opts.SourceFormat.String(), routeModel)
	}
	targetEffort := m.oauthModelAliasReasoningEffort(auth, routeModel, sourceEffort)
	if targetEffort == "" {
		return req
	}

	// Non-Codex executors already translate model suffixes into their native
	// thinking settings. Codex uses metadata to preserve levels such as max.
	if auth != nil && !strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		req.Model = thinking.ParseSuffix(req.Model).ModelName + "(" + targetEffort + ")"
		return req
	}

	metadata := make(map[string]any, len(req.Metadata)+1)
	for key, value := range req.Metadata {
		metadata[key] = value
	}
	metadata[cliproxyexecutor.UpstreamReasoningEffortOverrideMetadataKey] = targetEffort
	req.Metadata = metadata
	return req
}

// modelAliasChannel extracts the OAuth model alias channel from an Auth object.
// It determines the provider and auth kind from the Auth's attributes and delegates
// to OAuthModelAliasChannel for the actual channel resolution.
func modelAliasChannel(auth *Auth) string {
	if auth == nil {
		return ""
	}
	provider := strings.ToLower(strings.TrimSpace(auth.Provider))
	authKind := ""
	if auth.Attributes != nil {
		authKind = strings.ToLower(strings.TrimSpace(auth.Attributes["auth_kind"]))
		if strings.EqualFold(provider, "openai-compatibility") {
			if providerKey := strings.ToLower(strings.TrimSpace(auth.Attributes["provider_key"])); providerKey != "" {
				provider = providerKey
			} else if compatName := strings.ToLower(strings.TrimSpace(auth.Attributes["compat_name"])); compatName != "" {
				provider = compatName
			}
		}
	}
	if authKind == "" {
		if kind, _ := auth.AccountInfo(); strings.EqualFold(kind, "api_key") {
			authKind = "apikey"
		}
	}
	return OAuthModelAliasChannel(provider, authKind)
}

// OAuthModelAliasChannel returns the model alias channel name for a given provider
// and auth kind. Built-in API-key channels keep their dedicated per-key aliases;
// custom provider keys may use their provider identifier as an OAuth-style alias channel.
//
// Built-in channels: claude, codex, kimi, xai.
func OAuthModelAliasChannel(provider, authKind string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	authKind = strings.ToLower(strings.TrimSpace(authKind))
	if authKind == "api_key" {
		authKind = "apikey"
	}
	switch provider {
	case "claude":
		if authKind == "apikey" {
			return ""
		}
		return "claude"
	case "codex":
		if authKind == "apikey" {
			return ""
		}
		return "codex"
	case "kimi", "xai":
		return provider
	default:
		return provider
	}
}
