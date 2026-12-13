package synthesizer

import (
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
)

// SynthesisContext provides the context needed for auth synthesis.
type SynthesisContext struct {
	// Config is the current configuration
	Config *config.Config
	// AuthDir is the directory containing auth files
	AuthDir string
	// Now is the current time for timestamps
	Now time.Time
	// IDGenerator generates stable IDs for auth entries
	IDGenerator *StableIDGenerator
	// IncompleteFiles records files or directories that could not be read reliably.
	IncompleteFiles map[string]struct{}
}

func (c *SynthesisContext) RecordIncompleteFile(path string) {
	if c != nil && c.IncompleteFiles != nil {
		c.IncompleteFiles[path] = struct{}{}
	}
}
