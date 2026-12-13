package responses

import (
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func responsesFunctionCallUsesPartialArgs(fc gjson.Result) bool {
	partial := fc.Get("partialArgs")
	if !partial.Exists() {
		partial = fc.Get("partial_args")
	}
	willContinue := fc.Get("willContinue").Bool() || fc.Get("will_continue").Bool()
	if partial.Exists() {
		if partial.IsArray() && len(partial.Array()) == 0 && fc.Get("args").Exists() && !willContinue {
			return false
		}
		return true
	}
	if fc.Get("willContinue").Exists() || fc.Get("will_continue").Exists() {
		if fc.Get("args").Exists() && !willContinue {
			return false
		}
		return true
	}
	return false
}

func responsesPartialArgsFragments(fc gjson.Result) []string {
	partial := fc.Get("partialArgs")
	if !partial.Exists() {
		partial = fc.Get("partial_args")
	}
	fragments := make([]string, 0, len(partial.Array()))
	for _, fragment := range partial.Array() {
		if fragment.IsObject() {
			fragments = append(fragments, fragment.Raw)
		}
	}
	return fragments
}

func assembleResponsesPartialArgs(fragments []string, fallback string) string {
	if len(fragments) == 0 {
		if gjson.Valid(fallback) && gjson.Parse(fallback).IsObject() {
			return fallback
		}
		return "{}"
	}
	args := []byte(`{}`)
	for _, raw := range fragments {
		fragment := gjson.Parse(raw)
		path := responsesPartialArgsPath(fragment.Get("jsonPath").String())
		if path == "" {
			path = responsesPartialArgsPath(fragment.Get("json_path").String())
		}
		if path == "" {
			continue
		}
		switch {
		case fragment.Get("stringValue").Exists():
			value := fragment.Get("stringValue").String()
			if existing := gjson.GetBytes(args, path); existing.Type == gjson.String {
				value = existing.String() + value
			}
			args, _ = sjson.SetBytes(args, path, value)
		case fragment.Get("string_value").Exists():
			value := fragment.Get("string_value").String()
			if existing := gjson.GetBytes(args, path); existing.Type == gjson.String {
				value = existing.String() + value
			}
			args, _ = sjson.SetBytes(args, path, value)
		case fragment.Get("numberValue").Exists():
			args, _ = sjson.SetBytes(args, path, fragment.Get("numberValue").Float())
		case fragment.Get("number_value").Exists():
			args, _ = sjson.SetBytes(args, path, fragment.Get("number_value").Float())
		case fragment.Get("boolValue").Exists():
			args, _ = sjson.SetBytes(args, path, fragment.Get("boolValue").Bool())
		case fragment.Get("bool_value").Exists():
			args, _ = sjson.SetBytes(args, path, fragment.Get("bool_value").Bool())
		case fragment.Get("nullValue").Exists():
			args, _ = sjson.SetBytes(args, path, nil)
		case fragment.Get("null_value").Exists():
			args, _ = sjson.SetBytes(args, path, nil)
		case fragment.Get("structValue").Exists():
			args, _ = sjson.SetRawBytes(args, path, []byte(fragment.Get("structValue").Raw))
		case fragment.Get("struct_value").Exists():
			args, _ = sjson.SetRawBytes(args, path, []byte(fragment.Get("struct_value").Raw))
		case fragment.Get("listValue").Exists():
			args, _ = sjson.SetRawBytes(args, path, []byte(fragment.Get("listValue").Raw))
		case fragment.Get("list_value").Exists():
			args, _ = sjson.SetRawBytes(args, path, []byte(fragment.Get("list_value").Raw))
		}
	}
	if !gjson.ValidBytes(args) || !gjson.ParseBytes(args).IsObject() {
		return "{}"
	}
	return string(args)
}

func responsesPartialArgsPath(path string) string {
	path = strings.TrimSpace(path)
	path = strings.TrimPrefix(path, "$")
	path = strings.TrimPrefix(path, ".")
	path = strings.ReplaceAll(path, "[", ".")
	path = strings.ReplaceAll(path, "]", "")
	return strings.Trim(path, ".")
}
