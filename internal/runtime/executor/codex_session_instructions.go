package executor

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v7/sdk/translator"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	codexSessionInstructionTTL         = 24 * time.Hour
	codexSessionInstructionMaxBytes    = 32 << 10
	codexSessionInstructionMaxSessions = 512
)

type codexSessionInstructionEntry struct {
	text    string
	expires time.Time
}

type codexSessionInstructionCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]codexSessionInstructionEntry
}

var codexSessionInstructions = codexSessionInstructionCache{now: time.Now}

func codexSessionInstructionKey(ctx context.Context, from sdktranslator.Format, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, body []byte) string {
	return strings.TrimSpace(codexReasoningReplaySessionKey(ctx, from, req, opts, body))
}

// applyCodexSessionInstructionBaseline fills a missing or null instructions
// field from the last valid instructions observed for the same execution
// session. An explicit empty string remains explicit.
func applyCodexSessionInstructionBaseline(body []byte, key string) []byte {
	if len(body) == 0 || key == "" {
		return body
	}
	instructions := gjson.GetBytes(body, "instructions")
	if instructions.Exists() && instructions.Type != gjson.Null {
		return body
	}
	text, ok := codexSessionInstructions.load(key)
	if !ok {
		return body
	}
	updated, errSet := sjson.SetBytes(body, "instructions", text)
	if errSet != nil {
		return body
	}
	return updated
}

// rememberCodexSessionInstructions stores the final non-empty instructions
// after payload rules have run.
func rememberCodexSessionInstructions(body []byte, key string) {
	if len(body) == 0 || key == "" {
		return
	}
	instructions := gjson.GetBytes(body, "instructions")
	if instructions.Type != gjson.String {
		return
	}
	text := instructions.String()
	if strings.TrimSpace(text) == "" || len(text) > codexSessionInstructionMaxBytes || !utf8.ValidString(text) {
		return
	}
	codexSessionInstructions.store(key, text)
}

func (c *codexSessionInstructionCache) load(key string) (string, bool) {
	if c == nil || key == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.currentTime()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		if ok {
			delete(c.entries, key)
		}
		return "", false
	}
	return entry.text, true
}

func (c *codexSessionInstructionCache) store(key, text string) {
	if c == nil || key == "" || text == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.currentTime()
	if c.entries == nil {
		c.entries = make(map[string]codexSessionInstructionEntry)
	}
	if len(c.entries) >= codexSessionInstructionMaxSessions {
		for sessionID, entry := range c.entries {
			if !now.Before(entry.expires) {
				delete(c.entries, sessionID)
			}
		}
		if len(c.entries) >= codexSessionInstructionMaxSessions {
			var oldestID string
			var oldestExpiry time.Time
			for sessionID, entry := range c.entries {
				if oldestID == "" || entry.expires.Before(oldestExpiry) {
					oldestID = sessionID
					oldestExpiry = entry.expires
				}
			}
			if oldestID != "" {
				delete(c.entries, oldestID)
			}
		}
	}
	c.entries[key] = codexSessionInstructionEntry{text: strings.Clone(text), expires: now.Add(codexSessionInstructionTTL)}
}

func (c *codexSessionInstructionCache) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}
