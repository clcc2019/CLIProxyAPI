package openai

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/interfaces"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

func TestResponsesStreamRequiresTerminalEvent(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, terminal := range []string{"", "response.completed", "response.done", "response.incomplete", "response.failed", "error"} {
			t.Run(fmt.Sprintf("direct=%t/terminal=%s", direct, terminal), func(t *testing.T) {
				h, recorder, c, flusher := newResponsesStreamTestHandler(t)
				chunks := [][]byte{[]byte("data: {\"type\":\"response.created\"}\n\n")}
				if terminal != "" {
					// Split a terminal JSON payload across chunks and use CRLF framing.
					frame := []byte("event: " + terminal + "\r\ndata: {\"type\":\"" + terminal + "\"}\r\n\r\n")
					if direct {
						chunks = append(chunks, frame)
					} else {
						split := len(frame) / 2
						chunks = append(chunks, frame[:split], frame[split:])
					}
					chunks = append(chunks, []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"after-terminal\"}\n\n"))
				}
				var closeErr error
				cancel := func(err error) { closeErr = err }
				if direct {
					data := make(chan coreexecutor.StreamChunk, len(chunks))
					for _, chunk := range chunks {
						data <- coreexecutor.StreamChunk{Payload: chunk}
					}
					close(data)
					// Exercise framing with a trusted result, as the real handler does.
					h.forwardResponsesStreamResult(c, flusher, cancel, &coreexecutor.StreamResult{Chunks: data}, &responsesSSEFramer{trustedData: true, noticeFilter: newResponsesNoticeFilter()})
				} else {
					data := make(chan []byte, len(chunks))
					for _, chunk := range chunks {
						data <- chunk
					}
					close(data)
					errs := make(chan *interfaces.ErrorMessage)
					close(errs)
					h.forwardResponsesStream(c, flusher, cancel, data, errs, nil)
				}
				if (closeErr != nil) != (terminal == "") {
					t.Fatalf("close error = %v, terminal=%q, body=%q", closeErr, terminal, recorder.Body.String())
				}
				if strings.Contains(recorder.Body.String(), "after-terminal") {
					t.Fatal("forwarded payload after terminal event")
				}
			})
		}
	}
}

func TestResponsesSSEFramerObservesTerminalInsideBatch(t *testing.T) {
	var out bytes.Buffer
	f := &responsesSSEFramer{trustedData: true}
	f.WriteChunk(&out, []byte("data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.completed\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"late\"}\n\n"))
	if err := f.CloseError(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "late") {
		t.Fatal("forwarded trailing event from same chunk after completion")
	}
}

func TestResponsesSSEDataPayloadMatchesCommunityFraming(t *testing.T) {
	for _, frame := range []string{
		"data:{\"type\":\"response.completed\"}\n\n",
		"event: response.completed\r\ndata: {\r\ndata: \"type\": \"response.completed\"}\r\n\r\n",
	} {
		var out bytes.Buffer
		f := &responsesSSEFramer{}
		f.WriteChunk(&out, []byte(frame))
		if err := f.CloseError(&out); err != nil {
			t.Fatal(err)
		}
		if out.String() != frame {
			t.Fatalf("unexpected wire rewrite: %q", out.String())
		}
	}
	payload, _ := responsesSSEDataPayload([]byte("data: first\ndata: second\n\n"))
	if string(payload) != "first\nsecond" {
		t.Fatalf("multiline data = %q", payload)
	}
}
