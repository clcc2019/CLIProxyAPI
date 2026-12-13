package responses

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/tidwall/gjson"
)

func testGeminiResponsesSignature(payload []byte) string {
	inner := protowire.AppendTag(nil, 1, protowire.BytesType)
	inner = protowire.AppendBytes(inner, payload)
	outer := protowire.AppendTag(nil, 2, protowire.BytesType)
	return base64.StdEncoding.EncodeToString(protowire.AppendBytes(outer, inner))
}

func TestGeminiResponsesTextSignatureCarrierRoundTrip(t *testing.T) {
	signature := testGeminiResponsesSignature([]byte{0x01, 0x0c, 0x39})
	upstream := []byte(fmt.Sprintf(`{"responseId":"resp_signed","candidates":[{"content":{"role":"model","parts":[{"text":"signed answer","thoughtSignature":%q}]},"finishReason":"STOP"}]}`, signature))

	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", nil, nil, upstream, nil)
	message := gjson.GetBytes(nonStream, "output.0")
	carrier := gjson.GetBytes(nonStream, "output.1")
	if message.Get("type").String() != "message" || message.Get("content.0.text").String() != "signed answer" {
		t.Fatalf("signed message = %s", message.Raw)
	}
	if carrier.Get("type").String() != "reasoning" {
		t.Fatalf("missing text signature carrier: %s", nonStream)
	}
	decoded, direction, target, marked, ok := decodeGeminiResponsesCarrier(carrier.Get("encrypted_content").String())
	if !marked || !ok || decoded != signature || direction != geminiResponsesCarrierPrevious || target != geminiResponsesCarrierText {
		t.Fatalf("carrier = %s", carrier.Raw)
	}

	request := []byte(fmt.Sprintf(`{"model":"gemini-3-pro","input":%s}`, gjson.GetBytes(nonStream, "output").Raw))
	translated := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", request, false)
	if got := gjson.GetBytes(translated, "contents.0.parts.0.text").String(); got != "signed answer" {
		t.Fatalf("replayed text = %q: %s", got, translated)
	}
	if got := gjson.GetBytes(translated, "contents.0.parts.0.thoughtSignature").String(); got != signature {
		t.Fatalf("replayed signature = %q, want %q: %s", got, signature, translated)
	}

	var param any
	events := ConvertGeminiResponseToOpenAIResponses(context.Background(), "gemini-3-pro", nil, nil, upstream, &param)
	payloads := responsesEventPayloads(events)
	completed := payloads["response.completed"]
	if len(completed) != 1 || completed[0].Get("response.output.1.type").String() != "reasoning" {
		t.Fatalf("stream completed output missing carrier: %s", events)
	}
}

func TestGeminiResponsesFunctionSignatureCarrierRoundTrip(t *testing.T) {
	signature := testGeminiResponsesSignature([]byte{0x01, 0x0c, 0x3a})
	upstream := []byte(fmt.Sprintf(`{"responseId":"resp_tool_signed","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"lookup","args":{"q":"x"}},"thoughtSignature":%q}]},"finishReason":"STOP"}]}`, signature))
	request := []byte(`{"model":"gemini-3-pro","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"input":"go"}`)

	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", request, nil, upstream, nil)
	if got := gjson.GetBytes(nonStream, "output.0.type").String(); got != "function_call" {
		t.Fatalf("function item type = %q: %s", got, nonStream)
	}
	carrier := gjson.GetBytes(nonStream, "output.1.encrypted_content").String()
	decoded, direction, target, marked, ok := decodeGeminiResponsesCarrier(carrier)
	if !marked || !ok || decoded != signature || direction != geminiResponsesCarrierPrevious || target != geminiResponsesCarrierFunction {
		t.Fatalf("function carrier = %s", gjson.GetBytes(nonStream, "output.1").Raw)
	}

	replay := []byte(fmt.Sprintf(`{"model":"gemini-3-pro","tools":%s,"input":%s}`, gjson.GetBytes(request, "tools").Raw, gjson.GetBytes(nonStream, "output").Raw))
	translated := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", replay, false)
	call := gjson.GetBytes(translated, "contents.0.parts.0.functionCall")
	if call.Get("name").String() != "lookup" || call.Get("id").String() != "call_1" {
		t.Fatalf("replayed function call = %s", call.Raw)
	}
	if got := gjson.GetBytes(translated, "contents.0.parts.0.thoughtSignature").String(); got != signature {
		t.Fatalf("replayed function signature = %q, want %q: %s", got, signature, translated)
	}
}

func TestGeminiResponsesMultipleTextSignaturesPreserveOrder(t *testing.T) {
	first := testGeminiResponsesSignature([]byte{0x01, 0x0c, 0x41})
	second := testGeminiResponsesSignature([]byte{0x01, 0x0c, 0x42})
	upstream := []byte(fmt.Sprintf(`{"responseId":"resp_signed_multi","candidates":[{"content":{"role":"model","parts":[
		{"text":"first","thoughtSignature":%q},
		{"text":"second","thoughtSignature":%q}
	]},"finishReason":"STOP"}]}`, first, second))
	nonStream := ConvertGeminiResponseToOpenAIResponsesNonStream(context.Background(), "gemini-3-pro", nil, nil, upstream, nil)
	if got := gjson.GetBytes(nonStream, "output.#").Int(); got != 4 {
		t.Fatalf("output count = %d, want two message/carrier pairs: %s", got, nonStream)
	}
	request := []byte(fmt.Sprintf(`{"model":"gemini-3-pro","input":%s}`, gjson.GetBytes(nonStream, "output").Raw))
	translated := ConvertOpenAIResponsesRequestToGemini("gemini-3-pro", request, false)
	if got := gjson.GetBytes(translated, "contents.0.parts.#").Int(); got != 2 {
		t.Fatalf("replayed parts = %d: %s", got, translated)
	}
	if got := gjson.GetBytes(translated, "contents.0.parts.0.thoughtSignature").String(); got != first {
		t.Fatalf("first signature = %q, want %q: %s", got, first, translated)
	}
	if got := gjson.GetBytes(translated, "contents.0.parts.1.thoughtSignature").String(); got != second {
		t.Fatalf("second signature = %q, want %q: %s", got, second, translated)
	}
}
