package deploywatch

import (
	"context"
	"errors"
	"slices"
	"testing"

	"automation-hub/internal/services/kube"
)

type stubEventSource struct {
	listItems []kube.Deployment
	listRV    string
	listErr   error
	events    []Event[kube.Deployment]
	watchErr  error
}

func (s *stubEventSource) List(context.Context) ([]kube.Deployment, string, error) {
	if s.listErr != nil {
		return nil, "", s.listErr
	}
	return s.listItems, s.listRV, nil
}

func (s *stubEventSource) Watch(_ context.Context, _ string, handle func(Event[kube.Deployment])) error {
	for _, ev := range s.events {
		handle(ev)
	}
	return s.watchErr
}

// filterCase is one Filter scenario: the namespace allowlist plus the expected List and Watch results.
type filterCase struct {
	name            string
	allowed         []string
	wantListNames   []string
	wantWatchNames  []string
	wantBookmarkRVs []string
}

func TestFilterKeepsAllowedNamespaces(t *testing.T) {
	allItems := []kube.Deployment{
		{Namespace: "internal-apps", Name: "automation-hub"},
		{Namespace: "infrastructure", Name: "github-runner"},
		{Namespace: "monitoring", Name: "grafana"},
		{Namespace: "media", Name: "jellyfin"},
	}
	allEvents := []Event[kube.Deployment]{
		{Type: EventModified, ResourceVersion: "10", Object: kube.Deployment{Namespace: "internal-apps", Name: "automation-hub"}},
		{Type: EventModified, ResourceVersion: "11", Object: kube.Deployment{Namespace: "monitoring", Name: "grafana"}},
		{Type: EventBookmark, ResourceVersion: "12"},
		{Type: EventAdded, ResourceVersion: "13", Object: kube.Deployment{Namespace: "media", Name: "jellyfin"}},
		{Type: EventDeleted, ResourceVersion: "14", Object: kube.Deployment{Namespace: "infrastructure", Name: "github-runner"}},
	}

	tests := []filterCase{
		{
			name:            "keeps allowed namespaces and drops others",
			allowed:         []string{"internal-apps", "infrastructure"},
			wantListNames:   []string{"internal-apps/automation-hub", "infrastructure/github-runner"},
			wantWatchNames:  []string{"internal-apps/automation-hub", "infrastructure/github-runner"},
			wantBookmarkRVs: []string{"12"},
		},
		{
			name:            "adding namespace to allowlist includes it with no other change",
			allowed:         []string{"internal-apps", "infrastructure", "media"},
			wantListNames:   []string{"internal-apps/automation-hub", "infrastructure/github-runner", "media/jellyfin"},
			wantWatchNames:  []string{"internal-apps/automation-hub", "media/jellyfin", "infrastructure/github-runner"},
			wantBookmarkRVs: []string{"12"},
		},
		{
			name:            "non-allowed namespaces yield nothing except bookmarks",
			allowed:         []string{"kube-system"},
			wantListNames:   []string{},
			wantWatchNames:  []string{},
			wantBookmarkRVs: []string{"12"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runFilterCase(t, tt, allItems, allEvents)
		})
	}
}

// runFilterCase wraps the fixtures in a Filter and checks its List, then its Watch objects and bookmarks.
func runFilterCase(t *testing.T, tt filterCase, allItems []kube.Deployment, allEvents []Event[kube.Deployment]) {
	t.Helper()
	inner := &stubEventSource{
		listItems: allItems,
		listRV:    "100",
		events:    allEvents,
	}
	filtered := NewFilter(inner, tt.allowed, func(d kube.Deployment) string { return d.Namespace })

	rv := assertFilteredList(t, filtered, tt)
	assertFilteredWatch(t, filtered, rv, tt)
}

// assertFilteredList checks List keeps only allowlisted items and the list resourceVersion, and returns that resourceVersion.
func assertFilteredList(t *testing.T, filtered *Filter[kube.Deployment], tt filterCase) string {
	t.Helper()
	gotItems, rv, err := filtered.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if rv != "100" {
		t.Errorf("List() rv = %q, want %q", rv, "100")
	}
	gotList := make([]string, 0, len(gotItems))
	for _, d := range gotItems {
		gotList = append(gotList, d.Namespace+"/"+d.Name)
	}
	if !slices.Equal(gotList, tt.wantListNames) {
		t.Errorf("List() = %v, want %v", gotList, tt.wantListNames)
	}
	return rv
}

// assertFilteredWatch checks Watch forwards allowlisted objects and every bookmark.
func assertFilteredWatch(t *testing.T, filtered *Filter[kube.Deployment], rv string, tt filterCase) {
	t.Helper()
	gotWatch := make([]string, 0)
	gotBookmarks := make([]string, 0)
	err := filtered.Watch(context.Background(), rv, func(ev Event[kube.Deployment]) {
		if ev.Type == EventBookmark {
			gotBookmarks = append(gotBookmarks, ev.ResourceVersion)
			return
		}
		gotWatch = append(gotWatch, ev.Object.Namespace+"/"+ev.Object.Name)
	})
	if err != nil {
		t.Fatalf("Watch() error = %v", err)
	}
	if !slices.Equal(gotWatch, tt.wantWatchNames) {
		t.Errorf("Watch() objects = %v, want %v", gotWatch, tt.wantWatchNames)
	}
	if !slices.Equal(gotBookmarks, tt.wantBookmarkRVs) {
		t.Errorf("Watch() bookmarks = %v, want %v", gotBookmarks, tt.wantBookmarkRVs)
	}
}

func TestFilterPropagatesErrors(t *testing.T) {
	listErr := errors.New("api unreachable")
	f := NewFilter(&stubEventSource{listErr: listErr}, []string{"internal-apps"}, func(d kube.Deployment) string { return d.Namespace })
	if _, _, err := f.List(context.Background()); !errors.Is(err, listErr) {
		t.Errorf("List() error = %v, want %v", err, listErr)
	}
}
