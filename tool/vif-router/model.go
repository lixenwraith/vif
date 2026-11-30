package main

import (
	"slices"
	"strings"
	"time"
)

const (
	applicationName = "vif"
	componentName   = "session"
	partOfName      = "vif-fleet"
	sessionPrefix   = "vif-session-"

	labelApplication = "app.kubernetes.io/name"
	labelComponent   = "app.kubernetes.io/component"
	labelPartOf      = "app.kubernetes.io/part-of"
	labelSession     = "vif.lixenwraith.dev/session"
	// labelWatchOnly marks a standing session's objects, which the router keeps
	// (standing.go) and the listing reports as watch_only.
	labelWatchOnly = "vif.lixenwraith.dev/watch-only"

	// What a session was created with, which the listing reports.
	annotationScenario = "vif.lixenwraith.dev/scenario"
	annotationSize     = "vif.lixenwraith.dev/size"
)

type objectMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	UID               string            `json:"uid,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp *string           `json:"deletionTimestamp,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	OwnerReferences   []ownerReference  `json:"ownerReferences,omitempty"`
}

type ownerReference struct {
	APIVersion         string `json:"apiVersion"`
	Kind               string `json:"kind"`
	Name               string `json:"name"`
	UID                string `json:"uid"`
	Controller         *bool  `json:"controller,omitempty"`
	BlockOwnerDeletion *bool  `json:"blockOwnerDeletion,omitempty"`
}

type condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

type job struct {
	Metadata objectMeta `json:"metadata"`
	Spec     jobSpec    `json:"spec"`
	Status   jobStatus  `json:"status"`
}

type jobSpec struct {
	ActiveDeadlineSeconds int64 `json:"activeDeadlineSeconds,omitempty"`
}

type jobStatus struct {
	StartTime      string      `json:"startTime,omitempty"`
	Active         int         `json:"active,omitempty"`
	Succeeded      int         `json:"succeeded,omitempty"`
	Failed         int         `json:"failed,omitempty"`
	CompletionTime *string     `json:"completionTime,omitempty"`
	Conditions     []condition `json:"conditions,omitempty"`
}

type service struct {
	Metadata objectMeta  `json:"metadata"`
	Spec     serviceSpec `json:"spec"`
}

type serviceSpec struct {
	Type     string            `json:"type,omitempty"`
	Selector map[string]string `json:"selector,omitempty"`
	Ports    []servicePort     `json:"ports"`
}

