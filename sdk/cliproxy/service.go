// Package cliproxy provides the core service implementation for the CLI Proxy API.
// It includes service lifecycle management, authentication handling, file watching,
// and integration with various AI service providers through a unified interface.
package cliproxy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/api"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/redisqueue"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/redisstate"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/runtime/executor"
	internalusage "github.com/router-for-me/CLIProxyAPI/v7/internal/usage"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/watcher"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/watcher/diff"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/wsrelay"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v7/sdk/access"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v7/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executionregistry"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/config"
	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/singleflight"
)

// Service wraps the proxy server lifecycle so external programs can embed the CLI proxy.
// It manages the complete lifecycle including authentication, file watching, HTTP server,
// and integration with various AI service providers.
type Service struct {
	// cfg holds the current application configuration.
	cfg *config.Config

	// cfgMu protects concurrent access to the configuration.
	cfgMu sync.RWMutex

	// configUpdateMu serializes config updates across watcher + home.
	configUpdateMu sync.Mutex

	// configPath is the path to the configuration file.
	configPath string

	// tokenProvider handles loading token-based clients.
	tokenProvider TokenClientProvider

	// apiKeyProvider handles loading API key-based clients.
	apiKeyProvider APIKeyClientProvider

	// watcherFactory creates file watcher instances.
	watcherFactory WatcherFactory

	// hooks provides lifecycle callbacks.
	hooks Hooks

	// serverOptions contains additional server configuration options.
	serverOptions []api.ServerOption

	// server is the HTTP API server instance.
	server *api.Server

	// pprofServer manages the optional pprof HTTP debug server.
	pprofServer *pprofServer

	// serverErr channel for server startup/shutdown errors.
	serverErr chan error

	// watcher handles file system monitoring.
	watcher *WatcherWrapper

	// watcherCancel cancels the watcher context.
	watcherCancel context.CancelFunc

	// authUpdates channel for authentication updates.
	authUpdates chan watcher.AuthUpdate

	// authQueueStop cancels the auth update queue processing.
	authQueueStop context.CancelFunc
	authUpdateMu  sync.Mutex
	authRevisions map[string]uint64

	// authManager handles legacy authentication operations.
	authManager *sdkAuth.Manager

	// accessManager handles request authentication providers.
	accessManager *sdkaccess.Manager

	// coreManager handles core authentication and execution.
	coreManager *coreauth.Manager

	// shutdownOnce ensures shutdown is called only once.
	shutdownOnce sync.Once

	// wsGateway manages websocket relay providers.
	wsGateway *wsrelay.Manager

	// homeClient manages the optional remote home control connection.
	homeClient            *home.Client
	homeExecutionRegistry *executionregistry.Registry

	// homeCancel cancels home background subscriptions.
	homeCancel context.CancelFunc

	// homeLogForwarder forwards application logs to the optional Home control connection.
	homeLogForwarder *logging.HomeAppLogForwarder

	// usagePersistence periodically snapshots usage statistics to disk.
	usagePersistence *usagePersistenceRunner

	// usagePersistenceBackend optionally mirrors usage state to an external store.
	usagePersistenceBackend usagePersistenceBackend

	// redisState owns the optional Redis client used for durable runtime state.
	redisState *redisstate.Store

	// codexRemoteCatalogs caches account-scoped /models responses. The official
	// Codex client uses the same five-minute freshness window.
	codexRemoteCatalogs sync.Map
	// codexRemoteCatalogRefreshes collapses concurrent refreshes for the same
	// auth source so auth watcher and refresh callbacks cannot stampede /models.
	codexRemoteCatalogRefreshes singleflight.Group
	// codexRemoteCatalogObservedETags suppresses duplicate background refreshes
	// while a response-advertised catalog ETag is already being resolved.
	codexRemoteCatalogObservedETags sync.Map
	// officialModelCatalogRefresh is installed during Run so management reads
	// can synchronously refresh the same global models.json snapshot used by
	// OAuth model rules before rebuilding one auth's registry entry.
	officialModelCatalogRefresh func(context.Context) error
}

// RegisterUsagePlugin registers a usage plugin on the global usage manager.
// This allows external code to monitor API usage and token consumption.
//
// Parameters:
//   - plugin: The usage plugin to register
func (s *Service) RegisterUsagePlugin(plugin usage.Plugin) {
	usage.RegisterPlugin(plugin)
}

// newDefaultAuthManager creates a default authentication manager with supported providers.
func newDefaultAuthManager() *sdkAuth.Manager {
	return sdkAuth.NewManager(
		sdkAuth.GetTokenStore(),
		sdkAuth.NewGeminiAuthenticator(),
		sdkAuth.NewCodexAuthenticator(),
		sdkAuth.NewClaudeAuthenticator(),
		sdkAuth.NewAntigravityAuthenticator(),
		sdkAuth.NewXAIAuthenticator(),
	)
}

func (s *Service) syncCoreAutoRefresh(ctx context.Context) {
	if s == nil || s.coreManager == nil {
		return
	}
	s.coreManager.StartAutoRefresh(ctx, 0)
}

func (s *Service) ensureAuthUpdateQueue(ctx context.Context) {
	if s == nil {
		return
	}
	if s.authUpdates == nil {
		s.authUpdates = make(chan watcher.AuthUpdate, 256)
	}
	if s.authQueueStop != nil {
		return
	}
	queueCtx, cancel := context.WithCancel(ctx)
	s.authQueueStop = cancel
	go s.consumeAuthUpdates(queueCtx)
}

func (s *Service) newCodexAutoExecutor() *executor.CodexAutoExecutor {
	if s == nil {
		return nil
	}
	exec := executor.NewCodexAutoExecutorWithResponseObserver(s.cfg, s.observeCodexResponseMetadata)
	return exec
}

func (s *Service) consumeAuthUpdates(ctx context.Context) {
	ctx = coreauth.WithSkipPersist(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case update, ok := <-s.authUpdates:
			if !ok {
				return
			}
			s.handleAuthUpdate(ctx, update)
		labelDrain:
			for {
				select {
				case nextUpdate := <-s.authUpdates:
					s.handleAuthUpdate(ctx, nextUpdate)
				default:
					break labelDrain
				}
			}
		}
	}
}

func (s *Service) emitAuthUpdate(ctx context.Context, update watcher.AuthUpdate) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.watcher != nil && s.watcher.DispatchRuntimeAuthUpdate(update) {
		return
	}
	if s.authUpdates != nil {
		select {
		case s.authUpdates <- update:
			return
		default:
			log.Debugf("auth update queue saturated, applying inline action=%v id=%s", update.Action, update.ID)
		}
	}
	s.handleAuthUpdate(ctx, update)
}

func (s *Service) handleAuthUpdate(ctx context.Context, update watcher.AuthUpdate) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(update.ID)
	if id == "" && update.Auth != nil {
		id = strings.TrimSpace(update.Auth.ID)
	}
	s.cfgMu.RLock()
	cfg := s.cfg
	s.cfgMu.RUnlock()
	if cfg == nil || s.coreManager == nil {
		return
	}
	s.authUpdateMu.Lock()
	defer s.authUpdateMu.Unlock()
	if id != "" && update.Revision() > 0 {
		if s.authRevisions == nil {
			s.authRevisions = make(map[string]uint64)
		}
		if previous := s.authRevisions[id]; update.Revision() <= previous {
			log.Debugf("skipping stale auth update for %s: revision %d <= processed %d", id, update.Revision(), previous)
			return
		}
		s.authRevisions[id] = update.Revision()
	}
	switch update.Action {
	case watcher.AuthUpdateActionAdd, watcher.AuthUpdateActionModify:
		if update.Auth == nil || update.Auth.ID == "" {
			return
		}
		s.applyCoreAuthAddOrUpdate(ctx, update.Auth)
	case watcher.AuthUpdateActionDelete:
		if id == "" {
			return
		}
		s.applyCoreAuthRemoval(ctx, id)
	default:
		log.Debugf("received unknown auth update action: %v", update.Action)
	}
}

