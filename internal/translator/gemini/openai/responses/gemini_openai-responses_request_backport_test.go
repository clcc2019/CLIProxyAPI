package responses

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/tidwall/gjson"
)

func registerResponsesWebSearchModel(t *testing.T, clientID, provider, modelID string, supported bool) {
	t.Helper()
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(clientID, provider, []*registry.ModelInfo{{ID: modelID, SupportsWebSearch: supported}})
	t.Cleanup(func() { reg.UnregisterClient(clientID) })
}

func TestOpenAIResponsesToGemini_NamespaceCustomAndToolSearch(t *testing.T) {
	input := []byte(`{
		"model":"gemini-3-pro",
		"tools":[
			{"type":"function","name":"exec_command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}},
			{"type":"namespace","name":"coding","tools":[{"type":"custom","name":"apply_patch","description":"patch files"}]},
			{"type":"tool_search","execution":"client","description":"find tools","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}},
			{"type":"function","name":"spawn_agent","defer_loading":true}
		],
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"find and call tools"}]},
			{"type":"tool_search_call","execution":"client","call_id":"search_1","arguments":{"query":"agent"}},
			{"type":"tool_search_output","execution":"client","call_id":"search_1","status":"completed","tools":[
				{"type":"namespace","name":"functions","tools":[{"type":"function","name":"ping","description":"ping tool"}]}
			]},
			{"type":"function_call","call_id":"call_ping","namespace":"functions","name":"ping","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_ping","output":"pong"},
			{"type":"custom_tool_call","call_id":"call_patch","namespace":"coding","name":"apply_patch","input":"*** Begin Patch"},
			{"type":"custom_tool_call_output","call_id":"call_patch","output":"done"}
		]
	}`)
	out := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", input, false)
	declarations := gjson.GetBytes(out, "tools.0.functionDeclarations").Array()
	names := make([]string, 0, len(declarations))
	for _, declaration := range declarations {
		names = append(names, declaration.Get("name").String())
	}
	wantNames := []string{"exec_command", "coding__apply_patch", "tool_search", "functions__ping"}
	if len(names) != len(wantNames) {
		t.Fatalf("declaration names = %v, want %v; body=%s", names, wantNames, out)
	}
	for idx := range wantNames {
		if names[idx] != wantNames[idx] {
			t.Fatalf("declaration names = %v, want %v; body=%s", names, wantNames, out)
		}
	}
	if got := gjson.GetBytes(out, `tools.0.functionDeclarations.#(name=="coding__apply_patch").description`).String(); got != "patch files" {
		t.Fatalf("custom tool description = %q: %s", got, out)
	}

	contents := gjson.GetBytes(out, "contents").Array()
	if len(contents) != 7 {
		t.Fatalf("contents count = %d, want 7: %s", len(contents), gjson.GetBytes(out, "contents").Raw)
	}
	if got := contents[1].Get("parts.0.functionCall.name").String(); got != "tool_search" {
		t.Fatalf("tool_search call name = %q: %s", got, contents[1].Raw)
	}
	if got := contents[2].Get("parts.0.functionResponse.response.result").String(); !gjson.Valid(got) || gjson.Get(got, "tools.0").String() != "functions__ping" {
		t.Fatalf("tool_search output = %q: %s", got, contents[2].Raw)
	}
	if got := contents[3].Get("parts.0.functionCall.name").String(); got != "functions__ping" {
		t.Fatalf("namespace function name = %q: %s", got, contents[3].Raw)
	}
	if got := contents[5].Get("parts.0.functionCall.args.input").String(); got != "*** Begin Patch" {
		t.Fatalf("custom tool input = %q: %s", got, contents[5].Raw)
	}
	if got := contents[6].Get("parts.0.functionResponse.id").String(); got != "call_patch" {
		t.Fatalf("custom tool response id = %q: %s", got, contents[6].Raw)
	}
}

