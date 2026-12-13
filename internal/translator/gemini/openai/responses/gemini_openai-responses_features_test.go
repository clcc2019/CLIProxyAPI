package responses

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func responsesEventPayloads(events [][]byte) map[string][]gjson.Result {
	result := make(map[string][]gjson.Result)
	eventType := ""
	for _, event := range events {
		for _, line := range strings.Split(string(event), "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				eventType = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				result[eventType] = append(result[eventType], gjson.Parse(strings.TrimPrefix(line, "data: ")))
			}
		}
	}
	return result
}

func TestGeminiResponsesToolSearchRestoration(t *testing.T) {
	request := []byte(`{
		"tools":[
			{"type":"function","name":"exec_command"},
			{"type":"tool_search","execution":"client"}
		],
		"input":"find tools"
	}`)
	upstream := []byte(`{"responseId":"resp_search","candidates":[{"content":{"parts":[{"functionCall":{"id":"search_1","name":"tool_search","args":{"query":"agent","limit":2}}}]},"finishReason":"STOP"}]}`)

	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	item := gjson.GetBytes(nonStream, "output.0")
	if item.Get("type").String() != "tool_search_call" || item.Get("execution").String() != "client" {
		t.Fatalf("non-stream tool_search identity lost: %s", nonStream)
	}
	if item.Get("id").String() != "tsc_search_1" || item.Get("call_id").String() != "search_1" {
		t.Fatalf("non-stream tool_search IDs = %s", item.Raw)
	}
	if item.Get("arguments.query").String() != "agent" || item.Get("name").Exists() {
		t.Fatalf("non-stream tool_search arguments/name = %s", item.Raw)
	}

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", request, nil, upstream, &param)
	payloads := responsesEventPayloads(events)
	added := payloads["response.output_item.added"]
	done := payloads["response.output_item.done"]
	if len(added) == 0 || len(done) == 0 {
		t.Fatalf("missing tool_search lifecycle events: %s", bytes.Join(events, nil))
	}
	if added[0].Get("item.type").String() != "tool_search_call" || done[0].Get("item.type").String() != "tool_search_call" {
		t.Fatalf("tool_search lifecycle types = added %s, done %s", added[0].Raw, done[0].Raw)
	}
	if bytes.Contains(bytes.Join(events, nil), []byte("response.function_call_arguments")) {
		t.Fatalf("tool_search emitted function-call argument events: %s", bytes.Join(events, nil))
	}
}

func TestGeminiResponsesNamespaceAndCustomToolRestoration(t *testing.T) {
	request := []byte(`{
		"tools":[{"type":"namespace","name":"coding","tools":[{"type":"custom","name":"apply_patch"}]}],
		"input":"patch"
	}`)
	upstream := []byte(`{"responseId":"resp_custom","candidates":[{"content":{"parts":[{"functionCall":{"id":"call_patch","name":"coding__apply_patch","args":{"input":"*** Begin Patch"}}}]},"finishReason":"STOP"}]}`)
	out := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	item := gjson.GetBytes(out, "output.0")
	if item.Get("type").String() != "custom_tool_call" || item.Get("name").String() != "apply_patch" || item.Get("namespace").String() != "coding" {
		t.Fatalf("custom tool identity lost: %s", out)
	}
	if item.Get("input").String() != "*** Begin Patch" || item.Get("call_id").String() != "call_patch" {
		t.Fatalf("custom tool fields lost: %s", item.Raw)
	}
}

