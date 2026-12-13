package usage

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
)

// DefaultServiceTier is used when a request does not specify service_tier.
const DefaultServiceTier = "default"

// Record contains the usage statistics captured for a single provider request.
type Record struct {
	Provider string
	// ExecutorType stores the concrete executor type that handled the request.
	ExecutorType string
	Model        string
	Alias        string
	// RequestedModel preserves the client-visible requested model even when
	// Model is updated to the server-selected model from an upstream response.
	RequestedModel string
	// SessionID identifies the downstream conversation or execution session.
	// ParentSessionID links branched or delegated executions to their parent.
	SessionID       string
	ParentSessionID string
	// ResponseModel is the model explicitly reported by the upstream server.
	// It is empty when the upstream did not provide one.
	ResponseModel string
	// ReasoningIncluded reports that the upstream already accounted for prior
	// reasoning tokens. It follows the presence semantics of X-Reasoning-Included.
	ReasoningIncluded    bool
	ModelReasoningEffort string
	APIKey               string
	AuthID               string
	AuthIndex            string
	AuthType             string
	Source               string
	// ReasoningEffort stores the translated upstream thinking level for request event logs.
	ReasoningEffort string
	// RequestedReasoningEffort is the client-visible thinking level before any
	// model alias or provider mapping is applied.
	RequestedReasoningEffort string
	// UpstreamReasoningEffort is the thinking level actually forwarded upstream.
	// ReasoningEffort remains the legacy alias for this value.
	UpstreamReasoningEffort string
	// ModelMappingChain records the model rewrite path, for example
	// "public-alias→gpt-5.6-sol".
	ModelMappingChain string
	// ResponseModelMismatch is tri-state: nil means the upstream response did
	// not declare a model; false means it declared a matching model; true means
	// it declared a different model.
	ResponseModelMismatch *bool
	// ResponseModelConflict reports conflicting model declarations within one
	// streamed response.
	ResponseModelConflict bool
	// ServiceTier stores the client-requested service tier for request event logs.
	ServiceTier string
	// RequestServiceTier explicitly aliases the client-requested service tier.
	RequestServiceTier string
	// RequestedServiceTier is the client-visible service tier before provider
	// normalization.
	RequestedServiceTier string
	// UpstreamServiceTier is the tier actually sent to the upstream request.
	// RequestServiceTier remains the legacy alias for this value when available.
	UpstreamServiceTier string
	// ResponseServiceTier stores the final tier reported by the upstream response.
	ResponseServiceTier string
	Stream              bool
	RequestedAt         time.Time
	Latency             time.Duration
	TTFT                time.Duration
	Failed              bool
	Fail                Failure
	ErrorMessage        string
	Detail              Detail
	// ResponseHeaders stores a snapshot of upstream response headers for usage sinks.
	ResponseHeaders http.Header
	// AdditionalModelUsage marks a secondary billable model record emitted for
	// the same client request. It contributes usage but not another request.
	AdditionalModelUsage bool
}

// FailureStreamTruncatedCode marks an accepted but incomplete generation.
const FailureStreamTruncatedCode = "stream_truncated"

// Failure holds HTTP failure metadata for an upstream request attempt.
type Failure struct {
	Code       string
	StatusCode int
	Body       string
}

