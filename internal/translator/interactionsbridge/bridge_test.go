package interactionsbridge

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestInteractionsBridgeRequestToOpenAIAndClaude(t *testing.T) {
	request := []byte(`{
		"model":"test-model",
		"input":"hello",
		"generation_config":{"temperature":0.2,"max_output_tokens":32},
		"tools":[{"type":"function","name":"lookup","description":"look up","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]
	}`)
	openAI := ConvertInteractionsRequestToOpenAI("test-model", request, false)
	if got := gjson.GetBytes(openAI, "messages.0.role").String(); got != "user" {
		t.Fatalf("OpenAI role = %q: %s", got, openAI)
	}
	if got := gjson.GetBytes(openAI, "messages.0.content").String(); got != "hello" {
		t.Fatalf("OpenAI content = %q: %s", got, openAI)
	}
	if got := gjson.GetBytes(openAI, "tools.0.function.name").String(); got != "lookup" {
		t.Fatalf("OpenAI tool missing: %s", openAI)
	}
	if got := gjson.GetBytes(openAI, "max_tokens").Int(); got != 32 {
		t.Fatalf("OpenAI max_tokens = %d: %s", got, openAI)
	}

	claude := ConvertInteractionsRequestToClaude("test-model", request, false)
	if got := gjson.GetBytes(claude, "messages.0.role").String(); got != "user" {
		t.Fatalf("Claude role = %q: %s", got, claude)
	}
	if got := gjson.GetBytes(claude, "messages.0.content.0.text").String(); got != "hello" && gjson.GetBytes(claude, "messages.0.content").String() != "hello" {
		t.Fatalf("Claude content missing: %s", claude)
	}
	if got := gjson.GetBytes(claude, "tools.0.name").String(); got != "lookup" {
		t.Fatalf("Claude tool missing: %s", claude)
	}
}

func TestInteractionsBridgeRequestToCodex(t *testing.T) {
	request := []byte(`{"model":"gpt-5-codex","input":"hello","generation_config":{"max_output_tokens":16}}`)
	out := ConvertInteractionsRequestToCodex("gpt-5-codex", request, false)
	if got := gjson.GetBytes(out, "model").String(); got != "gpt-5-codex" {
		t.Fatalf("Codex model = %q: %s", got, out)
	}
	if !gjson.GetBytes(out, "input").Exists() {
		t.Fatalf("Codex input missing: %s", out)
	}
}

func TestInteractionsBridgeOpenAINonStreamResponse(t *testing.T) {
	request := []byte(`{"model":"test-model","input":"hello"}`)
	response := []byte(`{"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi there"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}`)
	out := ConvertOpenAIResponseToInteractionsNonStream(context.Background(), "test-model", request, nil, response, nil)
	if got := gjson.GetBytes(out, "steps.0.type").String(); got != "model_output" {
		t.Fatalf("Interactions step type = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "steps.0.content.0.text").String(); got != "hi there" {
		t.Fatalf("Interactions text = %q: %s", got, out)
	}
}

func TestInteractionsBridgeClaudeNonStreamResponse(t *testing.T) {
	request := []byte(`{"model":"test-model","input":"hello"}`)
	response := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"test-model","content":[{"type":"text","text":"hi from claude"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`)
	out := ConvertClaudeResponseToInteractionsNonStream(context.Background(), "test-model", request, nil, response, nil)
	if got := gjson.GetBytes(out, "steps.0.type").String(); got != "model_output" {
		t.Fatalf("Claude bridge step type = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "steps.0.content.0.text").String(); got != "hi from claude" {
		t.Fatalf("Claude bridge text = %q: %s", got, out)
	}
}

func TestInteractionsBridgeClaudeStopReasonStatus(t *testing.T) {
	request := []byte(`{"model":"claude-test","input":"hello"}`)
	for _, tt := range []struct {
		stopReason string
		status     string
	}{
		{"tool_use", "requires_action"},
		{"max_tokens", "incomplete"},
		{"end_turn", "completed"},
	} {
		response := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"hi"}],"stop_reason":"` + tt.stopReason + `","usage":{"input_tokens":1,"output_tokens":1}}`)
		out := ConvertClaudeResponseToInteractionsNonStream(context.Background(), "claude-test", request, nil, response, nil)
		if got := gjson.GetBytes(out, "status").String(); got != tt.status {
			t.Fatalf("stop_reason %s status = %q, want %q: %s", tt.stopReason, got, tt.status, out)
		}
	}
}

func TestInteractionsBridgeClaudeStreamStopReasonStatus(t *testing.T) {
	request := []byte(`{"model":"claude-test","input":"hello"}`)
	chunks := [][]byte{
		[]byte(`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-test"}}`),
		[]byte(`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		[]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
		[]byte(`data: {"type":"content_block_stop","index":0}`),
		[]byte(`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}`),
	}
	var param any
	var events [][]byte
	for _, chunk := range chunks {
		events = append(events, ConvertClaudeResponseToInteractions(context.Background(), "claude-test", request, nil, chunk, &param)...)
	}
	for _, event := range events {
		if !bytes.Contains(event, []byte("event: interaction.completed")) {
			continue
		}
		for _, line := range bytes.Split(event, []byte("\n")) {
			if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("data:")) {
				continue
			}
			payload := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
			if got := gjson.GetBytes(payload, "interaction.status").String(); got != "requires_action" {
				t.Fatalf("stream interaction.status = %q: %s", got, event)
			}
			return
		}
	}
	t.Fatalf("missing interaction.completed: %s", bytes.Join(events, nil))
}

func TestInteractionsBridgeOpenAIStreamResponse(t *testing.T) {
	request := []byte(`{"model":"test-model","input":"hello"}`)
	chunks := [][]byte{
		[]byte(`data: {"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`),
		[]byte(`data: {"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`),
		[]byte(`data: [DONE]`),
	}
	var param any
	var all [][]byte
	for _, chunk := range chunks {
		all = append(all, ConvertOpenAIResponseToInteractions(context.Background(), "test-model", request, nil, chunk, &param)...)
	}
	joined := string(bytes.Join(all, nil))
	if !strings.Contains(joined, "event: step.delta") || !strings.Contains(joined, `"text":"hi"`) {
		t.Fatalf("stream bridge missing text delta: %s", joined)
	}
	if !strings.Contains(joined, "event: interaction.completed") {
		t.Fatalf("stream bridge missing completion: %s", joined)
	}
}

func TestInteractionsBridgeOpenAINullFinishKeepsStepOpen(t *testing.T) {
	request := []byte(`{"model":"test-model","input":"hello"}`)
	chunks := [][]byte{
		[]byte(`data: {"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"delta":{"content":"hel"},"finish_reason":null}]}`),
		[]byte(`data: {"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`),
		[]byte(`data: {"id":"chatcmpl_1","model":"test-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		[]byte(`data: [DONE]`),
	}
	var param any
	var events [][]byte
	for _, chunk := range chunks {
		events = append(events, ConvertOpenAIResponseToInteractions(context.Background(), "test-model", request, nil, chunk, &param)...)
	}
	startCount := 0
	stopCount := 0
	for _, event := range events {
		if bytes.Contains(event, []byte("event: step.start")) {
			startCount++
		}
		if bytes.Contains(event, []byte("event: step.stop")) {
			stopCount++
		}
	}
	if startCount != 1 || stopCount != 1 {
		t.Fatalf("step.start=%d step.stop=%d events=%s", startCount, stopCount, bytes.Join(events, nil))
	}
}
