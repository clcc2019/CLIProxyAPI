package helps

import (
	"bytes"
	"fmt"
	"strings"

	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// GeminiPayloadInspection summarizes output semantics of a Gemini-family frame.
type GeminiPayloadInspection struct {
	FinishReason     string
	HasCandidate     bool
	HasVisibleOutput bool
	HasThoughtOutput bool
	HasUsageMetadata bool
	HasPromptBlock   bool
}

// GeminiZeroOutputStreamAction instructs stream executors how to process a frame.
type GeminiZeroOutputStreamAction int

const (
	GeminiZeroOutputContinue GeminiZeroOutputStreamAction = iota
	GeminiZeroOutputEmit
	GeminiZeroOutputFailNow
	GeminiZeroOutputEmitErrorThenFail
)

// IsGeminiZeroOutputAbnormalFinishReason reports malformed terminal reasons.
func IsGeminiZeroOutputAbnormalFinishReason(reason string) bool {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "MALFORMED_RESPONSE":
		return true
	default:
		return false
	}
}

// GeminiZeroOutputErrorMessage formats a consistent downstream error message.
func GeminiZeroOutputErrorMessage(responseFormat sdktranslator.Format, finishReason string) string {
	reason := strings.ToUpper(strings.TrimSpace(finishReason))
	if responseFormat == sdktranslator.FormatClaude {
		body, _ := sjson.SetBytes([]byte(`{"type":"error","error":{"type":"api_error","message":""}}`), "error.message", func() string {
			if reason == "" {
				return "Gemini stream closed with zero output"
			}
			return fmt.Sprintf("Gemini response finished with %s", reason)
		}())
		return string(body)
	}
	if reason == "" {
		return "upstream stream closed with zero output"
	}
	return fmt.Sprintf("upstream returned zero output with finishReason %s", reason)
}

func validGeminiFunctionCallPart(call gjson.Result) bool {
	if !call.IsObject() {
		return false
	}
	if strings.TrimSpace(call.Get("name").String()) != "" || strings.TrimSpace(call.Get("id").String()) != "" {
		return true
	}
	if partial := call.Get("partialArgs"); partial.IsArray() && len(partial.Array()) > 0 {
		return true
	}
	if partial := call.Get("partial_args"); partial.IsArray() && len(partial.Array()) > 0 {
		return true
	}
	args := call.Get("args")
	return args.IsObject() && len(args.Map()) > 0
}

func validGeminiInlineDataPart(data gjson.Result) bool {
	return data.IsObject() && strings.TrimSpace(data.Get("data").String()) != ""
}

func validGeminiFileDataPart(data gjson.Result) bool {
	return data.IsObject() && (strings.TrimSpace(data.Get("fileUri").String()) != "" || strings.TrimSpace(data.Get("file_uri").String()) != "")
}

func validGeminiExecutableCodePart(code gjson.Result) bool {
	return code.IsObject() && strings.TrimSpace(code.Get("code").String()) != ""
}

func validGeminiCodeExecutionResultPart(result gjson.Result) bool {
	return result.IsObject() && (strings.TrimSpace(result.Get("output").String()) != "" || strings.TrimSpace(result.Get("outcome").String()) != "")
}

// InspectGeminiZeroOutputPayload inspects a Gemini/Vertex response without mutation.
func InspectGeminiZeroOutputPayload(payload []byte, allowResponseWrapper bool) GeminiPayloadInspection {
	var out GeminiPayloadInspection
	jsonBytes := JSONPayload(payload)
	if len(jsonBytes) == 0 {
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return out
		}
		jsonBytes = trimmed
	}
	if !gjson.ValidBytes(jsonBytes) {
		return out
	}
	root := gjson.ParseBytes(jsonBytes)
	usage := root.Get("usageMetadata")
	if !usage.Exists() {
		usage = root.Get("usage_metadata")
	}
	if !usage.Exists() && allowResponseWrapper {
		usage = root.Get("response.usageMetadata")
		if !usage.Exists() {
			usage = root.Get("response.usage_metadata")
		}
	}
	out.HasUsageMetadata = usage.Exists()
	prompt := root.Get("promptFeedback")
	if !prompt.Exists() && allowResponseWrapper {
		prompt = root.Get("response.promptFeedback")
	}
	out.HasPromptBlock = strings.TrimSpace(prompt.Get("blockReason").String()) != ""
	candidates := root.Get("candidates")
	if !candidates.Exists() && allowResponseWrapper {
		candidates = root.Get("response.candidates")
	}
	if !candidates.IsArray() {
		return out
	}
	list := candidates.Array()
	out.HasCandidate = len(list) > 0
	for _, candidate := range list {
		if reason := strings.TrimSpace(candidate.Get("finishReason").String()); reason != "" && out.FinishReason == "" {
			out.FinishReason = reason
		}
		if chunks := candidate.Get("groundingMetadata.groundingChunks"); chunks.IsArray() && len(chunks.Array()) > 0 {
			out.HasVisibleOutput = true
		}
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			hasOutput := validGeminiFunctionCallPart(part.Get("functionCall")) || validGeminiFunctionCallPart(part.Get("function_call")) ||
				validGeminiInlineDataPart(part.Get("inlineData")) || validGeminiInlineDataPart(part.Get("inline_data")) ||
				validGeminiFileDataPart(part.Get("fileData")) || validGeminiFileDataPart(part.Get("file_data")) ||
				validGeminiExecutableCodePart(part.Get("executableCode")) || validGeminiExecutableCodePart(part.Get("executable_code")) ||
				validGeminiCodeExecutionResultPart(part.Get("codeExecutionResult")) || validGeminiCodeExecutionResultPart(part.Get("code_execution_result"))
			text := part.Get("text").String()
			if part.Get("thought").Bool() {
				if text != "" || hasOutput {
					out.HasThoughtOutput = true
				}
				return true
			}
			if hasOutput || strings.TrimSpace(text) != "" {
				out.HasVisibleOutput = true
			}
			return true
		})
	}
	return out
}

