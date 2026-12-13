// clients.go implements watcher client lifecycle logic and persistence helpers.
// It reloads clients, handles incremental auth file changes, and persists updates when supported.
package watcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/redisqueue"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/watcher/diff"
	"github.com/router-for-me/CLIProxyAPI/v7/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

func (w *Watcher) reloadClients(rescanAuth bool, affectedOAuthProviders []string, forceAuthRefresh bool) {
	log.Debugf("starting full client load process")

	w.clientsMutex.RLock()
	cfg := w.config
	w.clientsMutex.RUnlock()

	if cfg == nil {
		log.Error("config is nil, cannot reload clients")
		return
	}

	if len(affectedOAuthProviders) > 0 {
		w.clientsMutex.Lock()
		if w.currentAuths != nil {
			filtered := make(map[string]*coreauth.Auth, len(w.currentAuths))
			for id, auth := range w.currentAuths {
				if auth == nil {
					continue
				}
				provider := strings.ToLower(strings.TrimSpace(auth.Provider))
				if _, match := matchProvider(provider, affectedOAuthProviders); match {
					continue
				}
				filtered[id] = auth
			}
			w.currentAuths = filtered
			log.Debugf("applying oauth-excluded-models to providers %v", affectedOAuthProviders)
		} else {
			w.currentAuths = nil
		}
		w.clientsMutex.Unlock()
	}

	claudeAPIKeyCount, codexAPIKeyCount, openAICompatCount := BuildAPIKeyClients(cfg)
	totalAPIKeyClients := claudeAPIKeyCount + codexAPIKeyCount + openAICompatCount
	log.Debugf("loaded %d API key clients", totalAPIKeyClients)

	var authFileCount int
	var scannedFileAuths []*coreauth.Auth
	var previous authSnapshotRevisions
	if rescanAuth {
		scan := w.scanFileClients(cfg)
		authFileCount = scan.fileCount
		scannedFileAuths = scan.auths
		previous = scan.revisions

		// Publish the completed snapshot in one short critical section. The old
		// startup path read every file once for counting, then read and parsed all
		// files again while holding clientsMutex, and refreshAuthState performed a
		// third directory scan. Besides the repeated I/O, holding the mutex across
		// the scan blocked fsnotify updates on large auth directories.
		w.clientsMutex.Lock()
		// A file event may have refreshed these caches while the directory was
		// being read. Keep that newer cache entry (or deletion) with its auth state.
		for path, revision := range w.fileRevisions {
			if revision == scan.revisions.files[path] {
				continue
			}
			delete(scan.hashes, path)
			delete(scan.contents, path)
			delete(scan.authsByPath, path)
			if hash, ok := w.lastAuthHashes[path]; ok {
				scan.hashes[path] = hash
			}
			if auth := w.lastAuthContents[path]; auth != nil && scan.contents != nil {
				scan.contents[path] = auth
			}
			if auths, ok := w.fileAuthsByPath[path]; ok {
				scan.authsByPath[path] = auths
			}
		}
		// Keep known membership for incomplete reads, but invalidate its hash so
		// a later event re-reads the file even when the bytes are unchanged.
		for path, auths := range w.fileAuthsByPath {
			if w.scanPathIncomplete(path, scan.revisions.incomplete) {
				scan.authsByPath[path] = auths
				delete(scan.hashes, path)
				if scan.contents != nil {
					scan.contents[path] = w.lastAuthContents[path]
				}
			}
		}
		w.lastAuthHashes = scan.hashes
		w.lastAuthContents = scan.contents
		w.fileAuthsByPath = scan.authsByPath
		w.clientsMutex.Unlock()
		log.Debugf("loaded %d file-based clients", authFileCount)
	} else {
		w.clientsMutex.RLock()
		authFileCount = len(w.lastAuthHashes)
		w.clientsMutex.RUnlock()
		log.Debugf("skipping auth directory rescan; retaining %d existing auth files", authFileCount)
	}

	totalNewClients := authFileCount + claudeAPIKeyCount + codexAPIKeyCount + openAICompatCount

	if w.reloadCallback != nil {
		log.Debugf("triggering server update callback before auth refresh")
		w.reloadCallback(cfg)
	}

	if rescanAuth {
		w.refreshAuthStateFromFileAuths(forceAuthRefresh, scannedFileAuths, previous)
	} else if len(affectedOAuthProviders) == 0 && !forceAuthRefresh {
		// Ordinary config changes (for example, port or logging settings) do not
		// alter synthesized OAuth-file auths. Reuse the snapshots already tracked
		// by the watcher and only rebuild config-backed API-key auths.
		w.clientsMutex.RLock()
		previous = w.snapshotRevisionsLocked()
		w.clientsMutex.RUnlock()
		if cachedFileAuths, ok := w.cachedFileAuths(); ok {
			w.refreshAuthStateFromFileAuths(false, cachedFileAuths, previous)
		} else {
			w.refreshAuthState(false)
		}
	} else {
		w.refreshAuthState(forceAuthRefresh)
	}
	redisqueue.NotifyUsageRefresh()

	log.Infof("full client load complete - %d clients (%d auth files + %d Claude API keys + %d Codex keys + %d OpenAI-compat)",
		totalNewClients,
		authFileCount,
		claudeAPIKeyCount,
		codexAPIKeyCount,
		openAICompatCount,
	)
}

