package executor

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	log "github.com/sirupsen/logrus"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func shouldExecuteVertexInteractions(auth *cliproxyauth.Auth, opts cliproxyexecutor.Options) bool {
	return opts.SourceFormat == sdktranslator.FormatInteractions && isNativeVertexInteractionsAuth(auth)
}

func isNativeVertexInteractionsAuth(auth *cliproxyauth.Auth) bool {
	if auth == nil {
		return false
	}
	if auth.Attributes != nil {
		value := strings.TrimSpace(auth.Attributes["interactions"])
		if strings.EqualFold(value, "true") || value == "1" {
			return true
		}
	}
	if auth.Metadata != nil {
		if value, ok := auth.Metadata["interactions"].(bool); ok && value {
			return true
		}
		if value, ok := auth.Metadata["native_interactions"].(bool); ok && value {
			return true
		}
	}
	return false
}

func vertexInteractionsURL(baseURL, projectID string, stream bool) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://aiplatform.googleapis.com"
	}
	var url string
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		url = fmt.Sprintf("%s/v1beta1/projects/%s/locations/global/interactions", base, projectID)
	} else {
		url = fmt.Sprintf("%s/v1beta1/interactions", base)
	}
	if stream {
		url += "?alt=sse"
	}
	return url
}

func (e *GeminiVertexExecutor) prepareVertexInteractionsRequest(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, stream bool) ([]byte, *http.Request, *helps.UsageReporter, error) {
	targetName := thinking.ParseSuffix(req.Model).ModelName
	reporter := helps.NewExecutorUsageReporter(ctx, e, targetName, auth)
	body := translateGeminiInteractionsRequestBody(targetName, req.Payload, opts, stream)
	if gjson.GetBytes(body, "model").Exists() && targetName != "" {
		body, _ = sjson.SetBytes(body, "model", targetName)
	}
	var err error
	body, err = applyGeminiInteractionsThinking(body, req.Model)
	if err != nil {
		return nil, nil, reporter, err
	}
	originalTranslated := geminiInteractionsPayloadConfigSource(targetName, req.Payload, opts, stream)
	body = helps.ApplyPayloadConfigWithRequest(e.cfg, targetName, "interactions", opts.SourceFormat.String(), "", body, originalTranslated, helps.PayloadRequestedModel(opts, req.Model), helps.PayloadRequestPath(opts), opts.Headers)
	if stream {
		body, _ = sjson.SetBytes(body, "stream", true)
	} else if gjson.GetBytes(body, "stream").Exists() {
		body, _ = sjson.SetBytes(body, "stream", false)
	}

	apiKey, baseURL := vertexAPICreds(auth)
	projectID := ""
	var saJSON []byte
	if apiKey == "" {
		var location string
		var errCreds error
		projectID, location, saJSON, errCreds = vertexCreds(auth)
		if errCreds != nil {
			return nil, nil, reporter, errCreds
		}
		_ = location
		if auth != nil && auth.Attributes != nil {
			if configured := strings.TrimSpace(auth.Attributes["base_url"]); configured != "" {
				baseURL = configured
			}
		}
	} else if auth != nil && auth.Metadata != nil {
		projectID, _ = auth.Metadata["project_id"].(string)
	}

	url := vertexInteractionsURL(baseURL, projectID, stream)
	httpReq, errRequest := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if errRequest != nil {
		return nil, nil, reporter, errRequest
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("x-goog-api-key", apiKey)
	} else {
		token, errToken := vertexAccessToken(ctx, e.cfg, auth, saJSON)
		if errToken != nil {
			return nil, nil, reporter, statusErr{code: http.StatusInternalServerError, msg: "internal server error"}
		}
		if strings.TrimSpace(token) == "" {
			return nil, nil, reporter, statusErr{code: http.StatusUnauthorized, msg: "missing access token"}
		}
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	applyGeminiHeaders(httpReq, auth)
	applyGeminiInteractionsRequestHeaders(httpReq, opts.Headers)
	applyGeminiInteractionsRevisionHeader(httpReq)
	return body, httpReq, reporter, nil
}

func (e *GeminiVertexExecutor) executeInteractions(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (resp cliproxyexecutor.Response, err error) {
	body, httpReq, reporter, errPrepare := e.prepareVertexInteractionsRequest(ctx, auth, req, opts, false)
	if errPrepare != nil {
		return resp, errPrepare
	}
	defer reporter.TrackFailure(ctx, &err)

	authID, authLabel, authType, authValue := geminiAuthLogFields(auth)
	helps.RecordAPIRequest(ctx, e.cfg, helps.UpstreamRequestLog{
		URL:       httpReq.URL.String(),
		Method:    http.MethodPost,
		Headers:   httpReq.Header.Clone(),
		Body:      body,
		Provider:  e.Identifier(),
		AuthID:    authID,
		AuthLabel: authLabel,
		AuthType:  authType,
		AuthValue: authValue,
	})

	httpClient := reporter.TrackHTTPClient(helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0))
	httpResp, errDo := httpClient.Do(httpReq)
	if errDo != nil {
		helps.RecordAPIResponseError(ctx, e.cfg, errDo)
		return resp, errDo
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Errorf("vertex executor: close interactions response body error: %v", errClose)
		}
	}()
	helps.RecordAPIResponseMetadata(ctx, e.cfg, httpResp.StatusCode, httpResp.Header.Clone())
	data, errRead := io.ReadAll(httpResp.Body)
	if errRead != nil {
		helps.RecordAPIResponseError(ctx, e.cfg, errRead)
		return resp, errRead
	}
	helps.AppendAPIResponseChunk(ctx, e.cfg, data)
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return resp, newGeminiStatusErr(httpResp.StatusCode, data, httpResp.Header)
	}
	reporter.Publish(ctx, helps.ParseInteractionsUsage(data))
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	var out []byte
	if responseFormat == sdktranslator.FormatInteractions {
		var param any
		out = sdktranslator.TranslateNonStream(ctx, sdktranslator.FormatInteractions, responseFormat, req.Model, opts.OriginalRequest, body, data, &param)
	} else {
		var param any
		geminiData := sdktranslator.TranslateNonStream(ctx, sdktranslator.FormatInteractions, sdktranslator.FormatGemini, req.Model, opts.OriginalRequest, body, data, &param)
		var downstreamParam any
		out = sdktranslator.TranslateNonStream(ctx, sdktranslator.FormatGemini, responseFormat, req.Model, opts.OriginalRequest, body, geminiData, &downstreamParam)
	}
	return cliproxyexecutor.Response{Payload: out, Headers: httpResp.Header.Clone()}, nil
}

