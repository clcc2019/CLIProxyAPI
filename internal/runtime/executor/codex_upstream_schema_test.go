package executor

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestNormalizeCodexFinalUpstreamFunctionToolStripsUniqueItems(t *testing.T) {
	tool := gjson.Parse(`{
		"type":"function",
		"name":"ask_user",
		"description":"Ask a structured question.",
		"parameters":{
			"type":"object",
			"properties":{
				"question":{"type":"string"},
				"options":{
					"type":"array",
					"items":{"type":"string"},
					"uniqueItems":true
				},
				"uniqueItems":{"type":"boolean"},
				"user_data":{
					"type":"object",
					"default":{"uniqueItems":true},
					"enum":[{"uniqueItems":false}]
				}
			},
			"required":["question"]
		}
	}`)

	raw, keep := normalizeCodexFinalUpstreamFunctionTool(tool)
	if !keep {
		t.Fatal("function tool should be kept")
	}
	parameters := gjson.GetBytes(raw, "parameters")
	if parameters.Get("properties.options.uniqueItems").Exists() {
		t.Fatalf("schema keyword uniqueItems was not removed: %s", parameters.Raw)
	}
	if got := parameters.Get("properties.options.type").String(); got != "array" {
		t.Fatalf("options.type = %q, want array", got)
	}
	if got := parameters.Get("properties.options.items.type").String(); got != "string" {
		t.Fatalf("options.items.type = %q, want string", got)
	}
	if got := parameters.Get("properties.uniqueItems.type").String(); got != "boolean" {
		t.Fatalf("literal uniqueItems property was modified: %s", parameters.Get("properties.uniqueItems").Raw)
	}
	if got := parameters.Get("properties.user_data.default.uniqueItems"); got.Type != gjson.True {
		t.Fatalf("default value was modified: %s", parameters.Get("properties.user_data.default").Raw)
	}
	if got := parameters.Get("properties.user_data.enum.0.uniqueItems"); got.Type != gjson.False {
		t.Fatalf("enum value was modified: %s", parameters.Get("properties.user_data.enum.0").Raw)
	}
}

func TestCodexStripUnsupportedToolSchemaKeywordsHandlesSchemaComposition(t *testing.T) {
	schema := []byte(`{
		"type":"object",
		"properties":{"choice":{"oneOf":[
			{"type":"array","uniqueItems":true,"items":{"type":"string"}},
			{"allOf":[{"type":"array","uniqueItems":false}]}
		]}},
		"$defs":{"row":{"type":"array","uniqueItems":true}},
		"default":{"uniqueItems":true},
		"enum":[{"uniqueItems":false}]
	}`)

	got, changed := codexStripUnsupportedToolSchemaKeywords(schema)
	if !changed {
		t.Fatal("expected schema to change")
	}
	if result := gjson.ParseBytes(got); result.Get("properties.choice.oneOf.0.uniqueItems").Exists() ||
		result.Get("properties.choice.oneOf.1.allOf.0.uniqueItems").Exists() ||
		result.Get("$defs.row.uniqueItems").Exists() {
		t.Fatalf("nested schema keyword uniqueItems was not removed: %s", got)
	}
	if result := gjson.ParseBytes(got); result.Get("default.uniqueItems").Type != gjson.True ||
		result.Get("enum.0.uniqueItems").Type != gjson.False {
		t.Fatalf("literal user data was modified: %s", got)
	}

	again, changedAgain := codexStripUnsupportedToolSchemaKeywords(got)
	if changedAgain || string(again) != string(got) {
		t.Fatalf("normalization is not idempotent: before=%s after=%s", got, again)
	}
}
