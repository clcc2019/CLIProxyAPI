package claude

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeRequestToGeminiDocumentSources(t *testing.T) {
	input := []byte(`{
		"model":"m",
		"messages":[
			{"role":"user","content":"history"},
			{"role":"assistant","content":"reply"},
			{"role":"user","content":[
				{"type":"document","title":"note.txt","context":"secret note","source":{"type":"text","data":"ORANGE-42"}},
				{"type":"text","text":"What is the secret?"}
			]}
		]
	}`)

	output := ConvertClaudeRequestToGemini("m", input, false)
	parts := gjson.GetBytes(output, "contents.2.parts").Array()
	if len(parts) != 2 {
		t.Fatalf("parts = %s", gjson.GetBytes(output, "contents.2.parts").Raw)
	}
	text := parts[0].Get("text").String()
	if !strings.Contains(text, "note.txt") || !strings.Contains(text, "secret note") || !strings.Contains(text, "ORANGE-42") {
		t.Fatalf("document metadata/text lost: %q", text)
	}

	contentInput := []byte(`{
		"model":"m",
		"messages":[{"role":"user","content":[
			{"type":"document","title":"bundle","source":{"type":"content","content":[
				{"type":"text","text":"inside document"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}
			]}}
		]}]
	}`)
	contentOutput := ConvertClaudeRequestToGemini("m", contentInput, false)
	contentParts := gjson.GetBytes(contentOutput, "contents.0.parts").Array()
	if len(contentParts) < 3 {
		t.Fatalf("content parts = %s", gjson.GetBytes(contentOutput, "contents.0.parts").Raw)
	}
	if got := contentParts[2].Get("inline_data.mime_type").String(); got != "image/png" {
		t.Fatalf("nested image mime = %q, output=%s", got, contentOutput)
	}
}
