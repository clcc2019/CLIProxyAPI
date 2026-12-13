package responses

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	sigcompat "github.com/router-for-me/CLIProxyAPI/v7/internal/signature"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/translator/gemini/common"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const geminiResponsesThoughtSignature = "skip_thought_signature_validator"

// ConvertOpenAIResponsesRequestToGemini translates an OpenAI Responses request
// into Gemini generateContent JSON. Unsupported attachment-only user turns are
// dropped, while supported text in the same turn is still preserved.
func ConvertOpenAIResponsesRequestToGemini(modelName string, inputRawJSON []byte, stream bool) []byte {
	root := gjson.ParseBytes(inputRawJSON)
	_ = stream

	functionDeclarations, forwardMap, _ := util.BuildGeminiFunctionDeclarations(root)
	out := []byte(`{"contents":[]}`)

	hasGoogleSearch := false
	if HasResponsesWebSearchTool(root) && ModelSupportsWebSearch(modelName) && AllowsResponsesWebSearchToolChoice(root) {
		googleSearch := []byte(`{"googleSearch":{}}`)
		if domains := ExtractResponsesWebSearchAllowedDomains(root); len(domains) > 0 {
			googleSearch, _ = sjson.SetBytes(googleSearch, "googleSearch.includedDomains", domains)
		}
		out, _ = sjson.SetRawBytes(out, "tools.-1", googleSearch)
		hasGoogleSearch = true
	}
	if len(functionDeclarations) > 0 {
		functionBlock := []byte(`{"functionDeclarations":[]}`)
		for _, declaration := range functionDeclarations {
			functionBlock, _ = sjson.SetRawBytes(functionBlock, "functionDeclarations.-1", declaration)
		}
		out, _ = sjson.SetRawBytes(out, "tools.-1", functionBlock)
		if toolChoice := root.Get("tool_choice"); toolChoice.Exists() {
			if toolConfig, ok := util.ConvertResponsesToolChoiceToGemini(toolChoice, forwardMap); ok {
				out, _ = sjson.SetRawBytes(out, "toolConfig.functionCallingConfig", toolConfig)
			}
		}
	}
	if hasGoogleSearch && len(functionDeclarations) > 0 {
		out, _ = sjson.SetBytes(out, "toolConfig.includeServerSideToolInvocations", true)
	}

	systemParts := make([][]byte, 0, 2)
	if instructions := root.Get("instructions"); instructions.Exists() {
		systemParts = append(systemParts, geminiTextPart(instructions.String()))
	}

	items := normalizeResponsesToolSearchItems(root.Get("input"), forwardMap)
	items = normalizeResponsesCarrierItems(items)
	items = normalizeResponsesCallIDs(items)
	functionNamesByCallID := make(map[string]string)
	for _, item := range items {
		if !isResponsesToolCall(item) {
			continue
		}
		if callID := responsesCallID(item); callID != "" {
			functionNamesByCallID[callID] = responsesFunctionCallName(item, forwardMap)
		}
	}

	contents := make([][]byte, 0, len(items)+2)
	pendingCallIDs := make([]string, 0)
	pendingDeveloperParts := make([][]byte, 0)
	hasConversation := false
	reasoningText := ""
	reasoningSignature := ""
	reasoningPresent := false

	flushReasoning := func(parts *[][]byte) {
		if !reasoningPresent {
			return
		}
		thought := []byte(`{"text":"","thought":true}`)
		if reasoningText != "" {
			thought, _ = sjson.SetBytes(thought, "text", reasoningText)
		}
		if reasoningSignature != "" {
			thought, _ = sjson.SetBytes(thought, "thoughtSignature", reasoningSignature)
		}
		*parts = append(*parts, thought)
		reasoningText = ""
		reasoningSignature = ""
		reasoningPresent = false
	}
	flushSyntheticToolOutputs := func() {
		if len(pendingCallIDs) == 0 {
			return
		}
		parts := make([][]byte, 0, len(pendingCallIDs))
		for _, callID := range pendingCallIDs {
			parts = append(parts, buildSyntheticFunctionResponse(callID, functionNamesByCallID))
		}
		contents = append(contents, geminiContent("user", parts))
		pendingCallIDs = pendingCallIDs[:0]
	}
	flushDeveloperParts := func() {
		if len(pendingDeveloperParts) == 0 {
			return
		}
		contents = append(contents, geminiContent("user", pendingDeveloperParts))
		pendingDeveloperParts = nil
	}

	if input := root.Get("input"); input.Type == gjson.String {
		contents = append(contents, geminiContent("user", [][]byte{geminiTextPart(input.String())}))
	} else {
		for i := 0; i < len(items); i++ {
			item := items[i]
			itemType := item.Get("type").String()
			itemRole := item.Get("role").String()
			if itemType == "" && itemRole != "" {
				itemType = "message"
			} else if isResponsesContentPartType(itemType) && itemRole == "" {
				itemType = "message"
				itemRole = "user"
			}

			switch itemType {
			case "message":
				textSignatures := make([]string, 0)
				for _, signature := range item.Get(geminiResponsesTextSignatureField).Array() {
					if normalized := compatibleGeminiResponsesSignature(signature.String(), geminiResponsesCarrierText); normalized != "" {
						textSignatures = append(textSignatures, normalized)
					}
				}
				textSignatureIndex := 0
				isInstruction := strings.EqualFold(itemRole, "system") || strings.EqualFold(itemRole, "developer")
				if isInstruction && !hasConversation {
					for _, part := range responsesSystemTextParts(item.Get("content")) {
						systemParts = append(systemParts, geminiTextPart(part))
					}
					continue
				}
				if isInstruction {
					texts := responsesSystemTextParts(item.Get("content"))
					if len(texts) == 0 {
						continue
					}
					part := geminiTextPart(systemReminderText(strings.Join(texts, "\n")))
					if len(pendingCallIDs) > 0 {
						pendingDeveloperParts = append(pendingDeveloperParts, part)
					} else {
						flushReasoning(&contents)
						contents = append(contents, geminiContent("user", [][]byte{part}))
					}
					continue
				}

				hasConversation = true
				partsToProcess, consumed := responsesMessageParts(items, i, item)
				if consumed > 0 {
					i += consumed
				}
				if responsesMessageIsUser(itemRole, partsToProcess) {
					hasFutureOutput := false
					for _, callID := range pendingCallIDs {
						if responsesHasMatchingOutput(items[i+1:], callID) {
							hasFutureOutput = true
							break
						}
					}
					if !hasFutureOutput {
						flushSyntheticToolOutputs()
					}
					flushDeveloperParts()
				}

				if len(partsToProcess) == 0 {
					if content := item.Get("content"); content.Type == gjson.String && strings.TrimSpace(content.String()) != "" {
						flushReasoning(&contents)
						role := responsesEffectiveRole(itemRole, "")
						part := geminiTextPart(content.String())
						if role == "model" && textSignatureIndex < len(textSignatures) {
							part = geminiTextPartWithSignature(content.String(), textSignatures[textSignatureIndex])
							textSignatureIndex++
						}
						contents = append(contents, geminiContent(role, [][]byte{part}))
					}
					continue
				}

				currentRole := ""
				currentParts := make([][]byte, 0, len(partsToProcess))
				flushMessage := func() {
					if currentRole == "" || len(currentParts) == 0 {
						currentParts = currentParts[:0]
						return
					}
					if currentRole == "model" {
						flushReasoning(&currentParts)
					}
					contents = append(contents, geminiContent(currentRole, currentParts))
					currentParts = currentParts[:0]
				}
				for _, contentItem := range partsToProcess {
					contentType := contentItem.Get("type").String()
					if contentType == "" {
						contentType = "input_text"
					}
					role := responsesEffectiveRole(itemRole, contentType)
					if currentRole != "" && role != currentRole {
						flushMessage()
						currentRole = ""
					}
					if currentRole == "" {
						currentRole = role
					}

					var part []byte
					switch contentType {
					case "input_text", "output_text", "text":
						if text := contentItem.Get("text"); text.Exists() {
							if text.String() != "" {
								part = geminiTextPart(text.String())
								if role == "model" && textSignatureIndex < len(textSignatures) {
									part = geminiTextPartWithSignature(text.String(), textSignatures[textSignatureIndex])
									textSignatureIndex++
								}
							}
						}
					default:
						if parsed, ok := openAIResponsesPartFromBlock(contentItem); ok {
							part = parsed
						}
					}
					if len(part) > 0 {
						currentParts = append(currentParts, part)
					}
				}
				flushMessage()

			case "reasoning":
				reasoningPresent = true
				if summary := item.Get("summary"); summary.IsArray() {
					for _, part := range summary.Array() {
						reasoningText += part.Get("text").String()
					}
				}
				if encrypted := strings.TrimSpace(item.Get("encrypted_content").String()); encrypted != "" {
					reasoningSignature = openAIResponsesGeminiThoughtSignature(encrypted)
				}

			case "function_call", "custom_tool_call":
				hasConversation = true
				parts := make([][]byte, 0, 2)
				callSignature := reasoningSignature
				if reasoningPresent {
					flushReasoning(&parts)
				}
				signature := geminiResponsesThoughtSignature
				if rawSignature := strings.TrimSpace(item.Get("_cpa_reasoning_signature").String()); rawSignature != "" {
					signature = sigcompat.GeminiReplaySignatureOrBypass(rawSignature, sigcompat.SignatureBlockKindGeminiFunctionCall)
				} else if callSignature != "" {
					signature = callSignature
				}
				parts = append(parts, buildResponsesFunctionCallPart(item, signature, forwardMap))
				contents = append(contents, geminiContent("model", parts))
				if callID := responsesCallID(item); callID != "" {
					pendingCallIDs = append(pendingCallIDs, callID)
				}

			case "function_call_output", "custom_tool_call_output":
				hasConversation = true
				outputs := make([]gjson.Result, 0, len(pendingCallIDs))
				for i < len(items) && isResponsesToolOutput(items[i]) {
					outputs = append(outputs, items[i])
					i++
				}
				i--
				flushReasoning(&contents)
				flushDeveloperParts()
				ordered, remaining := orderResponsesToolOutputs(outputs, pendingCallIDs)
				parts := make([][]byte, 0, len(ordered)+len(remaining))
				for _, output := range ordered {
					parts = append(parts, buildResponsesFunctionResponseParts(output, functionNamesByCallID)...)
				}
				for _, callID := range remaining {
					parts = append(parts, buildSyntheticFunctionResponse(callID, functionNamesByCallID))
				}
				if len(parts) > 0 {
					contents = append(contents, geminiContent("user", parts))
				}
				pendingCallIDs = pendingCallIDs[:0]
			}
		}
	}
	flushSyntheticToolOutputs()
	flushDeveloperParts()
	if reasoningPresent {
		parts := make([][]byte, 0, 1)
		flushReasoning(&parts)
		contents = append(contents, geminiContent("model", parts))
	}
	contents = mergeAdjacentResponsesModelContents(contents)
	if len(systemParts) > 0 {
		systemInstruction := []byte(`{"parts":[]}`)
		for _, part := range systemParts {
			systemInstruction, _ = sjson.SetRawBytes(systemInstruction, "parts.-1", part)
		}
		out, _ = sjson.SetRawBytes(out, "systemInstruction", systemInstruction)
	}
	for _, content := range contents {
		out, _ = sjson.SetRawBytes(out, "contents.-1", content)
	}

	if maxOutputTokens := root.Get("max_output_tokens"); maxOutputTokens.Exists() {
		out, _ = sjson.SetBytes(out, "generationConfig.maxOutputTokens", maxOutputTokens.Int())
	}
	if temperature := root.Get("temperature"); temperature.Exists() {
		out, _ = sjson.SetBytes(out, "generationConfig.temperature", temperature.Float())
	}
	if topP := root.Get("top_p"); topP.Exists() {
		out, _ = sjson.SetBytes(out, "generationConfig.topP", topP.Float())
	}
	if stopSequences := root.Get("stop_sequences"); stopSequences.IsArray() {
		sequences := make([]string, 0, len(stopSequences.Array()))
		for _, sequence := range stopSequences.Array() {
			sequences = append(sequences, sequence.String())
		}
		out, _ = sjson.SetBytes(out, "generationConfig.stopSequences", sequences)
	}
	out = applyResponsesTextFormat(out, root)
	if effort := strings.ToLower(strings.TrimSpace(root.Get("reasoning.effort").String())); effort != "" {
		if effort == "auto" {
			out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingBudget", -1)
		} else {
			out, _ = sjson.SetBytes(out, "generationConfig.thinkingConfig.thinkingLevel", effort)
		}
	}

	out = stripTrailingResponsesModelPrefill(out)
	out = common.AttachDefaultSafetySettings(out, "safetySettings")
	return out
}

