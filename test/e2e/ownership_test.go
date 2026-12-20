//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// createdByLabel marks a namespace this suite created. Cleanup and teardown
// only remove namespaces, and the releases in them, that carry it, so a
// downscaler, cert-manager or operator someone installed themselves is left
// alone.
const createdByLabel = "e2e.downscaler/created-by"

// namespaceExists says whether a namespace is there and not being deleted.
func namespaceExists(ctx context.Context, name string) (bool, error) {
	namespace, err := k8s.kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("look up namespace %s: %w", name, err)
	}

	return namespace.DeletionTimestamp == nil, nil
}

// markCreated labels a namespace as created by this suite, when it wasn't
// there before the step that created it.
func markCreated(ctx context.Context, name string, existedBefore bool) error {
	if existedBefore {
		return nil
	}

	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:"e2e"}}}`, createdByLabel)

	_, err := k8s.kube.CoreV1().Namespaces().Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("mark namespace %s as created by the e2e suite: %w", name, err)
	}

	return nil
}

// createdBySuite says whether a namespace carries the suite's label. A missing
// namespace is not the suite's to remove.
func createdBySuite(ctx context.Context, name string) (bool, error) {
	namespace, err := k8s.kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("look up namespace %s: %w", name, err)
	}

	return namespace.Labels[createdByLabel] != "", nil
}

// releaseOwner says who installed the downscaler release in the cluster.
type releaseOwner int

const (
	noRelease releaseOwner = iota
	suiteRelease
	otherRelease
)

// errNotSuites is returned when the downscaler release belongs to someone else.
var errNotSuites = errors.New("wasn't installed by the e2e suite")

// downscalerRelease says whether there is a downscaler release and whether this
// suite installed it: the suite always limits it to the test namespace.
func downscalerRelease() (releaseOwner, error) {
	if _, err := helmOutput("status", release, "-n", downscalerNamespace); err != nil {
		return noRelease, nil //nolint:nilerr // no release to look at
	}

	out, err := helmOutput("get", "values", release, "-n", downscalerNamespace, "-o", "json")
	if err != nil {
		return otherRelease, fmt.Errorf("read the values of release %s: %w", release, err)
	}

	var values struct {
		ConstrainedNamespaces []string `json:"constrainedNamespaces"`
	}

	if err := json.Unmarshal(out, &values); err != nil {
		return otherRelease, fmt.Errorf("read the values of release %s: %w", release, err)
	}

	if slices.Equal(values.ConstrainedNamespaces, []string{testNamespace}) {
		return suiteRelease, nil
	}

	return otherRelease, nil
}
