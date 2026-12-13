package helps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	internallogging "github.com/router-for-me/CLIProxyAPI/v7/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type UsageReporter struct {
	provider              string
	executorType          string
	model                 string
	alias                 string
	serverModel           string
	responseModelTerminal bool
	responseModelConflict bool
	reasoningIncluded     bool
	authID                string
	authIndex             string
	authType              string
	apiKey                string
	source                string
	modelReasoningEffort  string
	reasoning             string
	serviceTier           string
	stream                bool
	sessionID             string
	parentSessionID       string
	requestedAt           time.Time
	ttftMu                sync.RWMutex
	ttft                  time.Duration
	ttftStart             time.Time
	ttftSet               bool
	once                  sync.Once
}

type usageExecutor interface {
	Identifier() string
}

func NewExecutorUsageReporter(ctx context.Context, executor usageExecutor, model string, auth *cliproxyauth.Auth) *UsageReporter {
	provider := ""
	if executor != nil {
		provider = executor.Identifier()
	}
	reporter := NewUsageReporter(ctx, provider, model, auth)
	reporter.executorType = ExecutorTypeName(executor)
	return reporter
}

func NewUsageReporter(ctx context.Context, provider, model string, auth *cliproxyauth.Auth) *UsageReporter {
	ctxAPIKey := APIKeyFromContext(ctx)
	alias := usage.RequestedModelAliasFromContext(ctx)
	if alias == "" {
		alias = model
	}
	reporter := &UsageReporter{
		provider:        provider,
		model:           model,
		alias:           strings.TrimSpace(alias),
		requestedAt:     time.Now(),
		apiKey:          resolveUsageAPIKey(auth, ctxAPIKey),
		source:          resolveUsageSource(auth, ctxAPIKey),
		authType:        resolveUsageAuthType(auth),
		reasoning:       usage.ReasoningEffortFromContext(ctx),
		serviceTier:     usage.ServiceTierFromContext(ctx),
		stream:          usage.StreamFromContext(ctx),
		sessionID:       usage.SessionIDFromContext(ctx),
		parentSessionID: usage.ParentSessionIDFromContext(ctx),
	}
	if suffix := strings.TrimSpace(thinking.ParseSuffix(model).RawSuffix); suffix != "" {
		reporter.modelReasoningEffort = normalizeReasoningEffortValue(suffix)
	}
	if auth != nil {
		reporter.authID = auth.ID
		reporter.authIndex = auth.EnsureIndex()
	}
	return reporter
}

func (r *UsageReporter) CaptureModelReasoningEffort(payloads ...[]byte) {
	if r == nil {
		return
	}
	var previous []byte
	for _, payload := range payloads {
		if len(previous) > 0 && bytes.Equal(previous, payload) {
			continue
		}
		previous = payload
		if effort := extractReasoningEffortFromPayload(payload); effort != "" {
			r.modelReasoningEffort = effort
			return
		}
	}
}

// CaptureModelReasoningEffortWithHint uses handler-parsed metadata when it is
// available and falls back to payload inspection for non-HTTP and legacy SDK
// callers. This avoids repeatedly scanning the same request JSON.
func (r *UsageReporter) CaptureModelReasoningEffortWithHint(hint string, payloads ...[]byte) {
	if r == nil {
		return
	}
	if hint = normalizeReasoningEffortValue(hint); hint != "" {
		r.modelReasoningEffort = hint
		return
	}
	r.CaptureModelReasoningEffort(payloads...)
}

// SetCodexResponseMetadata records the server-selected model and the
// X-Reasoning-Included header for the usage record. A server model is billed
// and aggregated as the actual model while alias/requested-model fields retain
// the client-visible request.
func (r *UsageReporter) SetCodexResponseMetadata(serverModel string, reasoningIncluded bool) {
	if r == nil {
		return
	}
	if serverModel = strings.TrimSpace(serverModel); serverModel != "" {
		serverModel = truncateObservedModel(serverModel, 200)
		if r.serverModel != "" && !strings.EqualFold(r.serverModel, serverModel) {
			r.responseModelConflict = true
		}
		r.serverModel = serverModel
	}
	if reasoningIncluded {
		r.reasoningIncluded = true
	}
}

// CaptureResponseModel records the model declared by an upstream response.
// It accepts OpenAI-compatible, Anthropic, Gemini, and SSE data payloads.
func (r *UsageReporter) CaptureResponseModel(payload []byte) {
	if r == nil || len(payload) == 0 {
		return
	}
	payload = bytes.TrimSpace(payload)
	if bytes.HasPrefix(payload, []byte("data:")) {
		payload = bytes.TrimSpace(payload[len("data:"):])
	}
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) || !gjson.ValidBytes(payload) {
		return
	}
	model := ""
	modelPath := ""
	for _, path := range []string{
		"response.model", "message.model", "model", "modelVersion",
		"response.modelVersion", "response.response.modelVersion",
	} {
		model = strings.TrimSpace(gjson.GetBytes(payload, path).String())
		if model != "" {
			modelPath = path
			break
		}
	}
	if model == "" {
		return
	}
	model = truncateObservedModel(model, 200)
	eventType := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
	terminal := strings.Contains(modelPath, "modelVersion") || eventType == "response.completed" || eventType == "response.done" || eventType == "response.failed" || eventType == "response.incomplete" || eventType == "response.cancelled" || eventType == "response.canceled"
	if r.responseModelTerminal && !terminal {
		return
	}
	if r.serverModel != "" && !strings.EqualFold(r.serverModel, model) {
		r.responseModelConflict = true
	}
	if terminal {
		r.responseModelTerminal = true
		r.serverModel = model
		return
	}
	if r.serverModel == "" {
		r.serverModel = model
	}
}

func truncateObservedModel(model string, maxRunes int) string {
	model = strings.TrimSpace(model)
	if model == "" || maxRunes <= 0 {
		return model
	}
	runes := []rune(model)
	if len(runes) <= maxRunes {
		return model
	}
	return string(runes[:maxRunes])
}

// SetUpstreamModel updates the model actually sent to the provider after any
// provider-specific normalization (for example, stripping a Kimi prefix).
func (r *UsageReporter) SetUpstreamModel(model string) {
	if r == nil {
		return
	}
	if model = strings.TrimSpace(model); model != "" {
		r.model = model
	}
}

func ExecutorTypeName(executor any) string {
	if executor == nil {
		return ""
	}
	executorType := reflect.TypeOf(executor)
	for executorType.Kind() == reflect.Pointer {
		executorType = executorType.Elem()
	}
	return strings.TrimSpace(executorType.Name())
}

func (r *UsageReporter) Publish(ctx context.Context, detail usage.Detail) {
	r.publishWithOutcome(ctx, detail, false, usage.Failure{}, nil)
}

func (r *UsageReporter) PublishAdditionalModel(ctx context.Context, model string, detail usage.Detail) {
	record, ok := r.buildAdditionalModelRecord(model, detail)
	if !ok {
		return
	}
	r.publishRecord(ctx, record)
}

func (r *UsageReporter) SetTranslatedReasoningEffort(payload []byte, format string) {
	if r == nil {
		return
	}
	r.reasoning = thinking.ExtractTranslatedReasoningEffort(payload, format)
	r.serviceTier = extractServiceTierFromPayload(payload)
}

// SetReasoningEffort overrides the effective upstream reasoning effort used by
// usage records. Codex WebSocket continuations call this when the current
// request omits an explicit effort but inherits one from its parent response.
func (r *UsageReporter) SetReasoningEffort(effort string) {
	if r == nil {
		return
	}
	r.reasoning = normalizeReasoningEffortValue(effort)
}

func (r *UsageReporter) TrackHTTPClient(client *http.Client) *http.Client {
	if r == nil || client == nil {
		return client
	}
	tracked := *client
	transport := tracked.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	tracked.Transport = usageTTFTRoundTripper{
		base:     transport,
		reporter: r,
	}
	return &tracked
}

func (r *UsageReporter) ObserveResponse(resp *http.Response) {
	if r == nil || resp == nil || resp.Body == nil {
		return
	}
	r.StartResponseTTFT()
	resp.Body = &usageTTFTReadCloser{
		ReadCloser: resp.Body,
		mark: func() {
			r.MarkFirstResponseByte()
		},
	}
}

func (r *UsageReporter) StartResponseTTFT() {
	if r == nil {
		return
	}
	r.ttftMu.Lock()
	if !r.ttftSet && r.ttftStart.IsZero() {
		r.ttftStart = time.Now()
	}
	r.ttftMu.Unlock()
}

