package chat_completions

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestOpenAIToGeminiMapsGenerationParamsAndStructuredOutput(t *testing.T) {
	input := []byte(`{
		"model":"gemini-3.5-flash",
		"max_tokens":1234,
		"max_completion_tokens":999,
		"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"messages":[{"role":"user","content":"hi"}]
	}`)
	out := ConvertOpenAIRequestToGemini("gemini-3.5-flash", input, false)
	if got := gjson.GetBytes(out, "generationConfig.maxOutputTokens").Int(); got != 1234 {
		t.Fatalf("maxOutputTokens = %d, want max_tokens precedence 1234: %s", got, out)
	}
	if got := gjson.GetBytes(out, "generationConfig.responseMimeType").String(); got != "application/json" {
		t.Fatalf("responseMimeType = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "generationConfig.responseJsonSchema.properties.answer.type").String(); got != "string" {
		t.Fatalf("responseJsonSchema lost: %s", out)
	}
}

func TestOpenAIToGeminiMapsMultimodalUserParts(t *testing.T) {
	input := []byte(`{
		"model":"gemini-3.5-flash",
		"messages":[{"role":"user","content":[
			{"type":"text","text":"inspect"},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,aW1n"}},
			{"type":"video_url","video_url":{"url":"data:video/mp4;base64,dmlk"}},
			{"type":"file","file":{"filename":"doc.pdf","file_data":"cGRm"}},
			{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"mp3"}}
		]}]
	}`)
	out := ConvertOpenAIRequestToGemini("gemini-3.5-flash", input, false)
	parts := gjson.GetBytes(out, "contents.0.parts").Array()
	if len(parts) != 5 {
		t.Fatalf("part count = %d, want 5: %s", len(parts), out)
	}
	wantMimes := []string{"", "image/png", "video/mp4", "application/pdf", "audio/mpeg"}
	for i, want := range wantMimes {
		if want == "" {
			continue
		}
		if got := parts[i].Get("inlineData.mime_type").String(); got != want {
			t.Fatalf("part %d mime = %q, want %q: %s", i, got, want, out)
		}
	}
}

func TestOpenAIToGeminiDropsEmptyUnsendableUserTurn(t *testing.T) {
	input := []byte(`{"model":"gemini-3.5-flash","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]},{"role":"user","content":"hello"}]}`)
	out := ConvertOpenAIRequestToGemini("gemini-3.5-flash", input, false)
	contents := gjson.GetBytes(out, "contents").Array()
	if len(contents) != 1 || contents[0].Get("parts.0.text").String() != "hello" {
		t.Fatalf("remote-only unsendable turn was not dropped cleanly: %s", out)
	}
}
