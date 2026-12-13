package auth

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v7/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v7/sdk/cliproxy/executor"
)

type authFileConcurrencyTestExecutor struct {
	schedulerTestExecutor
	stream func(context.Context, *Auth) *cliproxyexecutor.StreamResult
}

func (e authFileConcurrencyTestExecutor) Execute(_ context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{Payload: []byte(auth.ID)}, nil
}

func (e authFileConcurrencyTestExecutor) ExecuteStream(ctx context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return e.stream(ctx, auth), nil
}

func registerFileConcurrencyAuth(t *testing.T, m *Manager, id, model, path string) {
	t.Helper()
	registerSchedulerModels(t, "test", model, id)
	if _, err := m.Register(context.Background(), &Auth{ID: id, Provider: "test", Attributes: map[string]string{"path": path}}); err != nil {
		t.Fatal(err)
	}
}

func requireFileConcurrencyBusy(t *testing.T, err error) {
	t.Helper()
	var authErr *Error
	if !errors.As(err, &authErr) || authErr.Code != "auth_file_concurrency_exceeded" || authErr.StatusCode() != http.StatusTooManyRequests {
		t.Fatalf("got %v, want auth file concurrency error with HTTP 429", err)
	}
}

func TestAuthFileConcurrencySharesLimitAndTriesAnotherFile(t *testing.T) {
	const model = "file-concurrency-routing"
	const primary = "concurrency-a::project1"
	const sibling = "concurrency-a::project2"
	const backup = "concurrency-z"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	primaryChunks := make(chan cliproxyexecutor.StreamChunk, 1)
	backupChunks := make(chan cliproxyexecutor.StreamChunk, 1)
	var closePrimary, closeBackup sync.Once
	defer closePrimary.Do(func() { close(primaryChunks) })
	defer closeBackup.Do(func() { close(backupChunks) })
	m := NewManager(nil, &FillFirstSelector{}, nil)
	m.RegisterExecutor(authFileConcurrencyTestExecutor{stream: func(_ context.Context, auth *Auth) *cliproxyexecutor.StreamResult {
		chunks := primaryChunks
		if auth.ID == backup {
			chunks = backupChunks
		}
		chunks <- cliproxyexecutor.StreamChunk{Payload: []byte(auth.ID)}
		return &cliproxyexecutor.StreamResult{Chunks: chunks}
	}})
	dir := t.TempDir()
	primaryPath := filepath.Join(dir, "primary.json")
	registerFileConcurrencyAuth(t, m, primary, model, primaryPath)
	registerFileConcurrencyAuth(t, m, sibling, model, primaryPath)
	registerFileConcurrencyAuth(t, m, backup, model, filepath.Join(dir, "backup.json"))
	req := cliproxyexecutor.Request{Model: model}
	providers := []string{"test"}

	primaryStream, err := m.ExecuteStream(ctx, providers, req, withPinnedAuthMetadata(cliproxyexecutor.Options{}, primary))
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.ExecuteCount(ctx, providers, req, withPinnedAuthMetadata(cliproxyexecutor.Options{}, sibling))
	requireFileConcurrencyBusy(t, err)
	resp, err := m.Execute(ctx, providers, req, cliproxyexecutor.Options{})
	if err != nil || string(resp.Payload) != backup {
		t.Fatalf("eligible backup response = %q, %v", resp.Payload, err)
	}
	backupStream, err := m.ExecuteStream(ctx, providers, req, withPinnedAuthMetadata(cliproxyexecutor.Options{}, backup))
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Execute(ctx, providers, req, cliproxyexecutor.Options{})
	requireFileConcurrencyBusy(t, err)

	closePrimary.Do(func() { close(primaryChunks) })
	for range primaryStream.Chunks {
	}
	resp, err = m.Execute(ctx, providers, req, withPinnedAuthMetadata(cliproxyexecutor.Options{}, sibling))
	if err != nil || string(resp.Payload) != sibling {
		t.Fatalf("response after releasing primary file = %q, %v", resp.Payload, err)
	}
	closeBackup.Do(func() { close(backupChunks) })
	for range backupStream.Chunks {
	}
}