func (r *UsageReporter) MarkFirstResponseByte() {
	if r == nil {
		return
	}
	r.ttftMu.Lock()
	if r.ttftSet {
		r.ttftMu.Unlock()
		return
	}
	start := r.ttftStart
	r.ttftStart = time.Time{}
	r.ttftMu.Unlock()
	if start.IsZero() {
		return
	}
	r.setTTFT(time.Since(start))
}

// ObserveResponsesText records the first non-empty text delta, not a created,
// metadata, reasoning, or tool event. The clock includes preparation and retries
// within this executor call; it does not include client network latency.
func (r *UsageReporter) ObserveResponsesText(eventType string, payload []byte) {
	if r == nil || eventType != "response.output_text.delta" || r.requestedAt.IsZero() {
		return
	}
	r.ttftMu.RLock()
	observed := r.ttftSet
	r.ttftMu.RUnlock()
	if observed {
		return
	}
	delta := gjson.GetBytes(payload, "delta")
	if delta.Type == gjson.String && delta.String() != "" {
		r.setTTFT(time.Since(r.requestedAt))
	}
}

func (r *UsageReporter) buildAdditionalModelRecord(model string, detail usage.Detail) (usage.Record, bool) {
	if r == nil {
		return usage.Record{}, false
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return usage.Record{}, false
	}
	detail = normalizeUsageDetailTotalForProvider(r.provider, detail)
	if !hasNonZeroTokenUsage(detail) {
		return usage.Record{}, false
	}
	record := r.buildRecordForModel(model, detail, false, usage.Failure{}, nil)
	record.AdditionalModelUsage = true
	return record, true
}

func (r *UsageReporter) PublishFailure(ctx context.Context, errs ...error) {
	var err error
	if len(errs) > 0 {
		err = errs[0]
	}
	r.publishWithOutcome(ctx, usage.Detail{}, true, failFromErrors(errs...), err)
}

func (r *UsageReporter) PublishFailureWithError(ctx context.Context, err error) {
	r.publishWithOutcome(ctx, usage.Detail{}, true, failFromErrors(err), err)
}

func (r *UsageReporter) PublishFailureWithUsage(ctx context.Context, detail usage.Detail) {
	r.PublishFailureWithUsageAndError(ctx, detail, nil)
}

func (r *UsageReporter) PublishFailureWithUsageAndError(ctx context.Context, detail usage.Detail, err error) {
	r.publishWithOutcome(ctx, detail, true, failFromErrors(err), err)
}

func (r *UsageReporter) TrackFailure(ctx context.Context, errPtr *error) {
	if r == nil || errPtr == nil {
		return
	}
	if *errPtr != nil {
		r.PublishFailureWithError(ctx, *errPtr)
	}
}

func (r *UsageReporter) publishWithOutcome(ctx context.Context, detail usage.Detail, failed bool, fail usage.Failure, err error) {
	if r == nil {
		return
	}
	detail = normalizeUsageDetailTotalForProvider(r.provider, detail)
	r.once.Do(func() {
		r.publishRecord(ctx, r.buildRecordWithFailure(detail, failed, fail, err))
	})
}

func normalizeUsageDetailTotal(detail usage.Detail) usage.Detail {
	return normalizeUsageDetailTotalForProvider("", detail)
}

func normalizeUsageDetailTotalForProvider(provider string, detail usage.Detail) usage.Detail {
	if detail.TotalTokens == 0 {
		total := detail.InputTokens + detail.OutputTokens
		if !usageProviderReportsReasoningAsOutputDetail(provider) {
			total += detail.ReasoningTokens
		}
		if total > 0 {
			detail.TotalTokens = total
		}
	}
	return detail
}

func usageProviderReportsReasoningAsOutputDetail(provider string) bool {
	provider = strings.TrimSpace(provider)
	switch {
	case strings.EqualFold(provider, "codex"):
		return true
	case strings.EqualFold(provider, "openai"):
		return true
	default:
		return false
	}
}

func hasNonZeroTokenUsage(detail usage.Detail) bool {
	return detail.InputTokens != 0 ||
		detail.OutputTokens != 0 ||
		detail.ReasoningTokens != 0 ||
		detail.CachedTokens != 0 ||
		detail.CacheReadTokens != 0 ||
		detail.CacheCreationTokens != 0 ||
		detail.TotalTokens != 0
}

// ensurePublished guarantees that a usage record is emitted exactly once.
// It is safe to call multiple times; only the first call wins due to once.Do.
// This is used to ensure request counting even when upstream responses do not
// include any usage fields (tokens), especially for streaming paths.
func (r *UsageReporter) EnsurePublished(ctx context.Context) {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.publishRecord(ctx, r.buildRecordWithFailure(usage.Detail{}, false, usage.Failure{}, nil))
	})
}

func (r *UsageReporter) publishRecord(ctx context.Context, record usage.Record) {
	record.ResponseHeaders = internallogging.GetResponseHeaders(ctx)
	usage.PublishRecord(ctx, record)
}

func (r *UsageReporter) buildRecord(detail usage.Detail, failed bool, errs ...error) usage.Record {
	var err error
	if len(errs) > 0 {
		err = errs[0]
	}
	return r.buildRecordWithFailure(detail, failed, failFromErrors(err), err)
}

func (r *UsageReporter) buildRecordWithFailure(detail usage.Detail, failed bool, fail usage.Failure, err error) usage.Record {
	if r == nil {
		detail = normalizeUsageDetailTotal(detail)
		return usage.Record{Detail: detail, Failed: failed, Fail: fail, ErrorMessage: usageErrorMessage(err)}
	}
	detail = normalizeUsageDetailTotalForProvider(r.provider, detail)
	return r.buildRecordForModel(r.model, detail, failed, fail, err)
}

func (r *UsageReporter) buildRecordForModel(model string, detail usage.Detail, failed bool, fail usage.Failure, err error) usage.Record {
	if r == nil {
		return usage.Record{Model: model, Detail: detail, Failed: failed, Fail: fail, ErrorMessage: usageErrorMessage(err)}
	}
	sentModel := strings.TrimSpace(model)
	requestedModel := strings.TrimSpace(r.alias)
	responseModel := strings.TrimSpace(r.serverModel)
	var responseModelMismatch *bool
	if sentModel != "" && responseModel != "" {
		mismatch := !strings.EqualFold(sentModel, responseModel)
		responseModelMismatch = &mismatch
	}
	return usage.Record{
		Provider:                 r.provider,
		ExecutorType:             r.executorType,
		Model:                    sentModel,
		Alias:                    r.alias,
		RequestedModel:           r.alias,
		SessionID:                r.sessionID,
		ParentSessionID:          r.parentSessionID,
		ResponseModel:            r.serverModel,
		ModelMappingChain:        buildModelMappingChain(requestedModel, sentModel, responseModel),
		ResponseModelMismatch:    responseModelMismatch,
		ResponseModelConflict:    r.responseModelConflict,
		ReasoningIncluded:        r.reasoningIncluded,
		ModelReasoningEffort:     r.modelReasoningEffort,
		RequestedReasoningEffort: r.modelReasoningEffort,
		Source:                   r.source,
		APIKey:                   r.apiKey,
		AuthID:                   r.authID,
		AuthIndex:                r.authIndex,
		AuthType:                 r.authType,
		ReasoningEffort:          r.reasoning,
		UpstreamReasoningEffort:  r.reasoning,
		ServiceTier:              r.serviceTier,
		RequestServiceTier:       r.serviceTier,
		RequestedServiceTier:     r.serviceTier,
		ResponseServiceTier:      strings.TrimSpace(detail.ResponseServiceTier),
		Stream:                   r.stream,
		RequestedAt:              r.requestedAt,
		Latency:                  r.latency(),
		TTFT:                     r.ttftDuration(),
		Failed:                   failed,
		Fail:                     fail,
		ErrorMessage:             usageErrorMessage(err),
		Detail:                   detail,
	}
}

func buildModelMappingChain(models ...string) string {
	chain := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if len(chain) > 0 && strings.EqualFold(chain[len(chain)-1], model) {
			continue
		}
		chain = append(chain, model)
	}
	if len(chain) < 2 {
		return ""
	}
	return strings.Join(chain, "→")
}

func extractServiceTierFromPayload(payload []byte) string {
	if len(payload) == 0 {
		return usage.DefaultServiceTier
	}
	for _, path := range []string{"service_tier", "request.service_tier", "response.service_tier"} {
		serviceTier := strings.TrimSpace(gjson.GetBytes(payload, path).String())
		if serviceTier != "" {
			return serviceTier
		}
	}
	return usage.DefaultServiceTier
}

