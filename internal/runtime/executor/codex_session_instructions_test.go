package executor

import (
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func resetCodexSessionInstructionsForTest(t *testing.T) {
	t.Helper()
	codexSessionInstructions.mu.Lock()
	codexSessionInstructions.entries = nil
	codexSessionInstructions.now = time.Now
	codexSessionInstructions.mu.Unlock()
}

func TestCodexSessionInstructionsCarryForward(t *testing.T) {
	resetCodexSessionInstructionsForTest(t)
	rememberCodexSessionInstructions([]byte(`{"instructions":"stable session rules","input":"first"}`), "session-a")

	filled := applyCodexSessionInstructionBaseline([]byte(`{"input":"second"}`), "session-a")
	if got := gjson.GetBytes(filled, "instructions").String(); got != "stable session rules" {
		t.Fatalf("instructions = %q; body=%s", got, filled)
	}

	explicitEmpty := applyCodexSessionInstructionBaseline([]byte(`{"instructions":"","input":"third"}`), "session-a")
	if got := gjson.GetBytes(explicitEmpty, "instructions").String(); got != "" {
		t.Fatalf("explicit empty instructions were replaced: %s", explicitEmpty)
	}

	otherSession := applyCodexSessionInstructionBaseline([]byte(`{"input":"second"}`), "session-b")
	if gjson.GetBytes(otherSession, "instructions").Exists() {
		t.Fatalf("instructions leaked across sessions: %s", otherSession)
	}
}

func TestCodexSessionInstructionsExpire(t *testing.T) {
	resetCodexSessionInstructionsForTest(t)
	now := time.Unix(100, 0)
	codexSessionInstructions.now = func() time.Time { return now }
	rememberCodexSessionInstructions([]byte(`{"instructions":"expires"}`), "session-exp")
	now = now.Add(codexSessionInstructionTTL + time.Second)
	if text, ok := codexSessionInstructions.load("session-exp"); ok || text != "" {
		t.Fatalf("expired entry loaded: text=%q ok=%v", text, ok)
	}
}

func TestCodexSessionInstructionsIgnoreOversizedBaseline(t *testing.T) {
	resetCodexSessionInstructionsForTest(t)
	oversized := make([]byte, codexSessionInstructionMaxBytes+1)
	for i := range oversized {
		oversized[i] = 'x'
	}
	body := []byte(`{"instructions":""}`)
	body, _ = sjson.SetBytes(body, "instructions", string(oversized))
	rememberCodexSessionInstructions(body, "session-large")
	if _, ok := codexSessionInstructions.load("session-large"); ok {
		t.Fatal("oversized instructions should not be cached")
	}
}
