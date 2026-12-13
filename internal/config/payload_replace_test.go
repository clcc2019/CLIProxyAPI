package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPayloadReplaceRulesParseAndSanitize(t *testing.T) {
	raw := []byte(`
payload:
  replace:
    - models:
        - name: "gpt-*"
          protocol: "codex"
      target:
        role: user
        all: true
      replacements:
        - "hello": "world"
        - pattern: '(?i)secret-(\d+)'
          replacement: 'token-${1}'
    - models:
        - name: "*"
      target:
        paths: ['metadata.description']
      replacements:
        - pattern: '['
          replacement: ''
`)
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal() error = %v", err)
	}
	cfg.SanitizePayloadRules()
	if len(cfg.Payload.Replace) != 1 {
		t.Fatalf("replace rules = %d, want 1 after invalid regex removal", len(cfg.Payload.Replace))
	}
	rule := cfg.Payload.Replace[0]
	if rule.Target.Role != "user" || !rule.Target.All {
		t.Fatalf("target = %+v", rule.Target)
	}
	if len(rule.Replacements) != 2 {
		t.Fatalf("replacements = %d, want 2", len(rule.Replacements))
	}
	if source, replacement, isRegex, ok := rule.Replacements[0].Resolve(); !ok || isRegex || source != "hello" || replacement != "world" {
		t.Fatalf("literal replacement = %q -> %q regex=%v ok=%v", source, replacement, isRegex, ok)
	}
	if source, replacement, isRegex, ok := rule.Replacements[1].Resolve(); !ok || !isRegex || source != `(?i)secret-(\d+)` || replacement != "token-${1}" {
		t.Fatalf("regex replacement = %q -> %q regex=%v ok=%v", source, replacement, isRegex, ok)
	}
}

func TestPayloadReplaceRuleRejectsAmbiguousTargets(t *testing.T) {
	rule := PayloadReplaceRule{
		Target: PayloadReplaceTarget{
			Role:  "user",
			Paths: []string{"metadata.description"},
		},
		Replacements: []PayloadReplacement{{"old": "new"}},
	}
	if err := rule.Validate(); err == nil {
		t.Fatal("expected role/path conflict to be rejected")
	}
}
