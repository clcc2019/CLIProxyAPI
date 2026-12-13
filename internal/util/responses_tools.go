package util

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// ResponsesToolIdentity describes the client-facing identity behind a Gemini
// function name. Namespace children and client tool_search shims need this
// metadata when a Gemini response is converted back to OpenAI Responses.
type ResponsesToolIdentity struct {
	Name       string
	Namespace  string
	Custom     bool
	ApplyPatch bool
	ToolSearch bool
}

const (
	ResponsesToolSearchType            = "tool_search"
	ResponsesToolSearchExecutionClient = "client"
	ResponsesToolSearchFunctionName    = "tool_search"
	ResponsesClientToolSearchKey       = "\x00client_tool_search"
	ResponsesToolSearchCallType        = "tool_search_call"
	ResponsesToolSearchOutputType      = "tool_search_output"
	ResponsesDiscoveredToolPriority    = 2

	responsesToolSearchDefaultParameters = `{"type":"object","properties":{"query":{"type":"string","description":"Search query for deferred tools."},"limit":{"type":"number","description":"Maximum number of tools to return."}},"required":["query"],"additionalProperties":false}`
	responsesCustomToolParameters        = `{"type":"object","properties":{"input":{"type":"string"}},"required":["input"]}`
)

type responsesToolDescriptor struct {
	name           string
	localName      string
	namespace      string
	toolType       string
	tool           gjson.Result
	sourcePriority int
	direct         bool
	order          int
	clientSearch   bool
}

// QualifyResponsesNamespaceToolName returns the stable flattened name exposed
// to providers that do not have native namespace tool support.
func QualifyResponsesNamespaceToolName(namespaceName, childName string) string {
	childName = strings.TrimSpace(childName)
	namespaceName = strings.TrimSpace(namespaceName)
	if childName == "" || namespaceName == "" || strings.HasPrefix(childName, "mcp__") {
		return childName
	}
	if childName == namespaceName || strings.HasPrefix(childName, namespaceName+"__") {
		return childName
	}
	if strings.HasSuffix(namespaceName, "__") {
		return namespaceName + childName
	}
	return namespaceName + "__" + childName
}

// IsResponsesClientToolSearchDeclaration reports whether a tool declaration
// asks the client, rather than the upstream provider, to execute tool_search.
func IsResponsesClientToolSearchDeclaration(tool gjson.Result) bool {
	return strings.TrimSpace(tool.Get("type").String()) == ResponsesToolSearchType &&
		strings.TrimSpace(tool.Get("execution").String()) == ResponsesToolSearchExecutionClient
}

// IsResponsesClientToolSearchItem reports whether tool_search history belongs
// to the client-executed path. Missing execution is treated as client, matching
// the Responses history emitted by current Codex clients.
func IsResponsesClientToolSearchItem(item gjson.Result) bool {
	execution := strings.TrimSpace(item.Get("execution").String())
	return execution == "" || execution == ResponsesToolSearchExecutionClient
}

func responsesToolName(tool gjson.Result) string {
	if name := strings.TrimSpace(tool.Get("name").String()); name != "" {
		return name
	}
	return strings.TrimSpace(tool.Get("function.name").String())
}

func responsesToolDescription(tool gjson.Result) string {
	if description := tool.Get("description").String(); description != "" {
		return description
	}
	return tool.Get("function.description").String()
}

func responsesToolParameters(tool gjson.Result) gjson.Result {
	for _, path := range []string{
		"parameters",
		"parametersJsonSchema",
		"input_schema",
		"function.parameters",
		"function.parametersJsonSchema",
	} {
		if parameters := tool.Get(path); parameters.Exists() {
			return parameters
		}
	}
	return gjson.Result{}
}

