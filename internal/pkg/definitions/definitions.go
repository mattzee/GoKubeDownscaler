// Package definitions validates workload definitions: operator custom resources
// described by a DownscaleResource instead of a hand-written scaler. One generic
// scaler (see scalable.definedResource) drives every definition.
package definitions

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/caas-team/gokubedownscaler/api/v1alpha1"
)

const (
	// MatchOwnerReference matches children that carry an ownerReference (kind and name) back to the parent.
	MatchOwnerReference = "ownerReference"
	// MatchLabelEqualsName matches children whose Label equals the parent's name.
	MatchLabelEqualsName = "labelEqualsName"

	childKindStatefulSet = "StatefulSet"
	childKindDeployment  = "Deployment"
)

// Definition describes one operator custom resource the downscaler can scale.
type Definition struct {
	// Resource is the name used in --include-resources: the DownscaleResource's name.
	Resource string `json:"resource"`
	// Plural is the CRD's plural resource name, used for RBAC and admission rules. Defaults to Resource.
	Plural  string `json:"plural,omitempty"`
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
	// Replicas makes the resource replica-shaped. Set either Replicas, or Suspend and Resume.
	Replicas *Replicas `json:"replicas,omitempty"`
	// Suspend makes the resource suspend-shaped: it says which annotation to set, and to what,
	// to pause the operator when the resource is downscaled. It needs Resume.
	Suspend *AnnotationStep `json:"suspend,omitempty"`
	// Resume says what to set the same annotation to when the resource is upscaled again.
	Resume *AnnotationStep `json:"resume,omitempty"`
	// Children are workloads the operator does not scale itself when the parent is
	// downscaled. A definition with children always scales them with the parent
	// (see scalable.MustScaleChildren), whatever the scale-children setting.
	Children []Child `json:"children,omitempty"`
	// Savings describes where the pod resource requests live, for the saved-resources metric.
	Savings *Savings `json:"savings,omitempty"`
}

// Replicas describes a replica-shaped resource.
type Replicas struct {
	// Path is the dot-separated path to the integer replica field.
	Path string `json:"path"`
	// Minimum clamps any downscale target below it. Default 0.
	Minimum int32 `json:"minimum,omitempty"`
}

// AnnotationStep sets annotations on the custom resource. Exactly one annotation is supported.
type AnnotationStep struct {
	SetAnnotations map[string]string `json:"setAnnotations"`
}

// annotation returns the step's single annotation and its value.
//
//nolint:nonamedreturns // named returns say which string is the key and which the value
func (a *AnnotationStep) annotation() (key, value string) {
	for key, value := range a.SetAnnotations {
		return key, value
	}

	return "", ""
}

// SuspendAnnotation returns the annotation a suspend-shaped definition toggles, the value
// that suspends the resource and the value that resumes it. Only call it on a valid
// suspend-shaped definition.
//
//nolint:nonamedreturns // named returns say which value suspends and which resumes
func (d *Definition) SuspendAnnotation() (key, suspended, resumed string) {
	key, suspended = d.Suspend.annotation()

	return key, suspended, d.Resume.SetAnnotations[key]
}

// Child describes how to find workloads owned by the parent.
type Child struct {
	Kind  string `json:"kind"`
	Match string `json:"match"`
	Label string `json:"label,omitempty"`
}

// Savings describes where pod resource requests live. All paths are dot-separated.
//
// Per-pod requests come from RequestsPath (a requests map) or ContainersPath (a
// container list whose resources.requests are summed). Replica-shaped resources
// multiply the per-pod requests by the change in replicas. Suspend-shaped
// resources multiply them by CountPath (default 1); with GroupsPath, the other
// paths are relative to each item of that list and the results are summed.
type Savings struct {
	GroupsPath     string `json:"groupsPath,omitempty"`
	CountPath      string `json:"countPath,omitempty"`
	RequestsPath   string `json:"requestsPath,omitempty"`
	ContainersPath string `json:"containersPath,omitempty"`
}

// GetPlural returns the CRD plural, defaulting to Resource.
func (d *Definition) GetPlural() string {
	if d.Plural != "" {
		return d.Plural
	}

	return d.Resource
}

// ErrInvalidDefinition wraps every validation failure.
var ErrInvalidDefinition = errors.New("invalid workload definition")

