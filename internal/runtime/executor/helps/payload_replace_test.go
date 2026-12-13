package helps

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/tidwall/gjson"
)

func TestApplyPayloadReplaceRulesOpenAIRolesAndRegex(t *testing.T) {
	cfg := &config.Config{Payload: config.PayloadConfig{Replace: []config.PayloadReplaceRule{
		{
			Models: []config.PayloadModelRule{{Name: "gpt-*", Protocol: "openai"}},
			Target: config.PayloadReplaceTarget{Role: "user", All: true},
			Replacements: []config.PayloadReplacement{
				{"hello": "world"},
				{"pattern": `secret-(\d+)`, "replacement": `token-${1}`},
			},
		},
		{
			Models: []config.PayloadModelRule{{Name: "gpt-*", Protocol: "openai"}},
			Target: config.PayloadReplaceTarget{Role: "developer", Positions: []int{1}},
			Replacements: []config.PayloadReplacement{
				{"keep": "changed"},
			},
		},
	}}}
	payload := []byte(`{
		"messages":[
			{"role":"developer","content":"keep developer"},
			{"role":"assistant","content":"hello secret-1"},
			{"role":"user","content":"hello secret-42"},
			{"role":"user","content":[{"type":"text","text":"hello again"},{"type":"image_url","image_url":{"url":"hello.png"}}]}
		]
	}`)

	out := ApplyPayloadConfigWithRequest(cfg, "gpt-5", "openai", "", "", payload, nil, "", "", nil)
	if got := gjson.GetBytes(out, "messages.0.content").String(); got != "changed developer" {
		t.Fatalf("developer content = %q; out=%s", got, out)
	}
	if got := gjson.GetBytes(out, "messages.1.content").String(); got != "hello secret-1" {
		t.Fatalf("assistant content changed: %q", got)
	}
	if got := gjson.GetBytes(out, "messages.2.content").String(); got != "world token-42" {
		t.Fatalf("user content = %q; out=%s", got, out)
	}
	if got := gjson.GetBytes(out, "messages.3.content.0.text").String(); got != "world again" {
		t.Fatalf("multipart user text = %q", got)
	}
	if got := gjson.GetBytes(out, "messages.3.content.1.image_url.url").String(); got != "hello.png" {
		t.Fatalf("image URL was modified: %q", got)
	}
}

func TestApplyPayloadReplaceRulesResponsesSystemAndPathTargets(t *testing.T) {
	cfg := &config.Config{Payload: config.PayloadConfig{Replace: []config.PayloadReplaceRule{
		{
			Models: []config.PayloadModelRule{{Name: "*", Protocol: "responses"}},
			Target: config.PayloadReplaceTarget{Role: "system", All: true},
			Replacements: []config.PayloadReplacement{
				{"tenant": "account"},
			},
		},
		{
			Models: []config.PayloadModelRule{{Name: "*", Protocol: "responses"}},
			Target: config.PayloadReplaceTarget{Paths: []string{"metadata.description", "input.0.content.0.text"}},
			Replacements: []config.PayloadReplacement{
				{"old": "new"},
			},
		},
	}}}
	payload := []byte(`{
		"instructions":"tenant instructions",
		"metadata":{"description":"old metadata"},
		"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"old user"}]}]
	}`)

	out := ApplyPayloadConfigWithRequest(cfg, "gpt-5", "responses", "", "", payload, nil, "", "", nil)
	if got := gjson.GetBytes(out, "instructions").String(); got != "account instructions" {
		t.Fatalf("instructions = %q", got)
	}
	if got := gjson.GetBytes(out, "metadata.description").String(); got != "new metadata" {
		t.Fatalf("metadata.description = %q", got)
	}
	if got := gjson.GetBytes(out, "input.0.content.0.text").String(); got != "new user" {
		t.Fatalf("input text = %q", got)
	}
}

func TestApplyPayloadReplaceRulesPathQueryProjection(t *testing.T) {
	cfg := &config.Config{Payload: config.PayloadConfig{Replace: []config.PayloadReplaceRule{{
		Models: []config.PayloadModelRule{{Name: "*", Protocol: "responses"}},
		Target: config.PayloadReplaceTarget{Paths: []string{`tools.#(type=="function")#.description`}},
		Replacements: []config.PayloadReplacement{
			{"old": "new"},
		},
	}}}}
	payload := []byte(`{
		"input":"hello",
		"tools":[
			{"type":"function","name":"one","description":"old one"},
			{"type":"web_search","description":"old web"},
			{"type":"function","name":"two","description":"old two"}
		]
	}`)

	out := ApplyPayloadConfigWithRequest(cfg, "gpt-5", "responses", "", "", payload, nil, "", "", nil)
	if got := gjson.GetBytes(out, "tools.0.description").String(); got != "new one" {
		t.Fatalf("tools.0.description = %q", got)
	}
	if got := gjson.GetBytes(out, "tools.1.description").String(); got != "old web" {
		t.Fatalf("non-function tool changed: %q", got)
	}
	if got := gjson.GetBytes(out, "tools.2.description").String(); got != "new two" {
		t.Fatalf("tools.2.description = %q", got)
	}
}

func TestApplyPayloadReplaceRulesGeminiRequestRoot(t *testing.T) {
	cfg := &config.Config{Payload: config.PayloadConfig{Replace: []config.PayloadReplaceRule{{
		Models: []config.PayloadModelRule{{Name: "gemini-*", Protocol: "gemini"}},
		Target: config.PayloadReplaceTarget{Role: "user", Positions: []int{2}},
		Replacements: []config.PayloadReplacement{
			{"second": "updated"},
		},
	}}}}
	payload := []byte(`{"request":{"contents":[
		{"role":"user","parts":[{"text":"first"}]},
		{"role":"model","parts":[{"text":"reply"}]},
		{"role":"user","parts":[{"text":"second user"}]}
	]}}`)

	out := ApplyPayloadConfigWithRequest(cfg, "gemini-2.5-pro", "gemini", "", "request", payload, nil, "", "", nil)
	if got := gjson.GetBytes(out, "request.contents.0.parts.0.text").String(); got != "first" {
		t.Fatalf("first user changed: %q", got)
	}
	if got := gjson.GetBytes(out, "request.contents.2.parts.0.text").String(); got != "updated user" {
		t.Fatalf("second user = %q; out=%s", got, out)
	}
}
