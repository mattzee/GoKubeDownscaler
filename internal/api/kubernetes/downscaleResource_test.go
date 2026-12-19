package kubernetes

import (
	"context"
	"testing"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
	"github.com/caas-team/gokubedownscaler/internal/pkg/scalable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func downscaleResource(name, group, kind string, generation int64, replicas bool) *v1alpha1.DownscaleResource {
	object := &v1alpha1.DownscaleResource{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: generation},
		Spec:       v1alpha1.DownscaleResourceSpec{Group: group, Version: "v1", Kind: kind},
	}
	if replicas {
		object.Spec.Replicas = &v1alpha1.DownscaleResourceReplicas{Path: "spec.size"}
	}

	return object
}

func newDownscaleResourceClient(t *testing.T, dryRun bool, objects ...ctrlclient.Object) (client, ctrlclient.Client) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objects...).
		WithStatusSubresource(&v1alpha1.DownscaleResource{}).
		Build()

	return client{
		clientsets:           &scalable.Clientsets{Client: fakeClient},
		dryRun:               dryRun,
		downscaleResourceLog: &downscaleResourceLog{},
	}, fakeClient
}

func validCondition(t *testing.T, reader ctrlclient.Client, name string) *metav1.Condition {
	t.Helper()

	var object v1alpha1.DownscaleResource
	require.NoError(t, reader.Get(context.Background(), ctrlclient.ObjectKey{Name: name}, &object))

	return apimeta.FindStatusCondition(object.Status.Conditions, v1alpha1.ConditionTypeValid)
}

// The registry is process-wide, so these tests don't run in parallel.
//
//nolint:paralleltest // they share the process-wide definition registry
func TestRefreshDownscaleResources(t *testing.T) {
	ctx := context.Background()
	kube, reader := newDownscaleResourceClient(t, false,
		downscaleResource("things", "example.com", "Thing", 1, true),
		downscaleResource("spares", "example.com", "Spare", 1, true),
		downscaleResource("broken", "example.com", "Broken", 1, false),
		downscaleResource("mydeployments", "apps", "Deployment", 1, true),
		downscaleResource("zthings", "example.com", "Thing", 1, true),
	)

	require.NoError(t, kube.RefreshDownscaleResources([]string{"deployments", "things", "missing"}, true, ctx))

	assert.Equal(t, []string{"spares", "things"}, scalable.RegisteredResources())
	assert.Equal(t, []string{"missing"}, scalable.UnsupportedResources([]string{"deployments", "things", "missing"}))

	things := validCondition(t, reader, "things")
	require.NotNil(t, things)
	assert.Equal(t, metav1.ConditionTrue, things.Status)
	assert.Equal(t, v1alpha1.ReasonRegistered, things.Reason)

	spares := validCondition(t, reader, "spares")
	assert.Equal(t, *things, *spares, "the status doesn't depend on this downscaler's include-resources")

	broken := validCondition(t, reader, "broken")
	assert.Equal(t, metav1.ConditionFalse, broken.Status)
	assert.Equal(t, v1alpha1.ReasonInvalidSpec, broken.Reason)

	assert.Equal(t, v1alpha1.ReasonBuiltIn, validCondition(t, reader, "mydeployments").Reason)

	duplicate := validCondition(t, reader, "zthings")
	assert.Equal(t, v1alpha1.ReasonDuplicate, duplicate.Reason, "the first DownscaleResource by name keeps the kind")
	assert.Contains(t, duplicate.Message, `"things"`)

	// a second refresh with nothing changed writes no status
	var before v1alpha1.DownscaleResource
	require.NoError(t, reader.Get(ctx, ctrlclient.ObjectKey{Name: "things"}, &before))
	require.NoError(t, kube.RefreshDownscaleResources([]string{"deployments", "things", "missing"}, true, ctx))

	var after v1alpha1.DownscaleResource
	require.NoError(t, reader.Get(ctx, ctrlclient.ObjectKey{Name: "things"}, &after))
	assert.Equal(t, before.ResourceVersion, after.ResourceVersion)
}

//nolint:paralleltest // they share the process-wide definition registry
func TestRefreshDownscaleResourcesWithoutStatus(t *testing.T) {
	ctx := context.Background()

	webhook, reader := newDownscaleResourceClient(t, false, downscaleResource("things", "example.com", "Thing", 1, true))
	require.NoError(t, webhook.RefreshDownscaleResources([]string{"things"}, false, ctx))
	assert.Equal(t, []string{"things"}, scalable.RegisteredResources())
	assert.Nil(t, validCondition(t, reader, "things"), "the webhook only reads DownscaleResources")

	dryRun, reader := newDownscaleResourceClient(t, true, downscaleResource("things", "example.com", "Thing", 1, true))
	require.NoError(t, dryRun.RefreshDownscaleResources([]string{"things"}, true, ctx))
	assert.Nil(t, validCondition(t, reader, "things"), "dry run writes no status")
}

//nolint:paralleltest // they share the process-wide definition registry
func TestRefreshDownscaleResourcesRemovesDeleted(t *testing.T) {
	ctx := context.Background()

	kube, reader := newDownscaleResourceClient(t, false, downscaleResource("things", "example.com", "Thing", 1, true))
	require.NoError(t, kube.RefreshDownscaleResources([]string{"things"}, true, ctx))
	assert.Equal(t, []string{"things"}, scalable.RegisteredResources())

	require.NoError(t, reader.Delete(ctx, downscaleResource("things", "", "", 0, false)))
	require.NoError(t, kube.RefreshDownscaleResources([]string{"things"}, true, ctx))
	assert.Empty(t, scalable.RegisteredResources(), "a deleted DownscaleResource is no longer used")
	assert.Equal(t, []string{"things"}, scalable.UnsupportedResources([]string{"things"}))
}