var (
	pathPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	resourcePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// FromDownscaleResource turns a DownscaleResource into a definition. It does not
// validate it; call Validate.
func FromDownscaleResource(object *v1alpha1.DownscaleResource) Definition {
	spec := &object.Spec
	def := Definition{
		Resource: object.Name,
		Plural:   spec.Plural,
		Group:    spec.Group,
		Version:  spec.Version,
		Kind:     spec.Kind,
	}

	if spec.Replicas != nil {
		def.Replicas = &Replicas{Path: spec.Replicas.Path, Minimum: spec.Replicas.Minimum}
	}

	if spec.Suspend != nil {
		def.Suspend = &AnnotationStep{SetAnnotations: maps.Clone(spec.Suspend.SetAnnotations)}
	}

	if spec.Resume != nil {
		def.Resume = &AnnotationStep{SetAnnotations: maps.Clone(spec.Resume.SetAnnotations)}
	}

	for _, child := range spec.Children {
		def.Children = append(def.Children, Child{Kind: child.Kind, Match: child.Match, Label: child.Label})
	}

	if spec.Savings != nil {
		def.Savings = &Savings{
			GroupsPath:     spec.Savings.GroupsPath,
			CountPath:      spec.Savings.CountPath,
			RequestsPath:   spec.Savings.RequestsPath,
			ContainersPath: spec.Savings.ContainersPath,
		}
	}

	return def
}

// Validate checks the definition on its own. Clashes with built-in resources and
// other definitions are checked when definitions are registered.
func (d *Definition) Validate() error {
	var errs []error

	invalid := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: %s", ErrInvalidDefinition, fmt.Sprintf(format, args...)))
	}

	if !resourcePattern.MatchString(d.Resource) {
		invalid("resource %q must be a lowercase name", d.Resource)
	}

	if d.Plural != "" && !resourcePattern.MatchString(d.Plural) {
		invalid("plural %q must be a lowercase name", d.Plural)
	}

	if d.Group == "" || d.Version == "" || d.Kind == "" {
		invalid("group, version and kind are required")
	}

	d.validateShape(invalid)

	for i, child := range d.Children {
		child.validate(invalid, i)
	}

	if d.Savings != nil {
		d.Savings.validate(invalid, d.Suspend != nil)
	}

	return errors.Join(errs...)
}

func (d *Definition) validateShape(invalid func(string, ...any)) {
	switch {
	case d.Replicas == nil && d.Suspend == nil && d.Resume == nil:
		invalid("either replicas, or suspend and resume, is required")
	case d.Replicas != nil && (d.Suspend != nil || d.Resume != nil):
		invalid("set either replicas, or suspend and resume, not both")
	case d.Replicas != nil:
		checkPath(invalid, "replicas.path", d.Replicas.Path, true)

		if d.Replicas.Minimum < 0 {
			invalid("replicas.minimum must not be negative")
		}
	default:
		d.validateSuspendResume(invalid)
	}
}

func (d *Definition) validateSuspendResume(invalid func(string, ...any)) {
	if d.Suspend == nil || d.Resume == nil {
		invalid("suspend and resume must be set together")

		return
	}

	suspendOK := d.Suspend.validate(invalid, "suspend")
	resumeOK := d.Resume.validate(invalid, "resume")

	if !suspendOK || !resumeOK {
		return
	}

	suspendKey, suspendValue := d.Suspend.annotation()
	resumeKey, resumeValue := d.Resume.annotation()

	if suspendKey != resumeKey {
		invalid("suspend and resume must set the same annotation, got %q and %q", suspendKey, resumeKey)

		return
	}

	if suspendValue == resumeValue {
		invalid("suspend and resume must set %q to different values", suspendKey)
	}
}

// validate checks the step sets exactly one annotation to a non-empty value, and reports whether it does.
func (a *AnnotationStep) validate(invalid func(string, ...any), field string) bool {
	if len(a.SetAnnotations) != 1 {
		invalid("%s.setAnnotations must set exactly one annotation", field)

		return false
	}

	key, value := a.annotation()
	if key == "" || value == "" {
		invalid("%s.setAnnotations needs an annotation name and a value", field)

		return false
	}

	return true
}

func (c *Child) validate(invalid func(string, ...any), index int) {
	if c.Kind != childKindStatefulSet && c.Kind != childKindDeployment {
		invalid("children[%d].kind must be %s or %s", index, childKindStatefulSet, childKindDeployment)
	}

	switch c.Match {
	case MatchOwnerReference:
		if c.Label != "" {
			invalid("children[%d].label is only used with match %s", index, MatchLabelEqualsName)
		}
	case MatchLabelEqualsName:
		if c.Label == "" {
			invalid("children[%d].label is required with match %s", index, MatchLabelEqualsName)
		}
	default:
		invalid("children[%d].match must be %s or %s", index, MatchOwnerReference, MatchLabelEqualsName)
	}
}

func (s *Savings) validate(invalid func(string, ...any), suspendShaped bool) {
	if (s.RequestsPath == "") == (s.ContainersPath == "") {
		invalid("exactly one of savings.requestsPath or savings.containersPath is required")
	}

	if !suspendShaped && (s.GroupsPath != "" || s.CountPath != "") {
		invalid("savings.groupsPath and savings.countPath are only used with suspend")
	}

	checkPath(invalid, "savings.groupsPath", s.GroupsPath, false)
	checkPath(invalid, "savings.countPath", s.CountPath, false)
	checkPath(invalid, "savings.requestsPath", s.RequestsPath, false)
	checkPath(invalid, "savings.containersPath", s.ContainersPath, false)
}

func checkPath(invalid func(string, ...any), field, path string, required bool) {
	if path == "" {
		if required {
			invalid("%s is required", field)
		}

		return
	}

	if !pathPattern.MatchString(path) {
		invalid("%s %q must be a dot-separated field path", field, path)
	}
}

// SplitPath splits a dot-separated field path.
func SplitPath(path string) []string {
	if path == "" {
		return nil
	}

	return strings.Split(path, ".")
}
