package management

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

func TestIndexedAuthPagesMatchGeneralPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	manager := coreauth.NewManager(nil, nil, nil)
	ctx := coreauth.WithSkipPersist(context.Background())
	for i := range 9 {
		name := fmt.Sprintf("Entry-%d.json", i)
		path := filepath.Join(dir, name)
		if i != 8 {
			if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
		}
		provider := "codex"
		if i%2 == 0 {
			provider = "claude"
		}
		auth := &coreauth.Auth{
			ID: fmt.Sprintf("id-%d", i), FileName: name, Provider: provider,
			Status: coreauth.StatusActive, Disabled: i == 7,
			CreatedAt:  time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC),
			Attributes: map[string]string{"path": path, "priority": fmt.Sprint(i % 3)},
			Metadata:   map[string]any{"type": provider, "email": fmt.Sprintf("account-%d@example.invalid", i), "plan_type": "plus"},
		}
		if i%3 == 0 {
			auth.StatusMessage = "test issue"
		}
		if _, err := manager.Register(ctx, auth); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandlerWithoutConfigFilePath(&config.Config{AuthDir: dir}, manager)
	queries := []string{
		"page_size=2&summary=true&recent_requests=false",
		"page_size=2&page=2&summary=true&recent_requests=false&sort=name",
		"page_size=2&page=99&summary=true&recent_requests=false&sort=priority",
		"page_size=2&summary=true&recent_requests=false&type=codex",
		"page_size=2&summary=true&recent_requests=false&q=entry*3",
		"page_size=2&summary=true&recent_requests=false&disabled=true",
		"page_size=2&summary=true&recent_requests=false&problem=true",
		"page_size=2&summary=true&recent_requests=false&page_recent_requests=true",
		"page_size=2&recent_requests=false&sort=priority",
		"page_size=2&page=99&recent_requests=false&type=claude",
		"page_size=2&summary=true&recent_requests=false&q=missing",
	}
	request := func(query string) any {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v0/management/auth-files?codex_subscription=skip&"+query, nil)
		h.ListAuthFiles(c)
		if rec.Code != 200 {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var result any
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	want := make([]any, len(queries))
	for i, query := range queries {
		want[i] = request(query)
	}
	// Hidden duplicate names deliberately select the general merge path without
	// changing any visible records. Compare full payloads, not just page counts.
	for i := range 2 {
		_, err := manager.Register(ctx, &coreauth.Auth{ID: fmt.Sprintf("hidden-%d", i), FileName: "hidden-duplicate", Provider: "claude", Disabled: true, Attributes: map[string]string{"runtime_only": "true"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, query := range queries {
		t.Run(query, func(t *testing.T) {
			if got := request(query); !reflect.DeepEqual(got, want[i]) {
				t.Fatalf("indexed and general pages differ\nindexed: %#v\ngeneral: %#v", want[i], got)
			}
		})
	}
}
