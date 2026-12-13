package interactionsbridge

import (
	"bytes"
	"context"
	"strings"

	claudegemini "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/claude/gemini"
	codexgemini "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/codex/gemini"
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/common"
	geminiclaude "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/gemini/claude"
	interactions "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/gemini/interactions"
	geminichat "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/gemini/openai/chat-completions"
	openaigemini "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/openai/gemini"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type bridgeStreamState struct {
	toGemini         any
	toClient         any
	claudeStopReason string
}

func bridgeToGeminiRequest(modelName string, rawJSON []byte, stream bool) []byte {
	return interactions.ConvertInteractionsRequestToGemini(modelName, rawJSON, stream)
}

// ConvertInteractionsRequestToOpenAI translates Interactions to Gemini and then
// to the OpenAI Chat Completions shape used by OpenAI-compatible providers.
func ConvertInteractionsRequestToOpenAI(modelName string, rawJSON []byte, stream bool) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, rawJSON, stream)
	return openaigemini.ConvertGeminiRequestToOpenAI(modelName, geminiRequest, stream)
}

// ConvertInteractionsRequestToClaude translates Interactions to Gemini and then
// to the Messages shape used by Claude providers.
func ConvertInteractionsRequestToClaude(modelName string, rawJSON []byte, stream bool) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, rawJSON, stream)
	return claudegemini.ConvertGeminiRequestToClaude(modelName, geminiRequest, stream)
}

func ConvertInteractionsRequestToCodex(modelName string, rawJSON []byte, stream bool) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, rawJSON, stream)
	return codexgemini.ConvertGeminiRequestToCodex(modelName, geminiRequest, stream)
}

func ConvertOpenAIRequestToInteractions(modelName string, rawJSON []byte, stream bool) []byte {
	geminiRequest := geminichat.ConvertOpenAIRequestToGemini(modelName, rawJSON, stream)
	return interactions.ConvertGeminiRequestToInteractions(modelName, geminiRequest, stream)
}

func ConvertClaudeRequestToInteractions(modelName string, rawJSON []byte, stream bool) []byte {
	geminiRequest := geminiclaude.ConvertClaudeRequestToGemini(modelName, rawJSON, stream)
	return interactions.ConvertGeminiRequestToInteractions(modelName, geminiRequest, stream)
}

func ConvertOpenAIResponseToInteractions(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &bridgeStreamState{}
	}
	state := (*param).(*bridgeStreamState)
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, true)
	geminiChunks := openaigemini.ConvertOpenAIResponseToGemini(ctx, modelName, geminiRequest, requestRawJSON, rawJSON, &state.toGemini)
	if isSSEDone(rawJSON) {
		geminiChunks = append(geminiChunks, []byte("[DONE]"))
	}
	return geminiChunksToInteractions(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiChunks, &state.toClient)
}

func ConvertOpenAIResponseToInteractionsNonStream(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, _ *any) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, false)
	geminiResponse := openaigemini.ConvertOpenAIResponseToGeminiNonStream(ctx, modelName, geminiRequest, requestRawJSON, rawJSON, nil)
	return interactions.ConvertGeminiResponseToInteractionsNonStream(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiResponse, nil)
}

func ConvertClaudeResponseToInteractions(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &bridgeStreamState{}
	}
	state := (*param).(*bridgeStreamState)
	if stopReason := claudeInteractionStopReason(rawJSON); stopReason != "" {
		state.claudeStopReason = stopReason
	}
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, true)
	geminiChunks := claudegemini.ConvertClaudeResponseToGemini(ctx, modelName, geminiRequest, requestRawJSON, rawJSON, &state.toGemini)
	out := geminiChunksToInteractions(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiChunks, &state.toClient)
	return rewriteClaudeInteractionsStatus(out, claudeStopReasonToInteractionsStatus(state.claudeStopReason))
}

func ConvertClaudeResponseToInteractionsNonStream(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, _ *any) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, false)
	geminiResponse := claudegemini.ConvertClaudeResponseToGeminiNonStream(ctx, modelName, geminiRequest, requestRawJSON, claudeNonStreamResponseAsSSE(rawJSON), nil)
	out := interactions.ConvertGeminiResponseToInteractionsNonStream(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiResponse, nil)
	out, _ = sjson.SetBytes(out, "status", claudeStopReasonToInteractionsStatus(claudeInteractionStopReason(rawJSON)))
	return out
}