// Detail holds the token usage breakdown.
//
// Field mapping across upstream providers:
//
//   - InputTokens         = upstream-reported total prompt/input tokens. For
//     providers that split input into uncached + cache-read + cache-write,
//     this aggregates all three so downstream cost
//     calculators can still derive a total. Set individual buckets below.
//   - OutputTokens        = upstream-reported assistant response/output tokens.
//   - ReasoningTokens     = extended-thinking / chain-of-thought tokens that
//     upstream bills separately from OutputTokens (Claude thinking, o-series
//     reasoning, provider-specific thoughts). Clients that display "thinking" counts
//     read this field.
//   - CachedTokens        = tokens served from a cache HIT (cheap). Maps to
//     Claude's cache_read_input_tokens and OpenAI's cached_tokens. This is
//     a subset of InputTokens; do not double-count when summing.
//   - CacheReadTokens     = explicit cache-read bucket. It mirrors
//     CachedTokens for providers that report only one cache-hit field, and is
//     kept for sinks that need read/write cache buckets by name.
//   - CacheCreationTokens = tokens billed for cache CREATION / write on a
//     prompt that populates a new cache entry (for example, Claude prompt
//     caching). Also a subset of
//     InputTokens. Set this so downstream translators can emit the
//     cache_creation_input_tokens field Claude clients rely on to display
//     prompt-cache effectiveness.
//   - TotalTokens         = upstream-reported total when provided, otherwise
//     filled by the provider parser or sink using that provider's token
//     semantics. For OpenAI/Codex-style usage, reasoning is an output detail;
//     for providers that report reasoning separately, totals include it.
type Detail struct {
	InputTokens         int64
	OutputTokens        int64
	ReasoningTokens     int64
	CachedTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	TotalTokens         int64
	ResponseServiceTier string
	UpstreamServiceTier string

	CacheCreation5mTokens    *int64
	CacheCreation30mTokens   *int64
	CacheCreation1hTokens    *int64
	CacheCreation12hTokens   *int64
	TextInputTokens          *int64
	ImageInputTokens         *int64
	AudioInputTokens         *int64
	VideoInputTokens         *int64
	FileInputTokens          *int64
	CachedTextTokens         *int64
	CachedImageTokens        *int64
	CachedAudioTokens        *int64
	TextOutputTokens         *int64
	ImageOutputTokens        *int64
	AudioOutputTokens        *int64
	AcceptedPredictionTokens *int64
	RejectedPredictionTokens *int64
	CacheDetails             *CacheDetails
	WebSearchRequests        *int64
	ImageCount               *int64
	RequestedImageDetails    *ImageDetails
	ImageDetails             *ImageDetails
	MediaCounts              *MediaCounts
	ToolUsageDetails         *ToolUsageDetails
	Iterations               *[]IterationUsage
	CostDetails              *CostDetails
	Speed                    string
	InferenceGeo             string
}

type requestedModelAliasContextKey struct{}
type reasoningEffortContextKey struct{}
type serviceTierContextKey struct{}
type sessionIDContextKey struct{}
type parentSessionIDContextKey struct{}
type streamContextKey struct{}

// WithStream records whether the request uses streaming execution.
func WithStream(ctx context.Context, stream bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, streamContextKey{}, stream)
}

// StreamFromContext returns the streaming flag stored in ctx.
func StreamFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	value, _ := ctx.Value(streamContextKey{}).(bool)
	return value
}

func WithSessionHierarchy(ctx context.Context, sessionID, parentSessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID = strings.TrimSpace(sessionID)
	parentSessionID = strings.TrimSpace(parentSessionID)
	if sessionID != "" {
		ctx = context.WithValue(ctx, sessionIDContextKey{}, sessionID)
	}
	if parentSessionID != "" {
		ctx = context.WithValue(ctx, parentSessionIDContextKey{}, parentSessionID)
	}
	return ctx
}

func SessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(sessionIDContextKey{}).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func ParentSessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(parentSessionIDContextKey{}).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithRequestedModelAlias stores the client-requested model name for usage sinks.
func WithRequestedModelAlias(ctx context.Context, alias string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return ctx
	}
	if current := RequestedModelAliasFromContext(ctx); current == alias {
		return ctx
	}
	return context.WithValue(ctx, requestedModelAliasContextKey{}, alias)
}

// RequestedModelAliasFromContext returns the client-requested model name stored in ctx.
func RequestedModelAliasFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw := ctx.Value(requestedModelAliasContextKey{})
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []byte:
		return strings.TrimSpace(string(value))
	default:
		return ""
	}
}

// WithReasoningEffort stores the client-requested reasoning effort for usage sinks.
func WithReasoningEffort(ctx context.Context, effort string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ctx
	}
	return context.WithValue(ctx, reasoningEffortContextKey{}, effort)
}

// ReasoningEffortFromContext returns the client-requested reasoning effort stored in ctx.
func ReasoningEffortFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw := ctx.Value(reasoningEffortContextKey{})
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []byte:
		return strings.TrimSpace(string(value))
	default:
		return ""
	}
}

// WithServiceTier stores the client-requested service tier for usage sinks.
func WithServiceTier(ctx context.Context, tier string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	tier = strings.TrimSpace(tier)
	if tier == "" {
		tier = DefaultServiceTier
	}
	return context.WithValue(ctx, serviceTierContextKey{}, tier)
}