// startupAuthGroups excludes disabled auths and keeps free Codex auths out of
// the readiness-critical path. Free auths are returned separately so they can
// be registered after the server is ready.
func startupAuthGroups(auths []*coreauth.Auth) (priority, deferred []*coreauth.Auth) {
	for _, auth := range auths {
		if auth == nil || strings.TrimSpace(auth.ID) == "" || auth.IsDisabled() {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") &&
			auth.Attributes != nil &&
			strings.EqualFold(strings.TrimSpace(auth.Attributes["plan_type"]), "free") {
			deferred = append(deferred, auth)
			continue
		}
		priority = append(priority, auth)
	}
	return priority, deferred
}

func (s *Service) ensureWebsocketGateway() {
	if s == nil {
		return
	}
	if s.wsGateway != nil {
		return
	}
	opts := wsrelay.Options{
		Path:           "/v1/ws",
		OnConnected:    s.wsOnConnected,
		OnDisconnected: s.wsOnDisconnected,
		LogDebugf:      log.Debugf,
		LogInfof:       log.Infof,
		LogWarnf:       log.Warnf,
	}
	s.wsGateway = wsrelay.NewManager(opts)
}

func (s *Service) wsOnConnected(channelID string) {
	if s == nil || channelID == "" {
		return
	}
}

func (s *Service) wsOnDisconnected(channelID string, reason error) {
	if s == nil || channelID == "" {
		return
	}
	if reason != nil {
		if strings.Contains(reason.Error(), "replaced by new connection") {
			log.Infof("websocket provider replaced: %s", channelID)
			return
		}
		log.Warnf("websocket provider disconnected: %s (%v)", channelID, reason)
	} else {
		log.Infof("websocket provider disconnected: %s", channelID)
	}
	ctx := context.Background()
	s.emitAuthUpdate(ctx, watcher.AuthUpdate{
		Action: watcher.AuthUpdateActionDelete,
		ID:     channelID,
	})
}

func (s *Service) applyCoreAuthAddOrUpdate(ctx context.Context, auth *coreauth.Auth) {
	if s == nil || s.coreManager == nil || auth == nil || auth.ID == "" {
		return
	}
	auth = auth.Clone()
	s.ensureExecutorsForAuth(auth)

	// IMPORTANT: Update coreManager FIRST, before model registration.
	// This ensures that configuration changes (proxy_url, prefix, etc.) take effect
	// immediately for API calls, rather than waiting for model registration to complete.
	op := "register"
	var err error
	var applied *coreauth.Auth
	if existing, ok := s.coreManager.GetByID(auth.ID); ok {
		auth.CreatedAt = existing.CreatedAt
		if !existing.IsDisabled() && !auth.IsDisabled() {
			auth.LastRefreshedAt = existing.LastRefreshedAt
			auth.NextRefreshAfter = existing.NextRefreshAfter
			if len(auth.ModelStates) == 0 && len(existing.ModelStates) > 0 {
				auth.ModelStates = existing.ModelStates
			}
		}
		op = "update"
		applied, err = s.coreManager.Update(ctx, auth)
	} else {
		applied, err = s.coreManager.Register(ctx, auth)
	}
	if err != nil {
		log.Errorf("failed to %s auth %s: %v", op, auth.ID, err)
		current, ok := s.coreManager.GetByID(auth.ID)
		if !ok || current.IsDisabled() {
			GlobalModelRegistry().UnregisterClient(auth.ID)
			return
		}
		auth = current
	} else if applied == nil {
		GlobalModelRegistry().UnregisterClient(auth.ID)
		return
	} else {
		auth = applied
	}
	if errCatalog := s.refreshCodexRemoteCatalog(ctx, auth); errCatalog != nil {
		log.Debugf("failed to refresh Codex model catalog for %s: %v", auth.ID, errCatalog)
	}

	// Register models after auth is updated in coreManager.
	// This operation may block on network calls, but the auth configuration
	// is already effective at this point.
	s.registerModelsForAuth(auth)
	s.coreManager.ReconcileRegistryModelStates(ctx, auth.ID)

	// Refresh the scheduler entry so that the auth's supportedModelSet is rebuilt
	// from the now-populated global model registry. Without this, newly added auths
	// have an empty supportedModelSet (because Register/Update upserts into the
	// scheduler before registerModelsForAuth runs) and are invisible to the scheduler.
	s.coreManager.RefreshSchedulerEntry(auth.ID)
}

func (s *Service) applyCoreAuthRemoval(ctx context.Context, id string) {
	if s == nil || id == "" {
		return
	}
	if s.coreManager == nil {
		return
	}
	GlobalModelRegistry().UnregisterClient(id)
	s.codexRemoteCatalogs.Delete(id)
	s.codexRemoteCatalogObservedETags.Delete(id)
	removed, err := s.coreManager.Remove(ctx, id)
	if err != nil {
		log.Errorf("failed to remove auth %s: %v", id, err)
	}
	if removed != nil && strings.EqualFold(strings.TrimSpace(removed.Provider), "codex") {
		executor.CloseCodexWebsocketSessionsForAuthID(removed.ID, "auth_removed")
		s.ensureExecutorsForAuth(removed)
	}
}

func (s *Service) applyRetryConfig(cfg *config.Config) {
	if s == nil || s.coreManager == nil || cfg == nil {
		return
	}
	maxInterval := time.Duration(cfg.MaxRetryInterval) * time.Second
	s.coreManager.SetRetryConfig(cfg.RequestRetry, maxInterval, cfg.MaxRetryCredentials)
}

func (s *Service) configureRedisState(ctx context.Context) error {
	if s == nil || s.cfg == nil || !s.cfg.Redis.Enabled {
		return nil
	}
	if !redisstate.Available() {
		log.Warn("redis state storage configured but this binary was built with no_redis; continuing without redis persistence")
		return nil
	}
	store, err := redisstate.New(ctx, s.cfg.Redis)
	if err != nil {
		return fmt.Errorf("redis state storage: %w", err)
	}
	s.redisState = store
	s.usagePersistenceBackend = store
	if s.coreManager != nil {
		s.coreManager.SetRuntimeStateStore(store)
		s.coreManager.SetProxyLeaseStore(store)
		s.coreManager.SetPreviousResponseStore(store)
		if errLoad := s.coreManager.LoadRuntimeStates(ctx); errLoad != nil {
			_ = store.Close()
			s.redisState = nil
			s.usagePersistenceBackend = nil
			return fmt.Errorf("load redis auth runtime state: %w", errLoad)
		}
		s.coreManager.ReconcileProxyPoolLeases(ctx)
	}
	log.Infof("redis state storage enabled: %s", store.Addr())
	return nil
}

func openAICompatInfoFromAuth(a *coreauth.Auth) (providerKey string, compatName string, ok bool) {
	if a == nil {
		return "", "", false
	}
	if len(a.Attributes) > 0 {
		providerKey = strings.TrimSpace(a.Attributes["provider_key"])
		compatName = strings.TrimSpace(a.Attributes["compat_name"])
		if compatName != "" {
			if providerKey == "" {
				providerKey = compatName
			}
			return strings.ToLower(providerKey), compatName, true
		}
	}
	if strings.EqualFold(strings.TrimSpace(a.Provider), "openai-compatibility") {
		return "openai-compatibility", strings.TrimSpace(a.Label), true
	}
	return "", "", false
}

func (s *Service) ensureExecutorsForAuth(a *coreauth.Auth) {
	s.ensureExecutorsForAuthWithMode(a, false)
}

func (s *Service) ensureExecutorsForAuthWithMode(a *coreauth.Auth, forceReplace bool) {
	if s == nil || s.coreManager == nil || a == nil {
		return
	}
	if a.IsDisabled() {
		return
	}
	if strings.EqualFold(strings.TrimSpace(a.Provider), "codex") {
		if !forceReplace {
			existingExecutor, hasExecutor := s.coreManager.Executor("codex")
			if hasExecutor {
				_, isCodexAutoExecutor := existingExecutor.(*executor.CodexAutoExecutor)
				if isCodexAutoExecutor {
					return
				}
			}
		}
		s.coreManager.RegisterExecutor(s.newCodexAutoExecutor())
		return
	}
	if compatProviderKey, _, isCompat := openAICompatInfoFromAuth(a); isCompat {
		if compatProviderKey == "" {
			compatProviderKey = strings.ToLower(strings.TrimSpace(a.Provider))
		}
		if compatProviderKey == "" {
			compatProviderKey = "openai-compatibility"
		}
		s.coreManager.RegisterExecutor(executor.NewOpenAICompatExecutor(compatProviderKey, s.cfg))
		return
	}
	switch {
	case strings.EqualFold(a.Provider, "claude"):
		s.coreManager.RegisterExecutor(executor.NewClaudeExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "gemini"), strings.EqualFold(a.Provider, "aistudio"):
		s.coreManager.RegisterExecutor(executor.NewGeminiExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "gemini-interactions"):
		s.coreManager.RegisterExecutor(executor.NewGeminiInteractionsExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "vertex"):
		s.coreManager.RegisterExecutor(executor.NewGeminiVertexExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "gemini-cli"):
		s.coreManager.RegisterExecutor(executor.NewGeminiCLIExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "antigravity"):
		s.coreManager.RegisterExecutor(executor.NewAntigravityExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "kimi"):
		s.coreManager.RegisterExecutor(executor.NewKimiExecutor(s.cfg))
	case strings.EqualFold(a.Provider, "xai"):
		s.coreManager.RegisterExecutor(executor.NewXAIExecutor(s.cfg))
	default:
		providerKey := strings.ToLower(strings.TrimSpace(a.Provider))
		if providerKey == "" {
			providerKey = "openai-compatibility"
		}
		s.coreManager.RegisterExecutor(executor.NewOpenAICompatExecutor(providerKey, s.cfg))
	}
}

func (s *Service) registerResolvedModelsForAuth(a *coreauth.Auth, providerKey string, models []*ModelInfo) {
	if a == nil || a.ID == "" {
		return
	}
	if len(models) == 0 {
		GlobalModelRegistry().UnregisterClient(a.ID)
		return
	}
	GlobalModelRegistry().RegisterClient(a.ID, providerKey, models)
}

// rebindExecutors refreshes provider executors so they observe the latest configuration.
func (s *Service) rebindExecutors() {
	if s == nil || s.coreManager == nil {
		return
	}
	auths := s.coreManager.List()
	rebound := make(map[string]struct{}, len(auths))
	for _, auth := range auths {
		key := executorRebindKeyForAuth(auth)
		if key == "" {
			continue
		}
		if _, ok := rebound[key]; ok {
			continue
		}
		rebound[key] = struct{}{}
		s.ensureExecutorsForAuthWithMode(auth, true)
	}
}

func executorRebindKeyForAuth(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if auth.IsDisabled() {
		return ""
	}
	provider := strings.ToLower(strings.TrimSpace(auth.Provider))
	if provider == "codex" {
		return "codex"
	}
	if compatProviderKey, compatName, isCompat := openAICompatInfoFromAuth(auth); isCompat {
		key := strings.ToLower(strings.TrimSpace(compatProviderKey))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(compatName))
		}
		if key == "" {
			key = "openai-compatibility"
		}
		return "compat:" + key
	}
	if provider == "" {
		return "compat:openai-compatibility"
	}
	switch provider {
	case "claude", "kimi", "xai", "gemini", "gemini-interactions", "vertex", "gemini-cli", "aistudio", "antigravity":
		return provider
	default:
		return "compat:" + provider
	}
}

