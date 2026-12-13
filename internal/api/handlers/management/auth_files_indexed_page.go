package management

import (
	"os"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/auth"
)

type authFilePageCandidate struct {
	auth *coreauth.Auth
	key  authFileListSortEntry
}

// listUniqueAuthFilesPage selects a page from typed summaries before building
// card payloads. Duplicate-name merging and subscription-dependent ordering
// retain the general path, which needs enriched entries to choose a page.
func (h *Handler) listUniqueAuthFilesPage(c *gin.Context, manager *coreauth.Manager, mode codexSubscriptionListMode, q authFilesListQuery, summaries []*coreauth.Auth) bool {
	if q.PremiumOnly || (q.ProblemOnly && q.Type != "") {
		return false
	}
	switch q.Sort {
	case "subscription_expiry", "subscription-expiry", "subscription":
		return false
	}
	seen := make(map[string]struct{}, len(summaries))
	for _, auth := range summaries {
		if auth == nil {
			continue
		}
		name := strings.TrimSpace(auth.FileName)
		if name == "" {
			name = auth.ID
		}
		key := authFileListKey(name)
		if _, duplicate := seen[key]; duplicate {
			return false
		}
		seen[key] = struct{}{}
	}

	opts := authFileEntryBuildOptions{Summary: q.Summary}
	if !q.Summary {
		opts.AuthDir = h.authDirSnapshot()
		if opts.AuthDir != "" {
			if root, err := os.OpenRoot(opts.AuthDir); err == nil {
				opts.AuthRoot = root
				defer func() { _ = root.Close() }()
			}
		}
		opts.StatCache = make(map[string]authFileStatResult)
	}
	counts := map[string]int{"all": 0}
	countQuery := q
	countQuery.Type = ""
	candidates := make([]authFilePageCandidate, 0, len(summaries))
	for index, auth := range summaries {
		if index%64 == 0 && c.Request.Context().Err() != nil {
			return true
		}
		if !authFileMatchesListPreQuery(auth, countQuery) {
			continue
		}
		path := strings.TrimSpace(authAttribute(auth, "path"))
		if path == "" && !isRuntimeOnlyAuth(auth) {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(auth.Provider))
		counts["all"]++
		if provider != "" {
			counts[provider]++
		}
		if q.Type != "" && provider != q.Type {
			continue
		}
		if !q.Summary && path != "" {
			if _, err := statAuthFileEntryPath(path, opts); os.IsNotExist(err) && !isRuntimeOnlyAuth(auth) {
				removed := auth.IsDisabled() || strings.EqualFold(strings.TrimSpace(auth.StatusMessage), "removed via management api")
				if h.isManagedAuthFilePath(path) || removed {
					continue
				}
			}
		}
		name := strings.TrimSpace(auth.FileName)
		if name == "" {
			name = auth.ID
		}
		key := authFileListSortEntry{disabled: auth.IsDisabled(), name: strings.ToLower(name), provider: provider}
		if q.Sort == "priority" {
			if raw := strings.TrimSpace(authAttribute(auth, "priority")); raw != "" {
				key.priority = intFromAny(raw)
			} else {
				switch value := auth.Metadata["priority"].(type) {
				case float64, int, string:
					key.priority = intFromAny(value)
				}
			}
		}
		candidates = append(candidates, authFilePageCandidate{auth: auth, key: key})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return compareAuthFileListSortEntries(candidates[i].key, candidates[j].key, q.Sort) < 0
	})
	total := len(candidates)
	q = clampAuthFilesListPage(q, total)
	start := min(q.offset(), total)
	end := min(start+q.PageSize, total)
	page := candidates[start:end]
	ids := make([]string, 0, len(page))
	for _, candidate := range page {
		ids = append(ids, candidate.auth.ID)
	}
	var pageAuths []*coreauth.Auth
	if !q.Summary {
		pageAuths = manager.ListByIDs(ids)
	} else if q.IncludeRecentRequests || q.PageRecentRequests {
		pageAuths = manager.ListManagementSummaryByIDs(ids)
	} else {
		for _, candidate := range page {
			pageAuths = append(pageAuths, candidate.auth)
		}
	}
	byID := make(map[string]*coreauth.Auth, len(pageAuths))
	for _, auth := range pageAuths {
		byID[auth.ID] = auth
	}
	opts.SkipRecentRequests = !(q.IncludeRecentRequests || (q.Summary && q.PageRecentRequests))
	opts.RecentRequestSnapshotter = coreauth.NewRecentRequestSnapshotter(time.Now())
	entryMode := mode
	if mode == codexSubscriptionListRefresh {
		entryMode = codexSubscriptionListCache
	}
	entries := make([]gin.H, 0, len(page))
	for _, candidate := range page {
		auth := byID[candidate.auth.ID]
		if auth == nil {
			continue
		}
		auth = h.enrichCodexSubscriptionInfo(c.Request.Context(), auth, entryMode)
		if entry := h.buildAuthFileEntryWithOptions(auth, opts); entry != nil && authFileEntryMatchesListQuery(entry, q) {
			entries = append(entries, entry)
		}
	}
	if mode == codexSubscriptionListRefresh {
		entries = h.refreshAuthFileEntryPageFromManager(c.Request.Context(), entries, pageAuths, opts)
	}
	q.PageRecentRequestsApplied = q.PageRecentRequests
	writeAuthFilesJSON(c, 200, authFilesListPayload(entries, total, q, counts))
	return true
}
