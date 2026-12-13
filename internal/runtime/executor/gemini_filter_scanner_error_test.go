package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/clienterror"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

func TestGeminiStreamDoesNotFlushPendingFilterOnScannerError(t *testing.T) {
	filterFrame := `{"candidates":[{"content":{"parts":[{"text":"` + clienterror.GeminiFilterBlockMessagePrefix + ` Please review ` + clienterror.GeminiFilterBlockPolicyURL + `"}]}}]}`
	for _, trailing := range []string{"", "data: {"} {
		t.Run(trailing, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Length", "1000")
				_, _ = io.WriteString(w, "data: "+filterFrame+"\n\n"+trailing)
			}))
			defer server.Close()

			auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
			stream, err := NewGeminiExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
				Model:   "gemini-2.5-flash",
				Payload: []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
			}, cliproxyexecutor.Options{Stream: true, SourceFormat: sdktranslator.FormatGemini, ResponseFormat: sdktranslator.FormatGemini})
			if err != nil {
				t.Fatalf("ExecuteStream() error = %v", err)
			}
			var output bytes.Buffer
			var streamErr error
			for chunk := range stream.Chunks {
				output.Write(chunk.Payload)
				if chunk.Err != nil {
					streamErr = chunk.Err
				}
			}
			if bytes.Contains(output.Bytes(), []byte(clienterror.GeminiFilterBlockMessagePrefix)) {
				t.Fatalf("filter frame leaked after scanner error: %s", output.Bytes())
			}
			var truncated interface{ IsStreamTruncated() bool }
			if !errors.As(streamErr, &truncated) || !truncated.IsStreamTruncated() {
				t.Fatalf("stream error = %v, want truncated", streamErr)
			}
		})
	}
}