func (s *Service) applyConfigUpdate(newCfg *config.Config) {
	if s == nil {
		return
	}

	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

	previousStrategy := ""
	var previousSessionAffinity bool
	var previousSessionAffinityTTL string
	var previousSessionAffinityRebindOn string
	s.cfgMu.RLock()
	if s.cfg != nil {
		previousStrategy = strings.ToLower(strings.TrimSpace(s.cfg.Routing.Strategy))
		previousSessionAffinity = s.cfg.Routing.SessionAffinity
		previousSessionAffinityTTL = s.cfg.Routing.SessionAffinityTTL
		previousSessionAffinityRebindOn = s.cfg.Routing.SessionAffinityRebindOn
	}
	s.cfgMu.RUnlock()

	if newCfg == nil {
		s.cfgMu.RLock()
		newCfg = s.cfg
		s.cfgMu.RUnlock()
	}
	if newCfg == nil {
		return
	}
	if errValidate := newCfg.Models.Validate(); errValidate != nil {
		log.WithError(errValidate).Warn("rejected config update with invalid model catalog sources")
		return
	}

	previousStrategy = normalizeRoutingStrategy(previousStrategy)
	nextStrategy := normalizeRoutingStrategy(newCfg.Routing.Strategy)

	nextSessionAffinity := newCfg.Routing.SessionAffinity
	nextSessionAffinityTTL := newCfg.Routing.SessionAffinityTTL
	nextSessionAffinityRebindOn := newCfg.Routing.SessionAffinityRebindOn

	selectorChanged := previousStrategy != nextStrategy ||
		previousSessionAffinity != nextSessionAffinity ||
		previousSessionAffinityTTL != nextSessionAffinityTTL ||
		!strings.EqualFold(strings.TrimSpace(previousSessionAffinityRebindOn), strings.TrimSpace(nextSessionAffinityRebindOn))

	if s.coreManager != nil && selectorChanged {
		s.coreManager.SetSelector(configuredCredentialSelector(nextStrategy, nextSessionAffinity, nextSessionAffinityTTL, nextSessionAffinityRebindOn))
	}

	s.applyRetryConfig(newCfg)
	s.applyPprofConfig(newCfg)
	if s.server != nil {
		s.server.UpdateClients(newCfg)
	}
	s.cfgMu.Lock()
	s.cfg = newCfg
	s.cfgMu.Unlock()
	registry.UpdateModelCatalogSources(newCfg.Models, newCfg.Home.Enabled)
	if s.coreManager != nil {
		s.coreManager.SetConfig(newCfg)
		s.coreManager.SetOAuthModelAlias(newCfg.OAuthModelAlias)
		s.refreshModelRegistrationsForConfig()
	}
	if newCfg.Home.Enabled {
		s.registerHomeExecutors()
	}
	s.rebindExecutors()
}

// applyPersistedConfigUpdate makes config-dependent routing and model state
// visible before a successful management save response is returned. The file
// watcher still performs the full server configuration update afterwards.
func (s *Service) applyPersistedConfigUpdate(newCfg *config.Config) {
	if s == nil || newCfg == nil {
		return
	}
	if errValidate := newCfg.Models.Validate(); errValidate != nil {
		log.WithError(errValidate).Warn("rejected persisted config update with invalid model catalog sources")
		return
	}
	s.cfgMu.Lock()
	s.cfg = newCfg
	s.cfgMu.Unlock()
	registry.UpdateModelCatalogSources(newCfg.Models, newCfg.Home.Enabled)
	if s.coreManager == nil {
		return
	}
	s.coreManager.SetConfig(newCfg)
	s.coreManager.SetOAuthModelAlias(newCfg.OAuthModelAlias)
	s.refreshModelRegistrationsForConfig()
	s.rebindExecutors()
}

// refreshModelRegistrationsForConfig reapplies the current config-dependent
// model view to every auth after a hot reload. Runtime alias tables are updated
// by Manager.SetConfig, but the global registry and scheduler supported-model
// snapshots are maintained separately and must be refreshed as well.
func (s *Service) refreshModelRegistrationsForConfig() {
	if s == nil || s.coreManager == nil {
		return
	}
	for _, auth := range s.coreManager.List() {
		if auth == nil || strings.TrimSpace(auth.ID) == "" {
			continue
		}
		s.refreshModelRegistrationForAuth(auth)
	}
}

func forceHomeRuntimeConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	cfg.APIKeys = nil
	cfg.UsageStatisticsEnabled = true
	cfg.DisableCooling = true
	cfg.WebsocketAuth = false
	cfg.RemoteManagement.AllowRemote = false
}

func (s *Service) registerHomeExecutors() {
	if s == nil || s.coreManager == nil || s.cfg == nil {
		return
	}

	// Register baseline executors so home-dispatched auth entries can execute without
	// requiring any local auth-dir credentials.
	s.coreManager.RegisterExecutor(s.newCodexAutoExecutor())
	s.coreManager.RegisterExecutor(executor.NewGeminiExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewGeminiInteractionsExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewGeminiVertexExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewGeminiCLIExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewAntigravityExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewClaudeExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewKimiExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewXAIExecutor(s.cfg))
	s.coreManager.RegisterExecutor(executor.NewOpenAICompatExecutor("openai-compatibility", s.cfg))
}

func (s *Service) applyHomeOverlay(remoteCfg *config.Config) {
	if s == nil || remoteCfg == nil {
		return
	}

	s.cfgMu.RLock()
	baseCfg := s.cfg
	s.cfgMu.RUnlock()
	if baseCfg == nil {
		return
	}

	merged := *remoteCfg
	merged.Host = baseCfg.Host
	merged.Port = baseCfg.Port
	merged.TLS = baseCfg.TLS
	merged.Home = baseCfg.Home
	forceHomeRuntimeConfig(&merged)

	logHomeConfigChanges(baseCfg, &merged)
	s.applyConfigUpdate(&merged)
}

func logHomeConfigChanges(oldCfg, newCfg *config.Config) {
	if oldCfg == nil || newCfg == nil || !newCfg.Home.Enabled || (!oldCfg.Debug && !newCfg.Debug) {
		return
	}

	details := diff.BuildConfigChangeDetails(oldCfg, newCfg)
	if len(details) == 0 {
		return
	}

	if newCfg.Debug && !log.IsLevelEnabled(log.DebugLevel) {
		util.SetLogLevel(newCfg)
	}

	log.Debugf("home config changes detected:")
	for _, detail := range details {
		log.Debugf("  %s", detail)
	}
}

func (s *Service) startHomeUsageForwarder(ctx context.Context, client *home.Client) {
	if s == nil || client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sleep := func(d time.Duration) bool {
		if d <= 0 {
			return true
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			if !client.HeartbeatOK() {
				if !sleep(time.Second) {
					return
				}
				continue
			}

			items := redisqueue.PopOldest(64)
			if len(items) == 0 {
				if !sleep(500 * time.Millisecond) {
					return
				}
				continue
			}

			for i := range items {
				if errPush := client.LPushUsage(ctx, items[i]); errPush != nil {
					for j := i; j < len(items); j++ {
						redisqueue.Enqueue(items[j])
					}
					if !sleep(time.Second) {
						return
					}
					break
				}
			}
		}
	}()
}

func (s *Service) startHomeSubscriber(ctx context.Context) {
	if s == nil {
		return
	}
	s.cfgMu.RLock()
	cfg := s.cfg
	s.cfgMu.RUnlock()
	if cfg == nil || !cfg.Home.Enabled {
		return
	}

	if s.homeCancel != nil {
		s.homeCancel()
		s.homeCancel = nil
	}
	if s.homeClient != nil {
		s.homeClient.Close()
		s.homeClient = nil
	}
	if s.homeLogForwarder != nil {
		s.homeLogForwarder.Stop()
		s.homeLogForwarder = nil
	}

	homeCtx := ctx
	if homeCtx == nil {
		homeCtx = context.Background()
	}
	homeCtx, cancel := context.WithCancel(homeCtx)
	s.homeCancel = cancel

	client := home.New(cfg.Home)
	s.homeClient = client
	if errLifecycle := client.SetLifecycleConfig(cfg.CredentialConcurrency); errLifecycle != nil {
		log.Warnf("invalid Home credential concurrency policy: %v", errLifecycle)
	}
	s.homeExecutionRegistry = executionregistry.New()
	home.SetCurrent(client)
	if s.coreManager != nil {
		s.coreManager.PublishHomeDispatch(client, s.homeExecutionRegistry, uint64(time.Now().UnixNano()))
		inFlightConfig := cfg.CredentialInFlight
		if inFlightConfig.SnapshotInterval == "" {
			inFlightConfig = internalconfig.DefaultCredentialInFlightConfig()
		}
		if publisherCfg, errCfg := coreauth.HomeInFlightPublisherConfigFromConfig(inFlightConfig); errCfg == nil {
			s.coreManager.ApplyHomeInFlightPublisherConfig(publisherCfg)
			go s.coreManager.StartHomeInFlightPublisher(homeCtx, client, s.homeExecutionRegistry)
		}
	}

	go client.StartConfigSubscriber(homeCtx, func(raw []byte) error {
		parsed, err := config.ParseConfigBytes(raw)
		if err != nil {
			log.Warnf("failed to parse home config payload: %v", err)
			return err
		}
		if errLifecycle := client.SetLifecycleConfig(parsed.CredentialConcurrency); errLifecycle != nil {
			log.Warnf("invalid Home credential concurrency policy: %v", errLifecycle)
			return errLifecycle
		}
		s.applyHomeOverlay(parsed)
		return nil
	})
	s.startHomeUsageForwarder(homeCtx, client)
	s.homeLogForwarder = logging.StartHomeAppLogForwarder(0)
}

