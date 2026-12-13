package claude

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeRequestToAntigravityToolResultDocument(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{
			name:    "array text and pdf",
			content: `[{"type":"text","text":"Loaded sample.pdf"},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}]`,
		},
		{
			name:    "array pdf only",
			content: `[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}]`,
		},
		{
			name:    "object pdf",
			content: `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte(fmt.Sprintf(`{
				"model":"claude-sonnet-4-6",
				"messages":[
					{"role":"assistant","content":[{"type":"tool_use","id":"call_pdf","name":"read_file","input":{}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_pdf","content":%s}]}
				]
			}`, tt.content))

			output := ConvertClaudeRequestToAntigravity("claude-sonnet-4-6", input, false)
			functionResponse := gjson.GetBytes(output, "request.contents.1.parts.0.functionResponse")
			if !functionResponse.Exists() {
				t.Fatalf("functionResponse missing: %s", output)
			}
			inlineData := functionResponse.Get("parts.0.inlineData")
			if got := inlineData.Get("mimeType").String(); got != "application/pdf" {
				t.Fatalf("inlineData.mimeType = %q, want application/pdf; response=%s", got, functionResponse.Raw)
			}
			if got := inlineData.Get("data").String(); got != "JVBERi0xLjQK" {
				t.Fatalf("inlineData.data = %q", got)
			}
			if gjson.GetBytes(output, "request.contents.1.parts.0.functionResponse.response.result").Raw == "JVBERi0xLjQK" {
				t.Fatalf("base64 document leaked into response.result: %s", functionResponse.Raw)
			}
		})
	}
}

func TestConvertClaudeRequestToAntigravityUserTurnDocumentSources(t *testing.T) {
	input := []byte(`{
		"model":"claude-sonnet-4-6",
		"messages":[
			{"role":"user","content":"history"},
			{"role":"assistant","content":"reply"},
			{"role":"user","content":[
				{"type":"document","title":"note.txt","context":"secret note","source":{"type":"text","data":"ORANGE-42"}},
				{"type":"text","text":"What is the secret?"}
			]}
		]
	}`)

	output := ConvertClaudeRequestToAntigravity("claude-sonnet-4-6", input, false)
	parts := gjson.GetBytes(output, "request.contents.2.parts").Array()
	if len(parts) != 2 {
		t.Fatalf("parts = %s", gjson.GetBytes(output, "request.contents.2.parts").Raw)
	}
	text := parts[0].Get("text").String()
	if !strings.Contains(text, "note.txt") || !strings.Contains(text, "secret note") || !strings.Contains(text, "ORANGE-42") {
		t.Fatalf("document metadata/text lost: %q", text)
	}

	contentInput := []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":[{"type":"document","title":"bundle","source":{"type":"content","content":[{"type":"text","text":"inside document"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}]}}]}]}`)
	contentOutput := ConvertClaudeRequestToAntigravity("claude-sonnet-4-6", contentInput, false)
	contentParts := gjson.GetBytes(contentOutput, "request.contents.0.parts").Array()
	if len(contentParts) < 3 {
		t.Fatalf("content parts = %s", gjson.GetBytes(contentOutput, "request.contents.0.parts").Raw)
	}
	if got := contentParts[2].Get("inlineData.mimeType").String(); got != "image/png" {
		t.Fatalf("nested image mime = %q, output=%s", got, contentOutput)
	}
}
