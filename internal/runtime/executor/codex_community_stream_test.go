package executor

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

func TestCodexSSECommunityStreamTermination(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		wantError bool
	}{
		{name: "disconnect before output", wantError: true},
		{name: "disconnect after output", body: `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n", wantError: true},
		{name: "legacy done", body: `data: {"type":"response.done","response":{"id":"r1","status":"completed","output":[]}}` + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(codexRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: newCodexUnexpectedEOFBody(tc.body), Request: req}, nil
			})))
			auth := &cliproxyauth.Auth{Attributes: map[string]string{"api_key": "test", "base_url": "https://codex.test"}}
			result, err := NewCodexExecutor(&config.Config{}).ExecuteStream(ctx, auth,
				cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(`{"model":"gpt-5.4","input":"hello"}`)},
				cliproxyexecutor.Options{Stream: true, SourceFormat: sdktranslator.FromString("openai-response")})
			if err != nil {
				t.Fatal(err)
			}
			var streamErr error
			var output bytes.Buffer
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					streamErr = chunk.Err
				}
				output.Write(chunk.Payload)
			}
			if (streamErr != nil) != tc.wantError {
				t.Fatalf("stream error = %v, want error=%t", streamErr, tc.wantError)
			}
			if calls.Load() != 1 {
				t.Fatalf("upstream requests = %d, want 1", calls.Load())
			}
			if !tc.wantError && (!strings.Contains(output.String(), "response.completed") || strings.Contains(output.String(), "response.done")) {
				t.Fatalf("legacy completion was not normalized: %s", output.String())
			}
		})
	}
}

func TestCodexHTTPAggregateRecognizesLegacyDone(t *testing.T) {
	result, err := collectCodexResponseAggregateWithIdleTimeout(newCodexUnexpectedEOFBody(`data: {"type":"response.done","response":{"id":"r1","output":[]}}`+"\n\n"), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(result.completedData, []byte("response.completed")) {
		t.Fatalf("missing completed response: %s", result.completedData)
	}
}
