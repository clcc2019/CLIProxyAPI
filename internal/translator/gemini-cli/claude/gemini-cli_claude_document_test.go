package claude

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeRequestToCLIDocumentSources(t *testing.T) {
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

	output := ConvertClaudeRequestToCLI("m", input, false)
	parts := gjson.GetBytes(output, "request.contents.2.parts").Array()
	if len(parts) != 2 {
		t.Fatalf("parts = %s", gjson.GetBytes(output, "request.contents.2.parts").Raw)
	}
	text := parts[0].Get("text").String()
	if !strings.Contains(text, "note.txt") || !strings.Contains(text, "secret note") || !strings.Contains(text, "ORANGE-42") {
		t.Fatalf("document metadata/text lost: %q", text)
	}

	base64Input := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}]}]}`)
	base64Output := ConvertClaudeRequestToCLI("m", base64Input, false)
	inlineData := gjson.GetBytes(base64Output, "request.contents.0.parts.0.inlineData")
	if got := inlineData.Get("mime_type").String(); got != "application/pdf" {
		t.Fatalf("inlineData = %s, output=%s", inlineData.Raw, base64Output)
	}
}
