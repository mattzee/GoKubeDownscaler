//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Before any test, the run puts back everything it needs, whatever an earlier
// run, a run that stopped halfway or a change by hand left behind.

// clearLeftovers removes every downscaler annotation from the test namespace
// and the services in it, unpauses Elasticsearch and wakes Postgres. Applying
// the services file afterwards puts every other setting back.
func clearLeftovers(ctx context.Context) error {
	var namespace corev1.Namespace
	if err := k8s.client.Get(ctx, ctrlclient.ObjectKey{Name: testNamespace}, &namespace); err != nil {
		return fmt.Errorf("read namespace %s: %w", testNamespace, err)
	}

	if patch := downscalerAnnotations(namespace.Annotations); len(patch) > 0 {
		progress("put back: namespace %s: %s", testNamespace, describeAnnotations(patch))

		if err := patchNamespaceAnnotations(ctx, patch); err != nil {
			return err
		}
	}

	kinds := []schema.GroupVersionKind{
		rabbitmqClusterGVK, elasticsearchGVK, redisReplicationGVK, redisSentinelGVK, cnpgClusterGVK, mongoDBCommunityGVK,
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		{Group: "apps", Version: "v1", Kind: "StatefulSet"},
	}

	for _, gvk := range kinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))

		if err := k8s.client.List(ctx, list, ctrlclient.InNamespace(testNamespace)); err != nil {
			return fmt.Errorf("list %s: %w", gvk.Kind, err)
		}

		for i := range list.Items {
			obj := &list.Items[i]
			annotations := obj.GetAnnotations()
			patch := downscalerAnnotations(annotations)

			if annotations[eckPause] == "true" {
				patch[eckPause] = "false"
			}

			if annotations[cnpgHibernation] == "on" {
				patch[cnpgHibernation] = "off"
			}

			for _, skip := range []string{redisReplicationSkip, redisSentinelSkip} {
				if annotations[skip] == "true" {
					patch[skip] = "false"
				}
			}

			if len(patch) == 0 {
				continue
			}

			body := map[string]any{"metadata": map[string]any{"annotations": patch}}
			what := describeAnnotations(patch)

			// A Deployment or StatefulSet the downscaler scaled down gets its
			// replicas back from the count it saved. Its operator will not do it:
			// ECK, for one, only rewrites a StatefulSet when its own template
			// changes, so a replica count set by anyone else stays as it is.
			if gvk.Group == "apps" {
				if replicas, err := strconv.Atoi(annotations[originalReplicas]); err == nil {
					body["spec"] = map[string]any{"replicas": replicas}
					what = fmt.Sprintf("set replicas=%d, %s", replicas, what)
				}
			}

			progress("put back: %s %s: %s", gvk.Kind, obj.GetName(), what)

			raw, err := json.Marshal(body)
			if err != nil {
				return fmt.Errorf("marshal patch: %w", err)
			}

			if err := k8s.client.Patch(ctx, obj, ctrlclient.RawPatch(types.MergePatchType, raw)); err != nil {
				return fmt.Errorf("put back %s %s: %w", gvk.Kind, obj.GetName(), err)
			}
		}
	}

	return nil
}

// downscalerAnnotations is a patch that removes every downscaler/ annotation.
func downscalerAnnotations(annotations map[string]string) map[string]any {
	patch := map[string]any{}

	for key := range annotations {
		if strings.HasPrefix(key, "downscaler/") {
			patch[key] = nil
		}
	}

	return patch
}

// downscalerResources is every resource the downscaler scales in the tests,
// as group and plural name.
var downscalerResources = []struct{ group, resource string }{
	{"apps", "deployments"},
	{"apps", "statefulsets"},
	{"rabbitmq.com", "rabbitmqclusters"},
	{"elasticsearch.k8s.elastic.co", "elasticsearches"},
	{"redis.redis.opstreelabs.in", "redisreplications"},
	{"redis.redis.opstreelabs.in", "redissentinels"},
	{"postgresql.cnpg.io", "clusters"},
	{"mongodbcommunity.mongodb.com", "mongodbcommunity"},
}

var errNoAccess = errors.New("the downscaler is missing permissions it needs")

// checkDownscalerAccess asks Kubernetes whether the downscaler's service
// account may list and update every resource it scales in the test namespace.
func checkDownscalerAccess(ctx context.Context) error {
	user := "system:serviceaccount:" + downscalerNamespace + ":" + deploymentName

	var missing []string

	for _, r := range downscalerResources {
		for _, verb := range []string{"list", "update"} {
			review, err := k8s.kube.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
				Spec: authorizationv1.SubjectAccessReviewSpec{
					User: user,
					ResourceAttributes: &authorizationv1.ResourceAttributes{
						Namespace: testNamespace, Verb: verb, Group: r.group, Resource: r.resource,
					},
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return fmt.Errorf("ask whether the downscaler may %s %s: %w", verb, r.resource, err)
			}

			if !review.Status.Allowed {
				missing = append(missing, verb+" "+r.resource)
			}
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf("%w in namespace %s: %s (reinstall the chart: run without E2E_SKIP_SETUP)",
			errNoAccess, testNamespace, strings.Join(missing, ", "))
	}

	progress("the downscaler may list and update every resource it scales in %s", testNamespace)

	return nil
}
