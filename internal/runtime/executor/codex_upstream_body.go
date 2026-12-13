package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/asciifold"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor/helps"
	codexcommon "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/codex/common"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	"github.com/tidwall/gjson"
)

type codexStreamFieldMode uint8

const (
	codexStreamFieldKeep codexStreamFieldMode = iota
	codexStreamFieldTrue
	codexStreamFieldFalse
	codexStreamFieldDelete
)

type codexFinalUpstreamRequestKind uint8

const (
	codexFinalUpstreamResponses codexFinalUpstreamRequestKind = iota
	codexFinalUpstreamCompact
)

const (
	codexDefaultOutputSchemaTextFormatName   = "codex_output_schema"
	codexDefaultImageGenerationOutputFormat  = "png"
	codexResponsesLiteRemoteImageOmittedText = "image content omitted because remote image URLs are not supported"
)

const codexDefaultToolSearchDescription = "# Tool discovery\n\nSearches over deferred tool metadata with BM25 and exposes matching tools for the next model call.\n\nYou have access to tools from the following sources:\nNone currently enabled.\nSome of the tools may not have been provided to you upfront, and you should use this tool (`tool_search`) to search for the required tools. For MCP tool discovery, always use `tool_search` instead of `list_mcp_resources` or `list_mcp_resource_templates`."

var codexClientModelCapabilitiesForModel = registry.CodexClientModelCapabilitiesForModel

func codexClientModelCapabilitiesForAuth(auth *cliproxyauth.Auth, modelID string) (registry.CodexClientModelCapabilities, bool) {
	if auth != nil {
		if capabilities, ok := registry.GetGlobalRegistry().GetCodexClientModelCapabilities(auth.ID, modelID); ok {
			return capabilities, true
		}
	}
	return codexClientModelCapabilitiesForModel(modelID)
}

func codexDefaultNamespaceDescription(namespaceName string) string {
	if namespaceName == "functions" {
		return ""
	}
	return "Tools in the " + namespaceName + " namespace."
}

var codexDefaultToolSearchParametersRaw = []byte(`{"type":"object","properties":{"query":{"type":"string","description":"Search query for deferred tools."},"limit":{"type":"number","description":"Maximum number of tools to return (defaults to 8)."}},"required":["query"],"additionalProperties":false}`)

type codexFinalUpstreamBodyOptions struct {
	requestKind                  codexFinalUpstreamRequestKind
	streamMode                   codexStreamFieldMode
	preservePreviousResponseID   bool
	preserveGenerate             bool
	preserveNativeFields         bool
	preserveCompactionTrigger    bool
	preserveExplicitInstructions bool
	store                        bool
	omitServiceTier              bool
	suppressDefaultInstructions  bool
	deferredReasoningEffort      codexDeferredReasoningEffort
}

// codexFinalUpstreamRequestKindForURL classifies the request kind from the
// target URL. It avoids url.Parse because we only need a cheap suffix match
// on the path portion of the URL; parsing a full net/url is overkill in the
// per-request hot path.
func codexFinalUpstreamRequestKindForURL(rawURL string) codexFinalUpstreamRequestKind {
	path := strings.TrimSpace(rawURL)
	// Drop query/fragment without allocating a parsed URL.
	if idx := strings.IndexAny(path, "?#"); idx >= 0 {
		path = path[:idx]
	}
	// Trim any trailing slashes to make the suffix check robust.
	for len(path) > 0 && path[len(path)-1] == '/' {
		path = path[:len(path)-1]
	}
	if strings.HasSuffix(path, "/responses/compact") {
		return codexFinalUpstreamCompact
	}
	return codexFinalUpstreamResponses
}

func codexShouldStoreResponses(auth *cliproxyauth.Auth, upstreamURL string) bool {
	if auth != nil && strings.EqualFold(strings.TrimSpace(auth.Provider), "azure") {
		return true
	}
	return codexMatchesAzureResponsesBaseURL(upstreamURL)
}

func codexMatchesAzureResponsesBaseURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u == nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return false
	}
	// Azure OpenAI deployments use a small set of service host suffixes. Match
	// complete DNS suffixes so a path/query containing "openai.azure" or a
	// lookalike host such as "resource.openai.azure.com.attacker.test" cannot
	// change request semantics.
	for _, suffix := range []string{
		".openai.azure.com",
		".openai.azure.us",
		".openai.azure.cn",
		".aoai.azure.com",
		".aoai.azure.us",
		".aoai.azure.cn",
		".cognitiveservices.azure.com",
		".cognitiveservices.azure.us",
		".cognitiveservices.azure.cn",
		".services.ai.azure.com",
		".azure-api.net",
		".azurefd.net",
	} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	// The legacy Windows endpoint embeds the OpenAI service in the path.
	// Inspect the path only after constraining the authority to windows.net.
	return strings.HasSuffix(host, ".windows.net") &&
		asciifold.Contains(u.EscapedPath(), "/openai")
}

var codexAllowedResponsesFinalUpstreamFields = map[string]struct{}{
	"model":               {},
	"instructions":        {},
	"input":               {},
	"tools":               {},
	"tool_choice":         {},
	"parallel_tool_calls": {},
	"reasoning":           {},
	"store":               {},
	"stream":              {},
	"stream_options":      {},
	"include":             {},
	"service_tier":        {},
	"prompt_cache_key":    {},
	"text":                {},
	"client_metadata":     {},
}

var codexAllowedCompactFinalUpstreamFields = map[string]struct{}{
	"model":               {},
	"instructions":        {},
	"input":               {},
	"tools":               {},
	"parallel_tool_calls": {},
	"reasoning":           {},
	"service_tier":        {},
	"prompt_cache_key":    {},
	"text":                {},
}

func codexEnsureFinalUpstreamBodyDefaults(body []byte, baseModel string, capabilities registry.CodexClientModelCapabilities, capabilitiesKnown bool, opts codexFinalUpstreamBodyOptions) []byte {
	appendFields := make([]codexTopLevelRawField, 0, 8)
	edits := make([]helps.JSONEdit, 0, 8)
	addDefault := func(field string, rawValue []byte) {
		current := gjson.GetBytes(body, field)
		if !current.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: field, rawValue: rawValue})
			return
		}
		if current.Type == gjson.Null {
			edits = append(edits, helps.SetRawJSONEdit(field, rawValue))
		}
	}
	addBoolDefault := func(field string, value bool) {
		current := gjson.GetBytes(body, field)
		rawValue := []byte("false")
		if value {
			rawValue = []byte("true")
		}
		if !current.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: field, rawValue: rawValue})
			return
		}
		switch current.Type {
		case gjson.True, gjson.False:
			return
		case gjson.String:
			currentValue := strings.TrimSpace(current.String())
			switch {
			case strings.EqualFold(currentValue, "true"):
				edits = append(edits, helps.SetRawJSONEdit(field, []byte("true")))
				return
			case strings.EqualFold(currentValue, "false"):
				edits = append(edits, helps.SetRawJSONEdit(field, []byte("false")))
				return
			}
		}
		edits = append(edits, helps.SetRawJSONEdit(field, rawValue))
	}
	addArrayDefault := func(field string) {
		current := gjson.GetBytes(body, field)
		if !current.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: field, rawValue: []byte("[]")})
			return
		}
		if !current.IsArray() {
			edits = append(edits, helps.SetRawJSONEdit(field, []byte("[]")))
		}
	}
	parallelToolCallsDefault := capabilitiesKnown && capabilities.SupportsParallelToolCalls

	switch opts.requestKind {
	case codexFinalUpstreamCompact:
		addDefault("input", []byte("[]"))
		addArrayDefault("tools")
		addBoolDefault("parallel_tool_calls", parallelToolCallsDefault)
	default:
		addDefault("input", []byte("[]"))
		addArrayDefault("tools")
		addDefault("tool_choice", []byte(`"auto"`))
		addBoolDefault("parallel_tool_calls", parallelToolCallsDefault)
		addDefault("include", []byte("[]"))
	}

	model := gjson.GetBytes(body, "model")
	modelRaw := strconv.AppendQuote(nil, baseModel)
	if !model.Exists() {
		appendFields = append(appendFields, codexTopLevelRawField{field: "model", rawValue: modelRaw})
	} else if model.Type != gjson.String || model.String() != baseModel {
		edits = append(edits, helps.SetRawJSONEdit("model", modelRaw))
	}

	if opts.requestKind == codexFinalUpstreamResponses {
		storeValue := []byte("false")
		if opts.store {
			storeValue = []byte("true")
		}
		store := gjson.GetBytes(body, "store")
		if !store.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: "store", rawValue: storeValue})
		} else if (!opts.store && store.Type != gjson.False) || (opts.store && store.Type != gjson.True) {
			edits = append(edits, helps.SetRawJSONEdit("store", storeValue))
		}
	}

	instructions := gjson.GetBytes(body, "instructions")
	hasStoredPreviousResponseID := opts.store &&
		strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != ""
	if !opts.suppressDefaultInstructions && !hasStoredPreviousResponseID && (!instructions.Exists() || instructions.Type == gjson.Null || (instructions.Type == gjson.String && strings.TrimSpace(instructions.String()) == "")) {
		instructionRaw := strconv.AppendQuote(nil, codexDefaultInstructionsFromBody(body))
		if !instructions.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: "instructions", rawValue: instructionRaw})
		} else {
			edits = append(edits, helps.SetRawJSONEdit("instructions", instructionRaw))
		}
	}

	stream := gjson.GetBytes(body, "stream")
	switch opts.streamMode {
	case codexStreamFieldTrue:
		if !stream.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: "stream", rawValue: []byte("true")})
		} else if stream.Type != gjson.True {
			edits = append(edits, helps.SetRawJSONEdit("stream", []byte("true")))
		}
	case codexStreamFieldFalse:
		if !stream.Exists() {
			appendFields = append(appendFields, codexTopLevelRawField{field: "stream", rawValue: []byte("false")})
		} else if stream.Type != gjson.False {
			edits = append(edits, helps.SetRawJSONEdit("stream", []byte("false")))
		}
	case codexStreamFieldDelete:
		if stream.Exists() {
			edits = append(edits, helps.DeleteJSONEdit("stream"))
		}
	}

	deferred := opts.deferredReasoningEffort
	if deferred.effort != "" {
		current := gjson.GetBytes(body, "reasoning.effort")
		unchanged := (!deferred.originalExists && !current.Exists()) ||
			(deferred.originalExists && current.Exists() && current.Raw == deferred.originalRaw)
		if deferred.force || unchanged {
			effortRaw := strconv.AppendQuote(nil, deferred.effort)
			reasoningRaw := make([]byte, 0, len(effortRaw)+12)
			reasoningRaw = append(reasoningRaw, `{"effort":`...)
			reasoningRaw = append(reasoningRaw, effortRaw...)
			reasoningRaw = append(reasoningRaw, '}')
			reasoning := gjson.GetBytes(body, "reasoning")
			switch {
			case !reasoning.Exists():
				appendFields = append(appendFields, codexTopLevelRawField{field: "reasoning", rawValue: reasoningRaw})
			case !reasoning.IsObject():
				edits = append(edits, helps.SetRawJSONEdit("reasoning", reasoningRaw))
			default:
				edits = append(edits, helps.SetRawJSONEdit("reasoning.effort", effortRaw))
			}
		}
	}

	if len(appendFields) > 0 {
		if updated, ok := codexAppendTopLevelRawFields(body, appendFields); ok {
			body = updated
		} else {
			for _, entry := range appendFields {
				edits = append(edits, helps.SetRawJSONEdit(entry.field, entry.rawValue))
			}
		}
	}
	if len(edits) == 0 {
		return body
	}
	return helps.EditJSONBytes(body, edits...)
}