func failFromErrors(errs ...error) usage.Failure {
	for _, err := range errs {
		if err == nil {
			continue
		}
		fail := usage.Failure{Body: strings.TrimSpace(err.Error())}
		var truncated interface{ IsStreamTruncated() bool }
		if errors.As(err, &truncated) && truncated.IsStreamTruncated() {
			fail.Code = usage.FailureStreamTruncatedCode
		}
		var se interface{ StatusCode() int }
		if errors.As(err, &se) && se != nil {
			fail.StatusCode = se.StatusCode()
		}
		return fail
	}
	return usage.Failure{}
}

const maxUsageErrorMessageLen = 2000

func usageErrorMessage(err error) string {
	if err == nil {
		return ""
	}

	raw := strings.TrimSpace(err.Error())
	if raw == "" {
		return ""
	}

	message := strings.TrimSpace(SummarizeErrorBody("", []byte(raw)))
	if message == "" {
		message = raw
	}
	message = strings.Join(strings.Fields(message), " ")

	status := usageErrorStatusCode(err)
	if status > 0 {
		message = fmt.Sprintf("HTTP %d: %s", status, message)
	}

	if len(message) > maxUsageErrorMessageLen {
		message = truncateUsageErrorMessage(message, maxUsageErrorMessageLen)
	}
	return message
}

func truncateUsageErrorMessage(message string, maxLen int) string {
	runes := []rune(message)
	if len(runes) <= maxLen {
		return message
	}
	return strings.TrimSpace(string(runes[:maxLen])) + "..."
}

func usageErrorStatusCode(err error) int {
	type statusCoder interface{ StatusCode() int }
	var statusErr statusCoder
	if !errors.As(err, &statusErr) || statusErr == nil {
		return 0
	}
	status := statusErr.StatusCode()
	if status < 100 || status > 999 {
		return 0
	}
	return status
}

func normalizeReasoningEffortValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	switch {
	case strings.EqualFold(value, "minimal"):
		return "minimal"
	case strings.EqualFold(value, "low"):
		return "low"
	case strings.EqualFold(value, "medium"):
		return "medium"
	case strings.EqualFold(value, "high"):
		return "high"
	case strings.EqualFold(value, "xhigh"):
		return "xhigh"
	case strings.EqualFold(value, "auto"):
		return "auto"
	case strings.EqualFold(value, "adaptive"):
		return "adaptive"
	case strings.EqualFold(value, "enabled"):
		return "enabled"
	case strings.EqualFold(value, "disabled"):
		return "disabled"
	case strings.EqualFold(value, "none"):
		return "none"
	default:
		return strings.ToLower(value)
	}
}

func extractReasoningEffortFromPayload(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	// Every supported path contains either "effort" or "thinking". Most
	// requests contain neither, so prove absence with optimized byte searches
	// before asking gjson to traverse the full payload repeatedly. A backslash
	// keeps the slow path enabled because JSON object keys may use escapes.
	if !bytes.Contains(payload, []byte("effort")) &&
		!bytes.Contains(payload, []byte("thinking")) &&
		bytes.IndexByte(payload, '\\') < 0 {
		return ""
	}

	for _, path := range []string{
		"reasoning_effort",
		"reasoning.effort",
		"output_config.effort",
		"generationConfig.thinkingConfig.thinkingLevel",
		"request.generationConfig.thinkingConfig.thinkingLevel",
	} {
		if value := normalizeReasoningEffortValue(gjson.GetBytes(payload, path).String()); value != "" {
			return value
		}
	}

	for _, path := range []string{
		"thinking.budget_tokens",
		"generationConfig.thinkingConfig.thinkingBudget",
		"request.generationConfig.thinkingConfig.thinkingBudget",
	} {
		if result := gjson.GetBytes(payload, path); result.Exists() {
			budget := result.Int()
			if budget != 0 {
				return fmt.Sprintf("budget:%d", budget)
			}
		}
	}

	if value := normalizeReasoningEffortValue(gjson.GetBytes(payload, "thinking.type").String()); value != "" {
		return value
	}

	return ""
}

func (r *UsageReporter) latency() time.Duration {
	if r == nil || r.requestedAt.IsZero() {
		return 0
	}
	latency := time.Since(r.requestedAt)
	if latency < 0 {
		return 0
	}
	return latency
}

func (r *UsageReporter) setTTFT(ttft time.Duration) {
	if r == nil {
		return
	}
	if ttft < 0 {
		ttft = 0
	}
	r.ttftMu.Lock()
	if r.ttftSet {
		r.ttftMu.Unlock()
		return
	}
	r.ttft = ttft
	r.ttftSet = true
	r.ttftStart = time.Time{}
	r.ttftMu.Unlock()
}

func (r *UsageReporter) ttftDuration() time.Duration {
	if r == nil {
		return 0
	}
	r.ttftMu.RLock()
	defer r.ttftMu.RUnlock()
	return r.ttft
}

type usageTTFTRoundTripper struct {
	base     http.RoundTripper
	reporter *UsageReporter
}

func (t usageTTFTRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	t.reporter.StartResponseTTFT()
	resp, errRoundTrip := t.base.RoundTrip(req)
	if errRoundTrip != nil {
		return resp, errRoundTrip
	}
	t.reporter.ObserveResponse(resp)
	return resp, nil
}

type usageTTFTReadCloser struct {
	io.ReadCloser
	once sync.Once
	mark func()
}

func (r *usageTTFTReadCloser) Read(p []byte) (int, error) {
	if r == nil || r.ReadCloser == nil {
		return 0, io.ErrClosedPipe
	}
	n, errRead := r.ReadCloser.Read(p)
	if n > 0 && r.mark != nil {
		r.once.Do(r.mark)
	}
	return n, errRead
}

func APIKeyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	ginCtx, ok := ctx.Value("gin").(*gin.Context)
	if !ok || ginCtx == nil {
		return ""
	}
	for _, key := range []string{"userApiKey", "apiKey"} {
		v, exists := ginCtx.Get(key)
		if !exists {
			continue
		}
		switch value := v.(type) {
		case string:
			return value
		case fmt.Stringer:
			return value.String()
		default:
			return fmt.Sprintf("%v", value)
		}
	}
	return ""
}

