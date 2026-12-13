package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gin "github.com/gin-gonic/gin"
	managementHandlers "github.com/router-for-me/CLIProxyAPI/v7/internal/api/handlers/management"
	proxyconfig "github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/home"
	internallogging "github.com/router-for-me/CLIProxyAPI/v7/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v7/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v7/sdk/config"
	"gopkg.in/yaml.v3"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()

	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	authDir := filepath.Join(tmpDir, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("failed to create auth dir: %v", err)
	}

	cfg := &proxyconfig.Config{
		SDKConfig: sdkconfig.SDKConfig{
			APIKeys: proxyconfig.ClientAPIKeys{{APIKey: "test-key"}},
		},
		Port:                   0,
		AuthDir:                authDir,
		Debug:                  true,
		LoggingToFile:          false,
		UsageStatisticsEnabled: false,
	}

	authManager := auth.NewManager(nil, nil, nil)
	accessManager := sdkaccess.NewManager()

	configPath := filepath.Join(tmpDir, "config.yaml")
	return NewServer(cfg, authManager, accessManager, configPath)
}

func newManagementTestServer(t *testing.T) *Server {
	t.Helper()

	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	authDir := filepath.Join(tmpDir, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("failed to create auth dir: %v", err)
	}

	cfg := &proxyconfig.Config{
		SDKConfig: sdkconfig.SDKConfig{
			APIKeys: proxyconfig.ClientAPIKeys{{APIKey: "test-key"}},
		},
		Port:                   0,
		AuthDir:                authDir,
		Debug:                  true,
		LoggingToFile:          false,
		UsageStatisticsEnabled: false,
		RemoteManagement: proxyconfig.RemoteManagement{
			SecretKey: "test-secret",
		},
	}

	authManager := auth.NewManager(nil, nil, nil)
	accessManager := sdkaccess.NewManager()

	configPath := filepath.Join(tmpDir, "config.yaml")
	return NewServer(cfg, authManager, accessManager, configPath)
}

func TestNewServer_NilConfigUsesDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)

	server := NewServer(
		nil,
		nil,
		nil,
		filepath.Join(t.TempDir(), "config.yaml"),
		WithRequestLoggerFactory(func(*proxyconfig.Config, string) internallogging.RequestLogger {
			return nil
		}),
	)

	if server == nil {
		t.Fatal("expected server to be initialized")
	}
	if server.cfg == nil {
		t.Fatal("expected nil config to be normalized")
	}
	if server.server == nil {
		t.Fatal("expected underlying http server to be initialized")
	}
}

func TestHealthz(t *testing.T) {
	server := newTestServer(t)

	t.Run("GET", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("unexpected status code: got %d want %d; body=%s", rr.Code, http.StatusOK, rr.Body.String())
		}

		var resp struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("failed to parse response JSON: %v; body=%s", err, rr.Body.String())
		}
		if resp.Status != "ok" {
			t.Fatalf("unexpected response status: got %q want %q", resp.Status, "ok")
		}
	})

	t.Run("HEAD", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodHead, "/healthz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("unexpected status code: got %d want %d; body=%s", rr.Code, http.StatusOK, rr.Body.String())
		}
		if rr.Body.Len() != 0 {
			t.Fatalf("expected empty body for HEAD request, got %q", rr.Body.String())
		}
	})
}

func TestInteractionsRouteIsRegistered(t *testing.T) {
	server := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{"model":"gemini-2.5-flash","input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d (route must exist behind auth); body=%s", rr.Code, http.StatusUnauthorized, rr.Body.String())
	}
}

