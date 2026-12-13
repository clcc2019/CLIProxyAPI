package helps

import (
	"context"
	"errors"
	"github.com/tidwall/gjson"
	"io"
	"testing"
)

func TestGeminiStreamOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, payload                string
		readErr                      error
		canceled, truncated, success bool
	}{
		{name: "empty EOF", truncated: true},
		{name: "partial generation", payload: `{"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}`, truncated: true},
		{name: "read failure", readErr: io.ErrUnexpectedEOF, truncated: true},
		{name: "finish", payload: `{"candidates":[{"finishReason":"STOP"}]}`, success: true},
		{name: "blocked", payload: `{"promptFeedback":{"blockReason":"SAFETY"}}`, success: true},
		{name: "canceled", canceled: true},
		{name: "cancel after finish", payload: `{"candidates":[{"finishReason":"STOP"}]}`, readErr: context.Canceled, canceled: true, success: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s GeminiStreamState
			s.Observe([]byte("data: " + tc.payload))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			err := s.Finish(ctx, tc.readErr)
			if tc.success {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if tc.truncated {
				var marked interface{ IsStreamTruncated() bool }
				if !errors.As(err, &marked) || !marked.IsStreamTruncated() {
					t.Fatalf("expected truncation, got %v", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected cancellation, got %v", err)
			}
		})
	}
}

func TestGeminiStreamUsageAcrossFrames(t *testing.T) {
	var s GeminiStreamState
	s.Observe([]byte(`data: {"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40}}`))
	s.Observe([]byte(`data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":12,"thoughtsTokenCount":3,"totalTokenCount":115}}`))
	if s.Detail.InputTokens != 100 || s.Detail.OutputTokens != 12 || s.Detail.ReasoningTokens != 3 || s.Detail.CachedTokens != 40 || s.Detail.TotalTokens != 115 {
		t.Fatalf("usage lost: %+v", s.Detail)
	}
}

func TestGeminiStreamWaitsForAllObservedCandidates(t *testing.T) {
	var s GeminiStreamState
	s.Observe([]byte(`data: {"response":{"candidates":[{"index":0,"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"pending"}]}}],"usageMetadata":{"promptTokenCount":9}}}`))
	if s.Terminal || s.Finish(context.Background(), nil) == nil {
		t.Fatal("partial second candidate treated as complete")
	}
	s.Observe([]byte(`data: {"response":{"candidates":[{"index":1,"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":4}}}`))
	if err := s.Finish(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if s.Detail.InputTokens != 9 || s.Detail.OutputTokens != 4 {
		t.Fatalf("wrapped usage lost: %+v", s.Detail)
	}
}

func TestGeminiStreamRequiresRequestedCandidates(t *testing.T) {
	var s GeminiStreamState
	s.ExpectCandidates([]byte(`{"request":{"generationConfig":{"candidateCount":2}}}`))
	s.Observe([]byte(`data: {"response":{"candidates":[{"index":0,"finishReason":"STOP"}]}}`))
	if s.Finish(context.Background(), nil) == nil {
		t.Fatal("missing requested candidate treated as complete")
	}
	s.Observe([]byte(`data: {"response":{"candidates":[{"index":1,"finishReason":"STOP"}]}}`))
	if err := s.Finish(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravitySchemaCleanupPreservesConversation(t *testing.T) {
	payload := []byte(`{"request":{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"type":"data","const":7,"default":"keep","$ref":"user-value"}}}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"$defs":{"item":{"type":"string"}},"type":"object","properties":{"value":{"$ref":"#/$defs/item"}}}}]}]}}`)
	before := gjson.GetBytes(payload, "request.contents").Raw
	for _, claude := range []bool{false, true} {
		got := CleanAntigravityRequestSchemas(payload, claude, true)
		if gjson.GetBytes(got, "request.contents").Raw != before {
			t.Fatalf("conversation mutated: %s", got)
		}
		schema := gjson.GetBytes(got, "request.tools.0.functionDeclarations.0.parameters")
		if !schema.Exists() || schema.Get("properties.value.type").String() != "string" || schema.Get("properties.value.$ref").Exists() {
			t.Fatalf("ref not resolved: %s", got)
		}
		if gjson.GetBytes(got, "request.tools.0.functionDeclarations.0.parametersJsonSchema").Exists() {
			t.Fatalf("source schema left behind: %s", got)
		}
	}
}