func collectResponsesToolDescriptors(root gjson.Result, includeClientToolSearch bool) []responsesToolDescriptor {
	appendSource := func(descriptors []responsesToolDescriptor, tools gjson.Result, priority int) []responsesToolDescriptor {
		if !tools.IsArray() {
			return descriptors
		}
		tools.ForEach(func(_, tool gjson.Result) bool {
			toolType := strings.TrimSpace(tool.Get("type").String())
			switch toolType {
			case "", "function", "custom":
				name := responsesToolName(tool)
				if name == "" {
					return true
				}
				if toolType == "" {
					toolType = "function"
				}
				descriptors = append(descriptors, responsesToolDescriptor{
					name:           name,
					localName:      name,
					toolType:       toolType,
					tool:           tool,
					sourcePriority: priority,
					direct:         true,
					order:          len(descriptors),
				})
			case "namespace":
				namespaceName := strings.TrimSpace(tool.Get("name").String())
				children := tool.Get("tools")
				if !children.IsArray() {
					children = tool.Get("children")
				}
				children.ForEach(func(_, child gjson.Result) bool {
					childName := responsesToolName(child)
					if childName == "" {
						return true
					}
					childType := strings.TrimSpace(child.Get("type").String())
					if childType == "" {
						childType = "function"
					}
					if childType != "function" && childType != "custom" {
						return true
					}
					descriptors = append(descriptors, responsesToolDescriptor{
						name:           QualifyResponsesNamespaceToolName(namespaceName, childName),
						localName:      childName,
						namespace:      namespaceName,
						toolType:       childType,
						tool:           child,
						sourcePriority: priority,
						order:          len(descriptors),
					})
					return true
				})
			case ResponsesToolSearchType:
				if includeClientToolSearch && priority < ResponsesDiscoveredToolPriority && IsResponsesClientToolSearchDeclaration(tool) {
					descriptors = append(descriptors, responsesToolDescriptor{
						name:           ResponsesToolSearchFunctionName,
						localName:      ResponsesToolSearchFunctionName,
						toolType:       ResponsesToolSearchType,
						tool:           tool,
						sourcePriority: priority,
						direct:         true,
						order:          len(descriptors),
						clientSearch:   true,
					})
				}
			}
			return true
		})
		return descriptors
	}

	descriptors := appendSource(nil, root.Get("tools"), 0)
	if input := root.Get("input"); input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			switch item.Get("type").String() {
			case "additional_tools":
				descriptors = appendSource(descriptors, item.Get("tools"), 1)
			case ResponsesToolSearchOutputType:
				if includeClientToolSearch && IsResponsesClientToolSearchItem(item) {
					descriptors = appendSource(descriptors, item.Get("tools"), ResponsesDiscoveredToolPriority)
				}
			}
			return true
		})
	}

	hasClientSearch := false
	for _, descriptor := range descriptors {
		if descriptor.clientSearch {
			hasClientSearch = true
			break
		}
	}
	if !hasClientSearch {
		return descriptors
	}

	kept := make([]responsesToolDescriptor, 0, len(descriptors))
	for _, descriptor := range descriptors {
		if !descriptor.clientSearch && descriptor.sourcePriority != ResponsesDiscoveredToolPriority && descriptor.tool.Get("defer_loading").Bool() {
			continue
		}
		descriptor.order = len(kept)
		kept = append(kept, descriptor)
	}
	return kept
}

func sanitizedResponsesToolNames(names []string) map[string]string {
	unique := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "" {
			unique[name] = struct{}{}
		}
	}
	sortedNames := make([]string, 0, len(unique))
	for name := range unique {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	out := make(map[string]string, len(sortedNames))
	used := make(map[string]string, len(sortedNames))
	for _, name := range sortedNames {
		base := SanitizeFunctionName(name)
		mapped := base
		if _, exists := used[base]; exists {
			mapped = disambiguateResponsesToolName(base, name, used)
		}
		used[mapped] = name
		out[name] = mapped
	}
	return out
}

