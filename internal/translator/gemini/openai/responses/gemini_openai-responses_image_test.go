package responses

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiResponsesInlineImageBecomesImageGenerationCall(t *testing.T) {
	upstream := []byte(`{"responseId":"resp_image","candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}]},"finishReason":"STOP"}]}`)
	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-image", nil, nil, upstream, nil)
	image := gjson.GetBytes(nonStream, `output.#(type=="image_generation_call")`)
	if !image.Exists() || image.Get("result").String() != "aGVsbG8=" || image.Get("output_format").String() != "png" {
		t.Fatalf("non-stream image output = %s", nonStream)
	}

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-image", nil, nil, upstream, &param)
	raw := bytes.Join(events, nil)
	if !strings.Contains(string(raw), `"type":"image_generation_call"`) {
		t.Fatalf("stream events missing image item: %s", raw)
	}
	if !strings.Contains(string(raw), "aGVsbG8=") {
		t.Fatalf("stream events missing image data: %s", raw)
	}
}

func TestGeminiResponsesSkipsThoughtImages(t *testing.T) {
	upstream := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"ZHJhZnQ="}}]},"finishReason":"STOP"}]}`)
	if out := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-image", nil, nil, upstream, nil); strings.Contains(string(out), "ZHJhZnQ=") {
		t.Fatalf("thought image leaked to output: %s", out)
	}
}