type servicePort struct {
	Name       string `json:"name,omitempty"`
	Port       int    `json:"port,omitempty"`
	TargetPort any    `json:"targetPort,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
}

type pod struct {
	Metadata objectMeta `json:"metadata"`
	Status   podStatus  `json:"status"`
}

type podStatus struct {
	Phase      string      `json:"phase,omitempty"`
	PodIP      string      `json:"podIP,omitempty"`
	Conditions []condition `json:"conditions,omitempty"`
}

type endpointSlice struct {
	Metadata  objectMeta      `json:"metadata"`
	Endpoints []sliceEndpoint `json:"endpoints"`
}

type sliceEndpoint struct {
	Addresses  []string           `json:"addresses"`
	Conditions endpointConditions `json:"conditions"`
}

type endpointConditions struct {
	Ready       *bool `json:"ready,omitempty"`
	Serving     *bool `json:"serving,omitempty"`
	Terminating *bool `json:"terminating,omitempty"`
}

// resourceQuota is a namespace's quota as the API server reports it: what each
// resource it counts may total, and what the objects it admitted total now.
type resourceQuota struct {
	Status struct {
		Hard map[string]string `json:"hard"`
		Used map[string]string `json:"used"`
	} `json:"status"`
}

type kubeList[T any] struct {
	Items []T `json:"items"`
}

func sessionLabels(id string) map[string]string {
	return map[string]string{
		labelApplication: applicationName,
		labelComponent:   componentName,
		labelPartOf:      partOfName,
		labelSession:     id,
	}
}

// standingSelector selects every object of the standing sessions.
const standingSelector = labelPartOf + "=" + partOfName + "," + labelWatchOnly + "=true"

func isManaged(labels map[string]string) bool {
	return labels[labelApplication] == applicationName &&
		labels[labelComponent] == componentName &&
		labels[labelPartOf] == partOfName
}

func sessionID(meta objectMeta) (string, bool) {
	id := meta.Labels[labelSession]
	if id == "" || meta.Name != sessionPrefix+id {
		return "", false
	}
	return id, true
}

func jobFinished(item job) bool {
	if item.Status.CompletionTime != nil || item.Status.Succeeded > 0 || item.Status.Failed > 0 {
		return true
	}
	for _, c := range item.Status.Conditions {
		if (c.Type == "Complete" || c.Type == "Failed") && strings.EqualFold(c.Status, "true") {
			return true
		}
	}
	return false
}

// ended reports a session whose pod has exited, which is how a pod says its session
// is over: none of its pods running, one being deleted included, as it drains until
// it exits, and its Job finished or every pod it made ended.
func ended(item job, pods []pod) bool {
	for _, p := range pods {
		if p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" {
			return false
		}
	}
	return jobFinished(item) || len(pods) > 0
}

// podLeaving is the deadline a running pod's deletion set, by which it is ended at the
// latest; zero for a pod that is not running or not being deleted.
func podLeaving(item pod) time.Time {
	if item.Metadata.DeletionTimestamp == nil || item.Status.Phase != "Running" || item.Status.PodIP == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339, *item.Metadata.DeletionTimestamp)
	if err != nil {
		return time.Now()
	}
	return at
}

// podGone reports a pod no dial reaches again: being deleted, or exited.
func podGone(item pod) bool {
	return item.Metadata.DeletionTimestamp != nil || item.Status.Phase == "Succeeded" || item.Status.Phase == "Failed"
}

// draining reports a session with a running pod being deleted.
func draining(pods []pod) bool {
	return slices.ContainsFunc(pods, func(p pod) bool { return !podLeaving(p).IsZero() })
}

func ownedByJob(meta objectMeta, owner job) bool {
	for _, ref := range meta.OwnerReferences {
		if ref.APIVersion == "batch/v1" && ref.Kind == "Job" &&
			ref.Name == owner.Metadata.Name && ref.UID == owner.Metadata.UID &&
			ref.Controller != nil && *ref.Controller &&
			ref.BlockOwnerDeletion != nil && *ref.BlockOwnerDeletion {
			return true
		}
	}
	return false
}

func podReady(item pod) bool {
	if item.Metadata.DeletionTimestamp != nil || item.Status.Phase != "Running" || item.Status.PodIP == "" {
		return false
	}
	for _, c := range item.Status.Conditions {
		if c.Type == "Ready" {
			return strings.EqualFold(c.Status, "true")
		}
	}
	return false
}

func readyAddresses(items []endpointSlice) map[string]bool {
	result := make(map[string]bool)
	for _, slice := range items {
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready != nil && !*endpoint.Conditions.Ready {
				continue
			}
			if endpoint.Conditions.Terminating != nil && *endpoint.Conditions.Terminating {
				continue
			}
			for _, address := range endpoint.Addresses {
				result[address] = true
			}
		}
	}
	return result
}

func readyAddressesByService(items []endpointSlice) map[string]map[string]bool {
	result := make(map[string]map[string]bool)
	for _, slice := range items {
		serviceName := slice.Metadata.Labels["kubernetes.io/service-name"]
		if serviceName == "" {
			continue
		}
		addresses := result[serviceName]
		if addresses == nil {
			addresses = make(map[string]bool)
			result[serviceName] = addresses
		}
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready != nil && !*endpoint.Conditions.Ready {
				continue
			}
			if endpoint.Conditions.Terminating != nil && *endpoint.Conditions.Terminating {
				continue
			}
			for _, address := range endpoint.Addresses {
				addresses[address] = true
			}
		}
	}
	return result
}
