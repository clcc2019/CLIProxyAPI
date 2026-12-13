package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
)

func TestParseOpenAIUsageStructuredDetails(t *testing.T) {
	detail := ParseOpenAIUsage([]byte(`{
		"usage":{
			"input_tokens":100,
			"output_tokens":50,
			"total_tokens":150,
			"input_tokens_details":{
				"text_tokens":70,
				"image_tokens":20,
				"audio_tokens":10,
				"cached_text_tokens":15
			},
			"output_tokens_details":{
				"text_tokens":40,
				"image_tokens":10,
				"reasoning_tokens":5
			},
			"server_side_tool_usage_details":{
				"web_search":2,
				"code_execution":1
			},
			"cost":0.012,
			"is_byok":true,
			"iterations":[{"type":"message","model":"gpt-6","input_tokens":10,"output_tokens":5}]
		}
	}`))
	if detail.TextInputTokens == nil || *detail.TextInputTokens != 70 {
		t.Fatalf("text input = %v", detail.TextInputTokens)
	}
	if detail.ImageInputTokens == nil || *detail.ImageInputTokens != 20 {
		t.Fatalf("image input = %v", detail.ImageInputTokens)
	}
	if detail.ToolUsageDetails == nil || detail.ToolUsageDetails.WebSearchCalls == nil || *detail.ToolUsageDetails.WebSearchCalls != 2 {
		t.Fatalf("tool usage = %+v", detail.ToolUsageDetails)
	}
	if detail.CostDetails == nil || detail.CostDetails.Cost == nil || *detail.CostDetails.Cost != 0.012 {
		t.Fatalf("cost = %+v", detail.CostDetails)
	}
	if detail.Iterations == nil || len(*detail.Iterations) != 1 {
		t.Fatalf("iterations = %+v", detail.Iterations)
	}
}

func TestParseClaudeUsageCacheAndServerTools(t *testing.T) {
	detail := ParseClaudeUsage([]byte(`{
		"usage":{
			"input_tokens":10,
			"output_tokens":5,
			"cache_read_input_tokens":20,
			"cache_creation_input_tokens":30,
			"cache_creation":{
				"ephemeral_5m_input_tokens":12,
				"ephemeral_1h_input_tokens":18
			},
			"server_tool_use":{"web_search_requests":3},
			"iterations":[{"type":"message","input_tokens":4,"output_tokens":2}]
		}
	}`))
	if detail.InputTokens != 60 || detail.CachedTokens != 20 || detail.CacheCreationTokens != 30 {
		t.Fatalf("token detail = %+v", detail)
	}
	if detail.CacheDetails == nil || detail.CacheDetails.Ephemeral5mInputTokens == nil || *detail.CacheDetails.Ephemeral5mInputTokens != 12 {
		t.Fatalf("cache details = %+v", detail.CacheDetails)
	}
	if detail.ToolUsageDetails == nil || detail.ToolUsageDetails.WebSearchCalls == nil || *detail.ToolUsageDetails.WebSearchCalls != 3 {
		t.Fatalf("tool usage = %+v", detail.ToolUsageDetails)
	}
	if detail.Iterations == nil || len(*detail.Iterations) != 1 {
		t.Fatalf("iterations = %+v", detail.Iterations)
	}
}

func TestParseGeminiUsageModalityDetails(t *testing.T) {
	detail := ParseGeminiUsage([]byte(`{
		"usageMetadata":{
			"promptTokenCount":100,
			"candidatesTokenCount":50,
			"thoughtsTokenCount":5,
			"totalTokenCount":155,
			"cachedContentTokenCount":20,
			"promptTokensDetails":[
				{"modality":"TEXT","tokenCount":70},
				{"modality":"IMAGE","tokenCount":30}
			],
			"candidatesTokensDetails":[
				{"modality":"TEXT","tokenCount":45},
				{"modality":"IMAGE","tokenCount":5}
			],
			"cacheTokensDetails":[{"modality":"TEXT","tokenCount":20}]
		}
	}`))
	if detail.TextInputTokens == nil || *detail.TextInputTokens != 70 {
		t.Fatalf("text input = %v", detail.TextInputTokens)
	}
	if detail.ImageInputTokens == nil || *detail.ImageInputTokens != 30 {
		t.Fatalf("image input = %v", detail.ImageInputTokens)
	}
	if detail.TextOutputTokens == nil || *detail.TextOutputTokens != 45 {
		t.Fatalf("text output = %v", detail.TextOutputTokens)
	}
	if detail.CachedTextTokens == nil || *detail.CachedTextTokens != 20 {
		t.Fatalf("cached text = %v", detail.CachedTextTokens)
	}
}

func TestStreamUsageBufferMergesStructuredOnlyUpdate(t *testing.T) {
	buffer := &StreamUsageBuffer{}
	buffer.Observe(usage.Detail{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}, true)
	structured := usage.Detail{}
	structured.ToolUsageDetails = &usage.ToolUsageDetails{WebSearchCalls: usage.Int64Ptr(2)}
	buffer.Observe(structured, true)
	detail, ok := buffer.Detail()
	if !ok || detail.InputTokens != 100 || detail.OutputTokens != 20 || detail.ToolUsageDetails == nil {
		t.Fatalf("merged detail = %+v ok=%v", detail, ok)
	}
}
