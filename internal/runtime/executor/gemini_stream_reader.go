package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/clienterror"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor/helps"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

// readGeminiStream shares completion, usage, and liveness handling across Gemini
// dialects. The consumer sees original frames, before any usage filtering.
func readGeminiStream(ctx context.Context, body io.ReadCloser, consume func([]byte) error, request ...[]byte) (helps.GeminiStreamState, error) {
	return readGeminiStreamWithIdleTimeout(ctx, body, providerStreamIdleTimeout, consume, request...)
}

func readGeminiStreamWithIdleTimeout(ctx context.Context, body io.ReadCloser, timeout time.Duration, consume func([]byte) error, request ...[]byte) (helps.GeminiStreamState, error) {
	return readGeminiStreamWithOptions(ctx, body, timeout, nil, consume, request...)
}

func readGeminiStreamWithZeroOutputGuard(ctx context.Context, body io.ReadCloser, responseFormat sdktranslator.Format, allowResponseWrapper bool, consume func([]byte) error, request ...[]byte) (helps.GeminiStreamState, error) {
	zeroGuard := helps.NewGeminiZeroOutputStreamGuard(allowResponseWrapper, responseFormat)
	return readGeminiStreamWithOptions(ctx, body, providerStreamIdleTimeout, zeroGuard, consume, request...)
}

func readGeminiStreamWithOptions(ctx context.Context, body io.ReadCloser, timeout time.Duration, zeroGuard *helps.GeminiZeroOutputStreamGuard, consume func([]byte) error, request ...[]byte) (helps.GeminiStreamState, error) {
	stopCancel := context.AfterFunc(ctx, func() { _ = body.Close() })
	defer stopCancel()
	reader, guard := guardStreamIdle(body, timeout)
	defer guard.StopTimer()
	var state helps.GeminiStreamState
	if len(request) > 0 {
		state.ExpectCandidates(request[0])
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, streamScannerBuffer)
	var pendingFilter []byte
	var pendingFilterMessage string
	for scanner.Scan() {
		line := scanner.Bytes()
		state.Observe(line)
		payload := helps.JSONPayload(line)
		if len(pendingFilter) > 0 {
			if len(payload) > 0 && !json.Valid(payload) {
				continue
			}
			if len(payload) > 0 {
				if err := consume(pendingFilter); err != nil {
					return state, state.Finish(ctx, err)
				}
				pendingFilter = nil
				pendingFilterMessage = ""
			}
		}
		if message, blocked := clienterror.GeminiFilterBlockMessage(payload); blocked {
			pendingFilter = bytes.Clone(line)
			pendingFilterMessage = message
			continue
		}
		if zeroGuard != nil && len(payload) > 0 {
			shells, action, reason := zeroGuard.Observe(payload)
			for _, shell := range shells {
				if err := consume(shell); err != nil {
					return state, state.Finish(ctx, err)
				}
				zeroGuard.MarkEmitted()
			}
			switch action {
			case helps.GeminiZeroOutputContinue:
				continue
			case helps.GeminiZeroOutputFailNow, helps.GeminiZeroOutputEmitErrorThenFail:
				return state, newGeminiZeroOutputError(helps.GeminiZeroOutputErrorMessage(zeroGuard.ResponseFormat(), reason))
			}
		}
		if err := consume(line); err != nil {
			return state, state.Finish(ctx, err)
		}
		if zeroGuard != nil {
			zeroGuard.MarkEmitted()
		}
	}
	readErr := scanner.Err()
	if guard.TimedOut() {
		if state.Terminal {
			readErr = nil // The watchdog closed a completed stream while draining.
		} else {
			readErr = streamIdleTimeoutErr()
		}
	}
	if readErr == nil && len(pendingFilter) > 0 {
		if !state.Terminal {
			return state, statusErr{code: http.StatusBadRequest, msg: pendingFilterMessage}
		}
		if err := consume(pendingFilter); err != nil {
			return state, state.Finish(ctx, err)
		}
	}
	if readErr == nil && zeroGuard != nil {
		shells, action, reason := zeroGuard.Finalize()
		for _, shell := range shells {
			if err := consume(shell); err != nil {
				return state, state.Finish(ctx, err)
			}
			zeroGuard.MarkEmitted()
		}
		switch action {
		case helps.GeminiZeroOutputFailNow, helps.GeminiZeroOutputEmitErrorThenFail:
			return state, newGeminiZeroOutputError(helps.GeminiZeroOutputErrorMessage(zeroGuard.ResponseFormat(), reason))
		}
	}
	return state, state.Finish(ctx, readErr)
}