func resolveUsageAPIKey(auth *cliproxyauth.Auth, ctxAPIKey string) string {
	if trimmed := strings.TrimSpace(ctxAPIKey); trimmed != "" {
		return trimmed
	}
	if auth != nil {
		if kind, value := auth.AccountInfo(); strings.EqualFold(strings.TrimSpace(kind), "api_key") {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
		if auth.Attributes != nil {
			if key := strings.TrimSpace(auth.Attributes["api_key"]); key != "" {
				return key
			}
		}
	}
	return ""
}

func resolveUsageSource(auth *cliproxyauth.Auth, ctxAPIKey string) string {
	if auth != nil {
		if _, value := auth.AccountInfo(); value != "" {
			return strings.TrimSpace(value)
		}
		if auth.Metadata != nil {
			if email, ok := auth.Metadata["email"].(string); ok {
				if trimmed := strings.TrimSpace(email); trimmed != "" {
					return trimmed
				}
			}
		}
		if auth.Attributes != nil {
			if key := strings.TrimSpace(auth.Attributes["api_key"]); key != "" {
				return key
			}
		}
	}
	if trimmed := strings.TrimSpace(ctxAPIKey); trimmed != "" {
		return trimmed
	}
	return ""
}

func resolveUsageAuthType(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	kind, _ := auth.AccountInfo()
	kind = strings.TrimSpace(kind)
	if kind == "api_key" {
		return "apikey"
	}
	return kind
}

// StreamUsageBuffer keeps the latest usage detail observed in a stream.
type StreamUsageBuffer struct {
	detail usage.Detail
	ok     bool
}

var (
	openAIStreamUsageMarker       = []byte(`"usage"`)
	openAIStreamServiceTierMarker = []byte(`"service_tier"`)
)

// Observe records detail when ok is true, allowing the final stream usage to win.
func (b *StreamUsageBuffer) Observe(detail usage.Detail, ok bool) {
	if b == nil || !ok {
		return
	}
	if b.ok && !hasNonZeroTokenUsage(detail) && hasStructuredUsageDetail(detail) {
		detail.InputTokens = b.detail.InputTokens
		detail.OutputTokens = b.detail.OutputTokens
		detail.ReasoningTokens = b.detail.ReasoningTokens
		detail.CachedTokens = b.detail.CachedTokens
		detail.CacheReadTokens = b.detail.CacheReadTokens
		detail.CacheCreationTokens = b.detail.CacheCreationTokens
		detail.TotalTokens = b.detail.TotalTokens
	}
	responseServiceTier := strings.TrimSpace(detail.ResponseServiceTier)
	if responseServiceTier == "" || hasNonZeroTokenUsage(detail) {
		preservedTier := b.detail.ResponseServiceTier
		b.detail = detail
		if b.detail.ResponseServiceTier == "" {
			b.detail.ResponseServiceTier = preservedTier
		}
	} else {
		b.detail.ResponseServiceTier = responseServiceTier
	}
	b.ok = true
}

func hasStructuredUsageDetail(detail usage.Detail) bool {
	return detail.CacheDetails != nil || detail.ToolUsageDetails != nil || detail.CostDetails != nil ||
		detail.Iterations != nil || detail.MediaCounts != nil || detail.ImageDetails != nil ||
		detail.RequestedImageDetails != nil || detail.ImageCount != nil || detail.WebSearchRequests != nil ||
		detail.TextInputTokens != nil || detail.ImageInputTokens != nil || detail.AudioInputTokens != nil ||
		detail.VideoInputTokens != nil || detail.FileInputTokens != nil || detail.CachedTextTokens != nil ||
		detail.CachedImageTokens != nil || detail.CachedAudioTokens != nil || detail.TextOutputTokens != nil ||
		detail.ImageOutputTokens != nil || detail.AudioOutputTokens != nil
}

// ObserveOpenAIStream records response-tier state and the latest usage from an
// OpenAI-style stream while avoiding JSON parsing for irrelevant chunks.
func (b *StreamUsageBuffer) ObserveOpenAIStream(line []byte) {
	if b == nil {
		return
	}
	payload := jsonPayload(line)
	if len(payload) == 0 {
		return
	}

	hasUsageCandidate := bytes.Contains(payload, openAIStreamUsageMarker)
	needTier := b.detail.ResponseServiceTier == "" || hasUsageCandidate
	hasTierCandidate := needTier && bytes.Contains(payload, openAIStreamServiceTierMarker)
	if !hasUsageCandidate && !hasTierCandidate {
		return
	}
	if !gjson.ValidBytes(payload) {
		return
	}

	detail := usage.Detail{}
	usageOK := false
	if hasUsageCandidate {
		usageNode := gjson.GetBytes(payload, "usage")
		if hasOpenAIStyleUsageTokenFields(usageNode) {
			detail = parseOpenAIStyleUsageNode(usageNode)
			usageOK = true
		}
	}
	if hasTierCandidate {
		detail.ResponseServiceTier = extractResponseServiceTierFromValidJSON(payload)
	}
	b.Observe(detail, usageOK || detail.ResponseServiceTier != "")
}

// Publish emits the latest observed usage detail, if any.
func (b *StreamUsageBuffer) Publish(ctx context.Context, reporter *UsageReporter) bool {
	if b == nil || !b.ok || reporter == nil {
		return false
	}
	reporter.Publish(ctx, b.detail)
	return true
}

// Detail returns the latest observed usage detail.
func (b *StreamUsageBuffer) Detail() (usage.Detail, bool) {
	if b == nil || !b.ok {
		return usage.Detail{}, false
	}
	return b.detail, true
}

func parseGeminiFamilyUsageDetail(node gjson.Result) usage.Detail {
	promptTokens := firstExistingInt(node, "promptTokenCount", "prompt_token_count")
	toolUseTokens := firstExistingInt(node, "toolUsePromptTokenCount", "tool_use_prompt_token_count")
	detail := usage.Detail{
		InputTokens:     promptTokens + toolUseTokens,
		OutputTokens:    firstExistingInt(node, "candidatesTokenCount", "candidates_token_count"),
		ReasoningTokens: firstExistingInt(node, "thoughtsTokenCount", "thoughts_token_count"),
		TotalTokens:     firstExistingInt(node, "totalTokenCount", "total_token_count"),
		CachedTokens:    firstExistingInt(node, "cachedContentTokenCount", "cached_content_token_count"),
	}
	detail.CacheReadTokens = detail.CachedTokens
	if detail.TotalTokens == 0 {
		detail.TotalTokens = detail.InputTokens + detail.OutputTokens + detail.ReasoningTokens
	}
	if tier := strings.TrimSpace(firstExistingString(node, "serviceTier", "service_tier")); tier != "" {
		detail.ResponseServiceTier = tier
		detail.UpstreamServiceTier = tier
	}
	if tier := strings.TrimSpace(firstExistingString(node, "trafficType", "traffic_type")); tier != "" {
		detail.UpstreamServiceTier = tier
		if detail.ResponseServiceTier == "" {
			detail.ResponseServiceTier = tier
		}
	}
	if toolUseTokens > 0 {
		detail.ToolUsageDetails = &usage.ToolUsageDetails{Extra: map[string]int64{"tool_use_prompt_tokens": toolUseTokens}}
	}
	parseGeminiModalityUsage(node, &detail)
	return detail
}

func firstExistingInt(node gjson.Result, paths ...string) int64 {
	for _, path := range paths {
		if value := node.Get(path); value.Exists() {
			return value.Int()
		}
	}
	return 0
}

func firstExistingString(node gjson.Result, paths ...string) string {
	for _, path := range paths {
		if value := node.Get(path); value.Exists() && value.Type == gjson.String {
			return value.String()
		}
	}
	return ""
}

func parseGeminiModalityUsage(node gjson.Result, detail *usage.Detail) {
	if detail == nil {
		return
	}
	parse := func(value gjson.Result, apply func(string, int64)) {
		if !value.IsArray() {
			return
		}
		value.ForEach(func(_, item gjson.Result) bool {
			modality := strings.ToUpper(strings.TrimSpace(item.Get("modality").String()))
			tokenCount := item.Get("tokenCount")
			if !tokenCount.Exists() {
				tokenCount = item.Get("token_count")
			}
			if modality != "" && tokenCount.Exists() {
				apply(modality, tokenCount.Int())
			}
			return true
		})
	}
	prompt := firstExistingUsageNode(node, "promptTokensDetails", "prompt_tokens_details")
	tool := firstExistingUsageNode(node, "toolUsePromptTokensDetails", "tool_use_prompt_tokens_details")
	cache := firstExistingUsageNode(node, "cacheTokensDetails", "cache_tokens_details")
	candidates := firstExistingUsageNode(node, "candidatesTokensDetails", "candidates_tokens_details")
	inputTotals := map[string]int64{}
	parse(prompt, func(modality string, count int64) { inputTotals[modality] += count })
	parse(tool, func(modality string, count int64) { inputTotals[modality] += count })
	applyInputModalities(detail, inputTotals)
	cachedTotals := map[string]int64{}
	parse(cache, func(modality string, count int64) { cachedTotals[modality] += count })
	applyCachedModalities(detail, cachedTotals)
	outputTotals := map[string]int64{}
	parse(candidates, func(modality string, count int64) { outputTotals[modality] += count })
	applyOutputModalities(detail, outputTotals)
}

func applyInputModalities(detail *usage.Detail, totals map[string]int64) {
	if count, ok := totals["TEXT"]; ok {
		detail.TextInputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["IMAGE"]; ok {
		detail.ImageInputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["AUDIO"]; ok {
		detail.AudioInputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["VIDEO"]; ok {
		detail.VideoInputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["DOCUMENT"]; ok {
		detail.FileInputTokens = usage.Int64Ptr(count)
	}
}

func applyCachedModalities(detail *usage.Detail, totals map[string]int64) {
	if count, ok := totals["TEXT"]; ok {
		detail.CachedTextTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["IMAGE"]; ok {
		detail.CachedImageTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["AUDIO"]; ok {
		detail.CachedAudioTokens = usage.Int64Ptr(count)
	}
}

func applyOutputModalities(detail *usage.Detail, totals map[string]int64) {
	if count, ok := totals["TEXT"]; ok {
		detail.TextOutputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["IMAGE"]; ok {
		detail.ImageOutputTokens = usage.Int64Ptr(count)
	}
	if count, ok := totals["AUDIO"]; ok {
		detail.AudioOutputTokens = usage.Int64Ptr(count)
	}
}

func hasGeminiFamilyUsageTokenFields(node gjson.Result) bool {
	return node.Get("promptTokenCount").Exists() ||
		node.Get("prompt_token_count").Exists() ||
		node.Get("toolUsePromptTokenCount").Exists() ||
		node.Get("tool_use_prompt_token_count").Exists() ||
		node.Get("candidatesTokenCount").Exists() ||
		node.Get("candidates_token_count").Exists() ||
		node.Get("thoughtsTokenCount").Exists() ||
		node.Get("thoughts_token_count").Exists() ||
		node.Get("totalTokenCount").Exists() ||
		node.Get("total_token_count").Exists() ||
		node.Get("cachedContentTokenCount").Exists() ||
		node.Get("cached_content_token_count").Exists() ||
		node.Get("promptTokensDetails").Exists() ||
		node.Get("prompt_tokens_details").Exists()
}

func firstExistingUsageNode(root gjson.Result, paths ...string) gjson.Result {
	for _, path := range paths {
		node := root.Get(path)
		if node.Exists() {
			return node
		}
	}
	return gjson.Result{}
}

func ParseGeminiCLIUsage(data []byte) usage.Detail {
	root := gjson.ParseBytes(data)
	node := firstExistingUsageNode(root,
		"response.usageMetadata", "response.usage_metadata",
		"usageMetadata", "usage_metadata")
	if !node.Exists() {
		return usage.Detail{}
	}
	return parseGeminiFamilyUsageDetail(node)
}

// ParseInteractionsUsage extracts native Google Interactions token accounting.
func ParseInteractionsUsage(data []byte) usage.Detail {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return usage.Detail{}
	}
	root := gjson.ParseBytes(data)
	node := gjson.Result{}
	for _, path := range []string{
		"usage", "total_usage", "metadata.total_usage", "metadata.usage",
		"usageMetadata", "usage_metadata", "interaction.usage",
		"interaction.total_usage", "interaction.metadata.total_usage",
	} {
		if value := root.Get(path); value.Exists() {
			node = value
			break
		}
	}
	if !node.Exists() {
		return usage.Detail{}
	}
	firstInt := func(paths ...string) int64 {
		for _, path := range paths {
			if value := node.Get(path); value.Exists() {
				return value.Int()
			}
		}
		return 0
	}
	toolTokens := firstInt("tool_use_tokens", "total_tool_use_tokens", "toolUseTokens", "totalToolUseTokens")
	detail := usage.Detail{
		InputTokens:         firstInt("input_tokens", "prompt_tokens", "total_input_tokens") + toolTokens,
		OutputTokens:        firstInt("output_tokens", "completion_tokens", "total_output_tokens"),
		ReasoningTokens:     firstInt("reasoning_tokens", "thoughtsTokenCount", "total_thought_tokens"),
		CachedTokens:        firstInt("cached_tokens", "cachedContentTokenCount", "total_cached_tokens"),
		CacheReadTokens:     firstInt("cache_read_tokens", "cacheReadTokens"),
		CacheCreationTokens: firstInt("cache_creation_tokens", "cacheCreationTokens", "cache_write_tokens", "cacheWriteTokens"),
		TotalTokens:         firstInt("total_tokens", "totalTokenCount"),
	}
	if detail.CacheReadTokens == 0 && detail.CachedTokens > 0 {
		detail.CacheReadTokens = detail.CachedTokens
	}
	if detail.TotalTokens == 0 {
		detail.TotalTokens = detail.InputTokens + detail.OutputTokens + detail.ReasoningTokens
	}
	for _, path := range []string{"response.service_tier", "service_tier", "interaction.service_tier"} {
		if tier := strings.TrimSpace(root.Get(path).String()); tier != "" {
			detail.ResponseServiceTier = tier
			break
		}
	}
	return detail
}

// ParseInteractionsStreamUsage extracts usage from one Interactions SSE data frame.
func ParseInteractionsStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 {
		payload = line
	}
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	detail := ParseInteractionsUsage(payload)
	if detail.InputTokens == 0 && detail.OutputTokens == 0 && detail.CachedTokens == 0 && detail.TotalTokens == 0 {
		return usage.Detail{}, false
	}
	return detail, true
}

func ParseGeminiUsage(data []byte) usage.Detail {
	root := gjson.ParseBytes(data)
	node := firstExistingUsageNode(root, "usageMetadata", "usage_metadata")
	if !node.Exists() {
		return usage.Detail{}
	}
	return parseGeminiFamilyUsageDetail(node)
}

func ParseGeminiStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	root := gjson.ParseBytes(payload)
	node := firstExistingUsageNode(root, "usageMetadata", "usage_metadata")
	if !node.Exists() || !hasGeminiFamilyUsageTokenFields(node) {
		return usage.Detail{}, false
	}
	return parseGeminiFamilyUsageDetail(node), true
}

func ParseGeminiCLIStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	node := firstExistingUsageNode(gjson.ParseBytes(payload),
		"response.usageMetadata", "response.usage_metadata",
		"usageMetadata", "usage_metadata")
	if !node.Exists() || !hasGeminiFamilyUsageTokenFields(node) {
		return usage.Detail{}, false
	}
	return parseGeminiFamilyUsageDetail(node), true
}

func ParseAntigravityUsage(data []byte) usage.Detail {
	root := gjson.ParseBytes(data)
	node := firstExistingUsageNode(root, "response.usageMetadata", "usageMetadata", "usage_metadata")
	if !node.Exists() {
		return usage.Detail{}
	}
	return parseGeminiFamilyUsageDetail(node)
}

func ParseAntigravityStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	node := firstExistingUsageNode(gjson.ParseBytes(payload),
		"response.usageMetadata", "usageMetadata", "usage_metadata")
	if !node.Exists() || !hasGeminiFamilyUsageTokenFields(node) {
		return usage.Detail{}, false
	}
	return parseGeminiFamilyUsageDetail(node), true
}

func ParseCodexUsage(data []byte) (usage.Detail, bool) {
	responseServiceTier := extractResponseServiceTier(data)
	usageNode := gjson.ParseBytes(data).Get("response.usage")
	if !hasOpenAIStyleUsageTokenFields(usageNode) {
		if responseServiceTier == "" {
			return usage.Detail{}, false
		}
		return usage.Detail{ResponseServiceTier: responseServiceTier}, true
	}
	detail := parseOpenAIStyleUsageNode(usageNode)
	detail.ResponseServiceTier = responseServiceTier
	return detail, true
}

func ParseCodexImageToolUsage(data []byte) (usage.Detail, bool) {
	usageNode := gjson.ParseBytes(data).Get("response.tool_usage.image_gen")
	if !hasOpenAIStyleUsageTokenFields(usageNode) {
		return usage.Detail{}, false
	}
	return parseOpenAIStyleUsageNode(usageNode), true
}

func ParseOpenAIUsage(data []byte) usage.Detail {
	responseServiceTier := extractResponseServiceTier(data)
	usageNode := gjson.ParseBytes(data).Get("usage")
	if !hasOpenAIStyleUsageTokenFields(usageNode) {
		return usage.Detail{ResponseServiceTier: responseServiceTier}
	}
	detail := parseOpenAIStyleUsageNode(usageNode)
	detail.ResponseServiceTier = responseServiceTier
	return detail
}

func hasOpenAIStyleUsageTokenFields(usageNode gjson.Result) bool {
	if !usageNode.Exists() || !usageNode.IsObject() {
		return false
	}
	return usageNode.Get("prompt_tokens").Exists() ||
		usageNode.Get("input_tokens").Exists() ||
		usageNode.Get("completion_tokens").Exists() ||
		usageNode.Get("output_tokens").Exists() ||
		usageNode.Get("total_tokens").Exists() ||
		usageNode.Get("cached_input_tokens").Exists() ||
		usageNode.Get("cache_read_input_tokens").Exists() ||
		usageNode.Get("cache_creation_input_tokens").Exists() ||
		usageNode.Get("reasoning_output_tokens").Exists() ||
		usageNode.Get("prompt_tokens_details.cached_tokens").Exists() ||
		usageNode.Get("prompt_tokens_details.cache_creation_tokens").Exists() ||
		usageNode.Get("input_tokens_details.cached_tokens").Exists() ||
		usageNode.Get("input_tokens_details.cache_creation_tokens").Exists() ||
		usageNode.Get("completion_tokens_details.reasoning_tokens").Exists() ||
		usageNode.Get("output_tokens_details.reasoning_tokens").Exists() ||
		usageNode.Get("prompt_tokens_details").Exists() ||
		usageNode.Get("input_tokens_details").Exists() ||
		usageNode.Get("completion_tokens_details").Exists() ||
		usageNode.Get("output_tokens_details").Exists() ||
		usageNode.Get("server_side_tool_usage_details").Exists() ||
		usageNode.Get("server_side_tool_usage").Exists() ||
		usageNode.Get("cost").Exists() ||
		usageNode.Get("iterations").Exists()
}

func parseOpenAIStyleUsageNode(usageNode gjson.Result) usage.Detail {
	inputNode := usageNode.Get("prompt_tokens")
	if !inputNode.Exists() {
		inputNode = usageNode.Get("input_tokens")
	}
	outputNode := usageNode.Get("completion_tokens")
	if !outputNode.Exists() {
		outputNode = usageNode.Get("output_tokens")
	}
	detail := usage.Detail{
		InputTokens:  inputNode.Int(),
		OutputTokens: outputNode.Int(),
		TotalTokens:  usageNode.Get("total_tokens").Int(),
	}
	cached := usageNode.Get("prompt_tokens_details.cached_tokens")
	if !cached.Exists() {
		cached = usageNode.Get("input_tokens_details.cached_tokens")
	}
	if !cached.Exists() {
		cached = usageNode.Get("cached_input_tokens")
	}
	if !cached.Exists() {
		cached = usageNode.Get("cache_read_input_tokens")
	}
	if cached.Exists() {
		detail.CachedTokens = cached.Int()
		detail.CacheReadTokens = detail.CachedTokens
	}
	cacheCreation := usageNode.Get("prompt_tokens_details.cache_creation_tokens")
	if !cacheCreation.Exists() {
		cacheCreation = usageNode.Get("input_tokens_details.cache_creation_tokens")
	}
	if !cacheCreation.Exists() {
		cacheCreation = usageNode.Get("cache_creation_input_tokens")
	}
	if cacheCreation.Exists() {
		detail.CacheCreationTokens = cacheCreation.Int()
	}
	reasoning := usageNode.Get("completion_tokens_details.reasoning_tokens")
	if !reasoning.Exists() {
		reasoning = usageNode.Get("output_tokens_details.reasoning_tokens")
	}
	if !reasoning.Exists() {
		reasoning = usageNode.Get("reasoning_output_tokens")
	}
	if reasoning.Exists() {
		detail.ReasoningTokens = reasoning.Int()
	}
	if detail.TotalTokens == 0 {
		detail.TotalTokens = detail.InputTokens + detail.OutputTokens
	}
	applyOpenAIStructuredUsage(usageNode, &detail)
	return detail
}

func applyOpenAIStructuredUsage(usageNode gjson.Result, detail *usage.Detail) {
	if detail == nil || !usageNode.Exists() {
		return
	}
	inputDetails := firstExistingUsageNode(usageNode, "prompt_tokens_details", "input_tokens_details")
	outputDetails := firstExistingUsageNode(usageNode, "completion_tokens_details", "output_tokens_details")
	if inputDetails.Exists() {
		detail.TextInputTokens = optionalInt64(inputDetails, "text_tokens", "text_token_count")
		detail.ImageInputTokens = optionalInt64(inputDetails, "image_tokens", "image_token_count")
		detail.AudioInputTokens = optionalInt64(inputDetails, "audio_tokens", "audio_token_count")
		detail.VideoInputTokens = optionalInt64(inputDetails, "video_tokens", "video_token_count")
		detail.FileInputTokens = optionalInt64(inputDetails, "file_tokens", "file_token_count")
		detail.CachedTextTokens = optionalInt64(inputDetails, "cached_text_tokens")
		detail.CachedImageTokens = optionalInt64(inputDetails, "cached_image_tokens")
		detail.CachedAudioTokens = optionalInt64(inputDetails, "cached_audio_tokens")
	}
	if outputDetails.Exists() {
		detail.TextOutputTokens = optionalInt64(outputDetails, "text_tokens", "text_token_count")
		detail.ImageOutputTokens = optionalInt64(outputDetails, "image_tokens", "image_token_count")
		detail.AudioOutputTokens = optionalInt64(outputDetails, "audio_tokens", "audio_token_count")
		detail.AcceptedPredictionTokens = optionalInt64(outputDetails, "accepted_prediction_tokens")
		detail.RejectedPredictionTokens = optionalInt64(outputDetails, "rejected_prediction_tokens")
	}
	if cacheCreation := optionalInt64(usageNode, "cache_creation_input_tokens"); cacheCreation != nil {
		detail.CacheCreationTokens = *cacheCreation
	}
	if webSearch := optionalInt64(usageNode, "web_search_requests", "web_search_calls"); webSearch != nil {
		ensureToolUsageDetails(detail).WebSearchCalls = webSearch
		detail.WebSearchRequests = usage.CloneInt64Ptr(webSearch)
	}
	if sources := optionalInt64(usageNode, "num_sources_used"); sources != nil {
		ensureToolUsageDetails(detail).NumSourcesUsed = sources
	}
	if imageCount := optionalInt64(usageNode, "image_count", "images_generated"); imageCount != nil {
		detail.ImageCount = imageCount
	}
	applyOpenAIServerToolUsage(usageNode.Get("server_side_tool_usage_details"), detail)
	applyOpenAIServerToolUsage(usageNode.Get("server_side_tool_usage"), detail)
	applyCostDetails(usageNode, detail)
	if speed := strings.TrimSpace(firstExistingString(usageNode, "speed")); speed != "" {
		detail.Speed = speed
	}
	if geo := strings.TrimSpace(firstExistingString(usageNode, "inference_geo", "inferenceGeo")); geo != "" {
		detail.InferenceGeo = geo
	}
	if iterations := parseUsageIterations(usageNode.Get("iterations")); len(iterations) > 0 {
		detail.Iterations = usage.IterationsPtr(iterations)
	}
}

func optionalInt64(node gjson.Result, paths ...string) *int64 {
	for _, path := range paths {
		if value := node.Get(path); value.Exists() && value.Type == gjson.Number {
			return usage.Int64Ptr(value.Int())
		}
	}
	return nil
}

func ensureToolUsageDetails(detail *usage.Detail) *usage.ToolUsageDetails {
	if detail.ToolUsageDetails == nil {
		detail.ToolUsageDetails = &usage.ToolUsageDetails{}
	}
	return detail.ToolUsageDetails
}

func applyOpenAIServerToolUsage(node gjson.Result, detail *usage.Detail) {
	if detail == nil || !node.Exists() || !node.IsObject() {
		return
	}
	node.ForEach(func(key, value gjson.Result) bool {
		if value.Type != gjson.Number {
			return true
		}
		name := strings.ToLower(strings.TrimSpace(key.String()))
		tool := ensureToolUsageDetails(detail)
		count := usage.Int64Ptr(value.Int())
		switch name {
		case "web_search", "web_search_calls":
			tool.WebSearchCalls = count
			detail.WebSearchRequests = usage.CloneInt64Ptr(count)
		case "web_fetch", "web_fetch_calls":
			tool.WebFetchCalls = count
		case "x_search", "x_search_calls":
			tool.XSearchCalls = count
		case "code_execution", "code_execution_calls":
			tool.CodeExecutionCalls = count
		case "file_search", "file_search_calls":
			tool.FileSearchCalls = count
		case "mcp", "mcp_calls":
			tool.MCPCalls = count
		case "document_search", "document_search_calls":
			tool.DocumentSearchCalls = count
		case "image_generation", "image_generation_calls":
			tool.ImageGenerationCalls = count
		default:
			if tool.Extra == nil {
				tool.Extra = make(map[string]int64)
			}
			tool.Extra[name] = value.Int()
		}
		return true
	})
}

func applyCostDetails(node gjson.Result, detail *usage.Detail) {
	if detail == nil || !node.Exists() {
		return
	}
	cost := &usage.CostDetails{
		Cost:                             optionalFloat64(node, "cost"),
		CostInUSDTicks:                   optionalInt64(node, "cost_in_usd_ticks"),
		IsBYOK:                           optionalBool(node, "is_byok"),
		UpstreamInferenceCost:            optionalFloat64(node, "upstream_inference_cost"),
		UpstreamInferencePromptCost:      optionalFloat64(node, "upstream_inference_prompt_cost"),
		UpstreamInferenceCompletionsCost: optionalFloat64(node, "upstream_inference_completions_cost"),
	}
	if cost.Cost != nil || cost.CostInUSDTicks != nil || cost.IsBYOK != nil || cost.UpstreamInferenceCost != nil || cost.UpstreamInferencePromptCost != nil || cost.UpstreamInferenceCompletionsCost != nil {
		detail.CostDetails = cost
	}
}

func optionalFloat64(node gjson.Result, paths ...string) *float64 {
	for _, path := range paths {
		if value := node.Get(path); value.Exists() && value.Type == gjson.Number {
			return usage.Float64Ptr(value.Float())
		}
	}
	return nil
}

func optionalBool(node gjson.Result, paths ...string) *bool {
	for _, path := range paths {
		if value := node.Get(path); value.Exists() && (value.Type == gjson.True || value.Type == gjson.False) {
			return usage.BoolPtr(value.Bool())
		}
	}
	return nil
}

func parseUsageIterations(node gjson.Result) []usage.IterationUsage {
	if !node.IsArray() {
		return nil
	}
	items := make([]usage.IterationUsage, 0, len(node.Array()))
	node.ForEach(func(_, item gjson.Result) bool {
		iteration := usage.IterationUsage{
			Type:                     firstExistingString(item, "type"),
			Model:                    firstExistingString(item, "model"),
			InputTokens:              optionalInt64(item, "input_tokens"),
			OutputTokens:             optionalInt64(item, "output_tokens"),
			ThinkingTokens:           optionalInt64(item, "thinking_tokens"),
			ReasoningTokens:          optionalInt64(item, "reasoning_tokens"),
			CacheReadInputTokens:     optionalInt64(item, "cache_read_input_tokens"),
			CacheCreationInputTokens: optionalInt64(item, "cache_creation_input_tokens"),
			CacheCreation5mTokens:    optionalInt64(item, "cache_creation_5m_tokens"),
			CacheCreation1hTokens:    optionalInt64(item, "cache_creation_1h_tokens"),
		}
		if cache := parseClaudeCacheCreationDetails(item.Get("cache_creation")); cache != nil {
			iteration.CacheCreation = cache
		}
		items = append(items, iteration)
		return true
	})
	return items
}

func ParseOpenAIStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	responseServiceTier := extractResponseServiceTierFromValidJSON(payload)
	usageNode := gjson.GetBytes(payload, "usage")
	if !hasOpenAIStyleUsageTokenFields(usageNode) {
		if responseServiceTier == "" {
			return usage.Detail{}, false
		}
		return usage.Detail{ResponseServiceTier: responseServiceTier}, true
	}
	detail := parseOpenAIStyleUsageNode(usageNode)
	detail.ResponseServiceTier = responseServiceTier
	return detail, true
}

func extractResponseServiceTier(payload []byte) string {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return ""
	}
	return extractResponseServiceTierFromValidJSON(payload)
}

func extractResponseServiceTierFromValidJSON(payload []byte) string {
	for _, path := range []string{"response.service_tier", "service_tier"} {
		if tier := strings.TrimSpace(gjson.GetBytes(payload, path).String()); tier != "" {
			return tier
		}
	}
	return ""
}

func ParseClaudeUsage(data []byte) usage.Detail {
	usageNode := gjson.ParseBytes(data).Get("usage")
	return parseClaudeUsageNode(usageNode)
}

func ParseClaudeStreamUsage(line []byte) (usage.Detail, bool) {
	payload := jsonPayload(line)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return usage.Detail{}, false
	}
	usageNode := gjson.GetBytes(payload, "usage")
	if !usageNode.Exists() {
		return usage.Detail{}, false
	}
	detail := parseClaudeUsageNode(usageNode)
	if usageDetailIsZero(detail) {
		return usage.Detail{}, false
	}
	return detail, true
}

