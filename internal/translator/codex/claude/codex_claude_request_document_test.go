package claude

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestConvertClaudeRequestToCodexRelaysToolResultDocuments(t *testing.T) {
	tests := []struct {
		name       string
		content    string
		wantLength int
		check      func(*testing.T, gjson.Result)
	}{
		{
			name: "array text and pdf",
			content: `[
				{"type":"text","text":"Loaded sample.pdf"},
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}
			]`,
			wantLength: 2,
			check: func(t *testing.T, output gjson.Result) {
				if got := output.Get("0.text").String(); got != "Loaded sample.pdf" {
					t.Fatalf("text = %q", got)
				}
				document := output.Get("1")
				if document.Get("type").String() != "input_file" ||
					document.Get("filename").String() != "document.pdf" ||
					document.Get("file_data").String() != "data:application/pdf;base64,JVBERi0xLjQK" {
					t.Fatalf("document = %s", document.Raw)
				}
			},
		},
		{
			name:       "singleton pdf",
			content:    `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}`,
			wantLength: 1,
			check: func(t *testing.T, output gjson.Result) {
				if got := output.Get("0.type").String(); got != "input_file" {
					t.Fatalf("part = %s", output.Get("0").Raw)
				}
			},
		},
		{
			name:       "url image",
			content:    `{"type":"image","source":{"type":"url","url":"https://example.com/chart.png"}}`,
			wantLength: 1,
			check: func(t *testing.T, output gjson.Result) {
				image := output.Get("0")
				if image.Get("type").String() != "input_image" || image.Get("image_url").String() != "https://example.com/chart.png" {
					t.Fatalf("image = %s", image.Raw)
				}
			},
		},
		{
			name:       "unsupported document",
			content:    `{"type":"document","source":{"type":"file","file_id":"file_123"}}`,
			wantLength: 1,
			check: func(t *testing.T, output gjson.Result) {
				if got := output.Get("0.text").String(); got != codexClaudeUnsupportedDocumentPlaceholder {
					t.Fatalf("placeholder = %q", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte(`{
				"model":"gpt-5",
				"messages":[
					{"role":"assistant","content":[{"type":"tool_use","id":"call_media","name":"read_file","input":{}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_media","content":` + tt.content + `}]}
				]
			}`)
			output := ConvertClaudeRequestToCodex("gpt-5", input, false)
			functionOutput := gjson.GetBytes(output, `input.#(type=="function_call_output").output`)
			if !functionOutput.IsArray() || len(functionOutput.Array()) != tt.wantLength {
				t.Fatalf("output = %s, want %d parts", functionOutput.Raw, tt.wantLength)
			}
			tt.check(t, functionOutput)
		})
	}
}

func TestConvertClaudeRequestToCodexUserTurnDocumentSources(t *testing.T) {
	input := []byte(`{
		"model":"gpt-5",
		"messages":[
			{"role":"user","content":"history"},
			{"role":"assistant","content":"reply"},
			{"role":"user","content":[
				{"type":"document","title":"note.txt","context":"secret note","source":{"type":"text","data":"ORANGE-42"}},
				{"type":"text","text":"What is the secret?"}
			]}
		]
	}`)

	output := ConvertClaudeRequestToCodex("gpt-5", input, false)
	documentPart := gjson.GetBytes(output, "input.2")
	text := documentPart.Get("text").String()
	if !strings.Contains(text, "note.txt") || !strings.Contains(text, "secret note") || !strings.Contains(text, "ORANGE-42") {
		t.Fatalf("document metadata/text lost: %q; part=%s", text, documentPart.Raw)
	}

	urlInput := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"document","title":"remote.pdf","source":{"type":"url","url":"https://example.com/remote.pdf"}}]}]}`)
	urlOutput := ConvertClaudeRequestToCodex("gpt-5", urlInput, false)
	filePart := gjson.GetBytes(urlOutput, `input.#(type=="input_file")`)
	if got := filePart.Get("type").String(); got != "input_file" {
		t.Fatalf("file part type = %q; output=%s", got, urlOutput)
	}
	if got := filePart.Get("file_url").String(); got != "https://example.com/remote.pdf" {
		t.Fatalf("file_url = %q", got)
	}
}
