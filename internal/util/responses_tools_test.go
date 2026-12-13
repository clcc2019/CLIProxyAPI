package util

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestBuildGeminiFunctionDeclarationsNamespaceAndToolSearch(t *testing.T) {
	root := gjson.Parse(`{
		"tools":[
			{"type":"function","name":"exec"},
			{"type":"namespace","name":"repo","tools":[{"type":"function","name":"read"},{"type":"custom","name":"patch"}]},
			{"type":"tool_search","execution":"client","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}},
			{"type":"function","name":"deferred","defer_loading":true}
		],
		"input":[{"type":"tool_search_output","execution":"client","tools":[
			{"type":"namespace","name":"found","tools":[{"type":"function","name":"lookup"}]}
		]}]
	}`)
	declarations, forwardMap, reverseMap := BuildGeminiFunctionDeclarations(root)
	names := make([]string, 0, len(declarations))
	for _, declaration := range declarations {
		names = append(names, gjson.GetBytes(declaration, "name").String())
	}
	want := []string{"exec", "repo__read", "repo__patch", "tool_search", "found__lookup"}
	if len(names) != len(want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for idx := range want {
		if names[idx] != want[idx] {
			t.Fatalf("names = %v, want %v", names, want)
		}
	}
	if forwardMap["repo__read"] != "repo__read" || forwardMap[ResponsesClientToolSearchKey] != "tool_search" {
		t.Fatalf("forward map = %#v", forwardMap)
	}
	if identity := reverseMap["repo__patch"]; !identity.Custom || identity.Name != "patch" || identity.Namespace != "repo" {
		t.Fatalf("custom identity = %#v", identity)
	}
	if identity := reverseMap["tool_search"]; !identity.ToolSearch {
		t.Fatalf("tool_search identity = %#v", identity)
	}
}

func TestConvertResponsesToolChoiceToGemini(t *testing.T) {
	forwardMap := map[string]string{"repo__read": "repo__read", ResponsesClientToolSearchKey: "tool_search"}
	config, ok := ConvertResponsesToolChoiceToGemini(gjson.Parse(`{"type":"function","name":"read","namespace":"repo"}`), forwardMap)
	if !ok || gjson.GetBytes(config, "mode").String() != "ANY" || gjson.GetBytes(config, "allowedFunctionNames.0").String() != "repo__read" {
		t.Fatalf("function tool choice = %s, ok=%v", config, ok)
	}
	config, ok = ConvertResponsesToolChoiceToGemini(gjson.Parse(`{"type":"tool_search"}`), forwardMap)
	if !ok || gjson.GetBytes(config, "allowedFunctionNames.0").String() != "tool_search" {
		t.Fatalf("tool_search choice = %s, ok=%v", config, ok)
	}
}

func TestBuildGeminiFunctionDeclarationsMarksApplyPatch(t *testing.T) {
	root := gjson.Parse(`{"tools":[{"type":"custom","name":"apply_patch","format":{"type":"grammar","definition":"start: patch"}}]}`)
	_, _, reverse := BuildGeminiFunctionDeclarations(root)
	identity := reverse["apply_patch"]
	if !identity.ApplyPatch || !identity.Custom {
		t.Fatalf("apply_patch identity = %#v", identity)
	}
}
