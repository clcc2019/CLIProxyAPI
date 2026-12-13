package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
)

func TestInteractionsKeyManagementCRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("api-keys: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(&config.Config{}, configPath, nil)
	t.Cleanup(handler.Close)

	put := httptest.NewRecorder()
	putCtx, _ := gin.CreateTestContext(put)
	putCtx.Request = httptest.NewRequest(http.MethodPut, "/v0/management/interactions-api-key", strings.NewReader(`[{"api-key":" key ","base-url":" https://interactions.example.com ","prefix":"native"}]`))
	handler.PutInteractionsKeys(putCtx)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT status = %d; body=%s", put.Code, put.Body.String())
	}
	if len(handler.cfg.InteractionsKey) != 1 || handler.cfg.InteractionsKey[0].APIKey != "key" || handler.cfg.InteractionsKey[0].Prefix != "native" {
		t.Fatalf("interactions keys = %#v", handler.cfg.InteractionsKey)
	}

	get := httptest.NewRecorder()
	getCtx, _ := gin.CreateTestContext(get)
	getCtx.Request = httptest.NewRequest(http.MethodGet, "/v0/management/interactions-api-key", nil)
	handler.GetInteractionsKeys(getCtx)
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "interactions.example.com") {
		t.Fatalf("GET status = %d; body=%s", get.Code, get.Body.String())
	}

	del := httptest.NewRecorder()
	delCtx, _ := gin.CreateTestContext(del)
	delCtx.Request = httptest.NewRequest(http.MethodDelete, "/v0/management/interactions-api-key?api-key=key&base-url=https%3A%2F%2Finteractions.example.com", nil)
	handler.DeleteInteractionsKey(delCtx)
	if del.Code != http.StatusOK || len(handler.cfg.InteractionsKey) != 0 {
		t.Fatalf("DELETE status = %d; keys=%#v; body=%s", del.Code, handler.cfg.InteractionsKey, del.Body.String())
	}
}
