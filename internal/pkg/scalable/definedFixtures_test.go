package scalable

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
	"github.com/caas-team/gokubedownscaler/internal/pkg/definitions"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// exampleDefinitions loads the chart's example DownscaleResources, so tests
// exercise exactly what an install using that file runs.
func exampleDefinitions(t *testing.T) map[string]*definitions.Definition {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("..", "..", "..", "deployments", "chart", "examples", "downscale-resources.yaml"))
	require.NoError(t, err)

	var chartValues struct {
		DownscaleResources map[string]v1alpha1.DownscaleResourceSpec `json:"downscaleResources"`
	}
	require.NoError(t, yaml.UnmarshalStrict(data, &chartValues), "each example must be a valid DownscaleResource spec")

	byResource := make(map[string]*definitions.Definition, len(chartValues.DownscaleResources))
	for name, spec := range chartValues.DownscaleResources {
		def := definitions.FromDownscaleResource(&v1alpha1.DownscaleResource{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		require.NoError(t, def.Validate(), name)
		byResource[name] = &def
	}

	return byResource
}

// TestChartBuiltinResources keeps the chart's built-in resource list, which it uses to
// reject includedResources typos at render time, in step with builtinResourceFuncs.
func TestChartBuiltinResources(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", "..", "deployments", "chart", "templates", "_helpers.tpl"))
	require.NoError(t, err)

	match := regexp.MustCompile(`(?s)define "go-kube-downscaler\.builtinResources" -\}\}\n(.*?)\n\{\{- end`).FindSubmatch(data)
	require.NotNil(t, match, "the chart must define go-kube-downscaler.builtinResources")

	chart := strings.Fields(string(match[1]))
	sort.Strings(chart)

	code := make([]string, 0, len(builtinResourceFuncs()))
	for name := range builtinResourceFuncs() {
		code = append(code, name)
	}

	sort.Strings(code)

	require.Equal(t, code, chart, "update go-kube-downscaler.builtinResources in the chart's _helpers.tpl")
}

// newFixture builds an unstructured custom resource for tests.
func newFixture(apiVersion, kind string, annotations, spec map[string]any) *unstructured.Unstructured {
	metadata := map[string]any{"name": "test", "namespace": "default"}
	if annotations != nil {
		metadata["annotations"] = annotations
	}

	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   metadata,
		"spec":       spec,
	}}
}

func requests(cpu, memory string) map[string]any {
	return map[string]any{"requests": map[string]any{"cpu": cpu, "memory": memory}}
}

func containers(reqs ...map[string]any) []any {
	result := make([]any, 0, len(reqs))
	for _, req := range reqs {
		result = append(result, map[string]any{"name": "main", "resources": req})
	}

	return result
}
