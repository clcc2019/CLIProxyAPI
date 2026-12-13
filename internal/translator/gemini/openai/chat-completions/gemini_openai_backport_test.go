package chat_completions

import (
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiOpenAIParameterlessToolCallDefaultsToEmptyObject(t *testing.T) {
	upstream := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`)
	var param any
	chunks := ConvertGeminiResponseToOpenAI(context.Background(), "gemini-3.5-flash", nil, nil, upstream, &param)
	found := false
	for _, chunk := range chunks {
		arguments := gjson.GetBytes(chunk, "choices.0.delta.tool_calls.0.function.arguments")
		if arguments.Exists() {
			found = true
			if arguments.String() != "{}" {
				t.Fatalf("stream arguments = %q, want {}; chunk=%s", arguments.String(), chunk)
			}
		}
	}
	if !found {
		t.Fatalf("stream did not emit tool call: %s", chunks)
	}
	out := ConvertGeminiResponseToOpenAINonStream(context.Background(), "gemini-3.5-flash", nil, nil, upstream, nil)
	if got := gjson.GetBytes(out, "choices.0.message.tool_calls.0.function.arguments").String(); got != "{}" {
		t.Fatalf("non-stream arguments = %q, want {}; body=%s", got, out)
	}
}

func TestGeminiOpenAIMapsMaxTokensToLength(t *testing.T) {
	upstream := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`)
	var param any
	chunks := ConvertGeminiResponseToOpenAI(context.Background(), "gemini-3.5-flash", nil, nil, upstream, &param)
	found := false
	for _, chunk := range chunks {
		if reason := gjson.GetBytes(chunk, "choices.0.finish_reason"); reason.Exists() {
			found = true
			if reason.String() != "length" {
				t.Fatalf("finish_reason = %q, want length; chunk=%s", reason.String(), chunk)
			}
		}
	}
	if !found {
		t.Fatalf("no terminal finish reason emitted: %s", chunks)
	}
	out := ConvertGeminiResponseToOpenAINonStream(context.Background(), "gemini-3.5-flash", nil, nil, upstream, nil)
	if got := gjson.GetBytes(out, "choices.0.finish_reason").String(); got != "length" {
		t.Fatalf("non-stream finish_reason = %q, want length; body=%s", got, out)
	}
}

func TestGeminiOpenAISkipsThinkingDraftImages(t *testing.T) {
	upstream := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"ZHJhZnQ="}},{"inlineData":{"mimeType":"image/png","data":"ZmluYWw="}}]},"finishReason":"STOP"}]}`)
	var param any
	chunks := ConvertGeminiResponseToOpenAI(context.Background(), "gemini-3.5-flash", nil, nil, upstream, &param)
	var images []string
	for _, chunk := range chunks {
		gjson.GetBytes(chunk, "choices.0.delta.images").ForEach(func(_, image gjson.Result) bool {
			images = append(images, image.Get("image_url.url").String())
			return true
		})
	}
	if len(images) != 1 || !strings.Contains(images[0], "ZmluYWw=") {
		t.Fatalf("images = %v, want only final image", images)
	}
}
