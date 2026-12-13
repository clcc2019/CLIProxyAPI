package executor

import (
	"net/http"
	"testing"
	"time"
)

func TestGeminiStatusErrHonorsRetryAfterAndRetryInfo(t *testing.T) {
	header := make(http.Header)
	header.Set("Retry-After", "42")
	err := newGeminiStatusErr(http.StatusTooManyRequests, []byte(`{"error":{"message":"quota"}}`), header)
	if retryAfter := err.RetryAfter(); retryAfter == nil || *retryAfter != 42*time.Second {
		t.Fatalf("header RetryAfter = %v, want 42s", retryAfter)
	}

	body := []byte(`{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1.5s"}]}}`)
	err = newGeminiStatusErr(http.StatusTooManyRequests, body)
	if retryAfter := err.RetryAfter(); retryAfter == nil || *retryAfter != 1500*time.Millisecond {
		t.Fatalf("body RetryAfter = %v, want 1.5s", retryAfter)
	}
}

func TestParseHTTPRetryAfterDate(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	value := now.Add(90 * time.Second).Format(http.TimeFormat)
	retryAfter := parseHTTPRetryAfter(value, now)
	if retryAfter == nil || *retryAfter != 90*time.Second {
		t.Fatalf("parseHTTPRetryAfter(date) = %v, want 90s", retryAfter)
	}
}
