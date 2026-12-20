//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// exitStopped is the exit code of a run stopped with Ctrl-C or a terminate signal.
	exitStopped = 130

	// removeTimeout bounds each wait while services and their storage go.
	removeTimeout = 10 * time.Minute
)

// stopOutputCopy finishes writing the log file; TestMain sets it.
var stopOutputCopy = func() {}

// cleanUpAfterRun removes what only this run needs: the downscaler, so it
// stops scaling, then the services and their storage, which hold several GB of
// memory. cert-manager and the operators stay for the next run and for other
// tools on the cluster; E2E_TEARDOWN=1 removes those too.
func cleanUpAfterRun() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*removeTimeout)
	defer cancel()

	var errs []error

	if err := removeDownscaler(ctx); err != nil {
		progress("could not remove the downscaler: %v", err)
		errs = append(errs, err)
	}

	if err := removeServices(ctx, active.namespaceFile); err != nil {
		progress("could not remove the services: %v", err)
		errs = append(errs, fmt.Errorf("remove the services: %w", err))
	}

	return errors.Join(errs...)
}

// removeDownscaler uninstalls the suite's downscaler release, and removes its
// namespace when the suite created it. A release or namespace someone else
// installed stays, also when setup stopped before installing anything.
func removeDownscaler(ctx context.Context) error {
	owner, err := downscalerRelease()
	if err != nil {
		return err
	}

	if owner == suiteRelease {
		progress("removing the downscaler, so it stops scaling services after the run")

		if err := helm("uninstall", release, "-n", downscalerNamespace, "--wait", "--timeout=2m"); err != nil {
			return fmt.Errorf("uninstall %s: %w", release, err)
		}
	}

	ours, err := createdBySuite(ctx, downscalerNamespace)
	if err != nil || !ours {
		return err
	}

	err = k8s.kube.CoreV1().Namespaces().Delete(ctx, downscalerNamespace, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("remove the %s namespace: %w", downscalerNamespace, err)
	}

	return waitForNamespaceGone(ctx, downscalerNamespace)
}

// removeServices deletes the services in a profile's file, then their storage,
// and waits until both are gone. The test namespace stays: it is empty
// afterwards, and keeping it avoids racing the next run's setup.
func removeServices(ctx context.Context, profileFile string) error {
	if !servicesPresent(ctx) {
		return nil
	}

	progress("removing the services and their storage in %s", testNamespace)

	if err := deleteProfileObjects(ctx, profileFile); err != nil {
		return err
	}

	// Storage can only go once no pod uses it.
	if err := waitUntilNone(ctx, "pods", func(ctx context.Context) (int, error) {
		pods, err := k8s.kube.CoreV1().Pods(testNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return 0, err
		}

		return len(pods.Items), nil
	}); err != nil {
		return err
	}

	err := k8s.client.DeleteAllOf(ctx, &corev1.PersistentVolumeClaim{}, ctrlclient.InNamespace(testNamespace))
	if err != nil {
		return fmt.Errorf("delete the storage in %s: %w", testNamespace, err)
	}

	if err := waitUntilNone(ctx, "storage claims", func(ctx context.Context) (int, error) {
		claims, err := k8s.kube.CoreV1().PersistentVolumeClaims(testNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return 0, err
		}

		return len(claims.Items), nil
	}); err != nil {
		return err
	}

	progress("services and storage in %s removed", testNamespace)

	return nil
}

// deleteProfileObjects deletes every object in a profile's services file.
func deleteProfileObjects(ctx context.Context, profileFile string) error {
	path := filepath.Join(repoRoot, "test", "e2e", "testdata", profileFile)

	manifests, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	objects, err := decodeManifests(manifests)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	for _, object := range objects {
		if object.GetNamespace() == "" {
			object.SetNamespace(testNamespace)
		}

		err := k8s.client.Delete(ctx, object, ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground))
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete %s %s: %w", object.GetKind(), object.GetName(), err)
		}
	}

	return nil
}

// servicesPresent says whether the test namespace has any pods or storage left.
func servicesPresent(ctx context.Context) bool {
	pods, err := k8s.kube.CoreV1().Pods(testNamespace).List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil || len(pods.Items) > 0 {
		return true
	}

	claims, err := k8s.kube.CoreV1().PersistentVolumeClaims(testNamespace).List(ctx, metav1.ListOptions{Limit: 1})

	return err != nil || len(claims.Items) > 0
}

// waitUntilNone waits until count reports nothing left in the test namespace.
func waitUntilNone(ctx context.Context, what string, count func(context.Context) (int, error)) error {
	left := 0

	err := wait.PollUntilContextTimeout(ctx, pollInterval, removeTimeout, true, func(ctx context.Context) (bool, error) {
		var err error

		left, err = count(ctx)
		if err != nil {
			return false, err
		}

		return left == 0, nil
	})
	if err != nil {
		if wait.Interrupted(err) {
			return fmt.Errorf("%d %s still in %s after %s: %w", left, what, testNamespace, removeTimeout, errNotReady)
		}

		return fmt.Errorf("list %s in %s: %w", what, testNamespace, err)
	}

	return nil
}

// cleanUpOnStop runs cleanUpAfterRun when the run is stopped with Ctrl-C or a
// terminate signal. A hard kill can't be caught, so the next run's setup still
// copes with whatever is left. The returned func stops watching.
func cleanUpOnStop() func() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	done := make(chan struct{})

	go func() {
		select {
		case sig := <-signals:
			progress("stopped (%s); cleaning up before exiting", sig)

			if err := cleanUpAfterRun(); err != nil {
				fmt.Fprintln(os.Stderr, "e2e cleanup:", err)
			}

			progress("finished with exit code %d", exitStopped)
			stopOutputCopy()
			os.Exit(exitStopped)
		case <-done:
		}
	}()

	return func() {
		signal.Stop(signals)
		close(done)
	}
}