// cachedFileAuths returns clones of the file-backed auths already represented
// in currentAuths. fileAuthsByPath is the authoritative ownership index; a
// missing current entry means the snapshot is incomplete and callers should
// fall back to a full synthesis pass.
func (w *Watcher) cachedFileAuths() ([]*coreauth.Auth, bool) {
	if w == nil {
		return nil, false
	}
	w.clientsMutex.RLock()
	defer w.clientsMutex.RUnlock()
	if w.fileAuthsByPath == nil {
		return nil, false
	}
	auths := make([]*coreauth.Auth, 0, len(w.fileAuthsByPath))
	seen := make(map[string]struct{})
	for _, authsByID := range w.fileAuthsByPath {
		for id := range authsByID {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			auth := w.currentAuths[id]
			if auth == nil {
				return nil, false
			}
			seen[id] = struct{}{}
			auths = append(auths, auth.Clone())
		}
	}
	return auths, true
}

func (w *Watcher) addOrUpdateClient(path string) {
	normalized := w.normalizeAuthPath(path)
	w.clientsMutex.RLock()
	previousRevision := w.fileRevisions[normalized]
	w.clientsMutex.RUnlock()
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		log.Errorf("failed to read auth file %s: %v", filepath.Base(path), errRead)
		return
	}
	if len(data) == 0 {
		log.Debugf("ignoring empty auth file: %s", filepath.Base(path))
		return
	}
	sum := sha256.Sum256(data)
	curHash := hex.EncodeToString(sum[:])

	// Parse new auth content for diff comparison
	var newAuth coreauth.Auth
	if errParse := json.Unmarshal(data, &newAuth); errParse != nil {
		log.Errorf("failed to parse auth file %s: %v", filepath.Base(path), errParse)
		return
	}

	w.clientsMutex.Lock()
	if w.fileRevisions[normalized] != previousRevision {
		w.clientsMutex.Unlock()
		return
	}
	if w.config == nil {
		log.Error("config is nil, cannot add or update client")
		w.clientsMutex.Unlock()
		return
	}
	if w.fileAuthsByPath == nil {
		w.fileAuthsByPath = make(map[string]map[string]*coreauth.Auth)
	}
	if prev, ok := w.lastAuthHashes[normalized]; ok && prev == curHash {
		log.Debugf("auth file unchanged (hash match), skipping reload: %s", filepath.Base(path))
		w.clientsMutex.Unlock()
		return
	}

	// Get old auth for diff comparison
	cacheAuthContents := log.IsLevelEnabled(log.DebugLevel)
	var oldAuth *coreauth.Auth
	if cacheAuthContents && w.lastAuthContents != nil {
		oldAuth = w.lastAuthContents[normalized]
	}

	// Compute and log field changes
	if cacheAuthContents {
		if changes := diff.BuildAuthChangeDetails(oldAuth, &newAuth); len(changes) > 0 {
			log.Debugf("auth field changes for %s:", filepath.Base(path))
			for _, c := range changes {
				log.Debugf("  %s", c)
			}
		}
	}

	// Update caches
	w.recordFileObservationLocked(normalized)
	w.lastAuthHashes[normalized] = curHash
	if cacheAuthContents {
		if w.lastAuthContents == nil {
			w.lastAuthContents = make(map[string]*coreauth.Auth)
		}
		w.lastAuthContents[normalized] = &newAuth
	}

	oldByID := make(map[string]*coreauth.Auth, len(w.fileAuthsByPath[normalized]))
	for id, a := range w.fileAuthsByPath[normalized] {
		oldByID[id] = a
	}

	// Build synthesized auth entries for this single file only.
	sctx := &synthesizer.SynthesisContext{
		Config:      w.config,
		AuthDir:     w.authDir,
		Now:         time.Now(),
		IDGenerator: synthesizer.NewStableIDGenerator(),
	}
	generated := synthesizer.SynthesizeAuthFile(sctx, path, data)
	newByID := authSliceToMap(generated)
	if len(newByID) > 0 {
		w.fileAuthsByPath[normalized] = authIDSet(newByID)
	} else {
		delete(w.fileAuthsByPath, normalized)
	}
	updates := w.computePerPathUpdatesLocked(oldByID, newByID)
	w.clientsMutex.Unlock()

	w.persistAuthAsync(fmt.Sprintf("Sync auth %s", filepath.Base(path)), path)
	w.dispatchAuthUpdates(updates)
	redisqueue.NotifyUsageRefresh()
}

