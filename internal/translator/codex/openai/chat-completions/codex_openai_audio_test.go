package chat_completions

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertOpenAIRequestToCodexEmitsNestedInputAudio(t *testing.T) {
	input := []byte(`{
		"model":"gpt-5",
		"messages":[{"role":"user","content":[
			{"type":"text","text":"transcribe"},
			{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}
		]}]
	}`)

	output := ConvertOpenAIRequestToCodex("gpt-5", input, false)
	audio := gjson.GetBytes(output, "input.0.content.1")
	if got := audio.Get("type").String(); got != "input_audio" {
		t.Fatalf("audio type = %q; output=%s", got, output)
	}
	if got := audio.Get("input_audio.data").String(); got != "UklGRg==" {
		t.Fatalf("audio data = %q; part=%s", got, audio.Raw)
	}
	if got := audio.Get("input_audio.format").String(); got != "wav" {
		t.Fatalf("audio format = %q; part=%s", got, audio.Raw)
	}
	if audio.Get("data").Exists() || audio.Get("format").Exists() {
		t.Fatalf("audio fields must be nested: %s", audio.Raw)
	}
}
