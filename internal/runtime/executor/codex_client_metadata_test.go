package executor

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func resetCodexWindowStateStore() {
	globalCodexWindowStateStore.reset()
}

func TestCodexAppendJSONStringEscapesJSONStrings(t *testing.T) {
	for _, value := range []string{
		"plain-ascii",
		`quote"backslash\`,
		"line\nfeed",
		"nul\x00byte",
		"unicode-雪",
	} {
		raw := codexAppendJSONString(nil, value)
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal(%q) error = %v", string(raw), err)
		}
		if decoded != value {
			t.Fatalf("decoded = %q, want %q; raw=%s", decoded, value, raw)
		}
	}
}

func TestCodexSetClientMetadataNormalizesEntriesOnce(t *testing.T) {
	body := []byte(`{"model":"gpt-5-codex","input":[]}`)
	entries := []codexClientMetadataEntry{
		{key: " duplicate ", value: " first "},
		{key: " keep ", value: " value "},
		{key: "duplicate", value: " second "},
		{key: "empty", value: "   "},
	}

	got := codexSetClientMetadata(body, entries, true)
	if value := gjson.GetBytes(got, "client_metadata.duplicate").String(); value != "second" {
		t.Fatalf("duplicate value = %q, want second; body=%s", value, got)
	}
	if value := gjson.GetBytes(got, "client_metadata.keep").String(); value != "value" {
		t.Fatalf("keep value = %q, want value; body=%s", value, got)
	}
	if gjson.GetBytes(got, "client_metadata.empty").Exists() {
		t.Fatalf("empty metadata entry should be omitted; body=%s", got)
	}
}

func TestCodexSetClientMetadataRecognizesEscapedFieldName(t *testing.T) {
	body := []byte(`{"client\u005fmetadata":{"keep":"value"}}`)
	got := codexSetClientMetadata(body, []codexClientMetadataEntry{{key: "added", value: "new"}}, true)

	if value := gjson.GetBytes(got, "client_metadata.keep").String(); value != "value" {
		t.Fatalf("existing escaped client_metadata value = %q, want value; body=%s", value, got)
	}
	if value := gjson.GetBytes(got, "client_metadata.added").String(); value != "new" {
		t.Fatalf("added client_metadata value = %q, want new; body=%s", value, got)
	}
	if bytes.Contains(got, []byte(`,"client_metadata":`)) {
		t.Fatalf("escaped client_metadata key was duplicated; body=%s", got)
	}
}