// Run starts the service and blocks until the context is cancelled or the server stops.
// It initializes all components including authentication, file watching, HTTP server,
// and starts processing requests. The method blocks until the context is cancelled.
//
// Parameters:
//   - ctx: The context for controlling the service lifecycle
//
// Returns:
//   - error: An error if the service fails to start or run
func (s *Service) Run(ctx context.Context) error {
	if s == nil {
		return fmt.Errorf("cliproxy: service is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.officialModelCatalogRefresh = registry.RefreshModels
	s.cfgMu.RLock()
	startupCfg := s.cfg
	s.cfgMu.RUnlock()
	// Keep each model catalog on its configured source. Every updater validates
	// before swapping its immutable snapshot and retains the last known-good
	// catalog when the source is unavailable.
	if startupCfg != nil {
		registry.StartModelCatalogUpdaters(ctx, startupCfg.Models, startupCfg.Home.Enabled)
	}

	usage.StartDefault(ctx)
	homeEnabled := startupCfg != nil && startupCfg.Home.Enabled
	if homeEnabled {
		forceHomeRuntimeConfig(s.cfg)
		redisqueue.SetUsageStatisticsEnabled(true)
	}

	// Build the shutdown context lazily so the 30s budget starts when shutdown
	// actually runs, not when Run() begins. Using a context created up-front
	// makes the deadline expire long before SIGTERM arrives, which would cause
	// Shutdown() to abort in-flight requests immediately.
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer shutdownCancel()
		if err := s.Shutdown(shutdownCtx); err != nil {
			log.Errorf("service shutdown returned error: %v", err)
		}
	}()

	var deferredStartupAuths []*coreauth.Auth
	if !homeEnabled {
		if errEnsureAuthDir := s.ensureAuthDir(); errEnsureAuthDir != nil {
			return errEnsureAuthDir
		}
	}
	if err := s.configureRedisState(ctx); err != nil {
		return err
	}
	if err := s.loadUsagePersistence(); err != nil {
		log.Warnf("failed to load persisted usage statistics: %v", err)
	}
	if s.redisState != nil {
		internalusage.SetClientAPIKeyQuotaStore(s.redisState)
	}
	s.startUsagePersistence()

	s.applyRetryConfig(s.cfg)

	if s.coreManager != nil && !homeEnabled {
		if errLoad := s.coreManager.Load(ctx); errLoad != nil {
			log.Warnf("failed to load auth store: %v", errLoad)
		}
		s.coreManager.ReconcileProxyPoolLeases(ctx)
		s.rebindExecutors()
	}

	if !homeEnabled {
		_, err := s.tokenProvider.Load(ctx, s.cfg)
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}

		_, err = s.apiKeyProvider.Load(ctx, s.cfg)
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	serverOptions := append([]api.ServerOption(nil), s.serverOptions...)
	if s.redisState != nil {
		serverOptions = append(serverOptions, api.WithManagementCacheStore(s.redisState))
	}
	s.server = api.NewServer(s.cfg, s.coreManager, s.accessManager, s.configPath, serverOptions...)
	s.server.SetManagementConfigSavedHandler(s.applyPersistedConfigUpdate)
	s.server.SetAuthFileModelRefreshHandler(s.refreshCodexAuthModels)

	if s.authManager == nil {
		s.authManager = newDefaultAuthManager()
	}

	if homeEnabled {
		s.startHomeSubscriber(ctx)
	}

	s.ensureWebsocketGateway()
	if s.server != nil && s.wsGateway != nil {
		s.server.AttachWebsocketRoute(s.wsGateway.Path(), s.wsGateway.Handler())
		s.server.SetWebsocketAuthChangeHandler(func(oldEnabled, newEnabled bool) {
			if oldEnabled == newEnabled {
				return
			}
			if !oldEnabled && newEnabled {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if errStop := s.wsGateway.Stop(ctx); errStop != nil {
					log.Warnf("failed to reset websocket connections after ws-auth change %t -> %t: %v", oldEnabled, newEnabled, errStop)
					return
				}
				log.Debugf("ws-auth enabled; existing websocket sessions terminated to enforce authentication")
				return
			}
			log.Debugf("ws-auth disabled; existing websocket sessions remain connected")
		})
	}

	if homeEnabled {
		s.registerHomeExecutors()
		// Home mode does not expose in-process Redis RESP usage output; usage is forwarded to home instead.
		redisqueue.SetEnabled(true)
	}

	if s.hooks.OnBeforeStart != nil {
		s.hooks.OnBeforeStart(s.cfg)
	}

	// Register callback for startup and periodic model catalog refresh.
	// When remote model definitions change, re-register models for affected providers.
	// This intentionally rebuilds per-auth model availability from the latest catalog
	// snapshot instead of preserving prior registry suppression state.
	registry.SetModelRefreshCallback(func(changedProviders []string) {
		if s == nil || s.coreManager == nil || len(changedProviders) == 0 {
			return
		}

		providerSet := make(map[string]struct{}, len(changedProviders))
		for _, p := range changedProviders {
			if provider := strings.ToLower(strings.TrimSpace(p)); provider != "" {
				providerSet[provider] = struct{}{}
			}
		}

		refreshed := 0
		for provider := range providerSet {
			for _, auth := range s.coreManager.ListByProvider(provider) {
				if auth == nil || auth.ID == "" || auth.IsDisabled() {
					continue
				}
				// The community implementation rebuilds auth registrations from
				// the latest global catalog whenever it changes. This fork also
				// keeps an account-scoped Codex /models snapshot; invalidate that
				// snapshot here or it would mask newly added global OAuth models
				// during the re-registration below.
				if provider == "codex" {
					s.codexRemoteCatalogs.Delete(auth.ID)
					s.codexRemoteCatalogObservedETags.Delete(auth.ID)
				}
				if s.refreshModelRegistrationForAuth(auth) {
					refreshed++
				}
			}
		}

		if refreshed > 0 {
			log.Infof("re-registered models for %d auth(s) due to model catalog changes: %v", refreshed, changedProviders)
		}
	})

	s.serverErr = make(chan error, 1)
	go func() {
		if errStart := s.server.Start(); errStart != nil {
			s.serverErr <- errStart
		} else {
			s.serverErr <- nil
		}
	}()

	time.Sleep(100 * time.Millisecond)
	fmt.Printf("API server started successfully on: %s:%d\n", s.cfg.Host, s.cfg.Port)

	if !homeEnabled {
		reloadCallback := func(newCfg *config.Config) { s.applyConfigUpdate(newCfg) }
		watcherWrapper, errCreate := s.watcherFactory(s.configPath, s.cfg.AuthDir, reloadCallback)
		if errCreate != nil {
			return fmt.Errorf("cliproxy: failed to create watcher: %w", errCreate)
		}
		s.watcher = watcherWrapper
		watcherWrapper.SetConfig(s.cfg)

		watcherCtx, watcherCancel := context.WithCancel(context.Background())
		s.watcherCancel = watcherCancel
		if errStart := watcherWrapper.Start(watcherCtx); errStart != nil {
			return fmt.Errorf("cliproxy: failed to start watcher: %w", errStart)
		}

		loadCtx := coreauth.WithSkipPersist(ctx)
		priorityAuths, deferredAuths := startupAuthGroups(watcherWrapper.CurrentAuths())
		log.Infof("startup auth load: %d priority auth(s), %d free Codex auth(s) deferred, disabled auth(s) skipped", len(priorityAuths), len(deferredAuths))
		for _, auth := range priorityAuths {
			s.applyCoreAuthAddOrUpdate(loadCtx, auth)
		}
		deferredStartupAuths = deferredAuths

		// Start dispatching changes only after the priority snapshot is applied;
		// the initial watcher snapshot was intentionally collected without a queue.
		s.ensureAuthUpdateQueue(ctx)
		if s.authUpdates != nil {
			watcherWrapper.SetAuthUpdateQueue(s.authUpdates)
		}
	}

	// Bootstrap is complete: priority auths are registered and the server
	// goroutine is running. Mark the proxy ready while free auths finish in the
	// background so /readyz is not blocked by slow auth initialization.
	// /healthz has been answering 200 since the listener bound, so liveness
	// probes were never blocked by the auth load.
	s.server.SetReady(true)
	if len(deferredStartupAuths) > 0 {
		go func(auths []*coreauth.Auth) {
			for _, auth := range auths {
				select {
				case <-ctx.Done():
					return
				default:
				}
				s.applyCoreAuthAddOrUpdate(coreauth.WithSkipPersist(ctx), auth)
			}
		}(deferredStartupAuths)
	}

	s.applyPprofConfig(s.cfg)

	if s.hooks.OnAfterStart != nil {
		s.hooks.OnAfterStart(s)
	}

	// Prefer core auth manager auto refresh if available.
	s.syncCoreAutoRefresh(ctx)

	select {
	case <-ctx.Done():
		log.Debug("service context cancelled, shutting down...")
		return ctx.Err()
	case errServer := <-s.serverErr:
		return errServer
	}
}

// Shutdown gracefully stops background workers and the HTTP server.
// It ensures all resources are properly cleaned up and connections are closed.
// The shutdown is idempotent and can be called multiple times safely.
//
// Parameters:
//   - ctx: The context for controlling the shutdown timeout
//
// Returns:
//   - error: An error if shutdown fails
func (s *Service) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	var shutdownErr error
	s.shutdownOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}

		// Flip readiness off first so orchestrators stop routing new traffic
		// before any draining begins. /healthz keeps reporting OK while in-
		// flight requests drain.
		if s.server != nil {
			s.server.SetReady(false)
		}

		if s.watcherCancel != nil {
			s.watcherCancel()
		}
		if s.homeCancel != nil {
			s.homeCancel()
			s.homeCancel = nil
		}
		if s.coreManager != nil {
			if bundle := s.coreManager.HomeDispatchBundle(); bundle != nil {
				_ = s.coreManager.ClearHomeDispatchBundle(bundle)
				if s.homeExecutionRegistry != nil {
					_ = s.homeExecutionRegistry.Drain(ctx)
					_ = s.homeExecutionRegistry.Close()
				}
			}
		}
		if s.homeClient != nil {
			s.homeClient.Close()
			s.homeClient = nil
		}
		if s.homeLogForwarder != nil {
			s.homeLogForwarder.Stop()
			s.homeLogForwarder = nil
		}
		home.ClearCurrent()

		if s.coreManager != nil {
			s.coreManager.StopAutoRefresh()
			// This also stops provider-owned background harvesters before the
			// service tears down the remaining network resources.
			s.coreManager.CloseExecutionSession(coreauth.CloseAllExecutionSessionsID)
		}
		if s.watcher != nil {
			if err := s.watcher.Stop(); err != nil {
				log.Errorf("failed to stop file watcher: %v", err)
				shutdownErr = err
			}
		}
		if s.wsGateway != nil {
			if err := s.wsGateway.Stop(ctx); err != nil {
				log.Errorf("failed to stop websocket gateway: %v", err)
				if shutdownErr == nil {
					shutdownErr = err
				}
			}
		}
		if s.authQueueStop != nil {
			s.authQueueStop()
			s.authQueueStop = nil
		}

		if errShutdownPprof := s.shutdownPprof(ctx); errShutdownPprof != nil {
			log.Errorf("failed to stop pprof server: %v", errShutdownPprof)
			if shutdownErr == nil {
				shutdownErr = errShutdownPprof
			}
		}

		if s.server != nil {
			shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := s.server.Stop(shutdownCtx); err != nil {
				log.Errorf("error stopping API server: %v", err)
				if shutdownErr == nil {
					shutdownErr = err
				}
			}
		}

		flushCtx, cancelFlush := context.WithTimeout(context.Background(), 5*time.Second)
		if errFlush := usage.FlushDefault(flushCtx); errFlush != nil {
			log.Warnf("failed to flush usage statistics before persistence: %v", errFlush)
		}
		cancelFlush()
		if errPersist := s.stopUsagePersistence(); errPersist != nil {
			log.Errorf("failed to persist usage statistics: %v", errPersist)
			if shutdownErr == nil {
				shutdownErr = errPersist
			}
		}
		if s.redisState != nil {
			internalusage.SetClientAPIKeyQuotaStore(nil)
			if errClose := s.redisState.Close(); errClose != nil {
				log.Errorf("failed to close redis state storage: %v", errClose)
				if shutdownErr == nil {
					shutdownErr = errClose
				}
			}
			s.redisState = nil
			s.usagePersistenceBackend = nil
		}

		usage.StopDefault()
	})
	return shutdownErr
}

