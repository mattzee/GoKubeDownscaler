package scalable

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
	"github.com/caas-team/gokubedownscaler/internal/pkg/definitions"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// definitionRegistry indexes the registered workload definitions. It is never
// mutated once built; RegisterDefinitions swaps in a new one.
type definitionRegistry struct {
	byResource  map[string]*definitions.Definition
	byGroupKind map[schema.GroupKind]*definitions.Definition
	// included holds the resource names of definitions that are in includedResources.
	included map[string]struct{}
}

const (
	appsGroup       = "apps"
	kruiseAppsGroup = "apps.kruise.io"
)

// builtinGroupKinds are the group/kinds the built-in scalers and webhook parsers
// handle. A definition may not claim one, since definitions are checked first and
// would silently take the kind over.
//
//nolint:gochecknoglobals // read-only lookup table
var builtinGroupKinds = map[schema.GroupKind]struct{}{
	{Group: appsGroup, Kind: deploymentKind}:                        {},
	{Group: appsGroup, Kind: statefulSetKind}:                       {},
	{Group: appsGroup, Kind: daemonSetKind}:                         {},
	{Group: "batch", Kind: jobKind}:                                 {},
	{Group: "batch", Kind: cronJobKind}:                             {},
	{Group: "autoscaling", Kind: horizontalPodAutoscalerKind}:       {},
	{Group: "policy", Kind: podDisruptionBudgetKind}:                {},
	{Group: "", Kind: serviceKind}:                                  {},
	{Group: "networking.k8s.io", Kind: ingressKind}:                 {},
	{Group: "gateway.networking.k8s.io", Kind: gatewayKind}:         {},
	{Group: "keda.sh", Kind: scaledObjectKind}:                      {},
	{Group: "argoproj.io", Kind: rolloutKind}:                       {},
	{Group: "zalando.org", Kind: stackKind}:                         {},
	{Group: "monitoring.coreos.com", Kind: prometheusKind}:          {},
	{Group: "actions.github.com", Kind: autoscalingRunnerSetKind}:   {},
	{Group: "acid.zalan.do", Kind: postgresqlKind}:                  {},
	{Group: cnpgGroup, Kind: cnpgClusterKind}:                       {},
	{Group: mongoDBCommunityGroup, Kind: mongoDBCommunityKind}:      {},
	{Group: mariaDBGroup, Kind: mariaDBKind}:                        {},
	{Group: "helm.toolkit.fluxcd.io", Kind: helmReleaseKind}:        {},
	{Group: "kustomize.toolkit.fluxcd.io", Kind: kustomizationKind}: {},
	{Group: "argoproj.io", Kind: applicationKind}:                   {},
	{Group: kafkaStrimziGroup, Kind: kafkaConnectKind}:              {},
	{Group: kafkaStrimziGroup, Kind: kafkaMirrorMaker2Kind}:         {},
	{Group: kafkaStrimziGroup, Kind: kafkaBridgeKind}:               {},
	{Group: kruiseAppsGroup, Kind: statefulSetKind}:                 {},
	{Group: kruiseAppsGroup, Kind: daemonSetKind}:                   {},
	{Group: kruiseAppsGroup, Kind: cloneSetKind}:                    {},
	{Group: kruiseAppsGroup, Kind: advancedCronJobKind}:             {},
	{Group: kruiseAppsGroup, Kind: broadcastJobKind}:                {},
	{Group: kruiseAppsGroup, Kind: "ImagePullJob"}:                  {},
}

// registeredDefinitions is the process-wide definition registry. It is a global
// because the lookups it serves (GetWorkloads, ParseWorkloadFromRawObject and the
// owner-reference exclusion in FilterExcluded) are package functions with no
// shared receiver, and threading it through all of them would change every
// caller in both binaries. The downscaler replaces it before each scan and the
// webhook on a timer, from the DownscaleResources in the cluster.
//
//nolint:gochecknoglobals // replaced as a whole, never mutated
var registeredDefinitions atomic.Pointer[definitionRegistry]

