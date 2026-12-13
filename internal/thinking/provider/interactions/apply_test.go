package interactions

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	"github.com/tidwall/gjson"
)

func TestApplyInteractionsThinkingLevel(t *testing.T) {
	model := &registry.ModelInfo{Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	out, err := NewApplier().Apply([]byte(`{"generation_config":{"thinking_summaries":"auto","thinking_budget":999}}`), thinking.ThinkingConfig{Mode: thinking.ModeLevel, Level: thinking.LevelXHigh}, model)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(out, "generation_config.thinking_level").String(); got != "high" {
		t.Fatalf("thinking_level = %q, want high: %s", got, out)
	}
	if gjson.GetBytes(out, "generation_config.thinking_budget").Exists() {
		t.Fatalf("thinking_budget survived level config: %s", out)
	}
	if got := gjson.GetBytes(out, "generation_config.thinking_summaries").String(); got != "auto" {
		t.Fatalf("thinking_summaries = %q, want auto: %s", got, out)
	}
}

func TestApplyInteractionsThinkingBudgetAndNone(t *testing.T) {
	out, err := NewApplier().Apply([]byte(`{}`), thinking.ThinkingConfig{Mode: thinking.ModeBudget, Budget: 2048}, &registry.ModelInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(out, "generation_config.thinking_level").String(); got != "medium" {
		t.Fatalf("budget-derived level = %q, want medium: %s", got, out)
	}
	out, err = NewApplier().Apply([]byte(`{"generation_config":{"thinking_config":{"include_thoughts":true}}}`), thinking.ThinkingConfig{Mode: thinking.ModeNone}, &registry.ModelInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out, "generation_config.thinking_level").Exists() || gjson.GetBytes(out, "generation_config.thinking_config").Exists() {
		t.Fatalf("none mode retained thinking fields: %s", out)
	}
	if gjson.GetBytes(out, "generation_config.thinking_summaries").Exists() {
		t.Fatalf("none mode retained summaries: %s", out)
	}
}