func TestAuthFileConcurrencyHoldsSlotUntilCanceledStreamCloses(t *testing.T) {
	for _, mode := range []string{"wrapped", "direct", "bootstrap"} {
		t.Run(mode, func(t *testing.T) {
			const id = "concurrency-cancel"
			const model = "file-concurrency-cancel"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			streamCtx, cancelStream := context.WithCancel(ctx)
			defer cancelStream()
			upstreamCtx := make(chan context.Context, 1)
			chunks := make(chan cliproxyexecutor.StreamChunk, 1)
			var closeChunks sync.Once
			defer closeChunks.Do(func() { close(chunks) })
			if mode != "bootstrap" {
				chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("first")}
			}
			m := NewManager(nil, nil, nil)
			m.RegisterExecutor(authFileConcurrencyTestExecutor{stream: func(ctx context.Context, _ *Auth) *cliproxyexecutor.StreamResult {
				upstreamCtx <- ctx
				return &cliproxyexecutor.StreamResult{Chunks: chunks}
			}})
			registerFileConcurrencyAuth(t, m, id, model, filepath.Join(t.TempDir(), "auth.json"))
			providers := []string{"test"}
			req := cliproxyexecutor.Request{Model: model}
			opts := cliproxyexecutor.Options{DirectStream: mode == "direct"}
			if mode == "bootstrap" {
				result := make(chan error, 1)
				go func() {
					_, err := m.ExecuteStream(streamCtx, providers, req, opts)
					result <- err
				}()
				select {
				case <-upstreamCtx:
				case <-ctx.Done():
					t.Fatal("stream failed to start")
				}
				cancelStream()
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("bootstrap result = %v, want context cancellation", err)
					}
				case <-ctx.Done():
					t.Fatal("bootstrap did not return after cancellation")
				}
			} else {
				stream, err := m.ExecuteStream(streamCtx, providers, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				if opts.DirectStream {
					stream.Finalize(false)
				} else {
					cancelStream()
				}
				providerCtx := <-upstreamCtx
				select {
				case <-providerCtx.Done():
				case <-ctx.Done():
					t.Fatal("upstream context was not canceled")
				}
			}

			_, err := m.Execute(ctx, providers, req, cliproxyexecutor.Options{})
			requireFileConcurrencyBusy(t, err)
			closeChunks.Do(func() { close(chunks) })
			for ctx.Err() == nil {
				if _, err := m.Execute(ctx, providers, req, cliproxyexecutor.Options{}); err == nil {
					return
				} else {
					requireFileConcurrencyBusy(t, err)
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("file slot was not released after the upstream closed")
		})
	}
}

func TestAuthFileConcurrencyConfiguredLimit(t *testing.T) {
	const model = "file-concurrency-configured"
	const id = "concurrency-configured"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{AuthFileMaxConcurrency: 2})
	upstream := make(chan chan cliproxyexecutor.StreamChunk, 2)
	m.RegisterExecutor(authFileConcurrencyTestExecutor{stream: func(_ context.Context, _ *Auth) *cliproxyexecutor.StreamResult {
		chunks := make(chan cliproxyexecutor.StreamChunk, 1)
		chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("first")}
		upstream <- chunks
		return &cliproxyexecutor.StreamResult{Chunks: chunks}
	}})
	registerFileConcurrencyAuth(t, m, id, model, filepath.Join(t.TempDir(), "auth.json"))
	providers := []string{"test"}
	req := cliproxyexecutor.Request{Model: model}
	for range 2 {
		if _, err := m.ExecuteStream(ctx, providers, req, cliproxyexecutor.Options{}); err != nil {
			t.Fatal(err)
		}
		chunks := <-upstream
		defer close(chunks)
	}
	_, err := m.Execute(ctx, providers, req, cliproxyexecutor.Options{})
	requireFileConcurrencyBusy(t, err)
}
