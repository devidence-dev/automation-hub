package deploywatch

import (
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/services/kube"
)

type applicationRevisionCase struct {
	name             string
	app              kube.Application
	wantRevision     string
	wantRevisionLine bool
}

func TestApplicationRevision(t *testing.T) {
	const sha40 = "904c40b82f463f8c749e2914f28bf19e3a15afc3"
	const altSHA40 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	tests := []applicationRevisionCase{
		{
			name: "syncResult.revision wins when set",
			app: kube.Application{
				Name:                "grafana",
				Namespace:           "argocd",
				SyncResultRevision:  "3f9c1ab",
				SyncResultRevisions: []string{"5.3.0", altSHA40},
				SyncRevision:        "older-rev",
				SyncRevisions:       []string{"4.0.0"},
			},
			wantRevision:     "3f9c1ab",
			wantRevisionLine: true,
		},
		{
			name: "empty syncResult.revision falls back to last of syncResult.revisions",
			app: kube.Application{
				Name:                "grafana",
				Namespace:           "argocd",
				SyncResultRevision:  "",
				SyncResultRevisions: []string{"5.3.0", "rev-from-sync-result"},
				SyncRevision:        "sync-rev",
				SyncRevisions:       []string{"4.0.0"},
			},
			wantRevision:     "rev-from-sync-result",
			wantRevisionLine: true,
		},
		{
			name: "empty syncResult falls back to sync.revision",
			app: kube.Application{
				Name:          "grafana",
				Namespace:     "argocd",
				SyncRevision:  "sync-rev",
				SyncRevisions: []string{"4.0.0"},
			},
			wantRevision:     "sync-rev",
			wantRevisionLine: true,
		},
		{
			name: "empty sync.revision falls back to last of sync.revisions",
			app: kube.Application{
				Name:          "grafana",
				Namespace:     "argocd",
				SyncRevisions: []string{"4.0.0", "last-sync-rev"},
			},
			wantRevision:     "last-sync-rev",
			wantRevisionLine: true,
		},
		{
			name: "chart version 5.3.0 shown as is",
			app: kube.Application{
				Name:          "media-stack",
				Namespace:     "argocd",
				SyncRevisions: []string{"5.3.0"},
			},
			wantRevision:     "5.3.0",
			wantRevisionLine: true,
		},
		{
			name: "40-hex value shortened to 904c40b",
			app: kube.Application{
				Name:               "media-stack",
				Namespace:          "argocd",
				SyncResultRevision: sha40,
			},
			wantRevision:     "904c40b",
			wantRevisionLine: true,
		},
		{
			name: "non-hex 40-char value kept as is",
			app: kube.Application{
				Name:               "media-stack",
				Namespace:          "argocd",
				SyncResultRevision: "g04c40b82f463f8c749e2914f28bf19e3a15afc3",
			},
			wantRevision:     "g04c40b82f463f8c749e2914f28bf19e3a15afc3",
			wantRevisionLine: true,
		},
		{
			name: "all four empty omits revision line",
			app: kube.Application{
				Name:      "media-stack",
				Namespace: "argocd",
			},
			wantRevision:     "",
			wantRevisionLine: false,
		},
		{
			name: "homelab multi-source sample gives 904c40b",
			app: kube.Application{
				Name:               "media-stack",
				Namespace:          "argocd",
				SyncResultRevision: "",
				SyncRevision:       "",
				SyncRevisions:      []string{"5.3.0", sha40, sha40},
			},
			wantRevision:     "904c40b",
			wantRevisionLine: true,
		},
	}

	cat := mustCatalog(t, nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertApplicationRevisionCase(t, cat, tt)
		})
	}
}

func assertApplicationRevisionCase(t *testing.T, cat CatalogRenderer, tt applicationRevisionCase) {
	t.Helper()
	got := applicationRevision(tt.app)
	if got != tt.wantRevision {
		t.Fatalf("applicationRevision() = %q, want %q", got, tt.wantRevision)
	}

	messenger := &fakeHTMLMessenger{}
	notifier := NewCatalogNotifier(cat, messenger, "123", zap.NewNop())
	msg := applicationMessage(KeyApplicationDegraded, tt.app)
	if err := notifier.Notify(msg); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	text := messenger.sent[0].text
	if !strings.Contains(text, tt.app.Namespace+"/"+tt.app.Name) {
		t.Errorf("rendered text = %q, want %s/%s", text, tt.app.Namespace, tt.app.Name)
	}
	if tt.wantRevisionLine {
		wantLine := "\nRevision: " + tt.wantRevision
		if !strings.Contains(text, wantLine) {
			t.Errorf("rendered text = %q, want %q", text, wantLine)
		}
		return
	}
	if strings.Contains(text, "Revision:") {
		t.Errorf("rendered text = %q, want no revision line", text)
	}
}

