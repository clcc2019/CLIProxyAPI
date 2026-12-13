// Package claude provides request translation functionality for Claude API.
// It handles parsing and transforming Claude API requests into the internal client format,
// extracting model information, system instructions, message contents, and tool declarations.
// The package also performs JSON data cleaning and transformation to ensure compatibility
// between Claude API format and the internal client's expected format.
package claude

import (
	"fmt"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	sigcompat "github.com/router-for-me/CLIProxyAPI/v7/internal/signature"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/common"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/translator/gemini/common"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const geminiClaudeThoughtSignature = "skip_thought_signature_validator"

// ConvertClaudeRequestToGemini parses a Claude API request and returns a complete
// Gemini CLI request body (as JSON bytes) ready to be sent via SendRawMessageStream.
// All JSON transformations are performed using gjson/sjson.
//
// Parameters:
//   - modelName: The name of the model.
//   - rawJSON: The raw JSON request from the Claude API.
//   - stream: A boolean indicating if the request is for a streaming response.
//
// Returns:
//   - []byte: The transformed request in Gemini CLI format.
func ConvertClaudeRequestToGemini(modelName string, inputRawJSON []byte, _ bool) []byte {
	rawJSON := inputRawJSON
	// Build output Gemini CLI request JSON
	out := []byte(`{"contents":[]}`)
	out, _ = sjson.SetBytes(out, "model", modelName)

	// system instruction
	if systemResult := gjson.GetBytes(rawJSON, "system"); systemResult.IsArray() {
		systemInstruction := []byte(`{"role":"user","parts":[]}`)
		hasSystemParts := false
		systemResult.ForEach(func(_, systemPromptResult gjson.Result) bool {
			if systemPromptResult.Get("type").String() == "text" {
				textResult := systemPromptResult.Get("text")
				if textResult.Type == gjson.String {
					if util.IsClaudeCodeAttributionSystemText(textResult.String()) {
						return true
					}
					part := []byte(`{"text":""}`)
					part, _ = sjson.SetBytes(part, "text", textResult.String())
					systemInstruction, _ = sjson.SetRawBytes(systemInstruction, "parts.-1", part)
					hasSystemParts = true
				}
			}
			return true
		})
		if hasSystemParts {
			out, _ = sjson.SetRawBytes(out, "system_instruction", systemInstruction)
		}
	} else if systemResult.Type == gjson.String && !util.IsClaudeCodeAttributionSystemText(systemResult.String()) {
		out, _ = sjson.SetBytes(out, "system_instruction.parts.-1.text", systemResult.String())
	}

	// contents
	if messagesResult := gjson.GetBytes(rawJSON, "messages"); messagesResult.IsArray() {
		toolNameByID := make(map[string]string)
		messagesResult.ForEach(func(_, messageResult gjson.Result) bool {
			roleResult := messageResult.Get("role")
			if roleResult.Type != gjson.String {
				return true
			}
			role := roleResult.String()
			if role == "assistant" {
				role = "model"
			} else if role == "system" {
				role = "user"
			}

			contentJSON := []byte(`{"role":"","parts":[]}`)
			contentJSON, _ = sjson.SetBytes(contentJSON, "role", role)

			contentsResult := messageResult.Get("content")
			if contentsResult.IsArray() {
				contentsResult.ForEach(func(_, contentResult gjson.Result) bool {
					switch contentResult.Get("type").String() {
					case "text":
						text := contentResult.Get("text").String()
						if text == "" {
							return true
						}
						part := []byte(`{"text":""}`)
						part, _ = sjson.SetBytes(part, "text", text)
						contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)

					case "thinking":
						text := contentResult.Get("thinking").String()
						rawSignature := strings.TrimSpace(contentResult.Get("signature").String())
						if text == "" && rawSignature == "" {
							return true
						}
						part := []byte(`{"text":"","thought":true}`)
						if text != "" {
							part, _ = sjson.SetBytes(part, "text", text)
						}
						if rawSignature != "" {
							signature := sigcompat.GeminiReplaySignatureOrBypass(rawSignature, sigcompat.SignatureBlockKindGeminiModelPart)
							part, _ = sjson.SetBytes(part, "thoughtSignature", signature)
						}
						contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)

					case "document":
						emitText := func(text string) {
							part := []byte(`{"text":""}`)
							part, _ = sjson.SetBytes(part, "text", text)
							contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
						}
						if text, ok := translatorcommon.ClaudeDocumentTextBlock(contentResult); ok {
							emitText(text)
							return true
						}
						if translatorcommon.ExpandClaudeContentDocument(
							contentResult,
							emitText,
							func(image gjson.Result) ([]byte, bool) {
								part := geminiClaudeInlineMediaPart(image)
								return part, part != nil
							},
							func(part []byte) { contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part) },
							nil,
						) {
							return true
						}
						if part := geminiClaudeInlineMediaPart(contentResult); part != nil {
							contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
						}

					case "container_upload":
						if part := geminiClaudeInlineMediaPart(contentResult); part != nil {
							contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
						}

					case "tool_use":
						functionName := contentResult.Get("name").String()
						if toolUseID := contentResult.Get("id").String(); toolUseID != "" {
							toolNameByID[toolUseID] = functionName
							if derived := toolNameFromClaudeToolUseID(toolUseID); derived != "" {
								functionName = derived
							}
						}
						functionName = util.SanitizeFunctionName(functionName)
						functionArgs := contentResult.Get("input").String()
						if functionArgs == "" {
							functionArgs = `{}`
						}
						argsResult := gjson.Parse(functionArgs)
						if argsResult.IsObject() && gjson.Valid(functionArgs) {
							part := []byte(`{"thoughtSignature":"","functionCall":{"name":"","args":{}}}`)
							part, _ = sjson.SetBytes(part, "thoughtSignature", geminiClaudeThoughtSignature)
							if toolUseID := contentResult.Get("id").String(); toolUseID != "" {
								part, _ = sjson.SetBytes(part, "functionCall.id", toolUseID)
							}
							part, _ = sjson.SetBytes(part, "functionCall.name", functionName)
							part, _ = sjson.SetRawBytes(part, "functionCall.args", []byte(functionArgs))
							contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
						}

					case "tool_result":
						toolCallID := contentResult.Get("tool_use_id").String()
						if toolCallID == "" {
							return true
						}
						funcName := toolNameByID[toolCallID]
						if funcName == "" {
							funcName = toolNameFromClaudeToolUseID(toolCallID)
						}
						if funcName == "" {
							funcName = toolCallID
						}
						funcName = util.SanitizeFunctionName(funcName)
						toolResult := util.ConvertClaudeToolResultContent(contentResult.Get("content"))
						part := []byte(`{"functionResponse":{"name":"","response":{}}}`)
						part, _ = sjson.SetBytes(part, "functionResponse.id", toolCallID)
						part, _ = sjson.SetBytes(part, "functionResponse.name", funcName)
						resultPath := "functionResponse.response.result"
						if contentResult.Get("is_error").Bool() {
							resultPath = "functionResponse.response.error"
						}
						if toolResult.ResultIsRaw {
							part, _ = sjson.SetRawBytes(part, resultPath, []byte(toolResult.Result))
						} else {
							part, _ = sjson.SetBytes(part, resultPath, toolResult.Result)
						}
						for _, img := range toolResult.Images {
							imagePart := []byte(`{"inlineData":{"mimeType":"","data":""}}`)
							imagePart, _ = sjson.SetBytes(imagePart, "inlineData.mimeType", img.MimeType)
							imagePart, _ = sjson.SetBytes(imagePart, "inlineData.data", img.Data)
							part, _ = sjson.SetRawBytes(part, "functionResponse.parts.-1", imagePart)
						}
						contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)

					case "image":
						if part := geminiClaudeInlineMediaPart(contentResult); part != nil {
							contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
						}
					}
					return true
				})
				out, _ = sjson.SetRawBytes(out, "contents.-1", contentJSON)
			} else if contentsResult.Type == gjson.String {
				part := []byte(`{"text":""}`)
				part, _ = sjson.SetBytes(part, "text", contentsResult.String())
				contentJSON, _ = sjson.SetRawBytes(contentJSON, "parts.-1", part)
				out, _ = sjson.SetRawBytes(out, "contents.-1", contentJSON)
			}
			return true
		})
	}

	// strip trailing model turn with unanswered function calls —
	// Gemini returns empty responses when the last turn is a model
	// functionCall with no corresponding user functionResponse.
	contents := gjson.GetBytes(out, "contents")
	if contents.Exists() && contents.IsArray() {
		arr := contents.Array()
		if len(arr) > 0 {
			last := arr[len(arr)-1]
			if last.Get("role").String() == "model" {
				hasFC := false
				last.Get("parts").ForEach(func(_, part gjson.Result) bool {
					if part.Get("functionCall").Exists() {
						hasFC = true
						return false
					}
					return true
				})
				if hasFC {
					out, _ = sjson.DeleteBytes(out, fmt.Sprintf("contents.%d", len(arr)-1))
				}
			}
		}
	}

	// tools
	if toolsResult := gjson.GetBytes(rawJSON, "tools"); toolsResult.IsArray() {
		hasTools := false
		toolsResult.ForEach(func(_, toolResult gjson.Result) bool {
			inputSchemaResult := toolResult.Get("input_schema")
			if inputSchemaResult.Exists() && inputSchemaResult.IsObject() {
				inputSchema := util.CleanJSONSchemaForGemini(inputSchemaResult.Raw)
				tool := []byte(toolResult.Raw)
				var err error
				tool, err = sjson.DeleteBytes(tool, "input_schema")
				if err != nil {
					return true
				}
				tool, err = sjson.SetRawBytes(tool, "parametersJsonSchema", []byte(inputSchema))
				if err != nil {
					return true
				}
				tool, _ = sjson.DeleteBytes(tool, "strict")
				tool, _ = sjson.DeleteBytes(tool, "input_examples")
				tool, _ = sjson.DeleteBytes(tool, "type")
				tool, _ = sjson.DeleteBytes(tool, "cache_control")
				tool, _ = sjson.DeleteBytes(tool, "defer_loading")
				tool, _ = sjson.DeleteBytes(tool, "eager_input_streaming")
				tool, _ = sjson.SetBytes(tool, "name", util.SanitizeFunctionName(gjson.GetBytes(tool, "name").String()))
				if gjson.ValidBytes(tool) && gjson.ParseBytes(tool).IsObject() {
					if !hasTools {
						out, _ = sjson.SetRawBytes(out, "tools", []byte(`[{"functionDeclarations":[]}]`))
						hasTools = true
					}
					out, _ = sjson.SetRawBytes(out, "tools.0.functionDeclarations.-1", tool)
				}
			}
			return true
		})
		if !hasTools {
			out, _ = sjson.DeleteBytes(out, "tools")
		}
	}

	// tool_choice
	toolChoiceResult := gjson.GetBytes(rawJSON, "tool_choice")
	if toolChoiceResult.Exists() {
		toolChoiceType := ""
		toolChoiceName := ""
		if toolChoiceResult.IsObject() {
			toolChoiceType = toolChoiceResult.Get("type").String()
			toolChoiceName = toolChoiceResult.Get("name").String()
		} else if toolChoiceResult.Type == gjson.String {
			toolChoiceType = toolChoiceResult.String()
		}

		switch toolChoiceType {
		case "auto":
			out, _ = sjson.SetBytes(out, "toolConfig.functionCallingConfig.mode", "AUTO")
		case "none":
			out, _ = sjson.SetBytes(out, "toolConfig.functionCallingConfig.mode", "NONE")
		case "any":
			out, _ = sjson.SetBytes(out, "toolConfig.functionCallingConfig.mode", "ANY")
		case "tool":
			out, _ = sjson.SetBytes(out, "toolConfig.functionCallingConfig.mode", "ANY")
			if toolChoiceName != "" {
				out, _ = sjson.SetBytes(out, "toolConfig.functionCallingConfig.allowedFunctionNames", []string{util.SanitizeFunctionName(toolChoiceName)})
			}
		}
	}

	// Map Anthropic thinking -> Gemini thinking config when enabled
	// Translator only does format conversion, ApplyThinking handles model capability validation.
	if t := gjson.GetBytes(rawJSON, "thinking"); t.Exists() && t.IsObject() {
		switch t.Get("type").String() {
		case "enabled":
			if b := t.Get("budget_tokens"); b.Exists() && b.Type == gjson.Number {
				budget := int(b.Int())
				out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingBudget", budget)
				out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.includeThoughts", true)
			}
		case "adaptive", "auto":
			// For adaptive thinking:
			// - If output_config.effort is explicitly present, pass through as thinkingLevel.
			// - Otherwise, treat it as "enabled with target-model maximum" and emit thinkingBudget=max.
			// ApplyThinking handles clamping to target model's supported levels.
			effort := ""
			if v := gjson.GetBytes(rawJSON, "output_config.effort"); v.Exists() && v.Type == gjson.String {
				effort = strings.ToLower(strings.TrimSpace(v.String()))
			}
			if effort != "" {
				out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingLevel", effort)
			} else {
				maxBudget := 0
				if mi := registry.LookupModelInfo(modelName, "gemini"); mi != nil && mi.Thinking != nil {
					maxBudget = mi.Thinking.Max
				}
				if maxBudget > 0 {
					out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingBudget", maxBudget)
				} else {
					out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingLevel", "high")
				}
			}
			out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.includeThoughts", true)
		}
	}
	if v := gjson.GetBytes(rawJSON, "temperature"); v.Exists() && v.Type == gjson.Number {
		out, _ = sjson.SetBytes(out, "generationConfig.temperature", v.Num)
	}
	if v := gjson.GetBytes(rawJSON, "top_p"); v.Exists() && v.Type == gjson.Number {
		out, _ = sjson.SetBytes(out, "generationConfig.topP", v.Num)
	}
	if v := gjson.GetBytes(rawJSON, "top_k"); v.Exists() && v.Type == gjson.Number {
		out, _ = sjson.SetBytes(out, "generationConfig.topK", v.Num)
	}
	if rawMaxTokens, ok := translatorcommon.ClaudeMaxTokensRaw(gjson.GetBytes(rawJSON, "max_tokens")); ok {
		out, _ = sjson.SetRawBytes(out, "generationConfig.maxOutputTokens", []byte(rawMaxTokens))
	}
	if sequences := translatorcommon.ClaudeStopSequences(gjson.GetBytes(rawJSON, "stop_sequences")); len(sequences) > 0 {
		out, _ = sjson.SetBytes(out, "generationConfig.stopSequences", sequences)
	}
	if schema, ok := translatorcommon.ClaudeOutputJSONSchema(gjson.GetBytes(rawJSON, "output_config.format")); ok {
		out, _ = sjson.SetBytes(out, "generationConfig.responseMimeType", "application/json")
		out, _ = sjson.SetRawBytes(out, "generationConfig.responseJsonSchema", []byte(schema.Raw))
	}

	result := out
	result = common.AttachDefaultSafetySettings(result, "safetySettings")

	return result
}

func geminiClaudeInlineMediaPart(block gjson.Result) []byte {
	blockType := block.Get("type").String()
	if blockType != "image" && blockType != "document" && blockType != "container_upload" {
		return nil
	}
	source := block.Get("source")
	if source.Get("type").String() != "base64" {
		return nil
	}
	data := source.Get("data").String()
	if data == "" {
		return nil
	}
	mimeType := source.Get("media_type").String()
	if mimeType == "" {
		mimeType = source.Get("mime_type").String()
	}
	if blockType != "image" && mimeType == "" {
		return nil
	}
	part := []byte(`{"inline_data":{"mime_type":"","data":""}}`)
	part, _ = sjson.SetBytes(part, "inline_data.mime_type", mimeType)
	part, _ = sjson.SetBytes(part, "inline_data.data", data)
	return part
}

func toolNameFromClaudeToolUseID(toolUseID string) string {
	parts := strings.Split(toolUseID, "-")
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts[0:len(parts)-1], "-")
}
