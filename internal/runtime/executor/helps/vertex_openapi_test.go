package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

func TestVertexOpenAPIModelDetectionAndNormalization(t *testing.T) {
	for _, model := range []string{"meta/llama-3.3-70b", "publishers/meta/models/llama-3.3-70b"} {
		if !IsVertexOpenAPIModel(model) {
			t.Fatalf("IsVertexOpenAPIModel(%q) = false", model)
		}
	}
	if IsVertexOpenAPIModel("google/gemini-4-argon") || IsVertexOpenAPIModel("gemini-4-argon") {
		t.Fatal("Google Gemini model must not auto-select OpenAPI")
	}
	if got := NormalizeVertexOpenAPIModel("publishers/meta/models/llama-3.3-70b(high)"); got != "meta/llama-3.3-70b(high)" {
		t.Fatalf("NormalizeVertexOpenAPIModel() = %q", got)
	}
}

func TestVertexOpenAPIBaseURLs(t *testing.T) {
	if got := VertexAPIKeyOpenAPIBaseURL("https://example.test", "v1", "", "us-east5"); got != "https://example.test/v1/endpoints/openapi" {
		t.Fatalf("API-key base URL = %q", got)
	}
	if got := VertexServiceAccountOpenAPIBaseURL("https://aiplatform.googleapis.com", "v1", "project-1", "global"); got != "https://aiplatform.googleapis.com/v1/projects/project-1/locations/global/endpoints/openapi" {
		t.Fatalf("service-account base URL = %q", got)
	}
	if got := VertexServiceAccountOpenAPIBaseURL("https://aiplatform.googleapis.com/v1/projects/p/locations/global/publishers/google/models", "v1", "p", "us"); got != "https://aiplatform.us.rep.googleapis.com/v1/projects/p/locations/us/endpoints/openapi" {
		t.Fatalf("publisher base rewrite = %q", got)
	}
}

func TestVertexOpenAPIExplicitSettings(t *testing.T) {
	enabled := true
	cfg := &config.Config{VertexCompatAPIKey: []config.VertexCompatKey{{
		APIKey:  "key",
		BaseURL: "https://example.test",
		OpenAPI: &enabled,
	}}}
	auth := &cliproxyauth.Auth{Provider: "vertex", Attributes: map[string]string{"api_key": "key", "base_url": "https://example.test"}}
	if !ShouldExecuteVertexOpenAPIForRequest(cfg, auth, "gemini-4-argon", cliproxyexecutor.Options{}) {
		t.Fatal("explicit credential OpenAPI setting was ignored")
	}
}
