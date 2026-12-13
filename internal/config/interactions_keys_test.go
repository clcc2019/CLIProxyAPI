package config

import "testing"

func TestParseConfigSanitizesInteractionsKeys(t *testing.T) {
	cfg, err := ParseConfigBytes([]byte(`
gemini-api-key:
  - api-key: " gemini-key "
    base-url: " https://gemini.example.com "
interactions-api-key:
  - api-key: " interactions-key "
    base-url: " https://interactions.example.com "
    prefix: " /native/ "
  - api-key: " interactions-key "
    base-url: "https://interactions.example.com"
vertex-api-key:
  - api-key: " vertex-key "
    base-url: " https://vertex.example.com "
`))
	if err != nil {
		t.Fatalf("ParseConfigBytes() error = %v", err)
	}
	if len(cfg.GeminiKey) != 1 || cfg.GeminiKey[0].APIKey != "gemini-key" || cfg.GeminiKey[0].BaseURL != "https://gemini.example.com" {
		t.Fatalf("gemini keys = %#v", cfg.GeminiKey)
	}
	if len(cfg.InteractionsKey) != 1 {
		t.Fatalf("interactions keys = %#v, want one deduplicated entry", cfg.InteractionsKey)
	}
	if cfg.InteractionsKey[0].APIKey != "interactions-key" || cfg.InteractionsKey[0].BaseURL != "https://interactions.example.com" || cfg.InteractionsKey[0].Prefix != "native" {
		t.Fatalf("interactions key = %#v", cfg.InteractionsKey[0])
	}
	if len(cfg.VertexCompatAPIKey) != 1 || cfg.VertexCompatAPIKey[0].APIKey != "vertex-key" {
		t.Fatalf("vertex keys = %#v", cfg.VertexCompatAPIKey)
	}
}