type applicationStep struct {
	eventType EventType
	app       kube.Application
	wantKeys  []string
}

type applicationReducerCase struct {
	name  string
	seed  []kube.Application
	steps []applicationStep
}

func makeApplication(ns, name, phase, startedAt, health, rev string) kube.Application {
	return kube.Application{
		Namespace:          ns,
		Name:               name,
		OperationPhase:     phase,
		OperationStartedAt: startedAt,
		HealthStatus:       health,
		SyncResultRevision: rev,
	}
}

func TestApplicationReducer(t *testing.T) {
	const (
		t1  = "2026-12-01T09:00:00Z"
		t2  = "2026-12-01T09:10:00Z"
		rev = "3f9c1ab"
	)

	tests := []applicationReducerCase{
		{
			name: "seed Failed at T1 sends nothing and repeated same operation sends nothing",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Failed", t1, "Healthy", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Failed", t1, "Healthy", rev), wantKeys: nil},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Failed", t1, "Healthy", rev), wantKeys: nil},
			},
		},
		{
			name: "new startedAt that fails sends once",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Failed", t1, "Healthy", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Failed", t2, "Healthy", rev), wantKeys: []string{KeyApplicationSyncFailed}},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Failed", t2, "Healthy", rev), wantKeys: nil},
			},
		},
		{
			name: "phase Error sends once and repeated Error sends nothing",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Succeeded", t1, "Healthy", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Error", t2, "Healthy", rev), wantKeys: []string{KeyApplicationSyncFailed}},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Error", t2, "Healthy", rev), wantKeys: nil},
			},
		},
		{
			name: "seeded Degraded sends nothing, leaving and re-entering sends once",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: nil},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Healthy", rev), wantKeys: nil},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: []string{KeyApplicationDegraded}},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: nil},
			},
		},
		{
			name: "Healthy to Degraded sends once, staying Degraded sends nothing, Degraded to Healthy sends nothing",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Succeeded", t1, "Healthy", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: []string{KeyApplicationDegraded}},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: nil},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Healthy", rev), wantKeys: nil},
			},
		},
		{
			name: "seeded failure followed by recovery and new failure sends once",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Failed", t1, "Healthy", rev)},
			steps: []applicationStep{
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Succeeded", t2, "Healthy", rev), wantKeys: nil},
				{eventType: EventModified, app: makeApplication("argocd", "grafana", "Failed", "2026-12-01T09:20:00Z", "Healthy", rev), wantKeys: []string{KeyApplicationSyncFailed}},
			},
		},
		{
			name: "bookmark and delete behave cleanly and re-added degraded app notifies",
			seed: []kube.Application{makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev)},
			steps: []applicationStep{
				{eventType: EventBookmark, app: kube.Application{}, wantKeys: nil},
				{eventType: EventDeleted, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: nil},
				{eventType: EventAdded, app: makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev), wantKeys: []string{KeyApplicationDegraded}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runApplicationReducerCase(t, tt)
		})
	}
}

func runApplicationReducerCase(t *testing.T, tt applicationReducerCase) {
	t.Helper()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r := NewApplicationReducer()
	r.Seed(tt.seed, now)
	if got := r.Sweep(now.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("Sweep() = %+v, want none", got)
	}
	for i, step := range tt.steps {
		msgs := r.Apply(Event[kube.Application]{Type: step.eventType, Object: step.app}, now)
		assertMessageKeys(t, i, msgs, step.wantKeys)
	}
}

func assertMessageKeys(t *testing.T, stepIdx int, msgs []Message, wantKeys []string) {
	t.Helper()
	if len(msgs) != len(wantKeys) {
		t.Fatalf("step %d: got %d messages (%+v), want %d (%v)", stepIdx, len(msgs), msgs, len(wantKeys), wantKeys)
	}
	for j, want := range wantKeys {
		if msgs[j].Key != want {
			t.Errorf("step %d msg[%d].Key = %q, want %q", stepIdx, j, msgs[j].Key, want)
		}
	}
}

