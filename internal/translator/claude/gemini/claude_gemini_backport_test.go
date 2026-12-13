package gemini

import (
	"context"
	"testing"

	"github.com/tidwall/gjson"
)

func TestClaudeGeminiStreamPreservesMaxTokensFinishReason(t *testing.T) {
	var param any
	chunks := ConvertClaudeResponseToGemini(context.Background(), "claude-sonnet-4-5", nil, nil, []byte(`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"input_tokens":2,"output_tokens":4}}`), &param)
	if len(chunks) != 1 {
		t.Fatalf("chunk count = %d, want 1", len(chunks))
	}
	if got := gjson.GetBytes(chunks[0], "candidates.0.finishReason").String(); got != "MAX_TOKENS" {
		t.Fatalf("finishReason = %q, want MAX_TOKENS; body=%s", got, chunks[0])
	}
}
