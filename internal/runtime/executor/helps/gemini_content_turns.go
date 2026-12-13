package helps

import (
	translatorcommon "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/common"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var emptyGeminiUserTurnJSON = []byte(`{"role":"user","parts":[{"text":""}]}`)

// EnsureGeminiLeadingUserContent prepends an empty user turn when a request
// starts with model content, which Gemini rejects for multi-turn requests.
func EnsureGeminiLeadingUserContent(payload []byte, path string) []byte {
	contents := gjson.GetBytes(payload, path)
	if !contents.IsArray() || len(contents.Array()) == 0 || contents.Get("0.role").String() != "model" {
		return payload
	}
	items := make([][]byte, 0, len(contents.Array())+1)
	items = append(items, emptyGeminiUserTurnJSON)
	for _, content := range contents.Array() {
		items = append(items, []byte(content.Raw))
	}
	updated, err := sjson.SetRawBytes(payload, path, translatorcommon.JoinRawArray(items))
	if err != nil {
		return payload
	}
	return updated
}

// EnsureGeminiTrailingUserContent appends an empty user turn when a request ends
// with model content. A final functionResponse turn is preserved because Gemini
// is expected to generate the next model turn.
func EnsureGeminiTrailingUserContent(payload []byte, path string) []byte {
	contents := gjson.GetBytes(payload, path)
	if !contents.IsArray() || len(contents.Array()) == 0 {
		return payload
	}
	last := contents.Array()[len(contents.Array())-1]
	role := last.Get("role").String()
	if role != "model" && role != "assistant" {
		return payload
	}
	if geminiContentHasFunctionResponse(last) && !geminiContentHasFunctionResponseMedia(last) {
		return payload
	}
	items := make([][]byte, 0, len(contents.Array())+1)
	for _, content := range contents.Array() {
		items = append(items, []byte(content.Raw))
	}
	items = append(items, emptyGeminiUserTurnJSON)
	updated, err := sjson.SetRawBytes(payload, path, translatorcommon.JoinRawArray(items))
	if err != nil {
		return payload
	}
	return updated
}

func geminiContentHasFunctionResponse(content gjson.Result) bool {
	has := false
	content.Get("parts").ForEach(func(_, part gjson.Result) bool {
		if part.Get("functionResponse").Exists() || part.Get("function_response").Exists() {
			has = true
			return false
		}
		return true
	})
	return has
}

func geminiContentHasFunctionResponseMedia(content gjson.Result) bool {
	has := false
	content.Get("parts").ForEach(func(_, part gjson.Result) bool {
		response := part.Get("functionResponse")
		if !response.Exists() {
			response = part.Get("function_response")
		}
		response.Get("parts").ForEach(func(_, nested gjson.Result) bool {
			if nested.Get("inlineData").Exists() || nested.Get("inline_data").Exists() || nested.Get("fileData").Exists() || nested.Get("file_data").Exists() {
				has = true
				return false
			}
			return true
		})
		return !has
	})
	return has
}

// DropGeminiTrailingThoughtOnlyContent removes trailing model turns containing
// only thought parts while retaining at least one content turn.
func DropGeminiTrailingThoughtOnlyContent(payload []byte, path string) []byte {
	contents := gjson.GetBytes(payload, path)
	if !contents.IsArray() || len(contents.Array()) == 0 {
		return payload
	}
	array := contents.Array()
	keep := len(array)
	for keep > 1 && geminiContentIsThoughtOnlyModelTurn(array[keep-1]) {
		keep--
	}
	if keep == len(array) {
		return payload
	}
	items := make([][]byte, 0, keep)
	for _, content := range array[:keep] {
		items = append(items, []byte(content.Raw))
	}
	updated, err := sjson.SetRawBytes(payload, path, translatorcommon.JoinRawArray(items))
	if err != nil {
		return payload
	}
	return updated
}

func geminiContentIsThoughtOnlyModelTurn(content gjson.Result) bool {
	role := content.Get("role").String()
	if role != "model" && role != "assistant" {
		return false
	}
	parts := content.Get("parts").Array()
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if !part.Get("thought").Bool() || part.Get("functionCall").Exists() || part.Get("functionResponse").Exists() {
			return false
		}
	}
	return true
}

// EnsureGeminiBoundaryUserContent applies both leading and trailing normalization.
func EnsureGeminiBoundaryUserContent(payload []byte, path string) []byte {
	payload = EnsureGeminiLeadingUserContent(payload, path)
	return EnsureGeminiTrailingUserContent(payload, path)
}
