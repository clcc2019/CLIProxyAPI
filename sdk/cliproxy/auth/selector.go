package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/tidwall/gjson"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/thinking"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/session"
)

// RoundRobinSelector provides a simple provider scoped round-robin selection strategy.
//
// Cursor state is stored in a sync.Map of *atomic.Uint64, so Pick advances the
// per-(provider,model) counter with a single atomic add and no mutex on the hot
// path. A rarely-taken resetMu protects the whole-map reset used to cap memory
// growth when the number of distinct keys exceeds maxKeys.
type RoundRobinSelector struct {
	cursors atomic.Pointer[sync.Map] // map[string]*atomic.Uint64
	size    atomic.Int64
	resetMu sync.Mutex
	maxKeys int
}

// WeightedRoundRobinSelector provides smooth weighted round-robin selection.
//
// The scheduler mirrors these semantics for managed request routing, while this
// implementation remains the standalone selector fallback and testable core.
type WeightedRoundRobinSelector struct {
	mu      sync.Mutex
	states  map[string]*smoothWeightedState
	maxKeys int
}

type smoothWeightedState struct {
	current map[string]int64
	weights map[string]int64
}

// FillFirstSelector selects the first available credential (deterministic ordering).
// This "burns" one account before moving to the next, which can help stagger
// rolling-window subscription caps (e.g. chat message limits).
type FillFirstSelector struct{}

var authPriorityParseCache sync.Map

type blockReason int

const (
	blockReasonNone blockReason = iota
	blockReasonCooldown
	blockReasonDisabled
	blockReasonOther
)

type modelCooldownError struct {
	model    string
	resetIn  time.Duration
	provider string
}

func newModelCooldownError(model, provider string, resetIn time.Duration) *modelCooldownError {
	if resetIn < 0 {
		resetIn = 0
	}
	return &modelCooldownError{
		model:    model,
		provider: provider,
		resetIn:  resetIn,
	}
}

func (e *modelCooldownError) Error() string {
	modelName := e.model
	if modelName == "" {
		modelName = "requested model"
	}
	message := fmt.Sprintf("All credentials for model %s are cooling down", modelName)
	if e.provider != "" {
		message = fmt.Sprintf("%s via provider %s", message, e.provider)
	}
	resetSeconds := int(math.Ceil(e.resetIn.Seconds()))
	if resetSeconds < 0 {
		resetSeconds = 0
	}
	displayDuration := e.resetIn
	if displayDuration > 0 && displayDuration < time.Second {
		displayDuration = time.Second
	} else {
		displayDuration = displayDuration.Round(time.Second)
	}
	errorBody := map[string]any{
		"code":          "model_cooldown",
		"message":       message,
		"model":         e.model,
		"reset_time":    displayDuration.String(),
		"reset_seconds": resetSeconds,
	}
	if e.provider != "" {
		errorBody["provider"] = e.provider
	}
	payload := map[string]any{"error": errorBody}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf(`{"error":{"code":"model_cooldown","message":"%s"}}`, message)
	}
	return string(data)
}

func (e *modelCooldownError) StatusCode() int {
	return http.StatusTooManyRequests
}

func (e *modelCooldownError) Headers() http.Header {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	resetSeconds := int(math.Ceil(e.resetIn.Seconds()))
	if resetSeconds < 0 {
		resetSeconds = 0
	}
	headers.Set("Retry-After", strconv.Itoa(resetSeconds))
	return headers
}

func authPriority(auth *Auth) int {
	if auth == nil || auth.Attributes == nil {
		return 0
	}
	raw := strings.TrimSpace(auth.Attributes["priority"])
	if raw == "" {
		return 0
	}
	if cached, ok := authPriorityParseCache.Load(raw); ok {
		if priority, okPriority := cached.(int); okPriority {
			return priority
		}
		authPriorityParseCache.Delete(raw)
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		authPriorityParseCache.Store(raw, 0)
		return 0
	}
	authPriorityParseCache.Store(raw, parsed)
	return parsed
}

func canonicalModelKey(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	parsed := thinking.ParseSuffix(model)
	modelName := strings.TrimSpace(parsed.ModelName)
	if modelName == "" {
		return strings.ToLower(model)
	}
	return strings.ToLower(modelName)
}

func authWebsocketsEnabled(auth *Auth) bool {
	if auth == nil {
		return false
	}
	if len(auth.Attributes) > 0 {
		for _, key := range []string{"websockets", "websocket"} {
			if raw := strings.TrimSpace(auth.Attributes[key]); raw != "" {
				parsed, errParse := strconv.ParseBool(raw)
				if errParse == nil {
					return parsed
				}
			}
		}
	}
	if len(auth.Metadata) == 0 {
		return false
	}
	for _, key := range []string{"websockets", "websocket"} {
		raw, ok := auth.Metadata[key]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case bool:
			return v
		case string:
			parsed, errParse := strconv.ParseBool(strings.TrimSpace(v))
			if errParse == nil {
				return parsed
			}
		default:
		}
	}
	return false
}

func collectAvailableByPriority(auths []*Auth, model string, now time.Time) (available map[int][]*Auth, cooldownCount int, earliest time.Time) {
	available = make(map[int][]*Auth)
	for i := 0; i < len(auths); i++ {
		candidate := auths[i]
		blocked, reason, next := isAuthBlockedForModel(candidate, model, now)
		if !blocked {
			priority := authPriority(candidate)
			available[priority] = append(available[priority], candidate)
			continue
		}
		if reason == blockReasonCooldown {
			cooldownCount++
			if !next.IsZero() && (earliest.IsZero() || next.Before(earliest)) {
				earliest = next
			}
		}
	}
	return available, cooldownCount, earliest
}

