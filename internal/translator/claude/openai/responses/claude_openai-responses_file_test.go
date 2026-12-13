package responses

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertOpenAIResponsesInputFileToClaudeSupportsURLAndInferredPDF(t *testing.T) {
	raw := []byte(`{
		"model":"claude-test",
		"input":[
			{"type":"function_call","call_id":"call_doc","name":"read_doc","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_doc","output":[
				{"type":"input_file","filename":"remote.pdf","file_url":"https://example.com/remote.pdf"},
				{"type":"input_file","filename":"local.pdf","file_data":"JVBERi0xLjQK"}
			]}
		]
	}`)

	output := ConvertOpenAIResponsesRequestToClaude("claude-test", raw, false)
	content := gjson.GetBytes(output, "messages.1.content.0.content")
	if !content.IsArray() || len(content.Array()) != 2 {
		t.Fatalf("content = %s, output=%s", content.Raw, output)
	}
	if got := content.Get("0.source.type").String(); got != "url" {
		t.Fatalf("URL file source = %q; part=%s", got, content.Get("0").Raw)
	}
	if got := content.Get("0.source.url").String(); got != "https://example.com/remote.pdf" {
		t.Fatalf("file URL = %q", got)
	}
	if got := content.Get("1.source.media_type").String(); got != "application/pdf" {
		t.Fatalf("inferred PDF media_type = %q; part=%s", got, content.Get("1").Raw)
	}
	if got := content.Get("1.source.data").String(); got != "JVBERi0xLjQK" {
		t.Fatalf("PDF data = %q", got)
	}
}
