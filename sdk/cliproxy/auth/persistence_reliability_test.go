package auth

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersistenceFlushesDuringContinuousResults(t *testing.T) {
	store := &countingStore{}
	m := NewManager(store, nil, nil)
	t.Cleanup(m.stopPersistLoop)
	ctx := context.Background()
	_, err := m.Register(WithSkipPersist(ctx), &Auth{ID: "continuous", Provider: "gemini", Metadata: map[string]any{"type": "gemini"}})
	if err != nil {
		t.Fatal(err)
	}
	// Results continue throughout the assertion window. A trailing-edge debounce
	// can only flush after this producer stops and therefore fails this test.
	producerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-producerCtx.Done():
				return
			case <-ticker.C:
				m.MarkResult(ctx, Result{AuthID: "continuous", Model: "gemini-test", Success: true})
			}
		}
	}()
	defer func() { stop(); <-done }()
	deadline := time.NewTimer(3 * persistDebounceWindow)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("continuous results starved persistence")
		case <-poll.C:
			if store.saveCount.Load() > 0 {
				return
			}
		}
	}
}

type retryPersistenceStore struct {
	countingStore
	fail atomic.Bool
}

func (s *retryPersistenceStore) Save(ctx context.Context, a *Auth) (string, error) {
	s.saveCount.Add(1)
	if s.fail.Load() {
		return "", errors.New("temporary persistence failure")
	}
	return "", nil
}

func TestPersistenceFailureRetriesWithoutNewResult(t *testing.T) {
	store := &retryPersistenceStore{}
	store.fail.Store(true)
	m := NewManager(store, nil, nil)
	t.Cleanup(m.stopPersistLoop)
	_, err := m.Register(WithSkipPersist(context.Background()), &Auth{ID: "retry", Provider: "gemini", Metadata: map[string]any{"type": "gemini"}})
	if err != nil {
		t.Fatal(err)
	}
	// Inject a pending batch without a producer; flushing a failed batch must
	// retain it and wake the worker, rather than relying on a later request.
	m.persistMu.Lock()
	m.persistIDs = map[string]struct{}{"retry": {}}
	m.startPersistLoopLocked()
	m.persistMu.Unlock()
	if !m.flushPersistQueue() {
		t.Fatal("failed write was not reported")
	}
	m.persistMu.Lock()
	_, retained := m.persistIDs["retry"]
	m.persistMu.Unlock()
	if !retained {
		t.Fatal("failed write was discarded")
	}
	store.fail.Store(false)
	deadline := time.Now().Add(3 * persistDebounceWindow)
	for time.Now().Before(deadline) {
		if store.saveCount.Load() >= 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no automatic retry after store recovered")
}

func TestRegisterDoesNotRevivePersistedCooldownAfterRecovery(t *testing.T) {
	ctx := context.Background()
	m := NewManager(nil, nil, nil)
	_, err := m.Register(ctx, &Auth{ID: "recovery", Provider: "gemini", Status: StatusActive})
	if err != nil {
		t.Fatal(err)
	}
	m.MarkResult(m.withExecutionSeq(ctx), Result{AuthID: "recovery", Model: "gemini-test", Error: &Error{HTTPStatus: 429, Message: "quota"}})
	stale := m.auths["recovery"].RuntimeStateSnapshot()
	m.runtimeStates = map[string]AuthRuntimeState{"recovery": stale}
	m.MarkResult(m.withExecutionSeq(ctx), Result{AuthID: "recovery", Model: "gemini-test", Success: true})
	_, err = m.Register(ctx, &Auth{ID: "recovery", Provider: "gemini", Status: StatusActive, Metadata: map[string]any{runtimeStateMetadataKey: stale}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := m.GetByID("recovery")
	if got.Unavailable || got.Quota.Exceeded || got.NextRetryAfter.After(time.Now()) {
		t.Fatalf("auth cooldown revived: %+v", got)
	}
	if state := got.ModelStates["gemini-test"]; state != nil && (state.Unavailable || state.Quota.Exceeded || state.NextRetryAfter.After(time.Now())) {
		t.Fatalf("model cooldown revived: %+v", state)
	}
}
