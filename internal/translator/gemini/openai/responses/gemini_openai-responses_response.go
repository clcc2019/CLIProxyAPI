package responses

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	translatorcommon "github.com/router-for-me/CLIProxyAPI/v7/internal/translator/common"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type geminiToResponsesState struct {
	Seq        int
	ResponseID string
	CreatedAt  int64
	Started    bool

	// message aggregation
	MsgOpened    bool
	MsgClosed    bool
	MsgIndex     int
	CurrentMsgID string
	ItemTextBuf  strings.Builder

	// reasoning aggregation
	ReasoningOpened bool
	ReasoningIndex  int
	ReasoningItemID string
	ReasoningEnc    string
	ReasoningBuf    strings.Builder
	ReasoningClosed bool

	// function call aggregation (keyed by output_index)
	NextIndex              int
	FuncArgsBuf            map[int]*strings.Builder
	FuncNames              map[int]string
	FuncCallIDs            map[int]string
	FuncDone               map[int]bool
	FuncNamespaces         map[int]string
	FuncCustom             map[int]bool
	FuncToolSearch         map[int]bool
	FuncApplyPatch         map[int]bool
	FuncSignatures         map[int]string
	ToolIdentities         map[string]util.ResponsesToolIdentity
	CarrierItems           map[int][]byte
	CompletedMessages      map[int]geminiResponsesCompletedMessage
	ActivePartialTool      *geminiPartialToolCall
	PartialToolInterrupted bool
	SanitizedNameMap       map[string]string
	Images                 map[int]geminiResponsesImage
	LastImageHashes        map[int][32]byte

	WebSearchOpened     bool
	WebSearchDone       bool
	WebSearchIndex      int
	WebSearchItemID     string
	WebSearchQuery      string
	WebSearchQueries    []string
	WebSearchSources    [][]byte
	WebSearchGrounding  gjson.Result
	CitationAnnotations [][]byte
	WebSearchRequest    bool
	WebSearchBuffered   []string
	MessageSignatures   []string
	Failed              bool
	ToolErr             error
}

type geminiResponsesImage struct {
	ID           string
	OutputFormat string
	Result       string
}

type geminiResponsesCompletedMessage struct {
	ID          string
	Index       int
	Text        string
	Annotations [][]byte
}

type geminiPartialToolCall struct {
	Index        int
	CallID       string
	Name         string
	Namespace    string
	Custom       bool
	ToolSearch   bool
	ApplyPatch   bool
	Signature    string
	Fragments    []string
	FallbackArgs string
}

func (st *geminiToResponsesState) SetToolInputError(err error) {
	if st != nil && st.ToolErr == nil {
		st.ToolErr = err
	}
}

func (st *geminiToResponsesState) ToolInputError() error {
	if st == nil {
		return nil
	}
	return st.ToolErr
}

// responseIDCounter provides a process-wide unique counter for synthesized response identifiers.
var responseIDCounter uint64

// funcCallIDCounter provides a process-wide unique counter for function call identifiers.
var funcCallIDCounter uint64

func pickRequestJSON(originalRequestRawJSON, requestRawJSON []byte) []byte {
	if len(originalRequestRawJSON) > 0 && gjson.ValidBytes(originalRequestRawJSON) {
		return originalRequestRawJSON
	}
	if len(requestRawJSON) > 0 && gjson.ValidBytes(requestRawJSON) {
		return requestRawJSON
	}
	return nil
}

func unwrapRequestRoot(root gjson.Result) gjson.Result {
	req := root.Get("request")
	if !req.Exists() {
		return root
	}
	if req.Get("model").Exists() || req.Get("input").Exists() || req.Get("instructions").Exists() {
		return req
	}
	return root
}

func unwrapGeminiResponseRoot(root gjson.Result) gjson.Result {
	resp := root.Get("response")
	if !resp.Exists() {
		return root
	}
	// Vertex-style Gemini responses wrap the actual payload in a "response" object.
	if resp.Get("candidates").Exists() || resp.Get("responseId").Exists() || resp.Get("usageMetadata").Exists() {
		return resp
	}
	return root
}

func emitEvent(event string, payload []byte) []byte {
	return translatorcommon.SSEEventData(event, payload)
}

func geminiResponsesImageFormat(mimeType string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/jpeg", "image/jpg", "jpeg", "jpg":
		return "jpeg", true
	case "image/webp", "webp":
		return "webp", true
	case "image/gif", "gif":
		return "gif", true
	case "image/png", "png", "":
		return "png", true
	default:
		return "", false
	}
}

