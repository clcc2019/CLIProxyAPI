package executor

import (
	"strings"
	"testing"
)

func TestCodexDefaultUserAgentUsesDefaultOriginatorIdentity(t *testing.T) {
	if !strings.HasPrefix(codexUserAgent, codexOriginator+"/") {
		t.Fatalf("codexUserAgent = %q, want %q prefix", codexUserAgent, codexOriginator+"/")
	}
	if !strings.Contains(codexUserAgent, "(") || !strings.Contains(codexUserAgent, ")") {
		t.Fatalf("codexUserAgent = %q, want platform segment", codexUserAgent)
	}
}