// CheckGeminiZeroOutputNonStream identifies abnormal non-streaming zero-output responses.
func CheckGeminiZeroOutputNonStream(responseFormat sdktranslator.Format, payload []byte, allowResponseWrapper bool) (finishReason, errMsg string, zeroOutput bool) {
	inspection := InspectGeminiZeroOutputPayload(payload, allowResponseWrapper)
	if IsGeminiZeroOutputAbnormalFinishReason(inspection.FinishReason) && !inspection.HasVisibleOutput {
		return inspection.FinishReason, GeminiZeroOutputErrorMessage(responseFormat, inspection.FinishReason), true
	}
	return "", "", false
}

// GeminiZeroOutputStreamGuard withholds contentless shells and abnormal zero-output terminals.
type GeminiZeroOutputStreamGuard struct {
	allowResponseWrapper bool
	responseFormat       sdktranslator.Format
	pendingShells        [][]byte
	sawCandidateShell    bool
	sawVisibleOutput     bool
	emitted              bool
	abnormalFinishReason string
	abnormalFrame        []byte
}

// NewGeminiZeroOutputStreamGuard creates a stream guard.
func NewGeminiZeroOutputStreamGuard(allowResponseWrapper bool, responseFormat sdktranslator.Format) *GeminiZeroOutputStreamGuard {
	return &GeminiZeroOutputStreamGuard{allowResponseWrapper: allowResponseWrapper, responseFormat: responseFormat}
}

func (g *GeminiZeroOutputStreamGuard) MarkEmitted() {
	if g != nil {
		g.emitted = true
	}
}

func (g *GeminiZeroOutputStreamGuard) Emitted() bool { return g != nil && g.emitted }
func (g *GeminiZeroOutputStreamGuard) ResponseFormat() sdktranslator.Format {
	if g == nil {
		return ""
	}
	return g.responseFormat
}
func (g *GeminiZeroOutputStreamGuard) HasVisibleOutput() bool {
	return g != nil && g.sawVisibleOutput
}
func (g *GeminiZeroOutputStreamGuard) HasAbnormalFinish() bool {
	return g != nil && g.abnormalFinishReason != ""
}
func (g *GeminiZeroOutputStreamGuard) AbnormalFrame() []byte {
	if g == nil || len(g.abnormalFrame) == 0 {
		return nil
	}
	return bytes.Clone(g.abnormalFrame)
}

func (g *GeminiZeroOutputStreamGuard) postCommitErrorAction() GeminiZeroOutputStreamAction {
	if g.emitted && g.responseFormat == sdktranslator.FormatClaude && strings.EqualFold(g.abnormalFinishReason, "MALFORMED_FUNCTION_CALL") {
		return GeminiZeroOutputEmitErrorThenFail
	}
	return GeminiZeroOutputFailNow
}

// Observe decides whether a raw upstream frame should be buffered, emitted, or failed.
func (g *GeminiZeroOutputStreamGuard) Observe(rawPayload []byte) ([][]byte, GeminiZeroOutputStreamAction, string) {
	if g == nil {
		return nil, GeminiZeroOutputEmit, ""
	}
	inspection := InspectGeminiZeroOutputPayload(rawPayload, g.allowResponseWrapper)
	if inspection.HasVisibleOutput {
		g.sawVisibleOutput = true
	}
	if g.abnormalFinishReason != "" {
		if inspection.HasUsageMetadata {
			return nil, g.postCommitErrorAction(), g.abnormalFinishReason
		}
		return nil, GeminiZeroOutputContinue, g.abnormalFinishReason
	}
	if IsGeminiZeroOutputAbnormalFinishReason(inspection.FinishReason) && !g.sawVisibleOutput {
		g.abnormalFinishReason = inspection.FinishReason
		g.abnormalFrame = bytes.Clone(rawPayload)
		g.pendingShells = nil
		if inspection.HasUsageMetadata {
			return nil, g.postCommitErrorAction(), g.abnormalFinishReason
		}
		return nil, GeminiZeroOutputContinue, g.abnormalFinishReason
	}
	if !g.emitted && inspection.FinishReason == "" && !inspection.HasVisibleOutput && !inspection.HasThoughtOutput && !inspection.HasPromptBlock {
		if inspection.HasCandidate || inspection.HasUsageMetadata {
			g.sawCandidateShell = true
		}
		g.pendingShells = append(g.pendingShells, bytes.Clone(rawPayload))
		return nil, GeminiZeroOutputContinue, ""
	}
	flush := g.pendingShells
	g.pendingShells = nil
	return flush, GeminiZeroOutputEmit, ""
}

// Finalize resolves pending shells and abnormal termination at EOF.
func (g *GeminiZeroOutputStreamGuard) Finalize() ([][]byte, GeminiZeroOutputStreamAction, string) {
	if g == nil {
		return nil, GeminiZeroOutputEmit, ""
	}
	if g.abnormalFinishReason != "" {
		return nil, g.postCommitErrorAction(), g.abnormalFinishReason
	}
	if len(g.pendingShells) > 0 {
		if !g.emitted && g.sawCandidateShell {
			g.pendingShells = nil
			return nil, GeminiZeroOutputFailNow, ""
		}
		flush := g.pendingShells
		g.pendingShells = nil
		return flush, GeminiZeroOutputEmit, ""
	}
	return nil, GeminiZeroOutputEmit, ""
}
