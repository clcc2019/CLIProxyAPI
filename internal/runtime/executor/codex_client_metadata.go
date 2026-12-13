package executor

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	codexHeaderInstallationID    = "X-Codex-Installation-Id"
	codexHeaderWindowID          = "X-Codex-Window-Id"
	codexHeaderParentThreadID    = "X-Codex-Parent-Thread-Id"
	codexHeaderMemgenRequest     = "X-OpenAI-Memgen-Request"
	codexWireHeaderMemgenRequest = "X-Openai-Memgen-Request"

	codexClientMetadataInstallationID  = "x-codex-installation-id"
	codexClientMetadataSessionID       = "session_id"
	codexClientMetadataThreadID        = "thread_id"
	codexClientMetadataTurnID          = "turn_id"
	codexClientMetadataWindowID        = "x-codex-window-id"
	codexClientMetadataParentThreadID  = "x-codex-parent-thread-id"
	codexClientMetadataSubagent        = "x-openai-subagent"
	codexClientMetadataTurnMetadata    = "x-codex-turn-metadata"
	codexWSClientMetadataTraceparent   = "ws_request_header_traceparent"
	codexWSClientMetadataTracestate    = "ws_request_header_tracestate"
	codexWSClientMetadataResponsesLite = "ws_request_header_x_openai_internal_codex_responses_lite"
)

var (
	codexClientMetadataJSONField = []byte(`"client_metadata"`)
)

// codexGinHeadersCtxKey is the typed context key under which a resolved
// http.Header (from the inbound gin request) is cached for the lifetime of the
// per-request hot path. Using a typed zero-size struct avoids collisions with
// the untyped "gin" string key that the gin middleware itself uses.
type codexGinHeadersCtxKey struct{}

// contextWithCachedCodexGinHeaders returns ctx annotated with a cached copy of
// the gin request headers. The cache is a no-op when ctx already carries one
// or when no gin request is in scope, so it is safe to call at every prepare
// entry point without checking first.
func contextWithCachedCodexGinHeaders(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	if _, ok := ctx.Value(codexGinHeadersCtxKey{}).(http.Header); ok {
		return ctx
	}
	headers := codexGinHeadersFromContextUncached(ctx)
	if headers == nil {
		return ctx
	}
	return context.WithValue(ctx, codexGinHeadersCtxKey{}, headers)
}

func codexGinHeadersFromContext(ctx context.Context) http.Header {
	if ctx == nil {
		return nil
	}
	if cached, ok := ctx.Value(codexGinHeadersCtxKey{}).(http.Header); ok {
		return cached
	}
	return codexGinHeadersFromContextUncached(ctx)
}

func codexGinHeadersFromContextUncached(ctx context.Context) http.Header {
	if ctx == nil {
		return nil
	}
	ginCtx, ok := ctx.Value("gin").(*gin.Context)
	if !ok || ginCtx == nil || ginCtx.Request == nil {
		return nil
	}
	return ginCtx.Request.Header
}

func codexResetRequestBody(req *http.Request, body []byte) {
	if req == nil {
		return
	}
	req.Body = newCodexRequestBody(body)
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return newCodexRequestBody(body), nil
	}
}

type codexRequestBody struct {
	bytes.Reader
}

func newCodexRequestBody(body []byte) *codexRequestBody {
	reader := &codexRequestBody{}
	reader.Reset(body)
	return reader
}

func (*codexRequestBody) Close() error { return nil }

type codexClientMetadataEntry struct {
	key   string
	value string
}

func codexSetClientMetadataString(body []byte, key string, value string, overwrite bool) []byte {
	if len(bytes.TrimSpace(body)) == 0 {
		return body
	}
	return codexSetClientMetadata(body, []codexClientMetadataEntry{{key: key, value: value}}, overwrite)
}

func codexSetClientMetadata(body []byte, entries []codexClientMetadataEntry, overwrite bool) []byte {
	entries = codexNormalizeClientMetadataEntries(entries)
	return codexSetClientMetadataNormalized(body, entries, overwrite)
}

