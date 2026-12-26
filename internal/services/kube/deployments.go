package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
)

const (
	deploymentsPath       = "/apis/apps/v1/deployments"
	revisionAnnotation    = "deployment.kubernetes.io/revision"
	restartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"
)

// DeploymentCondition is one status condition entry reported on a Deployment.
type DeploymentCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// Container is a pod template container summary with its name and image reference.
type Container struct {
	Name  string
	Image string
}

// Deployment is the summary of an apps/v1 Deployment needed for rollout tracking and restart menus.
type Deployment struct {
	Name               string
	Namespace          string
	ResourceVersion    string
	Generation         int64
	ObservedGeneration int64
	Replicas           int32 // desired replicas; defaults to 1 when spec.replicas is omitted
	StatusReplicas     int32 // status.replicas; includes old pods still terminating or surging
	UpdatedReplicas    int32
	ReadyReplicas      int32
	AvailableReplicas  int32
	Revision           string            // value of deployment.kubernetes.io/revision annotation, if set
	Annotations        map[string]string // object metadata.annotations, if set
	RestartedAt        string            // value of spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]
	Images             []string
	Containers         []Container
	Conditions         []DeploymentCondition
}

// RolloutComplete reports whether the Deployment's current generation is fully rolled out,
// matching `kubectl rollout status` so old pods still terminating or surging do not count as done.
func (d Deployment) RolloutComplete() bool {
	return d.ObservedGeneration >= d.Generation &&
		d.UpdatedReplicas == d.Replicas &&
		d.StatusReplicas == d.UpdatedReplicas &&
		d.ReadyReplicas == d.Replicas &&
		d.AvailableReplicas == d.Replicas
}

type rawDeploymentList struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []rawDeployment `json:"items"`
}

type rawDeployment struct {
	Metadata struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion"`
		Generation      int64             `json:"generation"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int32 `json:"replicas"`
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Name  string `json:"name"`
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration int64                 `json:"observedGeneration"`
		Replicas           int32                 `json:"replicas"`
		UpdatedReplicas    int32                 `json:"updatedReplicas"`
		ReadyReplicas      int32                 `json:"readyReplicas"`
		AvailableReplicas  int32                 `json:"availableReplicas"`
		Conditions         []DeploymentCondition `json:"conditions"`
	} `json:"status"`
}

func (r rawDeployment) summary() Deployment {
	replicas := int32(1)
	if r.Spec.Replicas != nil {
		replicas = *r.Spec.Replicas
	}
	var images []string
	var containers []Container
	if rawContainers := r.Spec.Template.Spec.Containers; len(rawContainers) > 0 {
		images = make([]string, 0, len(rawContainers))
		containers = make([]Container, 0, len(rawContainers))
		for _, c := range rawContainers {
			containers = append(containers, Container{Name: c.Name, Image: c.Image})
			if c.Image != "" {
				images = append(images, c.Image)
			}
		}
	}
	return Deployment{
		Name:               r.Metadata.Name,
		Namespace:          r.Metadata.Namespace,
		ResourceVersion:    r.Metadata.ResourceVersion,
		Generation:         r.Metadata.Generation,
		ObservedGeneration: r.Status.ObservedGeneration,
		Replicas:           replicas,
		StatusReplicas:     r.Status.Replicas,
		UpdatedReplicas:    r.Status.UpdatedReplicas,
		ReadyReplicas:      r.Status.ReadyReplicas,
		AvailableReplicas:  r.Status.AvailableReplicas,
		Revision:           r.Metadata.Annotations[revisionAnnotation],
		Annotations:        maps.Clone(r.Metadata.Annotations),
		RestartedAt:        r.Spec.Template.Metadata.Annotations[restartedAtAnnotation],
		Images:             images,
		Containers:         containers,
		Conditions:         r.Status.Conditions,
	}
}

// ListDeployments lists Deployments cluster-wide and returns the decoded summaries and list resourceVersion.
func (c *Client) ListDeployments(ctx context.Context) ([]Deployment, string, error) {
	var raw rawDeploymentList
	if err := c.listResource(ctx, deploymentsPath, &raw); err != nil {
		return nil, "", fmt.Errorf("list deployments: %w", err)
	}
	items := make([]Deployment, len(raw.Items))
	for i, item := range raw.Items {
		items[i] = item.summary()
	}
	return items, raw.Metadata.ResourceVersion, nil
}

// WatchDeployments streams Deployment watch events cluster-wide starting from resourceVersion.
// It returns nil when the server closes the stream cleanly, ErrResourceVersionGone on 410,
// or ErrEventTooLarge when a single event line exceeds maxResponseBytes.
func (c *Client) WatchDeployments(ctx context.Context, resourceVersion string, handle func(WatchEvent[Deployment])) error {
	return c.watchResource(ctx, deploymentsPath, resourceVersion, func(eventType string, raw json.RawMessage) error {
		var dep rawDeployment
		if err := json.Unmarshal(raw, &dep); err != nil {
			return fmt.Errorf("decode deployment watch event: %w", err)
		}
		summary := dep.summary()
		if handle != nil {
			handle(WatchEvent[Deployment]{
				Type:            WatchEventType(eventType),
				Object:          summary,
				ResourceVersion: summary.ResourceVersion,
			})
		}
		return nil
	})
}