func parseClaudeUsageNode(usageNode gjson.Result) usage.Detail {
	if !usageNode.Exists() {
		return usage.Detail{}
	}
	uncachedInputTokens := usageNode.Get("input_tokens").Int()
	cacheReadTokens := usageNode.Get("cache_read_input_tokens").Int()
	cacheCreationTokens := usageNode.Get("cache_creation_input_tokens").Int()
	detail := usage.Detail{
		InputTokens:         uncachedInputTokens + cacheReadTokens + cacheCreationTokens,
		OutputTokens:        usageNode.Get("output_tokens").Int(),
		CachedTokens:        cacheReadTokens,
		CacheReadTokens:     cacheReadTokens,
		CacheCreationTokens: cacheCreationTokens,
	}
	if detail.CachedTokens == 0 {
		detail.CachedTokens = detail.CacheCreationTokens
	}
	detail.TotalTokens = detail.InputTokens + detail.OutputTokens
	detail.CacheCreation5mTokens = optionalInt64(usageNode, "cache_creation_5m_input_tokens", "cache_creation_5m_tokens")
	detail.CacheCreation1hTokens = optionalInt64(usageNode, "cache_creation_1h_input_tokens", "cache_creation_1h_tokens")
	if cacheDetails := parseClaudeCacheCreationDetails(usageNode.Get("cache_creation")); cacheDetails != nil {
		detail.CacheDetails = cacheDetails
		if cacheDetails.Ephemeral5mInputTokens != nil {
			detail.CacheCreation5mTokens = usage.CloneInt64Ptr(cacheDetails.Ephemeral5mInputTokens)
		}
		if cacheDetails.Ephemeral30mInputTokens != nil {
			detail.CacheCreation30mTokens = usage.CloneInt64Ptr(cacheDetails.Ephemeral30mInputTokens)
		}
		if cacheDetails.Ephemeral1hInputTokens != nil {
			detail.CacheCreation1hTokens = usage.CloneInt64Ptr(cacheDetails.Ephemeral1hInputTokens)
		}
		if cacheDetails.Ephemeral12hInputTokens != nil {
			detail.CacheCreation12hTokens = usage.CloneInt64Ptr(cacheDetails.Ephemeral12hInputTokens)
		}
	}
	if serverTools := usageNode.Get("server_tool_use"); serverTools.Exists() && serverTools.IsObject() {
		if count := optionalInt64(serverTools, "web_search_requests", "web_search_calls"); count != nil {
			ensureToolUsageDetails(&detail).WebSearchCalls = count
			detail.WebSearchRequests = usage.CloneInt64Ptr(count)
		}
		if count := optionalInt64(serverTools, "web_fetch_requests", "web_fetch_calls"); count != nil {
			ensureToolUsageDetails(&detail).WebFetchCalls = count
		}
	}
	if iterations := parseUsageIterations(usageNode.Get("iterations")); len(iterations) > 0 {
		detail.Iterations = usage.IterationsPtr(iterations)
	}
	if speed := strings.TrimSpace(firstExistingString(usageNode, "speed")); speed != "" {
		detail.Speed = speed
	}
	if geo := strings.TrimSpace(firstExistingString(usageNode, "inference_geo", "inferenceGeo")); geo != "" {
		detail.InferenceGeo = geo
	}
	return detail
}