func (w *Watcher) removeClient(path string) {
	normalized := w.normalizeAuthPath(path)
	w.clientsMutex.Lock()
	w.recordFileObservationLocked(normalized)
	oldByID := make(map[string]*coreauth.Auth, len(w.fileAuthsByPath[normalized]))
	for id, a := range w.fileAuthsByPath[normalized] {
		oldByID[id] = a
	}
	delete(w.lastAuthHashes, normalized)
	delete(w.lastAuthContents, normalized)
	delete(w.fileAuthsByPath, normalized)

	updates := w.computePerPathUpdatesLocked(oldByID, map[string]*coreauth.Auth{})
	w.clientsMutex.Unlock()

	w.persistAuthAsync(fmt.Sprintf("Remove auth %s", filepath.Base(path)), path)
	w.dispatchAuthUpdates(updates)
	redisqueue.NotifyUsageRefresh()
}

func (w *Watcher) computePerPathUpdatesLocked(oldByID, newByID map[string]*coreauth.Auth) []AuthUpdate {
	if w.currentAuths == nil {
		w.currentAuths = make(map[string]*coreauth.Auth)
	}
	updates := make([]AuthUpdate, 0, len(oldByID)+len(newByID))
	for id, newAuth := range newByID {
		existing, ok := w.currentAuths[id]
		if !ok {
			w.currentAuths[id] = newAuth.Clone()
			updates = append(updates, AuthUpdate{Action: AuthUpdateActionAdd, ID: id, Auth: newAuth.Clone()})
			continue
		}
		if !authEqual(existing, newAuth) {
			w.currentAuths[id] = newAuth.Clone()
			updates = append(updates, AuthUpdate{Action: AuthUpdateActionModify, ID: id, Auth: newAuth.Clone()})
		}
	}
	for id := range oldByID {
		if _, stillExists := newByID[id]; stillExists {
			continue
		}
		delete(w.currentAuths, id)
		updates = append(updates, AuthUpdate{Action: AuthUpdateActionDelete, ID: id})
	}
	w.stampAuthUpdatesLocked(updates)
	return updates
}