func codexSetClientMetadataNormalized(body []byte, entries []codexClientMetadataEntry, overwrite bool) []byte {
	if len(entries) == 0 {
		return body
	}
	if overwrite && !codexBodyMayContainClientMetadata(body) {
		if updated, ok := codexAppendTopLevelClientMetadataObject(body, entries); ok {
			return updated
		}
	}
	metadata := codexGJSONGetImmutableBytes(body, "client_metadata")
	if overwrite && (!metadata.Exists() || metadata.Type == gjson.Null || !metadata.IsObject()) {
		if !metadata.Exists() {
			if updated, ok := codexAppendTopLevelClientMetadataObject(body, entries); ok {
				return updated
			}
		}
		if metadataBody, ok := codexBuildClientMetadataObject(entries); ok {
			if updated, ok := codexReplaceClientMetadataRaw(body, metadata, metadataBody); ok {
				return updated
			}
			if updated, errSet := sjson.SetRawBytes(body, "client_metadata", metadataBody); errSet == nil {
				return updated
			}
		}
	}
	if overwrite && metadata.IsObject() {
		if updated, changed, ok := codexReplaceMergedClientMetadataObject(body, metadata, entries); ok {
			if !changed {
				return body
			}
			return updated
		}
		if metadataBody, ok := codexBuildMergedClientMetadataObject(metadata, entries); ok {
			if updated, ok := codexReplaceClientMetadataRaw(body, metadata, metadataBody); ok {
				return updated
			}
			if updated, errSet := sjson.SetRawBytes(body, "client_metadata", metadataBody); errSet == nil {
				return updated
			}
		}
	}

	metadataBody, existingKeys, changed := codexClientMetadataStringMapRaw(metadata, !overwrite)
	// existingKeys captures the keys already present in the existing metadata
	// object, so the loop below can skip them without parsing metadataBody
	// once per entry. Only populated when we actually need to respect existing
	// values (overwrite == false), otherwise existence checks are unnecessary.
	for _, entry := range entries {
		if !overwrite && existingKeys != nil {
			if _, ok := existingKeys[entry.key]; ok {
				continue
			}
		}
		updated, errSet := sjson.SetBytes(metadataBody, entry.key, entry.value)
		if errSet != nil {
			continue
		}
		metadataBody = updated
		if existingKeys != nil {
			existingKeys[entry.key] = struct{}{}
		}
		changed = true
	}
	if !changed {
		return body
	}
	if !metadata.Exists() {
		if updated, ok := codexAppendTopLevelRawField(body, "client_metadata", metadataBody); ok {
			return updated
		}
	}
	updated, errSet := sjson.SetRawBytes(body, "client_metadata", metadataBody)
	if errSet != nil {
		return body
	}
	return updated
}

// codexBodyMayContainClientMetadata cheaply proves absence for the common
// unescaped-key case. A backslash keeps the full gjson lookup enabled because
// JSON object keys such as "client\u005fmetadata" are semantically equivalent.
func codexBodyMayContainClientMetadata(body []byte) bool {
	return bytes.Contains(body, codexClientMetadataJSONField) || bytes.IndexByte(body, '\\') >= 0
}

func codexReplaceClientMetadataRaw(body []byte, metadata gjson.Result, metadataBody []byte) ([]byte, bool) {
	start, end, ok := codexJSONResultRawRange(body, metadata)
	if !ok {
		return nil, false
	}
	updated := make([]byte, 0, len(body)-len(metadata.Raw)+len(metadataBody))
	updated = append(updated, body[:start]...)
	updated = append(updated, metadataBody...)
	updated = append(updated, body[end:]...)
	return updated, true
}