func pruneCodexFinalUpstreamBody(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return body
	}

	allowedFields := codexAllowedResponsesFinalUpstreamFields
	if opts.requestKind == codexFinalUpstreamCompact {
		allowedFields = codexAllowedCompactFinalUpstreamFields
	}

	edits := make([]helps.JSONEdit, 0, 8)
	root.ForEach(func(key, _ gjson.Result) bool {
		field := strings.TrimSpace(key.String())
		if field == "" {
			return true
		}
		if field == "previous_response_id" {
			if opts.preservePreviousResponseID && opts.requestKind != codexFinalUpstreamCompact {
				return true
			}
			edits = append(edits, helps.DeleteJSONEdit(field))
			return true
		}
		if field == "generate" {
			if opts.preserveGenerate && opts.requestKind != codexFinalUpstreamCompact {
				return true
			}
			edits = append(edits, helps.DeleteJSONEdit(field))
			return true
		}
		if field == "service_tier" && opts.omitServiceTier {
			edits = append(edits, helps.DeleteJSONEdit(field))
			return true
		}
		if _, ok := allowedFields[field]; ok {
			return true
		}
		if opts.preserveNativeFields {
			return true
		}
		edits = append(edits, helps.DeleteJSONEdit(field))
		return true
	})

	instructions := gjson.GetBytes(body, "instructions")
	if !instructions.Exists() || instructions.Type == gjson.Null || (instructions.Type == gjson.String && instructions.String() == "") {
		edits = append(edits, helps.DeleteJSONEdit("instructions"))
	}
	for _, field := range []string{"service_tier", "prompt_cache_key"} {
		value := gjson.GetBytes(body, field)
		if value.Exists() && (value.Type != gjson.String || strings.TrimSpace(value.String()) == "") {
			edits = append(edits, helps.DeleteJSONEdit(field))
		}
	}
	if len(edits) == 0 {
		return body
	}
	return helps.EditJSONBytes(body, edits...)
}

