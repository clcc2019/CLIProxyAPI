package usage

import "testing"

func TestDetailCloneIsDeep(t *testing.T) {
	iterations := []IterationUsage{{
		Type:          "message",
		InputTokens:   Int64Ptr(10),
		CacheCreation: &CacheDetails{ByTTL: map[string]int64{"5m": 3}},
	}}
	detail := Detail{
		InputTokens:           100,
		TextInputTokens:       Int64Ptr(70),
		CacheDetails:          &CacheDetails{Ephemeral5mInputTokens: Int64Ptr(3), ByTTL: map[string]int64{"5m": 3}},
		ToolUsageDetails:      &ToolUsageDetails{WebSearchCalls: Int64Ptr(2), Extra: map[string]int64{"custom": 1}},
		Iterations:            &iterations,
		CostDetails:           &CostDetails{Cost: Float64Ptr(0.01)},
		RequestedImageDetails: &ImageDetails{Size: "1024x1024"},
	}
	clone := detail.Clone()
	*clone.TextInputTokens = 1
	clone.CacheDetails.ByTTL["5m"] = 9
	*clone.ToolUsageDetails.WebSearchCalls = 9
	clone.ToolUsageDetails.Extra["custom"] = 9
	(*clone.Iterations)[0].CacheCreation.ByTTL["5m"] = 9
	*clone.CostDetails.Cost = 9
	clone.RequestedImageDetails.Size = "256x256"

	if *detail.TextInputTokens != 70 || detail.CacheDetails.ByTTL["5m"] != 3 || *detail.ToolUsageDetails.WebSearchCalls != 2 || detail.ToolUsageDetails.Extra["custom"] != 1 {
		t.Fatalf("detail mutated through clone: %+v", detail)
	}
	if (*detail.Iterations)[0].CacheCreation.ByTTL["5m"] != 3 || *detail.CostDetails.Cost != 0.01 || detail.RequestedImageDetails.Size != "1024x1024" {
		t.Fatalf("nested detail mutated through clone: %+v", detail)
	}
}
