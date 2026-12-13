package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveConfigPreserveCommentsRemovesGlobalModelAliases(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	original := `model-aliases:
  - name: upstream
    alias: public
# retained comment
port: 8317
`
	if err := os.WriteFile(configPath, []byte(original), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := SaveConfigPreserveComments(configPath, &Config{Port: 8317}); err != nil {
		t.Fatalf("SaveConfigPreserveComments() error = %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Contains(string(data), "model-aliases:") {
		t.Fatalf("global model-aliases remained after save:\n%s", data)
	}
	if !strings.Contains(string(data), "# retained comment") {
		t.Fatalf("existing comment was not preserved:\n%s", data)
	}
}