func TestGeminiResponsesApplyPatchCustomToolRoundTrip(t *testing.T) {
	request := []byte(`{"tools":[{"type":"custom","name":"apply_patch","description":"Apply a patch"}]}`)
	upstream := []byte(`{"responseId":"resp_patch","candidates":[{"content":{"parts":[{"functionCall":{"id":"call_patch","name":"apply_patch","args":{"input":"*** Begin Patch\n*** End Patch"}}}]},"finishReason":"STOP"}]}`)
	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	item := gjson.GetBytes(nonStream, "output.0")
	if item.Get("type").String() != "custom_tool_call" || item.Get("input").String() != "*** Begin Patch\n*** End Patch" {
		t.Fatalf("apply_patch response = %s", item.Raw)
	}

	replay := []byte(fmt.Sprintf(`{"tools":%s,"input":%s}`, gjson.GetBytes(request, "tools").Raw, gjson.GetBytes(nonStream, "output").Raw))
	translated := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", replay, false)
	call := gjson.GetBytes(translated, "contents.0.parts.0.functionCall")
	if call.Get("name").String() != "apply_patch" || call.Get("args.input").String() != "*** Begin Patch\n*** End Patch" {
		t.Fatalf("apply_patch replay = %s", call.Raw)
	}
}

func TestGeminiResponsesGroundingWebSearchAndCitations(t *testing.T) {
	upstream := []byte(`{"responseId":"resp_web","candidates":[{
		"content":{"role":"model","parts":[{"text":"Go 1.27 is current."}]},
		"groundingMetadata":{
			"webSearchQueries":["latest Go version"],
			"groundingChunks":[{"web":{"uri":"https://go.dev/dl/","title":"Downloads"}}],
			"groundingSupports":[{"groundingChunkIndices":[0],"segment":{"startIndex":0,"endIndex":2}}]
		},
		"finishReason":"STOP"
	}]}`)

	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-search", nil, nil, upstream, nil)
	outputs := gjson.GetBytes(nonStream, "output").Array()
	if len(outputs) != 2 || outputs[0].Get("type").String() != "web_search_call" || outputs[1].Get("type").String() != "message" {
		t.Fatalf("non-stream web search output ordering = %s", nonStream)
	}
	if outputs[0].Get("action.query").String() != "latest Go version" || outputs[0].Get("action.sources.0.url").String() != "https://go.dev/dl/" {
		t.Fatalf("non-stream web search action = %s", outputs[0].Raw)
	}
	citation := outputs[1].Get("content.0.annotations.0")
	if citation.Get("type").String() != "url_citation" || citation.Get("url").String() != "https://go.dev/dl/" {
		t.Fatalf("non-stream citation = %s", citation.Raw)
	}
	if citation.Get("start_index").Int() != 0 || citation.Get("end_index").Int() != 2 {
		t.Fatalf("non-stream citation offsets = %s", citation.Raw)
	}

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-search", nil, nil, upstream, &param)
	payloads := responsesEventPayloads(events)
	if len(payloads["response.web_search_call.searching"]) != 1 || len(payloads["response.web_search_call.completed"]) != 1 {
		t.Fatalf("web search lifecycle events missing: %s", bytes.Join(events, nil))
	}
	added := payloads["response.output_item.added"]
	if len(added) < 2 || added[0].Get("item.type").String() != "web_search_call" || added[1].Get("item.type").String() != "message" {
		t.Fatalf("web search did not precede message: %s", bytes.Join(events, nil))
	}
	completed := payloads["response.completed"]
	if len(completed) != 1 || completed[0].Get("response.output.0.type").String() != "web_search_call" {
		t.Fatalf("completed output ordering = %s", bytes.Join(events, nil))
	}
	messageDone := payloads["response.output_item.done"][1]
	if got := messageDone.Get("item.content.0.annotations.0.url").String(); got != "https://go.dev/dl/" {
		t.Fatalf("stream citation url = %q: %s", got, messageDone.Raw)
	}
}

