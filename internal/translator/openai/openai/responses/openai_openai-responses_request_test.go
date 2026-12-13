package responses

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func prettyJSONForTest(raw []byte) string {
	if !gjson.ValidBytes(raw) {
		return string(raw)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return string(raw)
	}
	return out.String()
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_MergeConsecutiveFunctionCalls(t *testing.T) {
	raw := []byte(`{
		"input": [
			{"type":"function_call","call_id":"exec_command:0","name":"exec_command","arguments":"{\"cmd\":\"ls\"}"},
			{"type":"function_call","call_id":"exec_command:1","name":"exec_command","arguments":"{\"cmd\":\"pwd\"}"},
			{"type":"function_call_output","call_id":"exec_command:0","output":"ok0"},
			{"type":"function_call_output","call_id":"exec_command:1","output":"ok1"}
		]
	}`)
	t.Logf("input json:\n%s", prettyJSONForTest(raw))

	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("kimi-k2.6", raw, true)
	t.Logf("output json:\n%s", prettyJSONForTest(out))

	msgs := gjson.GetBytes(out, "messages")
	if !msgs.Exists() || !msgs.IsArray() {
		t.Fatalf("messages should be an array")
	}
	if got := len(msgs.Array()); got != 3 {
		t.Fatalf("messages count = %d, want %d", got, 3)
	}

	if got := gjson.GetBytes(out, "messages.0.role").String(); got != "assistant" {
		t.Fatalf("messages.0.role = %q, want %q", got, "assistant")
	}
	if got := len(gjson.GetBytes(out, "messages.0.tool_calls").Array()); got != 2 {
		t.Fatalf("messages.0.tool_calls length = %d, want %d", got, 2)
	}
	if got := gjson.GetBytes(out, "messages.0.tool_calls.0.id").String(); got != "exec_command:0" {
		t.Fatalf("messages.0.tool_calls.0.id = %q, want %q", got, "exec_command:0")
	}
	if got := gjson.GetBytes(out, "messages.0.tool_calls.1.id").String(); got != "exec_command:1" {
		t.Fatalf("messages.0.tool_calls.1.id = %q, want %q", got, "exec_command:1")
	}

	if got := gjson.GetBytes(out, "messages.1.tool_call_id").String(); got != "exec_command:0" {
		t.Fatalf("messages.1.tool_call_id = %q, want %q", got, "exec_command:0")
	}
	if got := gjson.GetBytes(out, "messages.2.tool_call_id").String(); got != "exec_command:1" {
		t.Fatalf("messages.2.tool_call_id = %q, want %q", got, "exec_command:1")
	}
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_SplitFunctionCallsWhenInterrupted(t *testing.T) {
	raw := []byte(`{
		"input": [
			{"type":"function_call","call_id":"call_a","name":"tool_a","arguments":"{}"},
			{"type":"message","role":"user","content":"next"},
			{"type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{}"}
		]
	}`)
	t.Logf("input json:\n%s", prettyJSONForTest(raw))

	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("kimi-k2.6", raw, false)
	t.Logf("output json:\n%s", prettyJSONForTest(out))

	if got := len(gjson.GetBytes(out, "messages").Array()); got != 3 {
		t.Fatalf("messages count = %d, want %d", got, 3)
	}
	if got := gjson.GetBytes(out, "messages.0.tool_calls.0.id").String(); got != "call_a" {
		t.Fatalf("messages.0.tool_calls.0.id = %q, want %q", got, "call_a")
	}
	if got := gjson.GetBytes(out, "messages.2.tool_calls.0.id").String(); got != "call_b" {
		t.Fatalf("messages.2.tool_calls.0.id = %q, want %q", got, "call_b")
	}
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_DefersMessageUntilToolOutput(t *testing.T) {
	raw := []byte(`{
		"input": [
			{"type":"function_call","call_id":"call_x","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"},
			{"type":"message","role":"user","content":"Approved command prefix saved"},
			{"type":"function_call_output","call_id":"call_x","output":"ok"},
			{"type":"message","role":"user","content":"next"}
		]
	}`)
	t.Logf("input json:\n%s", prettyJSONForTest(raw))

	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("kimi-k2.6", raw, true)
	t.Logf("output json:\n%s", prettyJSONForTest(out))

	if got := len(gjson.GetBytes(out, "messages").Array()); got != 4 {
		t.Fatalf("messages count = %d, want %d", got, 4)
	}
	if got := gjson.GetBytes(out, "messages.0.role").String(); got != "assistant" {
		t.Fatalf("messages.0.role = %q, want %q", got, "assistant")
	}
	if got := gjson.GetBytes(out, "messages.1.role").String(); got != "tool" {
		t.Fatalf("messages.1.role = %q, want %q", got, "tool")
	}
	if got := gjson.GetBytes(out, "messages.1.tool_call_id").String(); got != "call_x" {
		t.Fatalf("messages.1.tool_call_id = %q, want %q", got, "call_x")
	}
	if got := gjson.GetBytes(out, "messages.2.role").String(); got != "user" {
		t.Fatalf("messages.2.role = %q, want %q", got, "user")
	}
	if got := gjson.GetBytes(out, "messages.2.content").String(); got != "Approved command prefix saved" {
		t.Fatalf("messages.2.content = %q, want %q", got, "Approved command prefix saved")
	}
	if got := gjson.GetBytes(out, "messages.3.content").String(); got != "next" {
		t.Fatalf("messages.3.content = %q, want %q", got, "next")
	}
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_NormalizesReasoningEffort(t *testing.T) {
	raw := []byte(`{"reasoning":{"effort":" XHIGH "},"input":"hi"}`)
	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("gpt-5.2", raw, false)
	if got := gjson.GetBytes(out, "reasoning_effort").String(); got != "xhigh" {
		t.Fatalf("reasoning_effort = %q, want xhigh: %s", got, string(out))
	}
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_SkipsToolControlsWithoutFunctionTools(t *testing.T) {
	raw := []byte(`{
		"tools":[{"type":"web_search"}],
		"parallel_tool_calls":true,
		"tool_choice":{"type":"function","name":"lookup"}
	}`)
	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("gpt-test", raw, false)
	for _, path := range []string{"tools", "parallel_tool_calls", "tool_choice"} {
		if gjson.GetBytes(out, path).Exists() {
			t.Fatalf("%s should be omitted when no function tools are convertible: %s", path, out)
		}
	}
}

func TestConvertOpenAIResponsesRequestToOpenAIChatCompletions_PreservesObjectToolChoice(t *testing.T) {
	raw := []byte(`{
		"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],
		"parallel_tool_calls":false,
		"tool_choice":{"type":"function","name":"lookup"}
	}`)
	out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("gpt-test", raw, false)
	if got := len(gjson.GetBytes(out, "tools").Array()); got != 1 {
		t.Fatalf("tools count = %d, want 1: %s", got, out)
	}
	if got := gjson.GetBytes(out, "parallel_tool_calls"); !got.Exists() || got.Bool() {
		t.Fatalf("parallel_tool_calls = %s, want false", got.Raw)
	}
	choice := gjson.GetBytes(out, "tool_choice")
	if !choice.IsObject() || choice.Get("type").String() != "function" || choice.Get("name").String() != "lookup" {
		t.Fatalf("tool_choice = %s, want original object", choice.Raw)
	}
}

func TestNormalizeReasoningEffort(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "empty", value: " ", want: ""},
		{name: "known mixed case", value: "\tAdaptive\r\n", want: "adaptive"},
		{name: "unknown lower fallback", value: "Custom-Effort", want: "custom-effort"},
	}

	for i := range tests {
		if got := normalizeReasoningEffort(tests[i].value); got != tests[i].want {
			t.Fatalf("%s: got %q, want %q", tests[i].name, got, tests[i].want)
		}
	}
}

func BenchmarkNormalizeReasoningEffort(b *testing.B) {
	for b.Loop() {
		if got := normalizeReasoningEffort(" XHIGH "); got != "xhigh" {
			b.Fatalf("normalizeReasoningEffort() = %q", got)
		}
	}
}

func TestConvertOpenAIResponsesRequestToChatDefaultsEmptyFunctionArguments(t *testing.T) {
	for _, argumentsField := range []string{"", `,"arguments":""`} {
		raw := []byte(`{"input":[{"type":"function_call","call_id":"call_1","name":"ping"` + argumentsField + `},{"type":"function_call_output","call_id":"call_1","output":"pong"}]}`)
		out := ConvertOpenAIResponsesRequestToOpenAIChatCompletions("gpt-4o", raw, false)
		if got := gjson.GetBytes(out, "messages.0.tool_calls.0.function.arguments").String(); got != "{}" {
			t.Fatalf("argumentsField=%q function.arguments = %q: %s", argumentsField, got, out)
		}
	}
}
