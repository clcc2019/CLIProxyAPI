package usage

import "maps"

// CacheDetails holds prompt-cache configuration and TTL-bucketed write counts.
type CacheDetails struct {
	Mode                    string           `json:"mode,omitempty"`
	TTL                     string           `json:"ttl,omitempty"`
	Retention               string           `json:"retention,omitempty"`
	Ephemeral5mInputTokens  *int64           `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral30mInputTokens *int64           `json:"ephemeral_30m_input_tokens,omitempty"`
	Ephemeral1hInputTokens  *int64           `json:"ephemeral_1h_input_tokens,omitempty"`
	Ephemeral12hInputTokens *int64           `json:"ephemeral_12h_input_tokens,omitempty"`
	ByTTL                   map[string]int64 `json:"by_ttl,omitempty"`
}

// ToolUsageDetails holds server-side tool execution counters.
type ToolUsageDetails struct {
	WebSearchCalls         *int64           `json:"web_search_calls,omitempty"`
	WebSearchQueries       *int64           `json:"web_search_queries,omitempty"`
	WebFetchCalls          *int64           `json:"web_fetch_calls,omitempty"`
	NumSearchResults       *int64           `json:"num_search_results,omitempty"`
	NumSourcesUsed         *int64           `json:"num_sources_used,omitempty"`
	NumServerSideToolsUsed *int64           `json:"num_server_side_tools_used,omitempty"`
	ToolCallsRequested     *int64           `json:"tool_calls_requested,omitempty"`
	ToolCallsExecuted      *int64           `json:"tool_calls_executed,omitempty"`
	XSearchCalls           *int64           `json:"x_search_calls,omitempty"`
	XPostsFetched          *int64           `json:"x_posts_fetched,omitempty"`
	XUsersFetched          *int64           `json:"x_users_fetched,omitempty"`
	CodeExecutionCalls     *int64           `json:"code_execution_calls,omitempty"`
	FileSearchCalls        *int64           `json:"file_search_calls,omitempty"`
	MCPCalls               *int64           `json:"mcp_calls,omitempty"`
	DocumentSearchCalls    *int64           `json:"document_search_calls,omitempty"`
	ImageGenerationCalls   *int64           `json:"image_generation_calls,omitempty"`
	Extra                  map[string]int64 `json:"extra,omitempty"`
}

// IterationUsage holds one usage entry reported in usage.iterations[].
type IterationUsage struct {
	Type                     string        `json:"type,omitempty"`
	Model                    string        `json:"model,omitempty"`
	InputTokens              *int64        `json:"input_tokens,omitempty"`
	OutputTokens             *int64        `json:"output_tokens,omitempty"`
	ThinkingTokens           *int64        `json:"thinking_tokens,omitempty"`
	ReasoningTokens          *int64        `json:"reasoning_tokens,omitempty"`
	CacheReadInputTokens     *int64        `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int64        `json:"cache_creation_input_tokens,omitempty"`
	CacheCreation5mTokens    *int64        `json:"cache_creation_5m_tokens,omitempty"`
	CacheCreation1hTokens    *int64        `json:"cache_creation_1h_tokens,omitempty"`
	CacheCreation            *CacheDetails `json:"cache_creation,omitempty"`
}

