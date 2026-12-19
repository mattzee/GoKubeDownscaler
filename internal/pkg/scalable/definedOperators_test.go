package scalable

import (
	"context"
	"testing"

	"github.com/caas-team/gokubedownscaler/internal/pkg/values"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	mebibyte = 1024 * 1024
	gibibyte = 1024 * mebibyte

	eckClusterLabel = "elasticsearch.k8s.elastic.co/cluster-name"
)

// operatorCase drives one operator through a full downscale and upscale on the
// chart's example definition. Every fixture's custom resource is named "test".
type operatorCase struct {
	name     string
	resource string
	obj      func() *unstructured.Unstructured
	down     values.Replicas
	// value reads the field or annotation the definition drives.
	value func(*unstructured.Unstructured) any
	// wantParked is value after ScaleDown; wantDownUpdate is false when ScaleDown must be a no-op.
	wantParked     any
	wantDownUpdate bool
	wantFrom       values.Replicas
	wantTo         values.Replicas
	wantCPU        float64
	wantMemory     float64
	// wantOriginal is the downscaler/original-replicas annotation after ScaleDown ("" for none).
	wantOriginal string
	// wantWoken is value after ScaleUp.
	wantWoken any
	// wantChildren are the children scaled with the workload; listing any makes
	// MustScaleChildren true, so they are scaled whatever the scale-children setting.
	wantChildren []string
}

func specInt(path ...string) func(*unstructured.Unstructured) any {
	return func(obj *unstructured.Unstructured) any {
		val, _, _ := unstructured.NestedInt64(obj.Object, append([]string{"spec"}, path...)...)
		return val
	}
}

func annotation(key string) func(*unstructured.Unstructured) any {
	return func(obj *unstructured.Unstructured) any {
		return obj.GetAnnotations()[key]
	}
}

func rabbitFixture() *unstructured.Unstructured {
	return newFixture("rabbitmq.com/v1beta1", "RabbitmqCluster", nil,
		map[string]any{"replicas": int64(3), "resources": requests("500m", "1Gi")})
}

func elasticFixture() *unstructured.Unstructured {
	return newFixture("elasticsearch.k8s.elastic.co/v1", "Elasticsearch", map[string]any{"other": "kept"}, map[string]any{
		"nodeSets": []any{
			map[string]any{"name": "master", "count": int64(3), "podTemplate": map[string]any{"spec": map[string]any{
				"containers": containers(requests("1", "2Gi")),
			}}},
			map[string]any{"name": "data", "count": int64(0), "podTemplate": map[string]any{"spec": map[string]any{
				"containers": containers(requests("2", "4Gi"), requests("100m", "64Mi")),
			}}},
		},
	})
}

func redisFixture(kind string) func() *unstructured.Unstructured {
	return func() *unstructured.Unstructured {
		return newFixture("redis.redis.opstreelabs.in/v1beta2", kind, nil, map[string]any{
			"clusterSize":      int64(3),
			"kubernetesConfig": map[string]any{"resources": requests("100m", "256Mi")},
		})
	}
}

// operatorChildrenClient holds child candidates for every operator: each
// operator's real child, plus decoys that must never be picked up.
func operatorChildrenClient() *Clientsets {
	controller := true
	sts := func(name string, labels map[string]string, apiVersion, kind, owner string) *appsv1.StatefulSet {
		obj := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels}}
		if kind != "" {
			obj.OwnerReferences = []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: owner, Controller: &controller}}
		}

		return obj
	}

	objects := []*appsv1.StatefulSet{
		sts("mongo-owned", nil, "mongodbcommunity.mongodb.com/v1", "MongoDBCommunity", "test"),
		sts("mongo-other", nil, "mongodbcommunity.mongodb.com/v1", "MongoDBCommunity", "other"),
		sts("sentinel-owned", nil, "redis.redis.opstreelabs.in/v1beta2", "RedisSentinel", "test"),
		sts("replication-owned", nil, "redis.redis.opstreelabs.in/v1beta2", "RedisReplication", "test"),
		sts("rabbit-owned", nil, "rabbitmq.com/v1beta1", "RabbitmqCluster", "test"),
		sts("cnpg-owned", nil, "postgresql.cnpg.io/v1", "Cluster", "test"),
		sts("es-master", map[string]string{eckClusterLabel: "test"}, "", "", ""),
		sts("es-other", map[string]string{eckClusterLabel: "other"}, "", "", ""),
	}

	builder := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme)
	for _, obj := range objects {
		builder = builder.WithObjects(obj)
	}

	return &Clientsets{Client: builder.Build()}
}

