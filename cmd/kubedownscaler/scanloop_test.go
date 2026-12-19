package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caas-team/gokubedownscaler/internal/pkg/health"
	"github.com/caas-team/gokubedownscaler/internal/pkg/metrics"
	"github.com/caas-team/gokubedownscaler/internal/pkg/scalable"
	"github.com/caas-team/gokubedownscaler/internal/pkg/values"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var errForbidden = errors.New(`deployments.apps is forbidden: cannot list resource "deployments" in the namespace "gone"`)

// scanLoopClient is a MockClient that can also list workloads and namespace scopes.
type scanLoopClient struct {
	MockClient

	listCalls atomic.Int32
}

func (m *scanLoopClient) GetWorkloads(namespaces, resourceTypes []string, ctx context.Context) ([]scalable.Workload, error) {
	m.listCalls.Add(1)

	args := m.Called(namespaces, resourceTypes, ctx)

	return args.Get(0).([]scalable.Workload), args.Error(1)
}

func (m *scanLoopClient) GetNamespacesScopes(
	workloads []scalable.Workload,
	ctx context.Context,
) (map[string]*values.NamespaceScope, []error) {
	args := m.Called(workloads, ctx)
	return args.Get(0).(map[string]*values.NamespaceScope), nil
}

func scanLoopConfig(once bool) *runtimeConfiguration {
	config := getDefaultConfig()
	config.Once = once
	config.Interval = 10 * time.Millisecond

	return config
}

// A failed scan cycle, such as RBAC denying the list after a constrained
// namespace was deleted, must not end the scan loop: the next cycle is tried
// at the next interval, and the loop carries on once the cause clears.
func TestStartScanning_RetriesAfterFailedCycle(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mockClient := new(scanLoopClient)
	mockClient.On("GetWorkloads", mock.Anything, mock.Anything, mock.Anything).
		Return([]scalable.Workload(nil), errForbidden).Twice()
	mockClient.On("GetWorkloads", mock.Anything, mock.Anything, mock.Anything).
		Return([]scalable.Workload{}, nil)
	mockClient.On("GetNamespacesScopes", mock.Anything, mock.Anything).
		Return(map[string]*values.NamespaceScope{}, nil)

	tracker := health.NewTracker(time.Minute)
	done := make(chan error, 1)

	go func() {
		done <- startScanning(mockClient, ctx, values.NewScope(), values.NewScope(), values.NewScope(),
			scanLoopConfig(false), metrics.NewMetrics(false), tracker)
	}()

	require.Eventually(t, func() bool { return tracker.Ready() == nil && mockClient.listCalls.Load() >= 3 },
		5*time.Second, 5*time.Millisecond, "the loop did not complete a cycle after the failed ones")

	cancel()
	require.NoError(t, <-done)
}

// With --once there is no next cycle to retry in, so the error is returned.
func TestStartScanning_OnceReturnsCycleError(t *testing.T) {
	t.Parallel()

	mockClient := new(scanLoopClient)
	mockClient.On("GetWorkloads", mock.Anything, mock.Anything, mock.Anything).
		Return([]scalable.Workload(nil), errForbidden)

	err := startScanning(mockClient, t.Context(), values.NewScope(), values.NewScope(), values.NewScope(),
		scanLoopConfig(true), metrics.NewMetrics(false), health.NewTracker(time.Minute))
	require.ErrorIs(t, err, errForbidden)
	mockClient.AssertNumberOfCalls(t, "GetWorkloads", 1)
}