func parseClaudeCacheCreationDetails(node gjson.Result) *usage.CacheDetails {
	if !node.Exists() || !node.IsObject() {
		return nil
	}
	details := &usage.CacheDetails{ByTTL: map[string]int64{}}
	details.Ephemeral5mInputTokens = optionalInt64(node, "ephemeral_5m_input_tokens")
	details.Ephemeral30mInputTokens = optionalInt64(node, "ephemeral_30m_input_tokens")
	details.Ephemeral1hInputTokens = optionalInt64(node, "ephemeral_1h_input_tokens")
	details.Ephemeral12hInputTokens = optionalInt64(node, "ephemeral_12h_input_tokens")
	for ttl, value := range map[string]*int64{
		"5m":  details.Ephemeral5mInputTokens,
		"30m": details.Ephemeral30mInputTokens,
		"1h":  details.Ephemeral1hInputTokens,
		"12h": details.Ephemeral12hInputTokens,
	} {
		if value != nil {
			details.ByTTL[ttl] = *value
		}
	}
	if len(details.ByTTL) == 0 {
		details.ByTTL = nil
	}
	if details.Ephemeral5mInputTokens == nil && details.Ephemeral30mInputTokens == nil && details.Ephemeral1hInputTokens == nil && details.Ephemeral12hInputTokens == nil {
		return nil
	}
	return details
}