func TestOpenAIResponsesToGemini_StructuredOutputAndDeveloperReminder(t *testing.T) {
	input := []byte(`{
		"instructions":"base instructions",
		"text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"input":[
			{"type":"message","role":"user","content":"first"},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"mid developer"}]},
			{"type":"message","role":"user","content":"second"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"prefix"}]}
		]
	}`)
	out := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", input, false)
	if got := gjson.GetBytes(out, "generationConfig.responseMimeType").String(); got != "application/json" {
		t.Fatalf("responseMimeType = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "generationConfig.responseJsonSchema.properties.answer.type").String(); got != "string" {
		t.Fatalf("responseJsonSchema lost: %s", out)
	}
	if got := gjson.GetBytes(out, "systemInstruction.parts.0.text").String(); got != "base instructions" {
		t.Fatalf("system instruction = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "contents.1.parts.0.text").String(); got != "<system-reminder>\nmid developer\n</system-reminder>" {
		t.Fatalf("developer reminder = %q: %s", got, out)
	}
	if got := gjson.GetBytes(out, "contents.#").Int(); got != 3 {
		t.Fatalf("trailing assistant prefill was not removed: %s", out)
	}
}

func TestOpenAIResponsesToGemini_VideoAndFileMedia(t *testing.T) {
	input := []byte(`{
		"input":[{"type":"message","role":"user","content":[
			{"type":"input_text","text":"inspect"},
			{"type":"input_video","video_url":{"url":"data:video/mp4;base64,dmlk"}},
			{"type":"input_file","filename":"report.pdf","file_data":"data:;base64,cGRm"},
			{"type":"input_file","filename":"remote.pdf","file_url":"https://example.test/remote.pdf"},
			{"type":"input_image","image_url":"https://example.test/image.jpg"},
			{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"mp3"}}
		]}]
	}`)
	out := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", input, false)
	parts := gjson.GetBytes(out, "contents.0.parts").Array()
	if len(parts) != 6 {
		t.Fatalf("part count = %d, want 6: %s", len(parts), out)
	}
	if got := parts[1].Get("inline_data.mime_type").String(); got != "video/mp4" {
		t.Fatalf("video MIME = %q: %s", got, out)
	}
	if got := parts[2].Get("inline_data.mime_type").String(); got != "application/pdf" {
		t.Fatalf("inline file MIME = %q: %s", got, out)
	}
	if got := parts[3].Get("file_data.file_uri").String(); got != "https://example.test/remote.pdf" {
		t.Fatalf("remote file URI = %q: %s", got, out)
	}
	if got := parts[4].Get("file_data.mime_type").String(); got != "image/jpeg" {
		t.Fatalf("remote image MIME = %q: %s", got, out)
	}
	if got := parts[5].Get("inline_data.mime_type").String(); got != "audio/mpeg" {
		t.Fatalf("nested audio MIME = %q: %s", got, out)
	}
}

func TestOpenAIResponsesToGemini_WebSearchCapabilityGate(t *testing.T) {
	registerResponsesWebSearchModel(t, "responses-search-yes", "antigravity", "gemini-responses-search-yes", true)
	registerResponsesWebSearchModel(t, "responses-search-no", "antigravity", "gemini-responses-search-no", false)
	request := []byte(`{"input":"search","tools":[{"type":"web_search","filters":{"allowed_domains":["go.dev"]}},{"type":"function","name":"lookup"}]}`)

	yes := ConvertOpenAIResponsesRequestToGemini("gemini-responses-search-yes", request, false)
	if !gjson.GetBytes(yes, "tools.0.googleSearch").Exists() || gjson.GetBytes(yes, "tools.0.googleSearch.includedDomains.0").String() != "go.dev" {
		t.Fatalf("googleSearch tool missing: %s", yes)
	}
	if !gjson.GetBytes(yes, "toolConfig.includeServerSideToolInvocations").Bool() {
		t.Fatalf("mixed search/function request missing server-side invocation flag: %s", yes)
	}

	no := ConvertOpenAIResponsesRequestToGemini("gemini-responses-search-no", request, false)
	if gjson.GetBytes(no, "tools.0.googleSearch").Exists() {
		t.Fatalf("incapable model received googleSearch: %s", no)
	}
}

func TestOpenAIResponsesToGemini_DropsUnsendableFileIDTurn(t *testing.T) {
	input := []byte(`{"input":[
		{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file_1"}]},
		{"type":"message","role":"user","content":"hello"}
	]}`)
	out := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", input, false)
	contents := gjson.GetBytes(out, "contents").Array()
	if len(contents) != 1 || contents[0].Get("parts.0.text").String() != "hello" {
		t.Fatalf("unsendable turn was not dropped cleanly: %s", out)
	}
}