func getAvailableAuths(auths []*Auth, provider, model string, now time.Time) ([]*Auth, error) {
	if len(auths) == 0 {
		return nil, &Error{Code: "auth_not_found", Message: "no auth candidates"}
	}

	availableByPriority, cooldownCount, earliest := collectAvailableByPriority(auths, model, now)
	if len(availableByPriority) == 0 {
		if cooldownCount == len(auths) && !earliest.IsZero() {
			providerForError := provider
			if providerForError == "mixed" {
				providerForError = ""
			}
			resetIn := earliest.Sub(now)
			if resetIn < 0 {
				resetIn = 0
			}
			return nil, newModelCooldownError(model, providerForError, resetIn)
		}
		return nil, &Error{Code: "auth_unavailable", Message: "no auth available"}
	}

	bestPriority := 0
	found := false
	for priority := range availableByPriority {
		if !found || priority > bestPriority {
			bestPriority = priority
			found = true
		}
	}

	available := availableByPriority[bestPriority]
	if len(available) > 1 {
		sort.Slice(available, func(i, j int) bool { return available[i].ID < available[j].ID })
	}
	return available, nil
}

// Pick selects the next available auth for the provider in a round-robin manner.
func (s *RoundRobinSelector) Pick(_ context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	_ = opts
	now := time.Now()
	available, err := getAvailableAuths(auths, provider, model, now)
	if err != nil {
		return nil, err
	}
	key := provider + ":" + canonicalModelKey(model)

	index := s.nextCursor(key, 0)
	return available[index%uint64(len(available))], nil
}

// nextCursor atomically returns the current cursor value for key and advances it
// by one. When seedMod > 1 and the cursor is first created, the initial value is
// randomized within [0, seedMod) so independent goroutines do not all start at 0.
//
// To bound memory, the underlying map is rotated (replaced with a fresh empty
// map) the first time an insertion would cross maxKeys. Rotation is rare and
// guarded by resetMu; the hot path (cache hit) is purely atomic.
func (s *RoundRobinSelector) nextCursor(key string, seedMod uint64) uint64 {
	limit := s.maxKeys
	if limit <= 0 {
		limit = 4096
	}

	for {
		m := s.loadCursors()
		if cursor, ok := m.Load(key); ok {
			return cursor.(*atomic.Uint64).Add(1) - 1
		}

		// Adding a new key. Rotate first if we'd exceed the cap.
		if s.size.Load() >= int64(limit) {
			s.resetMu.Lock()
			if s.size.Load() >= int64(limit) {
				s.cursors.Store(&sync.Map{})
				s.size.Store(0)
			}
			s.resetMu.Unlock()
			continue
		}

		counter := &atomic.Uint64{}
		if seedMod > 1 {
			counter.Store(uint64(rand.IntN(int(seedMod))))
		}
		if existing, loaded := m.LoadOrStore(key, counter); loaded {
			return existing.(*atomic.Uint64).Add(1) - 1
		}
		s.size.Add(1)
		return counter.Add(1) - 1
	}
}

func (s *RoundRobinSelector) loadCursors() *sync.Map {
	if m := s.cursors.Load(); m != nil {
		return m
	}
	fresh := &sync.Map{}
	if s.cursors.CompareAndSwap(nil, fresh) {
		return fresh
	}
	return s.cursors.Load()
}

func positiveWeightAuths(auths []*Auth) []*Auth {
	weightedCandidates := make([]*Auth, 0, len(auths))
	for _, auth := range auths {
		if auth != nil && authWeight(auth) > 0 {
			weightedCandidates = append(weightedCandidates, auth)
		}
	}
	return weightedCandidates
}

// Pick selects the next available auth using smooth weighted round-robin.
func (s *WeightedRoundRobinSelector) Pick(_ context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	_ = opts
	available, err := getAvailableAuths(positiveWeightAuths(auths), provider, model, time.Now())
	if err != nil {
		return nil, err
	}
	key := provider + ":" + canonicalModelKey(model)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states == nil {
		s.states = make(map[string]*smoothWeightedState)
	}
	limit := s.maxKeys
	if limit <= 0 {
		limit = 4096
	}
	if _, ok := s.states[key]; !ok && len(s.states) >= limit {
		s.states = make(map[string]*smoothWeightedState)
	}
	state := s.states[key]
	if state == nil {
		state = &smoothWeightedState{}
		s.states[key] = state
	}
	weights := authWeightVector(available)
	state.prepare(weights)
	picked := pickSmoothWeightedAuth(available, state.current)
	if picked == nil {
		return nil, &Error{Code: "auth_unavailable", Message: "no auth available with positive weight"}
	}
	return picked, nil
}

func (s *smoothWeightedState) prepare(weights map[string]int64) {
	if s.current == nil || !weightVectorsEqual(s.weights, weights) {
		s.current = make(map[string]int64)
	}
	s.weights = weights
}

func weightVectorsEqual(left, right map[string]int64) bool {
	if len(left) != len(right) {
		return false
	}
	for authID, weight := range left {
		if right[authID] != weight {
			return false
		}
	}
	return true
}

func authWeightVector(auths []*Auth) map[string]int64 {
	weights := make(map[string]int64, len(auths))
	for _, auth := range auths {
		if auth == nil {
			continue
		}
		if weight := authWeight(auth); weight > 0 {
			weights[auth.ID] = weight
		}
	}
	return weights
}