func (s *Service) ensureAuthDir() error {
	info, err := os.Stat(s.cfg.AuthDir)
	if err != nil {
		if os.IsNotExist(err) {
			if mkErr := os.MkdirAll(s.cfg.AuthDir, 0o700); mkErr != nil {
				return fmt.Errorf("cliproxy: failed to create auth directory %s: %w", s.cfg.AuthDir, mkErr)
			}
			log.Infof("created missing auth directory: %s", s.cfg.AuthDir)
			return nil
		}
		return fmt.Errorf("cliproxy: error checking auth directory %s: %w", s.cfg.AuthDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("cliproxy: auth path exists but is not a directory: %s", s.cfg.AuthDir)
	}
	return nil
}

// registerModelsForAuth (re)binds provider models in the global registry using the core auth ID as client identifier.
func (s *Service) registerModelsForAuth(a *coreauth.Auth) {
	// The plan catalog is the baseline. A cached account catalog may only add
	// newly discovered models and must never remove plan-supported models.
	s.registerModelsForAuthWithOptions(a, true)
}

// registerModelsForAuthWithOptions rebuilds one auth registration. The optional
// account-scoped catalog overlay supplements the selected plan/config catalog.
func (s *Service) registerModelsForAuthWithOptions(a *coreauth.Auth, useCodexRemoteCatalog bool) {
	if a == nil || a.ID == "" {
		return
	}
	if a.IsDisabled() {
		GlobalModelRegistry().UnregisterClient(a.ID)
		return
	}
	authKind := normalizeAuthKind(a.Attributes["auth_kind"])
	provider := strings.ToLower(strings.TrimSpace(a.Provider))
	if provider == "codex" {
		// Codex auth metadata can contain both Agent Identity material and an
		// access token. CodexAuthKind applies the metadata-first precedence used
		// by the executor instead of relying on a stale attributes projection.
		authKind = normalizeAuthKind(coreauth.CodexAuthKind(a))
	}
	if authKind == "" && provider == "codex" && a.Attributes != nil && strings.TrimSpace(a.Attributes["api_key"]) != "" {
		// Legacy API-key auth files may not carry auth_kind. Keep the explicit
		// API-key field ahead of the broader AccountInfo OAuth fallback.
		authKind = "apikey"
	}
	if authKind == "" {
		if kind, _ := a.AccountInfo(); strings.EqualFold(kind, "api_key") {
			authKind = "apikey"
		}
	}
	// Unregister legacy client ID (if present) to avoid double counting
	if a.Runtime != nil {
		if idGetter, ok := a.Runtime.(interface{ GetClientID() string }); ok {
			if rid := idGetter.GetClientID(); rid != "" && rid != a.ID {
				GlobalModelRegistry().UnregisterClient(rid)
			}
		}
	}
	compatProviderKey, compatDisplayName, compatDetected := openAICompatInfoFromAuth(a)
	if compatDetected {
		provider = "openai-compatibility"
	}
	excluded := s.oauthExcludedModels(provider, authKind)
	if compatDetected {
		seenExcluded := make(map[string]struct{}, len(excluded))
		for _, pattern := range excluded {
			seenExcluded[strings.ToLower(strings.TrimSpace(pattern))] = struct{}{}
		}
		for _, pattern := range s.oauthExcludedModels(compatProviderKey, authKind) {
			key := strings.ToLower(strings.TrimSpace(pattern))
			if key == "" {
				continue
			}
			if _, exists := seenExcluded[key]; exists {
				continue
			}
			seenExcluded[key] = struct{}{}
			excluded = append(excluded, pattern)
		}
	}
	// The synthesizer pre-merges per-account and global exclusions into the "excluded_models" attribute.
	// If this attribute is present, it represents the complete list of exclusions and overrides the global config.
	if a.Attributes != nil {
		if val, ok := a.Attributes["excluded_models"]; ok && strings.TrimSpace(val) != "" {
			excluded = strings.Split(val, ",")
		}
	}
	var models []*ModelInfo
	switch provider {
	case "gemini", "gemini-interactions":
		models = registry.GetGeminiModels()
		entry := s.resolveConfigGeminiKey(a)
		if provider == "gemini-interactions" {
			entry = s.resolveConfigInteractionsKey(a)
		}
		if entry != nil {
			if len(entry.Models) > 0 {
				models = buildGeminiConfigModels(entry)
			}
			if authKind == "apikey" {
				excluded = entry.ExcludedModels
			}
		}
		models = applyExcludedModels(models, excluded)
	case "vertex":
		models = registry.GetGeminiVertexModels()
		if entry := s.resolveConfigVertexCompatKey(a); entry != nil {
			if len(entry.Models) > 0 {
				models = buildVertexCompatConfigModels(entry)
			}
			if authKind == "apikey" {
				excluded = entry.ExcludedModels
			}
		}
		models = applyExcludedModels(models, excluded)
	case "gemini-cli":
		models = registry.GetGeminiCLIModels()
		models = applyExcludedModels(models, excluded)
	case "aistudio":
		models = registry.GetAIStudioModels()
		models = applyExcludedModels(models, excluded)
	case "antigravity":
		models = registry.GetAntigravityModels()
		models = applyExcludedModels(models, excluded)
	case "claude":
		models = registry.GetClaudeModels()
		if entry := s.resolveConfigClaudeKey(a); entry != nil {
			if len(entry.Models) > 0 {
				models = buildClaudeConfigModels(entry)
			}
			if authKind == "apikey" {
				excluded = entry.ExcludedModels
			}
		}
		models = applyExcludedModels(models, excluded)
	case "codex":
		if authKind == "apikey" {
			// Codex API keys only receive models from the matching config entry.
			// Falling through to a plan catalog here can bind an OAuth-only model
			// to an API key, and a stale config index can bind another key's model
			// permissions to this credential.
			if entry := s.resolveConfigCodexKey(a); entry != nil {
				models = buildCodexConfigModels(entry)
				excluded = entry.ExcludedModels
			}
			models = applyExcludedModels(models, excluded)
			break
		}

		codexPlanType := ""
		if a.Attributes != nil {
			codexPlanType = strings.TrimSpace(a.Attributes["plan_type"])
		}
		switch {
		case strings.EqualFold(codexPlanType, "pro"):
			models = registry.GetCodexProModels()
		case strings.EqualFold(codexPlanType, "plus"):
			models = registry.GetCodexPlusModels()
		case strings.EqualFold(codexPlanType, "team"), strings.EqualFold(codexPlanType, "business"), strings.EqualFold(codexPlanType, "go"):
			models = registry.GetCodexTeamModels()
		case strings.EqualFold(codexPlanType, "free"):
			models = registry.GetCodexFreeModels()
		default:
			// An unknown OAuth entitlement is not evidence of a paid plan.
			// Keep the exposed catalog least-privileged until metadata is
			// populated by the auth file or a token refresh.
			models = registry.GetCodexFreeModels()
		}
		if useCodexRemoteCatalog {
			models = s.codexModelsFromRemoteCatalog(a, models)
		}
		models = applyExcludedModels(models, excluded)
	case "kimi":
		models = registry.GetKimiModels()
		models = applyExcludedModels(models, excluded)
	case "xai":
		models = registry.GetXAIModels()
		models = applyExcludedModels(models, excluded)
	case "devin":
		models = registry.GetDevinModels()
		models = applyExcludedModels(models, excluded)
	default:
		// Resolve compatibility providers by explicit name first, then base URL for
		// legacy empty-name entries.
		if s.cfg != nil {
			baseURL := ""
			if a.Attributes != nil {
				baseURL = strings.TrimSpace(a.Attributes["base_url"])
			}
			compat := internalconfig.ResolveOpenAICompatibility(
				s.cfg.OpenAICompatibility,
				compatProviderKey,
				compatDisplayName,
				a.Provider,
				baseURL,
			)
			if compat != nil {
				providerKey := strings.ToLower(strings.TrimSpace(compat.Name))
				if providerKey == "" {
					providerKey = strings.ToLower(strings.TrimSpace(compatProviderKey))
				}
				if providerKey == "" {
					providerKey = "openai-compatibility"
				}
				apiKey := ""
				if a.Attributes != nil {
					apiKey = strings.TrimSpace(a.Attributes["api_key"])
				}
				models := buildOpenAICompatibilityConfigModelsForAPIKey(compat, apiKey)
				if len(models) == 0 {
					GlobalModelRegistry().UnregisterClient(a.ID)
					return
				}
				models = applyExcludedModels(models, excluded)
				models = applyOAuthModelAliasForAuth(s.cfg, providerKey, authKind, a.Attributes, models)
				if len(models) == 0 {
					GlobalModelRegistry().UnregisterClient(a.ID)
					return
				}
				s.registerResolvedModelsForAuth(a, providerKey, applyModelPrefixes(models, a.Prefix, s.cfg.ForceModelPrefix))
				return
			}
			if compatDetected {
				// No matching provider found or models removed entirely; drop any prior registration.
				GlobalModelRegistry().UnregisterClient(a.ID)
				return
			}
		}
	}
	models = applyOAuthModelAliasForAuth(s.cfg, provider, authKind, a.Attributes, models)
	if len(models) > 0 {
		key := provider
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(a.Provider))
		}
		s.registerResolvedModelsForAuth(a, key, applyModelPrefixes(models, a.Prefix, s.cfg != nil && s.cfg.ForceModelPrefix))
		return
	}

	GlobalModelRegistry().UnregisterClient(a.ID)
}

