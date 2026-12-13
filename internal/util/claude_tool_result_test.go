package util

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeToolResultContentExtractsDocumentMedia(t *testing.T) {
	content := gjson.Get(`{
		"content":[
			{"type":"text","text":"see attached"},
			{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}
		]
	}`, "content")

	got := ConvertClaudeToolResultContent(content)
	if got.Result != `{"type":"text","text":"see attached"}` || !got.ResultIsRaw {
		t.Fatalf("unexpected text result: %+v", got)
	}
	if len(got.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1", len(got.Images))
	}
	if got.Images[0].MimeType != "application/pdf" || got.Images[0].Data != "JVBERi0xLjQK" {
		t.Fatalf("unexpected document media: %+v", got.Images[0])
	}
}

func TestConvertClaudeToolResultContentDropsIncompleteDocument(t *testing.T) {
	content := gjson.Get(`{
		"content":[
			{"type":"document","source":{"type":"base64","media_type":"application/pdf"}}
		]
	}`, "content")

	got := ConvertClaudeToolResultContent(content)
	if got.Result != "" || got.ResultIsRaw || len(got.Images) != 0 {
		t.Fatalf("incomplete document should be dropped: %+v", got)
	}
}
