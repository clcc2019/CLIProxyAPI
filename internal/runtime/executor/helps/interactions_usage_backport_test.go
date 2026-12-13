package helps

import "testing"

func TestParseInteractionsUsageAndStreamFrame(t *testing.T) {
	detail := ParseInteractionsUsage([]byte(`{"usage":{"input_tokens":3,"output_tokens":4,"reasoning_tokens":5,"cached_tokens":2,"total_tokens":12}}`))
	if detail.InputTokens != 3 || detail.OutputTokens != 4 || detail.ReasoningTokens != 5 || detail.CacheReadTokens != 2 || detail.TotalTokens != 12 {
		t.Fatalf("ParseInteractionsUsage() = %+v", detail)
	}
	streamDetail, ok := ParseInteractionsStreamUsage([]byte(`data: {"event_type":"interaction.completed","interaction":{"usage":{"input_tokens":2,"output_tokens":6,"total_tokens":8}}}`))
	if !ok || streamDetail.InputTokens != 2 || streamDetail.OutputTokens != 6 || streamDetail.TotalTokens != 8 {
		t.Fatalf("ParseInteractionsStreamUsage() = (%+v, %v)", streamDetail, ok)
	}
}
