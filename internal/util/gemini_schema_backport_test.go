package util

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiSchemaNormalizesTupleItems(t *testing.T) {
	input := `{"type":"object","properties":{"pair":{"type":"array","items":[{"type":"string"},{"type":"number"}]}}}`
	out := CleanJSONSchemaForGemini(input)
	items := gjson.Get(out, "properties.pair.items")
	if !items.IsObject() {
		t.Fatalf("items must normalize to an object for native Gemini schema: %s", out)
	}
	if !items.Get("anyOf").IsArray() && !items.Get("type").Exists() {
		t.Fatalf("normalized items lost their schema shape: %s", out)
	}
}

func TestGeminiSchemaUppercaseObjectPlaceholder(t *testing.T) {
	for _, input := range []string{
		`{"type":"OBJECT"}`,
		`{"type":"OBJECT","properties":{}}`,
	} {
		out := CleanJSONSchemaForAntigravity(input)
		if got := gjson.Get(out, "properties.reason.type").String(); got != "string" {
			t.Fatalf("uppercase object placeholder type = %q in %s", got, out)
		}
		required := gjson.Get(out, "required").Array()
		if len(required) != 1 || required[0].String() != "reason" {
			t.Fatalf("uppercase object required = %s in %s", gjson.Get(out, "required").Raw, out)
		}
	}
}

func TestAntigravitySchemaDropsUnsupportedKeywords(t *testing.T) {
	input := `{"type":"object","minProperties":1,"maxProperties":5,"properties":{"tags":{"type":"array","prefixItems":[{"type":"string"}]}}}`
	for name, clean := range map[string]func(string) string{
		"antigravity": CleanJSONSchemaForAntigravity,
		"tool":        func(schema string) string { return CleanJSONSchemaForAntigravityTool(schema, false) },
		"claude-tool": func(schema string) string { return CleanJSONSchemaForAntigravityClaudeTool(schema, true) },
		"response":    CleanJSONSchemaForAntigravityResponse,
	} {
		t.Run(name, func(t *testing.T) {
			out := clean(input)
			for _, path := range []string{"minProperties", "maxProperties", "properties.tags.prefixItems"} {
				if gjson.Get(out, path).Exists() {
					t.Fatalf("unsupported keyword %s survived: %s", path, out)
				}
			}
			description := gjson.Get(out, "description").String()
			if !strings.Contains(description, "minProperties: 1") || !strings.Contains(description, "maxProperties: 5") {
				t.Fatalf("object constraints were not retained as hints: %s", out)
			}
		})
	}
}

func TestGeminiSchemaPreservesLiteralKeywordPropertyNames(t *testing.T) {
	input := `{"type":"object","properties":{"const":{"type":"string","const":"literal"},"enum":{"type":"string","enum":["a","b"]},"additionalProperties":{"type":"boolean","additionalProperties":false}}}`
	out := CleanJSONSchemaForGemini(input)
	for _, name := range []string{"const", "enum", "additionalProperties"} {
		if !gjson.Get(out, "properties."+name).Exists() {
			t.Fatalf("literal property %q was removed: %s", name, out)
		}
	}
}
