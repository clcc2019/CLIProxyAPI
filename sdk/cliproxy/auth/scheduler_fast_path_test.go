package auth

import (
	"context"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

func TestSchedulerIdleFastPathInvalidatesWhenQuotaArrives(t *testing.T) {
	scheduler := newSchedulerForTest(&RoundRobinSelector{},
		&Auth{ID: "auth-a", Provider: "codex", Status: StatusActive},
		&Auth{ID: "auth-b", Provider: "codex", Status: StatusActive},
	)
	ctx := context.Background()
	// Build the model shard with no quota snapshots and put the cursor at a.
	for range 2 {
		if _, err := scheduler.pickSingle(ctx, "codex", "", cliproxyexecutor.Options{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	scheduler.upsertAuth(schedulerCodexQuotaAuth("auth-a", time.Now(), 100, time.Hour, nil))
	picked, err := scheduler.pickSingle(ctx, "codex", "", cliproxyexecutor.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if picked.ID != "auth-b" {
		t.Fatalf("quota update did not invalidate idle fast path: picked %q", picked.ID)
	}
	// Removing the snapshot restores ordinary round robin without losing cursor.
	scheduler.upsertAuth(&Auth{ID: "auth-a", Provider: "codex", Status: StatusActive})
	picked, err = scheduler.pickSingle(ctx, "codex", "", cliproxyexecutor.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if picked.ID != "auth-a" {
		t.Fatalf("round robin did not resume: picked %q", picked.ID)
	}
}

func TestSchedulerIdleFastPathRespectsLoadAndFilters(t *testing.T) {
	entries := []*scheduledAuth{
		{auth: &Auth{ID: "a", Provider: "gemini"}},
		{auth: &Auth{ID: "b", Provider: "gemini"}},
		{auth: &Auth{ID: "c", Provider: "gemini"}},
	}
	view := buildReadyView(entries)
	load := func(id string) int64 {
		if id == "a" {
			return 2
		}
		return 0
	}
	filter := authFilter{hasTried: true, tried: map[string]struct{}{"b": {}}}
	if got := view.pickRoundRobinWithLoad(filter, load); got == nil || got.auth.ID != "c" {
		t.Fatalf("wrong filtered pick: %+v", got)
	}
	if got := view.pickRoundRobinAtWithLoad(0, filter, load); got == nil || got.auth.ID != "c" {
		t.Fatalf("wrong offset pick: %+v", got)
	}
}