func TestApplicationRelistSeedPreservesSilence(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	app := makeApplication("argocd", "grafana", "Failed", "2026-12-01T09:00:00Z", "Degraded", "3f9c1ab")

	r := NewApplicationReducer()
	if msgs := r.Seed([]kube.Application{app}, now); len(msgs) != 0 {
		t.Fatalf("first Seed() emitted %+v, want nil", msgs)
	}
	// Simulate 410 Gone relist with unchanged state.
	if msgs := r.Seed([]kube.Application{app}, now.Add(time.Minute)); len(msgs) != 0 {
		t.Fatalf("relist Seed() with unchanged app emitted %+v, want nil", msgs)
	}

	msgs := r.Apply(Event[kube.Application]{Type: EventModified, Object: app}, now.Add(2*time.Minute))
	if len(msgs) != 0 {
		t.Fatalf("after 410 relist with unchanged app, got messages %+v, want none", msgs)
	}
}

func TestApplicationReducerRelist(t *testing.T) {
	const (
		t1  = "2026-12-01T09:00:00Z"
		t2  = "2026-12-01T09:10:00Z"
		rev = "3f9c1ab"
	)
	healthy := makeApplication("argocd", "grafana", "Succeeded", t1, "Healthy", rev)
	degraded := makeApplication("argocd", "grafana", "Succeeded", t1, "Degraded", rev)
	failedNew := makeApplication("argocd", "grafana", "Failed", t2, "Healthy", rev)
	unknownBad := makeApplication("argocd", "loki", "Failed", t2, "Degraded", rev)

	tests := []struct {
		name     string
		initial  []kube.Application
		relist   []kube.Application
		wantKeys []string
	}{
		{name: "app degraded in the gap sends once", initial: []kube.Application{healthy}, relist: []kube.Application{degraded}, wantKeys: []string{KeyApplicationDegraded}},
		{name: "new sync failure in the gap sends once", initial: []kube.Application{healthy}, relist: []kube.Application{failedNew}, wantKeys: []string{KeyApplicationSyncFailed}},
		{name: "unknown app in relist stays silent", initial: []kube.Application{healthy}, relist: []kube.Application{healthy, unknownBad}},
		{name: "unchanged app in relist stays silent", initial: []kube.Application{healthy}, relist: []kube.Application{healthy}},
		{name: "missing app dropped on relist", initial: []kube.Application{degraded}, relist: nil},
	}

	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewApplicationReducer()
			if msgs := r.Seed(tt.initial, now); len(msgs) != 0 {
				t.Fatalf("first Seed() emitted %+v, want nil", msgs)
			}
			got := r.Seed(tt.relist, now.Add(time.Minute))
			assertMessageKeys(t, 0, got, tt.wantKeys)
			if tt.name == "missing app dropped on relist" {
				after := r.Apply(Event[kube.Application]{Type: EventAdded, Object: degraded}, now.Add(2*time.Minute))
				assertMessageKeys(t, 1, after, []string{KeyApplicationDegraded})
			}
		})
	}
}

func TestApplicationNotifierSendErrorLogsAppAndNamespace(t *testing.T) {
	cat := mustCatalog(t, nil)
	core, logs := observer.New(zap.ErrorLevel)
	messenger := &fakeHTMLMessenger{err: errors.New("telegram 500")}
	notifier := NewCatalogNotifier(cat, messenger, "123", zap.New(core))

	app := makeApplication("argocd", "grafana", "Succeeded", "2026-12-01T09:00:00Z", "Degraded", "3f9c1ab")
	err := notifier.Notify(applicationMessage(KeyApplicationDegraded, app))
	if err == nil {
		t.Fatal("Notify() error = nil, want error")
	}
	entries := logs.All()
	if len(entries) == 0 {
		t.Fatal("expected error log entry, got none")
	}
	fields := entries[0].ContextMap()
	if fields["application"] != "grafana" || fields["namespace"] != "argocd" {
		t.Errorf("log fields = %v, want application=%q namespace=%q", fields, "grafana", "argocd")
	}
}
