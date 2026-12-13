package cliproxy

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

func TestEnsureExecutorsRegistersGeminiInteractions(t *testing.T) {
	manager := coreauth.NewManager(nil, nil, nil)
	service := &Service{cfg: &config.Config{}, coreManager: manager}
	service.ensureExecutorsForAuthWithMode(&coreauth.Auth{Provider: "gemini-interactions", Status: coreauth.StatusActive}, false)
	exec, ok := manager.Executor("gemini-interactions")
	if !ok || exec == nil {
		t.Fatal("gemini-interactions executor was not registered")
	}
	if exec.Identifier() != "gemini-interactions" {
		t.Fatalf("executor identifier = %q", exec.Identifier())
	}
}