// ServiceTierFromContext returns the client-requested service tier stored in ctx.
func ServiceTierFromContext(ctx context.Context) string {
	if ctx == nil {
		return DefaultServiceTier
	}
	raw := ctx.Value(serviceTierContextKey{})
	switch value := raw.(type) {
	case string:
		tier := strings.TrimSpace(value)
		if tier == "" {
			return DefaultServiceTier
		}
		return tier
	case []byte:
		tier := strings.TrimSpace(string(value))
		if tier == "" {
			return DefaultServiceTier
		}
		return tier
	default:
		return DefaultServiceTier
	}
}

// Plugin consumes usage records emitted by the proxy runtime.
type Plugin interface {
	HandleUsage(ctx context.Context, record Record)
}

// Item is one queued usage record with its originating context.
type Item struct {
	Context context.Context
	Record  Record
}

// BatchPlugin can consume a batch of queued usage records. Managers still
// preserve queue order inside the batch.
type BatchPlugin interface {
	HandleUsageBatch(items []Item)
}

const maxDispatchBatch = 64

// Manager maintains a queue of usage records and delivers them to registered plugins.
type Manager struct {
	once     sync.Once
	stopOnce sync.Once
	cancel   context.CancelFunc

	mu         sync.Mutex
	cond       *sync.Cond
	queue      []Item
	queueHead  int
	queueCount int
	maxQueue   int
	processing int
	dropped    uint64
	closed     bool

	pluginsMu sync.RWMutex
	plugins   []Plugin
	snapshot  atomic.Value // stores []Plugin
}

// NewManager constructs a manager with a buffered queue.
func NewManager(buffer int) *Manager {
	capacity := buffer
	if capacity <= 0 {
		capacity = maxDispatchBatch
	}
	m := &Manager{queue: make([]Item, capacity), maxQueue: buffer}
	m.cond = sync.NewCond(&m.mu)
	m.snapshot.Store([]Plugin{})
	return m
}

// Start launches the background dispatcher. Calling Start multiple times is safe.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.once.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		var workerCtx context.Context
		workerCtx, m.cancel = context.WithCancel(ctx)
		go m.run(workerCtx)
	})
}

// Stop stops the dispatcher and drains the queue.
func (m *Manager) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() {
		if m.cancel != nil {
			m.cancel()
		}
		m.close()
	})
}

// Register appends a plugin to the delivery list.
func (m *Manager) Register(plugin Plugin) {
	if m == nil || plugin == nil {
		return
	}
	m.pluginsMu.Lock()
	m.plugins = append(m.plugins, plugin)
	plugins := append([]Plugin(nil), m.plugins...)
	m.snapshot.Store(plugins)
	m.pluginsMu.Unlock()
}

// Publish enqueues a usage record for processing. If no plugin is registered
// the record will be discarded downstream.
func (m *Manager) Publish(ctx context.Context, record Record) {
	if m == nil {
		return
	}
	// ensure worker is running even if Start was not called explicitly
	m.Start(context.Background())
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.enqueueLocked(Item{Context: ctx, Record: record})
	m.mu.Unlock()
	m.cond.Signal()
}

// Flush blocks until all queued and in-flight records have been delivered or the context is canceled.
func (m *Manager) Flush(ctx context.Context) error {
	if m == nil {
		return nil
	}

	// Ensure the worker is running even when Flush is called before the first Publish.
	m.Start(context.Background())

	if ctx != nil {
		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				m.cond.Broadcast()
			case <-done:
			}
		}()
		defer close(done)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for m.queueCount > 0 || m.processing > 0 {
		if m.closed {
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		m.cond.Wait()
	}
	return nil
}

func (m *Manager) run(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	contextDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			m.close()
		case <-contextDone:
		}
	}()
	defer close(contextDone)

	var batchScratch [maxDispatchBatch]Item
	for {
		m.mu.Lock()
		for !m.closed && m.queueCount == 0 {
			m.cond.Wait()
		}
		if m.queueCount == 0 && m.closed {
			m.mu.Unlock()
			return
		}
		batch := m.takeBatchLocked(batchScratch[:])
		m.processing += len(batch)
		m.mu.Unlock()

		m.dispatchBatch(batch)
		clearQueueItems(batch)

		m.mu.Lock()
		m.processing -= len(batch)
		if m.processing < 0 {
			m.processing = 0
		}
		if m.queueCount == 0 && m.processing == 0 {
			m.cond.Broadcast()
		}
		m.mu.Unlock()
	}
}