func disambiguateResponsesToolName(base, original string, used map[string]string) string {
	for attempt := 0; ; attempt++ {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", original, attempt)))
		suffix := "_" + hex.EncodeToString(digest[:6])
		prefix := base
		if maxPrefix := 64 - len(suffix); len(prefix) > maxPrefix {
			prefix = prefix[:maxPrefix]
		}
		candidate := prefix + suffix
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

// BuildGeminiFunctionDeclarations builds Gemini function declarations and the
// bidirectional identity maps for all Responses tools that can be represented
// as Gemini functions.
func BuildGeminiFunctionDeclarations(root gjson.Result) ([][]byte, map[string]string, map[string]ResponsesToolIdentity) {
	descriptors := collectResponsesToolDescriptors(root, true)
	if len(descriptors) == 0 {
		return nil, nil, nil
	}

	hasClientSearch := false
	userOwnsToolSearch := false
	names := make([]string, 0, len(descriptors))
	for _, descriptor := range descriptors {
		if descriptor.clientSearch {
			hasClientSearch = true
			continue
		}
		if descriptor.name == ResponsesToolSearchFunctionName {
			userOwnsToolSearch = true
		}
		names = append(names, descriptor.name)
	}
	sanitized := sanitizedResponsesToolNames(names)
	usedGeminiNames := make(map[string]string, len(sanitized)+1)
	for original, mapped := range sanitized {
		usedGeminiNames[mapped] = original
	}

	clientSearchGeminiName := ""
	if hasClientSearch {
		if userOwnsToolSearch {
			clientSearchGeminiName = disambiguateResponsesToolName(ResponsesToolSearchFunctionName, ResponsesClientToolSearchKey, usedGeminiNames)
		} else if original, taken := usedGeminiNames[ResponsesToolSearchFunctionName]; taken && original != ResponsesToolSearchFunctionName {
			usedGeminiNames[ResponsesToolSearchFunctionName] = ResponsesClientToolSearchKey
			remapped := disambiguateResponsesToolName(ResponsesToolSearchFunctionName, original, usedGeminiNames)
			sanitized[original] = remapped
			usedGeminiNames[remapped] = original
			clientSearchGeminiName = ResponsesToolSearchFunctionName
		} else {
			clientSearchGeminiName = ResponsesToolSearchFunctionName
		}
		usedGeminiNames[clientSearchGeminiName] = ResponsesClientToolSearchKey
	}

	forwardMap := make(map[string]string, len(descriptors)*2+2)
	reverseMap := make(map[string]ResponsesToolIdentity, len(descriptors)*2+2)
	if clientSearchGeminiName != "" {
		forwardMap[ResponsesClientToolSearchKey] = clientSearchGeminiName
		forwardMap[ResponsesToolSearchFunctionName] = clientSearchGeminiName
		reverseMap[clientSearchGeminiName] = ResponsesToolIdentity{Name: ResponsesToolSearchFunctionName, ToolSearch: true}
	}

	declarations := make([][]byte, 0, len(descriptors))
	for _, descriptor := range descriptors {
		geminiName := clientSearchGeminiName
		if !descriptor.clientSearch {
			geminiName = sanitized[descriptor.name]
			if geminiName == "" {
				geminiName = SanitizeFunctionName(descriptor.name)
			}
			forwardMap[descriptor.name] = geminiName
		}
		forwardMap[geminiName] = geminiName
		reverseMap[geminiName] = ResponsesToolIdentity{
			Name:       descriptor.localName,
			Namespace:  descriptor.namespace,
			Custom:     descriptor.toolType == "custom",
			ApplyPatch: responsesToolIsApplyPatch(descriptor),
			ToolSearch: descriptor.clientSearch,
		}
		if !descriptor.clientSearch && descriptor.name != geminiName {
			reverseMap[descriptor.name] = reverseMap[geminiName]
		}

		declaration := []byte(`{"name":"","description":"","parametersJsonSchema":{}}`)
		declaration, _ = sjson.SetBytes(declaration, "name", geminiName)
		if description := responsesToolDescription(descriptor.tool); description != "" {
			declaration, _ = sjson.SetBytes(declaration, "description", description)
		}
		switch {
		case descriptor.clientSearch:
			declaration, _ = sjson.SetRawBytes(declaration, "parametersJsonSchema", toolSearchParameters(descriptor.tool))
		case descriptor.toolType == "custom":
			declaration, _ = sjson.SetRawBytes(declaration, "parametersJsonSchema", []byte(responsesCustomToolParameters))
		default:
			if parameters := responsesToolParameters(descriptor.tool); parameters.Exists() {
				declaration, _ = sjson.SetRawBytes(declaration, "parametersJsonSchema", []byte(CleanJSONSchemaForGeminiJSONSchema(parameters.Raw)))
			}
		}
		declarations = append(declarations, declaration)
	}

	for _, descriptor := range descriptors {
		if descriptor.clientSearch || descriptor.localName == "" || descriptor.localName == descriptor.name {
			continue
		}
		if _, exists := forwardMap[descriptor.localName]; !exists {
			forwardMap[descriptor.localName] = forwardMap[descriptor.name]
		}
	}
	return declarations, forwardMap, reverseMap
}

func responsesToolIsApplyPatch(descriptor responsesToolDescriptor) bool {
	if descriptor.clientSearch || !strings.EqualFold(strings.TrimSpace(descriptor.localName), "apply_patch") {
		return false
	}
	if descriptor.toolType == "custom" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(descriptor.tool.Get("format.type").String()), "grammar")
}

func toolSearchParameters(tool gjson.Result) []byte {
	if parameters := responsesToolParameters(tool); parameters.IsObject() {
		cleaned := CleanJSONSchemaForGeminiJSONSchema(parameters.Raw)
		if gjson.Valid(cleaned) && gjson.Parse(cleaned).IsObject() {
			return []byte(cleaned)
		}
	}
	return []byte(responsesToolSearchDefaultParameters)
}

// ResponsesToolReverseIdentityMap returns the Gemini-name to Responses identity
// map for a request. It accepts both a raw Responses request and request-wrapped
// payloads.
func ResponsesToolReverseIdentityMap(rawJSON []byte) map[string]ResponsesToolIdentity {
	if len(rawJSON) == 0 || !gjson.ValidBytes(rawJSON) {
		return nil
	}
	root := gjson.ParseBytes(rawJSON)
	if request := root.Get("request"); request.Exists() && (request.Get("model").Exists() || request.Get("input").Exists() || request.Get("tools").Exists()) {
		root = request
	}
	_, _, reverseMap := BuildGeminiFunctionDeclarations(root)
	return reverseMap
}

// MapResponsesToolName returns the Gemini-facing function name for a client tool.
func MapResponsesToolName(forwardMap map[string]string, name string) string {
	if mapped := forwardMap[name]; mapped != "" {
		return mapped
	}
	return SanitizeFunctionName(name)
}

// MapResponsesClientToolSearchName returns the function shim name for client
// tool_search, disambiguated from user-declared tools when necessary.
func MapResponsesClientToolSearchName(forwardMap map[string]string) string {
	if mapped := forwardMap[ResponsesClientToolSearchKey]; mapped != "" {
		return mapped
	}
	return ResponsesToolSearchFunctionName
}

// ConvertResponsesToolChoiceToGemini translates Responses tool_choice values to
// Gemini functionCallingConfig.
func ConvertResponsesToolChoiceToGemini(toolChoice gjson.Result, forwardMap map[string]string) ([]byte, bool) {
	if !toolChoice.Exists() {
		return nil, false
	}
	mode := ""
	var allowedNames []string
	if toolChoice.Type == gjson.String {
		switch strings.ToLower(strings.TrimSpace(toolChoice.String())) {
		case "none":
			mode = "NONE"
		case "auto":
			mode = "AUTO"
		case "required", "any":
			mode = "ANY"
		}
	} else if toolChoice.IsObject() {
		toolType := strings.ToLower(strings.TrimSpace(toolChoice.Get("type").String()))
		switch toolType {
		case "none":
			mode = "NONE"
		case "auto":
			mode = "AUTO"
		case "required", "any":
			mode = "ANY"
		case ResponsesToolSearchType:
			mode = "ANY"
			allowedNames = append(allowedNames, MapResponsesClientToolSearchName(forwardMap))
		case "function", "custom", "tool", "":
			mode = "ANY"
			name := strings.TrimSpace(toolChoice.Get("name").String())
			if name == "" {
				name = strings.TrimSpace(toolChoice.Get("function.name").String())
			}
			if name == "" {
				name = strings.TrimSpace(toolChoice.Get("custom.name").String())
			}
			namespace := strings.TrimSpace(toolChoice.Get("namespace").String())
			if namespace == "" {
				namespace = strings.TrimSpace(toolChoice.Get("function.namespace").String())
			}
			if namespace == "" {
				namespace = strings.TrimSpace(toolChoice.Get("custom.namespace").String())
			}
			name = QualifyResponsesNamespaceToolName(namespace, name)
			if name != "" {
				allowedNames = append(allowedNames, MapResponsesToolName(forwardMap, name))
			}
		}
	}
	if mode == "" {
		return nil, false
	}
	config := []byte(`{"mode":""}`)
	config, _ = sjson.SetBytes(config, "mode", mode)
	if len(allowedNames) > 0 {
		config, _ = sjson.SetBytes(config, "allowedFunctionNames", allowedNames)
	}
	return config, true
}

// UnwrapResponsesCustomToolInput extracts custom tool input from the function
// shim's arguments JSON or returns the original plain string.
func UnwrapResponsesCustomToolInput(arguments string) string {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" || arguments == "{}" {
		return ""
	}
	if gjson.Valid(arguments) {
		parsed := gjson.Parse(arguments)
		if input := parsed.Get("input"); input.Exists() {
			if input.Type == gjson.String {
				return input.String()
			}
			return input.Raw
		}
		if parsed.Type == gjson.String {
			return parsed.String()
		}
	}
	return arguments
}