func TestReadyz(t *testing.T) {
	server := newTestServer(t)

	t.Run("not_ready_by_default", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("got %d, want 503; body=%s", rr.Code, rr.Body.String())
		}
		var resp struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("parse JSON: %v; body=%s", err, rr.Body.String())
		}
		if resp.Status != "not_ready" {
			t.Fatalf("status=%q, want not_ready", resp.Status)
		}
	})

	t.Run("ready_after_set", func(t *testing.T) {
		server.SetReady(true)
		t.Cleanup(func() { server.SetReady(false) })

		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("got %d, want 200; body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("HEAD_reflects_state", func(t *testing.T) {
		// Not ready: HEAD returns 503.
		req := httptest.NewRequest(http.MethodHead, "/readyz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("HEAD not_ready got %d, want 503", rr.Code)
		}

		// Ready: HEAD returns 200.
		server.SetReady(true)
		t.Cleanup(func() { server.SetReady(false) })
		req = httptest.NewRequest(http.MethodHead, "/readyz", nil)
		rr = httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("HEAD ready got %d, want 200", rr.Code)
		}
	})

	t.Run("healthz_unaffected_by_readyz", func(t *testing.T) {
		// /healthz is liveness; it must keep returning 200 regardless of
		// readiness state so orchestrators don't restart a still-bootstrapping
		// pod or one that has flipped ready=false during graceful shutdown.
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rr := httptest.NewRecorder()
		server.engine.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("/healthz got %d while not ready, want 200", rr.Code)
		}
	})
}

