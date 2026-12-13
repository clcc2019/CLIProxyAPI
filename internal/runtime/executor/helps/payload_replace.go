package helps

import (
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var payloadReplacementRegexCache sync.Map

func applyPayloadReplaceRules(
	cfg *config.Config,
	model, protocol, fromProtocol, root string,
	payload, original []byte,
	requestedModel string,
	headers http.Header,
) []byte {
	if cfg == nil || len(payload) == 0 || len(cfg.Payload.Replace) == 0 {
		return payload
	}
	model = strings.TrimSpace(model)
	requestedModel = strings.TrimSpace(requestedModel)
	if model == "" && requestedModel == "" {
		return payload
	}
	candidates := payloadModelCandidates(model, requestedModel)
	out := payload
	for _, rule := range cfg.Payload.Replace {
		if !payloadModelRulesMatch(rule.Models, protocol, fromProtocol, headers, out, root, candidates) {
			continue
		}
		if len(rule.Target.Paths) > 0 {
			out = applyPayloadReplacePaths(out, root, rule)
			continue
		}
		messages := payloadReplaceRoleMessages(out, root, rule.Target.Role)
		for _, messagePaths := range selectPayloadReplaceMessages(messages, rule.Target) {
			for _, path := range messagePaths {
				value := gjson.GetBytes(out, path)
				if value.Type != gjson.String {
					continue
				}
				replaced := applyPayloadReplacements(value.String(), rule.Replacements)
				if replaced == value.String() {
					continue
				}
				if updated, errSet := sjson.SetBytes(out, path, replaced); errSet == nil {
					out = updated
				}
			}
		}
	}
	_ = original
	return out
}

func applyPayloadReplacePaths(payload []byte, root string, rule config.PayloadReplaceRule) []byte {
	seen := make(map[string]struct{})
	out := payload
	for _, relativePath := range rule.Target.Paths {
		fullPath := buildPayloadPath(root, relativePath)
		for _, path := range resolvePayloadRulePaths(out, fullPath) {
			if _, duplicate := seen[path]; duplicate {
				continue
			}
			seen[path] = struct{}{}
			value := gjson.GetBytes(out, path)
			if value.Type != gjson.String {
				continue
			}
			replaced := applyPayloadReplacements(value.String(), rule.Replacements)
			if replaced == value.String() {
				continue
			}
			if updated, errSet := sjson.SetBytes(out, path, replaced); errSet == nil {
				out = updated
			}
		}
	}
	return out
}

func selectPayloadReplaceMessages(messages [][]string, target config.PayloadReplaceTarget) [][]string {
	if target.All {
		return messages
	}
	selected := make([][]string, 0, len(target.Positions))
	for _, position := range target.Positions {
		index := position - 1
		if index >= 0 && index < len(messages) {
			selected = append(selected, messages[index])
		}
	}
	return selected
}

func payloadReplaceRoleMessages(payload []byte, root, role string) [][]string {
	messages := make([][]string, 0)
	if role == "system" {
		messages = append(messages, payloadTopLevelSystemMessages(payload, root)...)
	}
	if contents := gjson.GetBytes(payload, buildPayloadPath(root, "contents")); contents.IsArray() {
		contents.ForEach(func(index, content gjson.Result) bool {
			contentRole := strings.TrimSpace(content.Get("role").String())
			if contentRole == "model" {
				contentRole = "assistant"
			}
			if contentRole == role {
				messages = append(messages, payloadTextPaths(content.Get("parts"), buildPayloadPath(root, "contents."+index.String()+".parts")))
			}
			return true
		})
		return messages
	}
	if input := gjson.GetBytes(payload, buildPayloadPath(root, "input")); input.Exists() {
		inputPath := buildPayloadPath(root, "input")
		if input.Type == gjson.String {
			if role == "user" {
				messages = append(messages, []string{inputPath})
			}
		} else if input.IsArray() {
			input.ForEach(func(index, item gjson.Result) bool {
				if strings.TrimSpace(item.Get("role").String()) == role {
					messages = append(messages, payloadTextPaths(item.Get("content"), inputPath+"."+index.String()+".content"))
				}
				return true
			})
		}
		return messages
	}
	if rawMessages := gjson.GetBytes(payload, buildPayloadPath(root, "messages")); rawMessages.IsArray() {
		messagesPath := buildPayloadPath(root, "messages")
		rawMessages.ForEach(func(index, message gjson.Result) bool {
			if strings.TrimSpace(message.Get("role").String()) == role {
				messages = append(messages, payloadTextPaths(message.Get("content"), messagesPath+"."+index.String()+".content"))
			}
			return true
		})
	}
	return messages
}

func payloadTopLevelSystemMessages(payload []byte, root string) [][]string {
	var messages [][]string
	for _, field := range []string{"system", "instructions", "systemInstruction.parts"} {
		path := buildPayloadPath(root, field)
		value := gjson.GetBytes(payload, path)
		if !value.Exists() || value.Type == gjson.Null {
			continue
		}
		if field == "systemInstruction.parts" {
			messages = append(messages, payloadTextPaths(value, path))
			continue
		}
		if value.Type == gjson.String {
			if value.String() != "" {
				messages = append(messages, []string{path})
			}
			continue
		}
		messages = append(messages, payloadTextPaths(value, path))
	}
	return messages
}

func payloadTextPaths(value gjson.Result, path string) []string {
	if !value.Exists() || value.Type == gjson.Null {
		return nil
	}
	if value.Type == gjson.String {
		return []string{path}
	}
	if !value.IsArray() {
		return nil
	}
	paths := make([]string, 0, len(value.Array()))
	value.ForEach(func(index, part gjson.Result) bool {
		text := part.Get("text")
		if text.Type != gjson.String {
			return true
		}
		switch part.Get("type").String() {
		case "", "text", "input_text", "output_text":
			paths = append(paths, path+"."+index.String()+".text")
		}
		return true
	})
	return paths
}

func applyPayloadReplacements(text string, replacements []config.PayloadReplacement) string {
	for _, replacement := range replacements {
		source, target, isRegex, ok := replacement.Resolve()
		if !ok {
			continue
		}
		if !isRegex {
			text = strings.ReplaceAll(text, source, target)
			continue
		}
		compiled, okCompile := cachedPayloadReplacementRegex(source)
		if !okCompile {
			continue
		}
		text = compiled.ReplaceAllString(text, target)
	}
	return text
}

func cachedPayloadReplacementRegex(pattern string) (*regexp.Regexp, bool) {
	if cached, ok := payloadReplacementRegexCache.Load(pattern); ok {
		compiled, okRegex := cached.(*regexp.Regexp)
		return compiled, okRegex
	}
	compiled, errCompile := regexp.Compile(pattern)
	if errCompile != nil {
		return nil, false
	}
	actual, _ := payloadReplacementRegexCache.LoadOrStore(pattern, compiled)
	compiled, ok := actual.(*regexp.Regexp)
	return compiled, ok
}