func normalizeCodexFinalUpstreamStreamOptions(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	if opts.requestKind != codexFinalUpstreamResponses {
		return codexDeleteJSONIfExists(body, gjson.GetBytes(body, "stream_options"), "stream_options")
	}
	streamOptions := gjson.GetBytes(body, "stream_options")
	if !streamOptions.Exists() {
		return body
	}
	if opts.preserveNativeFields {
		if streamOptions.IsObject() {
			return body
		}
		return codexDeleteJSONIfExists(body, streamOptions, "stream_options")
	}
	delivery := streamOptions.Get("reasoning_summary_delivery")
	if !streamOptions.IsObject() || delivery.Type != gjson.String || strings.TrimSpace(delivery.String()) != "sequential_cutoff" {
		return codexDeleteJSONIfExists(body, streamOptions, "stream_options")
	}
	// Keep the wire shape aligned with codex-api::StreamOptions and discard
	// generic OpenAI stream options such as include_usage.
	if updated, err := helps.SetRawJSONBytes(body, "stream_options", []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`)); err == nil {
		return updated
	}
	return body
}

func normalizeCodexFinalUpstreamBodyUncached(body []byte, baseModel string, auth *cliproxyauth.Auth, opts codexFinalUpstreamBodyOptions) []byte {
	if len(bytes.TrimSpace(body)) == 0 {
		return body
	}
	capabilities, capabilitiesKnown := codexClientModelCapabilitiesForAuth(auth, baseModel)
	if !capabilitiesKnown {
		// The official ModelInfo field defaults to true when an older/unknown
		// catalog entry omits it.
		capabilities.SupportsReasoningSummaryParameter = true
	}

	body = codexEnsureFinalUpstreamBodyDefaults(body, baseModel, capabilities, capabilitiesKnown, opts)
	body = normalizeCodexFinalUpstreamTools(body)
	body = normalizeCodexFinalUpstreamText(body, &capabilities)
	body = normalizeCodexFinalUpstreamInputShape(body)
	body = normalizeCodexFinalUpstreamInputItems(body, opts)
	body = normalizeCodexFinalUpstreamInputItemIDs(body, opts)
	body = normalizeCodexFinalUpstreamModelControls(body, baseModel, &capabilities)
	body = normalizeCodexFinalUpstreamStreamOptions(body, opts)
	body = normalizeCodexFinalUpstreamToolOutputImageDetail(body, &capabilities, capabilitiesKnown)
	body = normalizeCodexFinalUpstreamServiceTier(body, &capabilities, capabilitiesKnown, opts)

	if capabilitiesKnown {
		body = normalizeCodexFinalUpstreamResponsesLiteWithCapabilities(body, capabilities)
	}
	body = normalizeCodexFinalUpstreamInputItemPassthroughMetadata(body, auth)
	body = codexStripForeignEncryptedContent(body, auth)
	body = normalizeCodexFinalUpstreamStoredResponseContinuity(body, opts)
	body = pruneCodexFinalUpstreamBody(body, opts)
	body = codexEnsureResponsesContextField(body, opts.requestKind)
	body = codexEnsureReasoningEncryptedContentInclude(body, opts)
	return body
}

func normalizeCodexFinalUpstreamStoredResponseContinuity(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	if opts.requestKind != codexFinalUpstreamResponses || !opts.store {
		return body
	}
	if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) == "" {
		return body
	}
	if opts.preserveExplicitInstructions || !gjson.GetBytes(body, "instructions").Exists() {
		return body
	}
	return helps.EditJSONBytes(body, helps.DeleteJSONEdit("instructions"))
}

func codexStripForeignEncryptedContent(body []byte, auth *cliproxyauth.Auth) []byte {
	if codexShouldStripForeignFunctionOutputEncryptedContent(auth) {
		body, _ = dropOpenAIResponsesFunctionOutputEncryptedContent(context.Background(), "codex executor", body, "foreign upstream cannot decrypt provider-bound tool output")
	}
	if codexShouldStripForeignReasoningEncryptedContent(auth) {
		body, _ = dropOpenAIResponsesReasoningEncryptedContent(context.Background(), "codex executor", body, "foreign upstream cannot decrypt provider-bound reasoning")
	}
	return body
}

func codexShouldStripForeignFunctionOutputEncryptedContent(auth *cliproxyauth.Auth) bool {
	_, baseURL := codexCreds(auth)
	if codexMatchesAzureResponsesBaseURL(baseURL) {
		return true
	}
	if auth != nil && strings.EqualFold(strings.TrimSpace(auth.Provider), "azure") {
		return true
	}
	return auth != nil && !codexPreservesInputItemPassthroughMetadata(auth)
}

func codexShouldStripForeignReasoningEncryptedContent(auth *cliproxyauth.Auth) bool {
	_, baseURL := codexCreds(auth)
	if codexMatchesAzureResponsesBaseURL(baseURL) {
		return true
	}
	return auth != nil && strings.EqualFold(strings.TrimSpace(auth.Provider), "azure")
}

func codexEnsureResponsesContextField(body []byte, requestKind codexFinalUpstreamRequestKind) []byte {
	if requestKind != codexFinalUpstreamResponses || len(bytes.TrimSpace(body)) == 0 {
		return body
	}
	if input := gjson.GetBytes(body, "input"); input.Exists() && input.Type == gjson.Null {
		if updated, err := helps.SetRawJSONBytes(body, "input", []byte("[]")); err == nil {
			return updated
		}
	}
	if codexResponsesContextFieldExists(body) {
		return body
	}
	if updated, ok := codexAppendTopLevelRawField(body, "input", []byte("[]")); ok {
		return updated
	}
	if updated, err := helps.SetRawJSONBytes(body, "input", []byte("[]")); err == nil {
		return updated
	}
	return body
}

func codexResponsesContextFieldExists(body []byte) bool {
	if input := gjson.GetBytes(body, "input"); input.Exists() && input.Type != gjson.Null {
		return true
	}
	for _, field := range []string{"previous_response_id", "prompt", "conversation_id"} {
		value := gjson.GetBytes(body, field)
		if value.Exists() && value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
			return true
		}
	}
	return false
}

func normalizeCodexFinalUpstreamText(body []byte, capabilities *registry.CodexClientModelCapabilities) []byte {
	format := gjson.GetBytes(body, "text.format")
	if !format.IsObject() {
		return normalizeCodexFinalUpstreamTextVerbosity(body, capabilities)
	}
	formatType := format.Get("type")
	if formatType.Type != gjson.String || strings.TrimSpace(formatType.String()) != "json_schema" {
		return normalizeCodexFinalUpstreamTextVerbosity(body, capabilities)
	}
	schema := format.Get("schema")
	if !schema.Exists() || schema.Type == gjson.Null {
		return normalizeCodexFinalUpstreamTextVerbosity(body, capabilities)
	}
	name := format.Get("name")
	if name.Type == gjson.String && strings.TrimSpace(name.String()) != "" {
		return normalizeCodexFinalUpstreamTextVerbosity(body, capabilities)
	}
	body = helps.EditJSONBytes(body, helps.SetJSONEdit("text.format.name", codexDefaultOutputSchemaTextFormatName))
	return normalizeCodexFinalUpstreamTextVerbosity(body, capabilities)
}

func normalizeCodexFinalUpstreamInputItems(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	if opts.preservePreviousResponseID && strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" {
		return codexcommon.NormalizeResponseInputItemsForUpstream(body, opts.preserveCompactionTrigger)
	}
	return codexcommon.NormalizeFullTranscriptResponseInputItemsForUpstream(body, opts.preserveCompactionTrigger)
}

// normalizeCodexFinalUpstreamInputShape makes compatibility input forms valid
// for the Codex Responses upstream, which requires input to be an array.
func normalizeCodexFinalUpstreamInputShape(body []byte) []byte {
	input := gjson.GetBytes(body, "input")
	if !input.Exists() || input.IsArray() || input.Type == gjson.Null {
		return body
	}

	var normalized []byte
	switch {
	case input.Type == gjson.String:
		text := input.String()
		if strings.TrimSpace(text) == "" {
			normalized = []byte("[]")
		} else {
			encodedText, err := json.Marshal(text)
			if err != nil {
				return body
			}
			normalized = make([]byte, 0, len(encodedText)+48)
			normalized = append(normalized, `[{"type":"message","role":"user","content":`...)
			normalized = append(normalized, encodedText...)
			normalized = append(normalized, '}', ']')
		}
	case input.IsObject():
		normalized = make([]byte, 0, len(input.Raw)+2)
		normalized = append(normalized, '[')
		normalized = append(normalized, input.Raw...)
		normalized = append(normalized, ']')
	default:
		return body
	}

	updated, err := helps.SetRawJSONBytes(body, "input", normalized)
	if err != nil {
		return body
	}
	return updated
}

func normalizeCodexFinalUpstreamInputItemIDs(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || !strings.Contains(input.Raw, `"id"`) {
		return body
	}

	items := input.Array()
	normalizedInput := make([]byte, 0, len(input.Raw))
	normalizedInput = append(normalizedInput, '[')
	changed := false
	for idx, item := range items {
		if idx > 0 {
			normalizedInput = append(normalizedInput, ',')
		}
		itemRaw := []byte(item.Raw)
		if item.IsObject() {
			id := item.Get("id")
			if id.Exists() && (!codexResponseItemIDPrefixed(id) || (!opts.store && !opts.preserveNativeFields)) {
				itemRaw = codexDeleteJSONIfExists(itemRaw, id, "id")
				changed = true
			}
		}
		normalizedInput = append(normalizedInput, itemRaw...)
	}
	normalizedInput = append(normalizedInput, ']')
	if !changed {
		return body
	}
	if updated, err := helps.SetRawJSONBytes(body, "input", normalizedInput); err == nil {
		return updated
	}
	return body
}

func codexResponseItemIDPrefixed(id gjson.Result) bool {
	if id.Type != gjson.String {
		return false
	}
	prefix, suffix, ok := strings.Cut(strings.TrimSpace(id.String()), "_")
	return ok && prefix != "" && suffix != ""
}

func normalizeCodexFinalUpstreamInputItemPassthroughMetadata(body []byte, auth *cliproxyauth.Auth) []byte {
	if codexPreservesInputItemPassthroughMetadata(auth) {
		return body
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || !strings.Contains(input.Raw, `"internal_chat_message_metadata_passthrough"`) {
		return body
	}

	items := input.Array()
	normalizedInput := make([]byte, 0, len(input.Raw))
	normalizedInput = append(normalizedInput, '[')
	changed := false
	for idx, item := range items {
		if idx > 0 {
			normalizedInput = append(normalizedInput, ',')
		}
		itemRaw := []byte(item.Raw)
		if item.IsObject() {
			metadata := item.Get("internal_chat_message_metadata_passthrough")
			if metadata.Exists() {
				itemRaw = codexDeleteJSONIfExists(itemRaw, metadata, "internal_chat_message_metadata_passthrough")
				changed = true
			}
		}
		normalizedInput = append(normalizedInput, itemRaw...)
	}
	normalizedInput = append(normalizedInput, ']')
	if !changed {
		return body
	}
	if updated, err := helps.SetRawJSONBytes(body, "input", normalizedInput); err == nil {
		return updated
	}
	return body
}

func codexPreservesInputItemPassthroughMetadata(auth *cliproxyauth.Auth) bool {
	if auth == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(auth.Provider)) {
	case "codex", "openai":
		return true
	default:
		return false
	}
}

func normalizeCodexFinalUpstreamModelControls(body []byte, baseModel string, capabilities *registry.CodexClientModelCapabilities) []byte {
	requestedEffort := gjson.GetBytes(body, "reasoning.effort")
	preserveRequestedEffort := strings.EqualFold(strings.TrimSpace(baseModel), "gpt-5.6-sol") &&
		requestedEffort.Type == gjson.String && strings.TrimSpace(requestedEffort.String()) != ""
	body = normalizeCodexFinalUpstreamReasoning(body, capabilities, preserveRequestedEffort)
	return normalizeCodexFinalUpstreamReasoningEffortForModel(body, baseModel)
}

func normalizeCodexFinalUpstreamToolOutputImageDetail(body []byte, capabilities *registry.CodexClientModelCapabilities, capabilitiesKnown bool) []byte {
	if !capabilitiesKnown || capabilities.SupportsImageDetailOriginal {
		return body
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || !strings.Contains(input.Raw, `"detail"`) || !strings.Contains(input.Raw, `"original"`) {
		return body
	}
	var items []any
	if err := json.Unmarshal([]byte(input.Raw), &items); err != nil {
		return body
	}
	if !codexSanitizeOriginalToolOutputImageDetail(items) {
		return body
	}
	rawInput, err := json.Marshal(items)
	if err != nil {
		return body
	}
	if updated, err := helps.SetRawJSONBytes(body, "input", rawInput); err == nil {
		return updated
	}
	return body
}

func codexSanitizeOriginalToolOutputImageDetail(items []any) bool {
	changed := false
	for _, item := range items {
		itemObject, ok := item.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := itemObject["type"].(string)
		if itemType != "function_call_output" && itemType != "custom_tool_call_output" {
			continue
		}
		if output, ok := itemObject["output"].([]any); ok {
			if codexSanitizeOriginalInputImageDetail(output) {
				changed = true
			}
		}
	}
	return changed
}

func codexSanitizeOriginalInputImageDetail(value any) bool {
	changed := false
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if codexSanitizeOriginalInputImageDetail(item) {
				changed = true
			}
		}
	case map[string]any:
		if itemType, _ := typed["type"].(string); itemType == "input_image" {
			if detail, _ := typed["detail"].(string); strings.EqualFold(strings.TrimSpace(detail), "original") {
				typed["detail"] = "high"
				changed = true
			}
		}
		for _, item := range typed {
			if codexSanitizeOriginalInputImageDetail(item) {
				changed = true
			}
		}
	}
	return changed
}

func normalizeCodexFinalUpstreamServiceTier(body []byte, capabilities *registry.CodexClientModelCapabilities, capabilitiesKnown bool, opts codexFinalUpstreamBodyOptions) []byte {
	serviceTier := gjson.GetBytes(body, "service_tier")
	if !serviceTier.Exists() {
		return body
	}
	if opts.omitServiceTier || serviceTier.Type != gjson.String {
		return helps.EditJSONBytes(body, helps.DeleteJSONEdit("service_tier"))
	}

	value := codexServiceTierRequestValue(serviceTier.String())
	if value == "" || value == "default" {
		return helps.EditJSONBytes(body, helps.DeleteJSONEdit("service_tier"))
	}

	if capabilitiesKnown && !codexClientModelSupportsServiceTier(capabilities, value) {
		return helps.EditJSONBytes(body, helps.DeleteJSONEdit("service_tier"))
	}

	if value != serviceTier.String() {
		return helps.EditJSONBytes(body, helps.SetJSONEdit("service_tier", value))
	}
	return body
}

func codexServiceTierRequestValue(value string) string {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "fast", "priority":
		return "priority"
	case "flex":
		return "flex"
	case "default":
		return "default"
	default:
		return value
	}
}

func codexClientModelSupportsServiceTier(capabilities *registry.CodexClientModelCapabilities, serviceTier string) bool {
	serviceTier = strings.TrimSpace(serviceTier)
	if serviceTier == "" {
		return false
	}
	for _, tier := range capabilities.ServiceTiers {
		if tier == serviceTier {
			return true
		}
	}
	return false
}

func normalizeCodexFinalUpstreamReasoning(body []byte, capabilities *registry.CodexClientModelCapabilities, preserveExplicitEffort bool) []byte {
	reasoning := gjson.GetBytes(body, "reasoning")
	defaultReasoningLevel := strings.TrimSpace(capabilities.DefaultReasoningLevel)
	if !reasoning.Exists() || reasoning.Type == gjson.Null || !reasoning.IsObject() {
		rawReasoning := []byte("{}")
		if defaultReasoningLevel != "" {
			rawReasoning = []byte(`{"effort":` + strconv.Quote(codexReasoningEffortForRequest(defaultReasoningLevel)) + `}`)
		}
		return helps.EditJSONBytes(body, helps.SetRawJSONEdit("reasoning", rawReasoning))
	}

	edits := make([]helps.JSONEdit, 0, 3)
	if !capabilities.SupportsReasoningSummaryParameter && reasoning.Get("summary").Exists() {
		edits = append(edits, helps.DeleteJSONEdit("reasoning.summary"))
	}
	effort := reasoning.Get("effort")
	effortBlank := effort.Type == gjson.String && strings.TrimSpace(effort.String()) == ""
	if defaultReasoningLevel != "" && (!effort.Exists() || effort.Type == gjson.Null || effortBlank) {
		edits = append(edits, helps.SetJSONEdit("reasoning.effort", codexReasoningEffortForRequest(defaultReasoningLevel)))
	}
	if effort.Type == gjson.String && !effortBlank && !preserveExplicitEffort {
		requestEffort := codexReasoningEffortForRequest(effort.String())
		requestEffort = codexSupportedReasoningEffortForRequest(requestEffort, capabilities.SupportedReasoningLevels)
		if requestEffort != effort.String() {
			edits = append(edits, helps.SetJSONEdit("reasoning.effort", requestEffort))
		}
	}
	if len(edits) == 0 {
		return body
	}
	return helps.EditJSONBytes(body, edits...)
}

// codexSupportedReasoningEffortForRequest follows the official model switch
// fallback: a requested effort absent from the catalog is replaced with the
// middle supported level. Keeping the server-advertised order matters because
// it is the client's compatibility fallback, not a lexical ordering.
func codexSupportedReasoningEffortForRequest(requested string, supported []string) string {
	if len(supported) == 0 {
		return requested
	}
	for _, level := range supported {
		if strings.EqualFold(codexReasoningEffortForRequest(level), requested) {
			return requested
		}
	}
	for _, level := range supported[(len(supported)-1)/2:] {
		if level = strings.TrimSpace(level); level != "" {
			return codexReasoningEffortForRequest(level)
		}
	}
	return requested
}

func normalizeCodexFinalUpstreamReasoningEffortForModel(body []byte, baseModel string) []byte {
	effort := gjson.GetBytes(body, "reasoning.effort")
	if effort.Type != gjson.String {
		return body
	}

	model := strings.TrimSpace(baseModel)
	effortValue := strings.TrimSpace(effort.String())
	if strings.EqualFold(model, "gpt-5.5") && strings.EqualFold(effortValue, "xhigh") {
		return helps.EditJSONBytes(body, helps.SetJSONEdit("reasoning.effort", "high"))
	}
	return body
}

func codexReasoningEffortForRequest(effort string) string {
	effort = strings.TrimSpace(effort)
	if strings.EqualFold(effort, "ultra") {
		return "max"
	}
	return effort
}

func normalizeCodexFinalUpstreamTextVerbosity(body []byte, capabilities *registry.CodexClientModelCapabilities) []byte {
	verbosity := gjson.GetBytes(body, "text.verbosity")
	if !capabilities.SupportsVerbosity {
		if !verbosity.Exists() {
			return body
		}
		if gjson.GetBytes(body, "text.format").Exists() {
			return helps.EditJSONBytes(body, helps.DeleteJSONEdit("text.verbosity"))
		}
		return helps.EditJSONBytes(body, helps.DeleteJSONEdit("text"))
	}

	defaultVerbosity := strings.TrimSpace(capabilities.DefaultVerbosity)
	if defaultVerbosity == "" {
		return body
	}
	if !verbosity.Exists() || verbosity.Type == gjson.Null || (verbosity.Type == gjson.String && strings.TrimSpace(verbosity.String()) == "") {
		return helps.EditJSONBytes(body, helps.SetJSONEdit("text.verbosity", defaultVerbosity))
	}
	return body
}

func normalizeCodexFinalUpstreamResponsesLiteWithCapabilities(body []byte, capabilities registry.CodexClientModelCapabilities) []byte {
	if !capabilities.UseResponsesLite {
		return body
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body
	}
	body = normalizeCodexFinalUpstreamResponsesLiteInputImages(body, input)
	input = gjson.GetBytes(body, "input")
	hasAdditionalTools, hasBaseInstructions := codexResponsesLiteInputPrefixes(input)
	topLevelTools := gjson.GetBytes(body, "tools")
	replaceAdditionalTools := hasAdditionalTools && topLevelTools.IsArray() && len(topLevelTools.Array()) > 0

	prefixItems := make([][]byte, 0, 2)
	if tools := topLevelTools; tools.IsArray() && (!hasAdditionalTools || replaceAdditionalTools) {
		tools = codexResponsesLiteClientTools(tools)
		id := codexResponsesLitePrefixID(body, "at", tools.Raw)
		prefixItems = append(prefixItems, []byte(`{"id":`+strconv.Quote(id)+`,"type":"additional_tools","role":"developer","tools":`+tools.Raw+`}`))
	}
	if instructions := gjson.GetBytes(body, "instructions"); instructions.Type == gjson.String && strings.TrimSpace(instructions.String()) != "" && !hasBaseInstructions {
		id := codexResponsesLitePrefixID(body, "msg", instructions.String())
		prefixItems = append(prefixItems, []byte(`{"id":`+strconv.Quote(id)+`,"type":"message","role":"developer","content":[{"type":"input_text","text":`+strconv.Quote(instructions.String())+`}],"internal_chat_message_metadata_passthrough":{"content_item_kinds":["model.base_instructions"]}}`))
	}

	edits := make([]helps.JSONEdit, 0, 4)
	if len(prefixItems) > 0 {
		items := make([][]byte, 0, len(prefixItems)+len(input.Array()))
		items = append(items, prefixItems...)
		input.ForEach(func(_, item gjson.Result) bool {
			if replaceAdditionalTools && item.Get("type").String() == "additional_tools" {
				return true
			}
			items = append(items, []byte(item.Raw))
			return true
		})
		edits = append(edits, helps.SetRawJSONEdit("input", codexRawJSONArray(items)))
	}
	if gjson.GetBytes(body, "tools").Exists() {
		edits = append(edits, helps.DeleteJSONEdit("tools"))
	}
	if gjson.GetBytes(body, "instructions").Exists() {
		edits = append(edits, helps.DeleteJSONEdit("instructions"))
	}
	if parallel := gjson.GetBytes(body, "parallel_tool_calls"); parallel.Type != gjson.False {
		edits = append(edits, helps.SetRawJSONEdit("parallel_tool_calls", []byte("false")))
	}
	if reasoning := gjson.GetBytes(body, "reasoning"); reasoning.IsObject() {
		context := reasoning.Get("context")
		if context.Type != gjson.String || context.String() != "all_turns" {
			edits = append(edits, helps.SetJSONEdit("reasoning.context", "all_turns"))
		}
	}
	if toolChoice := gjson.GetBytes(body, "tool_choice"); toolChoice.Exists() && (toolChoice.Type != gjson.String || toolChoice.String() != "auto") {
		edits = append(edits, helps.SetJSONEdit("tool_choice", "auto"))
	}
	if len(edits) == 0 {
		return body
	}
	return helps.EditJSONBytes(body, edits...)
}

func codexResponsesLiteInputPrefixes(input gjson.Result) (hasAdditionalTools, hasBaseInstructions bool) {
	if !input.IsArray() {
		return false, false
	}
	sawUserMessage := false
	input.ForEach(func(_, item gjson.Result) bool {
		switch strings.TrimSpace(item.Get("type").String()) {
		case "additional_tools":
			hasAdditionalTools = true
		case "message":
			if item.Get("role").String() == "user" {
				sawUserMessage = true
				break
			}
			if item.Get("role").String() != "developer" {
				break
			}
			if strings.HasPrefix(item.Get("id").String(), "msg_") || (hasAdditionalTools && !sawUserMessage) {
				hasBaseInstructions = true
				break
			}
			kinds := item.Get("internal_chat_message_metadata_passthrough.content_item_kinds")
			if kinds.IsArray() {
				kinds.ForEach(func(_, kind gjson.Result) bool {
					if kind.String() == "model.base_instructions" {
						hasBaseInstructions = true
						return false
					}
					return true
				})
			}
		}
		return !(hasAdditionalTools && hasBaseInstructions)
	})
	return hasAdditionalTools, hasBaseInstructions
}

func codexResponsesLiteClientTools(tools gjson.Result) gjson.Result {
	if !tools.IsArray() {
		return tools
	}
	items := make([][]byte, 0, len(tools.Array()))
	functions := make([][]byte, 0)
	functionsIndex := -1
	functionsDescription := ""
	changed := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		switch strings.TrimSpace(tool.Get("type").String()) {
		case "web_search", "web_search_preview", "image_generation":
			changed = true
		case "function", "custom":
			if functionsIndex < 0 {
				functionsIndex = len(items)
			}
			functions = append(functions, []byte(tool.Raw))
			changed = true
		case "namespace":
			if strings.TrimSpace(tool.Get("name").String()) == "functions" {
				if functionsIndex < 0 {
					functionsIndex = len(items)
				}
				if description := tool.Get("description"); description.Type == gjson.String && strings.TrimSpace(description.String()) != "" {
					functionsDescription = description.String()
				}
				if nested := tool.Get("tools"); nested.IsArray() {
					nested.ForEach(func(_, child gjson.Result) bool {
						if child.IsObject() {
							functions = append(functions, []byte(child.Raw))
						}
						return true
					})
				}
				changed = true
				return true
			}
			items = append(items, []byte(tool.Raw))
		default:
			items = append(items, []byte(tool.Raw))
		}
		return true
	})
	if len(functions) > 0 {
		namespace := []byte(`{"type":"namespace","name":"functions","description":` + strconv.Quote(functionsDescription) + `,"tools":` + string(codexRawJSONArray(functions)) + `}`)
		if functionsIndex < 0 || functionsIndex > len(items) {
			functionsIndex = len(items)
		}
		items = append(items, nil)
		copy(items[functionsIndex+1:], items[functionsIndex:])
		items[functionsIndex] = namespace
	}
	if !changed {
		return tools
	}
	return gjson.ParseBytes(codexRawJSONArray(items))
}

// codexResponsesLitePrefixID mirrors codex-rs' stable prefix IDs. The proxy
// does not always own the client's UUID thread ID, so prefer the request's
// thread identity and fall back to its cache/session identity.
func codexResponsesLitePrefixID(body []byte, prefix, payload string) string {
	identity := gjson.GetBytes(body, "client_metadata.thread_id").String()
	if strings.TrimSpace(identity) == "" {
		identity = gjson.GetBytes(body, "prompt_cache_key").String()
	}
	if strings.TrimSpace(identity) == "" {
		identity = gjson.GetBytes(body, "client_metadata.session_id").String()
	}
	prefixNamespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte(identity))
	return prefix + "_" + uuid.NewSHA1(prefixNamespace, []byte(payload)).String()
}

func normalizeCodexFinalUpstreamResponsesLiteInputImages(body []byte, input gjson.Result) []byte {
	if !input.IsArray() || !strings.Contains(input.Raw, `"input_image"`) {
		return body
	}
	var items []any
	if err := json.Unmarshal([]byte(input.Raw), &items); err != nil {
		return body
	}
	if !codexPrepareResponsesLiteInputImages(items) {
		return body
	}
	rawInput, err := json.Marshal(items)
	if err != nil {
		return body
	}
	if updated, err := helps.SetRawJSONBytes(body, "input", rawInput); err == nil {
		return updated
	}
	return body
}

func codexPrepareResponsesLiteInputImages(value any) bool {
	changed := false
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if codexPrepareResponsesLiteInputImages(item) {
				changed = true
			}
		}
	case map[string]any:
		if itemType, _ := typed["type"].(string); itemType == "input_image" {
			imageURL, _ := typed["image_url"].(string)
			if codexIsRemoteImageURL(imageURL) {
				for key := range typed {
					delete(typed, key)
				}
				typed["type"] = "input_text"
				typed["text"] = codexResponsesLiteRemoteImageOmittedText
				return true
			}
			if _, ok := typed["detail"]; ok {
				delete(typed, "detail")
				changed = true
			}
		}
		for _, item := range typed {
			if codexPrepareResponsesLiteInputImages(item) {
				changed = true
			}
		}
	}
	return changed
}

func codexIsRemoteImageURL(imageURL string) bool {
	imageURL = strings.TrimSpace(imageURL)
	return strings.HasPrefix(strings.ToLower(imageURL), "http://") || strings.HasPrefix(strings.ToLower(imageURL), "https://")
}

func codexEnsureReasoningEncryptedContentInclude(body []byte, opts codexFinalUpstreamBodyOptions) []byte {
	if opts.requestKind != codexFinalUpstreamResponses {
		return body
	}
	requiredInclude := ""
	reasoning := gjson.GetBytes(body, "reasoning")
	if reasoning.Exists() && reasoning.Type != gjson.Null {
		requiredInclude = "reasoning.encrypted_content"
	}

	include := gjson.GetBytes(body, "include")
	rawInclude, changed := codexFinalIncludeStringsRaw(include, requiredInclude)
	if !changed {
		return body
	}
	if updated, err := helps.SetRawJSONBytes(body, "include", rawInclude); err == nil {
		return updated
	}
	return body
}

func codexFinalIncludeStringsRaw(include gjson.Result, required string) ([]byte, bool) {
	required = strings.TrimSpace(required)
	if !include.Exists() && required == "" {
		return []byte("[]"), false
	}

	seen := make(map[string]struct{})
	items := make([][]byte, 0, 2)
	changed := false
	if include.Exists() && include.IsArray() {
		include.ForEach(func(_, item gjson.Result) bool {
			if item.Type != gjson.String {
				changed = true
				return true
			}
			value := strings.TrimSpace(item.String())
			if value == "" {
				changed = true
				return true
			}
			if value != item.String() {
				changed = true
			}
			if _, ok := seen[value]; ok {
				changed = true
				return true
			}
			if value == "reasoning.encrypted_content" && required == "" {
				changed = true
				return true
			}
			seen[value] = struct{}{}
			items = append(items, strconv.AppendQuote(nil, value))
			return true
		})
	} else if include.Exists() {
		changed = true
	}

	if required != "" {
		if _, ok := seen[required]; !ok {
			seen[required] = struct{}{}
			items = append(items, strconv.AppendQuote(nil, required))
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	return codexRawJSONArray(items), true
}

func normalizeCodexFinalUpstreamTools(body []byte) []byte {
	tools := gjson.GetBytes(body, "tools")
	if tools.IsArray() {
		if rawTools, changed := normalizeCodexFinalUpstreamToolsArray(tools); changed {
			if updated, err := helps.SetRawJSONBytes(body, "tools", rawTools); err == nil {
				body = updated
			}
		}
	}

	toolChoice := gjson.GetBytes(body, "tool_choice")
	if toolChoice.Exists() {
		if rawChoice, ok := normalizeCodexFinalUpstreamToolChoice(toolChoice); ok && !codexRawJSONEqual(rawChoice, []byte(toolChoice.Raw)) {
			if updated, err := helps.SetRawJSONBytes(body, "tool_choice", rawChoice); err == nil {
				body = updated
			}
		}
	}
	return body
}

func normalizeCodexFinalUpstreamToolsArray(tools gjson.Result) ([]byte, bool) {
	if !tools.IsArray() {
		return nil, false
	}

	items := make([][]byte, 0)
	changed := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		if rawTool, keep := normalizeCodexFinalUpstreamTool(tool); keep {
			if !codexRawJSONEqual(rawTool, []byte(tool.Raw)) {
				changed = true
			}
			items = append(items, rawTool)
		} else {
			changed = true
		}
		return true
	})
	if coalescedItems, coalescedChanged := coalesceCodexFinalUpstreamNamespaceTools(items); coalescedChanged {
		items = coalescedItems
		changed = true
	}
	if !changed {
		return nil, false
	}

	return codexRawJSONArray(items), true
}

func coalesceCodexFinalUpstreamNamespaceTools(items [][]byte) ([][]byte, bool) {
	if len(items) == 0 {
		return items, false
	}

	merged := make([][]byte, 0, len(items))
	namespaceIndices := make(map[string]int)
	changed := false
	for _, rawItem := range items {
		tool := gjson.ParseBytes(rawItem)
		if !tool.IsObject() || tool.Get("type").String() != "namespace" {
			merged = append(merged, rawItem)
			continue
		}

		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			merged = append(merged, rawItem)
			continue
		}

		if existingIndex, ok := namespaceIndices[name]; ok {
			existingRaw := merged[existingIndex]
			existing := gjson.ParseBytes(existingRaw)
			updated := existingRaw
			if strings.TrimSpace(existing.Get("description").String()) == "" {
				if description := tool.Get("description"); description.Type == gjson.String && strings.TrimSpace(description.String()) != "" {
					updated = codexSetJSONStringIfDifferent(updated, gjson.GetBytes(updated, "description"), "description", description.String())
				}
			}
			existingTools := codexFinalUpstreamNamespaceToolItems(gjson.GetBytes(updated, "tools"))
			nextTools := codexFinalUpstreamNamespaceToolItems(tool.Get("tools"))
			existingTools = append(existingTools, nextTools...)
			updated, _ = helps.SetRawJSONBytes(updated, "tools", codexRawJSONArray(existingTools))
			merged[existingIndex] = updated
			changed = true
			continue
		}

		namespaceIndices[name] = len(merged)
		merged = append(merged, rawItem)
	}

	for index, rawItem := range merged {
		tool := gjson.ParseBytes(rawItem)
		if !tool.IsObject() || tool.Get("type").String() != "namespace" {
			continue
		}
		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			continue
		}

		updated := rawItem
		description := gjson.GetBytes(updated, "description")
		if description.Type != gjson.String || strings.TrimSpace(description.String()) == "" {
			updated = codexSetJSONStringIfDifferent(updated, description, "description", codexDefaultNamespaceDescription(name))
		}

		if !codexRawJSONEqual(updated, rawItem) {
			merged[index] = updated
			changed = true
		}
	}

	return merged, changed
}

func codexFinalUpstreamNamespaceToolItems(tools gjson.Result) [][]byte {
	items := make([][]byte, 0)
	if !tools.IsArray() {
		return items
	}
	tools.ForEach(func(_, tool gjson.Result) bool {
		items = append(items, []byte(tool.Raw))
		return true
	})
	return items
}

func normalizeCodexFinalUpstreamTool(tool gjson.Result) ([]byte, bool) {
	if !tool.IsObject() {
		return nil, false
	}

	toolType := normalizeCodexFinalUpstreamToolType(tool.Get("type").String())
	if toolType == "" {
		if strings.TrimSpace(tool.Get("name").String()) == "" && !tool.Get("input_schema").Exists() && !tool.Get("parameters").Exists() {
			return nil, false
		}
		toolType = "function"
	}

	switch toolType {
	case "function":
		return normalizeCodexFinalUpstreamFunctionTool(tool)
	case "namespace":
		return normalizeCodexFinalUpstreamNamespaceTool(tool)
	case "tool_search":
		return normalizeCodexFinalUpstreamToolSearchTool(tool), true
	case "custom":
		return normalizeCodexFinalUpstreamCustomTool(tool)
	case "web_search":
		return normalizeCodexFinalUpstreamWebSearchTool(tool), true
	case "image_generation":
		return normalizeCodexFinalUpstreamImageGenerationTool(tool), true
	default:
		if strings.TrimSpace(tool.Get("name").String()) == "" {
			return nil, false
		}
		return normalizeCodexFinalUpstreamFunctionTool(tool)
	}
}

func normalizeCodexFinalUpstreamFunctionTool(tool gjson.Result) ([]byte, bool) {
	name := strings.TrimSpace(tool.Get("name").String())
	if name == "" {
		return nil, false
	}

	raw := []byte(tool.Raw)
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("type"), "type", "function")
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("name"), "name", name)
	if description := tool.Get("description"); description.Type != gjson.String {
		raw = codexSetJSONStringIfDifferent(raw, description, "description", "")
	}
	parameters := tool.Get("parameters")
	if !parameters.Exists() || parameters.Type == gjson.Null {
		if inputSchema := tool.Get("input_schema"); inputSchema.Exists() && inputSchema.Type != gjson.Null {
			raw = codexSetRawJSONIfDifferent(raw, parameters, "parameters", []byte(inputSchema.Raw))
		} else {
			raw = codexSetRawJSONIfDifferent(raw, parameters, "parameters", []byte(`{"type":"object","properties":{}}`))
		}
	}
	if strict := tool.Get("strict"); !strict.Exists() || strict.Type == gjson.Null {
		raw = codexSetRawJSONIfDifferent(raw, strict, "strict", []byte("false"))
	}
	if parameters := gjson.GetBytes(raw, "parameters"); parameters.IsObject() {
		if normalized, changed := codexStripUnsupportedToolSchemaKeywords([]byte(parameters.Raw)); changed {
			raw = codexSetRawJSONIfDifferent(raw, parameters, "parameters", normalized)
		}
	}
	raw = codexNormalizeFunctionToolDeferLoading(raw)
	raw = codexDeleteJSONIfExists(raw, tool.Get("input_schema"), "input_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("output_schema"), "output_schema")
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "parameters.$schema"), "parameters.$schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("cache_control"), "cache_control")
	return raw, true
}

// codexStripUnsupportedToolSchemaKeywords removes JSON Schema keywords rejected
// by official Codex endpoints while preserving normal data stored under the same
// names. Traversal follows schema-bearing keywords only, so a tool property whose
// name is "uniqueItems" remains intact.
func codexStripUnsupportedToolSchemaKeywords(schema []byte) ([]byte, bool) {
	if len(schema) == 0 || !bytes.Contains(schema, []byte(`"uniqueItems"`)) {
		return schema, false
	}

	decoder := json.NewDecoder(bytes.NewReader(schema))
	decoder.UseNumber()
	var value any
	if errDecode := decoder.Decode(&value); errDecode != nil {
		return schema, false
	}
	if !codexStripUnsupportedToolSchemaValue(value) {
		return schema, false
	}
	normalized, errEncode := json.Marshal(value)
	if errEncode != nil {
		return schema, false
	}
	return normalized, true
}

func codexStripUnsupportedToolSchemaValue(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}

	changed := false
	if _, exists := object["uniqueItems"]; exists {
		delete(object, "uniqueItems")
		changed = true
	}

	for _, key := range []string{
		"additionalItems", "additionalProperties", "contains", "contentSchema",
		"else", "if", "items", "not", "propertyNames", "then",
		"unevaluatedItems", "unevaluatedProperties",
	} {
		if child, exists := object[key]; exists && codexStripUnsupportedToolSchemaValue(child) {
			changed = true
		}
	}

	for _, key := range []string{
		"$defs", "definitions", "dependentSchemas", "patternProperties", "properties",
	} {
		if children, okChildren := object[key].(map[string]any); okChildren {
			for name, child := range children {
				if codexStripUnsupportedToolSchemaValue(child) {
					children[name] = child
					changed = true
				}
			}
		}
	}

	for _, key := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if children, okChildren := object[key].([]any); okChildren {
			for _, child := range children {
				if codexStripUnsupportedToolSchemaValue(child) {
					changed = true
				}
			}
		}
	}

	// The schema-bearing keywords above cover the forms accepted by Codex and
	// used by MCP tool definitions. Do not walk default/enum/const/example values:
	// those are user data, not schemas.
	return changed
}

func normalizeCodexFinalUpstreamNamespaceTool(tool gjson.Result) ([]byte, bool) {
	name := strings.TrimSpace(tool.Get("name").String())
	if name == "" {
		return nil, false
	}

	raw := []byte(tool.Raw)
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("type"), "type", "namespace")
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("name"), "name", name)
	if tools := tool.Get("tools"); tools.IsArray() {
		if rawTools, changed := normalizeCodexFinalUpstreamNamespaceToolsArray(tools); changed {
			raw, _ = helps.SetRawJSONBytes(raw, "tools", rawTools)
		}
	} else {
		raw = codexSetRawJSONIfDifferent(raw, tools, "tools", []byte("[]"))
	}
	raw = codexDeleteJSONIfExists(raw, tool.Get("input_schema"), "input_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("output_schema"), "output_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("parameters"), "parameters")
	raw = codexDeleteJSONIfExists(raw, tool.Get("strict"), "strict")
	raw = codexDeleteJSONIfExists(raw, tool.Get("defer_loading"), "defer_loading")
	raw = codexDeleteJSONIfExists(raw, tool.Get("cache_control"), "cache_control")
	return raw, true
}

func normalizeCodexFinalUpstreamNamespaceToolsArray(tools gjson.Result) ([]byte, bool) {
	items := make([][]byte, 0)
	changed := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		if !tool.IsObject() {
			changed = true
			return true
		}
		toolType := normalizeCodexFinalUpstreamToolType(tool.Get("type").String())
		if toolType == "" {
			if strings.TrimSpace(tool.Get("name").String()) == "" && !tool.Get("input_schema").Exists() && !tool.Get("parameters").Exists() {
				changed = true
				return true
			}
			toolType = "function"
		}
		var rawTool []byte
		var keep bool
		switch toolType {
		case "function":
			rawTool, keep = normalizeCodexFinalUpstreamFunctionTool(tool)
		case "custom":
			rawTool, keep = normalizeCodexFinalUpstreamCustomTool(tool)
		default:
			changed = true
			return true
		}
		if !keep {
			changed = true
			return true
		}
		if !codexRawJSONEqual(rawTool, []byte(tool.Raw)) {
			changed = true
		}
		items = append(items, rawTool)
		return true
	})
	if !changed {
		return nil, false
	}
	return codexRawJSONArray(items), true
}

func codexNormalizeFunctionToolDeferLoading(raw []byte) []byte {
	deferLoading := gjson.GetBytes(raw, "defer_loading")
	if !deferLoading.Exists() {
		return raw
	}
	if deferLoading.Type == gjson.True {
		return raw
	}
	if deferLoading.Type == gjson.String && strings.EqualFold(strings.TrimSpace(deferLoading.String()), "true") {
		return codexSetRawJSONIfDifferent(raw, deferLoading, "defer_loading", []byte("true"))
	}
	return codexDeleteJSONIfExists(raw, deferLoading, "defer_loading")
}

func normalizeCodexFinalUpstreamTypedTool(tool gjson.Result, toolType string) []byte {
	raw := []byte(tool.Raw)
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("type"), "type", toolType)
	raw = codexDeleteJSONIfExists(raw, tool.Get("output_schema"), "output_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("cache_control"), "cache_control")
	return raw
}

func normalizeCodexFinalUpstreamToolSearchTool(tool gjson.Result) []byte {
	raw := normalizeCodexFinalUpstreamTypedTool(tool, "tool_search")
	if execution := gjson.GetBytes(raw, "execution"); execution.Type != gjson.String || strings.TrimSpace(execution.String()) == "" {
		raw = codexSetJSONStringIfDifferent(raw, execution, "execution", "client")
	}
	if description := gjson.GetBytes(raw, "description"); description.Type != gjson.String || strings.TrimSpace(description.String()) == "" {
		raw = codexSetJSONStringIfDifferent(raw, description, "description", codexDefaultToolSearchDescription)
	}
	if parameters := gjson.GetBytes(raw, "parameters"); !codexToolSearchParametersValid(parameters) {
		raw = codexSetRawJSONIfDifferent(raw, parameters, "parameters", codexDefaultToolSearchParametersRaw)
	}
	return raw
}

func codexToolSearchParametersValid(parameters gjson.Result) bool {
	if !parameters.IsObject() {
		return false
	}
	if parameters.Get("type").Type != gjson.String || parameters.Get("type").String() != "object" {
		return false
	}
	query := parameters.Get("properties.query")
	if !query.IsObject() || query.Get("type").String() != "string" {
		return false
	}
	limit := parameters.Get("properties.limit")
	if !limit.IsObject() || limit.Get("type").String() != "number" {
		return false
	}
	requiredHasQuery := false
	required := parameters.Get("required")
	if !required.IsArray() {
		return false
	}
	required.ForEach(func(_, item gjson.Result) bool {
		if item.Type == gjson.String && item.String() == "query" {
			requiredHasQuery = true
			return false
		}
		return true
	})
	if !requiredHasQuery {
		return false
	}
	return parameters.Get("additionalProperties").Type == gjson.False
}

func normalizeCodexFinalUpstreamImageGenerationTool(tool gjson.Result) []byte {
	raw := normalizeCodexFinalUpstreamTypedTool(tool, "image_generation")
	if outputFormat := gjson.GetBytes(raw, "output_format"); outputFormat.Type != gjson.String || strings.TrimSpace(outputFormat.String()) == "" {
		raw = codexSetJSONStringIfDifferent(raw, outputFormat, "output_format", codexDefaultImageGenerationOutputFormat)
	}
	return raw
}

func normalizeCodexFinalUpstreamNamedTypedTool(tool gjson.Result, toolType string) ([]byte, bool) {
	name := strings.TrimSpace(tool.Get("name").String())
	if name == "" {
		return nil, false
	}
	raw := normalizeCodexFinalUpstreamTypedTool(tool, toolType)
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("name"), "name", name)
	return raw, true
}

func normalizeCodexFinalUpstreamCustomTool(tool gjson.Result) ([]byte, bool) {
	source := tool
	if strings.TrimSpace(tool.Get("name").String()) == "" {
		if nested := tool.Get("custom"); nested.IsObject() {
			source = nested
		}
	}

	name := strings.TrimSpace(source.Get("name").String())
	if name == "" {
		return nil, false
	}

	raw := []byte(tool.Raw)
	if source.Raw != tool.Raw {
		raw = []byte(source.Raw)
	}
	raw = codexSetJSONStringIfDifferent(raw, gjson.GetBytes(raw, "type"), "type", "custom")
	raw = codexSetJSONStringIfDifferent(raw, gjson.GetBytes(raw, "name"), "name", name)
	if description := gjson.GetBytes(raw, "description"); description.Type != gjson.String {
		raw = codexSetJSONStringIfDifferent(raw, description, "description", "")
	}
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "custom"), "custom")
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "input_schema"), "input_schema")
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "output_schema"), "output_schema")
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "parameters"), "parameters")
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "strict"), "strict")
	raw = codexNormalizeFunctionToolDeferLoading(raw)
	raw = codexDeleteJSONIfExists(raw, gjson.GetBytes(raw, "cache_control"), "cache_control")
	return raw, true
}

func normalizeCodexFinalUpstreamWebSearchTool(tool gjson.Result) []byte {
	raw := []byte(tool.Raw)
	raw = codexSetJSONStringIfDifferent(raw, tool.Get("type"), "type", "web_search")
	if !tool.Get("external_web_access").Exists() {
		raw, _ = helps.SetJSONBytes(raw, "external_web_access", false)
	}
	if allowedDomains := tool.Get("allowed_domains"); allowedDomains.Exists() && allowedDomains.IsArray() && !tool.Get("filters.allowed_domains").Exists() {
		raw, _ = helps.SetRawJSONBytes(raw, "filters.allowed_domains", []byte(allowedDomains.Raw))
	}
	raw = codexDeleteJSONIfExists(raw, tool.Get("name"), "name")
	raw = codexDeleteJSONIfExists(raw, tool.Get("input_schema"), "input_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("output_schema"), "output_schema")
	raw = codexDeleteJSONIfExists(raw, tool.Get("allowed_domains"), "allowed_domains")
	raw = codexDeleteJSONIfExists(raw, tool.Get("blocked_domains"), "blocked_domains")
	raw = codexDeleteJSONIfExists(raw, tool.Get("enabled"), "enabled")
	raw = codexDeleteJSONIfExists(raw, tool.Get("max_uses"), "max_uses")
	raw = codexDeleteJSONIfExists(raw, tool.Get("cache_control"), "cache_control")
	return raw
}

func normalizeCodexFinalUpstreamToolChoice(toolChoice gjson.Result) ([]byte, bool) {
	if toolChoice.Type == gjson.String {
		choice := strings.TrimSpace(toolChoice.String())
		switch {
		case choice == "" || strings.EqualFold(choice, "auto"):
			return []byte(`"auto"`), true
		case strings.EqualFold(choice, "none"):
			return []byte(`"none"`), true
		case strings.EqualFold(choice, "required"):
			return []byte(`"required"`), true
		case strings.EqualFold(choice, "any"):
			return []byte(`"required"`), true
		case strings.EqualFold(choice, "null"):
			return []byte(`"auto"`), true
		}
		return []byte(`"auto"`), true
	}
	if !toolChoice.IsObject() {
		return nil, false
	}

	choiceType := strings.TrimSpace(toolChoice.Get("type").String())
	switch {
	case choiceType == "" || strings.EqualFold(choiceType, "null") || strings.EqualFold(choiceType, "auto"):
		return []byte(`"auto"`), true
	case strings.EqualFold(choiceType, "none"):
		return []byte(`"none"`), true
	case strings.EqualFold(choiceType, "any"):
		return []byte(`"required"`), true
	case strings.EqualFold(choiceType, "required"):
		return []byte(`"required"`), true
	case strings.EqualFold(choiceType, "tool") || strings.EqualFold(choiceType, "function"):
		name := strings.TrimSpace(toolChoice.Get("name").String())
		if name == "" {
			name = strings.TrimSpace(toolChoice.Get("function.name").String())
		}
		if name == "" {
			return []byte(`"auto"`), true
		}
		return codexRawNamedToolObject("function", name), true
	case codexIsFinalUpstreamWebSearchToolType(choiceType):
		return []byte(`{"type":"web_search"}`), true
	case strings.EqualFold(choiceType, "image_generation"):
		return []byte(`{"type":"image_generation"}`), true
	case strings.EqualFold(choiceType, "custom"):
		name := strings.TrimSpace(toolChoice.Get("name").String())
		if name == "" {
			name = strings.TrimSpace(toolChoice.Get("custom.name").String())
		}
		if name == "" {
			return []byte(`"auto"`), true
		}
		return codexRawNamedToolObject("custom", name), true
	case strings.EqualFold(choiceType, "allowed_tools"):
		return normalizeCodexFinalUpstreamAllowedToolsChoice(toolChoice), true
	default:
		return []byte(`"auto"`), true
	}
}

func normalizeCodexFinalUpstreamAllowedToolsChoice(toolChoice gjson.Result) []byte {
	modeValue := strings.TrimSpace(toolChoice.Get("mode").String())
	mode := "auto"
	switch {
	case strings.EqualFold(modeValue, "required"):
		mode = "required"
	case strings.EqualFold(modeValue, "any"):
		mode = "required"
	}

	rawTools := []byte("[]")
	if tools := toolChoice.Get("tools"); tools.IsArray() {
		rawTools = normalizeCodexFinalUpstreamAllowedToolRefsArray(tools)
	}

	raw := make([]byte, 0, len(rawTools)+64)
	raw = append(raw, `{"type":"allowed_tools","mode":`...)
	raw = util.AppendJSONString(raw, mode)
	raw = append(raw, `,"tools":`...)
	raw = append(raw, rawTools...)
	raw = append(raw, '}')
	return raw
}

func normalizeCodexFinalUpstreamAllowedToolRefsArray(tools gjson.Result) []byte {
	raw := make([]byte, 0, len(tools.Raw))
	raw = append(raw, '[')
	first := true
	tools.ForEach(func(_, tool gjson.Result) bool {
		if rawTool, keep := normalizeCodexFinalUpstreamAllowedToolRef(tool); keep {
			if !first {
				raw = append(raw, ',')
			}
			raw = append(raw, rawTool...)
			first = false
		}
		return true
	})
	return append(raw, ']')
}

func normalizeCodexFinalUpstreamAllowedToolRef(tool gjson.Result) ([]byte, bool) {
	if !tool.IsObject() {
		return nil, false
	}

	toolType := normalizeCodexFinalUpstreamToolType(tool.Get("type").String())
	if toolType == "" || toolType == "function" || toolType == "tool" {
		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			name = strings.TrimSpace(tool.Get("function.name").String())
		}
		if name == "" {
			return nil, false
		}
		return codexRawNamedToolObject("function", name), true
	}

	switch toolType {
	case "web_search":
		return []byte(`{"type":"web_search"}`), true
	case "image_generation":
		return []byte(`{"type":"image_generation"}`), true
	case "tool_search":
		return []byte(`{"type":"tool_search"}`), true
	case "custom":
		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			name = strings.TrimSpace(tool.Get("custom.name").String())
		}
		if name == "" {
			return nil, false
		}
		return codexRawNamedToolObject("custom", name), true
	case "mcp":
		serverLabel := strings.TrimSpace(tool.Get("server_label").String())
		if serverLabel == "" {
			return nil, false
		}
		return codexRawMCPToolObject(serverLabel, strings.TrimSpace(tool.Get("name").String())), true
	case "namespace":
		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			return nil, false
		}
		return codexRawNamedToolObject("namespace", name), true
	case "file_search", "computer", "computer_use", "computer_use_preview", "code_interpreter", "shell", "apply_patch":
		return codexRawToolObject(toolType), true
	default:
		name := strings.TrimSpace(tool.Get("name").String())
		if name == "" {
			return nil, false
		}
		return codexRawNamedToolObject("function", name), true
	}
}

func codexRawToolObject(toolType string) []byte {
	raw := make([]byte, 0, len(toolType)+12)
	raw = append(raw, `{"type":`...)
	raw = util.AppendJSONString(raw, toolType)
	return append(raw, '}')
}

func codexRawNamedToolObject(toolType, name string) []byte {
	raw := make([]byte, 0, len(toolType)+len(name)+24)
	raw = append(raw, `{"type":`...)
	raw = util.AppendJSONString(raw, toolType)
	raw = append(raw, `,"name":`...)
	raw = util.AppendJSONString(raw, name)
	return append(raw, '}')
}

func codexRawMCPToolObject(serverLabel, name string) []byte {
	raw := make([]byte, 0, len(serverLabel)+len(name)+40)
	raw = append(raw, `{"type":"mcp","server_label":`...)
	raw = util.AppendJSONString(raw, serverLabel)
	if name != "" {
		raw = append(raw, `,"name":`...)
		raw = util.AppendJSONString(raw, name)
	}
	return append(raw, '}')
}

func normalizeCodexFinalUpstreamToolType(toolType string) string {
	toolType = strings.TrimSpace(toolType)
	switch {
	case toolType == "" || strings.EqualFold(toolType, "none") || strings.EqualFold(toolType, "null"):
		return ""
	case codexIsFinalUpstreamWebSearchToolType(toolType):
		return "web_search"
	case strings.EqualFold(toolType, "namespace"):
		return "namespace"
	case strings.EqualFold(toolType, "tool_search"):
		return "tool_search"
	case strings.EqualFold(toolType, "custom"):
		return "custom"
	case strings.EqualFold(toolType, "image_generation"):
		return "image_generation"
	case strings.EqualFold(toolType, "function"):
		return "function"
	case strings.EqualFold(toolType, "tool"):
		return "tool"
	case strings.EqualFold(toolType, "mcp"):
		return "mcp"
	case strings.EqualFold(toolType, "file_search"):
		return "file_search"
	case strings.EqualFold(toolType, "computer"):
		return "computer"
	case strings.EqualFold(toolType, "computer_use"):
		return "computer_use"
	case strings.EqualFold(toolType, "computer_use_preview"):
		return "computer_use_preview"
	case strings.EqualFold(toolType, "code_interpreter"):
		return "code_interpreter"
	case strings.EqualFold(toolType, "shell"):
		return "shell"
	case strings.EqualFold(toolType, "apply_patch"):
		return "apply_patch"
	default:
		return strings.ToLower(toolType)
	}
}

func codexIsFinalUpstreamWebSearchToolType(toolType string) bool {
	switch {
	case strings.EqualFold(toolType, "web_search"):
		return true
	case strings.EqualFold(toolType, "web_search_preview"):
		return true
	case strings.EqualFold(toolType, "web_search_preview_2025_03_11"):
		return true
	case strings.EqualFold(toolType, "web_search_20250305"):
		return true
	case strings.EqualFold(toolType, "web_search_20260209"):
		return true
	default:
		return false
	}
}

func codexRawJSONArray(items [][]byte) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	totalLen := 2 + len(items) - 1
	for _, item := range items {
		totalLen += len(bytes.TrimSpace(item))
	}
	buf := make([]byte, 0, totalLen)
	buf = append(buf, '[')
	for i, item := range items {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, bytes.TrimSpace(item)...)
	}
	buf = append(buf, ']')
	return buf
}

func codexRawJSONEqual(left, right []byte) bool {
	return bytes.Equal(bytes.TrimSpace(left), bytes.TrimSpace(right))
}

func codexSetJSONStringIfDifferent(raw []byte, current gjson.Result, path string, value string) []byte {
	if current.Exists() && current.Type == gjson.String && current.String() == value {
		return raw
	}
	updated, err := helps.SetJSONBytes(raw, path, value)
	if err != nil {
		return raw
	}
	return updated
}

func codexSetRawJSONIfDifferent(raw []byte, current gjson.Result, path string, value []byte) []byte {
	if current.Exists() && codexRawJSONEqual([]byte(current.Raw), value) {
		return raw
	}
	updated, err := helps.SetRawJSONBytes(raw, path, value)
	if err != nil {
		return raw
	}
	return updated
}

func codexDeleteJSONIfExists(raw []byte, current gjson.Result, path string) []byte {
	if !current.Exists() {
		return raw
	}
	updated, err := helps.DeleteJSONBytes(raw, path)
	if err != nil {
		return raw
	}
	return updated
}

func codexDefaultInstructionsFromBody(body []byte) string {
	if instructions := collectCodexInputInstructionText(gjson.GetBytes(body, "input")); instructions != "" {
		return instructions
	}
	return "You are a helpful assistant."
}

func collectCodexInputInstructionText(input gjson.Result) string {
	if !input.IsArray() && !input.IsObject() {
		return ""
	}

	var parts []string
	appendItem := func(item gjson.Result) {
		if item.Get("type").String() != "message" {
			return
		}
		role := item.Get("role").String()
		if role != "developer" && role != "system" {
			return
		}
		appendCodexInstructionContentText(&parts, item.Get("content"))
	}
	if input.IsObject() {
		appendItem(input)
		return strings.Join(parts, "\n\n")
	}
	input.ForEach(func(_, item gjson.Result) bool {
		appendItem(item)
		return true
	})
	return strings.Join(parts, "\n\n")
}

func appendCodexInstructionContentText(parts *[]string, content gjson.Result) {
	appendText := func(text string) {
		text = strings.TrimSpace(text)
		if text != "" {
			*parts = append(*parts, text)
		}
	}

	if content.Type == gjson.String {
		appendText(content.String())
		return
	}
	if !content.IsArray() {
		return
	}
	content.ForEach(func(_, part gjson.Result) bool {
		switch part.Get("type").String() {
		case "input_text", "text":
			appendText(part.Get("text").String())
		}
		return true
	})
}
