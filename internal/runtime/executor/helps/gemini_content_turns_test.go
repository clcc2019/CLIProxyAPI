package helps

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiContentTurnsAddBoundaryUsers(t *testing.T) {
	payload := []byte(`{"contents":[{"role":"model","parts":[{"text":"prior"}]}]}`)
	out := EnsureGeminiBoundaryUserContent(payload, "contents")
	contents := gjson.GetBytes(out, "contents").Array()
	if len(contents) != 3 || contents[0].Get("role").String() != "user" || contents[2].Get("role").String() != "user" {
		t.Fatalf("boundary normalization = %s", out)
	}
}

func TestGeminiContentTurnsPreserveFinalFunctionResponse(t *testing.T) {
	payload := []byte(`{"contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"ok":true}}}]}]}`)
	out := EnsureGeminiTrailingUserContent(payload, "contents")
	if got := len(gjson.GetBytes(out, "contents").Array()); got != 3 {
		t.Fatalf("final functionResponse turn count = %d, want 3: %s", got, out)
	}
}

func TestGeminiContentTurnsDropTrailingThoughtOnlyModel(t *testing.T) {
	payload := []byte(`{"contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[{"thought":true,"text":"hidden"}]}]}`)
	out := DropGeminiTrailingThoughtOnlyContent(payload, "contents")
	contents := gjson.GetBytes(out, "contents").Array()
	if len(contents) != 1 || contents[0].Get("role").String() != "user" {
		t.Fatalf("thought-only tail survived: %s", out)
	}
}