func geminiTextPart(text string) []byte {
	part := []byte(`{"text":""}`)
	part, _ = sjson.SetBytes(part, "text", text)
	return part
}

func geminiTextPartWithSignature(text, signature string) []byte {
	part := geminiTextPart(text)
	part, _ = sjson.SetBytes(part, "thoughtSignature", signature)
	return part
}

func geminiContent(role string, parts [][]byte) []byte {
	content := []byte(`{"role":"","parts":[]}`)
	content, _ = sjson.SetBytes(content, "role", role)
	for _, part := range parts {
		content, _ = sjson.SetRawBytes(content, "parts.-1", part)
	}
	return content
}

func mergeAdjacentResponsesModelContents(contents [][]byte) [][]byte {
	merged := make([][]byte, 0, len(contents))
	for _, content := range contents {
		if len(merged) == 0 || gjson.GetBytes(content, "role").String() != "model" || gjson.GetBytes(merged[len(merged)-1], "role").String() != "model" {
			merged = append(merged, content)
			continue
		}
		parts := make([][]byte, 0)
		for _, part := range gjson.GetBytes(merged[len(merged)-1], "parts").Array() {
			parts = append(parts, []byte(part.Raw))
		}
		for _, part := range gjson.GetBytes(content, "parts").Array() {
			parts = append(parts, []byte(part.Raw))
		}
		combined := geminiContent("model", parts)
		merged[len(merged)-1] = combined
	}
	return merged
}