func TestGeminiResponsesWebSearchBuffersLateGrounding(t *testing.T) {
	request := []byte(`{"input":"latest Go version","tools":[{"type":"web_search"}]}`)
	first := []byte(`{"responseId":"resp_late","candidates":[{"content":{"role":"model","parts":[{"text":"Go 1.27"}]}}]}`)
	second := []byte(`{"candidates":[{
		"content":{"role":"model","parts":[]},
		"groundingMetadata":{
			"webSearchQueries":["latest Go version"],
			"groundingChunks":[{"web":{"uri":"https://go.dev/dl/","title":"Downloads"}}],
			"groundingSupports":[{"groundingChunkIndices":[0],"segment":{"startIndex":0,"endIndex":2}}]
		},
		"finishReason":"STOP"
	}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":2}}`)

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-search", request, request, first, &param)
	events = append(events, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-search", request, request, second, &param)...)
	payloads := responsesEventPayloads(events)
	added := payloads["response.output_item.added"]
	if len(added) < 2 || added[0].Get("item.type").String() != "web_search_call" || added[1].Get("item.type").String() != "message" {
		t.Fatalf("late grounding did not preserve web-search-before-message order: %s", bytes.Join(events, nil))
	}
	if len(payloads["response.web_search_call.completed"]) != 1 {
		t.Fatalf("late grounding missing completed event: %s", bytes.Join(events, nil))
	}
}

func TestGeminiResponsesWebSearchBufferedTextFlushesWithoutGrounding(t *testing.T) {
	request := []byte(`{"input":"calculate 2+2","tools":[{"type":"web_search"}]}`)
	first := []byte(`{"responseId":"resp_plain","candidates":[{"content":{"role":"model","parts":[{"text":"4"}]}}]}`)
	second := []byte(`{"candidates":[{"finishReason":"STOP"}]}`)

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-search", request, request, first, &param)
	if len(events) != 2 {
		t.Fatalf("text should be buffered before finish, got %s", bytes.Join(events, nil))
	}
	events = append(events, ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-search", request, request, second, &param)...)
	payloads := responsesEventPayloads(events)
	if len(payloads["response.web_search_call.completed"]) != 0 {
		t.Fatalf("unexpected web search lifecycle without grounding: %s", bytes.Join(events, nil))
	}
	if len(payloads["response.output_text.delta"]) != 1 || payloads["response.output_text.delta"][0].Get("delta").String() != "4" {
		t.Fatalf("buffered text was not flushed: %s", bytes.Join(events, nil))
	}
}

func TestGeminiResponsesStreamSupportsTextFunctionTextOrdering(t *testing.T) {
	request := []byte(`{"tools":[{"type":"function","name":"lookup"}]}`)
	upstream := []byte(`{"responseId":"resp_multi","candidates":[{"content":{"role":"model","parts":[
		{"text":"before"},
		{"functionCall":{"id":"call_1","name":"lookup","args":{"q":"x"}}},
		{"text":"after"}
	]},"finishReason":"STOP"}]}`)

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", request, nil, upstream, &param)
	payloads := responsesEventPayloads(events)
	added := payloads["response.output_item.added"]
	if len(added) != 3 || added[0].Get("item.type").String() != "message" || added[1].Get("item.type").String() != "function_call" || added[2].Get("item.type").String() != "message" {
		t.Fatalf("stream output order = %s", bytes.Join(events, nil))
	}
	completed := payloads["response.completed"]
	if len(completed) != 1 {
		t.Fatalf("missing completed event: %s", bytes.Join(events, nil))
	}
	output := completed[0].Get("response.output").Array()
	if len(output) != 3 || output[0].Get("content.0.text").String() != "before" || output[1].Get("type").String() != "function_call" || output[2].Get("content.0.text").String() != "after" {
		t.Fatalf("completed output order = %s", completed[0].Get("response.output").Raw)
	}
}

func TestGeminiResponsesNonStreamSupportsTextFunctionTextOrdering(t *testing.T) {
	request := []byte(`{"tools":[{"type":"function","name":"lookup"}]}`)
	upstream := []byte(`{"responseId":"resp_multi_nonstream","candidates":[{"content":{"role":"model","parts":[
		{"text":"before"},
		{"functionCall":{"id":"call_1","name":"lookup","args":{"q":"x"}}},
		{"text":"after"}
	]},"finishReason":"STOP"}]}`)
	out := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	output := gjson.GetBytes(out, "output").Array()
	if len(output) != 3 || output[0].Get("content.0.text").String() != "before" || output[1].Get("type").String() != "function_call" || output[2].Get("content.0.text").String() != "after" {
		t.Fatalf("non-stream output order = %s", gjson.GetBytes(out, "output").Raw)
	}
}
