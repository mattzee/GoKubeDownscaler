package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DownscaleResourceKindName is the kind of the DownscaleResource resource.
const DownscaleResourceKindName = "DownscaleResource"

// Reasons used in the Valid condition of a DownscaleResource status.
const (
	// ReasonRegistered is used when the DownscaleResource is valid and the downscaler uses it.
	ReasonRegistered = "Registered"
	// ReasonInvalidSpec is used when the spec of the DownscaleResource is not valid.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonBuiltIn is used when the DownscaleResource names a resource or kind the downscaler already handles itself.
	ReasonBuiltIn = "BuiltIn"
	// ReasonDuplicate is used when another DownscaleResource already handles the same group and kind.
	ReasonDuplicate = "Duplicate"
)

// DownscaleResourceReplicas scales the custom resource by setting an integer replica field.
type DownscaleResourceReplicas struct {
	// Path is the dot-separated path to the integer replica field, e.g. spec.replicas.
	// +required
	// +kubebuilder:validation:MinLength=1
	Path string `json:"path"`

	// Minimum is the lowest the downscaler scales the field to. Defaults to 0.
	// +optional
	// +kubebuilder:validation:Minimum=0
	Minimum int32 `json:"minimum,omitempty"`
}

// DownscaleResourceAnnotations sets one annotation on the custom resource.
type DownscaleResourceAnnotations struct {
	// SetAnnotations is the annotation to set and its value. Exactly one annotation is supported.
	// +required
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=1
	SetAnnotations map[string]string `json:"setAnnotations"`
}

// DownscaleResourceChild describes workloads the operator does not scale down itself,
// which the downscaler scales together with the custom resource.
type DownscaleResourceChild struct {
	// Kind is the kind of the child workloads.
	// +required
	// +kubebuilder:validation:Enum=StatefulSet;Deployment
	Kind string `json:"kind"`

	// Match is how the children are found: ownerReference matches workloads owned by the
	// custom resource, labelEqualsName matches workloads whose label equals its name.
	// +required
	// +kubebuilder:validation:Enum=ownerReference;labelEqualsName
	Match string `json:"match"`

	// Label is the label compared with the custom resource's name. Only used with labelEqualsName.
	// +optional
	Label string `json:"label,omitempty"`
}

// DownscaleResourceSavings says where the pod resource requests of the custom resource
// live, for the saved-resources metric. All paths are dot-separated.
type DownscaleResourceSavings struct {
	// GroupsPath is a list of pod groups; the other paths are relative to each item. Only used with suspend.
	// +optional
	GroupsPath string `json:"groupsPath,omitempty"`

	// CountPath is the number of pods. Only used with suspend; defaults to 1.
	// +optional
	CountPath string `json:"countPath,omitempty"`

	// RequestsPath is a map of resource requests per pod. Set this or containersPath.
	// +optional
	RequestsPath string `json:"requestsPath,omitempty"`

	// ContainersPath is a list of containers whose resources.requests are summed per pod. Set this or requestsPath.
	// +optional
	ContainersPath string `json:"containersPath,omitempty"`
}

// DownscaleResourceSpec describes an operator's custom resource and how to scale it.
// Set either replicas, or suspend and resume.
//
// +kubebuilder:validation:XValidation:rule="has(self.replicas) != (has(self.suspend) || has(self.resume))",message="set either replicas, or suspend and resume"
// +kubebuilder:validation:XValidation:rule="has(self.suspend) == has(self.resume)",message="suspend and resume must be set together"
//
//nolint:lll // kubebuilder markers can't be split
type DownscaleResourceSpec struct {
	// Group is the API group of the custom resource, e.g. rabbitmq.com.
	// +required
	// +kubebuilder:validation:MinLength=1
	Group string `json:"group"`

	// Version is the API version of the custom resource, e.g. v1beta1.
	// +required
	// +kubebuilder:validation:MinLength=1
	Version string `json:"version"`

	// Kind is the kind of the custom resource, e.g. RabbitmqCluster.
	// +required
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`

	// Plural is the plural name of the custom resource, as RBAC rules and admission
	// webhooks name it. Defaults to the name of the DownscaleResource.
	// +optional
	Plural string `json:"plural,omitempty"`

	// Replicas scales the custom resource by setting an integer field.
	// +optional
	Replicas *DownscaleResourceReplicas `json:"replicas,omitempty"`

	// Suspend is the annotation that pauses the operator when the custom resource is scaled down.
	// +optional
	Suspend *DownscaleResourceAnnotations `json:"suspend,omitempty"`

	// Resume sets the same annotation to the value that resumes the operator when it is scaled up again.
	// +optional
	Resume *DownscaleResourceAnnotations `json:"resume,omitempty"`

	// Children are workloads the operator does not scale itself. They are always scaled with the custom resource.
	// +optional
	// +listType=atomic
	Children []DownscaleResourceChild `json:"children,omitempty"`

	// Savings says where the pod resource requests live, for the saved-resources metric.
	// +optional
	Savings *DownscaleResourceSavings `json:"savings,omitempty"`
}

// DownscaleResourceStatus reports whether the downscaler uses the DownscaleResource.
type DownscaleResourceStatus struct {
	// Conditions describe the current state of the DownscaleResource.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation of the DownscaleResource that was last evaluated.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// DownscaleResource teaches the downscaler to scale an operator's custom resource
// without a scaler written for it. Its name is used in --include-resources.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=dsr,categories=kube-downscaler
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.spec.group`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.kind`
// +kubebuilder:printcolumn:name="Valid",type=string,JSONPath=`.status.conditions[?(@.type=="Valid")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type DownscaleResource struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   DownscaleResourceSpec   `json:"spec,omitempty"`
	Status DownscaleResourceStatus `json:"status,omitempty"`
}

// DownscaleResourceList contains a list of DownscaleResource.
//
// +kubebuilder:object:root=true
type DownscaleResourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []DownscaleResource `json:"items"`
}
