package definitions

import (
	"errors"
	"testing"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// parse strictly reads a YAML list of definitions and validates each one.
func parse(input string) ([]Definition, error) {
	var defs []Definition
	if err := yaml.UnmarshalStrict([]byte(input), &defs); err != nil {
		return nil, err
	}

	var errs []error

	for i := range defs {
		if err := defs[i].Validate(); err != nil {
			errs = append(errs, err)
		}
	}

	return defs, errors.Join(errs...)
}

// head is a definition's identity; tests append the fields under test.
const head = "- resource: a\n  group: g\n  version: v\n  kind: K\n"

const validReplicas = `
- resource: rabbitmqclusters
  group: rabbitmq.com
  version: v1beta1
  kind: RabbitmqCluster
  replicas:
    path: spec.replicas
`

func TestValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{name: "valid replicas", input: validReplicas},
		{name: "empty", input: ""},
		{
			name: "valid suspend with everything",
			input: `
- resource: elasticsearches
  plural: elasticsearches
  group: elasticsearch.k8s.elastic.co
  version: v1
  kind: Elasticsearch
  suspend:
    setAnnotations:
      eck.k8s.elastic.co/pause-orchestration: "true"
  resume:
    setAnnotations:
      eck.k8s.elastic.co/pause-orchestration: "false"
  children:
    - kind: StatefulSet
      match: labelEqualsName
      label: app
    - kind: Deployment
      match: ownerReference
  savings:
    groupsPath: spec.nodeSets
    countPath: count
    containersPath: podTemplate.spec.containers
`,
		},
		{name: "unknown field", input: validReplicas + "  replica: 1\n", wantErr: "unknown field"},
		{
			name:    "typo in nested field",
			input:   head + "  replicas:\n    pathh: spec.x\n",
			wantErr: "unknown field",
		},
		{name: "missing gvk", input: "- resource: a\n  replicas:\n    path: spec.x\n", wantErr: "group, version and kind are required"},
		{
			name:    "uppercase resource",
			input:   "- resource: Foo\n  group: g\n  version: v\n  kind: K\n  replicas:\n    path: spec.x\n",
			wantErr: "lowercase",
		},
		{
			name:    "no shape",
			input:   head,
			wantErr: "either replicas, or suspend and resume, is required",
		},
		{
			name: "both shapes",
			input: head + "  replicas:\n    path: spec.x\n" +
				suspendAB("true") + resumeAB("false"),
			wantErr: "not both",
		},
		{
			name:    "bad path",
			input:   head + "  replicas:\n    path: spec..x\n",
			wantErr: "dot-separated",
		},
		{
			name:    "negative minimum",
			input:   head + "  replicas:\n    path: spec.x\n    minimum: -1\n",
			wantErr: "must not be negative",
		},
		{
			name:    "suspend without resume",
			input:   head + suspendAB("true"),
			wantErr: "suspend and resume must be set together",
		},
		{
			name:    "resume without suspend",
			input:   head + resumeAB("false"),
			wantErr: "suspend and resume must be set together",
		},
		{
			name:    "suspend with no annotation",
			input:   head + "  suspend:\n    setAnnotations: {}\n" + resumeAB("false"),
			wantErr: "suspend.setAnnotations must set exactly one annotation",
		},
		{
			name: "suspend with two annotations",
			input: head + "  suspend:\n    setAnnotations:\n      a/b: \"true\"\n      c/d: \"true\"\n" +
				resumeAB("false"),
			wantErr: "suspend.setAnnotations must set exactly one annotation",
		},
		{
			name:    "resume with an empty value",
			input:   head + suspendAB("true") + resumeAB(""),
			wantErr: "resume.setAnnotations needs an annotation name and a value",
		},
		{
			name:    "suspend and resume set different annotations",
			input:   head + suspendAB("true") + "  resume:\n    setAnnotations:\n      c/d: \"false\"\n",
			wantErr: "must set the same annotation",
		},
		{
			name:    "suspend and resume set the same value",
			input:   head + suspendAB("x") + resumeAB("x"),
			wantErr: "to different values",
		},
		{
			name:    "removed fields are rejected, not ignored",
			input:   validReplicas + "  parkGuard:\n    requireAnnotations: [x]\n",
			wantErr: "unknown field",
		},
		{
			name:    "bad child kind",
			input:   validReplicas + "  children:\n    - kind: DaemonSet\n      match: ownerReference\n",
			wantErr: "children[0].kind",
		},
		{
			name:    "bad child match",
			input:   validReplicas + "  children:\n    - kind: StatefulSet\n      match: name\n",
			wantErr: "children[0].match",
		},
		{
			name:    "label matcher without label",
			input:   validReplicas + "  children:\n    - kind: StatefulSet\n      match: labelEqualsName\n",
			wantErr: "label is required",
		},
		{
			name:    "owner matcher with label",
			input:   validReplicas + "  children:\n    - kind: StatefulSet\n      match: ownerReference\n      label: x\n",
			wantErr: "label is only used",
		},
		{
			name:    "savings without source",
			input:   validReplicas + "  savings:\n    countPath: x\n",
			wantErr: "exactly one of savings.requestsPath or savings.containersPath",
		},
		{
			name:    "savings groups on replicas",
			input:   validReplicas + "  savings:\n    requestsPath: spec.r\n    groupsPath: spec.g\n",
			wantErr: "only used with suspend",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := parse(test.input)
			if test.wantErr == "" {
				assert.NoError(t, err)
				return
			}

			require.Error(t, err)
			assert.Contains(t, err.Error(), test.wantErr)
		})
	}
}