// ImageDetails holds image/video generation attributes.
type ImageDetails struct {
	Size           string `json:"size,omitempty"`
	Resolution     string `json:"resolution,omitempty"`
	ImageSize      string `json:"image_size,omitempty"`
	AspectRatio    string `json:"aspect_ratio,omitempty"`
	Quality        string `json:"quality,omitempty"`
	Background     string `json:"background,omitempty"`
	OutputFormat   string `json:"output_format,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	MimeType       string `json:"mime_type,omitempty"`
	InputFidelity  string `json:"input_fidelity,omitempty"`
}

// MediaCounts holds prompt/completion media counts and audio duration.
type MediaCounts struct {
	PromptMedia     *int64   `json:"prompt_media,omitempty"`
	CompletionMedia *int64   `json:"completion_media,omitempty"`
	PromptAudio     *int64   `json:"prompt_audio,omitempty"`
	AudioSeconds    *float64 `json:"audio_seconds,omitempty"`
}

// CostDetails holds optional upstream-reported cost information.
type CostDetails struct {
	Cost                             *float64 `json:"cost,omitempty"`
	CostInUSDTicks                   *int64   `json:"cost_in_usd_ticks,omitempty"`
	IsBYOK                           *bool    `json:"is_byok,omitempty"`
	UpstreamInferenceCost            *float64 `json:"upstream_inference_cost,omitempty"`
	UpstreamInferencePromptCost      *float64 `json:"upstream_inference_prompt_cost,omitempty"`
	UpstreamInferenceCompletionsCost *float64 `json:"upstream_inference_completions_cost,omitempty"`
}

// Int64Ptr returns a pointer to v.
func Int64Ptr(v int64) *int64 { return &v }

// Float64Ptr returns a pointer to v.
func Float64Ptr(v float64) *float64 { return &v }

// BoolPtr returns a pointer to v.
func BoolPtr(v bool) *bool { return &v }

// CloneInt64Ptr copies p when non-nil.
func CloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Clone returns a deep copy.
func (c *CacheDetails) Clone() *CacheDetails {
	if c == nil {
		return nil
	}
	out := &CacheDetails{
		Mode:                    c.Mode,
		TTL:                     c.TTL,
		Retention:               c.Retention,
		Ephemeral5mInputTokens:  CloneInt64Ptr(c.Ephemeral5mInputTokens),
		Ephemeral30mInputTokens: CloneInt64Ptr(c.Ephemeral30mInputTokens),
		Ephemeral1hInputTokens:  CloneInt64Ptr(c.Ephemeral1hInputTokens),
		Ephemeral12hInputTokens: CloneInt64Ptr(c.Ephemeral12hInputTokens),
	}
	if len(c.ByTTL) > 0 {
		out.ByTTL = maps.Clone(c.ByTTL)
	}
	return out
}

// SumTokens returns the sum of TTL-bucketed cache-write counts.
func (c *CacheDetails) SumTokens() (int64, bool) {
	if c == nil || len(c.ByTTL) == 0 {
		return 0, false
	}
	var sum int64
	for _, value := range c.ByTTL {
		if value < 0 || sum > int64(^uint64(0)>>1)-value {
			return 0, false
		}
		sum += value
	}
	return sum, true
}

// Clone returns a deep copy.
func (t *ToolUsageDetails) Clone() *ToolUsageDetails {
	if t == nil {
		return nil
	}
	out := &ToolUsageDetails{
		WebSearchCalls:         CloneInt64Ptr(t.WebSearchCalls),
		WebSearchQueries:       CloneInt64Ptr(t.WebSearchQueries),
		WebFetchCalls:          CloneInt64Ptr(t.WebFetchCalls),
		NumSearchResults:       CloneInt64Ptr(t.NumSearchResults),
		NumSourcesUsed:         CloneInt64Ptr(t.NumSourcesUsed),
		NumServerSideToolsUsed: CloneInt64Ptr(t.NumServerSideToolsUsed),
		ToolCallsRequested:     CloneInt64Ptr(t.ToolCallsRequested),
		ToolCallsExecuted:      CloneInt64Ptr(t.ToolCallsExecuted),
		XSearchCalls:           CloneInt64Ptr(t.XSearchCalls),
		XPostsFetched:          CloneInt64Ptr(t.XPostsFetched),
		XUsersFetched:          CloneInt64Ptr(t.XUsersFetched),
		CodeExecutionCalls:     CloneInt64Ptr(t.CodeExecutionCalls),
		FileSearchCalls:        CloneInt64Ptr(t.FileSearchCalls),
		MCPCalls:               CloneInt64Ptr(t.MCPCalls),
		DocumentSearchCalls:    CloneInt64Ptr(t.DocumentSearchCalls),
		ImageGenerationCalls:   CloneInt64Ptr(t.ImageGenerationCalls),
	}
	if len(t.Extra) > 0 {
		out.Extra = maps.Clone(t.Extra)
	}
	return out
}

// Clone returns a deep copy.
func (d *ImageDetails) Clone() *ImageDetails {
	if d == nil {
		return nil
	}
	out := *d
	return &out
}

// Clone returns a deep copy.
func (m *MediaCounts) Clone() *MediaCounts {
	if m == nil {
		return nil
	}
	return &MediaCounts{
		PromptMedia:     CloneInt64Ptr(m.PromptMedia),
		CompletionMedia: CloneInt64Ptr(m.CompletionMedia),
		PromptAudio:     CloneInt64Ptr(m.PromptAudio),
		AudioSeconds:    cloneFloat64Ptr(m.AudioSeconds),
	}
}

// Clone returns a deep copy.
func (it IterationUsage) Clone() IterationUsage {
	return IterationUsage{
		Type:                     it.Type,
		Model:                    it.Model,
		InputTokens:              CloneInt64Ptr(it.InputTokens),
		OutputTokens:             CloneInt64Ptr(it.OutputTokens),
		ThinkingTokens:           CloneInt64Ptr(it.ThinkingTokens),
		ReasoningTokens:          CloneInt64Ptr(it.ReasoningTokens),
		CacheReadInputTokens:     CloneInt64Ptr(it.CacheReadInputTokens),
		CacheCreationInputTokens: CloneInt64Ptr(it.CacheCreationInputTokens),
		CacheCreation5mTokens:    CloneInt64Ptr(it.CacheCreation5mTokens),
		CacheCreation1hTokens:    CloneInt64Ptr(it.CacheCreation1hTokens),
		CacheCreation:            it.CacheCreation.Clone(),
	}
}

// CloneIterations returns a deep copy of items.
func CloneIterations(items []IterationUsage) []IterationUsage {
	if len(items) == 0 {
		return nil
	}
	out := make([]IterationUsage, len(items))
	for i := range items {
		out[i] = items[i].Clone()
	}
	return out
}

// IterationsPtr returns a cloned non-empty slice pointer.
func IterationsPtr(items []IterationUsage) *[]IterationUsage {
	cloned := CloneIterations(items)
	if len(cloned) == 0 {
		return nil
	}
	return &cloned
}

// IterationSlice returns a deep copy of Detail.Iterations.
func (d Detail) IterationSlice() []IterationUsage {
	if d.Iterations == nil {
		return nil
	}
	return CloneIterations(*d.Iterations)
}

// Clone returns a deep copy of Detail.
func (d Detail) Clone() Detail {
	out := d
	out.CacheCreation5mTokens = CloneInt64Ptr(d.CacheCreation5mTokens)
	out.CacheCreation30mTokens = CloneInt64Ptr(d.CacheCreation30mTokens)
	out.CacheCreation1hTokens = CloneInt64Ptr(d.CacheCreation1hTokens)
	out.CacheCreation12hTokens = CloneInt64Ptr(d.CacheCreation12hTokens)
	out.TextInputTokens = CloneInt64Ptr(d.TextInputTokens)
	out.ImageInputTokens = CloneInt64Ptr(d.ImageInputTokens)
	out.AudioInputTokens = CloneInt64Ptr(d.AudioInputTokens)
	out.VideoInputTokens = CloneInt64Ptr(d.VideoInputTokens)
	out.FileInputTokens = CloneInt64Ptr(d.FileInputTokens)
	out.CachedTextTokens = CloneInt64Ptr(d.CachedTextTokens)
	out.CachedImageTokens = CloneInt64Ptr(d.CachedImageTokens)
	out.CachedAudioTokens = CloneInt64Ptr(d.CachedAudioTokens)
	out.TextOutputTokens = CloneInt64Ptr(d.TextOutputTokens)
	out.ImageOutputTokens = CloneInt64Ptr(d.ImageOutputTokens)
	out.AudioOutputTokens = CloneInt64Ptr(d.AudioOutputTokens)
	out.AcceptedPredictionTokens = CloneInt64Ptr(d.AcceptedPredictionTokens)
	out.RejectedPredictionTokens = CloneInt64Ptr(d.RejectedPredictionTokens)
	out.WebSearchRequests = CloneInt64Ptr(d.WebSearchRequests)
	out.ImageCount = CloneInt64Ptr(d.ImageCount)
	out.CacheDetails = d.CacheDetails.Clone()
	out.RequestedImageDetails = d.RequestedImageDetails.Clone()
	out.ImageDetails = d.ImageDetails.Clone()
	out.MediaCounts = d.MediaCounts.Clone()
	out.ToolUsageDetails = d.ToolUsageDetails.Clone()
	out.Iterations = IterationsPtr(d.IterationSlice())
	out.CostDetails = d.CostDetails.Clone()
	return out
}

// Clone returns a deep copy.
func (c *CostDetails) Clone() *CostDetails {
	if c == nil {
		return nil
	}
	return &CostDetails{
		Cost:                             cloneFloat64Ptr(c.Cost),
		CostInUSDTicks:                   CloneInt64Ptr(c.CostInUSDTicks),
		IsBYOK:                           cloneBoolPtr(c.IsBYOK),
		UpstreamInferenceCost:            cloneFloat64Ptr(c.UpstreamInferenceCost),
		UpstreamInferencePromptCost:      cloneFloat64Ptr(c.UpstreamInferencePromptCost),
		UpstreamInferenceCompletionsCost: cloneFloat64Ptr(c.UpstreamInferenceCompletionsCost),
	}
}
