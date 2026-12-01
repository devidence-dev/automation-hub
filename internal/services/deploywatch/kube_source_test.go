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

// kubeSourceCase is one KubeDeploymentSource scenario: the fake client plus the expected Watch outcome.
type kubeSourceCase struct {
	name      string
	client    *fakeDeploymentClient
	wantErrIs error
	wantTypes []EventType
}

func TestKubeDeploymentSource(t *testing.T) {
	tests := []kubeSourceCase{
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
			runKubeSourceCase(t, tt)
		})
	}
}

// runKubeSourceCase lists through the source, then checks the Watch error or forwarded event types.
func runKubeSourceCase(t *testing.T, tt kubeSourceCase) {
	t.Helper()
	src := NewKubeDeploymentSource(tt.client)
	rv := assertKubeList(t, src, tt.client)

	var gotTypes []EventType
	err := src.Watch(context.Background(), rv, func(ev Event[kube.Deployment]) {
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
	assertKubeEventTypes(t, gotTypes, tt.wantTypes)
}

// assertKubeList checks List returns the fake client's items and resourceVersion, and returns that resourceVersion.
func assertKubeList(t *testing.T, src *KubeDeploymentSource, client *fakeDeploymentClient) string {
	t.Helper()
	items, rv, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != len(client.items) || rv != client.listRV {
		t.Errorf("List() = (%d items, rv=%q), want (%d items, rv=%q)", len(items), rv, len(client.items), client.listRV)
	}
	return rv
}

func assertKubeEventTypes(t *testing.T, got, want []EventType) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event[%d].Type = %q, want %q", i, got[i], want[i])
		}
	}
}