func ConvertCodexResponseToInteractions(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &bridgeStreamState{}
	}
	state := (*param).(*bridgeStreamState)
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, true)
	geminiChunks := codexgemini.ConvertCodexResponseToGemini(ctx, modelName, geminiRequest, requestRawJSON, rawJSON, &state.toGemini)
	return geminiChunksToInteractions(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiChunks, &state.toClient)
}

func ConvertCodexResponseToInteractionsNonStream(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, _ *any) []byte {
	geminiRequest := bridgeToGeminiRequest(modelName, originalRequestRawJSON, false)
	geminiResponse := codexgemini.ConvertCodexResponseToGeminiNonStream(ctx, modelName, geminiRequest, requestRawJSON, rawJSON, nil)
	return interactions.ConvertGeminiResponseToInteractionsNonStream(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiResponse, nil)
}

func ConvertInteractionsResponseToOpenAI(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &bridgeStreamState{}
	}
	state := (*param).(*bridgeStreamState)
	geminiRequest := geminichat.ConvertOpenAIRequestToGemini(modelName, originalRequestRawJSON, true)
	geminiChunks := interactions.ConvertInteractionsResponseToGemini(ctx, modelName, originalRequestRawJSON, requestRawJSON, rawJSON, &state.toGemini)
	return geminiChunksToOpenAI(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiChunks, &state.toClient)
}

func ConvertInteractionsResponseToOpenAINonStream(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, _ *any) []byte {
	geminiRequest := geminichat.ConvertOpenAIRequestToGemini(modelName, originalRequestRawJSON, false)
	geminiResponse := interactions.ConvertInteractionsResponseToGeminiNonStream(ctx, modelName, originalRequestRawJSON, requestRawJSON, rawJSON, nil)
	return geminichat.ConvertGeminiResponseToOpenAINonStream(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiResponse, nil)
}

func ConvertInteractionsResponseToClaude(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &bridgeStreamState{}
	}
	state := (*param).(*bridgeStreamState)
	geminiRequest := geminiclaude.ConvertClaudeRequestToGemini(modelName, originalRequestRawJSON, true)
	geminiChunks := interactions.ConvertInteractionsResponseToGemini(ctx, modelName, originalRequestRawJSON, requestRawJSON, rawJSON, &state.toGemini)
	return geminiChunksToClaude(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiChunks, &state.toClient)
}

func ConvertInteractionsResponseToClaudeNonStream(ctx context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, _ *any) []byte {
	geminiRequest := geminiclaude.ConvertClaudeRequestToGemini(modelName, originalRequestRawJSON, false)
	geminiResponse := interactions.ConvertInteractionsResponseToGeminiNonStream(ctx, modelName, originalRequestRawJSON, requestRawJSON, rawJSON, nil)
	return geminiclaude.ConvertGeminiResponseToClaudeNonStream(ctx, modelName, originalRequestRawJSON, geminiRequest, geminiResponse, nil)
}

func claudeInteractionStopReason(rawJSON []byte) string {
	trimmed := bytes.TrimSpace(rawJSON)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		root := gjson.ParseBytes(trimmed)
		if reason := strings.TrimSpace(root.Get("delta.stop_reason").String()); reason != "" {
			return reason
		}
		return strings.TrimSpace(root.Get("stop_reason").String())
	}
	reason := ""
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(line[5:])
		if !gjson.ValidBytes(payload) {
			continue
		}
		root := gjson.ParseBytes(payload)
		if value := strings.TrimSpace(root.Get("delta.stop_reason").String()); value != "" {
			reason = value
		} else if value = strings.TrimSpace(root.Get("stop_reason").String()); value != "" {
			reason = value
		}
	}
	return reason
}

func claudeStopReasonToInteractionsStatus(stopReason string) string {
	switch strings.TrimSpace(stopReason) {
	case "tool_use":
		return "requires_action"
	case "max_tokens", "model_context_window_exceeded":
		return "incomplete"
	default:
		return "completed"
	}
}

func rewriteClaudeInteractionsStatus(events [][]byte, status string) [][]byte {
	if status == "" || status == "completed" {
		return events
	}
	for index, event := range events {
		if !bytes.Contains(event, []byte("event: interaction.completed")) {
			continue
		}
		for _, line := range bytes.Split(event, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if !bytes.HasPrefix(line, []byte("data:")) {
				continue
			}
			payload := append([]byte(nil), bytes.TrimSpace(line[5:])...)
			if !gjson.ValidBytes(payload) {
				continue
			}
			payload, _ = sjson.SetBytes(payload, "interaction.status", status)
			events[index] = translatorcommon.SSEEventData("interaction.completed", payload)
			break
		}
	}
	return events
}

