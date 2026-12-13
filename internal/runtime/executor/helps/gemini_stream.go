package helps

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	"github.com/tidwall/gjson"
)

// GeminiStreamState retains cumulative usage until the stream outcome is known.
// An accepted generation must never be retried merely because its stream ended early.
type GeminiStreamState struct {
	Terminal           bool
	Detail             usage.Detail
	candidates         map[int64]bool
	blocked            bool
	expectedCandidates int64
}

// ExpectCandidates records an explicitly configured candidate count, including
// wrapped Cloud Code Assist requests. Missing candidates cannot complete a turn.
func (s *GeminiStreamState) ExpectCandidates(request []byte) {
	root := gjson.ParseBytes(request)
	if wrapped := root.Get("request"); wrapped.IsObject() {
		root = wrapped
	}
	for _, path := range []string{"generationConfig.candidateCount", "generation_config.candidate_count"} {
		if count := root.Get(path).Int(); count > s.expectedCandidates {
			s.expectedCandidates = count
		}
	}
}

func (s *GeminiStreamState) Observe(line []byte) {
	payload := JSONPayload(line)
	root := gjson.ParseBytes(payload)
	// Cloud Code Assist and Antigravity wrap the same Gemini response.
	if response := root.Get("response"); response.IsObject() {
		root = response
	}
	root.Get("candidates").ForEach(func(index, candidate gjson.Result) bool {
		if s.candidates == nil {
			s.candidates = make(map[int64]bool)
		}
		id := index.Int()
		if explicit := candidate.Get("index"); explicit.Exists() {
			id = explicit.Int()
		}
		finished := strings.TrimSpace(candidate.Get("finishReason").String()) != "" || strings.TrimSpace(candidate.Get("finish_reason").String()) != ""
		s.candidates[id] = s.candidates[id] || finished
		return true
	})
	if strings.TrimSpace(root.Get("promptFeedback.blockReason").String()) != "" || strings.TrimSpace(root.Get("prompt_feedback.block_reason").String()) != "" {
		s.blocked = true
	}
	s.Terminal = s.blocked || (len(s.candidates) > 0 && int64(len(s.candidates)) >= s.expectedCandidates)
	if !s.blocked {
		for _, finished := range s.candidates {
			s.Terminal = s.Terminal && finished
		}
	}
	if detail, ok := ParseGeminiCLIStreamUsage(line); ok {
		s.Detail.InputTokens = max(s.Detail.InputTokens, detail.InputTokens)
		s.Detail.OutputTokens = max(s.Detail.OutputTokens, detail.OutputTokens)
		s.Detail.ReasoningTokens = max(s.Detail.ReasoningTokens, detail.ReasoningTokens)
		s.Detail.CachedTokens = max(s.Detail.CachedTokens, detail.CachedTokens)
		s.Detail.CacheReadTokens = max(s.Detail.CacheReadTokens, detail.CacheReadTokens)
		s.Detail.TotalTokens = max(s.Detail.TotalTokens, detail.TotalTokens)
	}
}

func (s *GeminiStreamState) Finish(ctx context.Context, scanErr error) error {
	if s.Terminal && (scanErr == nil || errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded)) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if scanErr != nil {
		return &geminiStreamTruncatedError{cause: scanErr}
	}
	if !s.Terminal {
		return &geminiStreamTruncatedError{}
	}
	return nil
}

type geminiStreamTruncatedError struct{ cause error }

func (e *geminiStreamTruncatedError) Error() string {
	if e.cause != nil {
		return "upstream stream interrupted: " + e.cause.Error()
	}
	return "upstream stream closed before finishReason"
}
func (e *geminiStreamTruncatedError) Unwrap() error           { return e.cause }
func (e *geminiStreamTruncatedError) StatusCode() int         { return http.StatusBadGateway }
func (e *geminiStreamTruncatedError) IsStreamTruncated() bool { return true }