func usageDetailIsZero(detail usage.Detail) bool {
	return detail.InputTokens == 0 &&
		detail.OutputTokens == 0 &&
		detail.ReasoningTokens == 0 &&
		detail.CachedTokens == 0 &&
		detail.CacheReadTokens == 0 &&
		detail.CacheCreationTokens == 0 &&
		detail.TotalTokens == 0 &&
		detail.CacheDetails == nil &&
		detail.ToolUsageDetails == nil &&
		detail.Iterations == nil &&
		detail.CostDetails == nil
}

var stopChunkWithoutUsage sync.Map

var (
	usageMetadataJSONKey    = []byte(`"usageMetadata"`)
	cpaUsageMetadataJSONKey = []byte(`"cpaUsageMetadata"`)
)

func rememberStopWithoutUsage(traceID string) {
	stopChunkWithoutUsage.Store(traceID, struct{}{})
	time.AfterFunc(10*time.Minute, func() { stopChunkWithoutUsage.Delete(traceID) })
}

// FilterSSEUsageMetadata removes usageMetadata from SSE events that are not
// terminal (finishReason != "stop"). Stop chunks are left untouched.
func FilterSSEUsageMetadata(payload []byte) []byte {
	if len(payload) == 0 {
		return payload
	}

	modified := false
	foundData := false
	var output []byte
	for offset := 0; offset < len(payload); {
		lineStart := offset
		lineEnd := len(payload)
		hasNewline := false
		if idx := bytes.IndexByte(payload[offset:], '\n'); idx >= 0 {
			lineEnd = offset + idx
			offset = lineEnd + 1
			hasNewline = true
		} else {
			offset = len(payload)
		}
		line := payload[lineStart:lineEnd]
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || !bytes.HasPrefix(trimmed, []byte("data:")) {
			if modified {
				output = appendSSELine(output, line, hasNewline)
			}
			continue
		}
		foundData = true
		dataIdx := bytes.Index(line, []byte("data:"))
		if dataIdx < 0 {
			if modified {
				output = appendSSELine(output, line, hasNewline)
			}
			continue
		}
		rawJSON := bytes.TrimSpace(line[dataIdx+5:])
		traceID := gjson.GetBytes(rawJSON, "traceId").String()
		if isStopChunkWithoutUsage(rawJSON) && traceID != "" {
			rememberStopWithoutUsage(traceID)
			if modified {
				output = appendSSELine(output, line, hasNewline)
			}
			continue
		}
		if traceID != "" {
			if _, ok := stopChunkWithoutUsage.Load(traceID); ok && hasUsageMetadata(rawJSON) {
				stopChunkWithoutUsage.Delete(traceID)
				if modified {
					output = appendSSELine(output, line, hasNewline)
				}
				continue
			}
		}

		cleaned, changed := StripUsageMetadataFromJSON(rawJSON)
		if !changed {
			if modified {
				output = appendSSELine(output, line, hasNewline)
			}
			continue
		}
		if !modified {
			outputCapacity := len(payload)
			if growth := len(cleaned) - len(rawJSON); growth > 0 {
				outputCapacity += growth
			}
			output = make([]byte, 0, outputCapacity)
			output = append(output, payload[:lineStart]...)
			modified = true
		}
		output = append(output, line[:dataIdx]...)
		output = append(output, "data:"...)
		if len(cleaned) > 0 {
			output = append(output, ' ')
			output = append(output, cleaned...)
		}
		if hasNewline {
			output = append(output, '\n')
		}
	}
	if !modified {
		if !foundData {
			// Handle payloads that are raw JSON without SSE data: prefix.
			trimmed := bytes.TrimSpace(payload)
			cleaned, changed := StripUsageMetadataFromJSON(trimmed)
			if !changed {
				return payload
			}
			return cleaned
		}
		return payload
	}
	return output
}