func responsesEffectiveRole(itemRole, contentType string) string {
	role := "user"
	switch strings.ToLower(strings.TrimSpace(itemRole)) {
	case "assistant", "model":
		role = "model"
	}
	if contentType == "output_text" {
		role = "model"
	}
	return role
}

func responsesMessageParts(items []gjson.Result, index int, item gjson.Result) ([]gjson.Result, int) {
	if content := item.Get("content"); content.IsArray() {
		return content.Array(), 0
	}
	if !isResponsesContentPartType(item.Get("type").String()) {
		return nil, 0
	}
	parts := []gjson.Result{item}
	consumed := 0
	for index+consumed+1 < len(items) {
		next := items[index+consumed+1]
		if next.Get("role").String() != "" || !isResponsesContentPartType(next.Get("type").String()) {
			break
		}
		parts = append(parts, next)
		consumed++
	}
	return parts, consumed
}

func responsesMessageIsUser(role string, parts []gjson.Result) bool {
	if strings.EqualFold(role, "assistant") || strings.EqualFold(role, "model") {
		return false
	}
	for _, part := range parts {
		if part.Get("type").String() == "output_text" {
			return false
		}
	}
	return true
}

func responsesSystemTextParts(content gjson.Result) []string {
	if content.Type == gjson.String {
		if strings.TrimSpace(content.String()) == "" {
			return nil
		}
		return []string{content.String()}
	}
	if !content.IsArray() {
		return nil
	}
	texts := make([]string, 0, len(content.Array()))
	for _, part := range content.Array() {
		text := part.Get("text").String()
		if text == "" && part.Type == gjson.String {
			text = part.String()
		}
		if strings.TrimSpace(text) != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

func systemReminderText(text string) string {
	return "<system-reminder>\n" + text + "\n</system-reminder>"
}

func normalizeResponsesToolSearchItems(input gjson.Result, forwardMap map[string]string) []gjson.Result {
	if !input.IsArray() {
		return nil
	}
	items := input.Array()
	normalized := make([]gjson.Result, 0, len(items))
	for _, item := range items {
		switch item.Get("type").String() {
		case util.ResponsesToolSearchCallType:
			if util.IsResponsesClientToolSearchItem(item) {
				call := []byte(`{"type":"function_call","name":"","call_id":"","arguments":"{}"}`)
				call, _ = sjson.SetBytes(call, "name", util.MapResponsesClientToolSearchName(forwardMap))
				call, _ = sjson.SetBytes(call, "call_id", responsesCallID(item))
				arguments := item.Get("arguments")
				if arguments.IsObject() || arguments.IsArray() {
					call, _ = sjson.SetRawBytes(call, "arguments", []byte(arguments.Raw))
				} else if arguments.Type == gjson.String {
					call, _ = sjson.SetBytes(call, "arguments", arguments.String())
				}
				normalized = append(normalized, gjson.ParseBytes(call))
			}
		case util.ResponsesToolSearchOutputType:
			if util.IsResponsesClientToolSearchItem(item) {
				output := []byte(`{"type":"function_call_output","name":"","call_id":"","output":""}`)
				output, _ = sjson.SetBytes(output, "name", util.MapResponsesClientToolSearchName(forwardMap))
				output, _ = sjson.SetBytes(output, "call_id", responsesCallID(item))
				summary := []byte(`{"status":"completed","tools":[]}`)
				if status := strings.TrimSpace(item.Get("status").String()); status != "" {
					summary, _ = sjson.SetBytes(summary, "status", status)
				}
				if errResult := item.Get("error"); errResult.Exists() && errResult.Type != gjson.Null {
					summary, _ = sjson.SetRawBytes(summary, "error", []byte(errResult.Raw))
				}
				names := make([]string, 0)
				for _, tool := range item.Get("tools").Array() {
					if tool.Get("type").String() == "namespace" {
						namespace := tool.Get("name").String()
						for _, child := range tool.Get("tools").Array() {
							childName := responsesRawToolName(child)
							if childName != "" {
								names = append(names, util.MapResponsesToolName(forwardMap, util.QualifyResponsesNamespaceToolName(namespace, childName)))
							}
						}
						continue
					}
					if name := responsesRawToolName(tool); name != "" {
						names = append(names, util.MapResponsesToolName(forwardMap, name))
					}
				}
				if len(names) > 0 {
					summary, _ = sjson.SetBytes(summary, "tools", names)
				}
				output, _ = sjson.SetBytes(output, "output", string(summary))
				normalized = append(normalized, gjson.ParseBytes(output))
			}
		default:
			normalized = append(normalized, item)
		}
	}
	return normalized
}

func responsesRawToolName(tool gjson.Result) string {
	if name := strings.TrimSpace(tool.Get("name").String()); name != "" {
		return name
	}
	return strings.TrimSpace(tool.Get("function.name").String())
}

func responsesCallID(item gjson.Result) string {
	for _, path := range []string{"call_id", "tool_call_id", "callId"} {
		if callID := strings.TrimSpace(item.Get(path).String()); callID != "" {
			return callID
		}
	}
	id := strings.TrimSpace(item.Get("id").String())
	if strings.HasPrefix(id, "fco_") {
		return ""
	}
	return id
}

func isResponsesToolCall(item gjson.Result) bool {
	itemType := item.Get("type").String()
	return itemType == "function_call" || itemType == "custom_tool_call"
}

func isResponsesToolOutput(item gjson.Result) bool {
	itemType := item.Get("type").String()
	return itemType == "function_call_output" || itemType == "custom_tool_call_output"
}

func normalizeResponsesCallIDs(items []gjson.Result) []gjson.Result {
	if len(items) == 0 {
		return items
	}
	normalized := append([]gjson.Result(nil), items...)
	pendingIDs := make([]string, 0)
	pendingNames := make(map[string]string)
	for i := 0; i < len(normalized); i++ {
		item := normalized[i]
		if isResponsesToolCall(item) {
			if callID := responsesCallID(item); callID != "" {
				pendingIDs = append(pendingIDs, callID)
				pendingNames[callID] = responsesRawToolName(item)
			}
			continue
		}
		if !isResponsesToolOutput(item) || len(pendingIDs) == 0 {
			continue
		}
		outputID := responsesCallID(item)
		matched := ""
		if outputID != "" {
			for _, pendingID := range pendingIDs {
				if pendingID == outputID {
					matched = pendingID
					break
				}
			}
		}
		if matched == "" && outputID == "" {
			outputName := responsesRawToolName(item)
			for _, pendingID := range pendingIDs {
				if outputName == "" || pendingNames[pendingID] == "" || outputName == pendingNames[pendingID] {
					matched = pendingID
					break
				}
			}
		}
		if matched == "" {
			continue
		}
		if outputID != matched {
			raw := []byte(item.Raw)
			raw, _ = sjson.SetBytes(raw, "call_id", matched)
			normalized[i] = gjson.ParseBytes(raw)
		}
		for idx, pendingID := range pendingIDs {
			if pendingID == matched {
				pendingIDs = append(pendingIDs[:idx], pendingIDs[idx+1:]...)
				break
			}
		}
	}
	return normalized
}

func responsesHasMatchingOutput(items []gjson.Result, callID string) bool {
	if callID == "" {
		return false
	}
	for _, item := range items {
		if isResponsesToolOutput(item) && responsesCallID(item) == callID {
			return true
		}
	}
	return false
}

func orderResponsesToolOutputs(outputs []gjson.Result, pendingCallIDs []string) ([]gjson.Result, []string) {
	ordered := make([]gjson.Result, 0, len(outputs))
	used := make([]bool, len(outputs))
	remaining := make([]string, 0, len(pendingCallIDs))
	for _, pendingID := range pendingCallIDs {
		match := -1
		for idx, output := range outputs {
			if !used[idx] && responsesCallID(output) == pendingID {
				match = idx
				break
			}
		}
		if match < 0 {
			remaining = append(remaining, pendingID)
			continue
		}
		used[match] = true
		ordered = append(ordered, outputs[match])
	}
	for idx, output := range outputs {
		if !used[idx] {
			ordered = append(ordered, output)
		}
	}
	return ordered, remaining
}

func responsesFunctionCallName(item gjson.Result, forwardMap map[string]string) string {
	name := strings.TrimSpace(item.Get("name").String())
	namespace := strings.TrimSpace(item.Get("namespace").String())
	name = util.QualifyResponsesNamespaceToolName(namespace, name)
	return util.MapResponsesToolName(forwardMap, name)
}

func buildResponsesFunctionCallPart(item gjson.Result, signature string, forwardMap map[string]string) []byte {
	name := responsesFunctionCallName(item, forwardMap)
	part := []byte(`{"functionCall":{"name":"","args":{}}}`)
	part, _ = sjson.SetBytes(part, "functionCall.name", name)
	if callID := responsesCallID(item); callID != "" {
		part, _ = sjson.SetBytes(part, "functionCall.id", callID)
	}
	if signature != "" {
		part, _ = sjson.SetBytes(part, "thoughtSignature", signature)
	}

	arguments := item.Get("arguments")
	if item.Get("type").String() == "custom_tool_call" {
		input := item.Get("input")
		value := input.String()
		if input.IsObject() || input.IsArray() {
			value = input.Raw
		}
		customArgs, _ := sjson.SetBytes([]byte(`{}`), "input", value)
		part, _ = sjson.SetRawBytes(part, "functionCall.args", customArgs)
	} else if arguments.IsObject() {
		part, _ = sjson.SetRawBytes(part, "functionCall.args", []byte(arguments.Raw))
	} else if arguments.Type == gjson.String && strings.TrimSpace(arguments.String()) != "" {
		parsed := gjson.Parse(arguments.String())
		if parsed.IsObject() {
			part, _ = sjson.SetRawBytes(part, "functionCall.args", []byte(parsed.Raw))
		}
	}
	return part
}

func buildSyntheticFunctionResponse(callID string, functionNamesByCallID map[string]string) []byte {
	name := functionNamesByCallID[callID]
	if name == "" {
		name = "unknown"
	}
	response := []byte(`{"functionResponse":{"name":"","response":{"result":"call interrupted, no output"}}}`)
	response, _ = sjson.SetBytes(response, "functionResponse.name", name)
	if callID != "" {
		response, _ = sjson.SetBytes(response, "functionResponse.id", callID)
	}
	return response
}

func buildResponsesFunctionResponseParts(item gjson.Result, functionNamesByCallID map[string]string) [][]byte {
	callID := responsesCallID(item)
	name := functionNamesByCallID[callID]
	if name == "" {
		name = responsesRawToolName(item)
	}
	name = util.SanitizeFunctionName(name)
	response := []byte(`{"functionResponse":{"name":"","response":{}}}`)
	response, _ = sjson.SetBytes(response, "functionResponse.name", name)
	if callID != "" {
		response, _ = sjson.SetBytes(response, "functionResponse.id", callID)
	}

	output := item.Get("output")
	if output.Type == gjson.String {
		if output.String() != "" && output.String() != "null" {
			response, _ = sjson.SetBytes(response, "functionResponse.response.result", output.String())
		}
		return [][]byte{response}
	}

	result, mediaParts := parseResponsesToolOutput(output)
	if result != "" {
		if gjson.Valid(result) {
			response, _ = sjson.SetRawBytes(response, "functionResponse.response.result", []byte(result))
		} else {
			response, _ = sjson.SetBytes(response, "functionResponse.response.result", result)
		}
	}
	for _, media := range mediaParts {
		mediaResult := gjson.ParseBytes(media)
		if inline := mediaResult.Get("inline_data"); inline.Exists() {
			part := []byte(`{"inlineData":{"mimeType":"","data":""}}`)
			part, _ = sjson.SetBytes(part, "inlineData.mimeType", inline.Get("mime_type").String())
			part, _ = sjson.SetBytes(part, "inlineData.data", inline.Get("data").String())
			response, _ = sjson.SetRawBytes(response, "functionResponse.parts.-1", part)
		} else if fileData := mediaResult.Get("file_data"); fileData.Exists() {
			part := []byte(`{"fileData":{"mimeType":"","fileUri":""}}`)
			part, _ = sjson.SetBytes(part, "fileData.mimeType", fileData.Get("mime_type").String())
			part, _ = sjson.SetBytes(part, "fileData.fileUri", fileData.Get("file_uri").String())
			response, _ = sjson.SetRawBytes(response, "functionResponse.parts.-1", part)
		}
	}
	return [][]byte{response}
}

func parseResponsesToolOutput(output gjson.Result) (string, [][]byte) {
	if !output.Exists() {
		return "", nil
	}
	if output.IsObject() {
		if part, ok := openAIResponsesPartFromBlock(output); ok {
			return "", [][]byte{part}
		}
		return output.Raw, nil
	}
	if !output.IsArray() {
		return output.String(), nil
	}
	texts := make([]string, 0)
	rawItems := make([]string, 0)
	mediaParts := make([][]byte, 0)
	for _, block := range output.Array() {
		if part, ok := openAIResponsesPartFromBlock(block); ok {
			mediaParts = append(mediaParts, part)
			continue
		}
		switch block.Get("type").String() {
		case "input_text", "output_text", "text":
			texts = append(texts, block.Get("text").String())
		default:
			if block.Type == gjson.String {
				texts = append(texts, block.String())
			} else {
				rawItems = append(rawItems, block.Raw)
			}
		}
	}
	if len(rawItems) > 0 {
		return joinRawJSONArray(rawItems), mediaParts
	}
	return strings.Join(texts, "\n"), mediaParts
}

func joinRawJSONArray(items []string) string {
	var builder strings.Builder
	builder.WriteByte('[')
	for idx, item := range items {
		if idx > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(item)
	}
	builder.WriteByte(']')
	return builder.String()
}

func applyResponsesTextFormat(out []byte, root gjson.Result) []byte {
	format := root.Get("text.format")
	if !format.Exists() {
		return out
	}
	switch strings.ToLower(strings.TrimSpace(format.Get("type").String())) {
	case "json_object":
		out, _ = sjson.SetBytes(out, "generationConfig.responseMimeType", "application/json")
	case "json_schema":
		out, _ = sjson.SetBytes(out, "generationConfig.responseMimeType", "application/json")
		schema := format.Get("schema")
		if !schema.Exists() {
			schema = format.Get("json_schema.schema")
		}
		if schema.Exists() {
			out, _ = sjson.SetRawBytes(out, "generationConfig.responseJsonSchema", []byte(schema.Raw))
		}
	}
	return out
}

func stripTrailingResponsesModelPrefill(payload []byte) []byte {
	contents := gjson.GetBytes(payload, "contents")
	if !contents.IsArray() || len(contents.Array()) == 0 {
		return payload
	}
	items := contents.Array()
	last := items[len(items)-1]
	if last.Get("role").String() != "model" {
		return payload
	}
	for _, part := range last.Get("parts").Array() {
		if part.Get("thought").Bool() || part.Get("functionCall").Exists() || strings.TrimSpace(part.Get("thoughtSignature").String()) != "" {
			return payload
		}
	}
	updated := []byte(`[]`)
	for _, item := range items[:len(items)-1] {
		updated, _ = sjson.SetRawBytes(updated, "-1", []byte(item.Raw))
	}
	payload, _ = sjson.SetRawBytes(payload, "contents", updated)
	return payload
}

func openAIResponsesGeminiThoughtSignature(rawSignature string) string {
	return sigcompat.GeminiReplaySignatureOrBypass(rawSignature, sigcompat.SignatureBlockKindGeminiModelPart)
}

func isResponsesWebSearchToolType(toolType string) bool {
	switch toolType {
	case "web_search", "web_search_2025_08_26", "web_search_preview", "web_search_preview_2025_03_11":
		return true
	default:
		return false
	}
}

// HasResponsesWebSearchTool reports whether the request declares native web search.
func HasResponsesWebSearchTool(root gjson.Result) bool {
	for _, tool := range root.Get("tools").Array() {
		if isResponsesWebSearchToolType(tool.Get("type").String()) {
			return true
		}
	}
	return false
}

// AllowsResponsesWebSearchToolChoice reports whether tool_choice permits web search.
func AllowsResponsesWebSearchToolChoice(root gjson.Result) bool {
	choice := root.Get("tool_choice")
	if !choice.Exists() {
		return true
	}
	if choice.Type == gjson.String {
		switch choice.String() {
		case "", "auto", "required":
			return true
		default:
			return false
		}
	}
	if !choice.IsObject() {
		return false
	}
	switch choice.Get("type").String() {
	case "", "auto", "required", "web_search", "web_search_2025_08_26", "web_search_preview", "web_search_preview_2025_03_11":
		return true
	case "allowed_tools":
		for _, tool := range choice.Get("tools").Array() {
			if isResponsesWebSearchToolType(tool.Get("type").String()) {
				return true
			}
		}
	}
	return false
}

// ExtractResponsesWebSearchAllowedDomains returns domain filters from the first
// web_search declaration.
func ExtractResponsesWebSearchAllowedDomains(root gjson.Result) []string {
	for _, tool := range root.Get("tools").Array() {
		if !isResponsesWebSearchToolType(tool.Get("type").String()) {
			continue
		}
		domains := tool.Get("filters.allowed_domains")
		if !domains.IsArray() {
			domains = tool.Get("allowed_domains")
		}
		out := make([]string, 0, len(domains.Array()))
		for _, domain := range domains.Array() {
			if value := strings.TrimSpace(domain.String()); value != "" {
				out = append(out, value)
			}
		}
		return out
	}
	return nil
}

// ModelSupportsWebSearch applies static and dynamic registry capability gates,
// with an explicit false taking precedence over dynamic discovery.
func ModelSupportsWebSearch(modelID string) bool {
	info := registry.LookupModelInfo(modelID)
	infoAG := registry.LookupModelInfo(modelID, "antigravity")
	if registry.AntigravityWebSearchModelFor(modelID) != "" {
		return true
	}
	return (info != nil && info.SupportsWebSearch) || (infoAG != nil && infoAG.SupportsWebSearch)
}
