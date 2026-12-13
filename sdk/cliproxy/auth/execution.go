package auth

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executionregistry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	log "github.com/sirupsen/logrus"
)

type executionRetryPlan struct {
	providers           []string
	opts                cliproxyexecutor.Options
	maxRetryCredentials int
	maxWait             time.Duration
}

func (m *Manager) prepareExecutionRetryPlan(providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (executionRetryPlan, error) {
	normalized := m.normalizeProviders(providers)
	if len(normalized) == 0 {
		return executionRetryPlan{}, &Error{Code: "provider_not_found", Message: "no provider supplied"}
	}
	opts = ensureRequestedModelMetadata(opts, req.Model)
	ensureOptionsMetadata(&opts)

	_, maxRetryCredentials, maxWait := m.retrySettings()
	return executionRetryPlan{
		providers:           normalized,
		opts:                opts,
		maxRetryCredentials: maxRetryCredentialsFromMetadata(opts.Metadata, maxRetryCredentials),
		maxWait:             maxWait,
	}, nil
}

func executeWithCooldown[T any](ctx context.Context, m *Manager, plan executionRetryPlan, model string, executeOnce func([]string, cliproxyexecutor.Options, int) (T, error)) (T, error) {
	var zero T
	var lastErr error
	for attempt := 0; ; attempt++ {
		result, errExecute := executeOnce(plan.providers, plan.opts, plan.maxRetryCredentials)
		if errExecute == nil {
			return result, nil
		}
		if isRequestStopError(errExecute) {
			return zero, unwrapRequestStopError(errExecute)
		}
		lastErr = errExecute
		wait, shouldRetry := m.shouldRetryAfterError(errExecute, attempt, plan.providers, model, plan.maxWait)
		if !shouldRetry {
			break
		}
		if errWait := waitForCooldown(ctx, wait); errWait != nil {
			return zero, errWait
		}
	}
	if lastErr != nil {
		return zero, lastErr
	}
	return zero, &Error{Code: "auth_not_found", Message: "no auth available"}
}

// Execute performs a non-streaming execution using the configured selector and executor.
// It supports multiple providers for the same model and round-robins the starting provider per model.
func (m *Manager) Execute(ctx context.Context, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	plan, errPlan := m.prepareExecutionRetryPlan(providers, req, opts)
	if errPlan != nil {
		return cliproxyexecutor.Response{}, errPlan
	}
	return executeWithCooldown(ctx, m, plan, req.Model, func(providers []string, opts cliproxyexecutor.Options, maxRetryCredentials int) (cliproxyexecutor.Response, error) {
		return m.executeResponseMixedOnce(ctx, providers, req, opts, maxRetryCredentials, responseExecutionModeExecute)
	})
}

// ExecuteCount counts tokens using the configured selector and executor.
// It supports multiple providers for the same model and round-robins the starting provider per model.
func (m *Manager) ExecuteCount(ctx context.Context, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	plan, errPlan := m.prepareExecutionRetryPlan(providers, req, opts)
	if errPlan != nil {
		return cliproxyexecutor.Response{}, errPlan
	}
	return executeWithCooldown(ctx, m, plan, req.Model, func(providers []string, opts cliproxyexecutor.Options, maxRetryCredentials int) (cliproxyexecutor.Response, error) {
		return m.executeResponseMixedOnce(ctx, providers, req, opts, maxRetryCredentials, responseExecutionModeCount)
	})
}

// ExecuteStream performs a streaming execution using the configured selector and executor.
// It supports multiple providers for the same model and round-robins the starting provider per model.
func (m *Manager) ExecuteStream(ctx context.Context, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, errPlan := m.prepareExecutionRetryPlan(providers, req, opts)
	if errPlan != nil {
		return nil, errPlan
	}
	result, errStream := executeWithCooldown(ctx, m, plan, req.Model, func(providers []string, opts cliproxyexecutor.Options, maxRetryCredentials int) (*cliproxyexecutor.StreamResult, error) {
		return m.executeStreamMixedOnce(ctx, providers, req, opts, maxRetryCredentials)
	})
	if errStream != nil {
		var bootstrapErr *streamBootstrapError
		if errors.As(errStream, &bootstrapErr) && bootstrapErr != nil {
			return streamErrorResult(bootstrapErr.Headers(), bootstrapErr.cause), nil
		}
		return nil, errStream
	}
	return result, nil
}

type mixedExecutionPolicy struct {
	retryLabel                  string
	usePreviousResponseAffinity bool
	responseMode                responseExecutionMode
	prepareResponseContext      bool
}

type mixedExecutionState struct {
	ctx                 context.Context
	providers           []string
	req                 cliproxyexecutor.Request
	opts                cliproxyexecutor.Options
	maxRetryCredentials int
	routeModel          string
	tried               map[string]struct{}
	attempted           map[string]struct{}
	lastErr             error
	homeMode            bool
	homeAuthCount       int
	disableModelAlias   bool
	fileLease           *authInFlightLease
}

type preparedMixedCredential struct {
	auth      *Auth
	executor  ProviderExecutor
	provider  string
	ctx       context.Context
	models    []string
	pooled    bool
	homeScope *executionregistry.Scope
}

func newMixedExecutionState(ctx context.Context, m *Manager, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, maxRetryCredentials int) (mixedExecutionState, error) {
	if len(providers) == 0 {
		return mixedExecutionState{}, &Error{Code: "provider_not_found", Message: "no provider supplied"}
	}
	routeModel := req.Model
	opts = ensureRequestedModelMetadata(opts, routeModel)
	ensureOptionsMetadata(&opts)
	return mixedExecutionState{
		ctx:                 ctx,
		providers:           providers,
		req:                 req,
		opts:                opts,
		maxRetryCredentials: maxRetryCredentials,
		routeModel:          routeModel,
		tried:               borrowAuthIDSet(),
		attempted:           borrowAuthIDSet(),
		homeMode:            m.HomeEnabled(),
		homeAuthCount:       1,
		disableModelAlias:   disableModelAliasFromOptions(opts),
	}, nil
}

func (state *mixedExecutionState) close() {
	if state == nil {
		return
	}
	state.fileLease.Close()
	releaseAuthIDSet(state.tried)
	releaseAuthIDSet(state.attempted)
	state.tried = nil
	state.attempted = nil
}

func authFileBusyError() error {
	return wrapRequestStopError(&Error{
		Code:       "auth_file_concurrency_exceeded",
		Message:    "authentication file concurrency limit reached",
		Retryable:  true,
		HTTPStatus: http.StatusTooManyRequests,
	})
}

func (state *mixedExecutionState) nextCredential(m *Manager, policy mixedExecutionPolicy) (*preparedMixedCredential, error) {
	fileBusy := false
	for {
		state.fileLease.Close()
		state.fileLease = nil
		if shouldStopCredentialFailover(state.homeMode, state.maxRetryCredentials, state.attempted, state.lastErr, state.opts) {
			return nil, m.credentialRetryLimitReachedError(state.ctx, policy.retryLabel, state.providers, state.routeModel, state.opts, state.maxRetryCredentials, state.attempted, state.lastErr)
		}
		pickOpts := state.opts
		if state.homeMode {
			pickOpts = withHomeAuthCount(state.opts, state.homeAuthCount)
		}
		previousResponseID := ""
		previousResponseAuthID := ""
		previousResponseInvalidated := false
		if policy.usePreviousResponseAffinity {
			previousResponseID, previousResponseAuthID, previousResponseInvalidated = m.previousResponsePinnedAuthID(state.ctx, state.req, pickOpts)
			if previousResponseInvalidated && remoteCompactionInput(state.req, pickOpts) {
				return nil, &Error{Code: "previous_response_auth_changed", Message: "remote compaction state belongs to a replaced credential; start a new conversation", HTTPStatus: http.StatusConflict}
			}
			if previousResponseInvalidated {
				forceNewUpstreamSessionForNextCredential(&pickOpts)
			}
			if previousResponseAuthID != "" {
				pickOpts = withPinnedAuthMetadata(pickOpts, previousResponseAuthID)
			}
		}
		auth, executor, provider, errPick := m.pickNextMixed(state.ctx, state.providers, state.routeModel, pickOpts, state.tried)
		if errPick != nil && previousResponseAuthID != "" && isRecoverableAffinityPickError(errPick) {
			if remoteCompactionInput(state.req, pickOpts) {
				return nil, &Error{Code: "previous_response_auth_changed", Message: "remote compaction state belongs to an unavailable credential; start a new conversation", HTTPStatus: http.StatusConflict}
			}
			m.invalidatePreviousResponseID(state.ctx, previousResponseID)
			fallbackPickOpts := state.opts
			if state.homeMode {
				fallbackPickOpts = withHomeAuthCount(state.opts, state.homeAuthCount)
			}
			forceNewUpstreamSessionForNextCredential(&fallbackPickOpts)
			auth, executor, provider, errPick = m.pickNextMixed(state.ctx, state.providers, state.routeModel, fallbackPickOpts, state.tried)
		}
		if errPick != nil {
			if fileBusy && state.lastErr == nil && (isRecoverableAffinityPickError(errPick) || isSessionAffinityBoundError(errPick)) {
				return nil, authFileBusyError()
			}
			if shouldReturnLastErrorOnPickFailure(state.homeMode, state.lastErr, errPick) {
				return nil, state.lastErr
			}
			return nil, errPick
		}

		state.tried[auth.ID] = struct{}{}
		models, pooled := m.preparedExecutionModels(auth, state.routeModel, state.disableModelAlias)
		if len(models) == 0 {
			continue
		}
		// Home dispatch manages its own distributed leases. Local file projections,
		// including Gemini virtual credentials, carry the backing file's path.
		if path := authFilePathForRemoval(auth); !state.homeMode && path != "" {
			path = filepath.Clean(path)
			if !filepath.IsAbs(path) {
				if absolute, err := filepath.Abs(path); err == nil {
					path = absolute
				}
			}
			key := AuthFileIDForPath(path, "")
			limit := m.runtimeConfigSnapshot().EffectiveAuthFileMaxConcurrency()
			state.fileLease = tryBeginInFlight(&m.authFileInFlightCounts, key, int64(limit))
			if state.fileLease == nil {
				if pinnedAuthIDFromMetadata(pickOpts.Metadata) == auth.ID {
					return nil, authFileBusyError()
				}
				fileBusy = true
				continue
			}
		}
		if log.IsLevelEnabled(log.DebugLevel) {
			debugLogAuthSelection(logEntryWithRequestID(state.ctx), auth, provider, state.req.Model)
		}
		publishSelectedAuthMetadata(state.opts.Metadata, auth.ID)

		execCtx := state.ctx
		execCtx = withExecutionAuthPrincipal(execCtx, auth)
		if rt := m.roundTripperFor(auth); rt != nil {
			execCtx = context.WithValue(execCtx, roundTripperContextKey{}, rt)
			execCtx = context.WithValue(execCtx, "cliproxy.roundtripper", rt)
		}
		if policy.prepareResponseContext {
			execCtx = contextWithRequestedModelAlias(execCtx, state.opts, state.routeModel)
			execCtx = policy.responseMode.withExecutionCallbacks(execCtx, m)
		}
		state.attempted[auth.ID] = struct{}{}
		prepareStartedAt := time.Now()
		preparedAuth, errPrepare := m.prepareRequestAuth(execCtx, executor, auth)
		if errPrepare != nil {
			result := Result{AuthID: auth.ID, Provider: provider, Model: state.routeModel, Success: false, Error: &Error{Message: errPrepare.Error()}}
			if status := statusCodeFromError(errPrepare); status > 0 {
				result.Error.HTTPStatus = status
			}
			m.MarkResult(execCtx, result)
			// A credential that fails to prepare (expired token, failed
			// refresh) never reaches the executor, so it would otherwise
			// vanish from the history despite consuming a failover slot.
			state.recordAttempt(&preparedMixedCredential{auth: auth, provider: provider}, prepareStartedAt, errPrepare)
			forceNewUpstreamSessionForNextCredential(&state.opts)
			state.lastErr = errPrepare
			continue
		}
		execCtx = withExecutionAuthPrincipal(execCtx, preparedAuth)
		return &preparedMixedCredential{
			auth:      preparedAuth,
			executor:  executor,
			provider:  provider,
			ctx:       execCtx,
			models:    models,
			pooled:    pooled,
			homeScope: homeScopeFromAuth(preparedAuth),
		}, nil
	}
}

// failCredential is the single funnel every credential failure passes through
// before failover moves on, which makes it the one place that sees the whole
// retry chain. Recording here keeps the per-attempt history complete without
// scattering bookkeeping across each protocol's error branches.
func (state *mixedExecutionState) failCredential(credential *preparedMixedCredential, startedAt time.Time, err error, forceFailover bool) error {
	state.recordAttempt(credential, startedAt, err)
	if !forceFailover && isRequestInvalidError(err) {
		return err
	}
	forceNewUpstreamSessionForNextCredential(&state.opts)
	state.lastErr = err
	if state.homeMode {
		state.homeAuthCount++
	}
	return nil
}

func (state *mixedExecutionState) recordAttempt(credential *preparedMixedCredential, startedAt time.Time, err error) {
	if state == nil || err == nil {
		return
	}
	attempt := logging.UpstreamAttempt{
		Model:     state.routeModel,
		Status:    statusCodeFromError(err),
		Kind:      classifyAttemptFailure(err),
		Message:   err.Error(),
		ElapsedMs: logging.AttemptElapsed(startedAt),
	}
	if credential != nil {
		attempt.Provider = credential.provider
		if credential.auth != nil {
			attempt.AuthID = credential.auth.ID
			attempt.AuthLabel = credential.auth.Label
		}
	}
	logging.RecordUpstreamAttempt(state.ctx, attempt)
}

type responseExecutionMode uint8

const (
	responseExecutionModeExecute responseExecutionMode = iota
	responseExecutionModeCount
)

func (mode responseExecutionMode) retryLabel() string {
	if mode == responseExecutionModeCount {
		return "execute_count"
	}
	return "execute"
}

func (mode responseExecutionMode) usesPreviousResponseAffinity() bool {
	return mode == responseExecutionModeExecute
}

func (mode responseExecutionMode) withExecutionCallbacks(ctx context.Context, m *Manager) context.Context {
	if mode != responseExecutionModeExecute {
		return ctx
	}
	return withExecutionCallbacks(ctx, m.handleExecutionRefreshUpdate, m.handleExecutionAuthUpdate, m.handleExecutionRateLimitUpdate, m.coordinatedRefreshForRequest)
}

func (mode responseExecutionMode) execute(ctx context.Context, executor ProviderExecutor, auth *Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	if mode == responseExecutionModeCount {
		return executor.CountTokens(ctx, auth, req, opts)
	}
	return executor.Execute(ctx, auth, req, opts)
}

func (mode responseExecutionMode) recordSuccess(m *Manager, ctx context.Context, auth *Auth, resp cliproxyexecutor.Response) {
	if mode == responseExecutionModeExecute && m.executionAuthPrincipalMatches(ctx, auth) {
		m.bindPreviousResponseFromPayload(ctx, auth.ID, resp.Payload)
	}
}

func (m *Manager) executeResponseMixedOnce(ctx context.Context, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, maxRetryCredentials int, mode responseExecutionMode) (cliproxyexecutor.Response, error) {
	state, errState := newMixedExecutionState(ctx, m, providers, req, opts, maxRetryCredentials)
	if errState != nil {
		return cliproxyexecutor.Response{}, errState
	}
	defer state.close()

	policy := mixedExecutionPolicy{
		retryLabel:                  mode.retryLabel(),
		usePreviousResponseAffinity: mode.usesPreviousResponseAffinity(),
		responseMode:                mode,
		prepareResponseContext:      true,
	}
	for {
		credential, errCredential := state.nextCredential(m, policy)
		if errCredential != nil {
			return cliproxyexecutor.Response{}, errCredential
		}

		var authErr error
		stopModelLoop := false
		credentialStartedAt := time.Now()
		poolModeRetries := m.apiKeyPoolModeRetries(credential.auth)
		transportRetries := m.requestRetryLimitForAuth(credential.auth)
		requestScopedContinue := false
		for _, upstreamModel := range credential.models {
			resultModel := m.stateModelForExecution(credential.auth, state.routeModel, upstreamModel, credential.pooled, state.disableModelAlias)
			execReq := state.req
			execReq.Model = upstreamModel
			if !state.disableModelAlias {
				execReq = m.withOAuthModelAliasReasoningEffort(execReq, credential.auth, state.routeModel, state.opts)
			}
			for retryAttempt := 0; ; retryAttempt++ {
				releaseAdmission, errAdmission := m.admitAuthExecution(credential.auth, resultModel, retryAttempt > 0)
				if errAdmission != nil {
					authErr = errAdmission
					stopModelLoop = true
					break
				}
				executionCtx := m.withExecutionSeq(credential.ctx)
				lease := m.beginAuthInFlight(credential.auth.ID)
				resp, errExec := func() (cliproxyexecutor.Response, error) {
					defer releaseAdmission()
					defer func() {
						if r := recover(); r != nil {
							lease.Close()
							panic(r)
						}
					}()
					return mode.execute(executionCtx, credential.executor, credential.auth, execReq, state.opts)
				}()
				lease.Close()
				result := Result{AuthID: credential.auth.ID, Provider: credential.provider, Model: resultModel, Success: errExec == nil, ExecutionSeq: executionCtx.Value(executionSeqContextKey{}).(uint64)}
				if errExec != nil {
					if errCtx := credential.ctx.Err(); errCtx != nil {
						if credential.homeScope != nil {
							credential.homeScope.End("context_cancelled")
						}
						return cliproxyexecutor.Response{}, errCtx
					}
					applyResultError(&result, errExec)
					if shouldRetryTransportErrorWithSameAuth(result.Error, retryAttempt, transportRetries) {
						logSameAuthTransportRetry(credential.ctx, credential.auth, credential.provider, resultModel, retryAttempt+1, transportRetries, errExec)
						continue
					}
					if shouldRetryClaudeOverloadWithSameAuth(credential.provider, errExec, retryAttempt, transportRetries) {
						logSameAuthClaudeOverloadRetry(credential.ctx, credential.auth, credential.provider, resultModel, retryAttempt+1, transportRetries, errExec)
						continue
					}
					if ra := retryAfterFromError(errExec); ra != nil {
						result.RetryAfter = ra
					}
					action, okAction := matchRequestScopedErrorAction(credential.auth, errExec, m.runtimeConfigSnapshot())
					applyRequestScopedActionToResult(action, okAction, &result)
					m.MarkResult(credential.ctx, result)
					if okAction {
						if isRequestScopedStop(action, okAction) {
							return cliproxyexecutor.Response{}, wrapRequestStopError(errExec)
						}
						authErr = errExec
						requestScopedContinue = true
						if result.AuthScoped {
							stopModelLoop = true
						}
						break
					}
					if isClaudeOverloadedFailure(credential.provider, errExec) {
						return cliproxyexecutor.Response{}, errExec
					}
					clearSelectedAuthMetadataForCredentialFailover(credential.provider, state.opts.Metadata, credential.auth.ID, errExec)
					authErr = errExec
					switch poolModeRetryDecisionForError(errExec, retryAttempt, poolModeRetries) {
					case poolModeRetryInvalidRequest:
						return cliproxyexecutor.Response{}, errExec
					case poolModeRetryRetry:
						continue
					}
					if result.AuthScoped || isAuthWideResultError(result.Error) {
						stopModelLoop = true
					}
					requestScopedContinue = false
					break
				}
				m.MarkResult(credential.ctx, result)
				mode.recordSuccess(m, credential.ctx, credential.auth, resp)
				if credential.homeScope != nil {
					credential.homeScope.End("execution_complete")
				}
				return resp, nil
			}
			if stopModelLoop {
				break
			}
		}
		if authErr != nil {
			if credential.homeScope != nil {
				credential.homeScope.End("credential_failed")
			}
			if errFailover := state.failCredential(credential, credentialStartedAt, authErr, requestScopedContinue); errFailover != nil {
				return cliproxyexecutor.Response{}, errFailover
			}
		}
	}
}
func (m *Manager) executeStreamMixedOnce(ctx context.Context, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, maxRetryCredentials int) (*cliproxyexecutor.StreamResult, error) {
	state, errState := newMixedExecutionState(ctx, m, providers, req, opts, maxRetryCredentials)
	if errState != nil {
		return nil, errState
	}
	defer state.close()

	policy := mixedExecutionPolicy{
		retryLabel:                  "execute_stream",
		usePreviousResponseAffinity: true,
	}
	for {
		credential, errCredential := state.nextCredential(m, policy)
		if errCredential != nil {
			return nil, errCredential
		}
		credentialStartedAt := time.Now()
		execReq := sanitizeDownstreamWebsocketFallbackRequest(credential.ctx, credential.auth, state.req)
		streamResult, errStream := m.executeStreamWithModelPool(
			credential.ctx,
			credential.executor,
			credential.auth,
			credential.provider,
			execReq,
			state.opts,
			state.routeModel,
			credential.models,
			credential.pooled,
			state.fileLease,
		)
		if errStream != nil {
			if credential.homeScope != nil {
				credential.homeScope.End("stream_failed")
			}
			if errCtx := credential.ctx.Err(); errCtx != nil {
				return nil, errCtx
			}
			if isRequestStopError(errStream) {
				return nil, errStream
			}
			if isRequestContinueError(errStream) {
				continueErr := unwrapRequestContinueError(errStream)
				if errFailover := state.failCredential(credential, credentialStartedAt, continueErr, true); errFailover != nil {
					return nil, errFailover
				}
				continue
			}
			if isClaudeOverloadedFailure(credential.provider, errStream) {
				return nil, errStream
			}
			if errFailover := state.failCredential(credential, credentialStartedAt, errStream, false); errFailover != nil {
				return nil, errFailover
			}
			continue
		}
		if credential.homeScope != nil {
			credential.homeScope.End("stream_started")
		}
		return streamResult, nil
	}
}
