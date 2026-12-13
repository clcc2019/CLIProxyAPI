package claude

import (
	"context"
	"testing"

	"github.com/tidwall/gjson"
)

func TestClaudeToGeminiToolResultPreservesIdentityErrorAndImages(t *testing.T) {
	input := []byte(`{
		"model":"gemini-3-pro",
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_123","name":"inspect","input":{"path":"README.md"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_123","is_error":true,"content":[
				{"type":"text","text":"permission denied"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}}
			]}]}
		]
	}`)
	out := ConvertClaudeRequestToGemini("gemini-3-pro", input, false)
	call := gjson.GetBytes(out, "contents.0.parts.0.functionCall")
	if call.Get("id").String() != "toolu_123" || call.Get("name").String() != "inspect" {
		t.Fatalf("function call identity lost: %s", call.Raw)
	}
	response := gjson.GetBytes(out, "contents.1.parts.0.functionResponse")
	if response.Get("id").String() != "toolu_123" || response.Get("name").String() != "inspect" {
		t.Fatalf("function response identity lost: %s", response.Raw)
	}
	if response.Get("response.error.text").String() != "permission denied" {
		t.Fatalf("is_error was not preserved: %s", response.Raw)
	}
	if response.Get("parts.0.inlineData.mimeType").String() != "image/png" || response.Get("parts.0.inlineData.data").String() != "aW1n" {
		t.Fatalf("nested tool-result image lost: %s", response.Raw)
	}
}

func TestGeminiToClaudeNonStreamPreservesSignatureAndToolID(t *testing.T) {
	request := []byte(`{"tools":[{"name":"inspect","description":"inspect","input_schema":{"type":"object"}}]}`)
	upstream := []byte(`{"responseId":"resp_1","modelVersion":"gemini-3-pro","candidates":[{"content":{"role":"model","parts":[
		{"text":"thinking","thought":true,"thoughtSignature":"sig_123"},
		{"text":"checking"},
		{"functionCall":{"id":"toolu_123","name":"inspect","args":{"path":"README.md"}}}
	]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`)
	out := ConvertGeminiResponseToClaudeNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	if got := gjson.GetBytes(out, "content.0.type").String(); got != "thinking" {
		t.Fatalf("first block type = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "content.0.signature").String(); got != "sig_123" {
		t.Fatalf("thinking signature = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "content.1.text").String(); got != "checking" {
		t.Fatalf("visible text = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "content.2.id").String(); got != "toolu_123" {
		t.Fatalf("tool use id = %q: %s", got, out)
	}
}

func TestClaudeToGeminiThinkingSignatureReplay(t *testing.T) {
	input := []byte(`{
		"model":"gemini-3-pro",
		"messages":[{"role":"assistant","content":[
			{"type":"thinking","thinking":"considering","signature":"skip_thought_signature_validator"},
			{"type":"text","text":"answer"}
		]}]
	}`)
	out := ConvertClaudeRequestToGemini("gemini-3-pro", input, false)
	thought := gjson.GetBytes(out, "contents.0.parts.0")
	if !thought.Get("thought").Bool() || thought.Get("text").String() != "considering" {
		t.Fatalf("thinking block lost: %s", thought.Raw)
	}
	if thought.Get("thoughtSignature").String() == "" {
		t.Fatalf("thinking signature lost: %s", thought.Raw)
	}
}
