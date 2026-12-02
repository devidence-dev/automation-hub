package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
)

const applicationsPath = "/apis/argoproj.io/v1alpha1/namespaces/%s/applications"

// Application is the summary of an argoproj.io/v1alpha1 Application needed for sync and health watching.
type Application struct {
	Name                string
	Namespace           string
	ResourceVersion     string
	OperationPhase      string
	OperationStartedAt  string
	SyncResultRevision  string
	SyncResultRevisions []string
	SyncRevision        string
	SyncRevisions       []string
	HealthStatus        string
}

type rawApplicationList struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []rawApplication `json:"items"`
}

type rawApplication struct {
	Metadata struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Status struct {
		OperationState struct {
			Phase      string `json:"phase"`
			StartedAt  string `json:"startedAt"`
			SyncResult struct {
				Revision  string   `json:"revision"`
				Revisions []string `json:"revisions"`
			} `json:"syncResult"`
		} `json:"operationState"`
		Sync struct {
			Revision  string   `json:"revision"`
			Revisions []string `json:"revisions"`
		} `json:"sync"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
	} `json:"status"`
}

func (r rawApplication) summary() Application {
	return Application{
		Name:                r.Metadata.Name,
		Namespace:           r.Metadata.Namespace,
		ResourceVersion:     r.Metadata.ResourceVersion,
		OperationPhase:      r.Status.OperationState.Phase,
		OperationStartedAt:  r.Status.OperationState.StartedAt,
		SyncResultRevision:  r.Status.OperationState.SyncResult.Revision,
		SyncResultRevisions: slices.Clone(r.Status.OperationState.SyncResult.Revisions),
		SyncRevision:        r.Status.Sync.Revision,
		SyncRevisions:       slices.Clone(r.Status.Sync.Revisions),
		HealthStatus:        r.Status.Health.Status,
	}
}

func applicationsNamespacePath(namespace string) string {
	return fmt.Sprintf(applicationsPath, url.PathEscape(namespace))
}

// ListApplications lists ArgoCD Applications in namespace and returns the decoded summaries and list resourceVersion.
func (c *Client) ListApplications(ctx context.Context, namespace string) ([]Application, string, error) {
	var raw rawApplicationList
	if err := c.listResource(ctx, applicationsNamespacePath(namespace), &raw); err != nil {
		return nil, "", fmt.Errorf("list applications: %w", err)
	}
	items := make([]Application, len(raw.Items))
	for i, item := range raw.Items {
		items[i] = item.summary()
	}
	return items, raw.Metadata.ResourceVersion, nil
}

// WatchApplications streams ArgoCD Application watch events in namespace starting from resourceVersion.
// It returns nil when the server closes the stream cleanly, ErrResourceVersionGone on 410,
// or ErrEventTooLarge when a single event line exceeds maxResponseBytes.
func (c *Client) WatchApplications(ctx context.Context, namespace, resourceVersion string, handle func(WatchEvent[Application])) error {
	return c.watchResource(ctx, applicationsNamespacePath(namespace), resourceVersion, func(eventType string, raw json.RawMessage) error {
		var app rawApplication
		if err := json.Unmarshal(raw, &app); err != nil {
			return fmt.Errorf("decode application watch event: %w", err)
		}
		summary := app.summary()
		if handle != nil {
			handle(WatchEvent[Application]{
				Type:            WatchEventType(eventType),
				Object:          summary,
				ResourceVersion: summary.ResourceVersion,
			})
		}
		return nil
	})
}