// Rejection says why a definition is not used, as the reason and message of the
// DownscaleResource's Valid condition.
type Rejection struct {
	Reason  string
	Message string
}

// RegisterDefinitions replaces the registered workload definitions with the valid
// ones in defs and returns why each other one was rejected, keyed by resource. A
// definition is rejected if it is invalid, uses a built-in resource name or
// group/kind, or uses a group/kind an earlier definition in defs already uses.
// includeResources marks which definitions are in use.
func RegisterDefinitions(defs []definitions.Definition, includeResources []string) map[string]Rejection {
	builtins := builtinResourceFuncs()
	rejected := map[string]Rejection{}
	registry := &definitionRegistry{
		byResource:  make(map[string]*definitions.Definition, len(defs)),
		byGroupKind: make(map[schema.GroupKind]*definitions.Definition, len(defs)),
		included:    make(map[string]struct{}, len(includeResources)),
	}

	for i := range defs {
		def := &defs[i]
		groupKind := schema.GroupKind{Group: def.Group, Kind: def.Kind}

		if err := def.Validate(); err != nil {
			rejected[def.Resource] = Rejection{Reason: v1alpha1.ReasonInvalidSpec, Message: err.Error()}
			continue
		}

		if _, builtin := builtins[def.Resource]; builtin {
			rejected[def.Resource] = Rejection{
				Reason:  v1alpha1.ReasonBuiltIn,
				Message: fmt.Sprintf("%q is a built-in resource name", def.Resource),
			}

			continue
		}

		if _, builtin := builtinGroupKinds[groupKind]; builtin {
			rejected[def.Resource] = Rejection{
				Reason:  v1alpha1.ReasonBuiltIn,
				Message: fmt.Sprintf("%s is already handled by a built-in resource", groupKind),
			}

			continue
		}

		if other, taken := registry.byGroupKind[groupKind]; taken {
			rejected[def.Resource] = Rejection{
				Reason:  v1alpha1.ReasonDuplicate,
				Message: fmt.Sprintf("%s is already handled by DownscaleResource %q", groupKind, other.Resource),
			}

			continue
		}

		registry.byResource[def.Resource] = def
		registry.byGroupKind[groupKind] = def
	}

	for _, resource := range includeResources {
		resource = strings.ToLower(resource)
		if _, defined := registry.byResource[resource]; defined {
			registry.included[resource] = struct{}{}
		}
	}

	registeredDefinitions.Store(registry)

	return rejected
}

// UnsupportedResources returns the included resources that are neither built in
// nor registered. The downscaler skips them until a DownscaleResource defines them.
func UnsupportedResources(includeResources []string) []string {
	var unsupported []string

	for _, resource := range includeResources {
		if !IsSupportedResource(strings.ToLower(resource)) {
			unsupported = append(unsupported, resource)
		}
	}

	return unsupported
}

// IsSupportedResource reports whether resource is a built-in or registered resource name.
func IsSupportedResource(resource string) bool {
	if _, builtin := builtinResourceFuncs()[resource]; builtin {
		return true
	}

	return definitionByResource(resource) != nil
}

// RegisteredResources returns the sorted resource names of all registered definitions.
func RegisteredResources() []string {
	registry := registeredDefinitions.Load()
	if registry == nil {
		return nil
	}

	names := make([]string, 0, len(registry.byResource))
	for name := range registry.byResource {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func definitionByResource(resource string) *definitions.Definition {
	registry := registeredDefinitions.Load()
	if registry == nil {
		return nil
	}

	return registry.byResource[resource]
}

// isIncludedDefinition reports whether the definition's resource is in includedResources.
func isIncludedDefinition(def *definitions.Definition) bool {
	registry := registeredDefinitions.Load()
	if registry == nil {
		return false
	}

	_, included := registry.included[def.Resource]

	return included
}

func definitionByGroupKind(group, kind string) *definitions.Definition {
	registry := registeredDefinitions.Load()
	if registry == nil {
		return nil
	}

	return registry.byGroupKind[schema.GroupKind{Group: group, Kind: kind}]
}
