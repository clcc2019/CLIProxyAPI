package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

func TestGeminiStreamIdleAndCancellation(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "unfinished", true: "terminal tail"}[terminal], func(t *testing.T) {
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			go func() {
				frame := `data: {"response":{"candidates":[{"content":{"parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":7}}}`
				if terminal {
					frame = `data: {"response":{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7}}}`
				}
				_, _ = io.WriteString(writer, frame+"\n\n")
			}()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			state, err := readGeminiStreamWithIdleTimeout(ctx, reader, 30*time.Millisecond, func([]byte) error { return nil })
			if ctx.Err() != nil {
				t.Fatal("idle watchdog did not release the read")
			}
			if state.Detail.InputTokens != 7 {
				t.Fatalf("lost usage: %+v", state.Detail)
			}
			if terminal {
				if err != nil {
					t.Fatalf("completed stream failed while draining: %v", err)
				}
			} else {
				var truncated interface{ IsStreamTruncated() bool }
				if !errors.As(err, &truncated) || !truncated.IsStreamTruncated() {
					t.Fatalf("want truncation, got %v", err)
				}
			}
		})
	}
	t.Run("cancel blocked read", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := readGeminiStreamWithIdleTimeout(ctx, reader, time.Second, func([]byte) error { return nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want cancellation, got %v", err)
		}
	})
}

type geminiStreamTestTransport func(*http.Request) (*http.Response, error)

func (f geminiStreamTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGeminiCLIStreamRequiresFinishBeforeCompletion(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "truncated", true: "complete"}[terminal], func(t *testing.T) {
			frames := "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}]}}\n\n"
			if terminal {
				frames += "data: {\"response\":{\"candidates\":[{\"finishReason\":\"STOP\"}]}}\n\n"
			}
			rt := geminiStreamTestTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frames)), Request: r}, nil
			})
			ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), "cliproxy.roundtripper", rt), time.Second)
			defer cancel()
			auth := &cliproxyauth.Auth{ID: "cli-completion", Provider: "gemini-cli", Metadata: map[string]any{"access_token": "test", "expiry": time.Now().Add(time.Hour).Format(time.RFC3339)}}
			stream, err := NewGeminiCLIExecutor(&config.Config{}).ExecuteStream(ctx, auth, cliproxyexecutor.Request{Model: "gemini-2.5-flash", Payload: []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai")})
			if err != nil {
				t.Fatal(err)
			}
			var streamErr error
			var output strings.Builder
			for chunk := range stream.Chunks {
				if chunk.Err != nil {
					streamErr = chunk.Err
				}
				output.Write(chunk.Payload)
			}
			if terminal {
				if streamErr != nil {
					t.Fatal(streamErr)
				}
			} else {
				var truncated interface{ IsStreamTruncated() bool }
				if !errors.As(streamErr, &truncated) || !truncated.IsStreamTruncated() {
					t.Fatalf("want truncation, got %v", streamErr)
				}
				if strings.Contains(output.String(), "[DONE]") {
					t.Fatal("truncated stream emitted completion")
				}
			}
		})
	}
}

func TestAntigravityStreamAndAggregateRequireTerminal(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		for _, terminal := range []bool{false, true} {
			name := map[bool]string{false: "aggregate", true: "stream"}[streaming] + "/" + map[bool]string{false: "truncated", true: "complete"}[terminal]
			t.Run(name, func(t *testing.T) {
				frames := "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}]}}\n\n"
				if terminal {
					frames += "data: {\"response\":{\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":7,\"candidatesTokenCount\":2}}}\n\n"
				}
				rt := geminiStreamTestTransport(func(r *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frames)), Request: r}, nil
				})
				ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), "cliproxy.roundtripper", rt), 2*time.Second)
				defer cancel()
				auth := &cliproxyauth.Auth{ID: "antigravity-" + name, Provider: "antigravity", Metadata: map[string]any{"access_token": "test", "project_id": "test-project", "expired": time.Now().Add(time.Hour).Format(time.RFC3339)}}
				req := cliproxyexecutor.Request{Model: "claude-sonnet-4-5", Payload: []byte(`{"request":{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}}`)}
				opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("antigravity")}
				executor := NewAntigravityExecutor(&config.Config{})
				var resultErr error
				if streaming {
					stream, err := executor.ExecuteStream(ctx, auth, req, opts)
					if err != nil {
						t.Fatal(err)
					}
					for chunk := range stream.Chunks {
						if chunk.Err != nil {
							resultErr = chunk.Err
						}
					}
				} else {
					_, resultErr = executor.Execute(ctx, auth, req, opts)
				}
				if terminal {
					if resultErr != nil {
						t.Fatal(resultErr)
					}
				} else {
					var truncated interface{ IsStreamTruncated() bool }
					if !errors.As(resultErr, &truncated) || !truncated.IsStreamTruncated() {
						t.Fatalf("want truncation, got %v", resultErr)
					}
				}
			})
		}
	}
}
