package handlers

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/interfaces"
)

func TestNewPreFirstTokenKeepAliveTicker(t *testing.T) {
	if channel, _ := NewPreFirstTokenKeepAliveTicker(nil); channel != nil {
		t.Fatal("nil config must not enable pre-first-token keep-alives")
	}
	cfg := &config.SDKConfig{Streaming: config.StreamingConfig{KeepAliveSeconds: 5}}
	if channel, _ := NewPreFirstTokenKeepAliveTicker(cfg); channel != nil {
		t.Fatal("keep-alive before first token must be opt-in")
	}
	cfg.Streaming.SendKeepAliveBeforeFT = true
	channel, stop := NewPreFirstTokenKeepAliveTicker(cfg)
	if channel == nil {
		t.Fatal("expected pre-first-token ticker")
	}
	stop()
}

func TestWriteSSEKeepAliveAndCommittedError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	if !WriteSSEKeepAlive(context) {
		t.Fatal("WriteSSEKeepAlive failed")
	}
	if got := recorder.Body.String(); got != ": keep-alive\n\n" {
		t.Fatalf("keep-alive body = %q", got)
	}

	recorder = httptest.NewRecorder()
	context, _ = gin.CreateTestContext(recorder)
	WriteCommittedStreamError(context, recorder, &interfaces.ErrorMessage{
		StatusCode: 502,
		Error:      errors.New("upstream disconnected"),
	})
	body := recorder.Body.String()
	if !strings.HasPrefix(body, "data: ") || !strings.Contains(body, "upstream disconnected") {
		t.Fatalf("committed error body = %q", body)
	}
}

func TestNewStreamingKeepAliveTickerStops(t *testing.T) {
	channel, stop := NewStreamingKeepAliveTicker(5 * time.Millisecond)
	if channel == nil {
		t.Fatal("expected ticker channel")
	}
	select {
	case <-channel:
	case <-time.After(time.Second):
		t.Fatal("ticker did not fire")
	}
	stop()
}