func codexAppendTopLevelClientMetadataObject(body []byte, entries []codexClientMetadataEntry) ([]byte, bool) {
	fieldCount, fieldsCap := codexClientMetadataOverrideFieldsCapacity(entries)
	if fieldCount == 0 {
		return nil, false
	}
	trimmed, suffix, hasFields, ok := codexPrepareTopLevelObjectAppend(body)
	if !ok {
		return nil, false
	}

	extra := codexJSONStringCapacity("client_metadata") + fieldsCap + 3
	if hasFields {
		extra++
	}
	updated := make([]byte, 0, len(body)+extra)
	updated = append(updated, trimmed[:len(trimmed)-1]...)
	if hasFields {
		updated = append(updated, ',')
	}
	updated = codexAppendJSONString(updated, "client_metadata")
	updated = append(updated, ':', '{')
	wrote := false
	for _, entry := range entries {
		if wrote {
			updated = append(updated, ',')
		}
		updated = codexAppendJSONString(updated, entry.key)
		updated = append(updated, ':')
		updated = codexAppendJSONString(updated, entry.value)
		wrote = true
	}
	updated = append(updated, '}', '}')
	updated = append(updated, suffix...)
	return updated, true
}

func codexReplaceMergedClientMetadataObject(body []byte, metadata gjson.Result, entries []codexClientMetadataEntry) ([]byte, bool, bool) {
	overrideCount, overrideCap := codexClientMetadataOverrideFieldsCapacity(entries)
	if overrideCount == 0 && (!metadata.Exists() || !metadata.IsObject()) {
		return nil, false, false
	}
	start, end, ok := codexJSONResultRawRange(body, metadata)
	if !ok {
		return nil, false, false
	}

	updated := make([]byte, 0, len(body)-len(metadata.Raw)+len(metadata.Raw)+overrideCap)
	updated = append(updated, body[:start]...)
	updated = append(updated, '{')
	wrote := false
	changed := overrideCount > 0
	appendFieldRaw := func(key string, rawValue string) {
		if wrote {
			updated = append(updated, ',')
		}
		updated = codexAppendJSONString(updated, key)
		updated = append(updated, ':')
		updated = append(updated, rawValue...)
		wrote = true
	}
	appendFieldString := func(key string, value string) {
		if wrote {
			updated = append(updated, ',')
		}
		updated = codexAppendJSONString(updated, key)
		updated = append(updated, ':')
		updated = codexAppendJSONString(updated, value)
		wrote = true
	}

	metadata.ForEach(func(key, value gjson.Result) bool {
		keyString := key.String()
		if _, overwritten := codexClientMetadataOverrideValue(entries, keyString); overwritten {
			changed = true
			return true
		}
		if value.Type != gjson.String {
			changed = true
			return true
		}
		rawValue := value.Raw
		if rawValue == "" {
			appendFieldString(keyString, value.String())
			return true
		}
		appendFieldRaw(keyString, rawValue)
		return true
	})
	for _, entry := range entries {
		appendFieldString(entry.key, entry.value)
	}
	updated = append(updated, '}')
	updated = append(updated, body[end:]...)
	return updated, changed, true
}

func codexBuildClientMetadataObject(entries []codexClientMetadataEntry) ([]byte, bool) {
	if len(entries) == 0 {
		return nil, false
	}
	totalLen := 2
	for _, entry := range entries {
		totalLen += len(entry.key) + len(entry.value) + 8
	}
	body := make([]byte, 0, totalLen)
	body = append(body, '{')
	wrote := false
	for _, entry := range entries {
		if wrote {
			body = append(body, ',')
		}
		body = codexAppendJSONString(body, entry.key)
		body = append(body, ':')
		body = codexAppendJSONString(body, entry.value)
		wrote = true
	}
	if !wrote {
		return nil, false
	}
	body = append(body, '}')
	return body, true
}

