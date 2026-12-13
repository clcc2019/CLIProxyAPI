package misc

import (
	"strings"
	"testing"
)

func TestCodexFallbackUsesCommunityIdentity(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "custom-terminal")
	t.Setenv("CODEX_INTERNAL_ORIGINATOR_OVERRIDE", "custom-client")
	if got := DefaultCodexCLIUserAgent(); got != CodexCLIUserAgent {
		t.Fatalf("User-Agent = %q", got)
	}
	if got := ResolveCodexOriginator(""); got != "codex-tui" {
		t.Fatalf("Originator = %q", got)
	}
	if !strings.HasPrefix(CodexCLIUserAgent, "codex-tui/"+CodexCLIVersion+" ") {
		t.Fatalf("User-Agent = %q", CodexCLIUserAgent)
	}
	if got := CodexCLIUserAgentWithOriginatorAndVersion("custom-client", ""); got != "custom-client/"+CodexCLIVersion+" (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (custom-client; "+CodexCLIVersion+")" {
		t.Fatalf("default version User-Agent = %q", got)
	}
}
