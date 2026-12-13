package executor

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/signature"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestGeminiEndpointsStreamCompletionAndSignatureScope(t *testing.T) {
	sig := base64.StdEncoding.EncodeToString(append([]byte{1, 0x8f, 0x3d, 0x6b, 0x5f}, make([]byte, 32)...))
	for _, vertex := range []bool{false, true} {
		for _, terminal := range []bool{false, true} {
			t.Run(fmt.Sprintf("vertex=%v/terminal=%v", vertex, terminal), func(t *testing.T) {
				bodies := make(chan []byte, 1)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					bodies <- b
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintln(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}`)
					fmt.Fprintln(w)
					if terminal {
						fmt.Fprintln(w, `data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`)
						fmt.Fprintln(w)
					}
				}))
				defer server.Close()
				a := &cliproxyauth.Auth{ID: "stream-test", Attributes: map[string]string{"api_key": "test", "base_url": server.URL}}
				payload := []byte(fmt.Sprintf(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":%q}]}]}`, sig))
				req := cliproxyexecutor.Request{Model: "gemini-2.5-flash", Payload: payload}
				opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("gemini")}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				var stream *cliproxyexecutor.StreamResult
				var err error
				if vertex {
					stream, err = NewGeminiVertexExecutor(&config.Config{}).ExecuteStream(ctx, a, req, opts)
				} else {
					stream, err = NewGeminiExecutor(&config.Config{}).ExecuteStream(ctx, a, req, opts)
				}
				if err != nil {
					t.Fatal(err)
				}
				var finalErr error
				var out strings.Builder
				for chunk := range stream.Chunks {
					if chunk.Err != nil {
						finalErr = chunk.Err
					}
					out.Write(chunk.Payload)
				}
				if terminal {
					if finalErr != nil {
						t.Fatalf("complete stream failed: %v", finalErr)
					}
				} else {
					var marked interface{ IsStreamTruncated() bool }
					if !errors.As(finalErr, &marked) || !marked.IsStreamTruncated() {
						t.Fatalf("expected truncation, got %v", finalErr)
					}
					if strings.Contains(out.String(), "[DONE]") {
						t.Fatal("truncated generation emitted DONE")
					}
				}
				sent := <-bodies
				want := sig
				if !vertex {
					want = signature.GeminiSkipThoughtSignatureValidator
				}
				if got := gjson.GetBytes(sent, `contents.#(parts.0.functionCall.name=="f").parts.0.thoughtSignature`).String(); got != want {
					t.Fatalf("wrong target signature: got %q want %q", got, want)
				}
			})
		}
	}
}

func TestVertexRegionEndpoints(t *testing.T) {
	for location, want := range map[string]string{"": "https://aiplatform.googleapis.com", "GLOBAL": "https://aiplatform.googleapis.com", "Us": "https://aiplatform.us.rep.googleapis.com", "eu": "https://aiplatform.eu.rep.googleapis.com", "us-central1": "https://us-central1-aiplatform.googleapis.com"} {
		if got := vertexBaseURL(location); got != want {
			t.Fatalf("%q: got %q want %q", location, got, want)
		}
	}
}

func TestGeminiExecutorNormalizesContentBoundaries(t *testing.T) {
	var sent []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
	if _, err := NewGeminiExecutor(&config.Config{}).Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-3.5-flash",
		Payload: []byte(`{"contents":[{"role":"model","parts":[{"text":"prior"}]},{"role":"model","parts":[{"thought":true,"text":"hidden"}]}]}`),
	}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatGemini, ResponseFormat: sdktranslator.FormatGemini}); err != nil {
		t.Fatal(err)
	}
	contents := gjson.GetBytes(sent, "contents").Array()
	if len(contents) != 3 || contents[0].Get("role").String() != "user" || contents[1].Get("role").String() != "model" || contents[2].Get("role").String() != "user" {
		t.Fatalf("normalized contents = %s", sent)
	}
}

func TestGeminiExecutorRejectsInvalidApplyPatchArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_patch","name":"apply_patch","args":{"input":1}}}]},"finishReason":"STOP"}]}`))
	}))
	defer server.Close()

	payload := []byte(`{"model":"gemini-3-pro","input":"patch","tools":[{"type":"custom","name":"apply_patch"}]}`)
	for _, vertex := range []bool{false, true} {
		auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "gemini", Attributes: map[string]string{"api_key": "test-key", "base_url": server.URL}}
		req := cliproxyexecutor.Request{Model: "gemini-3-pro", Payload: payload}
		opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: payload}
		var err error
		if vertex {
			_, err = NewGeminiVertexExecutor(&config.Config{}).Execute(context.Background(), auth, req, opts)
		} else {
			_, err = NewGeminiExecutor(&config.Config{}).Execute(context.Background(), auth, req, opts)
		}
		status, ok := err.(interface{ StatusCode() int })
		if !ok || status.StatusCode() != http.StatusBadRequest {
			t.Fatalf("vertex=%v invalid apply_patch error = %v", vertex, err)
		}
	}
}