func operatorCases() []operatorCase {
	zero := values.AbsoluteReplicas(0)

	return []operatorCase{
		{
			name: "rabbit park", resource: "rabbitmqclusters", obj: rabbitFixture, down: zero,
			value: specInt("replicas"), wantParked: int64(0), wantDownUpdate: true,
			wantFrom: values.AbsoluteReplicas(3), wantTo: zero,
			wantCPU: 3 * 0.5, wantMemory: 3 * gibibyte,
			wantOriginal: "3", wantWoken: int64(3),
		},
		{
			name: "rabbit partial downscale", resource: "rabbitmqclusters", obj: rabbitFixture, down: values.AbsoluteReplicas(1),
			value: specInt("replicas"), wantParked: int64(1), wantDownUpdate: true,
			wantFrom: values.AbsoluteReplicas(3), wantTo: values.AbsoluteReplicas(1),
			wantCPU: 2 * 0.5, wantMemory: 2 * gibibyte,
			wantOriginal: "3", wantWoken: int64(3),
		},
		{
			name: "elasticsearch pause and resume", resource: "elasticsearches", obj: elasticFixture, down: zero,
			value: annotation("eck.k8s.elastic.co/pause-orchestration"), wantParked: "true", wantDownUpdate: true,
			wantFrom: values.BooleanReplicas(false), wantTo: values.BooleanReplicas(true),
			// master: 3 pods x 1 CPU; data: count 0 counts as 1 pod x (2 + 0.1) CPU.
			wantCPU: 3*1 + 2.1, wantMemory: 3*2*gibibyte + 4*gibibyte + 64*mebibyte,
			wantOriginal: "false", wantWoken: "false",
			wantChildren: []string{"es-master"},
		},
		{
			// The operator's skip-reconcile switch pauses it, so it can't resize the StatefulSet back
			// from clusterSize while the downscaler scales that StatefulSet to 0 as a child.
			// clusterSize itself is never changed.
			name: "redis replication pause and resume", resource: "redisreplications",
			obj: redisFixture("RedisReplication"), down: zero,
			value: annotation("redisreplication.opstreelabs.in/skip-reconcile"), wantParked: "true", wantDownUpdate: true,
			wantFrom: values.BooleanReplicas(false), wantTo: values.BooleanReplicas(true),
			wantCPU: 3 * 0.1, wantMemory: 3 * 256 * mebibyte,
			wantOriginal: "false", wantWoken: "false",
			wantChildren: []string{"replication-owned"},
		},
		{
			// Same as RedisReplication. The CRD forbids clusterSize 0, which no longer matters
			// because clusterSize is left alone.
			name: "redis sentinel pause and resume", resource: "redissentinels",
			obj: redisFixture("RedisSentinel"), down: zero,
			value: annotation("redissentinel.opstreelabs.in/skip-reconcile"), wantParked: "true", wantDownUpdate: true,
			wantFrom: values.BooleanReplicas(false), wantTo: values.BooleanReplicas(true),
			wantCPU: 3 * 0.1, wantMemory: 3 * 256 * mebibyte,
			wantOriginal: "false", wantWoken: "false",
			wantChildren: []string{"sentinel-owned"},
		},
	}
}

// TestDefinedOperators runs a downscale, a repeated downscale and an upscale for every operator
// shipped in the chart's example DownscaleResources.
func TestDefinedOperators(t *testing.T) {
	t.Parallel()

	defs := exampleDefinitions(t)
	clientsets := operatorChildrenClient()

	for _, test := range operatorCases() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			def := defs[test.resource]
			require.NotNil(t, def, "the chart must ship a %s definition", test.resource)

			obj := test.obj()
			pristine := obj.DeepCopy()
			workload := newDefinedWorkload(obj, def)

			assert.Equal(t, def.Group, workload.GroupVersionKind().Group)
			assert.Equal(t, def.Kind, workload.GroupVersionKind().Kind)

			parent, ok := workload.(ParentWorkload)
			require.True(t, ok)

			children, err := parent.GetChildren(context.Background(), clientsets)
			require.NoError(t, err)

			childNames := make([]string, 0, len(children))
			for _, child := range children {
				childNames = append(childNames, child.GetName())
			}

			assert.ElementsMatch(t, test.wantChildren, childNames, "children")
			assert.Equal(t, len(test.wantChildren) > 0, MustScaleChildren(workload),
				"a definition with children must always scale them, through upstream's MustScaleChildren")

			down, err := workload.ScaleDown(test.down, nil)
			require.NoError(t, err)
			assert.Equal(t, test.wantParked, test.value(obj), "value after park")
			assert.Equal(t, test.wantDownUpdate, down.IsUpdateNeeded, "park needs an update")
			assert.Equal(t, test.wantFrom, down.From)
			assert.Equal(t, test.wantTo, down.To)
			assert.InDelta(t, test.wantCPU, down.SavedResources.TotalCPU(), 1e-9, "saved CPU")
			assert.InDelta(t, test.wantMemory, down.SavedResources.TotalMemory(), 1, "saved memory")
			assert.Equal(t, test.wantOriginal, obj.GetAnnotations()[annotationOriginalReplicas], "original replicas annotation")
			assert.Equal(t, pristine.GetAnnotations()["other"], obj.GetAnnotations()["other"], "unrelated annotations are kept")

			again, err := workload.ScaleDown(test.down, nil)
			require.NoError(t, err)
			assert.False(t, again.IsUpdateNeeded, "a repeated park is a no-op")
			assert.Equal(t, test.wantParked, test.value(obj), "value after repeated park")

			if test.wantOriginal != "" {
				assert.InDelta(t, test.wantCPU, again.SavedResources.TotalCPU(), 1e-9, "a repeated park still reports the saving")
			}

			woken, err := workload.ScaleUp(nil)
			require.NoError(t, err)
			assert.Equal(t, test.wantWoken, test.value(obj), "value after wake")
			assert.Equal(t, test.wantDownUpdate, woken.IsUpdateNeeded, "wake needs an update only after a park")
			assert.NotContains(t, obj.GetAnnotations(), annotationOriginalReplicas, "wake clears the original replicas annotation")
			assert.Equal(t, pristine.GetAnnotations()["other"], obj.GetAnnotations()["other"], "unrelated annotations are kept")

			if test.wantDownUpdate {
				assert.Equal(t, test.wantOriginal, woken.To.String(), "wake restores the original")
			}
		})
	}
}
