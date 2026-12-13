package responses

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAIResponsesToolSearchIDPrefix = "tsc_"

func responsesToolIdentity(st *geminiToResponsesState, rawName string) (name, namespace string, custom, toolSearch bool) {
	var sanitizedNames map[string]string
	if st != nil {
		if identity, ok := st.ToolIdentities[rawName]; ok {
			return identity.Name, identity.Namespace, identity.Custom, identity.ToolSearch
		}
		sanitizedNames = st.SanitizedNameMap
	}
	return util.RestoreSanitizedToolName(sanitizedNames, rawName), "", false, false
}

func responsesToolIsApplyPatch(st *geminiToResponsesState, rawName string) bool {
	if st == nil {
		return false
	}
	identity, ok := st.ToolIdentities[rawName]
	return ok && identity.ApplyPatch
}

func buildResponsesFunctionCallItem(id, callID, name, namespace, arguments, status string) []byte {
	item := []byte(`{"id":"","type":"function_call","status":"","arguments":"","call_id":"","name":""}`)
	item, _ = sjson.SetBytes(item, "id", id)
	item, _ = sjson.SetBytes(item, "status", status)
	item, _ = sjson.SetBytes(item, "arguments", arguments)
	item, _ = sjson.SetBytes(item, "call_id", callID)
	item, _ = sjson.SetBytes(item, "name", name)
	if namespace != "" {
		item, _ = sjson.SetBytes(item, "namespace", namespace)
	}
	return item
}

func buildResponsesCustomToolCallItem(id, callID, name, namespace, input, status string) []byte {
	item := []byte(`{"id":"","type":"custom_tool_call","status":"","input":"","call_id":"","name":""}`)
	item, _ = sjson.SetBytes(item, "id", id)
	item, _ = sjson.SetBytes(item, "status", status)
	item, _ = sjson.SetBytes(item, "input", util.UnwrapResponsesCustomToolInput(input))
	item, _ = sjson.SetBytes(item, "call_id", callID)
	item, _ = sjson.SetBytes(item, "name", name)
	if namespace != "" {
		item, _ = sjson.SetBytes(item, "namespace", namespace)
	}
	return item
}

func buildResponsesToolSearchCallItem(id, callID, arguments, status string) []byte {
	if status == "completed" && (!gjson.Valid(arguments) || !gjson.Parse(arguments).IsObject()) {
		status = "incomplete"
	}
	item := []byte(`{"id":"","type":"tool_search_call","status":"","execution":"client","call_id":"","arguments":{}}`)
	item, _ = sjson.SetBytes(item, "id", id)
	item, _ = sjson.SetBytes(item, "status", status)
	item, _ = sjson.SetBytes(item, "call_id", callID)
	if trimmed := strings.TrimSpace(arguments); gjson.Valid(trimmed) {
		args := gjson.Parse(trimmed)
		if args.IsObject() {
			item, _ = sjson.SetRawBytes(item, "arguments", []byte(args.Raw))
		}
	}
	return item
}

func responsesToolSearchItemID(callID string) string {
	return openAIResponsesToolSearchIDPrefix + callID
}

func responsesGroundingMetadata(root gjson.Result) gjson.Result {
	if grounding := root.Get("candidates.0.groundingMetadata"); grounding.Exists() {
		return grounding
	}
	return root.Get("response.candidates.0.groundingMetadata")
}

func responsesHasValidWebGrounding(grounding gjson.Result) bool {
	if !grounding.Exists() {
		return false
	}
	for _, query := range grounding.Get("webSearchQueries").Array() {
		if strings.TrimSpace(query.String()) != "" {
			return true
		}
	}
	for _, chunk := range grounding.Get("groundingChunks").Array() {
		if strings.TrimSpace(chunk.Get("web.uri").String()) != "" {
			return true
		}
	}
	return false
}

func responsesGroundingQueries(grounding gjson.Result) []string {
	queries := make([]string, 0)
	seen := make(map[string]bool)
	for _, query := range grounding.Get("webSearchQueries").Array() {
		value := strings.TrimSpace(query.String())
		if value != "" && !seen[value] {
			seen[value] = true
			queries = append(queries, value)
		}
	}
	return queries
}

func responsesGroundingSources(grounding gjson.Result) [][]byte {
	sources := make([][]byte, 0)
	seen := make(map[string]bool)
	for _, chunk := range grounding.Get("groundingChunks").Array() {
		uri := strings.TrimSpace(chunk.Get("web.uri").String())
		if uri == "" || seen[uri] {
			continue
		}
		seen[uri] = true
		source := []byte(`{"type":"url","url":""}`)
		source, _ = sjson.SetBytes(source, "url", uri)
		sources = append(sources, source)
	}
	return sources
}