// refreshModelRegistrationForAuth re-applies the latest model registration for
// one auth and reconciles any concurrent auth changes that race with the
// refresh. Callers are expected to pre-filter provider membership.
//
// Re-registration is deliberate: registry cooldown/suspension state is treated
// as part of the previous registration snapshot and is cleared when the auth is
// rebound to the refreshed model catalog.
func (s *Service) refreshModelRegistrationForAuth(current *coreauth.Auth) bool {
	return s.refreshModelRegistrationForAuthWithOptions(current, true)
}

// refreshModelRegistrationForAuthWithOptions re-applies one auth's model
// registration and reconciles concurrent auth changes. When
// useCodexRemoteCatalog is true, the account-scoped /models response can only
// supplement the plan-specific local catalog.
func (s *Service) refreshModelRegistrationForAuthWithOptions(current *coreauth.Auth, useCodexRemoteCatalog bool) bool {
	if s == nil || s.coreManager == nil || current == nil || current.ID == "" {
		return false
	}

	if !current.IsDisabled() {
		s.ensureExecutorsForAuth(current)
	}
	s.registerModelsForAuthWithOptions(current, useCodexRemoteCatalog)
	s.coreManager.ReconcileRegistryModelStates(context.Background(), current.ID)

	latest, ok := s.latestAuthForModelRegistration(current.ID)
	if !ok || latest.IsDisabled() {
		GlobalModelRegistry().UnregisterClient(current.ID)
		s.coreManager.RefreshSchedulerEntry(current.ID)
		return false
	}

	// Re-apply the latest auth snapshot so concurrent auth updates cannot leave
	// stale model registrations behind. This may duplicate registration work when
	// no auth fields changed, but keeps the refresh path simple and correct.
	s.ensureExecutorsForAuth(latest)
	s.registerModelsForAuthWithOptions(latest, useCodexRemoteCatalog)
	s.coreManager.ReconcileRegistryModelStates(context.Background(), latest.ID)
	s.coreManager.RefreshSchedulerEntry(current.ID)
	return true
}

// latestAuthForModelRegistration returns the latest auth snapshot regardless of
// provider membership. Callers use this after a registration attempt to restore
// whichever state currently owns the client ID in the global registry.
func (s *Service) latestAuthForModelRegistration(authID string) (*coreauth.Auth, bool) {
	if s == nil || s.coreManager == nil || authID == "" {
		return nil, false
	}
	auth, ok := s.coreManager.GetByID(authID)
	if !ok || auth == nil || auth.ID == "" {
		return nil, false
	}
	return auth, true
}

func (s *Service) resolveConfigClaudeKey(auth *coreauth.Auth) *config.ClaudeKey {
	if auth == nil || s.cfg == nil {
		return nil
	}
	var attrKey, attrBase string
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range s.cfg.ClaudeKey {
		entry := &s.cfg.ClaudeKey[i]
		cfgKey := strings.TrimSpace(entry.APIKey)
		cfgBase := strings.TrimSpace(entry.BaseURL)
		if attrKey != "" && attrBase != "" {
			if strings.EqualFold(cfgKey, attrKey) && strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
			continue
		}
		if attrKey != "" && strings.EqualFold(cfgKey, attrKey) {
			if cfgBase == "" || strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
		}
		if attrKey == "" && attrBase != "" && strings.EqualFold(cfgBase, attrBase) {
			return entry
		}
	}
	if attrKey != "" {
		for i := range s.cfg.ClaudeKey {
			entry := &s.cfg.ClaudeKey[i]
			if strings.EqualFold(strings.TrimSpace(entry.APIKey), attrKey) {
				return entry
			}
		}
	}
	return nil
}

func (s *Service) resolveConfigGeminiKey(auth *coreauth.Auth) *config.GeminiKey {
	if auth == nil || s.cfg == nil {
		return nil
	}
	if entry := configEntryForAuthIndex(auth, s.cfg.GeminiKey); entry != nil {
		if configGeminiKeyMatchesAuth(entry, auth) {
			return entry
		}
	}
	var attrKey, attrBase string
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range s.cfg.GeminiKey {
		entry := &s.cfg.GeminiKey[i]
		cfgKey := strings.TrimSpace(entry.APIKey)
		cfgBase := strings.TrimSpace(entry.BaseURL)
		if attrKey != "" && strings.EqualFold(cfgKey, attrKey) {
			if cfgBase == "" || strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
			continue
		}
		if attrKey == "" && attrBase != "" && strings.EqualFold(cfgBase, attrBase) {
			return entry
		}
	}
	return nil
}

func (s *Service) resolveConfigInteractionsKey(auth *coreauth.Auth) *config.GeminiKey {
	if auth == nil || s.cfg == nil {
		return nil
	}
	if entry := configEntryForAuthIndex(auth, s.cfg.InteractionsKey); entry != nil {
		if configGeminiKeyMatchesAuth(entry, auth) {
			return entry
		}
	}
	var attrKey, attrBase string
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range s.cfg.InteractionsKey {
		entry := &s.cfg.InteractionsKey[i]
		cfgKey := strings.TrimSpace(entry.APIKey)
		cfgBase := strings.TrimSpace(entry.BaseURL)
		if attrKey != "" && strings.EqualFold(cfgKey, attrKey) {
			if cfgBase == "" || strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
			continue
		}
		if attrKey == "" && attrBase != "" && strings.EqualFold(cfgBase, attrBase) {
			return entry
		}
	}
	return nil
}

func (s *Service) resolveConfigVertexCompatKey(auth *coreauth.Auth) *config.VertexCompatKey {
	if auth == nil || s.cfg == nil {
		return nil
	}
	if entry := configEntryForAuthIndex(auth, s.cfg.VertexCompatAPIKey); entry != nil {
		if configVertexCompatKeyMatchesAuth(entry, auth) {
			return entry
		}
	}
	var attrKey, attrBase string
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range s.cfg.VertexCompatAPIKey {
		entry := &s.cfg.VertexCompatAPIKey[i]
		cfgKey := strings.TrimSpace(entry.APIKey)
		cfgBase := strings.TrimSpace(entry.BaseURL)
		if attrKey != "" && strings.EqualFold(cfgKey, attrKey) {
			if cfgBase == "" || strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
			continue
		}
		if attrKey == "" && attrBase != "" && strings.EqualFold(cfgBase, attrBase) {
			return entry
		}
	}
	if attrKey != "" {
		for i := range s.cfg.VertexCompatAPIKey {
			entry := &s.cfg.VertexCompatAPIKey[i]
			if strings.EqualFold(strings.TrimSpace(entry.APIKey), attrKey) {
				return entry
			}
		}
	}
	return nil
}