func pickSmoothWeightedAuth(auths []*Auth, current map[string]int64) *Auth {
	active := make(map[string]struct{}, len(auths))
	var picked *Auth
	var pickedCurrent int64
	var totalWeight int64
	for _, auth := range auths {
		if auth == nil {
			continue
		}
		weight := authWeight(auth)
		if weight <= 0 {
			continue
		}
		active[auth.ID] = struct{}{}
		current[auth.ID] = saturatingAddInt64(current[auth.ID], weight)
		totalWeight = saturatingAddInt64(totalWeight, weight)
		if picked == nil || current[auth.ID] > pickedCurrent {
			picked = auth
			pickedCurrent = current[auth.ID]
		}
	}
	for authID := range current {
		if _, ok := active[authID]; !ok {
			delete(current, authID)
		}
	}
	if picked == nil {
		return nil
	}
	current[picked.ID] = saturatingAddInt64(current[picked.ID], -totalWeight)
	return picked
}

func saturatingAddInt64(value, delta int64) int64 {
	if delta > 0 && value > math.MaxInt64-delta {
		return math.MaxInt64
	}
	if delta < 0 && value < math.MinInt64-delta {
		return math.MinInt64
	}
	return value + delta
}

// Pick selects the first available auth for the provider in a deterministic manner.
func (s *FillFirstSelector) Pick(_ context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	_ = opts
	now := time.Now()
	available, err := getAvailableAuths(auths, provider, model, now)
	if err != nil {
		return nil, err
	}
	return available[0], nil
}

func isAuthBlockedForModel(auth *Auth, model string, now time.Time) (bool, blockReason, time.Time) {
	if auth == nil {
		return true, blockReasonOther, time.Time{}
	}
	if auth.IsDisabled() {
		return true, blockReasonDisabled, time.Time{}
	}
	if hasUnauthorizedAuthFailure(auth) && auth.Unavailable && auth.NextRetryAfter.After(now) {
		return true, blockReasonOther, auth.NextRetryAfter
	}
	// An auth-scoped failure applies to every model on the credential. Check it
	// before a per-model state: a prior success for a different model must not
	// let that model bypass a whole-account quota cooldown.
	if authScopedCooldownActive(auth, now) {
		next := auth.NextRetryAfter
		if !auth.Quota.NextRecoverAt.IsZero() && auth.Quota.NextRecoverAt.After(now) {
			next = auth.Quota.NextRecoverAt
		}
		if next.Before(now) {
			next = now
		}
		return true, blockReasonCooldown, next
	}
	if model != "" {
		if len(auth.ModelStates) > 0 {
			state, ok := auth.ModelStates[model]
			if (!ok || state == nil) && model != "" {
				baseModel := canonicalModelKey(model)
				if baseModel != "" && baseModel != model {
					state, ok = auth.ModelStates[baseModel]
				}
			}
			if ok && state != nil {
				if state.Status == StatusDisabled {
					return true, blockReasonDisabled, time.Time{}
				}
				if state.Unavailable {
					if state.NextRetryAfter.IsZero() {
						return false, blockReasonNone, time.Time{}
					}
					if state.NextRetryAfter.After(now) {
						next := state.NextRetryAfter
						if !state.Quota.NextRecoverAt.IsZero() && state.Quota.NextRecoverAt.After(now) {
							next = state.Quota.NextRecoverAt
						}
						if next.Before(now) {
							next = now
						}
						if state.Quota.Exceeded {
							return true, blockReasonCooldown, next
						}
						return true, blockReasonOther, next
					}
				}
				return false, blockReasonNone, time.Time{}
			}
		}
		return false, blockReasonNone, time.Time{}
	}
	if auth.Unavailable && auth.NextRetryAfter.After(now) {
		next := auth.NextRetryAfter
		if !auth.Quota.NextRecoverAt.IsZero() && auth.Quota.NextRecoverAt.After(now) {
			next = auth.Quota.NextRecoverAt
		}
		if next.Before(now) {
			next = now
		}
		if auth.Quota.Exceeded {
			return true, blockReasonCooldown, next
		}
		return true, blockReasonOther, next
	}
	return false, blockReasonNone, time.Time{}
}

// AuthAvailableForModel reports whether the auth is currently usable for the model.
func AuthAvailableForModel(auth *Auth, model string, now time.Time) bool {
	blocked, _, _ := isAuthBlockedForModel(auth, model, now)
	return !blocked
}