func TestFromDownscaleResource(t *testing.T) {
	t.Parallel()

	object := &v1alpha1.DownscaleResource{
		ObjectMeta: metav1.ObjectMeta{Name: "elasticsearches"},
		Spec: v1alpha1.DownscaleResourceSpec{
			Group:   "elasticsearch.k8s.elastic.co",
			Version: "v1",
			Kind:    "Elasticsearch",
			Suspend: &v1alpha1.DownscaleResourceAnnotations{SetAnnotations: map[string]string{"eck/pause": "true"}},
			Resume:  &v1alpha1.DownscaleResourceAnnotations{SetAnnotations: map[string]string{"eck/pause": "false"}},
			Children: []v1alpha1.DownscaleResourceChild{
				{Kind: "StatefulSet", Match: MatchLabelEqualsName, Label: "elasticsearch.k8s.elastic.co/cluster-name"},
			},
			Savings: &v1alpha1.DownscaleResourceSavings{
				GroupsPath: "spec.nodeSets", CountPath: "count", ContainersPath: "podTemplate.spec.containers",
			},
		},
	}

	def := FromDownscaleResource(object)
	require.NoError(t, def.Validate())
	assert.Equal(t, "elasticsearches", def.Resource, "the DownscaleResource's name is the include-resources name")
	assert.Equal(t, "elasticsearches", def.GetPlural())

	key, suspended, resumed := def.SuspendAnnotation()
	assert.Equal(t, []string{"eck/pause", "true", "false"}, []string{key, suspended, resumed})
	assert.Equal(t, "elasticsearch.k8s.elastic.co/cluster-name", def.Children[0].Label)
	assert.Equal(t, "spec.nodeSets", def.Savings.GroupsPath)

	def.Suspend.SetAnnotations["eck/pause"] = "changed"
	assert.Equal(t, "true", object.Spec.Suspend.SetAnnotations["eck/pause"], "the definition doesn't share maps with the object")

	replicas := FromDownscaleResource(&v1alpha1.DownscaleResource{
		ObjectMeta: metav1.ObjectMeta{Name: "rabbitmqclusters"},
		Spec: v1alpha1.DownscaleResourceSpec{
			Group: "rabbitmq.com", Version: "v1beta1", Kind: "RabbitmqCluster", Plural: "rabbitmqclusters",
			Replicas: &v1alpha1.DownscaleResourceReplicas{Path: "spec.replicas", Minimum: 1},
		},
	})
	require.NoError(t, replicas.Validate())
	assert.Equal(t, int32(1), replicas.Replicas.Minimum)
}

func TestGetPlural(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "clusters", (&Definition{Resource: "cnpgclusters", Plural: "clusters"}).GetPlural())
	assert.Equal(t, "cnpgclusters", (&Definition{Resource: "cnpgclusters"}).GetPlural())
}

// suspendAB and resumeAB build a suspend or resume step that sets annotation a/b to value.
func suspendAB(value string) string {
	return "  suspend:\n    setAnnotations:\n      a/b: \"" + value + "\"\n"
}

func resumeAB(value string) string {
	return "  resume:\n    setAnnotations:\n      a/b: \"" + value + "\"\n"
}
