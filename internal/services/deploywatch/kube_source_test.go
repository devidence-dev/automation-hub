package deploywatch

import (
	"context"
	"errors"
	"testing"

	"automation-hub/internal/services/kube"
)

type fakeDeploymentClient struct {
	items    []kube.Deployment
	listRV   string
	listErr  error
	events   []kube.WatchEvent[kube.Deployment]
	watchErr error
}

func (f *fakeDeploymentClient) ListDeployments(context.Context) ([]kube.Deployment, string, error) {
	return f.items, f.listRV, f.listErr
}

func (f *fakeDeploymentClient) WatchDeployments(_ context.Context, _ string, handle func(kube.WatchEvent[kube.Deployment])) error {
	for _, ev := range f.events {
		handle(ev)
	}
	return f.watchErr
}

func TestKubeDeploymentSource(t *testing.T) {
	tests := []struct {
		name      string
		client    *fakeDeploymentClient
		wantErrIs error
		wantTypes []EventType
	}{
		{
			name: "forwards events and translates types",
			client: &fakeDeploymentClient{
				items:  []kube.Deployment{{Namespace: "internal-apps", Name: "hub"}},
				listRV: "42",
				events: []kube.WatchEvent[kube.Deployment]{
					{Type: kube.WatchModified, ResourceVersion: "43", Object: kube.Deployment{Namespace: "internal-apps", Name: "hub"}},
					{Type: kube.WatchBookmark, ResourceVersion: "44"},
				},
			},
			wantTypes: []EventType{EventModified, EventBookmark},
		},
		{
			name: "translates kube.ErrResourceVersionGone to ErrResourceVersionGone",
			client: &fakeDeploymentClient{
				watchErr: kube.ErrResourceVersionGone,
			},
			wantErrIs: ErrResourceVersionGone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := NewKubeDeploymentSource(tt.client)
			items, rv, err := src.List(context.Background())
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			if len(items) != len(tt.client.items) || rv != tt.client.listRV {
				t.Errorf("List() = (%d items, rv=%q), want (%d items, rv=%q)", len(items), rv, len(tt.client.items), tt.client.listRV)
			}

			var gotTypes []EventType
			err = src.Watch(context.Background(), rv, func(ev Event[kube.Deployment]) {
				gotTypes = append(gotTypes, ev.Type)
			})
			if tt.wantErrIs != nil {
				if !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("Watch() error = %v, want errors.Is(%v)", err, tt.wantErrIs)
				}
				return
			}
			if err != nil {
				t.Fatalf("Watch() error = %v", err)
			}
			if len(gotTypes) != len(tt.wantTypes) {
				t.Fatalf("event types = %v, want %v", gotTypes, tt.wantTypes)
			}
			for i := range tt.wantTypes {
				if gotTypes[i] != tt.wantTypes[i] {
					t.Errorf("event[%d].Type = %q, want %q", i, gotTypes[i], tt.wantTypes[i])
				}
			}
		})
	}
}