func mergeResponsesGrounding(existing, incoming gjson.Result) gjson.Result {
	if !incoming.Exists() {
		return existing
	}
	if !existing.Exists() {
		return incoming
	}
	merged := []byte(existing.Raw)
	queries := responsesGroundingQueries(existing)
	seenQueries := make(map[string]bool, len(queries))
	for _, query := range queries {
		seenQueries[query] = true
	}
	for _, query := range responsesGroundingQueries(incoming) {
		if !seenQueries[query] {
			seenQueries[query] = true
			queries = append(queries, query)
		}
	}
	if len(queries) > 0 {
		merged, _ = sjson.SetBytes(merged, "webSearchQueries", queries)
	}
	if incoming.Get("groundingChunks").IsArray() {
		merged, _ = sjson.SetRawBytes(merged, "groundingChunks", []byte(incoming.Get("groundingChunks").Raw))
	}
	if incoming.Get("groundingSupports").IsArray() {
		merged, _ = sjson.SetRawBytes(merged, "groundingSupports", []byte(incoming.Get("groundingSupports").Raw))
	}
	return gjson.ParseBytes(merged)
}

func responsesWebSearchQuery(requestJSON []byte) string {
	if len(requestJSON) == 0 {
		return ""
	}
	root := unwrapRequestRoot(gjson.ParseBytes(requestJSON))
	if input := root.Get("input"); input.Type == gjson.String {
		return strings.TrimSpace(input.String())
	}
	items := root.Get("input").Array()
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		role := item.Get("role").String()
		if role != "" && role != "user" {
			continue
		}
		if content := item.Get("content"); content.Type == gjson.String && strings.TrimSpace(content.String()) != "" {
			return strings.TrimSpace(content.String())
		}
		for _, part := range item.Get("content").Array() {
			if text := strings.TrimSpace(part.Get("text").String()); text != "" {
				return text
			}
		}
		if text := strings.TrimSpace(item.Get("text").String()); text != "" {
			return text
		}
	}
	return strings.TrimSpace(root.Get("instructions").String())
}

func responsesRequestUsesWebSearch(requestJSON []byte) bool {
	if len(requestJSON) == 0 || !gjson.ValidBytes(requestJSON) {
		return false
	}
	root := gjson.ParseBytes(requestJSON)
	if translatedTools := root.Get("tools"); translatedTools.IsArray() {
		for _, tool := range translatedTools.Array() {
			if tool.Get("googleSearch").Exists() || isResponsesWebSearchToolType(tool.Get("type").String()) {
				return true
			}
		}
	}
	root = unwrapRequestRoot(root)
	for _, tool := range root.Get("tools").Array() {
		if isResponsesWebSearchToolType(tool.Get("type").String()) {
			return true
		}
	}
	return false
}

func buildResponsesWebSearchCallItem(id, query string, queries []string, sources [][]byte) []byte {
	item := []byte(`{"id":"","type":"web_search_call","status":"completed","action":{"type":"search","query":""}}`)
	item, _ = sjson.SetBytes(item, "id", id)
	item, _ = sjson.SetBytes(item, "action.query", query)
	if len(queries) > 0 {
		item, _ = sjson.SetBytes(item, "action.queries", queries)
	}
	if len(sources) > 0 {
		sourcesJSON := []byte(`[]`)
		for _, source := range sources {
			sourcesJSON, _ = sjson.SetRawBytes(sourcesJSON, "-1", source)
		}
		item, _ = sjson.SetRawBytes(item, "action.sources", sourcesJSON)
	}
	return item
}

func buildResponsesURLCitations(grounding gjson.Result, text string) [][]byte {
	if !grounding.Exists() || text == "" {
		return nil
	}
	chunks := grounding.Get("groundingChunks").Array()
	if len(chunks) == 0 {
		return nil
	}
	citations := make([][]byte, 0)
	seen := make(map[string]bool)
	for _, support := range grounding.Get("groundingSupports").Array() {
		segment := support.Get("segment")
		start := responsesByteOffsetToRuneOffset(text, segment.Get("startIndex").Int())
		end := responsesByteOffsetToRuneOffset(text, segment.Get("endIndex").Int())
		if end <= start {
			continue
		}
		for _, chunkIndex := range support.Get("groundingChunkIndices").Array() {
			idx := int(chunkIndex.Int())
			if idx < 0 || idx >= len(chunks) {
				continue
			}
			web := chunks[idx].Get("web")
			uri := strings.TrimSpace(web.Get("uri").String())
			if uri == "" {
				continue
			}
			key := fmt.Sprintf("%s:%d:%d", uri, start, end)
			if seen[key] {
				continue
			}
			seen[key] = true
			citation := []byte(`{"type":"url_citation","url":"","title":"","start_index":0,"end_index":0}`)
			citation, _ = sjson.SetBytes(citation, "url", uri)
			citation, _ = sjson.SetBytes(citation, "title", web.Get("title").String())
			citation, _ = sjson.SetBytes(citation, "start_index", start)
			citation, _ = sjson.SetBytes(citation, "end_index", end)
			citations = append(citations, citation)
		}
	}
	return citations
}

func responsesByteOffsetToRuneOffset(text string, offset int64) int64 {
	if offset <= 0 {
		return 0
	}
	data := []byte(text)
	if offset >= int64(len(data)) {
		return int64(utf8.RuneCountInString(text))
	}
	return int64(utf8.RuneCount(data[:offset]))
}