func TestOAuthCallbackRouteWritesPendingSessionFile(t *testing.T) {
	server := newTestServer(t)
	state := "server-callback-test"
	managementHandlers.RegisterOAuthSession(state, "codex")

	req := httptest.NewRequest(http.MethodGet, "/codex/callback?state="+state+"&error_description=access_denied", nil)
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status code: got %d want %d; body=%s", rr.Code, http.StatusOK, rr.Body.String())
	}
	if contentType := rr.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
		t.Fatalf("content type = %q, want text/html", contentType)
	}

	callbackPath := filepath.Join(server.cfg.AuthDir, ".oauth-codex-"+state+".oauth")
	data, err := os.ReadFile(callbackPath)
	if err != nil {
		t.Fatalf("read callback file: %v", err)
	}
	var payload struct {
		Code  string `json:"code"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("unmarshal callback file: %v", err)
	}
	if payload.State != state || payload.Code != "" || payload.Error != "access_denied" {
		t.Fatalf("unexpected callback payload: %+v", payload)
	}
}

func TestOAuthCallbackRouteReportsCallbackPersistenceFailure(t *testing.T) {
	server := newTestServer(t)
	state := "server-callback-write-failure"
	managementHandlers.RegisterOAuthSession(state, "codex")
	t.Cleanup(func() { managementHandlers.CompleteOAuthSession(state) })

	blockedAuthDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedAuthDir, []byte("blocked"), 0o600); err != nil {
		t.Fatalf("create blocking auth path: %v", err)
	}
	server.cfg.AuthDir = blockedAuthDir

	req := httptest.NewRequest(http.MethodGet, "/codex/callback?state="+state+"&code=test-code", nil)
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("unexpected status code: got %d want %d; body=%s", rr.Code, http.StatusInternalServerError, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "could not be saved") {
		t.Fatalf("failure response did not explain callback persistence failure: %s", rr.Body.String())
	}
	_, status, completed, ok := managementHandlers.GetOAuthSessionDetails(state)
	if !ok || completed || status != "Failed to persist OAuth callback" {
		t.Fatalf("unexpected OAuth session after failed callback: status=%q completed=%t ok=%t", status, completed, ok)
	}
}

func TestNewServer_ConfiguresInboundHTTPServerLimits(t *testing.T) {
	server := newTestServer(t)

	if server.server == nil {
		t.Fatal("expected underlying http server to be initialized")
	}
	if server.server.ReadHeaderTimeout != inboundReadHeaderTimeout {
		t.Fatalf("unexpected ReadHeaderTimeout: got %s want %s", server.server.ReadHeaderTimeout, inboundReadHeaderTimeout)
	}
	if server.server.ReadTimeout != inboundReadTimeout {
		t.Fatalf("unexpected ReadTimeout: got %s want %s", server.server.ReadTimeout, inboundReadTimeout)
	}
	if server.server.IdleTimeout != inboundIdleTimeout {
		t.Fatalf("unexpected IdleTimeout: got %s want %s", server.server.IdleTimeout, inboundIdleTimeout)
	}
	if server.server.MaxHeaderBytes != inboundMaxHeaderBytes {
		t.Fatalf("unexpected MaxHeaderBytes: got %d want %d", server.server.MaxHeaderBytes, inboundMaxHeaderBytes)
	}
}

func TestNewServer_AddsRequestMetadataInCommercialMode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	authDir := filepath.Join(tmpDir, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("failed to create auth dir: %v", err)
	}
	cfg := &proxyconfig.Config{
		SDKConfig: sdkconfig.SDKConfig{
			APIKeys: proxyconfig.ClientAPIKeys{{APIKey: "test-key"}},
		},
		AuthDir:        authDir,
		CommercialMode: true,
		Debug:          true,
	}

	server := NewServer(
		cfg,
		auth.NewManager(nil, nil, nil),
		sdkaccess.NewManager(),
		filepath.Join(tmpDir, "config.yaml"),
		WithRouterConfigurator(func(engine *gin.Engine, _ *handlers.BaseAPIHandler, _ *proxyconfig.Config) {
			engine.POST("/test/request-metadata", func(c *gin.Context) {
				if endpoint := internallogging.GetEndpoint(c.Request.Context()); endpoint != "POST /test/request-metadata" {
					t.Errorf("endpoint = %q, want POST /test/request-metadata", endpoint)
				}
				if clientIP := internallogging.GetClientIP(c.Request.Context()); clientIP != "203.0.113.8" {
					t.Errorf("client IP = %q, want 203.0.113.8", clientIP)
				}
				c.Status(http.StatusNoContent)
			})
		}),
	)

	req := httptest.NewRequest(http.MethodPost, "/test/request-metadata", nil)
	req.RemoteAddr = "203.0.113.8:4242"
	resp := httptest.NewRecorder()
	server.engine.ServeHTTP(resp, req)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d; body=%s", resp.Code, http.StatusNoContent, resp.Body.String())
	}
}

func TestPublicCORSOptions_UsesExplicitHeaders(t *testing.T) {
	server := newTestServer(t)

	req := httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
	req.Header.Set("Origin", "https://example.com")
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("unexpected status code: got %d want %d", rr.Code, http.StatusNoContent)
	}
	if rr.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected allow origin: got %q want %q", rr.Header().Get("Access-Control-Allow-Origin"), "*")
	}
	if got := rr.Header().Get("Access-Control-Allow-Headers"); got != corsAllowedHeaders {
		t.Fatalf("unexpected allow headers: got %q want %q", got, corsAllowedHeaders)
	}
}

func TestClaudeMessagesBetaQueryIsAllowed(t *testing.T) {
	server := newTestServer(t)
	// Exercise beta query routing with a registered model. An unavailable
	// model now correctly returns 404 independently of query routing.
	r := registry.GetGlobalRegistry()
	r.RegisterClient(t.Name(), "claude", []*registry.ModelInfo{{ID: "claude-opus-4.7"}})
	t.Cleanup(func() { r.UnregisterClient(t.Name()) })

	req := httptest.NewRequest(http.MethodPost, "/v1/messages?beta=true", strings.NewReader(`{"model":"claude-opus-4.7","messages":[{"role":"user","content":"hi"}],"max_tokens":1}`))
	req.Header.Set("Authorization", "Bearer test-key")
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code == http.StatusNotFound {
		t.Fatalf("beta=true request was blocked with 404; body=%s", rr.Body.String())
	}
}

func TestManagementCORSOptions_Denied(t *testing.T) {
	server := newManagementTestServer(t)

	req := httptest.NewRequest(http.MethodOptions, "/v0/management/config", nil)
	req.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("unexpected status code: got %d want %d", rr.Code, http.StatusForbidden)
	}
	if rr.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected empty allow origin, got %q", rr.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestManagementUsageDetailRetentionLimitRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	authDir := filepath.Join(tmpDir, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("failed to create auth dir: %v", err)
	}

	cfg := &proxyconfig.Config{
		SDKConfig: sdkconfig.SDKConfig{
			APIKeys: proxyconfig.ClientAPIKeys{{APIKey: "test-key"}},
		},
		AuthDir:                   authDir,
		UsageDetailRetentionLimit: 7,
	}
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("usage-detail-retention-limit: 7\n"), 0o644); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	server := NewServer(
		cfg,
		auth.NewManager(nil, nil, nil),
		sdkaccess.NewManager(),
		configPath,
		WithLocalManagementPassword("local-pass"),
	)

	getReq := httptest.NewRequest(http.MethodGet, "/v0/management/usage-detail-retention-limit", nil)
	getReq.RemoteAddr = "127.0.0.1:12345"
	getReq.Header.Set("Authorization", "Bearer local-pass")
	getResp := httptest.NewRecorder()
	server.engine.ServeHTTP(getResp, getReq)
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want %d; body=%s", getResp.Code, http.StatusOK, getResp.Body.String())
	}
	if !strings.Contains(getResp.Body.String(), `"usage-detail-retention-limit":7`) {
		t.Fatalf("GET body missing usage detail retention limit: %s", getResp.Body.String())
	}

	putReq := httptest.NewRequest(http.MethodPut, "/v0/management/usage-detail-retention-limit", strings.NewReader(`{"value":12}`))
	putReq.RemoteAddr = "127.0.0.1:12345"
	putReq.Header.Set("Authorization", "Bearer local-pass")
	putReq.Header.Set("Content-Type", "application/json")
	putResp := httptest.NewRecorder()
	server.engine.ServeHTTP(putResp, putReq)
	if putResp.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want %d; body=%s", putResp.Code, http.StatusOK, putResp.Body.String())
	}
	if cfg.UsageDetailRetentionLimit != 12 {
		t.Fatalf("UsageDetailRetentionLimit = %d, want 12", cfg.UsageDetailRetentionLimit)
	}
	savedConfig, errReadConfig := os.ReadFile(configPath)
	if errReadConfig != nil {
		t.Fatalf("failed to read saved config: %v", errReadConfig)
	}
	if !strings.Contains(string(savedConfig), "usage-detail-retention-limit: 12") {
		t.Fatalf("saved config missing updated retention limit: %s", string(savedConfig))
	}
	server.UpdateClients(cfg)
	if !server.managementRoutesEnabled.Load() {
		t.Fatalf("management routes disabled after local-password config update")
	}
	getAfterUpdateReq := httptest.NewRequest(http.MethodGet, "/v0/management/usage-detail-retention-limit", nil)
	getAfterUpdateReq.RemoteAddr = "127.0.0.1:12345"
	getAfterUpdateReq.Header.Set("Authorization", "Bearer local-pass")
	getAfterUpdateResp := httptest.NewRecorder()
	server.engine.ServeHTTP(getAfterUpdateResp, getAfterUpdateReq)
	if getAfterUpdateResp.Code != http.StatusOK {
		t.Fatalf("GET after UpdateClients status = %d, want %d; body=%s", getAfterUpdateResp.Code, http.StatusOK, getAfterUpdateResp.Body.String())
	}

	patchReq := httptest.NewRequest(http.MethodPatch, "/v0/management/usage-detail-retention-limit", strings.NewReader(`{"value":-5}`))
	patchReq.RemoteAddr = "127.0.0.1:12345"
	patchReq.Header.Set("Authorization", "Bearer local-pass")
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp := httptest.NewRecorder()
	server.engine.ServeHTTP(patchResp, patchReq)
	if patchResp.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d, want %d; body=%s", patchResp.Code, http.StatusOK, patchResp.Body.String())
	}
	if cfg.UsageDetailRetentionLimit != 0 {
		t.Fatalf("negative UsageDetailRetentionLimit = %d, want 0", cfg.UsageDetailRetentionLimit)
	}
}

func TestUpdateClientsIgnoresNilReceiverAndConfig(t *testing.T) {
	var nilServer *Server
	nilServer.UpdateClients(&proxyconfig.Config{})

	server := &Server{}
	server.UpdateClients(nil)
}

func TestUpdateClientsNotifiesWebsocketAuthChangesOnce(t *testing.T) {
	oldCfg := &proxyconfig.Config{}
	oldCfg.Home.Enabled = true
	oldSnapshot, err := yaml.Marshal(oldCfg)
	if err != nil {
		t.Fatalf("marshal old config: %v", err)
	}

	server := &Server{cfg: oldCfg, oldConfigYaml: oldSnapshot}
	var calls int
	server.SetWebsocketAuthChangeHandler(func(oldEnabled, newEnabled bool) {
		calls++
		if oldEnabled || !newEnabled {
			t.Fatalf("websocket auth change = (%t, %t), want (false, true)", oldEnabled, newEnabled)
		}
	})

	nextCfg := &proxyconfig.Config{WebsocketAuth: true}
	nextCfg.Home.Enabled = true
	server.UpdateClients(nextCfg)
	server.UpdateClients(nextCfg)

	if calls != 1 {
		t.Fatalf("websocket auth callback calls = %d, want 1", calls)
	}
	if !server.wsAuthEnabled.Load() {
		t.Fatal("websocket auth state was not updated")
	}
}

func TestHomeEnabledHidesManagementEndpoints(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "test-management-key")

	server := newTestServer(t)
	server.cfg.Home.Enabled = true

	req := httptest.NewRequest(http.MethodGet, "/v0/management/config", nil)
	req.Header.Set("Authorization", "Bearer test-management-key")
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d body=%s", rr.Code, http.StatusNotFound, rr.Body.String())
	}
}

func TestHomeHeartbeatGatePreservesLiveness(t *testing.T) {
	t.Setenv("MANAGEMENT_PASSWORD", "test-management-key")
	home.ClearCurrent()
	t.Cleanup(home.ClearCurrent)

	server := newTestServer(t)
	server.cfg.Home.Enabled = true
	server.SetReady(true)

	testCases := []struct {
		name       string
		method     string
		path       string
		authorize  string
		wantStatus int
	}{
		{name: "GET healthz", method: http.MethodGet, path: "/healthz", wantStatus: http.StatusOK},
		{name: "HEAD healthz", method: http.MethodHead, path: "/healthz", wantStatus: http.StatusOK},
		{name: "GET readyz", method: http.MethodGet, path: "/readyz", wantStatus: http.StatusServiceUnavailable},
		{name: "HEAD readyz", method: http.MethodHead, path: "/readyz", wantStatus: http.StatusServiceUnavailable},
		{name: "inference", method: http.MethodPost, path: "/v1/chat/completions", authorize: "test-key", wantStatus: http.StatusServiceUnavailable},
		{name: "management remains hidden", method: http.MethodGet, path: "/v0/management/config", authorize: "test-management-key", wantStatus: http.StatusNotFound},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.authorize != "" {
				req.Header.Set("Authorization", "Bearer "+tc.authorize)
			}
			rr := httptest.NewRecorder()
			server.engine.ServeHTTP(rr, req)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.method == http.MethodHead && rr.Body.Len() != 0 {
				t.Fatalf("HEAD body = %q, want empty", rr.Body.String())
			}
		})
	}
}

func TestAmpProviderModelRoutesRemoved(t *testing.T) {
	testCases := []struct {
		name string
		path string
	}{
		{
			name: "openai root models",
			path: "/api/provider/openai/models",
		},
		{
			name: "groq root models",
			path: "/api/provider/groq/models",
		},
		{
			name: "openai models",
			path: "/api/provider/openai/v1/models",
		},
		{
			name: "anthropic models",
			path: "/api/provider/anthropic/v1/models",
		},
		{
			name: "google models v1",
			path: "/api/provider/google/v1/models",
		},
		{
			name: "google models v1beta",
			path: "/api/provider/google/v1beta/models",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServer(t)

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Authorization", "Bearer test-key")

			rr := httptest.NewRecorder()
			server.engine.ServeHTTP(rr, req)

			if rr.Code != http.StatusNotFound {
				t.Fatalf("unexpected status code for %s: got %d want %d; body=%s", tc.path, rr.Code, http.StatusNotFound, rr.Body.String())
			}
		})
	}
}

func TestModelsWithClientVersionReturnsCodexCatalog(t *testing.T) {
	modelRegistry := registry.GetGlobalRegistry()
	clientID := "test-client-version-catalog"
	modelRegistry.RegisterClient(clientID, "openai", []*registry.ModelInfo{
		{
			ID:            "gpt-5.5",
			Object:        "model",
			Created:       1776902400,
			OwnedBy:       "openai",
			Type:          "openai",
			DisplayName:   "GPT 5.5",
			Description:   "Frontier model for complex coding, research, and real-world work.",
			ContextLength: 272000,
			Thinking:      &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh"}},
		},
		{
			ID:            "custom-codex-model-test",
			Object:        "model",
			OwnedBy:       "test",
			Type:          "openai",
			DisplayName:   "Custom Codex Model",
			Description:   "Custom model from registry",
			ContextLength: 123456,
			Thinking:      &registry.ThinkingSupport{Levels: []string{"none", "minimal", "low", "medium", "unsupported", "high", "xhigh"}},
		},
		{ID: "grok-imagine-image-quality", Object: "model", OwnedBy: "xai", Type: "openai"},
		{ID: "gpt-image-2", Object: "model", OwnedBy: "openai", Type: "openai"},
		{ID: "grok-imagine-image", Object: "model", OwnedBy: "xai", Type: "openai"},
		{ID: "grok-imagine-video", Object: "model", OwnedBy: "xai", Type: "openai"},
		{ID: "grok-imagine-video-1.5-preview", Object: "model", OwnedBy: "xai", Type: "openai"},
	})
	t.Cleanup(func() {
		modelRegistry.UnregisterClient(clientID)
	})

	server := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/v1/models?client_version", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	req.Header.Set("User-Agent", "claude-cli/1.0")

	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d body=%s", rr.Code, http.StatusOK, rr.Body.String())
	}
	etag := rr.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected Codex model catalog ETag")
	}

	var resp struct {
		Models []map[string]any `json:"models"`
		Object string           `json:"object"`
		Data   []any            `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response JSON: %v; body=%s", err, rr.Body.String())
	}
	if resp.Object != "" || resp.Data != nil {
		t.Fatalf("expected codex catalog format without object/data, got object=%q data=%v", resp.Object, resp.Data)
	}
	if len(resp.Models) == 0 {
		t.Fatal("expected codex catalog models")
	}

	var gpt55 map[string]any
	var custom map[string]any
	for _, model := range resp.Models {
		switch slug, _ := model["slug"].(string); slug {
		case "gpt-5.5":
			gpt55 = model
		case "custom-codex-model-test":
			custom = model
		}
	}
	if gpt55 == nil {
		t.Fatal("expected gpt-5.5 codex catalog entry")
	}
	if _, ok := gpt55["minimal_client_version"]; !ok {
		t.Fatal("expected minimal_client_version in codex catalog")
	}
	serviceTiers, ok := gpt55["service_tiers"].([]any)
	if !ok || len(serviceTiers) != 1 {
		t.Fatalf("expected gpt-5.5 priority service tier, got %#v", gpt55["service_tiers"])
	}
	if custom == nil {
		t.Fatal("expected custom model codex catalog entry")
	}
	if got, _ := custom["display_name"].(string); got != "Custom Codex Model" {
		t.Fatalf("custom display_name = %q, want Custom Codex Model", got)
	}
	if got, _ := custom["description"].(string); got != "Custom model from registry" {
		t.Fatalf("custom description = %q, want Custom model from registry", got)
	}
	if got, _ := custom["context_window"].(float64); got != 272000 {
		t.Fatalf("custom context_window = %v, want 272000", custom["context_window"])
	}
	assertCodexSupportedReasoningLevels(t, custom, []string{"none", "minimal", "low", "medium", "unsupported", "high", "xhigh"})
	if custom["base_instructions"] != gpt55["base_instructions"] {
		t.Fatal("expected custom model to use gpt-5.5 base_instructions fallback")
	}
	if _, ok := custom["available_in_plans"].([]any); !ok {
		t.Fatalf("expected custom model to use gpt-5.5 available_in_plans fallback, got %#v", custom["available_in_plans"])
	}
	if got, _ := custom["prefer_websockets"].(bool); got {
		t.Fatalf("custom prefer_websockets = %v, want false", custom["prefer_websockets"])
	}
	if _, ok := custom["apply_patch_tool_type"]; ok {
		t.Fatal("expected custom model to omit apply_patch_tool_type")
	}
	if _, ok := custom["upgrade"]; ok {
		t.Fatal("expected custom model to omit upgrade")
	}
	if _, ok := custom["availability_nux"]; ok {
		t.Fatal("expected custom model to omit availability_nux")
	}

	hiddenModels := map[string]bool{
		"grok-imagine-image-quality":     false,
		"gpt-image-2":                    false,
		"grok-imagine-image":             false,
		"grok-imagine-video":             false,
		"grok-imagine-video-1.5-preview": false,
	}
	for _, model := range resp.Models {
		slug, _ := model["slug"].(string)
		if _, ok := hiddenModels[slug]; !ok {
			continue
		}
		if visibility, _ := model["visibility"].(string); visibility != "hide" {
			t.Fatalf("%s visibility = %q, want hide", slug, visibility)
		}
		hiddenModels[slug] = true
	}
	for slug, found := range hiddenModels {
		if !found {
			t.Fatalf("expected hidden model %s in codex catalog", slug)
		}
	}

	revalidationReq := httptest.NewRequest(http.MethodGet, "/v1/models?client_version", nil)
	revalidationReq.Header.Set("Authorization", "Bearer test-key")
	revalidationReq.Header.Set("If-None-Match", etag)
	revalidationRecorder := httptest.NewRecorder()
	server.engine.ServeHTTP(revalidationRecorder, revalidationReq)
	if revalidationRecorder.Code != http.StatusNotModified {
		t.Fatalf("revalidation status = %d, want %d body=%s", revalidationRecorder.Code, http.StatusNotModified, revalidationRecorder.Body.String())
	}
	if revalidationRecorder.Body.Len() != 0 {
		t.Fatalf("revalidation body = %q, want empty", revalidationRecorder.Body.String())
	}
}