func shouldRebindSessionAffinityOnError(err *Error) bool {
	if err == nil {
		return false
	}
	if isModelSupportResultError(err) {
		return true
	}
	text := strings.ToLower(strings.TrimSpace(err.Code + " " + err.Message))
	for _, marker := range []string{
		"invalid_grant",
		"invalid grant",
		"credit_balance_too_low",
		"insufficient_credit",
		"model_not_supported",
		"unsupported model",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	switch statusCodeFromResult(err) {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

func (s *SessionAffinitySelector) shouldPreserveBindingWhenUnavailable(candidates []*Auth, model, authID string, now time.Time) bool {
	if s == nil || (!s.rebindOnQuotaOnly && !s.rebindOnNever) || strings.TrimSpace(authID) == "" {
		return false
	}
	var candidate *Auth
	for _, item := range candidates {
		if item != nil && item.ID == authID {
			candidate = item
			break
		}
	}
	if candidate == nil || candidate.IsDisabled() {
		return false
	}
	if candidate.Quota.Exceeded && (candidate.Quota.NextRecoverAt.IsZero() || candidate.Quota.NextRecoverAt.After(now)) {
		return false
	}
	if shouldRebindSessionAffinityOnError(candidate.LastError) {
		return false
	}
	if model != "" && len(candidate.ModelStates) > 0 {
		state := candidate.ModelStates[model]
		if state == nil {
			state = candidate.ModelStates[canonicalModelKey(model)]
		}
		if state != nil {
			if state.Status == StatusDisabled {
				return false
			}
			if state.Quota.Exceeded && (state.Quota.NextRecoverAt.IsZero() || state.Quota.NextRecoverAt.After(now)) {
				return false
			}
			if shouldRebindSessionAffinityOnError(state.LastError) {
				return false
			}
		}
	}
	return true
}

func (s *SessionAffinitySelector) unavailableBoundAuthError(candidates []*Auth, model, authID string, now time.Time) *Error {
	if s != nil && (s.rebindOnQuotaOnly || s.rebindOnNever) && s.shouldPreserveBindingWhenUnavailable(candidates, model, authID, now) {
		return &Error{
			Code:       "session_auth_retry",
			Message:    "bound session credential is transiently unavailable",
			Retryable:  false,
			HTTPStatus: http.StatusServiceUnavailable,
		}
	}
	return &Error{
		Code:       "session_auth_unavailable",
		Message:    "bound session credential is unavailable",
		Retryable:  false,
		HTTPStatus: http.StatusTooManyRequests,
	}
}

// sessionPattern matches Claude Code user_id format:
// user_{hash}_account__session_{uuid}
var sessionPattern = regexp.MustCompile(`_session_([a-f0-9-]+)$`)

// SessionAffinitySelector wraps another selector with session-sticky behavior.
// It extracts session ID from multiple sources and maintains session-to-auth
// mappings with automatic failover when the bound auth becomes unavailable.
//
// Pick is lock-free at the selector level: SessionCache is already thread-safe
// and the fallback selector handles its own synchronization, so a shared mutex
// here would serialize every session-affinity request for no benefit.
type SessionAffinitySelector struct {
	fallback Selector
	cache    *SessionCache
	// lcp keeps a bounded Merkle-prefix index for requests that do not carry a
	// stable session ID (and for forks whose explicit ID changes).
	lcp               *cliproxysession.MerklePrefixMatcher
	rebindOnQuotaOnly bool
	rebindOnNever     bool
}

const (
	// SessionAffinityRebindOnAny rebinds an established session on any failure.
	SessionAffinityRebindOnAny = "any"
	// SessionAffinityRebindOnQuota preserves bindings across transient failures
	// while still rebinding for quota and authentication failures.
	SessionAffinityRebindOnQuota = "quota"
	// SessionAffinityRebindOnNever never moves an established session binding.
	SessionAffinityRebindOnNever = "never"
)

func normalizeSessionAffinityRebindOn(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == SessionAffinityRebindOnQuota {
		return SessionAffinityRebindOnQuota
	}
	if normalized == SessionAffinityRebindOnNever {
		return SessionAffinityRebindOnNever
	}
	return SessionAffinityRebindOnAny
}

// SessionAffinityConfig configures the session affinity selector.
type SessionAffinityConfig struct {
	Fallback Selector
	TTL      time.Duration
	RebindOn string
}

// NewSessionAffinitySelector creates a new session-aware selector.
func NewSessionAffinitySelector(fallback Selector) *SessionAffinitySelector {
	return NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{
		Fallback: fallback,
		TTL:      time.Hour,
	})
}

// NewSessionAffinitySelectorWithConfig creates a selector with custom configuration.
func NewSessionAffinitySelectorWithConfig(cfg SessionAffinityConfig) *SessionAffinitySelector {
	if cfg.Fallback == nil {
		cfg.Fallback = &RoundRobinSelector{}
	}
	if cfg.TTL <= 0 {
		cfg.TTL = time.Hour
	}
	rebindMode := normalizeSessionAffinityRebindOn(cfg.RebindOn)
	return &SessionAffinitySelector{
		fallback:          cfg.Fallback,
		cache:             NewSessionCache(cfg.TTL),
		lcp:               cliproxysession.NewMerklePrefixMatcher(cfg.TTL),
		rebindOnQuotaOnly: rebindMode == SessionAffinityRebindOnQuota,
		rebindOnNever:     rebindMode == SessionAffinityRebindOnNever,
	}
}

// Pick selects an auth with session affinity when possible.
// Priority for session ID extraction:
//  1. metadata.user_id (Claude Code format) - highest priority
//  2. X-Session-ID / Session_id / Conversation_id header
//  3. execution session metadata / explicit body session identifiers
//  4. metadata.user_id (non-Claude Code format)
//  5. prompt_cache_key / metadata.prompt_cache_key
//  6. client principal metadata
//  7. Hash-based fallback from messages
//
// Note: The cache key includes provider and session ID, but intentionally does
// not include model. Claude Code and similar clients can issue multiple model
// requests concurrently for one session; binding by model would split one
// client across multiple credentials.
func (s *SessionAffinitySelector) Pick(ctx context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	var entry *log.Entry
	debugLog := func(format string, args ...any) {
		if !log.IsLevelEnabled(log.DebugLevel) {
			return
		}
		if entry == nil {
			entry = selectorLogEntry(ctx)
		}
		entry.Debugf(format, args...)
	}
	infoLog := func(format string, args ...any) {
		if !log.IsLevelEnabled(log.InfoLevel) {
			return
		}
		if entry == nil {
			entry = selectorLogEntry(ctx)
		}
		entry.Infof(format, args...)
	}

	primaryID, fallbackID := extractSessionIDs(opts.Headers, opts.OriginalRequest, opts.Metadata)
	if info, ok := cliproxysession.ExtractSessionInfo(opts.Headers, opts.OriginalRequest, opts.Metadata); ok {
		if primaryID == "" {
			primaryID = info.SessionID
		}
		if fallbackID == "" {
			fallbackID = info.ParentSessionID
		}
	}
	if primaryID == "" {
		debugLog("session-affinity: no session ID extracted, falling back to default selector | provider=%s model=%s", provider, model)
		return s.fallback.Pick(ctx, provider, model, opts, auths)
	}

	// No outer lock: SessionCache is thread-safe on its own and the fallback
	// selector handles its own synchronization. Holding a shared mutex here
	// would serialize every request and defeat the purpose of sharding work
	// across sessions.
	now := time.Now()
	availabilityCandidates := auths
	if _, weighted := s.fallback.(*WeightedRoundRobinSelector); weighted {
		availabilityCandidates = positiveWeightAuths(auths)
	}
	available, err := getAvailableAuths(availabilityCandidates, provider, model, now)
	if err != nil {
		return nil, err
	}

	// Merkle LCP affinity is evaluated before the legacy flat cache. It is
	// intentionally scoped to provider/caller, so opaque client prompts cannot
	// become cross-tenant global routing keys.
	var lcpTurns []cliproxysession.CanonicalTurn
	preserveBindingAuthID := ""
	lcpNamespace := strings.ToLower(strings.TrimSpace(provider))
	if scope := metadataStringValue(opts.Metadata, cliproxyexecutor.CallerScopeMetadataKey); scope != "" {
		lcpNamespace += "::" + scope
	}
	if s.lcp != nil && len(opts.OriginalRequest) > 0 {
		lcpTurns = cliproxysession.ExtractCanonicalTurns(opts.SourceFormat, opts.OriginalRequest)
		if match, ok := s.lcp.Match(lcpNamespace, lcpTurns); ok && match.AuthID != "" {
			matchedAvailable := false
			for _, candidate := range available {
				if candidate != nil && candidate.ID == match.AuthID {
					matchedAvailable = true
					if primaryID != "" {
						s.cache.Set(sessionAffinityCacheKey(provider, primaryID, opts.Metadata), candidate.ID)
					}
					return candidate, nil
				}
			}
			if !matchedAvailable && s.shouldPreserveBindingWhenUnavailable(availabilityCandidates, model, match.AuthID, now) {
				preserveBindingAuthID = match.AuthID
				forceNewUpstreamSessionForNextCredential(&opts)
				infoLog("session-affinity: LCP binding transiently unavailable, failover without rebinding | session=%s bound_auth=%s provider=%s model=%s", truncateSessionID(match.SessionID), match.AuthID, provider, model)
			}
			if !matchedAvailable && s.rebindOnNever {
				infoLog("session-affinity: LCP binding unavailable, refusing failover | session=%s bound_auth=%s provider=%s model=%s", truncateSessionID(match.SessionID), match.AuthID, provider, model)
				return nil, s.unavailableBoundAuthError(availabilityCandidates, model, match.AuthID, now)
			}
		}
	}

	cacheKey := sessionAffinityCacheKey(provider, primaryID, opts.Metadata)
	forceFreshUpstream := s.cache.ForceNewPending(cacheKey)

	if cachedAuthID, ok := s.cache.GetAndRefresh(cacheKey); ok {
		for _, auth := range available {
			if auth.ID == cachedAuthID {
				debugLog("session-affinity: cache hit | session=%s auth=%s provider=%s model=%s", truncateSessionID(primaryID), auth.ID, provider, model)
				return auth, nil
			}
		}
		if s.rebindOnNever {
			infoLog("session-affinity: cache hit but auth unavailable, refusing failover | session=%s bound_auth=%s provider=%s model=%s", truncateSessionID(primaryID), cachedAuthID, provider, model)
			return nil, s.unavailableBoundAuthError(availabilityCandidates, model, cachedAuthID, now)
		}
		// Cached auth not available, reselect via fallback selector for even distribution
		forceNewUpstreamSessionForNextCredential(&opts)
		auth, err := s.fallback.Pick(ctx, provider, model, opts, auths)
		if err != nil {
			return nil, err
		}
		if s.shouldPreserveBindingWhenUnavailable(availabilityCandidates, model, cachedAuthID, now) {
			infoLog("session-affinity: cache hit but auth transiently unavailable, failover without rebinding | session=%s bound_auth=%s failover_auth=%s provider=%s model=%s", truncateSessionID(primaryID), cachedAuthID, auth.ID, provider, model)
			return auth, nil
		}
		s.cache.Set(cacheKey, auth.ID)
		infoLog("session-affinity: cache hit but auth unavailable, reselected | session=%s auth=%s provider=%s model=%s", truncateSessionID(primaryID), auth.ID, provider, model)
		return auth, nil
	}

	fallbackKey := ""
	if fallbackID != "" && fallbackID != primaryID {
		fallbackKey = sessionAffinityCacheKey(provider, fallbackID, opts.Metadata)
		if s.cache.ForceNewPending(fallbackKey) {
			forceFreshUpstream = true
		}
		if cachedAuthID, ok := s.cache.Get(fallbackKey); ok {
			for _, auth := range available {
				if auth.ID == cachedAuthID {
					if forceFreshUpstream {
						forceNewUpstreamSessionForNextCredential(&opts)
						consumeForceNewMarkers(s.cache, cacheKey, fallbackKey)
					}
					s.cache.Set(cacheKey, auth.ID)
					infoLog("session-affinity: fallback cache hit | session=%s fallback=%s auth=%s provider=%s model=%s", truncateSessionID(primaryID), truncateSessionID(fallbackID), auth.ID, provider, model)
					return auth, nil
				}
			}
			if s.rebindOnNever {
				infoLog("session-affinity: fallback cache hit but auth unavailable, refusing failover | session=%s fallback=%s bound_auth=%s provider=%s model=%s", truncateSessionID(primaryID), truncateSessionID(fallbackID), cachedAuthID, provider, model)
				return nil, s.unavailableBoundAuthError(availabilityCandidates, model, cachedAuthID, now)
			}
			if !s.shouldPreserveBindingWhenUnavailable(availabilityCandidates, model, cachedAuthID, now) {
				preserveBindingAuthID = ""
			} else {
				preserveBindingAuthID = cachedAuthID
			}
			forceNewUpstreamSessionForNextCredential(&opts)
		}
	}

	if forceFreshUpstream {
		forceNewUpstreamSessionForNextCredential(&opts)
	}

	auth, err := s.fallback.Pick(ctx, provider, model, opts, auths)
	if err != nil {
		return nil, err
	}
	if forceFreshUpstream {
		consumeForceNewMarkers(s.cache, cacheKey, fallbackKey)
	}
	if preserveBindingAuthID == "" {
		s.cache.Set(cacheKey, auth.ID)
		if s.lcp != nil && len(lcpTurns) > 0 {
			s.lcp.Bind(lcpNamespace, lcpTurns, auth.ID)
		}
		infoLog("session-affinity: cache miss, new binding | session=%s auth=%s provider=%s model=%s", truncateSessionID(primaryID), auth.ID, provider, model)
	} else {
		infoLog("session-affinity: transient failover without rebinding | session=%s bound_auth=%s failover_auth=%s provider=%s model=%s", truncateSessionID(primaryID), preserveBindingAuthID, auth.ID, provider, model)
	}
	return auth, nil
}

func sessionAffinityCacheKey(provider, sessionID string, metadata map[string]any) string {
	scope := metadataStringValue(metadata, cliproxyexecutor.ProviderScopeMetadataKey)
	if scope == "" {
		scope = strings.TrimSpace(strings.ToLower(provider))
	}
	return scope + "::" + sessionID
}

func selectorLogEntry(ctx context.Context) *log.Entry {
	if ctx == nil {
		return log.NewEntry(log.StandardLogger())
	}
	if reqID := logging.GetRequestID(ctx); reqID != "" {
		return log.WithField("request_id", reqID)
	}
	return log.NewEntry(log.StandardLogger())
}

// truncateSessionID shortens session ID for logging (first 8 chars + "...")
func truncateSessionID(id string) string {
	if len(id) <= 20 {
		return id
	}
	return id[:8] + "..."
}

// Stop releases resources held by the selector.
func (s *SessionAffinitySelector) Stop() {
	if s.cache != nil {
		s.cache.Stop()
	}
}

// InvalidateAuth removes all session bindings for a specific auth.
// Called when an auth becomes rate-limited or unavailable.
func (s *SessionAffinitySelector) InvalidateAuth(authID string) {
	if s != nil && s.rebindOnNever {
		return
	}
	if s.cache != nil {
		s.cache.InvalidateAuth(authID)
	}
}

// ExtractSessionID extracts session identifier from multiple sources.
// Priority order:
//  1. metadata.user_id (Claude Code format with _session_{uuid}) - highest priority for Claude Code clients
//  2. Thread_id / thread-id header or turn metadata (Codex)
//  3. X-Session-ID header
//  4. Conversation_id header
//  5. Session_id / session-id header (Codex)
//  6. execution session metadata
//  7. explicit body session_id / thread_id fields
//  8. X-Client-Request-Id header (PI)
//  9. metadata.user_id (non-Claude Code format)
//  10. explicit conversation_id fields
//  11. prompt_cache_key / metadata.prompt_cache_key in request body
//  12. client principal metadata
//  13. Stable hash from first few messages content (fallback)
func ExtractSessionID(headers http.Header, payload []byte, metadata map[string]any) string {
	primary, _ := extractSessionIDs(headers, payload, metadata)
	return primary
}

// extractSessionIDs returns (primaryID, fallbackID) for session affinity.
// primaryID: full hash including assistant response (stable after first turn)
// fallbackID: short hash without assistant (used to inherit binding from first turn)
func extractSessionIDs(headers http.Header, payload []byte, metadata map[string]any) (string, string) {
	// 1. metadata.user_id with Claude Code session format (highest priority)
	if len(payload) > 0 {
		userID := gjson.GetBytes(payload, "metadata.user_id").String()
		if userID != "" {
			// Old format: user_{hash}_account__session_{uuid}
			if matches := sessionPattern.FindStringSubmatch(userID); len(matches) >= 2 {
				id := "claude:" + matches[1]
				return id, ""
			}
			// New format: JSON object with session_id field
			// e.g. {"device_id":"...","account_uuid":"...","session_id":"uuid"}
			if len(userID) > 0 && userID[0] == '{' {
				if sid := gjson.Get(userID, "session_id").String(); sid != "" {
					return "claude:" + sid, ""
				}
			}
		}
	}

	// 2. Thread_id / thread-id header or turn metadata (Codex). Official
	// Codex uses thread_id as prompt_cache_key, so auth affinity must follow
	// the same identity to avoid mixing independent threads under one session.
	if headers != nil {
		for _, key := range []string{"Thread_id", "thread-id", "X-Thread-ID"} {
			if tid := strings.TrimSpace(headers.Get(key)); tid != "" {
				return "codex-thread:" + tid, ""
			}
		}
		if raw := strings.TrimSpace(headers.Get("X-Codex-Turn-Metadata")); raw != "" {
			if threadID := strings.TrimSpace(gjson.Get(raw, "thread_id").String()); threadID != "" {
				return "codex-thread:" + threadID, ""
			}
		}
	}
	if len(payload) > 0 {
		if threadID := strings.TrimSpace(gjson.GetBytes(payload, "client_metadata.x-codex-turn-metadata.thread_id").String()); threadID != "" {
			return "codex-thread:" + threadID, ""
		}
		if raw := strings.TrimSpace(gjson.GetBytes(payload, "client_metadata.x-codex-turn-metadata").String()); raw != "" {
			if threadID := strings.TrimSpace(gjson.Get(raw, "thread_id").String()); threadID != "" {
				return "codex-thread:" + threadID, ""
			}
		}
	}

	// 3. X-Session-ID header
	if headers != nil {
		if sid := headers.Get("X-Session-ID"); sid != "" {
			return "header:" + sid, ""
		}
	}

	// 4. Conversation_id header.
	if headers != nil {
		if convID := headers.Get("Conversation_id"); convID != "" {
			return "conv:" + convID, ""
		}
	}

	// 5. Session_id / session-id header (Codex)
	if headers != nil {
		for _, key := range []string{"Session_id", "session_id", "Session-Id", "session-id"} {
			if sid := strings.TrimSpace(headers.Get(key)); sid != "" {
				return "codex:" + sid, ""
			}
		}
		if raw := strings.TrimSpace(headers.Get("X-Codex-Turn-Metadata")); raw != "" {
			if sessionID := strings.TrimSpace(gjson.Get(raw, "session_id").String()); sessionID != "" {
				return "codex:" + sessionID, ""
			}
		}
	}

	// 6. explicit execution session metadata (Responses websocket/session handlers)
	if sessionID := metadataStringValue(metadata, cliproxyexecutor.ExecutionSessionMetadataKey); sessionID != "" {
		return "exec:" + sessionID, ""
	}

	if len(payload) == 0 {
		if principal := metadataStringValue(metadata, cliproxyexecutor.ClientPrincipalMetadataKey); principal != "" {
			return "client:" + principal, ""
		}
		return "", ""
	}

	// 7. explicit body session/thread identifiers
	for _, candidate := range []struct {
		path   string
		prefix string
	}{
		{path: "client_metadata.x-codex-turn-metadata.thread_id", prefix: "codex-thread:"},
		{path: "client_metadata.x-codex-turn-metadata.session_id", prefix: "codex:"},
		{path: "metadata.session_id", prefix: "session:"},
		{path: "metadata.sessionId", prefix: "session:"},
		{path: "session_id", prefix: "session:"},
		{path: "sessionId", prefix: "session:"},
		{path: "metadata.thread_id", prefix: "thread:"},
		{path: "metadata.threadId", prefix: "thread:"},
		{path: "thread_id", prefix: "thread:"},
		{path: "threadId", prefix: "thread:"},
	} {
		if sessionID := strings.TrimSpace(gjson.GetBytes(payload, candidate.path).String()); sessionID != "" {
			return candidate.prefix + sessionID, ""
		}
	}
	if raw := strings.TrimSpace(gjson.GetBytes(payload, "client_metadata.x-codex-turn-metadata").String()); raw != "" {
		if threadID := strings.TrimSpace(gjson.Get(raw, "thread_id").String()); threadID != "" {
			return "codex-thread:" + threadID, ""
		}
		if sessionID := strings.TrimSpace(gjson.Get(raw, "session_id").String()); sessionID != "" {
			return "codex:" + sessionID, ""
		}
	}

	// 8. X-Client-Request-Id header (PI). Keep this behind Codex turn/session
	// identity because some clients send a fresh request id every turn while
	// carrying the stable thread id in the request body.
	if headers != nil {
		if rid := strings.TrimSpace(headers.Get("X-Client-Request-Id")); rid != "" {
			return "clientreq:" + rid, ""
		}
	}

	// 9. metadata.user_id (non-Claude Code format)
	userID := gjson.GetBytes(payload, "metadata.user_id").String()
	if userID != "" {
		return "user:" + userID, ""
	}

	// 10. explicit conversation identifiers
	for _, path := range []string{
		"metadata.conversation_id",
		"metadata.conversationId",
		"conversation_id",
		"conversationId",
	} {
		if convID := strings.TrimSpace(gjson.GetBytes(payload, path).String()); convID != "" {
			return "conv:" + convID, ""
		}
	}

	// 11. prompt_cache_key / metadata.prompt_cache_key
	if promptCacheKey := gjson.GetBytes(payload, "prompt_cache_key").String(); promptCacheKey != "" {
		return "cache:" + promptCacheKey, ""
	}
	if promptCacheKey := gjson.GetBytes(payload, "metadata.prompt_cache_key").String(); promptCacheKey != "" {
		return "cache:" + promptCacheKey, ""
	}

	// 12. client principal metadata
	if principal := metadataStringValue(metadata, cliproxyexecutor.ClientPrincipalMetadataKey); principal != "" {
		return "client:" + principal, ""
	}

	// 13. Hash-based fallback from message content
	return extractMessageHashIDs(payload)
}

func metadataStringValue(metadata map[string]any, key string) string {
	if len(metadata) == 0 || key == "" {
		return ""
	}
	raw, ok := metadata[key]
	if !ok || raw == nil {
		return ""
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []byte:
		return strings.TrimSpace(string(value))
	default:
		return ""
	}
}

func extractMessageHashIDs(payload []byte) (primaryID, fallbackID string) {
	var systemPrompt, firstUserMsg, firstAssistantMsg string

	// OpenAI/Claude messages format
	messages := gjson.GetBytes(payload, "messages")
	if messages.Exists() && messages.IsArray() {
		messages.ForEach(func(_, msg gjson.Result) bool {
			role := msg.Get("role").String()
			content := extractMessageContent(msg.Get("content"))
			if content == "" {
				return true
			}

			switch role {
			case "system":
				if systemPrompt == "" {
					systemPrompt = truncateString(content, 100)
				}
			case "user":
				if firstUserMsg == "" {
					firstUserMsg = truncateString(content, 100)
				}
			case "assistant":
				if firstAssistantMsg == "" {
					firstAssistantMsg = truncateString(content, 100)
				}
			}

			if systemPrompt != "" && firstUserMsg != "" && firstAssistantMsg != "" {
				return false
			}
			return true
		})
	}

	// Claude API: top-level "system" field (array or string)
	if systemPrompt == "" {
		topSystem := gjson.GetBytes(payload, "system")
		if topSystem.Exists() {
			if topSystem.IsArray() {
				topSystem.ForEach(func(_, part gjson.Result) bool {
					if text := part.Get("text").String(); text != "" && systemPrompt == "" {
						systemPrompt = truncateString(text, 100)
						return false
					}
					return true
				})
			} else if topSystem.Type == gjson.String {
				systemPrompt = truncateString(topSystem.String(), 100)
			}
		}
	}

	// Alternate provider format
	if systemPrompt == "" && firstUserMsg == "" {
		sysInstr := gjson.GetBytes(payload, "systemInstruction.parts")
		if sysInstr.Exists() && sysInstr.IsArray() {
			sysInstr.ForEach(func(_, part gjson.Result) bool {
				if text := part.Get("text").String(); text != "" && systemPrompt == "" {
					systemPrompt = truncateString(text, 100)
					return false
				}
				return true
			})
		}

		contents := gjson.GetBytes(payload, "contents")
		if contents.Exists() && contents.IsArray() {
			contents.ForEach(func(_, msg gjson.Result) bool {
				role := msg.Get("role").String()
				msg.Get("parts").ForEach(func(_, part gjson.Result) bool {
					text := part.Get("text").String()
					if text == "" {
						return true
					}
					switch role {
					case "user":
						if firstUserMsg == "" {
							firstUserMsg = truncateString(text, 100)
						}
					case "model":
						if firstAssistantMsg == "" {
							firstAssistantMsg = truncateString(text, 100)
						}
					}
					return false
				})
				if firstUserMsg != "" && firstAssistantMsg != "" {
					return false
				}
				return true
			})
		}
	}

	// OpenAI Responses API format (v1/responses)
	if systemPrompt == "" && firstUserMsg == "" {
		if instr := gjson.GetBytes(payload, "instructions").String(); instr != "" {
			systemPrompt = truncateString(instr, 100)
		}

		input := gjson.GetBytes(payload, "input")
		if input.Exists() && input.IsArray() {
			input.ForEach(func(_, item gjson.Result) bool {
				itemType := item.Get("type").String()
				if itemType == "reasoning" {
					return true
				}
				// Skip non-message typed items (function_call, function_call_output, etc.)
				// but allow items with no type that have a role (inline message format).
				if itemType != "" && itemType != "message" {
					return true
				}

				role := item.Get("role").String()
				if itemType == "" && role == "" {
					return true
				}

				// Handle both string content and array content (multimodal).
				content := item.Get("content")
				var text string
				if content.Type == gjson.String {
					text = content.String()
				} else {
					text = extractResponsesAPIContent(content)
				}
				if text == "" {
					return true
				}

				switch role {
				case "developer", "system":
					if systemPrompt == "" {
						systemPrompt = truncateString(text, 100)
					}
				case "user":
					if firstUserMsg == "" {
						firstUserMsg = truncateString(text, 100)
					}
				case "assistant":
					if firstAssistantMsg == "" {
						firstAssistantMsg = truncateString(text, 100)
					}
				}

				if firstUserMsg != "" && firstAssistantMsg != "" {
					return false
				}
				return true
			})
		}
	}

	if systemPrompt == "" && firstUserMsg == "" {
		return "", ""
	}

	shortHash := computeSessionHash(systemPrompt, firstUserMsg, "")
	if firstAssistantMsg == "" {
		return shortHash, ""
	}

	fullHash := computeSessionHash(systemPrompt, firstUserMsg, firstAssistantMsg)
	return fullHash, shortHash
}

func computeSessionHash(systemPrompt, userMsg, assistantMsg string) string {
	h := fnv.New64a()
	if systemPrompt != "" {
		h.Write([]byte("sys:" + systemPrompt + "\n"))
	}
	if userMsg != "" {
		h.Write([]byte("usr:" + userMsg + "\n"))
	}
	if assistantMsg != "" {
		h.Write([]byte("ast:" + assistantMsg + "\n"))
	}
	return fmt.Sprintf("msg:%016x", h.Sum64())
}

func truncateString(s string, maxLen int) string {
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}

// extractMessageContent extracts text content from a message content field.
// Handles both string content and array content (multimodal messages).
// For array content, extracts text from all text-type elements.
func extractMessageContent(content gjson.Result) string {
	// String content: "Hello world"
	if content.Type == gjson.String {
		return content.String()
	}

	// Array content: [{"type":"text","text":"Hello"},{"type":"image",...}]
	if content.IsArray() {
		var texts []string
		content.ForEach(func(_, part gjson.Result) bool {
			// Handle Claude format: {"type":"text","text":"content"}
			if part.Get("type").String() == "text" {
				if text := part.Get("text").String(); text != "" {
					texts = append(texts, text)
				}
			}
			// Handle OpenAI format: {"type":"text","text":"content"}
			// Same structure as Claude, already handled above
			return true
		})
		if len(texts) > 0 {
			return strings.Join(texts, " ")
		}
	}

	return ""
}

func extractResponsesAPIContent(content gjson.Result) string {
	if !content.IsArray() {
		return ""
	}
	var texts []string
	content.ForEach(func(_, part gjson.Result) bool {
		partType := part.Get("type").String()
		if partType == "input_text" || partType == "output_text" || partType == "text" {
			if text := part.Get("text").String(); text != "" {
				texts = append(texts, text)
			}
		}
		return true
	})
	if len(texts) > 0 {
		return strings.Join(texts, " ")
	}
	return ""
}

// extractSessionID is kept for backward compatibility.
// Deprecated: Use ExtractSessionID instead.
func extractSessionID(payload []byte) string {
	return ExtractSessionID(nil, payload, nil)
}