func (s *Service) resolveConfigCodexKey(auth *coreauth.Auth) *config.CodexKey {
	if auth == nil || s.cfg == nil {
		return nil
	}
	if entry := configEntryForAuthIndex(auth, s.cfg.CodexKey); entry != nil {
		if configCodexKeyMatchesAuth(entry, auth) {
			return entry
		}
	}
	var attrKey, attrBase string
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	for i := range s.cfg.CodexKey {
		entry := &s.cfg.CodexKey[i]
		cfgKey := strings.TrimSpace(entry.APIKey)
		cfgBase := strings.TrimSpace(entry.BaseURL)
		if attrKey != "" && strings.EqualFold(cfgKey, attrKey) {
			if cfgBase == "" || strings.EqualFold(cfgBase, attrBase) {
				return entry
			}
			continue
		}
		if attrKey == "" && attrBase != "" && strings.EqualFold(cfgBase, attrBase) {
			return entry
		}
	}
	return nil
}

// configEntryForAuthIndex resolves an entry synthesized from the current
// configuration. The index is only a hint: callers must still verify the
// credential and endpoint before trusting it, because config entries can be
// reordered or replaced while an auth snapshot is in flight.
func configEntryForAuthIndex[T any](auth *coreauth.Auth, entries []T) *T {
	if auth == nil || auth.Attributes == nil {
		return nil
	}
	if source := strings.TrimSpace(auth.Attributes["source"]); source != "" && !strings.HasPrefix(strings.ToLower(source), "config:") {
		return nil
	}
	index, err := strconv.Atoi(strings.TrimSpace(auth.Attributes[coreauth.AttributeConfigIndex]))
	if err != nil || index < 0 || index >= len(entries) {
		return nil
	}
	return &entries[index]
}

func configCodexKeyMatchesAuth(entry *config.CodexKey, auth *coreauth.Auth) bool {
	if entry == nil || auth == nil {
		return false
	}
	attrKey, attrBase := "", ""
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	cfgKey := strings.TrimSpace(entry.APIKey)
	cfgBase := strings.TrimSpace(entry.BaseURL)
	if attrKey != "" {
		return strings.EqualFold(cfgKey, attrKey) && (cfgBase == "" || strings.EqualFold(cfgBase, attrBase))
	}
	return attrBase != "" && strings.EqualFold(cfgBase, attrBase)
}

func configGeminiKeyMatchesAuth(entry *config.GeminiKey, auth *coreauth.Auth) bool {
	if entry == nil || auth == nil {
		return false
	}
	attrKey, attrBase := "", ""
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	cfgKey := strings.TrimSpace(entry.APIKey)
	cfgBase := strings.TrimSpace(entry.BaseURL)
	if attrKey != "" {
		return strings.EqualFold(cfgKey, attrKey) && (cfgBase == "" || strings.EqualFold(cfgBase, attrBase))
	}
	return attrBase != "" && strings.EqualFold(cfgBase, attrBase)
}