func (m *Manager) enqueueLocked(item Item) {
	if len(m.queue) == 0 {
		m.queue = make([]Item, maxDispatchBatch)
	}
	if m.queueCount == len(m.queue) {
		if m.maxQueue > 0 {
			clearQueueItem(&m.queue[m.queueHead])
			m.queueHead = (m.queueHead + 1) % len(m.queue)
			m.queueCount--
			m.dropped++
			// Sample warnings exponentially so overload remains visible without
			// adding one log write for every discarded record.
			if m.dropped&(m.dropped-1) == 0 {
				log.Warnf("usage: queue full, dropped oldest record (dropped_total=%d, capacity=%d)", m.dropped, m.maxQueue)
			}
		} else {
			m.growQueueLocked()
		}
	}
	tail := (m.queueHead + m.queueCount) % len(m.queue)
	m.queue[tail] = item
	m.queueCount++
}

func (m *Manager) growQueueLocked() {
	nextCapacity := len(m.queue) * 2
	if nextCapacity < maxDispatchBatch {
		nextCapacity = maxDispatchBatch
	}
	grown := make([]Item, nextCapacity)
	m.copyQueuePrefixLocked(grown, m.queueCount)
	m.queue = grown
	m.queueHead = 0
}

func (m *Manager) copyQueuePrefixLocked(dst []Item, count int) {
	if count <= 0 || len(m.queue) == 0 {
		return
	}
	first := count
	if available := len(m.queue) - m.queueHead; first > available {
		first = available
	}
	copy(dst, m.queue[m.queueHead:m.queueHead+first])
	if first < count {
		copy(dst[first:], m.queue[:count-first])
	}
}

func (m *Manager) takeBatchLocked(dst []Item) []Item {
	limit := len(dst)
	if limit <= 0 {
		limit = maxDispatchBatch
	}
	if m.queueCount < limit {
		limit = m.queueCount
	}
	batch := dst[:limit]
	m.copyQueuePrefixLocked(batch, limit)
	for i := 0; i < limit; i++ {
		clearQueueItem(&m.queue[(m.queueHead+i)%len(m.queue)])
	}
	m.queueHead = (m.queueHead + limit) % len(m.queue)
	m.queueCount -= limit
	if m.queueCount == 0 {
		m.queueHead = 0
	}
	return batch
}

func (m *Manager) close() {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		m.cond.Broadcast()
	}
	m.mu.Unlock()
}

func clearQueueItem(item *Item) {
	if item == nil {
		return
	}
	*item = Item{}
}

func clearQueueItems(items []Item) {
	for i := range items {
		clearQueueItem(&items[i])
	}
}

func (m *Manager) dispatchBatch(batch []Item) {
	plugins, _ := m.snapshot.Load().([]Plugin)
	if len(plugins) == 0 || len(batch) == 0 {
		return
	}
	for _, plugin := range plugins {
		if plugin == nil {
			continue
		}
		if batchPlugin, ok := plugin.(BatchPlugin); ok && batchPlugin != nil {
			safeInvokeBatch(batchPlugin, batch)
			continue
		}
		for _, item := range batch {
			safeInvoke(plugin, item.Context, item.Record)
		}
	}
}

func safeInvoke(plugin Plugin, ctx context.Context, record Record) {
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("usage: plugin panic recovered: %v", r)
		}
	}()
	plugin.HandleUsage(ctx, record)
}

func safeInvokeBatch(plugin BatchPlugin, items []Item) {
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("usage: batch plugin panic recovered: %v", r)
		}
	}()
	plugin.HandleUsageBatch(items)
}

var defaultManager = NewManager(512)

// DefaultManager returns the global usage manager instance.
func DefaultManager() *Manager { return defaultManager }

// RegisterPlugin registers a plugin on the default manager.
func RegisterPlugin(plugin Plugin) { DefaultManager().Register(plugin) }

// PublishRecord publishes a record using the default manager.
func PublishRecord(ctx context.Context, record Record) { DefaultManager().Publish(ctx, record) }

// StartDefault starts the default manager's dispatcher.
func StartDefault(ctx context.Context) { DefaultManager().Start(ctx) }

// FlushDefault waits until the default manager has delivered all queued usage records.
func FlushDefault(ctx context.Context) error { return DefaultManager().Flush(ctx) }

// StopDefault stops the default manager's dispatcher.
func StopDefault() { DefaultManager().Stop() }