func appendSSELine(output, line []byte, hasNewline bool) []byte {
	output = append(output, line...)
	if hasNewline {
		output = append(output, '\n')
	}
	return output
}

// StripUsageMetadataFromJSON drops usageMetadata unless finishReason is present (terminal).
// It handles both top-level and response-wrapped candidate formats.
func StripUsageMetadataFromJSON(rawJSON []byte) ([]byte, bool) {
	jsonBytes := bytes.TrimSpace(rawJSON)
	if len(jsonBytes) == 0 || !gjson.ValidBytes(jsonBytes) {
		return rawJSON, false
	}

	// Check for finishReason in both top-level and response-wrapped formats.
	finishReason := gjson.GetBytes(jsonBytes, "candidates.0.finishReason")
	if !finishReason.Exists() {
		finishReason = gjson.GetBytes(jsonBytes, "response.candidates.0.finishReason")
	}
	terminalReason := finishReason.Exists() && strings.TrimSpace(finishReason.String()) != ""

	usageMetadata := gjson.GetBytes(jsonBytes, "usageMetadata")
	if !usageMetadata.Exists() {
		usageMetadata = gjson.GetBytes(jsonBytes, "response.usageMetadata")
	}

	// Terminal chunk: keep as-is.
	if terminalReason {
		return rawJSON, false
	}

	// Nothing to strip
	if !usageMetadata.Exists() {
		return rawJSON, false
	}

	// Remove usageMetadata from both possible locations
	cleaned := jsonBytes
	var changed bool

	if usageMetadata = gjson.GetBytes(cleaned, "usageMetadata"); usageMetadata.Exists() {
		// Rename usageMetadata to cpaUsageMetadata in the message_start event of Claude
		if renamed, ok := renameUsageMetadataFieldRaw(cleaned, usageMetadata); ok {
			cleaned = renamed
		} else {
			cleaned, _ = sjson.SetRawBytes(cleaned, "cpaUsageMetadata", []byte(usageMetadata.Raw))
			cleaned, _ = sjson.DeleteBytes(cleaned, "usageMetadata")
		}
		changed = true
	}

	if usageMetadata = gjson.GetBytes(cleaned, "response.usageMetadata"); usageMetadata.Exists() {
		// Rename usageMetadata to cpaUsageMetadata in the message_start event of Claude
		if renamed, ok := renameUsageMetadataFieldRaw(cleaned, usageMetadata); ok {
			cleaned = renamed
		} else {
			cleaned, _ = sjson.SetRawBytes(cleaned, "response.cpaUsageMetadata", []byte(usageMetadata.Raw))
			cleaned, _ = sjson.DeleteBytes(cleaned, "response.usageMetadata")
		}
		changed = true
	}

	return cleaned, changed
}

func renameUsageMetadataFieldRaw(jsonBytes []byte, usageMetadata gjson.Result) ([]byte, bool) {
	if len(jsonBytes) == 0 || !usageMetadata.Exists() || usageMetadata.Index <= 0 || usageMetadata.Index > len(jsonBytes) {
		return nil, false
	}
	idx := usageMetadata.Index - 1
	for idx >= 0 && isJSONWhitespace(jsonBytes[idx]) {
		idx--
	}
	if idx < 0 || jsonBytes[idx] != ':' {
		return nil, false
	}
	idx--
	for idx >= 0 && isJSONWhitespace(jsonBytes[idx]) {
		idx--
	}
	keyEnd := idx + 1
	keyStart := keyEnd - len(usageMetadataJSONKey)
	if keyStart < 0 || !bytes.Equal(jsonBytes[keyStart:keyEnd], usageMetadataJSONKey) {
		return nil, false
	}

	renamed := make([]byte, 0, len(jsonBytes)-len(usageMetadataJSONKey)+len(cpaUsageMetadataJSONKey))
	renamed = append(renamed, jsonBytes[:keyStart]...)
	renamed = append(renamed, cpaUsageMetadataJSONKey...)
	renamed = append(renamed, jsonBytes[keyEnd:]...)
	return renamed, true
}

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t'
}

func hasUsageMetadata(jsonBytes []byte) bool {
	if len(jsonBytes) == 0 || !gjson.ValidBytes(jsonBytes) {
		return false
	}
	if gjson.GetBytes(jsonBytes, "usageMetadata").Exists() {
		return true
	}
	if gjson.GetBytes(jsonBytes, "response.usageMetadata").Exists() {
		return true
	}
	return false
}

func isStopChunkWithoutUsage(jsonBytes []byte) bool {
	if len(jsonBytes) == 0 || !gjson.ValidBytes(jsonBytes) {
		return false
	}
	finishReason := gjson.GetBytes(jsonBytes, "candidates.0.finishReason")
	if !finishReason.Exists() {
		finishReason = gjson.GetBytes(jsonBytes, "response.candidates.0.finishReason")
	}
	trimmed := strings.TrimSpace(finishReason.String())
	if !finishReason.Exists() || trimmed == "" {
		return false
	}
	return !hasUsageMetadata(jsonBytes)
}

func JSONPayload(line []byte) []byte {
	return jsonPayload(line)
}

func jsonPayload(line []byte) []byte {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return nil
	}
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		return nil
	}
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		trimmed = bytes.TrimSpace(trimmed[len("data:"):])
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	return trimmed
}