func (e *GeminiVertexExecutor) executeInteractionsStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (_ *cliproxyexecutor.StreamResult, err error) {
	body, httpReq, reporter, errPrepare := e.prepareVertexInteractionsRequest(ctx, auth, req, opts, true)
	if errPrepare != nil {
		return nil, errPrepare
	}
	defer reporter.TrackFailure(ctx, &err)

	authID, authLabel, authType, authValue := geminiAuthLogFields(auth)
	helps.RecordAPIRequest(ctx, e.cfg, helps.UpstreamRequestLog{
		URL:       httpReq.URL.String(),
		Method:    http.MethodPost,
		Headers:   httpReq.Header.Clone(),
		Body:      body,
		Provider:  e.Identifier(),
		AuthID:    authID,
		AuthLabel: authLabel,
		AuthType:  authType,
		AuthValue: authValue,
	})

	httpClient := reporter.TrackHTTPClient(helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0))
	httpResp, errDo := httpClient.Do(httpReq)
	if errDo != nil {
		helps.RecordAPIResponseError(ctx, e.cfg, errDo)
		return nil, errDo
	}
	helps.RecordAPIResponseMetadata(ctx, e.cfg, httpResp.StatusCode, httpResp.Header.Clone())
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		data, _ := io.ReadAll(httpResp.Body)
		_ = httpResp.Body.Close()
		helps.AppendAPIResponseChunk(ctx, e.cfg, data)
		return nil, newGeminiStatusErr(httpResp.StatusCode, data, httpResp.Header)
	}

	out := make(chan cliproxyexecutor.StreamChunk)
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	go func() {
		defer close(out)
		defer func() {
			if errClose := httpResp.Body.Close(); errClose != nil {
				log.Errorf("vertex executor: close interactions stream body error: %v", errClose)
			}
		}()
		scanner := bufio.NewScanner(httpResp.Body)
		scanner.Buffer(nil, streamScannerBuffer)
		var interactionsParam any
		var downstreamParam any
		var frame []byte
		emitFrame := func() bool {
			rawFrame := bytes.Clone(frame)
			trimmed := bytes.TrimSpace(rawFrame)
			frame = frame[:0]
			if len(trimmed) == 0 {
				return true
			}
			payload := geminiInteractionsSSEPayload(rawFrame)
			if len(payload) == 0 && geminiInteractionsSSEDone(rawFrame) {
				payload = []byte("[DONE]")
			}
			if len(payload) == 0 && trimmed[0] == '{' {
				payload = trimmed
			}
			if len(payload) > 0 {
				if detail, ok := helps.ParseInteractionsStreamUsage(payload); ok {
					reporter.Publish(ctx, detail)
				}
			}
			if responseFormat == sdktranslator.FormatInteractions {
				visibleFrame := append(bytes.TrimRight(rawFrame, "\r\n"), '\n', '\n')
				select {
				case out <- cliproxyexecutor.StreamChunk{Payload: visibleFrame}:
				case <-ctx.Done():
					return false
				}
				return true
			}
			if len(payload) == 0 {
				return true
			}
			lines := sdktranslator.TranslateStream(ctx, sdktranslator.FormatInteractions, sdktranslator.FormatGemini, req.Model, opts.OriginalRequest, body, payload, &interactionsParam)
			if responseFormat != sdktranslator.FormatGemini {
				var downstream [][]byte
				for _, line := range lines {
					downstream = append(downstream, sdktranslator.TranslateStream(ctx, sdktranslator.FormatGemini, responseFormat, req.Model, opts.OriginalRequest, body, line, &downstreamParam)...)
				}
				lines = downstream
			}
			for _, line := range lines {
				select {
				case out <- cliproxyexecutor.StreamChunk{Payload: line}:
				case <-ctx.Done():
					return false
				}
			}
			return true
		}
		for scanner.Scan() {
			line := bytes.Clone(scanner.Bytes())
			helps.AppendAPIResponseChunk(ctx, e.cfg, line)
			if len(bytes.TrimSpace(line)) == 0 {
				if !emitFrame() {
					return
				}
				continue
			}
			if len(frame) > 0 {
				frame = append(frame, '\n')
			}
			frame = append(frame, line...)
		}
		if !emitFrame() {
			return
		}
		if errScan := scanner.Err(); errScan != nil {
			helps.RecordAPIResponseError(ctx, e.cfg, errScan)
			reporter.PublishFailure(ctx, errScan)
			select {
			case out <- cliproxyexecutor.StreamChunk{Err: errScan}:
			case <-ctx.Done():
			}
		}
	}()
	return &cliproxyexecutor.StreamResult{Headers: httpResp.Header.Clone(), Chunks: out}, nil
}