// ConvertGeminiResponseToOpenAIResponses converts Gemini SSE chunks into OpenAI Responses SSE events.
func ConvertGeminiResponseToOpenAIResponses(_ context.Context, modelName string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) [][]byte {
	if *param == nil {
		*param = &geminiToResponsesState{
			FuncArgsBuf:       make(map[int]*strings.Builder),
			FuncNames:         make(map[int]string),
			FuncCallIDs:       make(map[int]string),
			FuncDone:          make(map[int]bool),
			FuncNamespaces:    make(map[int]string),
			FuncCustom:        make(map[int]bool),
			FuncToolSearch:    make(map[int]bool),
			FuncApplyPatch:    make(map[int]bool),
			FuncSignatures:    make(map[int]string),
			ToolIdentities:    util.ResponsesToolReverseIdentityMap(pickRequestJSON(originalRequestRawJSON, requestRawJSON)),
			CarrierItems:      make(map[int][]byte),
			CompletedMessages: make(map[int]geminiResponsesCompletedMessage),
			SanitizedNameMap:  util.SanitizedToolNameMap(originalRequestRawJSON),
			Images:            make(map[int]geminiResponsesImage),
			LastImageHashes:   make(map[int][32]byte),
			WebSearchRequest:  responsesRequestUsesWebSearch(pickRequestJSON(originalRequestRawJSON, requestRawJSON)),
		}
	}
	st := (*param).(*geminiToResponsesState)
	if st.FuncArgsBuf == nil {
		st.FuncArgsBuf = make(map[int]*strings.Builder)
	}
	if st.FuncNames == nil {
		st.FuncNames = make(map[int]string)
	}
	if st.FuncCallIDs == nil {
		st.FuncCallIDs = make(map[int]string)
	}
	if st.FuncDone == nil {
		st.FuncDone = make(map[int]bool)
	}
	if st.FuncNamespaces == nil {
		st.FuncNamespaces = make(map[int]string)
	}
	if st.FuncCustom == nil {
		st.FuncCustom = make(map[int]bool)
	}
	if st.FuncToolSearch == nil {
		st.FuncToolSearch = make(map[int]bool)
	}
	if st.FuncApplyPatch == nil {
		st.FuncApplyPatch = make(map[int]bool)
	}
	if st.FuncSignatures == nil {
		st.FuncSignatures = make(map[int]string)
	}
	if st.CarrierItems == nil {
		st.CarrierItems = make(map[int][]byte)
	}
	if st.CompletedMessages == nil {
		st.CompletedMessages = make(map[int]geminiResponsesCompletedMessage)
	}
	if st.ToolIdentities == nil {
		st.ToolIdentities = util.ResponsesToolReverseIdentityMap(pickRequestJSON(originalRequestRawJSON, requestRawJSON))
	}
	if st.SanitizedNameMap == nil {
		st.SanitizedNameMap = util.SanitizedToolNameMap(originalRequestRawJSON)
	}
	if st.Images == nil {
		st.Images = make(map[int]geminiResponsesImage)
	}
	if st.LastImageHashes == nil {
		st.LastImageHashes = make(map[int][32]byte)
	}
	if !st.WebSearchRequest {
		st.WebSearchRequest = responsesRequestUsesWebSearch(pickRequestJSON(originalRequestRawJSON, requestRawJSON))
	}

	if bytes.HasPrefix(rawJSON, []byte("data:")) {
		rawJSON = bytes.TrimSpace(rawJSON[5:])
	}

	rawJSON = bytes.TrimSpace(rawJSON)
	if len(rawJSON) == 0 {
		return [][]byte{}
	}
	if bytes.Equal(rawJSON, []byte("[DONE]")) {
		if st.Failed || len(st.WebSearchBuffered) == 0 {
			return [][]byte{}
		}
		rawJSON = []byte(`{"candidates":[{"finishReason":"STOP"}]}`)
	}

	root := gjson.ParseBytes(rawJSON)
	if !root.Exists() {
		return [][]byte{}
	}
	root = unwrapGeminiResponseRoot(root)

	reqJSON := pickRequestJSON(originalRequestRawJSON, requestRawJSON)
	var out [][]byte
	nextSeq := func() int { st.Seq++; return st.Seq }

	// Helper to finalize reasoning summary events in correct order.
	// It emits response.reasoning_summary_text.done followed by
	// response.reasoning_summary_part.done exactly once.
	finalizeReasoning := func() {
		if !st.ReasoningOpened || st.ReasoningClosed {
			return
		}
		full := st.ReasoningBuf.String()
		textDone := []byte(`{"type":"response.reasoning_summary_text.done","sequence_number":0,"item_id":"","output_index":0,"summary_index":0,"text":""}`)
		textDone, _ = sjson.SetBytes(textDone, "sequence_number", nextSeq())
		textDone, _ = sjson.SetBytes(textDone, "item_id", st.ReasoningItemID)
		textDone, _ = sjson.SetBytes(textDone, "output_index", st.ReasoningIndex)
		textDone, _ = sjson.SetBytes(textDone, "text", full)
		out = append(out, emitEvent("response.reasoning_summary_text.done", textDone))

		partDone := []byte(`{"type":"response.reasoning_summary_part.done","sequence_number":0,"item_id":"","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`)
		partDone, _ = sjson.SetBytes(partDone, "sequence_number", nextSeq())
		partDone, _ = sjson.SetBytes(partDone, "item_id", st.ReasoningItemID)
		partDone, _ = sjson.SetBytes(partDone, "output_index", st.ReasoningIndex)
		partDone, _ = sjson.SetBytes(partDone, "part.text", full)
		out = append(out, emitEvent("response.reasoning_summary_part.done", partDone))

		itemDone := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{"id":"","type":"reasoning","encrypted_content":"","summary":[{"type":"summary_text","text":""}]}}`)
		itemDone, _ = sjson.SetBytes(itemDone, "sequence_number", nextSeq())
		itemDone, _ = sjson.SetBytes(itemDone, "item.id", st.ReasoningItemID)
		itemDone, _ = sjson.SetBytes(itemDone, "output_index", st.ReasoningIndex)
		itemDone, _ = sjson.SetBytes(itemDone, "item.encrypted_content", st.ReasoningEnc)
		itemDone, _ = sjson.SetBytes(itemDone, "item.summary.0.text", full)
		out = append(out, emitEvent("response.output_item.done", itemDone))

		st.ReasoningClosed = true
	}

	openWebSearch := func() {
		if st.WebSearchOpened {
			return
		}
		finalizeReasoning()
		st.WebSearchOpened = true
		st.WebSearchIndex = st.NextIndex
		st.NextIndex++
		st.WebSearchItemID = fmt.Sprintf("ws_%s", strings.TrimPrefix(st.ResponseID, "resp_"))
		if st.WebSearchQuery == "" && len(st.WebSearchQueries) > 0 {
			st.WebSearchQuery = st.WebSearchQueries[0]
		}
		if st.WebSearchQuery == "" && len(reqJSON) > 0 {
			st.WebSearchQuery = responsesWebSearchQuery(reqJSON)
		}
		added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"id":"","type":"web_search_call","status":"in_progress","action":{"type":"search","query":""}}}`)
		added, _ = sjson.SetBytes(added, "sequence_number", nextSeq())
		added, _ = sjson.SetBytes(added, "output_index", st.WebSearchIndex)
		added, _ = sjson.SetBytes(added, "item.id", st.WebSearchItemID)
		added, _ = sjson.SetBytes(added, "item.action.query", st.WebSearchQuery)
		out = append(out, emitEvent("response.output_item.added", added))

		searching := []byte(`{"type":"response.web_search_call.searching","sequence_number":0,"output_index":0,"item_id":""}`)
		searching, _ = sjson.SetBytes(searching, "sequence_number", nextSeq())
		searching, _ = sjson.SetBytes(searching, "output_index", st.WebSearchIndex)
		searching, _ = sjson.SetBytes(searching, "item_id", st.WebSearchItemID)
		out = append(out, emitEvent("response.web_search_call.searching", searching))
	}

	finalizeWebSearch := func() {
		if !st.WebSearchOpened || st.WebSearchDone {
			return
		}
		completed := []byte(`{"type":"response.web_search_call.completed","sequence_number":0,"output_index":0,"item_id":""}`)
		completed, _ = sjson.SetBytes(completed, "sequence_number", nextSeq())
		completed, _ = sjson.SetBytes(completed, "output_index", st.WebSearchIndex)
		completed, _ = sjson.SetBytes(completed, "item_id", st.WebSearchItemID)
		out = append(out, emitEvent("response.web_search_call.completed", completed))

		item := buildResponsesWebSearchCallItem(st.WebSearchItemID, st.WebSearchQuery, st.WebSearchQueries, st.WebSearchSources)
		done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{}}`)
		done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
		done, _ = sjson.SetBytes(done, "output_index", st.WebSearchIndex)
		done, _ = sjson.SetRawBytes(done, "item", item)
		out = append(out, emitEvent("response.output_item.done", done))
		st.WebSearchDone = true
	}

	emitSignatureCarrier := func(signature, target string) {
		signature = compatibleGeminiResponsesSignature(signature, target)
		if signature == "" {
			return
		}
		idx := st.NextIndex
		itemID := fmt.Sprintf("rs_%s_sig_%d", strings.TrimPrefix(st.ResponseID, "resp_"), idx)
		item := buildGeminiResponsesSignatureCarrier(itemID, signature, geminiResponsesCarrierPrevious, target)
		if len(item) == 0 {
			return
		}
		st.NextIndex++
		st.CarrierItems[idx] = item
		added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{}}`)
		added, _ = sjson.SetBytes(added, "sequence_number", nextSeq())
		added, _ = sjson.SetBytes(added, "output_index", idx)
		added, _ = sjson.SetRawBytes(added, "item", item)
		out = append(out, emitEvent("response.output_item.added", added))
		done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{}}`)
		done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
		done, _ = sjson.SetBytes(done, "output_index", idx)
		done, _ = sjson.SetRawBytes(done, "item", item)
		out = append(out, emitEvent("response.output_item.done", done))
	}

	// Helper to finalize the assistant message in correct order.
	// It emits response.output_text.done, response.content_part.done,
	// and response.output_item.done exactly once.
	finalizeMessage := func() {
		if !st.MsgOpened || st.MsgClosed {
			return
		}
		fullText := st.ItemTextBuf.String()
		st.CitationAnnotations = buildResponsesURLCitations(st.WebSearchGrounding, fullText)
		annotations := []byte(`[]`)
		for _, citation := range st.CitationAnnotations {
			annotations, _ = sjson.SetRawBytes(annotations, "-1", citation)
		}
		done := []byte(`{"type":"response.output_text.done","sequence_number":0,"item_id":"","output_index":0,"content_index":0,"text":"","logprobs":[]}`)
		done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
		done, _ = sjson.SetBytes(done, "item_id", st.CurrentMsgID)
		done, _ = sjson.SetBytes(done, "output_index", st.MsgIndex)
		done, _ = sjson.SetBytes(done, "text", fullText)
		out = append(out, emitEvent("response.output_text.done", done))
		partDone := []byte(`{"type":"response.content_part.done","sequence_number":0,"item_id":"","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`)
		partDone, _ = sjson.SetBytes(partDone, "sequence_number", nextSeq())
		partDone, _ = sjson.SetBytes(partDone, "item_id", st.CurrentMsgID)
		partDone, _ = sjson.SetBytes(partDone, "output_index", st.MsgIndex)
		partDone, _ = sjson.SetBytes(partDone, "part.text", fullText)
		partDone, _ = sjson.SetRawBytes(partDone, "part.annotations", annotations)
		out = append(out, emitEvent("response.content_part.done", partDone))
		final := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{"id":"","type":"message","status":"completed","content":[{"type":"output_text","text":""}],"role":"assistant"}}`)
		final, _ = sjson.SetBytes(final, "sequence_number", nextSeq())
		final, _ = sjson.SetBytes(final, "output_index", st.MsgIndex)
		final, _ = sjson.SetBytes(final, "item.id", st.CurrentMsgID)
		final, _ = sjson.SetBytes(final, "item.content.0.text", fullText)
		final, _ = sjson.SetRawBytes(final, "item.content.0.annotations", annotations)
		out = append(out, emitEvent("response.output_item.done", final))

		signatures := st.MessageSignatures
		st.MessageSignatures = nil
		for _, signature := range signatures {
			emitSignatureCarrier(signature, geminiResponsesCarrierText)
		}

		st.CompletedMessages[st.MsgIndex] = geminiResponsesCompletedMessage{
			ID:          st.CurrentMsgID,
			Index:       st.MsgIndex,
			Text:        fullText,
			Annotations: append([][]byte(nil), st.CitationAnnotations...),
		}

		st.MsgClosed = true
	}

	emitTextDelta := func(text string) {
		if text == "" {
			return
		}
		finalizeReasoning()
		if st.MsgClosed {
			st.MsgOpened = false
			st.MsgClosed = false
			st.MsgIndex = 0
			st.CurrentMsgID = ""
			st.ItemTextBuf.Reset()
			st.CitationAnnotations = nil
		}
		if !st.MsgOpened {
			st.MsgOpened = true
			st.MsgIndex = st.NextIndex
			st.NextIndex++
			st.CurrentMsgID = fmt.Sprintf("msg_%s_%d", st.ResponseID, st.MsgIndex)
			item := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"id":"","type":"message","status":"in_progress","content":[],"role":"assistant"}}`)
			item, _ = sjson.SetBytes(item, "sequence_number", nextSeq())
			item, _ = sjson.SetBytes(item, "output_index", st.MsgIndex)
			item, _ = sjson.SetBytes(item, "item.id", st.CurrentMsgID)
			out = append(out, emitEvent("response.output_item.added", item))
			partAdded := []byte(`{"type":"response.content_part.added","sequence_number":0,"item_id":"","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`)
			partAdded, _ = sjson.SetBytes(partAdded, "sequence_number", nextSeq())
			partAdded, _ = sjson.SetBytes(partAdded, "item_id", st.CurrentMsgID)
			partAdded, _ = sjson.SetBytes(partAdded, "output_index", st.MsgIndex)
			out = append(out, emitEvent("response.content_part.added", partAdded))
			st.ItemTextBuf.Reset()
		}
		st.ItemTextBuf.WriteString(text)
		msg := []byte(`{"type":"response.output_text.delta","sequence_number":0,"item_id":"","output_index":0,"content_index":0,"delta":"","logprobs":[]}`)
		msg, _ = sjson.SetBytes(msg, "sequence_number", nextSeq())
		msg, _ = sjson.SetBytes(msg, "item_id", st.CurrentMsgID)
		msg, _ = sjson.SetBytes(msg, "output_index", st.MsgIndex)
		msg, _ = sjson.SetBytes(msg, "delta", text)
		out = append(out, emitEvent("response.output_text.delta", msg))
	}
	flushBufferedText := func() {
		if len(st.WebSearchBuffered) == 0 {
			return
		}
		for _, delta := range st.WebSearchBuffered {
			emitTextDelta(delta)
		}
		st.WebSearchBuffered = nil
	}

	callItemID := func(idx int) string {
		callID := st.FuncCallIDs[idx]
		switch {
		case st.FuncToolSearch[idx]:
			return responsesToolSearchItemID(callID)
		case st.FuncCustom[idx]:
			return "ctc_" + callID
		default:
			return "fc_" + callID
		}
	}
	callArguments := func(idx int) string {
		if buffer := st.FuncArgsBuf[idx]; buffer != nil && buffer.Len() > 0 {
			return buffer.String()
		}
		return "{}"
	}
	emitCallAdded := func(idx int) {
		callID := st.FuncCallIDs[idx]
		itemID := callItemID(idx)
		var item []byte
		switch {
		case st.FuncToolSearch[idx]:
			item = buildResponsesToolSearchCallItem(itemID, callID, callArguments(idx), "in_progress")
		case st.FuncCustom[idx]:
			item = buildResponsesCustomToolCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], "", "in_progress")
		default:
			item = buildResponsesFunctionCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], "", "in_progress")
		}
		added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{}}`)
		added, _ = sjson.SetBytes(added, "sequence_number", nextSeq())
		added, _ = sjson.SetBytes(added, "output_index", idx)
		added, _ = sjson.SetRawBytes(added, "item", item)
		out = append(out, emitEvent("response.output_item.added", added))
	}
	emitCallDone := func(idx int) {
		if st.FuncDone[idx] {
			return
		}
		callID := st.FuncCallIDs[idx]
		args := callArguments(idx)
		itemID := callItemID(idx)
		if st.FuncToolSearch[idx] {
			item := buildResponsesToolSearchCallItem(itemID, callID, args, "completed")
			done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{}}`)
			done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
			done, _ = sjson.SetBytes(done, "output_index", idx)
			done, _ = sjson.SetRawBytes(done, "item", item)
			out = append(out, emitEvent("response.output_item.done", done))
			if signature := st.FuncSignatures[idx]; signature != "" {
				emitSignatureCarrier(signature, geminiResponsesCarrierFunction)
			}
			st.FuncDone[idx] = true
			return
		}
		if st.FuncCustom[idx] {
			input := util.UnwrapResponsesCustomToolInput(args)
			if input != "" {
				delta := []byte(`{"type":"response.custom_tool_call_input.delta","sequence_number":0,"item_id":"","call_id":"","output_index":0,"delta":""}`)
				delta, _ = sjson.SetBytes(delta, "sequence_number", nextSeq())
				delta, _ = sjson.SetBytes(delta, "item_id", itemID)
				delta, _ = sjson.SetBytes(delta, "call_id", callID)
				delta, _ = sjson.SetBytes(delta, "output_index", idx)
				delta, _ = sjson.SetBytes(delta, "delta", input)
				out = append(out, emitEvent("response.custom_tool_call_input.delta", delta))
			}
			inputDone := []byte(`{"type":"response.custom_tool_call_input.done","sequence_number":0,"item_id":"","call_id":"","output_index":0,"input":""}`)
			inputDone, _ = sjson.SetBytes(inputDone, "sequence_number", nextSeq())
			inputDone, _ = sjson.SetBytes(inputDone, "item_id", itemID)
			inputDone, _ = sjson.SetBytes(inputDone, "call_id", callID)
			inputDone, _ = sjson.SetBytes(inputDone, "output_index", idx)
			inputDone, _ = sjson.SetBytes(inputDone, "input", input)
			out = append(out, emitEvent("response.custom_tool_call_input.done", inputDone))
			item := buildResponsesCustomToolCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], args, "completed")
			done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{}}`)
			done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
			done, _ = sjson.SetBytes(done, "output_index", idx)
			done, _ = sjson.SetRawBytes(done, "item", item)
			out = append(out, emitEvent("response.output_item.done", done))
			if signature := st.FuncSignatures[idx]; signature != "" {
				emitSignatureCarrier(signature, geminiResponsesCarrierFunction)
			}
			st.FuncDone[idx] = true
			return
		}

		if args != "" {
			delta := []byte(`{"type":"response.function_call_arguments.delta","sequence_number":0,"item_id":"","output_index":0,"delta":""}`)
			delta, _ = sjson.SetBytes(delta, "sequence_number", nextSeq())
			delta, _ = sjson.SetBytes(delta, "item_id", itemID)
			delta, _ = sjson.SetBytes(delta, "output_index", idx)
			delta, _ = sjson.SetBytes(delta, "delta", args)
			out = append(out, emitEvent("response.function_call_arguments.delta", delta))
		}
		argsDone := []byte(`{"type":"response.function_call_arguments.done","sequence_number":0,"item_id":"","output_index":0,"arguments":""}`)
		argsDone, _ = sjson.SetBytes(argsDone, "sequence_number", nextSeq())
		argsDone, _ = sjson.SetBytes(argsDone, "item_id", itemID)
		argsDone, _ = sjson.SetBytes(argsDone, "output_index", idx)
		argsDone, _ = sjson.SetBytes(argsDone, "arguments", args)
		out = append(out, emitEvent("response.function_call_arguments.done", argsDone))

		item := buildResponsesFunctionCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], args, "completed")
		done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{}}`)
		done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
		done, _ = sjson.SetBytes(done, "output_index", idx)
		done, _ = sjson.SetRawBytes(done, "item", item)
		out = append(out, emitEvent("response.output_item.done", done))
		if signature := st.FuncSignatures[idx]; signature != "" {
			emitSignatureCarrier(signature, geminiResponsesCarrierFunction)
		}
		st.FuncDone[idx] = true
	}
	failToolInput := func(err error) {
		if st.Failed {
			return
		}
		st.Failed = true
		st.SetToolInputError(err)
		out = append(out, emitEvent("response.failed", buildResponsesToolInputFailure(st.ResponseID, nextSeq())))
	}
	finalizePartialToolCall := func() {
		active := st.ActivePartialTool
		if active == nil {
			return
		}
		args := assembleResponsesPartialArgs(active.Fragments, active.FallbackArgs)
		if active.ApplyPatch {
			if _, errValidate := validateResponsesApplyPatchArguments(args); errValidate != nil {
				failToolInput(errValidate)
				st.ActivePartialTool = nil
				return
			}
		}
		if st.FuncArgsBuf[active.Index] == nil {
			st.FuncArgsBuf[active.Index] = &strings.Builder{}
		}
		st.FuncArgsBuf[active.Index].Reset()
		st.FuncArgsBuf[active.Index].WriteString(args)
		if active.Signature != "" {
			st.FuncSignatures[active.Index] = active.Signature
		}
		emitCallDone(active.Index)
		st.ActivePartialTool = nil
	}
	discardPartialToolCall := func() {
		active := st.ActivePartialTool
		if active == nil {
			return
		}
		delete(st.FuncArgsBuf, active.Index)
		delete(st.FuncNames, active.Index)
		delete(st.FuncCallIDs, active.Index)
		delete(st.FuncNamespaces, active.Index)
		delete(st.FuncCustom, active.Index)
		delete(st.FuncToolSearch, active.Index)
		delete(st.FuncApplyPatch, active.Index)
		delete(st.FuncSignatures, active.Index)
		delete(st.FuncDone, active.Index)
		st.ActivePartialTool = nil
		st.PartialToolInterrupted = true
	}

	// Initialize per-response fields and emit created/in_progress once
	if !st.Started {
		st.ResponseID = root.Get("responseId").String()
		if st.ResponseID == "" {
			st.ResponseID = fmt.Sprintf("resp_%x_%d", time.Now().UnixNano(), atomic.AddUint64(&responseIDCounter, 1))
		}
		if !strings.HasPrefix(st.ResponseID, "resp_") {
			st.ResponseID = fmt.Sprintf("resp_%s", st.ResponseID)
		}
		if v := root.Get("createTime"); v.Exists() {
			if t, errParseCreateTime := time.Parse(time.RFC3339Nano, v.String()); errParseCreateTime == nil {
				st.CreatedAt = t.Unix()
			}
		}
		if st.CreatedAt == 0 {
			st.CreatedAt = time.Now().Unix()
		}

		created := []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"","object":"response","created_at":0,"status":"in_progress","background":false,"error":null,"output":[]}}`)
		created, _ = sjson.SetBytes(created, "sequence_number", nextSeq())
		created, _ = sjson.SetBytes(created, "response.id", st.ResponseID)
		created, _ = sjson.SetBytes(created, "response.created_at", st.CreatedAt)
		out = append(out, emitEvent("response.created", created))

		inprog := []byte(`{"type":"response.in_progress","sequence_number":0,"response":{"id":"","object":"response","created_at":0,"status":"in_progress"}}`)
		inprog, _ = sjson.SetBytes(inprog, "sequence_number", nextSeq())
		inprog, _ = sjson.SetBytes(inprog, "response.id", st.ResponseID)
		inprog, _ = sjson.SetBytes(inprog, "response.created_at", st.CreatedAt)
		out = append(out, emitEvent("response.in_progress", inprog))

		st.Started = true
		st.NextIndex = 0
	}

	if grounding := responsesGroundingMetadata(root); grounding.Exists() {
		st.WebSearchGrounding = mergeResponsesGrounding(st.WebSearchGrounding, grounding)
		st.WebSearchQueries = responsesGroundingQueries(st.WebSearchGrounding)
		st.WebSearchSources = responsesGroundingSources(st.WebSearchGrounding)
		if responsesHasValidWebGrounding(st.WebSearchGrounding) {
			openWebSearch()
			finalizeWebSearch()
			flushBufferedText()
		}
	}

	// Handle parts (text/thought/functionCall)
	if parts := root.Get("candidates.0.content.parts"); parts.Exists() && parts.IsArray() {
		parts.ForEach(func(partIndex, part gjson.Result) bool {
			// Reasoning text
			if part.Get("thought").Bool() {
				flushBufferedText()
				if st.ReasoningClosed {
					// Ignore any late thought chunks after reasoning is finalized.
					return true
				}
				if sig := part.Get("thoughtSignature"); sig.Exists() && sig.String() != "" && sig.String() != geminiResponsesThoughtSignature {
					st.ReasoningEnc = sig.String()
				} else if sig = part.Get("thought_signature"); sig.Exists() && sig.String() != "" && sig.String() != geminiResponsesThoughtSignature {
					st.ReasoningEnc = sig.String()
				}
				if !st.ReasoningOpened {
					st.ReasoningOpened = true
					st.ReasoningIndex = st.NextIndex
					st.NextIndex++
					st.ReasoningItemID = fmt.Sprintf("rs_%s_%d", st.ResponseID, st.ReasoningIndex)
					item := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"id":"","type":"reasoning","status":"in_progress","encrypted_content":"","summary":[]}}`)
					item, _ = sjson.SetBytes(item, "sequence_number", nextSeq())
					item, _ = sjson.SetBytes(item, "output_index", st.ReasoningIndex)
					item, _ = sjson.SetBytes(item, "item.id", st.ReasoningItemID)
					item, _ = sjson.SetBytes(item, "item.encrypted_content", st.ReasoningEnc)
					out = append(out, emitEvent("response.output_item.added", item))
					partAdded := []byte(`{"type":"response.reasoning_summary_part.added","sequence_number":0,"item_id":"","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`)
					partAdded, _ = sjson.SetBytes(partAdded, "sequence_number", nextSeq())
					partAdded, _ = sjson.SetBytes(partAdded, "item_id", st.ReasoningItemID)
					partAdded, _ = sjson.SetBytes(partAdded, "output_index", st.ReasoningIndex)
					out = append(out, emitEvent("response.reasoning_summary_part.added", partAdded))
				}
				if t := part.Get("text"); t.Exists() && t.String() != "" {
					st.ReasoningBuf.WriteString(t.String())
					msg := []byte(`{"type":"response.reasoning_summary_text.delta","sequence_number":0,"item_id":"","output_index":0,"summary_index":0,"delta":""}`)
					msg, _ = sjson.SetBytes(msg, "sequence_number", nextSeq())
					msg, _ = sjson.SetBytes(msg, "item_id", st.ReasoningItemID)
					msg, _ = sjson.SetBytes(msg, "output_index", st.ReasoningIndex)
					msg, _ = sjson.SetBytes(msg, "delta", t.String())
					out = append(out, emitEvent("response.reasoning_summary_text.delta", msg))
				}
				return true
			}

			// Assistant visible text
			if t := part.Get("text"); t.Exists() && t.String() != "" {
				if signature := responsePartSignature(part); signature != "" {
					if st.MsgOpened && !st.MsgClosed && len(st.MessageSignatures) > 0 && st.MessageSignatures[len(st.MessageSignatures)-1] != signature {
						finalizeMessage()
					}
					duplicate := false
					for _, existing := range st.MessageSignatures {
						if existing == signature {
							duplicate = true
							break
						}
					}
					if !duplicate {
						st.MessageSignatures = append(st.MessageSignatures, signature)
					}
				}
				if st.WebSearchRequest && !st.WebSearchDone {
					st.WebSearchBuffered = append(st.WebSearchBuffered, t.String())
				} else {
					emitTextDelta(t.String())
				}
				return true
			}

			// Inline image output from Gemini image models.
			inline := part.Get("inlineData")
			if !inline.Exists() {
				inline = part.Get("inline_data")
			}
			if inline.Exists() {
				data := inline.Get("data").String()
				if data == "" {
					return true
				}
				mimeType := inline.Get("mimeType").String()
				if mimeType == "" {
					mimeType = inline.Get("mime_type").String()
				}
				outputFormat, isImage := geminiResponsesImageFormat(mimeType)
				if !isImage {
					return true
				}
				hash := sha256.Sum256([]byte(data))
				partKey := int(partIndex.Int())
				if last, exists := st.LastImageHashes[partKey]; exists && last == hash {
					return true
				}
				st.LastImageHashes[partKey] = hash
				flushBufferedText()
				finalizeReasoning()
				finalizeMessage()
				idx := st.NextIndex
				st.NextIndex++
				imageID := fmt.Sprintf("ig_%s_%d", strings.TrimPrefix(st.ResponseID, "resp_"), idx)
				st.Images[idx] = geminiResponsesImage{ID: imageID, OutputFormat: outputFormat, Result: data}

				added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"id":"","type":"image_generation_call","status":"in_progress","output_format":"png","result":""}}`)
				added, _ = sjson.SetBytes(added, "sequence_number", nextSeq())
				added, _ = sjson.SetBytes(added, "output_index", idx)
				added, _ = sjson.SetBytes(added, "item.id", imageID)
				added, _ = sjson.SetBytes(added, "item.output_format", outputFormat)
				out = append(out, emitEvent("response.output_item.added", added))

				done := []byte(`{"type":"response.output_item.done","sequence_number":0,"output_index":0,"item":{"id":"","type":"image_generation_call","status":"completed","output_format":"png","result":""}}`)
				done, _ = sjson.SetBytes(done, "sequence_number", nextSeq())
				done, _ = sjson.SetBytes(done, "output_index", idx)
				done, _ = sjson.SetBytes(done, "item.id", imageID)
				done, _ = sjson.SetBytes(done, "item.output_format", outputFormat)
				done, _ = sjson.SetBytes(done, "item.result", data)
				out = append(out, emitEvent("response.output_item.done", done))
				return true
			}

			// Function call
			if fc := part.Get("functionCall"); fc.Exists() {
				partialCall := responsesFunctionCallUsesPartialArgs(fc)
				rawName := strings.TrimSpace(fc.Get("name").String())
				explicitCallID := strings.TrimSpace(fc.Get("id").String())
				if active := st.ActivePartialTool; active != nil {
					name, namespace, custom, toolSearch := responsesToolIdentity(st, rawName)
					sameCall := false
					if active.Name == "" && rawName != "" {
						active.Name = name
						active.Namespace = namespace
						active.Custom = custom
						active.ToolSearch = toolSearch
						active.ApplyPatch = responsesToolIsApplyPatch(st, rawName)
						st.FuncNames[active.Index] = name
						st.FuncNamespaces[active.Index] = namespace
						st.FuncCustom[active.Index] = custom
						st.FuncToolSearch[active.Index] = toolSearch
						st.FuncApplyPatch[active.Index] = active.ApplyPatch
						sameCall = true
					} else {
						sameCall = (explicitCallID == "" || explicitCallID == active.CallID) && (rawName == "" || (name == active.Name && namespace == active.Namespace))
					}
					if sameCall {
						fragments := responsesPartialArgsFragments(fc)
						active.Fragments = append(active.Fragments, fragments...)
						if args := fc.Get("args"); args.Exists() {
							active.FallbackArgs = args.Raw
						}
						if signature := responsePartSignature(part); signature != "" {
							active.Signature = signature
						}
						willContinue := fc.Get("willContinue").Bool() || fc.Get("will_continue").Bool()
						if (len(fragments) > 0 && !willContinue) || (rawName == "" && !partialCall) {
							finalizePartialToolCall()
						}
						return true
					}
					discardPartialToolCall()
				}
				if partialCall {
					flushBufferedText()
					finalizeReasoning()
					finalizeMessage()
					name, namespace, custom, toolSearch := responsesToolIdentity(st, rawName)
					applyPatch := responsesToolIsApplyPatch(st, rawName)
					idx := st.NextIndex
					st.NextIndex++
					st.FuncArgsBuf[idx] = &strings.Builder{}
					if explicitCallID != "" {
						st.FuncCallIDs[idx] = explicitCallID
					} else {
						st.FuncCallIDs[idx] = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), atomic.AddUint64(&funcCallIDCounter, 1))
					}
					st.FuncNames[idx] = name
					st.FuncNamespaces[idx] = namespace
					st.FuncCustom[idx] = custom
					st.FuncToolSearch[idx] = toolSearch
					st.FuncApplyPatch[idx] = applyPatch
					st.FuncSignatures[idx] = responsePartSignature(part)
					st.ActivePartialTool = &geminiPartialToolCall{
						Index:      idx,
						CallID:     st.FuncCallIDs[idx],
						Name:       name,
						Namespace:  namespace,
						Custom:     custom,
						ToolSearch: toolSearch,
						ApplyPatch: applyPatch,
						Signature:  st.FuncSignatures[idx],
						Fragments:  responsesPartialArgsFragments(fc),
						FallbackArgs: func() string {
							if args := fc.Get("args"); args.Exists() {
								return args.Raw
							}
							return ""
						}(),
					}
					emitCallAdded(idx)
					willContinue := fc.Get("willContinue").Bool() || fc.Get("will_continue").Bool()
					if len(st.ActivePartialTool.Fragments) > 0 && !willContinue {
						finalizePartialToolCall()
					}
					return true
				}
				// Before emitting function-call outputs, finalize reasoning and the message (if open).
				// Responses streaming requires message done events before the next output_item.added.
				flushBufferedText()
				finalizeReasoning()
				finalizeMessage()
				name, namespace, custom, toolSearch := responsesToolIdentity(st, fc.Get("name").String())
				applyPatch := responsesToolIsApplyPatch(st, fc.Get("name").String())
				idx := st.NextIndex
				st.NextIndex++
				// Ensure buffers
				if st.FuncArgsBuf[idx] == nil {
					st.FuncArgsBuf[idx] = &strings.Builder{}
				}
				if callID := strings.TrimSpace(fc.Get("id").String()); callID != "" {
					st.FuncCallIDs[idx] = callID
				} else if st.FuncCallIDs[idx] == "" {
					st.FuncCallIDs[idx] = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), atomic.AddUint64(&funcCallIDCounter, 1))
				}
				st.FuncNames[idx] = name
				st.FuncNamespaces[idx] = namespace
				st.FuncCustom[idx] = custom
				st.FuncToolSearch[idx] = toolSearch
				st.FuncApplyPatch[idx] = applyPatch
				st.FuncSignatures[idx] = responsePartSignature(part)

				argsJSON := "{}"
				if args := fc.Get("args"); args.Exists() {
					argsJSON = args.Raw
				}
				if applyPatch {
					if _, errValidate := validateResponsesApplyPatchArguments(argsJSON); errValidate != nil {
						failToolInput(errValidate)
						return true
					}
				}
				if st.FuncArgsBuf[idx].Len() == 0 && argsJSON != "" {
					st.FuncArgsBuf[idx].WriteString(argsJSON)
				}

				emitCallAdded(idx)
				emitCallDone(idx)

				return true
			}

			return true
		})
	}

	// Finalization on finishReason
	if fr := root.Get("candidates.0.finishReason"); fr.Exists() && fr.String() != "" {
		finalizeWebSearch()
		flushBufferedText()
		finalizeReasoning()
		finalizeMessage()
		finalizePartialToolCall()
		if st.Failed {
			return out
		}

		if len(st.FuncArgsBuf) > 0 {
			idxs := make([]int, 0, len(st.FuncArgsBuf))
			for idx := range st.FuncArgsBuf {
				idxs = append(idxs, idx)
			}
			for i := 0; i < len(idxs); i++ {
				for j := i + 1; j < len(idxs); j++ {
					if idxs[j] < idxs[i] {
						idxs[i], idxs[j] = idxs[j], idxs[i]
					}
				}
			}
			for _, idx := range idxs {
				emitCallDone(idx)
			}
		}

		// Reasoning already finalized above if present
		if st.PartialToolInterrupted {
			return out
		}

		// Build response.completed with aggregated outputs and request echo fields
		completed := []byte(`{"type":"response.completed","sequence_number":0,"response":{"id":"","object":"response","created_at":0,"status":"completed","background":false,"error":null}}`)
		completed, _ = sjson.SetBytes(completed, "sequence_number", nextSeq())
		completed, _ = sjson.SetBytes(completed, "response.id", st.ResponseID)
		completed, _ = sjson.SetBytes(completed, "response.created_at", st.CreatedAt)

		if reqJSON := pickRequestJSON(originalRequestRawJSON, requestRawJSON); len(reqJSON) > 0 {
			req := unwrapRequestRoot(gjson.ParseBytes(reqJSON))
			if v := req.Get("instructions"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.instructions", v.String())
			}
			if v := req.Get("max_output_tokens"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.max_output_tokens", v.Int())
			}
			if v := req.Get("max_tool_calls"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.max_tool_calls", v.Int())
			}
			if v := req.Get("model"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.model", v.String())
			}
			if v := req.Get("parallel_tool_calls"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.parallel_tool_calls", v.Bool())
			}
			if v := req.Get("previous_response_id"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.previous_response_id", v.String())
			}
			if v := req.Get("prompt_cache_key"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.prompt_cache_key", v.String())
			}
			if v := req.Get("reasoning"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.reasoning", v.Value())
			}
			if v := req.Get("safety_identifier"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.safety_identifier", v.String())
			}
			if v := req.Get("service_tier"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.service_tier", v.String())
			}
			if v := req.Get("store"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.store", v.Bool())
			}
			if v := req.Get("temperature"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.temperature", v.Float())
			}
			if v := req.Get("text"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.text", v.Value())
			}
			if v := req.Get("tool_choice"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.tool_choice", v.Value())
			}
			if v := req.Get("tools"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.tools", v.Value())
			}
			if v := req.Get("top_logprobs"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.top_logprobs", v.Int())
			}
			if v := req.Get("top_p"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.top_p", v.Float())
			}
			if v := req.Get("truncation"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.truncation", v.String())
			}
			if v := req.Get("user"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.user", v.Value())
			}
			if v := req.Get("metadata"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.metadata", v.Value())
			}
		}

		// Compose outputs in output_index order.
		outputsWrapper := []byte(`{"arr":[]}`)
		for idx := 0; idx < st.NextIndex; idx++ {
			if st.ReasoningOpened && idx == st.ReasoningIndex {
				item := []byte(`{"id":"","type":"reasoning","encrypted_content":"","summary":[{"type":"summary_text","text":""}]}`)
				item, _ = sjson.SetBytes(item, "id", st.ReasoningItemID)
				item, _ = sjson.SetBytes(item, "encrypted_content", st.ReasoningEnc)
				item, _ = sjson.SetBytes(item, "summary.0.text", st.ReasoningBuf.String())
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", item)
				continue
			}
			if st.WebSearchOpened && idx == st.WebSearchIndex {
				item := buildResponsesWebSearchCallItem(st.WebSearchItemID, st.WebSearchQuery, st.WebSearchQueries, st.WebSearchSources)
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", item)
				continue
			}
			if message, ok := st.CompletedMessages[idx]; ok {
				item := []byte(`{"id":"","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":""}],"role":"assistant"}`)
				item, _ = sjson.SetBytes(item, "id", message.ID)
				item, _ = sjson.SetBytes(item, "content.0.text", message.Text)
				annotations := []byte(`[]`)
				for _, citation := range message.Annotations {
					annotations, _ = sjson.SetRawBytes(annotations, "-1", citation)
				}
				item, _ = sjson.SetRawBytes(item, "content.0.annotations", annotations)
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", item)
				continue
			}
			if image, ok := st.Images[idx]; ok {
				item := []byte(`{"id":"","type":"image_generation_call","status":"completed","output_format":"png","result":""}`)
				item, _ = sjson.SetBytes(item, "id", image.ID)
				item, _ = sjson.SetBytes(item, "output_format", image.OutputFormat)
				item, _ = sjson.SetBytes(item, "result", image.Result)
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", item)
				continue
			}
			if carrier, ok := st.CarrierItems[idx]; ok {
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", carrier)
				continue
			}

			if callID, ok := st.FuncCallIDs[idx]; ok && callID != "" {
				args := callArguments(idx)
				itemID := callItemID(idx)
				var item []byte
				switch {
				case st.FuncToolSearch[idx]:
					item = buildResponsesToolSearchCallItem(itemID, callID, args, "completed")
				case st.FuncCustom[idx]:
					item = buildResponsesCustomToolCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], args, "completed")
				default:
					item = buildResponsesFunctionCallItem(itemID, callID, st.FuncNames[idx], st.FuncNamespaces[idx], args, "completed")
				}
				outputsWrapper, _ = sjson.SetRawBytes(outputsWrapper, "arr.-1", item)
			}
		}
		if gjson.GetBytes(outputsWrapper, "arr.#").Int() > 0 {
			completed, _ = sjson.SetRawBytes(completed, "response.output", []byte(gjson.GetBytes(outputsWrapper, "arr").Raw))
		}

		// usage mapping
		if um := root.Get("usageMetadata"); um.Exists() {
			// input tokens = prompt only (thoughts go to output)
			input := um.Get("promptTokenCount").Int()
			completed, _ = sjson.SetBytes(completed, "response.usage.input_tokens", input)
			// cached token details: align with OpenAI "cached_tokens" semantics.
			completed, _ = sjson.SetBytes(completed, "response.usage.input_tokens_details.cached_tokens", um.Get("cachedContentTokenCount").Int())
			// output tokens
			if v := um.Get("candidatesTokenCount"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.usage.output_tokens", v.Int())
			} else {
				completed, _ = sjson.SetBytes(completed, "response.usage.output_tokens", 0)
			}
			if v := um.Get("thoughtsTokenCount"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.usage.output_tokens_details.reasoning_tokens", v.Int())
			} else {
				completed, _ = sjson.SetBytes(completed, "response.usage.output_tokens_details.reasoning_tokens", 0)
			}
			if v := um.Get("totalTokenCount"); v.Exists() {
				completed, _ = sjson.SetBytes(completed, "response.usage.total_tokens", v.Int())
			} else {
				completed, _ = sjson.SetBytes(completed, "response.usage.total_tokens", 0)
			}
		}

		out = append(out, emitEvent("response.completed", completed))
	}

	return out
}

// ConvertGeminiResponseToOpenAIResponsesNonStream aggregates Gemini response JSON into a single OpenAI Responses JSON object.
func ConvertGeminiResponseToOpenAIResponsesNonStream(_ context.Context, _ string, originalRequestRawJSON, requestRawJSON, rawJSON []byte, param *any) []byte {
	var state *geminiToResponsesState
	if param != nil {
		if *param == nil {
			*param = &geminiToResponsesState{}
		}
		state, _ = (*param).(*geminiToResponsesState)
	}
	root := gjson.ParseBytes(rawJSON)
	root = unwrapGeminiResponseRoot(root)
	sanitizedNameMap := util.SanitizedToolNameMap(originalRequestRawJSON)
	toolIdentities := util.ResponsesToolReverseIdentityMap(pickRequestJSON(originalRequestRawJSON, requestRawJSON))

	// Base response scaffold
	resp := []byte(`{"id":"","object":"response","created_at":0,"status":"completed","background":false,"error":null,"incomplete_details":null}`)

	// id: prefer provider responseId, otherwise synthesize
	id := root.Get("responseId").String()
	if id == "" {
		id = fmt.Sprintf("resp_%x_%d", time.Now().UnixNano(), atomic.AddUint64(&responseIDCounter, 1))
	}
	// Normalize to response-style id (prefix resp_ if missing)
	if !strings.HasPrefix(id, "resp_") {
		id = fmt.Sprintf("resp_%s", id)
	}
	resp, _ = sjson.SetBytes(resp, "id", id)

	// created_at: map from createTime if available
	createdAt := time.Now().Unix()
	if v := root.Get("createTime"); v.Exists() {
		if t, errParseCreateTime := time.Parse(time.RFC3339Nano, v.String()); errParseCreateTime == nil {
			createdAt = t.Unix()
		}
	}
	resp, _ = sjson.SetBytes(resp, "created_at", createdAt)

	// Echo request fields when present; fallback model from response modelVersion
	if reqJSON := pickRequestJSON(originalRequestRawJSON, requestRawJSON); len(reqJSON) > 0 {
		req := unwrapRequestRoot(gjson.ParseBytes(reqJSON))
		if v := req.Get("instructions"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "instructions", v.String())
		}
		if v := req.Get("max_output_tokens"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "max_output_tokens", v.Int())
		}
		if v := req.Get("max_tool_calls"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "max_tool_calls", v.Int())
		}
		if v := req.Get("model"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "model", v.String())
		} else if v = root.Get("modelVersion"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "model", v.String())
		}
		if v := req.Get("parallel_tool_calls"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "parallel_tool_calls", v.Bool())
		}
		if v := req.Get("previous_response_id"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "previous_response_id", v.String())
		}
		if v := req.Get("prompt_cache_key"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "prompt_cache_key", v.String())
		}
		if v := req.Get("reasoning"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "reasoning", v.Value())
		}
		if v := req.Get("safety_identifier"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "safety_identifier", v.String())
		}
		if v := req.Get("service_tier"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "service_tier", v.String())
		}
		if v := req.Get("store"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "store", v.Bool())
		}
		if v := req.Get("temperature"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "temperature", v.Float())
		}
		if v := req.Get("text"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "text", v.Value())
		}
		if v := req.Get("tool_choice"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "tool_choice", v.Value())
		}
		if v := req.Get("tools"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "tools", v.Value())
		}
		if v := req.Get("top_logprobs"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "top_logprobs", v.Int())
		}
		if v := req.Get("top_p"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "top_p", v.Float())
		}
		if v := req.Get("truncation"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "truncation", v.String())
		}
		if v := req.Get("user"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "user", v.Value())
		}
		if v := req.Get("metadata"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "metadata", v.Value())
		}
	} else if v := root.Get("modelVersion"); v.Exists() {
		resp, _ = sjson.SetBytes(resp, "model", v.String())
	}

	// Build outputs in Gemini part order. Messages are buffered until a model
	// boundary so text -> tool -> text remains three Responses output items.
	var semanticOutputs [][]byte
	var reasoningText strings.Builder
	var reasoningEncrypted string
	var currentMessageText strings.Builder
	var currentMessageSignatures []string
	var imageOutputCount int
	signatureCarrierCount := 0
	reasoningOutputCount := 0
	messageOutputCount := 0

	appendSignatureCarrier := func(signature, target string) {
		signature = compatibleGeminiResponsesSignature(signature, target)
		if signature == "" {
			return
		}
		carrierID := fmt.Sprintf("rs_%s_sig_%d", strings.TrimPrefix(id, "resp_"), signatureCarrierCount)
		item := buildGeminiResponsesSignatureCarrier(carrierID, signature, geminiResponsesCarrierPrevious, target)
		if len(item) == 0 {
			return
		}
		signatureCarrierCount++
		semanticOutputs = append(semanticOutputs, item)
	}
	flushReasoningOutput := func() {
		if reasoningText.Len() == 0 && reasoningEncrypted == "" {
			return
		}
		rid := strings.TrimPrefix(id, "resp_")
		reasoningID := fmt.Sprintf("rs_%s", rid)
		if reasoningOutputCount > 0 {
			reasoningID = fmt.Sprintf("rs_%s_%d", rid, reasoningOutputCount)
		}
		item := []byte(`{"id":"","type":"reasoning","encrypted_content":""}`)
		item, _ = sjson.SetBytes(item, "id", reasoningID)
		item, _ = sjson.SetBytes(item, "encrypted_content", reasoningEncrypted)
		if reasoningText.Len() > 0 {
			summary := []byte(`{"type":"summary_text","text":""}`)
			summary, _ = sjson.SetBytes(summary, "text", reasoningText.String())
			item, _ = sjson.SetRawBytes(item, "summary", []byte(`[]`))
			item, _ = sjson.SetRawBytes(item, "summary.-1", summary)
		}
		semanticOutputs = append(semanticOutputs, item)
		reasoningOutputCount++
		reasoningText.Reset()
		reasoningEncrypted = ""
	}
	grounding := responsesGroundingMetadata(root)
	flushMessageOutput := func() {
		if currentMessageText.Len() == 0 {
			return
		}
		annotations := []byte(`[]`)
		for _, citation := range buildResponsesURLCitations(grounding, currentMessageText.String()) {
			annotations, _ = sjson.SetRawBytes(annotations, "-1", citation)
		}
		item := []byte(`{"id":"","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":""}],"role":"assistant"}`)
		item, _ = sjson.SetBytes(item, "id", fmt.Sprintf("msg_%s_%d", strings.TrimPrefix(id, "resp_"), messageOutputCount))
		item, _ = sjson.SetBytes(item, "content.0.text", currentMessageText.String())
		item, _ = sjson.SetRawBytes(item, "content.0.annotations", annotations)
		semanticOutputs = append(semanticOutputs, item)
		for _, signature := range currentMessageSignatures {
			appendSignatureCarrier(signature, geminiResponsesCarrierText)
		}
		messageOutputCount++
		currentMessageText.Reset()
		currentMessageSignatures = nil
	}

	var toolInputErr error
	if parts := root.Get("candidates.0.content.parts"); parts.Exists() && parts.IsArray() {
		parts.ForEach(func(_, p gjson.Result) bool {
			if p.Get("thought").Bool() {
				flushMessageOutput()
				signature := responsePartSignature(p)
				if signature != "" && reasoningEncrypted != "" && signature != reasoningEncrypted {
					flushReasoningOutput()
				}
				if t := p.Get("text"); t.Exists() {
					reasoningText.WriteString(t.String())
				}
				if signature != "" {
					reasoningEncrypted = signature
				}
				return true
			}
			if t := p.Get("text"); t.Exists() && t.String() != "" {
				flushReasoningOutput()
				if signature := responsePartSignature(p); signature != "" {
					if currentMessageText.Len() > 0 && len(currentMessageSignatures) > 0 && currentMessageSignatures[len(currentMessageSignatures)-1] != signature {
						flushMessageOutput()
					}
					duplicate := false
					for _, existing := range currentMessageSignatures {
						if existing == signature {
							duplicate = true
							break
						}
					}
					if !duplicate {
						currentMessageSignatures = append(currentMessageSignatures, signature)
					}
				}
				currentMessageText.WriteString(t.String())
				return true
			}
			inline := p.Get("inlineData")
			if !inline.Exists() {
				inline = p.Get("inline_data")
			}
			if inline.Exists() {
				data := inline.Get("data").String()
				if data == "" {
					return true
				}
				mimeType := inline.Get("mimeType").String()
				if mimeType == "" {
					mimeType = inline.Get("mime_type").String()
				}
				outputFormat, isImage := geminiResponsesImageFormat(mimeType)
				if !isImage {
					return true
				}
				flushReasoningOutput()
				flushMessageOutput()
				itemJSON := []byte(`{"id":"","type":"image_generation_call","status":"completed","output_format":"png","result":""}`)
				itemJSON, _ = sjson.SetBytes(itemJSON, "id", fmt.Sprintf("ig_%s_%d", strings.TrimPrefix(id, "resp_"), imageOutputCount))
				itemJSON, _ = sjson.SetBytes(itemJSON, "output_format", outputFormat)
				itemJSON, _ = sjson.SetBytes(itemJSON, "result", data)
				imageOutputCount++
				semanticOutputs = append(semanticOutputs, itemJSON)
				return true
			}
			if fc := p.Get("functionCall"); fc.Exists() {
				flushReasoningOutput()
				flushMessageOutput()
				name := util.RestoreSanitizedToolName(sanitizedNameMap, fc.Get("name").String())
				namespace := ""
				custom := false
				toolSearch := false
				applyPatch := false
				if identity, ok := toolIdentities[fc.Get("name").String()]; ok {
					name = identity.Name
					namespace = identity.Namespace
					custom = identity.Custom
					toolSearch = identity.ToolSearch
					applyPatch = identity.ApplyPatch
				}
				args := fc.Get("args")
				callID := strings.TrimSpace(fc.Get("id").String())
				if callID == "" {
					callID = fmt.Sprintf("call_%x_%d", time.Now().UnixNano(), atomic.AddUint64(&funcCallIDCounter, 1))
				}
				argsStr := ""
				if args.Exists() {
					argsStr = args.Raw
				}
				if fragments := responsesPartialArgsFragments(fc); len(fragments) > 0 {
					argsStr = assembleResponsesPartialArgs(fragments, argsStr)
				}
				if applyPatch {
					if _, errValidate := validateResponsesApplyPatchArguments(argsStr); errValidate != nil {
						toolInputErr = errValidate
						return false
					}
				}
				var itemJSON []byte
				switch {
				case toolSearch:
					itemJSON = buildResponsesToolSearchCallItem(responsesToolSearchItemID(callID), callID, argsStr, "completed")
				case custom:
					itemJSON = buildResponsesCustomToolCallItem("ctc_"+callID, callID, name, namespace, argsStr, "completed")
				default:
					itemJSON = buildResponsesFunctionCallItem("fc_"+callID, callID, name, namespace, argsStr, "completed")
				}
				semanticOutputs = append(semanticOutputs, itemJSON)
				if signature := responsePartSignature(p); signature != "" {
					appendSignatureCarrier(signature, geminiResponsesCarrierFunction)
				}
				return true
			}
			return true
		})
	}
	if toolInputErr != nil {
		if state != nil {
			state.SetToolInputError(toolInputErr)
		}
		return []byte{}
	}
	flushReasoningOutput()
	flushMessageOutput()

	outputs := []byte(`[]`)
	if responsesHasValidWebGrounding(grounding) {
		queries := responsesGroundingQueries(grounding)
		sources := responsesGroundingSources(grounding)
		query := ""
		if len(queries) > 0 {
			query = queries[0]
		} else {
			query = responsesWebSearchQuery(pickRequestJSON(originalRequestRawJSON, requestRawJSON))
		}
		webSearchID := fmt.Sprintf("ws_%s", strings.TrimPrefix(id, "resp_"))
		outputs, _ = sjson.SetRawBytes(outputs, "-1", buildResponsesWebSearchCallItem(webSearchID, query, queries, sources))
	}
	for _, item := range semanticOutputs {
		outputs, _ = sjson.SetRawBytes(outputs, "-1", item)
	}
	if gjson.GetBytes(outputs, "#").Int() > 0 {
		resp, _ = sjson.SetRawBytes(resp, "output", outputs)
	}

	// usage mapping
	if um := root.Get("usageMetadata"); um.Exists() {
		// input tokens = prompt only (thoughts go to output)
		input := um.Get("promptTokenCount").Int()
		resp, _ = sjson.SetBytes(resp, "usage.input_tokens", input)
		// cached token details: align with OpenAI "cached_tokens" semantics.
		resp, _ = sjson.SetBytes(resp, "usage.input_tokens_details.cached_tokens", um.Get("cachedContentTokenCount").Int())
		// output tokens
		if v := um.Get("candidatesTokenCount"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "usage.output_tokens", v.Int())
		}
		if v := um.Get("thoughtsTokenCount"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "usage.output_tokens_details.reasoning_tokens", v.Int())
		}
		if v := um.Get("totalTokenCount"); v.Exists() {
			resp, _ = sjson.SetBytes(resp, "usage.total_tokens", v.Int())
		}
	}

	return resp
}
