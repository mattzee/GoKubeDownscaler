package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

var errNotListening = errors.New("not listening")

func TestWebhookReadiness(t *testing.T) {
	t.Parallel()

	readiness := &webhookReadiness{}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/readyz", http.NoBody)
	require.NoError(t, err)

	require.ErrorIs(t, readiness.check(req), errWebhookNotStarted, "not ready before the server is set")

	readiness.set(healthz.Checker(func(*http.Request) error { return errNotListening }))
	require.ErrorIs(t, readiness.check(req), errNotListening, "passes on the server's own result")

	readiness.set(healthz.Ping)
	require.NoError(t, readiness.check(req))
}

func TestCertsMounted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.False(t, certsMounted(dir), "empty dir")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), []byte("crt"), 0o600))
	require.False(t, certsMounted(dir), "key missing")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), []byte{}, 0o600))
	require.False(t, certsMounted(dir), "key empty")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), []byte("key"), 0o600))
	require.True(t, certsMounted(dir))
}

func TestWaitForCerts(t *testing.T) {
	t.Parallel()

	t.Run("returns when the rotator is ready", func(t *testing.T) {
		t.Parallel()

		ready := make(chan struct{})
		close(ready)
		waitWithTimeout(t, func() { waitForCerts(context.Background(), ready, t.TempDir()) })
	})

	t.Run("returns when the certs are already mounted", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), []byte("crt"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), []byte("key"), 0o600))
		waitWithTimeout(t, func() { waitForCerts(context.Background(), make(chan struct{}), dir) })
	})

	t.Run("returns when the context ends", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		waitWithTimeout(t, func() { waitForCerts(ctx, make(chan struct{}), t.TempDir()) })
	})
}

func waitWithTimeout(t *testing.T, wait func()) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return in time")
	}
}
