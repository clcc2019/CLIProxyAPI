package logging

import (
	"bytes"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestRequestLogFilenameContainsNoTraversal(t *testing.T) {
	l := NewFileRequestLogger(true, t.TempDir(), "", 0)
	for _, url := range []string{"/../../secret", `/v1\..\responses`, "/v1/%0Aresponses"} {
		for _, id := range []string{"../../outside", `..\..\outside`, "....//outside\nforged"} {
			name := l.generateFilename(url, id)
			if filepath.Base(name) != name || strings.ContainsAny(name, "/\\\r\n") || strings.Contains(name, "..") {
				t.Fatalf("unsafe filename: %q", name)
			}
		}
	}
}

func TestAccessLogEscapesPathControlCharacters(t *testing.T) {
	logger := log.StandardLogger()
	oldOut := logger.Out
	oldLevel := logger.GetLevel()
	oldHooks := logger.ReplaceHooks(make(log.LevelHooks))
	var captured bytes.Buffer
	logger.SetOutput(&captured)
	logger.SetLevel(log.InfoLevel)
	hook := logtest.NewLocal(logger)
	t.Cleanup(func() { logger.SetOutput(oldOut); logger.SetLevel(oldLevel); logger.ReplaceHooks(oldHooks) })
	router := gin.New()
	router.Use(GinLogrusLogger())
	router.NoRoute(func(c *gin.Context) { c.Status(204) })
	req := httptest.NewRequest("GET", "http://localhost/", nil)
	req.URL.Path = "/v1/responses\nFORGED\r\tline"
	router.ServeHTTP(httptest.NewRecorder(), req)
	entries := hook.AllEntries()
	if len(entries) != 1 {
		t.Fatalf("entries=%d", len(entries))
	}
	if strings.ContainsAny(entries[0].Message, "\n\r\t") || !strings.Contains(entries[0].Message, `\nFORGED\r\tline`) {
		t.Fatalf("unescaped path: %q", entries[0].Message)
	}
}