func (w *Watcher) recordFileObservationLocked(path string) {
	if w.fileRevisions == nil {
		w.fileRevisions = make(map[string]uint64)
	}
	w.fileRevisions[path]++
}

func authSliceToMap(auths []*coreauth.Auth) map[string]*coreauth.Auth {
	byID := make(map[string]*coreauth.Auth, len(auths))
	for _, a := range auths {
		if a == nil || strings.TrimSpace(a.ID) == "" {
			continue
		}
		byID[a.ID] = a
	}
	return byID
}

func authIDSet(auths map[string]*coreauth.Auth) map[string]*coreauth.Auth {
	set := make(map[string]*coreauth.Auth, len(auths))
	for id := range auths {
		set[id] = nil
	}
	return set
}

type fileClientScan struct {
	revisions   authSnapshotRevisions
	fileCount   int
	readable    int
	auths       []*coreauth.Auth
	hashes      map[string]string
	contents    map[string]*coreauth.Auth
	authsByPath map[string]map[string]*coreauth.Auth
}

func (w *Watcher) scanFileClients(cfg *config.Config) fileClientScan {
	w.clientsMutex.RLock()
	previous := w.snapshotRevisionsLocked()
	w.clientsMutex.RUnlock()
	previous.incomplete = make(map[string]struct{})
	scan := fileClientScan{
		revisions:   previous,
		hashes:      make(map[string]string),
		authsByPath: make(map[string]map[string]*coreauth.Auth),
	}
	cacheAuthContents := log.IsLevelEnabled(log.DebugLevel)
	if cacheAuthContents {
		scan.contents = make(map[string]*coreauth.Auth)
	}

	authDir, errResolveAuthDir := util.ResolveAuthDir(cfg.AuthDir)
	if errResolveAuthDir != nil {
		log.Errorf("failed to resolve auth directory: %v", errResolveAuthDir)
		previous.incomplete[cfg.AuthDir] = struct{}{}
		return scan
	}
	if authDir == "" {
		return scan
	}

	entries, errReadDir := os.ReadDir(authDir)
	if errReadDir != nil {
		log.Errorf("error reading auth directory: %v", errReadDir)
		if !errors.Is(errReadDir, fs.ErrNotExist) {
			previous.incomplete[authDir] = struct{}{}
		}
		return scan
	}
	sctx := &synthesizer.SynthesisContext{
		Config:      cfg,
		AuthDir:     authDir,
		Now:         time.Now(),
		IDGenerator: synthesizer.NewStableIDGenerator(),
	}
	for _, entry := range entries {
		if entry == nil || entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !util.HasJSONFileName(name) {
			continue
		}
		scan.fileCount++
		log.Debugf("processing auth file %d: %s", scan.fileCount, name)
		fullPath := filepath.Join(authDir, name)
		data, errReadFile := os.ReadFile(fullPath)
		if errReadFile != nil || len(data) == 0 || !json.Valid(data) {
			if !errors.Is(errReadFile, fs.ErrNotExist) {
				previous.incomplete[fullPath] = struct{}{}
			}
			continue
		}
		scan.readable++
		normalizedPath := w.normalizeAuthPath(fullPath)
		sum := sha256.Sum256(data)
		scan.hashes[normalizedPath] = hex.EncodeToString(sum[:])
		if cacheAuthContents {
			var auth coreauth.Auth
			if errParse := json.Unmarshal(data, &auth); errParse == nil {
				scan.contents[normalizedPath] = &auth
			}
		}
		generated := synthesizer.SynthesizeAuthFile(sctx, fullPath, data)
		if len(generated) > 0 {
			scan.auths = append(scan.auths, generated...)
			if pathAuths := authSliceToMap(generated); len(pathAuths) > 0 {
				scan.authsByPath[normalizedPath] = authIDSet(pathAuths)
			}
		}
	}
	log.Debugf("auth directory scan complete - found %d .json files, %d readable", scan.fileCount, scan.readable)
	return scan
}

