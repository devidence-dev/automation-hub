package deploywatch

import (
	"context"
	"errors"
	"fmt"

	"automation-hub/internal/services/kube"
)

// ApplicationClient is the subset of the Kubernetes client consumed by KubeApplicationSource.
type ApplicationClient interface {
	ListApplications(ctx context.Context, namespace string) ([]kube.Application, string, error)
	WatchApplications(ctx context.Context, namespace, resourceVersion string, handle func(kube.WatchEvent[kube.Application])) error
}

// KubeApplicationSource adapts a Kubernetes ApplicationClient to EventSource[kube.Application]
// for a single configured namespace.
type KubeApplicationSource struct {
	client    ApplicationClient
	namespace string
}

// NewKubeApplicationSource returns an EventSource backed by client scoped to namespace.
func NewKubeApplicationSource(client ApplicationClient, namespace string) *KubeApplicationSource {
	return &KubeApplicationSource{
		client:    client,
		namespace: namespace,
	}
}

// List lists ArgoCD Applications in the configured namespace and returns them with the list resourceVersion.
func (s *KubeApplicationSource) List(ctx context.Context) ([]kube.Application, string, error) {
	return s.client.ListApplications(ctx, s.namespace)
}

// Watch streams Application watch events in the configured namespace from resourceVersion,
// translating kube.ErrResourceVersionGone into ErrResourceVersionGone.
func (s *KubeApplicationSource) Watch(ctx context.Context, resourceVersion string, handle func(Event[kube.Application])) error {
	err := s.client.WatchApplications(ctx, s.namespace, resourceVersion, func(ev kube.WatchEvent[kube.Application]) {
		if handle == nil {
			return
		}
		handle(Event[kube.Application]{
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
