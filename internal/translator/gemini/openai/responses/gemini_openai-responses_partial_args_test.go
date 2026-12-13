package responses

import (
	"context"
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiResponsesVertexPartialArgsAreAssembled(t *testing.T) {
	chunks := [][]byte{
		[]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","partialArgs":[{"jsonPath":"$.city","stringValue":"New ","willContinue":true}],"willContinue":true}}]}}],"responseId":"resp_partial"}`),
		[]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.city","stringValue":"York"}],"willContinue":true}}]}}],"responseId":"resp_partial"}`),
		[]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":2,"totalTokenCount":4},"responseId":"resp_partial"}`),
	}
	var param any
	var all [][]byte
	doneByChunk := -1
	for index, chunk := range chunks {
		events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, chunk, &param)
		for _, event := range events {
			if payloads := responsesEventPayloads([][]byte{event}); len(payloads["response.function_call_arguments.done"]) > 0 {
				doneByChunk = index
			}
		}
		all = append(all, events...)
	}
	if doneByChunk != 2 {
		t.Fatalf("arguments done emitted in chunk %d, want 2", doneByChunk)
	}
	payloads := responsesEventPayloads(all)
	added := payloads["response.output_item.added"]
	if len(added) != 1 || added[0].Get("item.type").String() != "function_call" {
		t.Fatalf("partial call emitted multiple added items: %v", added)
	}
	deltas := payloads["response.function_call_arguments.delta"]
	if len(deltas) != 1 || deltas[0].Get("delta").String() != `{"city":"New York"}` {
		t.Fatalf("assembled args delta = %v", deltas)
	}
	done := payloads["response.function_call_arguments.done"]
	if len(done) != 1 || done[0].Get("arguments").String() != `{"city":"New York"}` {
		t.Fatalf("assembled args done = %v", done)
	}
	completed := payloads["response.completed"]
	if len(completed) != 1 || completed[0].Get("response.output.0.arguments").String() != `{"city":"New York"}` {
		t.Fatalf("completed partial call = %v", completed)
	}
}

func TestGeminiResponsesVertexPartialArgsComplexValues(t *testing.T) {
	chunks := [][]byte{
		[]byte(`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"query_db","partialArgs":[
			{"jsonPath":"$.filter.tags[0]","stringValue":"go"},
			{"jsonPath":"$.filter.tags[1]","stringValue":"ai"},
			{"jsonPath":"$.limit","numberValue":0},
			{"jsonPath":"$.strict","boolValue":false},
			{"jsonPath":"$.cursor","nullValue":null}
		],"willContinue":true}}]}}],"responseId":"resp_partial_complex"}`),
		[]byte(`data: {"candidates":[{"content":{"parts":[{"functionCall":{}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"responseId":"resp_partial_complex"}`),
	}
	var param any
	var all [][]byte
	for _, chunk := range chunks {
		all = append(all, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, chunk, &param)...)
	}
	payloads := responsesEventPayloads(all)
	done := payloads["response.function_call_arguments.done"]
	if len(done) != 1 {
		t.Fatalf("missing done event: %v", done)
	}
	args := done[0].Get("arguments").String()
	parsed := gjson.Parse(args)
	if !parsed.IsObject() || parsed.Get("filter.tags.0").String() != "go" || parsed.Get("filter.tags.1").String() != "ai" || parsed.Get("limit").Int() != 0 || parsed.Get("strict").Bool() || !parsed.Get("cursor").Exists() || parsed.Get("cursor").Type != gjson.Null {
		t.Fatalf("complex assembled args = %s", args)
	}
}

func TestGeminiResponsesVertexPartialArgsInterruptedDoesNotComplete(t *testing.T) {
	chunk := []byte(`data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"call_1","name":"get_weather","partialArgs":[{"jsonPath":"$.city","stringValue":"New ","willContinue":true}],"willContinue":true}}]}}],"responseId":"resp_partial_interrupted"}`)
	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, chunk, &param)
	events = append(events, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, []byte(`data: [DONE]`), &param)...)
	payloads := responsesEventPayloads(events)
	if len(payloads["response.function_call_arguments.done"]) != 0 || len(payloads["response.completed"]) != 0 {
		t.Fatalf("interrupted partial args fabricated completion: %v", payloads)
	}
}

func TestGeminiResponsesVertexPartialArgsReplacementDoesNotFabricateOldCompletion(t *testing.T) {
	chunks := [][]byte{
		[]byte(`data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"call_a","name":"get_weather","partialArgs":[{"jsonPath":"$.city","stringValue":"New ","willContinue":true}],"willContinue":true}}]}}],"responseId":"resp_partial_replace"}`),
		[]byte(`data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"call_b","name":"get_weather","partialArgs":[{"jsonPath":"$.city","stringValue":"LA"}],"willContinue":false}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"responseId":"resp_partial_replace"}`),
	}
	var param any
	var all [][]byte
	for _, chunk := range chunks {
		all = append(all, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, chunk, &param)...)
	}
	all = append(all, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-2.5-pro", nil, nil, []byte(`data: [DONE]`), &param)...)
	payloads := responsesEventPayloads(all)
	for _, done := range payloads["response.function_call_arguments.done"] {
		if done.Get("item_id").String() == "fc_call_a" {
			t.Fatalf("fabricated completion for replaced call: %s", done.Raw)
		}
	}
	if len(payloads["response.completed"]) != 0 {
		t.Fatalf("response completed despite interrupted call: %v", payloads["response.completed"])
	}
}
