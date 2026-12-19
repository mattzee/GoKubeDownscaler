package kubernetes

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
	"github.com/caas-team/gokubedownscaler/internal/pkg/definitions"
	"github.com/caas-team/gokubedownscaler/internal/pkg/scalable"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// downscaleResourceLog remembers what the last refresh logged, so a refresh only
// logs when the registered, rejected or unsupported resources change.
type downscaleResourceLog struct {
	mutex sync.Mutex
	last  string
}

// RefreshDownscaleResources reads the DownscaleResources in the cluster and
// registers the valid ones as workload definitions. With writeStatus, it records
// on each DownscaleResource whether it is used and, if not, why. If listing fails,
// the definitions registered before stay in place.
func (c client) RefreshDownscaleResources(includeResources []string, writeStatus bool, ctx context.Context) error {
	var list v1alpha1.DownscaleResourceList

	err := c.clientsets.Client.List(ctx, &list)
	if err != nil {
		if apimeta.IsNoMatchError(err) {
			// the DownscaleResource CRD is not installed: only built-in resources
			scalable.RegisterDefinitions(nil, includeResources)
			c.logDownscaleResources(nil, includeResources)

			return nil
		}

		return fmt.Errorf("failed to list downscale resources: %w", err)
	}

	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })

	defs := make([]definitions.Definition, 0, len(list.Items))
	for i := range list.Items {
		defs = append(defs, definitions.FromDownscaleResource(&list.Items[i]))
	}

	rejected := scalable.RegisterDefinitions(defs, includeResources)
	c.logDownscaleResources(rejected, includeResources)

	if writeStatus {
		for i := range list.Items {
			c.updateDownscaleResourceStatus(&list.Items[i], rejected, ctx)
		}
	}

	return nil
}

// logDownscaleResources logs the registered, rejected and unsupported resources when they change.
func (c client) logDownscaleResources(rejected map[string]scalable.Rejection, includeResources []string) {
	registered := scalable.RegisteredResources()
	unsupported := scalable.UnsupportedResources(includeResources)

	rejectedNames := make([]string, 0, len(rejected))
	for name := range rejected {
		rejectedNames = append(rejectedNames, name)
	}

	sort.Strings(rejectedNames)

	summary := fmt.Sprintf("%v|%v|%v", registered, rejectedNames, unsupported)

	c.downscaleResourceLog.mutex.Lock()
	defer c.downscaleResourceLog.mutex.Unlock()

	if summary == c.downscaleResourceLog.last {
		return
	}

	c.downscaleResourceLog.last = summary

	slog.Info("registered downscale resources", "resources", registered)

	for _, name := range rejectedNames {
		slog.Warn("downscale resource not used", "downscaleResource", name,
			"reason", rejected[name].Reason, "message", rejected[name].Message)
	}

	if len(unsupported) > 0 {
		slog.Warn("included resources are neither built in nor defined by a downscale resource, skipping them",
			"resources", strings.Join(unsupported, ", "))
	}
}

// updateDownscaleResourceStatus sets the Valid condition of the DownscaleResource, writing only when it changed.
// The condition doesn't depend on any one downscaler's settings, so several
// downscalers in a cluster write the same status instead of overwriting each other.
func (c client) updateDownscaleResourceStatus(
	object *v1alpha1.DownscaleResource,
	rejected map[string]scalable.Rejection,
	ctx context.Context,
) {
	condition := metav1.Condition{
		Type:               v1alpha1.ConditionTypeValid,
		Status:             metav1.ConditionTrue,
		Reason:             v1alpha1.ReasonRegistered,
		Message:            "valid; downscalers that include it scale this resource",
		ObservedGeneration: object.Generation,
	}

	if rejection, isRejected := rejected[object.Name]; isRejected {
		condition.Status = metav1.ConditionFalse
		condition.Reason = rejection.Reason
		condition.Message = rejection.Message
	}

	current := apimeta.FindStatusCondition(object.Status.Conditions, v1alpha1.ConditionTypeValid)
	if current != nil && object.Status.ObservedGeneration == object.Generation &&
		current.Status == condition.Status && current.Reason == condition.Reason && current.Message == condition.Message {
		return
	}

	if c.dryRun {
		slog.Info("running in dry run mode, would have updated the downscale resource status",
			"downscaleResource", object.Name, "condition", fmt.Sprintf("%+v", condition))

		return
	}

	updated := object.DeepCopy()
	apimeta.SetStatusCondition(&updated.Status.Conditions, condition)
	updated.Status.ObservedGeneration = object.Generation

	if err := c.clientsets.Client.Status().Update(ctx, updated); err != nil {
		slog.Warn("failed to update downscale resource status", "downscaleResource", object.Name, "error", err)
	}
}