func assertCodexSupportedReasoningLevels(t *testing.T, model map[string]any, want []string) {
	t.Helper()

	rawLevels, ok := model["supported_reasoning_levels"].([]any)
	if !ok {
		t.Fatalf("expected supported_reasoning_levels, got %#v", model["supported_reasoning_levels"])
	}
	if len(rawLevels) != len(want) {
		t.Fatalf("supported_reasoning_levels length = %d, want %d: %#v", len(rawLevels), len(want), rawLevels)
	}
	for index, rawLevel := range rawLevels {
		levelEntry, ok := rawLevel.(map[string]any)
		if !ok {
			t.Fatalf("supported_reasoning_levels[%d] = %#v, want object", index, rawLevel)
		}
		if got, _ := levelEntry["effort"].(string); got != want[index] {
			t.Fatalf("supported_reasoning_levels[%d].effort = %q, want %q", index, got, want[index])
		}
	}
}

func TestDefaultRequestLoggerFactory_UsesResolvedLogDirectory(t *testing.T) {
	t.Setenv("WRITABLE_PATH", "")
	t.Setenv("writable_path", "")

	originalWD, errGetwd := os.Getwd()
	if errGetwd != nil {
		t.Fatalf("failed to get current working directory: %v", errGetwd)
	}

	tmpDir := t.TempDir()
	if errChdir := os.Chdir(tmpDir); errChdir != nil {
		t.Fatalf("failed to switch working directory: %v", errChdir)
	}
	defer func() {
		if errChdirBack := os.Chdir(originalWD); errChdirBack != nil {
			t.Fatalf("failed to restore working directory: %v", errChdirBack)
		}
	}()

	// Force ResolveLogDirectory to fallback to auth-dir/logs by making ./logs not a writable directory.
	if errWriteFile := os.WriteFile(filepath.Join(tmpDir, "logs"), []byte("not-a-directory"), 0o644); errWriteFile != nil {
		t.Fatalf("failed to create blocking logs file: %v", errWriteFile)
	}

	configDir := filepath.Join(tmpDir, "config")
	if errMkdirConfig := os.MkdirAll(configDir, 0o755); errMkdirConfig != nil {
		t.Fatalf("failed to create config dir: %v", errMkdirConfig)
	}
	configPath := filepath.Join(configDir, "config.yaml")

	authDir := filepath.Join(tmpDir, "auth")
	if errMkdirAuth := os.MkdirAll(authDir, 0o700); errMkdirAuth != nil {
		t.Fatalf("failed to create auth dir: %v", errMkdirAuth)
	}

	cfg := &proxyconfig.Config{
		SDKConfig: proxyconfig.SDKConfig{
			RequestLog: false,
		},
		AuthDir:           authDir,
		ErrorLogsMaxFiles: 10,
	}

	logger := defaultRequestLoggerFactory(cfg, configPath)
	fileLogger, ok := logger.(*internallogging.FileRequestLogger)
	if !ok {
		t.Fatalf("expected *FileRequestLogger, got %T", logger)
	}

	errLog := fileLogger.LogRequestWithOptions(
		"/v1/chat/completions",
		http.MethodPost,
		map[string][]string{"Content-Type": []string{"application/json"}},
		[]byte(`{"input":"hello"}`),
		http.StatusBadGateway,
		map[string][]string{"Content-Type": []string{"application/json"}},
		[]byte(`{"error":"upstream failure"}`),
		nil,
		nil,
		nil,
		nil,
		nil,
		true,
		"issue-1711",
		time.Now(),
		time.Now(),
	)
	if errLog != nil {
		t.Fatalf("failed to write forced error request log: %v", errLog)
	}

	authLogsDir := filepath.Join(authDir, "logs")
	authEntries, errReadAuthDir := os.ReadDir(authLogsDir)
	if errReadAuthDir != nil {
		t.Fatalf("failed to read auth logs dir %s: %v", authLogsDir, errReadAuthDir)
	}
	foundErrorLogInAuthDir := false
	for _, entry := range authEntries {
		if strings.HasPrefix(entry.Name(), "error-") && strings.HasSuffix(entry.Name(), ".log") {
			foundErrorLogInAuthDir = true
			break
		}
	}
	if !foundErrorLogInAuthDir {
		t.Fatalf("expected forced error log in auth fallback dir %s, got entries: %+v", authLogsDir, authEntries)
	}

	configLogsDir := filepath.Join(configDir, "logs")
	configEntries, errReadConfigDir := os.ReadDir(configLogsDir)
	if errReadConfigDir != nil && !os.IsNotExist(errReadConfigDir) {
		t.Fatalf("failed to inspect config logs dir %s: %v", configLogsDir, errReadConfigDir)
	}
	for _, entry := range configEntries {
		if strings.HasPrefix(entry.Name(), "error-") && strings.HasSuffix(entry.Name(), ".log") {
			t.Fatalf("unexpected forced error log in config dir %s", configLogsDir)
		}
	}
}
