package helps

import (
	"testing"

	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
)

func TestCheckGeminiZeroOutputNonStream(t *testing.T) {
	_, _, zero := CheckGeminiZeroOutputNonStream(sdktranslator.FormatOpenAI, []byte(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL"}],"usageMetadata":{"totalTokenCount":2}}`), true)
	if !zero {
		t.Fatal("malformed zero-output response was not detected")
	}
	if _, _, zero = CheckGeminiZeroOutputNonStream(sdktranslator.FormatOpenAI, []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`), true); zero {
		t.Fatal("visible output must not be treated as zero-output")
	}
}

func TestGeminiZeroOutputStreamGuard(t *testing.T) {
	guard := NewGeminiZeroOutputStreamGuard(true, sdktranslator.FormatOpenAI)
	if _, action, _ := guard.Observe([]byte(`{"candidates":[{"content":{"role":"model","parts":[]}}]}`)); action != GeminiZeroOutputContinue {
		t.Fatalf("contentless shell action = %v, want continue", action)
	}
	if _, action, reason := guard.Observe([]byte(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_RESPONSE"}],"usageMetadata":{"totalTokenCount":2}}`)); action != GeminiZeroOutputFailNow || reason != "MALFORMED_RESPONSE" {
		t.Fatalf("abnormal terminal action=%v reason=%q", action, reason)
	}
}