func codexBuildMergedClientMetadataObject(metadata gjson.Result, entries []codexClientMetadataEntry) ([]byte, bool) {
	overrideCount, overrideCap := codexClientMetadataOverrideFieldsCapacity(entries)
	if overrideCount == 0 && (!metadata.Exists() || !metadata.IsObject()) {
		return nil, false
	}

	body := make([]byte, 0, len(metadata.Raw)+overrideCap)
	body = append(body, '{')
	wrote := false
	changed := overrideCount > 0
	appendFieldRaw := func(key string, rawValue string) {
		if wrote {
			body = append(body, ',')
		}
		body = codexAppendJSONString(body, key)
		body = append(body, ':')
		body = append(body, rawValue...)
		wrote = true
	}
	appendFieldString := func(key string, value string) {
		if wrote {
			body = append(body, ',')
		}
		body = codexAppendJSONString(body, key)
		body = append(body, ':')
		body = codexAppendJSONString(body, value)
		wrote = true
	}

	metadata.ForEach(func(key, value gjson.Result) bool {
		keyString := key.String()
		if _, overwritten := codexClientMetadataOverrideValue(entries, keyString); overwritten {
			changed = true
			return true
		}
		if value.Type != gjson.String {
			changed = true
			return true
		}
		rawValue := value.Raw
		if rawValue == "" {
			appendFieldString(keyString, value.String())
			return true
		}
		appendFieldRaw(keyString, rawValue)
		return true
	})
	for _, entry := range entries {
		appendFieldString(entry.key, entry.value)
	}
	body = append(body, '}')
	if !changed {
		return nil, false
	}
	return body, true
}

func codexClientMetadataOverrideFieldsCapacity(entries []codexClientMetadataEntry) (int, int) {
	capacity := 0
	for i, entry := range entries {
		if i > 0 {
			capacity++
		}
		capacity += codexJSONStringCapacity(entry.key) + codexJSONStringCapacity(entry.value) + 1
	}
	return len(entries), capacity
}

func codexClientMetadataOverrideValue(entries []codexClientMetadataEntry, key string) (string, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", false
	}
	for _, entry := range entries {
		if entry.key == key {
			return entry.value, true
		}
	}
	return "", false
}

func codexNormalizeClientMetadataEntries(entries []codexClientMetadataEntry) []codexClientMetadataEntry {
	write := 0
	for i, entry := range entries {
		key := strings.TrimSpace(entry.key)
		value := strings.TrimSpace(entry.value)
		if key == "" || value == "" || codexClientMetadataHasLaterOverride(entries, i, key) {
			continue
		}
		entries[write] = codexClientMetadataEntry{key: key, value: value}
		write++
	}
	return entries[:write]
}

func codexClientMetadataHasLaterOverride(entries []codexClientMetadataEntry, index int, key string) bool {
	key = strings.TrimSpace(key)
	for i := index + 1; i < len(entries); i++ {
		if strings.TrimSpace(entries[i].key) == key && strings.TrimSpace(entries[i].value) != "" {
			return true
		}
	}
	return false
}

func codexClientMetadataStringMapRaw(metadata gjson.Result, collectExistingKeys bool) ([]byte, map[string]struct{}, bool) {
	var existingKeys map[string]struct{}
	if collectExistingKeys {
		existingKeys = make(map[string]struct{})
	}
	if !metadata.Exists() || metadata.Type == gjson.Null {
		return []byte(`{}`), existingKeys, false
	}
	if !metadata.IsObject() {
		return []byte(`{}`), existingKeys, true
	}

	buf := make([]byte, 0, len(metadata.Raw)+2)
	buf = append(buf, '{')
	first := true
	changed := false
	metadata.ForEach(func(key, value gjson.Result) bool {
		keyString := key.String()
		if value.Type != gjson.String {
			changed = true
			return true
		}
		if !first {
			buf = append(buf, ',')
		}
		buf = codexAppendJSONString(buf, keyString)
		buf = append(buf, ':')
		buf = codexAppendJSONString(buf, value.String())
		if existingKeys != nil {
			existingKeys[keyString] = struct{}{}
		}
		first = false
		return true
	})
	buf = append(buf, '}')
	return buf, existingKeys, changed
}

func codexAppendJSONString(dst []byte, value string) []byte {
	originalLen := len(dst)
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 0x80 {
			return strconv.AppendQuote(dst[:originalLen], value)
		}
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		dst = append(dst, value[start:i]...)
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			const hex = "0123456789abcdef"
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0x0f])
		}
		start = i + 1
	}
	dst = append(dst, value[start:]...)
	dst = append(dst, '"')
	return dst
}

func codexJSONStringCapacity(value string) int {
	capacity := len(value) + 2
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			capacity++
		default:
			if c < 0x20 {
				capacity += 5
			}
		}
	}
	return capacity
}
