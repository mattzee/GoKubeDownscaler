//go:build e2e

package e2e

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// These helpers make the output say what the suite asked the cluster to do,
// whether the cluster did it, and the error when it did not, so a run can be
// followed without a cluster browser open.

// doAction asks the cluster for a change and reports the outcome. A failed
// change stops the test, since every check after it would be meaningless.
func doAction(t *testing.T, what string, change func() error) {
	t.Helper()

	if err := change(); err != nil {
		t.Logf("do:   %s\n      FAILED: %v", what, err)
		t.Fatalf("the cluster refused a change: %s: %v", what, err)
	}

	t.Logf("do:   %s\n      done", what)
}

// Secrets read during the run, masked wherever a command is printed.
var (
	secretsMu sync.Mutex
	secrets   []string
)

func rememberSecret(value string) {
	if value == "" {
		return
	}

	secretsMu.Lock()
	defer secretsMu.Unlock()

	secrets = append(secrets, value)
}

func maskSecrets(s string) string {
	secretsMu.Lock()
	defer secretsMu.Unlock()

	for _, secret := range secrets {
		s = strings.ReplaceAll(s, secret, "***")
	}

	return s
}

// execLogKey carries a test in a context, so podExec reports the commands of
// the calls that should be shown and stays quiet while a check is polled.
type execLogKey struct{}

func withExecLog(ctx context.Context, t *testing.T) context.Context {
	return context.WithValue(ctx, execLogKey{}, t)
}

// logExec reports a command run inside a pod: what ran, where, and either
// what it answered or why it failed.
func logExec(ctx context.Context, pod string, command []string, out string, err error) {
	t, ok := ctx.Value(execLogKey{}).(*testing.T)
	if !ok {
		return
	}

	t.Helper()

	ran := maskSecrets(strings.Join(command, " "))

	if err != nil {
		t.Logf("      ran in pod %s: %s\n      FAILED: %s", pod, ran, shorten(maskSecrets(err.Error())))
		return
	}

	t.Logf("      ran in pod %s: %s\n      answered: %s", pod, ran, shorten(maskSecrets(strings.TrimSpace(out))))
}

func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		return s[:300] + "…"
	}

	if s == "" {
		return "(nothing)"
	}

	return s
}
