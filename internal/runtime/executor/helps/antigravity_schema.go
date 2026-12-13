package helps

import (
	"fmt"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// CleanAntigravityRequestSchemas scopes cleanup to declarations and response
// schemas. Conversation content and tool arguments are ordinary user data.
func CleanAntigravityRequestSchemas(payload []byte, claude, antigravity bool) []byte {
	tools := gjson.GetBytes(payload, "request.tools")
	tools.ForEach(func(toolIndex, tool gjson.Result) bool {
		declarations := tool.Get("functionDeclarations")
		declarations.ForEach(func(index, declaration gjson.Result) bool {
			base := fmt.Sprintf("request.tools.%d.functionDeclarations.%d", toolIndex.Int(), index.Int())
			schema := declaration.Get("parametersJsonSchema")
			if !schema.Exists() {
				schema = declaration.Get("parameters")
			}
			if !schema.Exists() {
				return true
			}
			var cleaned string
			switch {
			case claude:
				cleaned = util.CleanJSONSchemaForAntigravityClaudeTool(schema.Raw, true)
			case antigravity:
				cleaned = util.CleanJSONSchemaForAntigravityTool(schema.Raw, false)
			default:
				cleaned = util.CleanJSONSchemaForGemini(schema.Raw)
			}
			payload, _ = sjson.SetRawBytes(payload, base+".parameters", []byte(cleaned))
			payload, _ = sjson.DeleteBytes(payload, base+".parametersJsonSchema")
			return true
		})
		return true
	})
	for _, name := range []string{"responseSchema", "responseJsonSchema"} {
		path := "request.generationConfig." + name
		if schema := gjson.GetBytes(payload, path); schema.Exists() {
			payload, _ = sjson.SetRawBytes(payload, path, []byte(util.CleanJSONSchemaForAntigravityResponse(schema.Raw)))
		}
	}
	return payload
}
