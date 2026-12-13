package claude

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestGeminiClaudeParameterlessToolCallDefaultsToEmptyObject(t *testing.T) {
	input := []byte(`{"model":"gemini-3.5-flash","max_tokens":16,"messages":[{"role":"user","content":"find it"},{"role":"assistant","content":[{"type":"tool_use","id":"call_lookup","name":"lookup"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_lookup","content":"ok"}]}]}`)
	out := ConvertClaudeRequestToGemini("gemini-3.5-flash", input, false)
	args := gjson.GetBytes(out, "contents.1.parts.0.functionCall.args")
	if !args.IsObject() || args.Raw != "{}" {
		t.Fatalf("functionCall.args = %s, want {}; body=%s", args.Raw, out)
	}
}

func TestGeminiClaudeStreamIgnoresEmptyFinishReason(t *testing.T) {
	var param any
	first := ConvertGeminiResponseToClaude(context.Background(), "gemini-3.5-flash", nil, nil, []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":""}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`), &param)
	firstOutput := bytes.Join(first, nil)
	if bytes.Contains(firstOutput, []byte(`"type":"message_delta"`)) {
		t.Fatalf("empty finishReason emitted terminal event: %s", firstOutput)
	}
	terminal := ConvertGeminiResponseToClaude(context.Background(), "gemini-3.5-flash", nil, nil, []byte(`{"candidates":[{"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":4,"totalTokenCount":6}}`), &param)
	terminalOutput := string(bytes.Join(terminal, nil))
	if !strings.Contains(terminalOutput, `"stop_reason":"max_tokens"`) {
		t.Fatalf("MAX_TOKENS did not map to max_tokens: %s", terminalOutput)
	}
}

func TestClaudeToGeminiPreservesGenerationConstraintsAndStructuredOutput(t *testing.T) {
	input := []byte(`{
		"model":"gemini-4-neon",
		"max_tokens":500000,
		"stop_sequences":["STOP","",123,"END"],
		"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"messages":[{"role":"user","content":"hi"}]
	}`)
	out := ConvertClaudeRequestToGemini("gemini-4-neon", input, false)
	if got := gjson.GetBytes(out, "generationConfig.maxOutputTokens").Raw; got != "500000" {
		t.Fatalf("maxOutputTokens = %q: %s", got, out)
	}
	sequences := gjson.GetBytes(out, "generationConfig.stopSequences").Array()
	if len(sequences) != 2 || sequences[0].String() != "STOP" || sequences[1].String() != "END" {
		t.Fatalf("stopSequences = %s: %s", gjson.GetBytes(out, "generationConfig.stopSequences").Raw, out)
	}
	if got := gjson.GetBytes(out, "generationConfig.responseMimeType").String(); got != "application/json" {
		t.Fatalf("responseMimeType = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "generationConfig.responseJsonSchema.properties.answer.type").String(); got != "string" {
		t.Fatalf("responseJsonSchema lost: %s", out)
	}

	zero := ConvertClaudeRequestToGemini("claude-model", []byte(`{"max_tokens":0,"messages":[{"role":"user","content":"hi"}]}`), false)
	if got := gjson.GetBytes(zero, "generationConfig.maxOutputTokens").Raw; got != "0" {
		t.Fatalf("zero maxOutputTokens = %q: %s", got, zero)
	}
}
