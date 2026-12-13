package responses

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/sjson"
)

func validateResponsesApplyPatchArguments(arguments string) (string, error) {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" || !utf8.ValidString(arguments) {
		return "", fmt.Errorf("invalid apply_patch arguments")
	}
	decoder := json.NewDecoder(strings.NewReader(arguments))
	token, err := decoder.Token()
	if err != nil {
		return "", err
	}
	delim, ok := token.(json.Delim)
	if !ok || delim != '{' {
		return "", fmt.Errorf("apply_patch arguments must be an object")
	}
	seen := make(map[string]bool)
	input := ""
	inputSeen := false
	for decoder.More() {
		keyToken, errKey := decoder.Token()
		if errKey != nil {
			return "", errKey
		}
		key, ok := keyToken.(string)
		if !ok || seen[key] {
			return "", fmt.Errorf("duplicate or invalid apply_patch argument")
		}
		seen[key] = true
		if key != "input" {
			return "", fmt.Errorf("unsupported apply_patch argument")
		}
		var raw json.RawMessage
		if errDecode := decoder.Decode(&raw); errDecode != nil {
			return "", errDecode
		}
		if errInput := json.Unmarshal(raw, &input); errInput != nil {
			return "", fmt.Errorf("apply_patch input must be a string")
		}
		inputSeen = true
	}
	if _, errEnd := decoder.Token(); errEnd != nil {
		return "", errEnd
	}
	if !inputSeen || len(seen) != 1 {
		return "", fmt.Errorf("apply_patch requires exactly one input argument")
	}
	var extra any
	if errExtra := decoder.Decode(&extra); errExtra != io.EOF {
		return "", fmt.Errorf("unexpected trailing apply_patch data")
	}
	if !utf8.ValidString(input) {
		return "", fmt.Errorf("apply_patch input is not valid UTF-8")
	}
	return input, nil
}

func buildResponsesToolInputFailure(responseID string, sequence int) []byte {
	failure := []byte(`{"type":"response.failed","sequence_number":0,"response":{"id":"","object":"response","status":"failed","error":{"code":"invalid_tool_arguments","message":"invalid tool arguments"}}}`)
	failure, _ = sjson.SetBytes(failure, "sequence_number", sequence)
	failure, _ = sjson.SetBytes(failure, "response.id", responseID)
	return failure
}
