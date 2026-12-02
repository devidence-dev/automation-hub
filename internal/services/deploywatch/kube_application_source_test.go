package deploywatch

import (
	"context"
	"errors"
	"testing"

	"automation-hub/internal/services/kube"
)

type fakeApplicationClient struct {
	items      []kube.Application
	listRV     string
	listErr    error
	events     []kube.WatchEvent[kube.Application]
	watchErr   error
	gotListNS  string
	gotWatchNS string
	gotWatchRV string
}

func (f *fakeApplicationClient) ListApplications(_ context.Context, namespace string) ([]kube.Application, string, error) {
	f.gotListNS = namespace
	return f.items, f.listRV, f.listErr
}

func (f *fakeApplicationClient) WatchApplications(_ context.Context, namespace, rv string, handle func(kube.WatchEvent[kube.Application])) error {
	f.gotWatchNS = namespace
	f.gotWatchRV = rv
	for _, ev := range f.events {
		handle(ev)
	}
	return f.watchErr
}

type kubeApplicationSourceCase struct {
	name      string
	namespace string
	client    *fakeApplicationClient
	wantErrIs error
	wantTypes []EventType
}

func TestKubeApplicationSource(t *testing.T) {
	tests := []kubeApplicationSourceCase{
		{
			name:      "forwards namespace, list and watch events",
			namespace: "argocd",
			client: &fakeApplicationClient{
				items:  []kube.Application{{Namespace: "argocd", Name: "grafana"}},
				listRV: "55210",
				events: []kube.WatchEvent[kube.Application]{
					{Type: kube.WatchModified, ResourceVersion: "55211", Object: kube.Application{Namespace: "argocd", Name: "grafana"}},
					{Type: kube.WatchBookmark, ResourceVersion: "55212"},
				},
			},
			wantTypes: []EventType{EventModified, EventBookmark},
		},
		{
			name:      "translates kube.ErrResourceVersionGone to ErrResourceVersionGone",
			namespace: "gitops",
			client: &fakeApplicationClient{
				listRV:   "10",
				watchErr: kube.ErrResourceVersionGone,
			},
			wantErrIs: ErrResourceVersionGone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runKubeApplicationSourceCase(t, tt)
		})
	}
}

func runKubeApplicationSourceCase(t *testing.T, tt kubeApplicationSourceCase) {
	t.Helper()
	src := NewKubeApplicationSource(tt.client, tt.namespace)
	items, rv, err := src.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != len(tt.client.items) || rv != tt.client.listRV || tt.client.gotListNS != tt.namespace {
		t.Fatalf("List() = (%d items, rv=%q, ns=%q), want (%d items, rv=%q, ns=%q)",
			len(items), rv, tt.client.gotListNS, len(tt.client.items), tt.client.listRV, tt.namespace)
	}

	var gotTypes []EventType
	err = src.Watch(context.Background(), rv, func(ev Event[kube.Application]) {
		gotTypes = append(gotTypes, ev.Type)
	})
	if tt.client.gotWatchNS != tt.namespace || tt.client.gotWatchRV != rv {
		t.Errorf("Watch() args = (ns=%q, rv=%q), want (%q, %q)", tt.client.gotWatchNS, tt.client.gotWatchRV, tt.namespace, rv)
	}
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