func isSSEDone(rawJSON []byte) bool {
	trimmed := bytes.TrimSpace(rawJSON)
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		trimmed = bytes.TrimSpace(trimmed[5:])
	}
	return bytes.Equal(trimmed, []byte("[DONE]"))
}

// claudeNonStreamResponseAsSSE adapts a complete Claude message to the SSE
// lifecycle consumed by the existing Claude-to-Gemini response translator.
func claudeNonStreamResponseAsSSE(rawJSON []byte) []byte {
	root := gjson.ParseBytes(rawJSON)
	var out []byte
	appendData := func(payload []byte) {
		out = append(out, "data: "...)
		out = append(out, payload...)
		out = append(out, '\n', '\n')
	}

	message := []byte(`{"type":"message_start","message":{"id":"","type":"message","role":"assistant","model":"","content":[],"stop_reason":null,"stop_sequence":null,"usage":{}}}`)
	message, _ = sjson.SetBytes(message, "message.id", root.Get("id").String())
	message, _ = sjson.SetBytes(message, "message.model", root.Get("model").String())
	if usage := root.Get("usage"); usage.Exists() {
		message, _ = sjson.SetRawBytes(message, "message.usage", []byte(usage.Raw))
	}
	appendData(message)

	for index, block := range root.Get("content").Array() {
		start := []byte(`{"type":"content_block_start","index":0,"content_block":{}}`)
		start, _ = sjson.SetBytes(start, "index", index)
		start, _ = sjson.SetRawBytes(start, "content_block", []byte(block.Raw))
		appendData(start)

		switch block.Get("type").String() {
		case "text":
			delta := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":""}}`)
			delta, _ = sjson.SetBytes(delta, "index", index)
			delta, _ = sjson.SetBytes(delta, "delta.text", block.Get("text").String())
			appendData(delta)
		case "thinking":
			delta := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":""}}`)
			delta, _ = sjson.SetBytes(delta, "index", index)
			delta, _ = sjson.SetBytes(delta, "delta.thinking", block.Get("thinking").String())
			appendData(delta)
			if signature := block.Get("signature").String(); signature != "" {
				sigDelta := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":""}}`)
				sigDelta, _ = sjson.SetBytes(sigDelta, "index", index)
				sigDelta, _ = sjson.SetBytes(sigDelta, "delta.signature", signature)
				appendData(sigDelta)
			}
		case "tool_use":
			input := block.Get("input")
			arguments := input.Raw
			if input.Type == gjson.Null {
				arguments = "{}"
			}
			delta := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`)
			delta, _ = sjson.SetBytes(delta, "index", index)
			delta, _ = sjson.SetBytes(delta, "delta.partial_json", arguments)
			appendData(delta)
		}

		stop := []byte(`{"type":"content_block_stop","index":0}`)
		stop, _ = sjson.SetBytes(stop, "index", index)
		appendData(stop)
	}

	messageDelta := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{}}`)
	if stopReason := strings.TrimSpace(root.Get("stop_reason").String()); stopReason != "" {
		messageDelta, _ = sjson.SetBytes(messageDelta, "delta.stop_reason", stopReason)
	}
	if usage := root.Get("usage"); usage.Exists() {
		messageDelta, _ = sjson.SetRawBytes(messageDelta, "usage", []byte(usage.Raw))
	}
	appendData(messageDelta)
	appendData([]byte(`{"type":"message_stop"}`))
	return out
}

func geminiChunksToInteractions(ctx context.Context, modelName string, originalRequestRawJSON, geminiRequest []byte, chunks [][]byte, param *any) [][]byte {
	out := make([][]byte, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, interactions.ConvertGeminiResponseToInteractions(ctx, modelName, originalRequestRawJSON, geminiRequest, chunk, param)...)
	}
	return out
}

func geminiChunksToOpenAI(ctx context.Context, modelName string, originalRequestRawJSON, geminiRequest []byte, chunks [][]byte, param *any) [][]byte {
	out := make([][]byte, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, geminichat.ConvertGeminiResponseToOpenAI(ctx, modelName, originalRequestRawJSON, geminiRequest, chunk, param)...)
	}
	return out
}

func geminiChunksToClaude(ctx context.Context, modelName string, originalRequestRawJSON, geminiRequest []byte, chunks [][]byte, param *any) [][]byte {
	out := make([][]byte, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, geminiclaude.ConvertGeminiResponseToClaude(ctx, modelName, originalRequestRawJSON, geminiRequest, chunk, param)...)
	}
	return out
}
