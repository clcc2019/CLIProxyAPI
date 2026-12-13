package responses

import (
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertOpenAIResponsesRequestToClaudeToolSearch(t *testing.T) {
	input := []byte(`{
		"model":"claude-test",
		"tools":[{"type":"tool_search","execution":"client"}],
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"find the issue tool"}]},
			{"type":"tool_search_call","call_id":"call_search","execution":"client","arguments":{"query":"issue tools"}},
			{"type":"tool_search_output","call_id":"call_search","execution":"client","tools":[
				{"type":"function","name":"find_issue","description":"Find an issue","parameters":{"type":"object","properties":{"id":{"type":"string"}}}}
			]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"use it"}]}
		]
	}`)

	output := ConvertOpenAIResponsesRequestToClaude("claude-test", input, false)
	tools := gjson.GetBytes(output, "tools")
	if !tools.IsArray() || len(tools.Array()) != 2 {
		t.Fatalf("tools = %s", tools.Raw)
	}
	names := map[string]bool{}
	for _, tool := range tools.Array() {
		names[tool.Get("name").String()] = true
	}
	if !names[responsesToolSearchType] || !names["find_issue"] {
		t.Fatalf("tool names = %+v; output=%s", names, output)
	}
	if got := gjson.GetBytes(output, `messages.#(role=="assistant").content.0.type`).String(); got != "tool_use" {
		t.Fatalf("assistant content type = %q; output=%s", got, output)
	}
	if got := gjson.GetBytes(output, `messages.#(role=="assistant").content.0.name`).String(); got != responsesToolSearchType {
		t.Fatalf("tool use name = %q", got)
	}
	if !strings.Contains(string(output), "Tools now available to call: find_issue.") {
		t.Fatalf("tool result summary missing; output=%s", output)
	}
}

func TestConvertClaudeResponseToOpenAIResponsesToolSearch(t *testing.T) {
	originalRequest := []byte(`{"model":"claude-test","tools":[{"type":"tool_search","execution":"client"}]}`)
	chunks := [][]byte{
		[]byte(`data: {"type":"message_start","message":{"id":"msg_search"}}`),
		[]byte(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_search","name":"tool_search","input":{}}}`),
		[]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"issues\"}"}}`),
		[]byte(`data: {"type":"content_block_stop","index":0}`),
		[]byte(`data: {"type":"message_stop"}`),
	}
	var param any
	events := map[string][]gjson.Result{}
	for _, chunk := range chunks {
		for _, output := range ConvertClaudeResponseToOpenAIResponses(context.Background(), "claude-test", originalRequest, originalRequest, chunk, &param) {
			event, data := parseClaudeResponsesSSEEvent(t, output)
			events[event] = append(events[event], data)
		}
	}
	if len(events["response.function_call_arguments.delta"]) != 0 || len(events["response.function_call_arguments.done"]) != 0 {
		t.Fatalf("unexpected function argument events: %+v", events)
	}
	var added, done gjson.Result
	for _, item := range events["response.output_item.added"] {
		if item.Get("item.type").String() == "tool_search_call" {
			added = item
		}
	}
	for _, item := range events["response.output_item.done"] {
		if item.Get("item.type").String() == "tool_search_call" {
			done = item
		}
	}
	if !added.Exists() || !done.Exists() {
		t.Fatalf("tool_search_call events missing: added=%s done=%s", added.Raw, done.Raw)
	}
	if got := done.Get("item.id").String(); !strings.HasPrefix(got, responsesToolSearchIDPrefix) {
		t.Fatalf("tool_search id = %q", got)
	}
	if got := done.Get("item.arguments.query").String(); got != "issues" {
		t.Fatalf("tool_search arguments = %s", done.Get("item.arguments").Raw)
	}
}

func TestConvertClaudeResponseToOpenAIResponsesNonStreamToolSearch(t *testing.T) {
	request := []byte(`{"model":"claude-test","tools":[{"type":"tool_search","execution":"client"}]}`)
	response := []byte(strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"msg_search"}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_search","name":"tool_search","input":{}}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"issues\"}"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"message_stop"}`,
	}, "\n\n"))
	output := ConvertClaudeResponseToOpenAIResponsesNonStream(context.Background(), "claude-test", request, request, response, nil)
	item := gjson.GetBytes(output, "output.0")
	if got := item.Get("type").String(); got != "tool_search_call" {
		t.Fatalf("output item type = %q; output=%s", got, output)
	}
	if got := item.Get("arguments.query").String(); got != "issues" {
		t.Fatalf("arguments = %s", item.Get("arguments").Raw)
	}
}
