package claude

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeRequestToOpenAIRelaysToolResultDocument(t *testing.T) {
	input := []byte(`{
		"model":"gpt-5",
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"call_pdf","name":"read_file","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_pdf","content":[
				{"type":"text","text":"Loaded sample.pdf"},
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}
			]}]}
		]
	}`)

	output := ConvertClaudeRequestToOpenAI("gpt-5", input, false)
	toolMessage := gjson.GetBytes(output, `messages.#(role=="tool")`)
	if got := toolMessage.Get("content").String(); got != "Loaded sample.pdf" {
		t.Fatalf("tool content = %q, want text result; output=%s", got, output)
	}

	userMessage := gjson.GetBytes(output, `messages.#(role=="user")`)
	if got := userMessage.Get("content.0.text").String(); got != claudeToolResultDocumentRelayNotice {
		t.Fatalf("relay notice = %q; user=%s", got, userMessage.Raw)
	}
	filePart := userMessage.Get("content.1")
	if got := filePart.Get("type").String(); got != "file" {
		t.Fatalf("relay part type = %q; part=%s", got, filePart.Raw)
	}
	if got := filePart.Get("file.file_data").String(); got != "data:application/pdf;base64,JVBERi0xLjQK" {
		t.Fatalf("file_data = %q", got)
	}
}

func TestConvertClaudeRequestToOpenAIUsesDocumentPlaceholder(t *testing.T) {
	input := []byte(`{
		"model":"gpt-5",
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"call_pdf","name":"read_file","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_pdf","content":[
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}
			]}]}
		]
	}`)

	output := ConvertClaudeRequestToOpenAI("gpt-5", input, false)
	if got := gjson.GetBytes(output, `messages.#(role=="tool").content`).String(); got != claudeToolResultDocumentPlaceholder {
		t.Fatalf("tool content = %q, want document placeholder; output=%s", got, output)
	}
}
