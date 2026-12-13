package common

import (
	"strings"

	"github.com/tidwall/gjson"
)

// ClaudeMaxTokensRaw preserves the native JSON number token for max_tokens,
// including zero and values above any Gemini-specific output cap.
func ClaudeMaxTokensRaw(value gjson.Result) (string, bool) {
	if !value.Exists() || value.Type != gjson.Number || value.Raw == "" {
		return "", false
	}
	return value.Raw, true
}

// ClaudeStopSequences extracts non-empty string stop sequences.
func ClaudeStopSequences(value gjson.Result) []string {
	if !value.IsArray() {
		return nil
	}
	sequences := make([]string, 0, len(value.Array()))
	for _, item := range value.Array() {
		if item.Type == gjson.String && item.String() != "" {
			sequences = append(sequences, item.String())
		}
	}
	if len(sequences) == 0 {
		return nil
	}
	return sequences
}

// ClaudeOutputJSONSchema returns the schema object from a Claude json_schema
// output format declaration.
func ClaudeOutputJSONSchema(format gjson.Result) (gjson.Result, bool) {
	if !format.IsObject() || !strings.EqualFold(strings.TrimSpace(format.Get("type").String()), "json_schema") {
		return gjson.Result{}, false
	}
	schema := format.Get("schema")
	if !schema.IsObject() {
		return gjson.Result{}, false
	}
	return schema, true
}

// RequestModelName returns the client-visible model name from the original
// request, falling back to the translated request when necessary.
func RequestModelName(originalRequestRawJSON, requestRawJSON []byte) string {
	for _, rawJSON := range [][]byte{originalRequestRawJSON, requestRawJSON} {
		if modelName := requestModelName(rawJSON); modelName != "" {
			return modelName
		}
	}
	return ""
}

func requestModelName(rawJSON []byte) string {
	if len(rawJSON) == 0 || !gjson.ValidBytes(rawJSON) {
		return ""
	}

	root := gjson.ParseBytes(rawJSON)
	for _, path := range []string{"model", "request.model"} {
		model := root.Get(path)
		if model.Type == gjson.String && strings.TrimSpace(model.String()) != "" {
			return model.String()
		}
	}
	return ""
}
