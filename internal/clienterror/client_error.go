// Package clienterror classifies upstream failures caused by the client request.
package clienterror

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// GeminiFilterBlockMessagePrefix is the leading text of Gemini's mid-stream content filter block frame.
const GeminiFilterBlockMessagePrefix = "This request was blocked by Gemini's filters."

// GeminiFilterBlockPolicyURL is the policy URL embedded in Gemini's filter block frame.
const GeminiFilterBlockPolicyURL = "https://policies.google.com/terms/generative-ai/use-policy"

// GeminiFilterBlockMessage reports whether a payload is the synthetic mid-stream
// filter frame injected by Gemini without normal response metadata.
func GeminiFilterBlockMessage(payload []byte) (string, bool) {
	if len(payload) == 0 || !bytes.Contains(payload, []byte(GeminiFilterBlockMessagePrefix)) || !gjson.ValidBytes(payload) {
		return "", false
	}
	for _, path := range []string{"responseId", "response.responseId", "modelVersion", "response.modelVersion", "usageMetadata", "response.usageMetadata", "cpaUsageMetadata", "response.cpaUsageMetadata"} {
		if gjson.GetBytes(payload, path).Exists() {
			return "", false
		}
	}
	for _, cPath := range []string{"candidates", "response.candidates"} {
		candidates := gjson.GetBytes(payload, cPath)
		if !candidates.Exists() || candidates.Get("1").Exists() {
			continue
		}
		candidate := candidates.Get("0")
		if !candidate.Exists() || strings.TrimSpace(candidate.Get("content.role").String()) != "" {
			continue
		}
		if strings.TrimSpace(candidate.Get("finishReason").String()) != "" || candidate.Get("index").Exists() || candidate.Get("safetyRatings").Exists() || candidate.Get("citationMetadata").Exists() {
			continue
		}
		parts := candidate.Get("content.parts")
		if !parts.Exists() || parts.Get("1").Exists() {
			continue
		}
		part := parts.Get("0")
		if part.Get("thought").Exists() || part.Get("thoughtSignature").Exists() || part.Get("functionCall").Exists() {
			continue
		}
		text := strings.TrimSpace(part.Get("text").String())
		if strings.HasPrefix(text, GeminiFilterBlockMessagePrefix) && strings.Contains(text, GeminiFilterBlockPolicyURL) {
			return text, true
		}
	}
	return "", false
}

// StatusClientClosedRequest is the nginx-style status for a canceled client request.
const StatusClientClosedRequest = 499

var requestFaultCodes = map[string]struct{}{
	"cyber_policy":                {},
	"context_length_exceeded":     {},
	"message_too_big":             {},
	"string_above_max_length":     {},
	"invalid_prompt":              {},
	"invalid_value":               {},
	"unsupported_value":           {},
	"invalid_request_error":       {},
	"previous_response_not_found": {},
}

var requestFaultTypes = map[string]struct{}{
	"invalid_request":       {},
	"invalid_request_error": {},
	"bad_request_error":     {},
	"invalid_prompt":        {},
}

// HTTPStatusFromError returns an explicit status before inferring cancellation statuses.
func HTTPStatusFromError(err error) int {
	if err == nil {
		return 0
	}
	var statusErr interface{ StatusCode() int }
	if errors.As(err, &statusErr) && statusErr != nil {
		if status := statusErr.StatusCode(); status > 0 {
			return status
		}
	}
	if errors.Is(err, context.Canceled) {
		return StatusClientClosedRequest
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	return 0
}

// IsRequestFault reports failures that retrying with another credential cannot fix.
func IsRequestFault(status int, err error) bool {
	if status <= 0 {
		status = HTTPStatusFromError(err)
	}
	if status == http.StatusPaymentRequired || status == http.StatusTooManyRequests {
		return false
	}
	if status == http.StatusUnauthorized && hasErrorType(err, "authentication_error") {
		return false
	}
	if HasRequestFault(err) {
		return true
	}
	switch status {
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// HasRequestFault reports an explicit request fault without inferring from HTTP status.
func HasRequestFault(err error) bool {
	return hasRequestFaultBody(err) || (err != nil && IsItemNotPersisted(err.Error()))
}

// IsItemNotPersisted reports a stale Responses item reference created with store=false.
func IsItemNotPersisted(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "item with id") &&
		strings.Contains(lower, "not found") &&
		strings.Contains(lower, "items are not persisted when `store` is set to false")
}

func hasRequestFaultBody(err error) bool {
	if err == nil || !json.Valid([]byte(strings.TrimSpace(err.Error()))) {
		return false
	}
	for _, path := range []string{"error.code", "code", "response.error.code", "body.error.code"} {
		if _, ok := requestFaultCodes[strings.ToLower(strings.TrimSpace(gjson.Get(err.Error(), path).String()))]; ok {
			return true
		}
	}
	for errorType := range requestFaultTypes {
		if hasErrorType(err, errorType) {
			return true
		}
	}
	return false
}

func hasErrorType(err error, want string) bool {
	if err == nil || !json.Valid([]byte(strings.TrimSpace(err.Error()))) {
		return false
	}
	for _, path := range []string{"error.type", "type", "response.error.type", "body.error.type"} {
		if strings.EqualFold(strings.TrimSpace(gjson.Get(err.Error(), path).String()), want) {
			return true
		}
	}
	return false
}
