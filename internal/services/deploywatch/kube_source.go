package deploywatch

import (
	"context"
	"errors"
	"fmt"

	"automation-hub/internal/services/kube"
)

// DeploymentClient is the subset of the Kubernetes client consumed by KubeDeploymentSource.
type DeploymentClient interface {
	ListDeployments(ctx context.Context) ([]kube.Deployment, string, error)
	WatchDeployments(ctx context.Context, resourceVersion string, handle func(kube.WatchEvent[kube.Deployment])) error
}

// KubeDeploymentSource adapts a Kubernetes DeploymentClient to EventSource[kube.Deployment].
type KubeDeploymentSource struct {
	client DeploymentClient
}

// NewKubeDeploymentSource returns an EventSource backed by client.
func NewKubeDeploymentSource(client DeploymentClient) *KubeDeploymentSource {
	return &KubeDeploymentSource{client: client}
}

// List lists Deployments cluster-wide and returns them with the list resourceVersion.
func (s *KubeDeploymentSource) List(ctx context.Context) ([]kube.Deployment, string, error) {
	return s.client.ListDeployments(ctx)
}

// Watch streams Deployment watch events from resourceVersion, translating kube.ErrResourceVersionGone
// into ErrResourceVersionGone.
func (s *KubeDeploymentSource) Watch(ctx context.Context, resourceVersion string, handle func(Event[kube.Deployment])) error {
	err := s.client.WatchDeployments(ctx, resourceVersion, func(ev kube.WatchEvent[kube.Deployment]) {
		if handle == nil {
			return
		}
		handle(Event[kube.Deployment]{
			Type:            EventType(ev.Type),
			Object:          ev.Object,
			ResourceVersion: ev.ResourceVersion,
		})
	})
	if errors.Is(err, kube.ErrResourceVersionGone) {
		return fmt.Errorf("%w: %w", ErrResourceVersionGone, err)
	}
	return err
}
