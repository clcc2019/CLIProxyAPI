package responses

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	responsesToolSearchType     = "tool_search"
	responsesToolSearchIDPrefix = "tsc_"
)

const claudeToolSearchDefaultSchema = `{"type":"object","properties":{"query":{"type":"string","description":"Search query for deferred tools."},"limit":{"type":"number","description":"Maximum number of tools to return."}},"required":["query"],"additionalProperties":false}`

func isResponsesClientToolSearch(tool gjson.Result) bool {
	return strings.TrimSpace(tool.Get("type").String()) == responsesToolSearchType &&
		strings.TrimSpace(tool.Get("execution").String()) == "client"
}

func requestHasClientToolSearch(request []byte) bool {
	if len(request) == 0 || !gjson.ValidBytes(request) {
		return false
	}
	root := gjson.ParseBytes(request)
	found := false
	if tools := root.Get("tools"); tools.IsArray() {
		tools.ForEach(func(_, tool gjson.Result) bool {
			if isResponsesClientToolSearch(tool) || tool.Get("type").String() == responsesToolSearchType {
				found = true
			}
			return !found
		})
	}
	if !found {
		if input := root.Get("input"); input.IsArray() {
			input.ForEach(func(_, item gjson.Result) bool {
				if item.Get("type").String() == "tool_search_output" && item.Get("tools").IsArray() {
					found = true
				}
				return !found
			})
		}
	}
	return found
}

func convertResponsesToolSearchToolToClaude(tool gjson.Result, name string) ([]byte, bool) {
	schema := []byte(claudeToolSearchDefaultSchema)
	if parameters := responsesToolParameters(tool); parameters.Exists() {
		schema = normalizeClaudeToolInputSchema(parameters)
	}
	if gjson.GetBytes(schema, "properties.query.type").String() != "string" {
		schema, _ = sjson.SetRawBytes(schema, "properties.query", []byte(`{"type":"string","description":"Search query for deferred tools."}`))
	}
	if !gjson.GetBytes(schema, `required.#(=="query")`).Exists() {
		schema, _ = sjson.SetBytes(schema, "required.-1", "query")
	}
	if name == "" {
		name = responsesToolSearchType
	}
	converted := []byte(`{"name":"","description":"","input_schema":{}}`)
	converted, _ = sjson.SetBytes(converted, "name", name)
	if description := responsesToolDescription(tool); description != "" {
		converted, _ = sjson.SetBytes(converted, "description", description)
	}
	converted, _ = sjson.SetRawBytes(converted, "input_schema", schema)
	return converted, true
}

func convertResponsesToolSearchCallToClaude(item gjson.Result, name string) ([]byte, string) {
	callID := strings.TrimSpace(item.Get("call_id").String())
	if callID == "" || strings.TrimSpace(item.Get("execution").String()) != "client" {
		return nil, ""
	}
	if name == "" {
		name = responsesToolSearchType
	}
	toolUse := []byte(`{"type":"tool_use","id":"","name":"","input":{}}`)
	toolUse, _ = sjson.SetBytes(toolUse, "id", util.SanitizeClaudeToolID(callID))
	toolUse, _ = sjson.SetBytes(toolUse, "name", name)
	arguments := item.Get("arguments")
	if arguments.Type == gjson.String {
		arguments = gjson.Parse(arguments.String())
	}
	if arguments.IsObject() {
		toolUse, _ = sjson.SetRawBytes(toolUse, "input", []byte(arguments.Raw))
	}
	return toolUse, callID
}

func responsesToolSearchOutputText(item gjson.Result) string {
	var names []string
	if tools := item.Get("tools"); tools.IsArray() {
		tools.ForEach(func(_, tool gjson.Result) bool {
			name := strings.TrimSpace(responsesToolName(tool))
			if name != "" {
				names = append(names, name)
			}
			return true
		})
	}
	if len(names) == 0 {
		return "No matching tools were found."
	}
	return "Tools now available to call: " + strings.Join(names, ", ") + "."
}

func buildResponsesToolSearchCallItem(callID, status, arguments string) []byte {
	item := []byte(`{"id":"","type":"tool_search_call","status":"","call_id":"","execution":"client","arguments":{}}`)
	item, _ = sjson.SetBytes(item, "id", responsesToolSearchIDPrefix+callID)
	item, _ = sjson.SetBytes(item, "status", status)
	item, _ = sjson.SetBytes(item, "call_id", callID)
	if gjson.Valid(arguments) && gjson.Parse(arguments).IsObject() {
		item, _ = sjson.SetRawBytes(item, "arguments", []byte(arguments))
	}
	return item
}

func toolSearchCallStatus(status, arguments string) string {
	if status == "completed" && (!gjson.Valid(arguments) || !gjson.Parse(arguments).IsObject()) {
		return "incomplete"
	}
	return status
}