func configVertexCompatKeyMatchesAuth(entry *config.VertexCompatKey, auth *coreauth.Auth) bool {
	if entry == nil || auth == nil {
		return false
	}
	attrKey, attrBase := "", ""
	if auth.Attributes != nil {
		attrKey = strings.TrimSpace(auth.Attributes["api_key"])
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	cfgKey := strings.TrimSpace(entry.APIKey)
	cfgBase := strings.TrimSpace(entry.BaseURL)
	if attrKey != "" {
		return strings.EqualFold(cfgKey, attrKey) && (cfgBase == "" || strings.EqualFold(cfgBase, attrBase))
	}
	return attrBase != "" && strings.EqualFold(cfgBase, attrBase)
}

func (s *Service) oauthExcludedModels(provider, authKind string) []string {
	cfg := s.cfg
	if cfg == nil {
		return nil
	}
	authKindKey := strings.ToLower(strings.TrimSpace(authKind))
	providerKey := strings.ToLower(strings.TrimSpace(provider))
	if authKindKey == "apikey" {
		switch providerKey {
		case "claude", "codex", "gemini", "gemini-interactions", "gemini-cli", "vertex", "aistudio", "antigravity", "kimi", "xai", "devin":
			return nil
		}
	}
	return cfg.OAuthExcludedModels[providerKey]
}

// normalizeAuthKind keeps the two API-key spellings used by auth metadata on
// the same routing channel. Auth files historically used both "apikey" and
// "api_key"; treating them differently makes per-key exclusions and OAuth
// alias selection depend on how the auth record was serialized.
func normalizeAuthKind(authKind string) string {
	authKind = strings.ToLower(strings.TrimSpace(authKind))
	if authKind == "api_key" {
		return "apikey"
	}
	return authKind
}

func applyExcludedModels(models []*ModelInfo, excluded []string) []*ModelInfo {
	if len(models) == 0 || len(excluded) == 0 {
		return models
	}

	patterns := make([]string, 0, len(excluded))
	for _, item := range excluded {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			patterns = append(patterns, strings.ToLower(trimmed))
		}
	}
	if len(patterns) == 0 {
		return models
	}

	filtered := make([]*ModelInfo, 0, len(models))
	for _, model := range models {
		if model == nil {
			continue
		}
		blocked := false
		for _, pattern := range patterns {
			if matchWildcard(pattern, model.ID) || matchWildcard(pattern, model.Name) {
				blocked = true
				break
			}
		}
		if !blocked {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

func applyModelPrefixes(models []*ModelInfo, prefix string, forceModelPrefix bool) []*ModelInfo {
	trimmedPrefix := strings.TrimSpace(prefix)
	if trimmedPrefix == "" || len(models) == 0 {
		return models
	}

	out := make([]*ModelInfo, 0, len(models)*2)
	seen := make(map[string]struct{}, len(models)*2)

	addModel := func(model *ModelInfo) {
		if model == nil {
			return
		}
		id := strings.TrimSpace(model.ID)
		if id == "" {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		out = append(out, model)
	}

	for _, model := range models {
		if model == nil {
			continue
		}
		baseID := strings.TrimSpace(model.ID)
		if baseID == "" {
			continue
		}
		if !forceModelPrefix || trimmedPrefix == baseID {
			addModel(model)
		}
		clone := *model
		clone.ID = trimmedPrefix + "/" + baseID
		addModel(&clone)
	}
	return out
}

// matchWildcard performs case-insensitive wildcard matching where '*' matches any substring.
func matchWildcard(pattern, value string) bool {
	return internalconfig.MatchModelPattern(pattern, value)
}

type modelEntry interface {
	GetName() string
	GetAlias() string
}

func buildOpenAICompatibilityConfigModels(compat *config.OpenAICompatibility) []*ModelInfo {
	if compat == nil {
		return nil
	}
	return buildOpenAICompatibilityModels(strings.TrimSpace(compat.Name), compat.Models)
}

func buildOpenAICompatibilityConfigModelsForAPIKey(compat *config.OpenAICompatibility, apiKey string) []*ModelInfo {
	if compat == nil {
		return nil
	}
	models := internalconfig.OpenAICompatibilityModelsForAPIKey(compat, apiKey)
	return buildOpenAICompatibilityModels(strings.TrimSpace(compat.Name), models)
}

func buildOpenAICompatibilityModels(ownedBy string, configuredModels []config.OpenAICompatibilityModel) []*ModelInfo {
	if len(configuredModels) == 0 {
		return nil
	}
	now := time.Now().Unix()
	if ownedBy == "" {
		ownedBy = "openai-compatibility"
	}
	models := make([]*ModelInfo, 0, len(configuredModels))
	for i := range configuredModels {
		model := configuredModels[i]
		modelID := strings.TrimSpace(model.Alias)
		if modelID == "" {
			modelID = strings.TrimSpace(model.Name)
		}
		if modelID == "" {
			continue
		}
		modelType := "openai-compatibility"
		if model.Image {
			modelType = registry.OpenAIImageModelType
		}
		thinking := model.Thinking
		if thinking == nil && !model.Image {
			thinking = &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}
		}
		models = append(models, &ModelInfo{
			ID:          modelID,
			Name:        strings.TrimSpace(model.Name),
			Object:      "model",
			Created:     now,
			OwnedBy:     ownedBy,
			Type:        modelType,
			DisplayName: modelID,
			UserDefined: false,
			Thinking:    thinking,
		})
	}
	return models
}

func buildConfigModels[T modelEntry](models []T, ownedBy, modelType string) []*ModelInfo {
	if len(models) == 0 {
		return nil
	}
	now := time.Now().Unix()
	out := make([]*ModelInfo, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for i := range models {
		model := models[i]
		name := strings.TrimSpace(model.GetName())
		alias := strings.TrimSpace(model.GetAlias())
		if alias == "" {
			alias = name
		}
		if alias == "" {
			continue
		}
		key := strings.ToLower(alias)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		display := name
		if display == "" {
			display = alias
		}
		info := &ModelInfo{
			ID:          alias,
			Name:        name,
			Object:      "model",
			Created:     now,
			OwnedBy:     ownedBy,
			Type:        modelType,
			DisplayName: display,
			UserDefined: true,
		}
		if name != "" {
			if upstream := registry.LookupStaticModelInfo(name); upstream != nil && upstream.Thinking != nil {
				info.Thinking = upstream.Thinking
			}
		}
		out = append(out, info)
	}
	return out
}

func buildGeminiConfigModels(entry *config.GeminiKey) []*ModelInfo {
	if entry == nil {
		return nil
	}
	return buildConfigModels(entry.Models, "google", "gemini")
}

func buildVertexCompatConfigModels(entry *config.VertexCompatKey) []*ModelInfo {
	if entry == nil {
		return nil
	}
	models := buildConfigModels(entry.Models, "google", "vertex")
	if len(models) == 0 {
		return nil
	}
	byAlias := make(map[string]*ModelInfo, len(models))
	for _, model := range models {
		byAlias[strings.ToLower(strings.TrimSpace(model.ID))] = model
	}
	for i := range entry.Models {
		configured := entry.Models[i]
		alias := strings.TrimSpace(configured.Alias)
		if alias == "" {
			alias = strings.TrimSpace(configured.Name)
		}
		model := byAlias[strings.ToLower(alias)]
		if model == nil {
			continue
		}
		if displayName := strings.TrimSpace(configured.DisplayName); displayName != "" {
			model.DisplayName = displayName
		}
		if configured.Thinking != nil {
			model.Thinking = configured.Thinking
		}
	}
	return models
}

func buildClaudeConfigModels(entry *config.ClaudeKey) []*ModelInfo {
	if entry == nil {
		return nil
	}
	return buildConfigModels(entry.Models, "anthropic", "claude")
}

func buildCodexConfigModels(entry *config.CodexKey) []*ModelInfo {
	if entry == nil {
		return nil
	}
	if len(entry.Models) == 0 {
		return registry.GetCodexProModels()
	}
	return buildConfigModels(entry.Models, "openai", "openai")
}

func rewriteModelInfoName(name, oldID, newID string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return name
	}
	oldID = strings.TrimSpace(oldID)
	newID = strings.TrimSpace(newID)
	if oldID == "" || newID == "" {
		return name
	}
	if strings.EqualFold(oldID, newID) {
		return name
	}
	if strings.EqualFold(trimmed, oldID) {
		return newID
	}
	if strings.HasSuffix(trimmed, "/"+oldID) {
		prefix := strings.TrimSuffix(trimmed, oldID)
		return prefix + newID
	}
	if trimmed == "models/"+oldID {
		return "models/" + newID
	}
	return name
}

func applyOAuthModelAlias(cfg *config.Config, provider, authKind string, models []*ModelInfo) []*ModelInfo {
	return applyOAuthModelAliasForAuth(cfg, provider, authKind, nil, models)
}

func applyOAuthModelAliasForAuth(cfg *config.Config, provider, authKind string, attributes map[string]string, models []*ModelInfo) []*ModelInfo {
	if len(models) == 0 {
		return models
	}
	channel := coreauth.OAuthModelAliasChannel(provider, authKind)
	aliases := mergedOAuthModelAliasesForAuth(cfg, provider, authKind, channel, attributes)
	if len(aliases) == 0 {
		return models
	}
	return applyOAuthModelAliasEntries(aliases, models)
}

func mergedOAuthModelAliasesForAuth(cfg *config.Config, provider, authKind, channel string, attributes map[string]string) []config.OAuthModelAlias {
	perAuth := coreauth.OAuthModelAliasesFromAttributes(attributes)
	var global []config.OAuthModelAlias
	if cfg != nil && channel != "" {
		global = cfg.OAuthModelAlias[channel]
	}
	shared := sharedOAuthModelAliasesForExternalProvider(cfg, provider, authKind, channel)
	out := make([]config.OAuthModelAlias, 0, len(perAuth)+len(global)+len(shared))
	seenAlias := make(map[string]struct{}, len(perAuth)+len(global)+len(shared))
	add := func(entries []config.OAuthModelAlias) {
		for _, entry := range entries {
			alias := strings.TrimSpace(entry.Alias)
			if alias == "" {
				continue
			}
			key := strings.ToLower(alias)
			if _, exists := seenAlias[key]; exists {
				continue
			}
			seenAlias[key] = struct{}{}
			out = append(out, entry)
		}
	}
	add(perAuth)
	add(global)
	add(shared)
	if len(out) == 0 {
		return nil
	}
	return out
}

func sharedOAuthModelAliasesForExternalProvider(cfg *config.Config, provider, authKind, excludeChannel string) []config.OAuthModelAlias {
	if cfg == nil || len(cfg.OAuthModelAlias) == 0 {
		return nil
	}
	providerKey := strings.ToLower(strings.TrimSpace(provider))
	switch providerKey {
	case "claude", "codex", "gemini", "gemini-interactions", "gemini-cli", "vertex", "aistudio", "antigravity", "kimi", "xai", "devin":
		return nil
	}
	if strings.ToLower(strings.TrimSpace(authKind)) != "apikey" && strings.ToLower(strings.TrimSpace(authKind)) != "api_key" {
		return nil
	}

	excludeChannel = strings.ToLower(strings.TrimSpace(excludeChannel))
	channels := make([]string, 0, len(cfg.OAuthModelAlias))
	for rawChannel := range cfg.OAuthModelAlias {
		channel := strings.ToLower(strings.TrimSpace(rawChannel))
		if channel == "" || channel == excludeChannel {
			continue
		}
		channels = append(channels, channel)
	}
	sort.Strings(channels)

	type aliasChoice struct {
		entry    config.OAuthModelAlias
		conflict bool
	}
	choices := make(map[string]aliasChoice)
	order := make([]string, 0)
	for _, channel := range channels {
		for _, entry := range cfg.OAuthModelAlias[channel] {
			entry.Name = strings.TrimSpace(entry.Name)
			entry.Alias = strings.TrimSpace(entry.Alias)
			if entry.Name == "" || entry.Alias == "" {
				continue
			}
			key := strings.ToLower(entry.Alias)
			existing, ok := choices[key]
			if !ok {
				choices[key] = aliasChoice{entry: entry}
				order = append(order, key)
				continue
			}
			if existing.conflict {
				continue
			}
			if !strings.EqualFold(existing.entry.Name, entry.Name) || !sameReasoningEffortMap(existing.entry.ReasoningEffort, entry.ReasoningEffort) {
				existing.conflict = true
				choices[key] = existing
			}
		}
	}

	out := make([]config.OAuthModelAlias, 0, len(order))
	for _, key := range order {
		choice := choices[key]
		if !choice.conflict {
			out = append(out, choice.entry)
		}
	}
	return out
}

func sameReasoningEffortMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func applyOAuthModelAliasEntries(aliases []config.OAuthModelAlias, models []*ModelInfo) []*ModelInfo {

	type aliasEntry struct {
		alias string
		fork  bool
	}

	forward := make(map[string][]aliasEntry, len(aliases))
	for i := range aliases {
		name := strings.TrimSpace(aliases[i].Name)
		alias := strings.TrimSpace(aliases[i].Alias)
		if name == "" || alias == "" {
			continue
		}
		if strings.EqualFold(name, alias) {
			continue
		}
		key := strings.ToLower(name)
		forward[key] = append(forward[key], aliasEntry{alias: alias, fork: aliases[i].Fork})
	}
	if len(forward) == 0 {
		return models
	}

	// Reserve only aliases whose upstream model is actually present after the
	// upstream exclusion pass. If an alias points at an unavailable model, a
	// native model with the same public ID should remain usable.
	reservedAliases := make(map[string]struct{}, len(aliases))
	for _, model := range models {
		if model == nil {
			continue
		}
		entries := forward[strings.ToLower(strings.TrimSpace(model.ID))]
		if len(entries) == 0 {
			if providerName := strings.TrimSpace(model.Name); providerName != "" {
				entries = forward[strings.ToLower(providerName)]
			}
		}
		for _, entry := range entries {
			if alias := strings.ToLower(strings.TrimSpace(entry.alias)); alias != "" {
				reservedAliases[alias] = struct{}{}
			}
		}
	}

	out := make([]*ModelInfo, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, model := range models {
		if model == nil {
			continue
		}
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		entries := forward[key]
		matchedByID := len(entries) > 0
		if !matchedByID {
			if providerName := strings.TrimSpace(model.Name); providerName != "" {
				entries = forward[strings.ToLower(providerName)]
			}
		}
		if len(entries) == 0 {
			// A native model whose ID is a configured alias is shadowed by the
			// alias clone. Keeping it would make request routing depend on the
			// provider catalog order and could bypass the configured upstream.
			if _, reserved := reservedAliases[key]; reserved {
				continue
			}
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, model)
			continue
		}

		keepOriginal := false
		for _, entry := range entries {
			if entry.fork {
				keepOriginal = true
				break
			}
		}
		if keepOriginal {
			if _, exists := seen[key]; !exists {
				seen[key] = struct{}{}
				out = append(out, model)
			}
		}

		addedAlias := false
		for _, entry := range entries {
			mappedID := strings.TrimSpace(entry.alias)
			if mappedID == "" {
				continue
			}
			if strings.EqualFold(mappedID, id) {
				continue
			}
			aliasKey := strings.ToLower(mappedID)
			if _, exists := seen[aliasKey]; exists {
				continue
			}
			seen[aliasKey] = struct{}{}
			clone := *model
			clone.ID = mappedID
			// ID aliases historically also rewrite the conventional
			// "models/<id>" metadata. When the alias matched the
			// provider-facing Name instead, retain that field so the
			// registry can continue resolving the real upstream model.
			if matchedByID && clone.Name != "" {
				clone.Name = rewriteModelInfoName(clone.Name, id, mappedID)
			}
			out = append(out, &clone)
			addedAlias = true
		}

		if !keepOriginal && !addedAlias {
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, model)
		}
	}
	return out
}