func BuildAPIKeyClients(cfg *config.Config) (int, int, int) {
	claudeAPIKeyCount := 0
	codexAPIKeyCount := 0
	openAICompatCount := 0

	if len(cfg.ClaudeKey) > 0 {
		claudeAPIKeyCount += len(cfg.ClaudeKey)
	}
	if len(cfg.CodexKey) > 0 {
		codexAPIKeyCount += len(cfg.CodexKey)
	}
	if len(cfg.OpenAICompatibility) > 0 {
		for _, compatConfig := range cfg.OpenAICompatibility {
			if compatConfig.Disabled {
				continue
			}
			openAICompatCount += len(compatConfig.APIKeyEntries)
		}
	}
	return claudeAPIKeyCount, codexAPIKeyCount, openAICompatCount
}

func (w *Watcher) persistConfigAsync() {
	if w == nil || w.storePersister == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := w.storePersister.PersistConfig(ctx); err != nil {
			log.Errorf("failed to persist config change: %v", err)
		}
	}()
}

func (w *Watcher) persistAuthAsync(message string, paths ...string) {
	if w == nil || w.storePersister == nil {
		return
	}
	filtered := make([]string, 0, len(paths))
	for _, p := range paths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			filtered = append(filtered, trimmed)
		}
	}
	if len(filtered) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := w.storePersister.PersistAuthFiles(ctx, message, filtered...); err != nil {
			log.Errorf("failed to persist auth changes: %v", err)
		}
	}()
}

func (w *Watcher) stopServerUpdateTimer() {
	w.serverUpdateMu.Lock()
	defer w.serverUpdateMu.Unlock()
	if w.serverUpdateTimer != nil {
		w.serverUpdateTimer.Stop()
		w.serverUpdateTimer = nil
	}
	w.serverUpdatePend = false
}

func (w *Watcher) triggerServerUpdate(cfg *config.Config) {
	if w == nil || w.reloadCallback == nil || cfg == nil {
		return
	}
	if w.stopped.Load() {
		return
	}

	now := time.Now()

	w.serverUpdateMu.Lock()
	if w.serverUpdateLast.IsZero() || now.Sub(w.serverUpdateLast) >= serverUpdateDebounce {
		w.serverUpdateLast = now
		if w.serverUpdateTimer != nil {
			w.serverUpdateTimer.Stop()
			w.serverUpdateTimer = nil
		}
		w.serverUpdatePend = false
		w.serverUpdateMu.Unlock()
		w.reloadCallback(cfg)
		return
	}

	if w.serverUpdatePend {
		w.serverUpdateMu.Unlock()
		return
	}

	delay := serverUpdateDebounce - now.Sub(w.serverUpdateLast)
	if delay < 10*time.Millisecond {
		delay = 10 * time.Millisecond
	}
	w.serverUpdatePend = true
	if w.serverUpdateTimer != nil {
		w.serverUpdateTimer.Stop()
		w.serverUpdateTimer = nil
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		if w.stopped.Load() {
			return
		}
		w.clientsMutex.RLock()
		latestCfg := w.config
		w.clientsMutex.RUnlock()

		w.serverUpdateMu.Lock()
		if w.serverUpdateTimer != timer || !w.serverUpdatePend {
			w.serverUpdateMu.Unlock()
			return
		}
		w.serverUpdateTimer = nil
		w.serverUpdatePend = false
		if latestCfg == nil || w.reloadCallback == nil || w.stopped.Load() {
			w.serverUpdateMu.Unlock()
			return
		}

		w.serverUpdateLast = time.Now()
		w.serverUpdateMu.Unlock()
		w.reloadCallback(latestCfg)
	})
	w.serverUpdateTimer = timer
	w.serverUpdateMu.Unlock()
}
