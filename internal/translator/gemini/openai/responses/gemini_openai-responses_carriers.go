package responses

import (
	"encoding/base64"
	"strings"

	sigcompat "github.com/router-for-me/CLIProxyAPI/v7/internal/signature"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	geminiResponsesCarrierPrefix     = "cpa-gemini-responses-carrier-v1:"
	geminiResponsesCarrierNext       = "next"
	geminiResponsesCarrierPrevious   = "previous"
	geminiResponsesCarrierStandalone = "standalone"
	geminiResponsesCarrierText       = "text"
	geminiResponsesCarrierFunction   = "function"
	geminiResponsesCarrierAny        = "any"

	geminiResponsesTextSignatureField     = "_cpa_text_signatures"
	geminiResponsesFunctionSignatureField = "_cpa_reasoning_signature"
)

func encodeGeminiResponsesCarrier(signature, direction, target string) string {
	signature = strings.TrimSpace(signature)
	if signature == "" {
		return ""
	}
	return geminiResponsesCarrierPrefix + direction + ":" + target + ":" + base64.RawStdEncoding.EncodeToString([]byte(signature))
}

func decodeGeminiResponsesCarrier(raw string) (signature, direction, target string, marked, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, geminiResponsesCarrierPrefix) {
		return raw, "", "", false, true
	}
	if len(raw) > (sigcompat.MaxGeminiThoughtSignatureLen*4/3)+1024 {
		return "", "", "", true, false
	}
	fields := strings.SplitN(strings.TrimPrefix(raw, geminiResponsesCarrierPrefix), ":", 3)
	if len(fields) != 3 {
		return "", "", "", true, false
	}
	direction, target = fields[0], fields[1]
	if direction != geminiResponsesCarrierNext && direction != geminiResponsesCarrierPrevious && direction != geminiResponsesCarrierStandalone {
		return "", "", "", true, false
	}
	if target != geminiResponsesCarrierText && target != geminiResponsesCarrierFunction && target != geminiResponsesCarrierAny {
		return "", "", "", true, false
	}
	decoded, errDecode := base64.RawStdEncoding.DecodeString(fields[2])
	if errDecode != nil || len(decoded) == 0 || strings.HasPrefix(string(decoded), geminiResponsesCarrierPrefix) {
		return "", "", "", true, false
	}
	return string(decoded), direction, target, true, true
}

func compatibleGeminiResponsesSignature(rawSignature, target string) string {
	blockKind := sigcompat.SignatureBlockKindGeminiModelPart
	if target == geminiResponsesCarrierFunction {
		blockKind = sigcompat.SignatureBlockKindGeminiFunctionCall
	}
	normalized, ok := sigcompat.CompatibleSignatureForProviderBlock(sigcompat.SignatureProviderGemini, rawSignature, blockKind)
	if !ok || sigcompat.IsGeminiThoughtSignatureBypass(sigcompat.SignaturePayloadWithoutProviderPrefix(normalized)) {
		return ""
	}
	return normalized
}

func buildGeminiResponsesSignatureCarrier(id, signature, direction, target string) []byte {
	signature = compatibleGeminiResponsesSignature(signature, target)
	if signature == "" {
		return nil
	}
	item := []byte(`{"id":"","type":"reasoning","encrypted_content":"","summary":[]}`)
	item, _ = sjson.SetBytes(item, "id", id)
	item, _ = sjson.SetBytes(item, "encrypted_content", encodeGeminiResponsesCarrier(signature, direction, target))
	return item
}

func responsePartSignature(part gjson.Result) string {
	for _, path := range []string{"thoughtSignature", "thought_signature"} {
		if signature := strings.TrimSpace(part.Get(path).String()); signature != "" && signature != geminiResponsesThoughtSignature {
			return signature
		}
	}
	return ""
}

func responsesCarrierSemanticKind(item gjson.Result) string {
	if isResponsesToolCall(item) {
		return geminiResponsesCarrierFunction
	}
	if _, ok := responsesMessageVisibleText(item); ok {
		return geminiResponsesCarrierText
	}
	return ""
}

func responsesMessageVisibleText(item gjson.Result) (string, bool) {
	itemType := item.Get("type").String()
	role := item.Get("role").String()
	if itemType == "" && role != "" {
		itemType = "message"
	}
	if itemType != "message" || (!strings.EqualFold(role, "assistant") && !strings.EqualFold(role, "model")) {
		return "", false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return content.String(), true
	}
	var text strings.Builder
	for _, part := range content.Array() {
		if part.Get("type").String() == "output_text" || part.Get("type").String() == "text" {
			text.WriteString(part.Get("text").String())
		}
	}
	return text.String(), text.Len() > 0
}

func isResponsesCarrierItem(item gjson.Result) bool {
	if item.Get("type").String() != "reasoning" {
		return false
	}
	_, _, _, marked, _ := decodeGeminiResponsesCarrier(item.Get("encrypted_content").String())
	return marked
}

func normalizeResponsesCarrierItems(items []gjson.Result) []gjson.Result {
	if len(items) == 0 {
		return items
	}
	normalized := append([]gjson.Result(nil), items...)
	consumed := make(map[int]bool)
	for index, item := range items {
		if item.Get("type").String() != "reasoning" {
			continue
		}
		signature, direction, target, marked, ok := decodeGeminiResponsesCarrier(item.Get("encrypted_content").String())
		if !marked {
			continue
		}
		if !ok {
			consumed[index] = true
			continue
		}
		step := 1
		if direction == geminiResponsesCarrierPrevious {
			step = -1
		}
		if direction == geminiResponsesCarrierStandalone {
			continue
		}
		attached := false
		for adjacent := index + step; adjacent >= 0 && adjacent < len(items); adjacent += step {
			if consumed[adjacent] || isResponsesCarrierItem(items[adjacent]) {
				continue
			}
			kind := responsesCarrierSemanticKind(items[adjacent])
			if kind == "" {
				break
			}
			if target != geminiResponsesCarrierAny && target != kind {
				break
			}
			raw := []byte(normalized[adjacent].Raw)
			field := geminiResponsesTextSignatureField
			if kind == geminiResponsesCarrierFunction {
				field = geminiResponsesFunctionSignatureField
			}
			if field == geminiResponsesTextSignatureField {
				raw, _ = sjson.SetBytes(raw, field+".-1", signature)
			} else {
				raw, _ = sjson.SetBytes(raw, field, signature)
			}
			normalized[adjacent] = gjson.ParseBytes(raw)
			consumed[index] = true
			attached = true
			break
		}
		if !attached && strings.TrimSpace(item.Get("summary.0.text").String()) == "" {
			consumed[index] = true
		}
	}
	out := make([]gjson.Result, 0, len(normalized))
	for index, item := range normalized {
		if !consumed[index] {
			out = append(out, item)
		}
	}
	return out
}
