package responses

import (
	"context"
	"testing"
)

const applyPatchResponsesRequest = `{"tools":[{"type":"custom","name":"apply_patch","description":"patch"}]}`

func TestGeminiResponsesApplyPatchLifecycleAndValidation(t *testing.T) {
	raw := []byte(`{"responseId":"resp_patch","candidates":[{"content":{"parts":[{"functionCall":{"id":"call_patch","name":"apply_patch","args":{"input":"  *** Begin Patch\n*** End Patch\n "}}}]},"finishReason":"STOP"}]}`)
	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", []byte(applyPatchResponsesRequest), nil, raw, &param)
	events = append(events, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", []byte(applyPatchResponsesRequest), nil, []byte(`data: [DONE]`), &param)...)
	payloads := responsesEventPayloads(events)
	delta := payloads["response.custom_tool_call_input.delta"]
	done := payloads["response.custom_tool_call_input.done"]
	if len(delta) != 1 || delta[0].Get("delta").String() != "  *** Begin Patch\n*** End Patch\n " {
		t.Fatalf("apply_patch delta = %v", delta)
	}
	if len(done) != 1 || done[0].Get("input").String() != "  *** Begin Patch\n*** End Patch\n " || done[0].Get("call_id").String() != "call_patch" {
		t.Fatalf("apply_patch done = %v", done)
	}
	completed := payloads["response.completed"]
	if len(completed) != 1 || completed[0].Get("response.output.0.type").String() != "custom_tool_call" || completed[0].Get("response.output.0.input").String() != "  *** Begin Patch\n*** End Patch\n " {
		t.Fatalf("apply_patch completed = %v", completed)
	}
}

func TestGeminiResponsesApplyPatchRejectsInvalidArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"input":1}`, `{"input":"a","input":"b"}`, `{"input":"a","extra":1}`} {
		raw := []byte(`{"responseId":"resp_bad_patch","candidates":[{"content":{"parts":[{"functionCall":{"id":"call_bad","name":"apply_patch","args":` + args + `}}]},"finishReason":"STOP"}]}`)
		var streamState any
		events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", []byte(applyPatchResponsesRequest), nil, raw, &streamState)
		payloads := responsesEventPayloads(events)
		failures := payloads["response.failed"]
		if len(failures) != 1 || failures[0].Get("response.error.code").String() != "invalid_tool_arguments" {
			t.Fatalf("args %s failures = %v", args, failures)
		}
		if len(payloads["response.completed"]) != 0 || len(payloads["response.custom_tool_call_input.done"]) != 0 {
			t.Fatalf("args %s produced success: %v", args, payloads)
		}

		var nonStreamState any
		out := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", []byte(applyPatchResponsesRequest), nil, raw, &nonStreamState)
		if len(out) != 0 {
			t.Fatalf("args %s non-stream output = %s", args, out)
		}
		state, ok := nonStreamState.(interface{ ToolInputError() error })
		if !ok || state.ToolInputError() == nil {
			t.Fatalf("args %s missing non-stream tool error", args)
		}
	}
}
