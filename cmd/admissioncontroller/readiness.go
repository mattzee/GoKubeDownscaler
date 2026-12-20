package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

const certPollInterval = 2 * time.Second

var errWebhookNotStarted = errors.New("webhook server has not started yet")

// webhookReadiness reports ready only once the webhook server serves TLS.
// The health server starts before the certificates are loaded, so a plain ping would mark the pod
// ready while it still can't answer admission requests.
type webhookReadiness struct {
	checker atomic.Pointer[healthz.Checker]
}

// set hands over the webhook server's started checker once the server is registered.
func (w *webhookReadiness) set(checker healthz.Checker) {
	w.checker.Store(&checker)
}

// check is the readyz check. It fails until set was called and the webhook server is listening.
func (w *webhookReadiness) check(req *http.Request) error {
	checker := w.checker.Load()
	if checker == nil {
		return errWebhookNotStarted
	}

	return (*checker)(req)
}

// waitForCerts blocks until the certificates can be served.
// The cert rotation leader closes ready once it has written the certificate and injected the CA bundle.
// The other replicas never run the rotator, so they wait until the kubelet has mounted the certificate instead.
func waitForCerts(ctx context.Context, ready <-chan struct{}, dir string) {
	ticker := time.NewTicker(certPollInterval)
	defer ticker.Stop()

	for {
		if certsMounted(dir) {
			slog.Info("TLS certs are mounted", "dir", dir)
			return
		}

		select {
		case <-ready:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// certsMounted reports whether a non-empty certificate and key exist in dir.
func certsMounted(dir string) bool {
	for _, name := range []string{"tls.crt", "tls.key"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() == 0 {
			return false
		}
	}

	return true
}
