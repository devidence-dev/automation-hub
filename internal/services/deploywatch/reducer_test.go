package deploywatch

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"automation-hub/internal/services/kube"
)

type reducerStep struct {
	at       time.Time
	kind     string // "apply" or "sweep"
	ev       Event[kube.Deployment]
	wantKeys []string
	wantRev  string // checked on first emitted message if non-empty
	wantImgs string // checked on first emitted message if non-empty
	wantTO   string // checked on first emitted message if non-empty
}

func makeDeployment(ns, name string, gen, obsGen int64, replicas, updated, ready, available int32, rev string, images []string, conds ...kube.DeploymentCondition) kube.Deployment {
	return kube.Deployment{
		Namespace:          ns,
		Name:               name,
		Generation:         gen,
		ObservedGeneration: obsGen,
		Replicas:           replicas,
		StatusReplicas:     replicas,
		UpdatedReplicas:    updated,
		ReadyReplicas:      ready,
		AvailableReplicas:  available,
		Revision:           rev,
		Images:             images,
		Conditions:         conds,
	}
}

func runReducerSteps(t *testing.T, r *DeploymentReducer, steps []reducerStep) {
	t.Helper()
	for i, step := range steps {
		got := runReducerStep(t, r, i, step)
		assertStepKeys(t, i, step, got)
		if len(got) > 0 {
			assertStepVars(t, i, step, got[0])
		}
	}
}

// runReducerStep feeds one apply or sweep step to the reducer and returns the messages it emitted.
func runReducerStep(t *testing.T, r *DeploymentReducer, i int, step reducerStep) []Message {
	t.Helper()
	switch step.kind {
	case "apply":
		return r.Apply(step.ev, step.at)
	case "sweep":
		return r.Sweep(step.at)
	default:
		t.Fatalf("step %d: unknown kind %q", i, step.kind)
		return nil
	}
}

// assertStepKeys checks the emitted message count and keys, in order, against the step.
func assertStepKeys(t *testing.T, i int, step reducerStep, got []Message) {
	t.Helper()
	if len(got) != len(step.wantKeys) {
		t.Fatalf("step %d (%s at %s): got %d messages (%v), want %d (%v)",
			i, step.kind, step.at.Format(time.TimeOnly), len(got), got, len(step.wantKeys), step.wantKeys)
	}
	for j, wantKey := range step.wantKeys {
		if got[j].Key != wantKey {
			t.Errorf("step %d msg[%d].Key = %q, want %q", i, j, got[j].Key, wantKey)
		}
	}
}

// assertStepVars checks revision, images and timeout on the first emitted message when the step sets them.
func assertStepVars(t *testing.T, i int, step reducerStep, first Message) {
	t.Helper()
	if _, exists := first.Vars["images"]; exists {
		t.Errorf("step %d Vars[images] should not be set, got %q", i, first.Vars["images"])
	}
	if step.wantRev != "" && first.Vars["revision"] != step.wantRev {
		t.Errorf("step %d revision = %q, want %q", i, first.Vars["revision"], step.wantRev)
	}
	if step.wantImgs != "" && joinCurrentTags(first.Images) != step.wantImgs {
		t.Errorf("step %d images = %+v, want current tags %q", i, first.Images, step.wantImgs)
	}
	if step.wantTO != "" && first.Vars["timeout"] != step.wantTO {
		t.Errorf("step %d timeout = %q, want %q", i, first.Vars["timeout"], step.wantTO)
	}
}

func joinCurrentTags(items []Item) string {
	tags := make([]string, 0, len(items))
	for _, it := range items {
		if it.Key == KeyWatchImageChange {
			tags = append(tags, it.Vars["new"])
		} else {
			tags = append(tags, it.Vars["tag"])
		}
	}
	return strings.Join(tags, ", ")
}

func TestDeploymentReducer(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	debounce := 10 * time.Second
	timeout := 10 * time.Minute

	hubGen7Stable := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:v1.0.0"})
	hubGen8InFlight := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:v1.1.0"})
	hubGen8Progress := makeDeployment("internal-apps", "automation-hub", 8, 8, 2, 2, 1, 1, "8", []string{"ghcr.io/example/hub:v1.1.0"})
	hubGen8Complete := makeDeployment("internal-apps", "automation-hub", 8, 8, 2, 2, 2, 2, "8", []string{"ghcr.io/example/hub:v1.1.0"})
	hubGen9InFlight := makeDeployment("internal-apps", "automation-hub", 9, 8, 2, 1, 1, 1, "9", []string{"ghcr.io/example/hub:v1.2.0"})

	runnerGen4Stable := makeDeployment("infrastructure", "github-runner", 4, 4, 1, 1, 1, 1, "4", []string{"ghcr.io/example/runner:v1"})
	runnerGen5InFlight := makeDeployment("infrastructure", "github-runner", 5, 4, 1, 0, 0, 0, "5", []string{"ghcr.io/example/runner:v2"})
	runnerGen5Failed := makeDeployment("infrastructure", "github-runner", 5, 5, 1, 1, 0, 0, "5", []string{"ghcr.io/example/runner:v2"},
		kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"})

	tests := []struct {
		name  string
		seed  []kube.Deployment
		steps []reducerStep
	}{
		{
			name: "rollout started after debounce and completed once",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8InFlight}},
				{at: t0.Add(9 * time.Second), kind: "sweep"},
				{at: t0.Add(10 * time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "8", wantImgs: "v1.1.0"},
				{at: t0.Add(25 * time.Second), kind: "sweep"},                                                                           // no duplicate started
				{at: t0.Add(30 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8Progress}}, // status-only update
				{at: t0.Add(45 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8Complete}, wantKeys: []string{KeyWatchCompleted}, wantRev: "8", wantImgs: "v1.1.0"},
				{at: t0.Add(50 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8Complete}}, // deduplicated
			},
		},
		{
			name: "bumps 7 to 8 to 9 coalesce into one started message at 10:00:14",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8InFlight}},
				{at: t0.Add(4 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen9InFlight}},
				{at: t0.Add(10 * time.Second), kind: "sweep"},
				{at: t0.Add(13 * time.Second), kind: "sweep"},
				{at: t0.Add(14 * time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "9", wantImgs: "v1.2.0"},
				{at: t0.Add(29 * time.Second), kind: "sweep"},
			},
		},
		{
			name: "fast rollout inside debounce window sends completed without started",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8InFlight}},
				{at: t0.Add(5 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8Complete}, wantKeys: []string{KeyWatchCompleted}, wantRev: "8"},
				{at: t0.Add(10 * time.Second), kind: "sweep"},
				{at: t0.Add(15 * time.Second), kind: "sweep"},
			},
		},
		{
			name: "failed notification on ProgressDeadlineExceeded sent once",
			seed: []kube.Deployment{runnerGen4Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5InFlight}},
				{at: t0.Add(10 * time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "5", wantImgs: "v2"},
				{at: t0.Add(5 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5Failed}, wantKeys: []string{KeyWatchFailed}, wantRev: "5"},
				{at: t0.Add(6 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5Failed}},
				{at: t0.Add(11 * time.Minute), kind: "sweep"},
			},
		},
		{
			name: "timed out then later completion yields nothing",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8InFlight}},
				{at: t0.Add(10 * time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "8"},
				{at: t0.Add(9*time.Minute + 59*time.Second), kind: "sweep"},
				{at: t0.Add(10 * time.Minute), kind: "sweep", wantKeys: []string{KeyWatchTimedOut}, wantRev: "8", wantTO: "10m0s"},
				{at: t0.Add(11 * time.Minute), kind: "sweep"},
				{at: t0.Add(12 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8Complete}},
			},
		},
		{
			name: "deleted deployment drops state",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen8InFlight}},
				{at: t0.Add(3 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventDeleted, Object: hubGen8InFlight}},
				{at: t0.Add(15 * time.Second), kind: "sweep"},
				{at: t0.Add(11 * time.Minute), kind: "sweep"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewDeploymentReducer(DeploymentReducerConfig{
				Debounce:       debounce,
				RolloutTimeout: timeout,
			})
			r.Seed(tt.seed, t0.Add(-time.Minute))
			runReducerSteps(t, r, tt.steps)
		})
	}
}

func TestSeedRollouts(t *testing.T) {
	seedTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	debounce := 10 * time.Second
	timeout := 10 * time.Minute

	hubGen7InFlight := makeDeployment("internal-apps", "automation-hub", 7, 6, 2, 1, 1, 1, "7", []string{"ghcr.io/example/hub:v1.0.0"})
	hubGen7Complete := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:v1.0.0"})

	hubGen7Stable := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:v1.0.0"})

	runnerGen5InFlight := makeDeployment("infrastructure", "github-runner", 5, 4, 1, 0, 0, 0, "5", []string{"ghcr.io/example/runner:v2"})
	runnerGen5Failed := makeDeployment("infrastructure", "github-runner", 5, 5, 1, 1, 0, 0, "5", []string{"ghcr.io/example/runner:v2"},
		kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"})
	runnerGen6InFlight := makeDeployment("infrastructure", "github-runner", 6, 5, 1, 0, 0, 0, "6", []string{"ghcr.io/example/runner:v3"})

	tests := []struct {
		name  string
		seed  []kube.Deployment
		steps []reducerStep
	}{
		{
			name: "seeded in-flight generation 7 later completes with completed only and no started",
			seed: []kube.Deployment{hubGen7InFlight},
			steps: []reducerStep{
				{at: seedTime.Add(15 * time.Second), kind: "sweep"}, // must NOT send started
				{at: seedTime.Add(30 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen7InFlight}},
				{at: seedTime.Add(1 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen7Complete}, wantKeys: []string{KeyWatchCompleted}, wantRev: "7"},
				{at: seedTime.Add(2 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen7Complete}},
				{at: seedTime.Add(11 * time.Minute), kind: "sweep"},
			},
		},
		{
			name: "seeded in-flight generation 7 never completes and times out measured from seed",
			seed: []kube.Deployment{hubGen7InFlight},
			steps: []reducerStep{
				{at: seedTime.Add(15 * time.Second), kind: "sweep"},
				{at: seedTime.Add(9*time.Minute + 59*time.Second), kind: "sweep"},
				{at: seedTime.Add(10 * time.Minute), kind: "sweep", wantKeys: []string{KeyWatchTimedOut}, wantRev: "7", wantTO: "10m0s"},
				{at: seedTime.Add(11 * time.Minute), kind: "sweep"},
				{at: seedTime.Add(12 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen7Complete}},
			},
		},
		{
			name: "seeded in-flight generation 5 fails with failed only and no started",
			seed: []kube.Deployment{runnerGen5InFlight},
			steps: []reducerStep{
				{at: seedTime.Add(15 * time.Second), kind: "sweep"},
				{at: seedTime.Add(2 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5Failed}, wantKeys: []string{KeyWatchFailed}, wantRev: "5"},
				{at: seedTime.Add(3 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5Failed}},
			},
		},
		{
			name: "stable deployment at seed plus MODIFIED without generation change sends nothing",
			seed: []kube.Deployment{hubGen7Stable},
			steps: []reducerStep{
				{at: seedTime.Add(15 * time.Second), kind: "sweep"},
				{at: seedTime.Add(30 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: hubGen7Stable}},
				{at: seedTime.Add(15 * time.Minute), kind: "sweep"},
			},
		},
		{
			name: "generation 5 already ProgressDeadlineExceeded at seed sends nothing even after later events",
			seed: []kube.Deployment{runnerGen5Failed},
			steps: []reducerStep{
				{at: seedTime.Add(15 * time.Second), kind: "sweep"},
				{at: seedTime.Add(1 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen5Failed}},
				{at: seedTime.Add(15 * time.Minute), kind: "sweep"},
				// A subsequent generation increase (6) still triggers normally.
				{at: seedTime.Add(20 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: runnerGen6InFlight}},
				{at: seedTime.Add(20*time.Minute + 10*time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "6"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewDeploymentReducer(DeploymentReducerConfig{
				Debounce:       debounce,
				RolloutTimeout: timeout,
			})
			r.Seed(tt.seed, seedTime)
			runReducerSteps(t, r, tt.steps)
		})
	}
}

type restartOriginCase struct {
	name             string
	originAnnotation string
	restartedAt      string
	annotations      map[string]string
	wantOrigin       string
}

func TestRestartOrigin(t *testing.T) {
	const originKey = "automation-hub.devidence.dev/restart-origin"
	tests := []restartOriginCase{
		{
			name:             "matching timestamp shows origin",
			originAnnotation: originKey,
			restartedAt:      "2026-12-01T10:00:00Z",
			annotations:      map[string]string{originKey: "2026-12-01T10:00:00Z Telegram /restart by @px1"},
			wantOrigin:       "Telegram /restart by @px1",
		},
		{
			name:             "later kubectl rollout restart with new restartedAt shows no origin",
			originAnnotation: originKey,
			restartedAt:      "2026-12-02T08:00:00Z",
			annotations:      map[string]string{originKey: "2026-12-01T10:00:00Z Telegram /restart by @px1"},
			wantOrigin:       "",
		},
		{
			name:             "missing annotation shows no origin",
			originAnnotation: originKey,
			restartedAt:      "2026-12-01T10:00:00Z",
			annotations:      nil,
			wantOrigin:       "",
		},
		{
			name:             "annotation value without a space shows no origin",
			originAnnotation: originKey,
			restartedAt:      "2026-12-01T10:00:00Z",
			annotations:      map[string]string{originKey: "2026-12-01T10:00:00Z"},
			wantOrigin:       "",
		},
		{
			name:             "ArgoCD template without restartedAt shows no origin",
			originAnnotation: originKey,
			restartedAt:      "",
			annotations:      map[string]string{originKey: "2026-12-01T10:00:00Z Telegram /restart by @px1"},
			wantOrigin:       "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRestartOriginCase(t, tt)
		})
	}
}

func runRestartOriginCase(t *testing.T, tt restartOriginCase) {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{
		Debounce:         10 * time.Second,
		RolloutTimeout:   10 * time.Minute,
		OriginAnnotation: tt.originAnnotation,
	})
	seed := makeDeployment("infrastructure", "github-runner", 4, 4, 1, 1, 1, 1, "4", []string{"ghcr.io/example/runner:v1"})
	r.Seed([]kube.Deployment{seed}, t0.Add(-time.Minute))

	inFlight := makeDeployment("infrastructure", "github-runner", 5, 4, 1, 0, 0, 0, "5", []string{"ghcr.io/example/runner:v1"})
	inFlight.RestartedAt = tt.restartedAt
	inFlight.Annotations = tt.annotations
	r.Apply(Event[kube.Deployment]{Type: EventModified, Object: inFlight}, t0)

	started := r.Sweep(t0.Add(10 * time.Second))
	if len(started) != 1 || started[0].Vars["origin"] != tt.wantOrigin {
		t.Fatalf("started = %+v, want origin %q", started, tt.wantOrigin)
	}

	complete := makeDeployment("infrastructure", "github-runner", 5, 5, 1, 1, 1, 1, "5", []string{"ghcr.io/example/runner:v1"})
	complete.RestartedAt = tt.restartedAt
	complete.Annotations = tt.annotations
	done := r.Apply(Event[kube.Deployment]{Type: EventModified, Object: complete}, t0.Add(20*time.Second))
	if len(done) != 1 || done[0].Vars["origin"] != tt.wantOrigin {
		t.Fatalf("completed = %+v, want origin %q", done, tt.wantOrigin)
	}
}

type rolloutDurationCase struct {
	name             string
	seededInFlight   bool
	outcome          string // "started", "completed", "failed", "timed_out"
	elapsed          time.Duration
	wantKey          string
	wantDuration     string
	wantDurationLine string
}

func TestRolloutDuration(t *testing.T) {
	tests := []rolloutDurationCase{
		{
			name:             "completed after 12s carries 12s and ready line",
			outcome:          "completed",
			elapsed:          12 * time.Second,
			wantKey:          KeyWatchCompleted,
			wantDuration:     "12s",
			wantDurationLine: KeyWatchDurationReadyLine,
		},
		{
			name:             "failed after 3 minutes carries 3m0s and failed line",
			outcome:          "failed",
			elapsed:          3 * time.Minute,
			wantKey:          KeyWatchFailed,
			wantDuration:     "3m0s",
			wantDurationLine: KeyWatchDurationFailedLine,
		},
		{
			name:             "seeded generation 7 completion carries no duration",
			seededInFlight:   true,
			outcome:          "completed",
			elapsed:          30 * time.Second,
			wantKey:          KeyWatchCompleted,
			wantDuration:     "",
			wantDurationLine: KeyWatchDurationReadyLine,
		},
		{
			name:         "timed out carries no duration",
			outcome:      "timed_out",
			elapsed:      10 * time.Minute,
			wantKey:      KeyWatchTimedOut,
			wantDuration: "",
		},
		{
			name:         "started carries no duration",
			outcome:      "started",
			elapsed:      10 * time.Second,
			wantKey:      KeyWatchStarted,
			wantDuration: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRolloutDurationCase(t, tt)
		})
	}
}

func runRolloutDurationCase(t *testing.T, tt rolloutDurationCase) {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{
		Debounce:       10 * time.Second,
		RolloutTimeout: 10 * time.Minute,
	})
	var gen int64 = 8
	if tt.seededInFlight {
		gen = 7
		r.Seed([]kube.Deployment{makeDeployment("internal-apps", "hub", 7, 6, 1, 0, 0, 0, "7", []string{"app:v1"})}, t0)
	} else {
		r.Seed([]kube.Deployment{makeDeployment("internal-apps", "hub", 7, 7, 1, 1, 1, 1, "7", []string{"app:v1"})}, t0.Add(-time.Minute))
		r.Apply(Event[kube.Deployment]{Type: EventModified, Object: makeDeployment("internal-apps", "hub", 8, 7, 1, 0, 0, 0, "8", []string{"app:v2"})}, t0)
	}

	msg := triggerDurationOutcome(t, r, gen, t0, tt)
	if msg.Key != tt.wantKey {
		t.Fatalf("key = %q, want %q", msg.Key, tt.wantKey)
	}
	if msg.Vars["duration"] != tt.wantDuration {
		t.Errorf("duration = %q, want %q", msg.Vars["duration"], tt.wantDuration)
	}
	assertDurationLineKey(t, msg.Lines, tt.wantDurationLine)
}

func triggerDurationOutcome(t *testing.T, r *DeploymentReducer, gen int64, t0 time.Time, tt rolloutDurationCase) Message {
	t.Helper()
	at := t0.Add(tt.elapsed)
	var msgs []Message
	switch tt.outcome {
	case "started", "timed_out":
		msgs = r.Sweep(at)
	case "completed":
		d := makeDeployment("internal-apps", "hub", gen, gen, 1, 1, 1, 1, "8", []string{"app:v2"})
		msgs = r.Apply(Event[kube.Deployment]{Type: EventModified, Object: d}, at)
	case "failed":
		d := makeDeployment("internal-apps", "hub", gen, gen, 1, 1, 0, 0, "8", []string{"app:v2"},
			kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"})
		msgs = r.Apply(Event[kube.Deployment]{Type: EventModified, Object: d}, at)
	default:
		t.Fatalf("unknown outcome %q", tt.outcome)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d messages (%+v), want 1", len(msgs), msgs)
	}
	return msgs[0]
}

func assertDurationLineKey(t *testing.T, lines []OptionalLine, wantKey string) {
	t.Helper()
	gotKey := ""
	for _, line := range lines {
		if line.Placeholder == "duration_line" {
			gotKey = line.Key
		}
	}
	if gotKey != wantKey {
		t.Errorf("duration_line key = %q, want %q", gotKey, wantKey)
	}
}

func TestRolloutBaseline(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	key := deploymentKey{namespace: "internal-apps", name: "automation-hub"}

	t.Run("start copies previous object and two bumps keep first baseline", func(t *testing.T) {
		r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
		gen7 := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:1.0.0"})
		r.Seed([]kube.Deployment{gen7}, t0.Add(-time.Minute))

		gen8 := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:1.1.0"})
		r.Apply(Event[kube.Deployment]{Type: EventModified, Object: gen8}, t0)
		assertBaselineGeneration(t, r.state[key].baseline, 7, "ghcr.io/example/hub:1.0.0")

		gen9 := makeDeployment("internal-apps", "automation-hub", 9, 8, 2, 1, 1, 1, "9", []string{"ghcr.io/example/hub:1.2.0"})
		r.Apply(Event[kube.Deployment]{Type: EventModified, Object: gen9}, t0.Add(4*time.Second))
		assertBaselineGeneration(t, r.state[key].baseline, 7, "ghcr.io/example/hub:1.0.0")
	})

	t.Run("seeded in flight has nil baseline", func(t *testing.T) {
		r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
		gen7 := makeDeployment("internal-apps", "automation-hub", 7, 6, 2, 1, 1, 1, "7", []string{"ghcr.io/example/hub:1.0.0"})
		r.Seed([]kube.Deployment{gen7}, t0)
		if r.state[key].baseline != nil {
			t.Errorf("baseline = %+v, want nil for seeded in-flight rollout", r.state[key].baseline)
		}
	})

	t.Run("rollout after completed gets completed object as new baseline", func(t *testing.T) {
		r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
		gen7 := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:1.0.0"})
		r.Seed([]kube.Deployment{gen7}, t0.Add(-time.Minute))

		gen8Done := makeDeployment("internal-apps", "automation-hub", 8, 8, 2, 2, 2, 2, "8", []string{"ghcr.io/example/hub:1.1.0"})
		r.Apply(Event[kube.Deployment]{Type: EventModified, Object: gen8Done}, t0)
		if r.state[key].baseline != nil {
			t.Fatalf("baseline not cleared after terminal message: %+v", r.state[key].baseline)
		}

		gen9 := makeDeployment("internal-apps", "automation-hub", 9, 8, 2, 1, 1, 1, "9", []string{"ghcr.io/example/hub:1.2.0"})
		r.Apply(Event[kube.Deployment]{Type: EventModified, Object: gen9}, t0.Add(time.Minute))
		assertBaselineGeneration(t, r.state[key].baseline, 8, "ghcr.io/example/hub:1.1.0")
	})
}

func assertBaselineGeneration(t *testing.T, baseline *kube.Deployment, wantGen int64, wantImg string) {
	t.Helper()
	if baseline == nil {
		t.Fatal("baseline = nil, want non-nil")
	}
	if baseline.Generation != wantGen || len(baseline.Images) != 1 || baseline.Images[0] != wantImg {
		t.Errorf("baseline = (gen=%d, images=%v), want (gen=%d, images=[%s])",
			baseline.Generation, baseline.Images, wantGen, wantImg)
	}
}

type watchMessagesCausesCase struct {
	name       string
	seed       kube.Deployment
	next       kube.Deployment
	seededOnly bool
	wantImages []Item
	wantCauses []Item
}

func TestWatchMessagesCauses(t *testing.T) {
	stable := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:1.2.0"})

	imgBump := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:1.3.0"})
	restarted := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:1.2.0"})
	restarted.RestartedAt = "2026-12-01T10:00:00Z"
	scaled := makeDeployment("internal-apps", "automation-hub", 8, 7, 3, 2, 2, 2, "8", []string{"ghcr.io/example/hub:1.2.0"})
	seededInFlight := makeDeployment("internal-apps", "automation-hub", 7, 6, 2, 1, 1, 1, "7", []string{"ghcr.io/example/hub:1.2.0"})

	tests := []watchMessagesCausesCase{
		{
			name:       "image bump carries change item and no cause",
			seed:       stable,
			next:       imgBump,
			wantImages: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
			wantCauses: nil,
		},
		{
			name:       "restart carries plain tag and restart cause",
			seed:       stable,
			next:       restarted,
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseRestart}},
		},
		{
			name:       "scale carries plain tag and scaled cause",
			seed:       stable,
			next:       scaled,
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "2", "to": "3"}}},
		},
		{
			name:       "seeded rollout carries plain tags and no causes",
			seed:       seededInFlight,
			seededOnly: true,
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runWatchMessagesCausesCase(t, tt)
		})
	}
}

func runWatchMessagesCausesCase(t *testing.T, tt watchMessagesCausesCase) {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	r.Seed([]kube.Deployment{tt.seed}, t0)

	if tt.seededOnly {
		done := tt.seed
		done.ObservedGeneration = done.Generation
		done.UpdatedReplicas, done.ReadyReplicas, done.AvailableReplicas = done.Replicas, done.Replicas, done.Replicas
		msgs := r.Apply(Event[kube.Deployment]{Type: EventModified, Object: done}, t0.Add(30*time.Second))
		assertSingleMsgItems(t, msgs, KeyWatchCompleted, tt.wantImages, tt.wantCauses)
		return
	}

	r.Apply(Event[kube.Deployment]{Type: EventModified, Object: tt.next}, t0.Add(time.Minute))
	started := r.Sweep(t0.Add(time.Minute + 10*time.Second))
	assertSingleMsgItems(t, started, KeyWatchStarted, tt.wantImages, tt.wantCauses)

	done := tt.next
	done.ObservedGeneration = done.Generation
	done.UpdatedReplicas, done.ReadyReplicas, done.AvailableReplicas = done.Replicas, done.Replicas, done.Replicas
	completed := r.Apply(Event[kube.Deployment]{Type: EventModified, Object: done}, t0.Add(time.Minute+20*time.Second))
	assertSingleMsgItems(t, completed, KeyWatchCompleted, tt.wantImages, tt.wantCauses)
}

func assertSingleMsgItems(t *testing.T, msgs []Message, wantKey string, wantImages, wantCauses []Item) {
	t.Helper()
	if len(msgs) != 1 || msgs[0].Key != wantKey {
		t.Fatalf("msgs = %+v, want single %s", msgs, wantKey)
	}
	if !reflect.DeepEqual(msgs[0].Images, wantImages) {
		t.Errorf("Images = %+v, want %+v", msgs[0].Images, wantImages)
	}
	if !reflect.DeepEqual(msgs[0].Causes, wantCauses) {
		t.Errorf("Causes = %+v, want %+v", msgs[0].Causes, wantCauses)
	}
}

func TestConfigMapOnlyNoMessage(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	dep := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:1.2.0"})
	r.Seed([]kube.Deployment{dep}, t0)

	// A ConfigMap change alone does not bump the Deployment generation.
	if msgs := r.Apply(Event[kube.Deployment]{Type: EventModified, Object: dep}, t0.Add(time.Minute)); len(msgs) != 0 {
		t.Fatalf("Apply() emitted %+v, want none", msgs)
	}
	if msgs := r.Sweep(t0.Add(2 * time.Minute)); len(msgs) != 0 {
		t.Fatalf("Sweep() emitted %+v, want none", msgs)
	}
}

func TestHelmChecksumTemplateLine(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	stable := makeDeployment("internal-apps", "automation-hub", 7, 7, 2, 2, 2, 2, "7", []string{"ghcr.io/example/hub:1.2.0"})
	r.Seed([]kube.Deployment{stable}, t0)

	// A Helm chart pod-template checksum annotation bumps generation without changing image, replicas or restartedAt.
	checksumRollout := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:1.2.0"})
	r.Apply(Event[kube.Deployment]{Type: EventModified, Object: checksumRollout}, t0.Add(time.Minute))
	msgs := r.Sweep(t0.Add(time.Minute + 10*time.Second))
	assertSingleMsgItems(t, msgs, KeyWatchStarted,
		[]Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
		[]Item{{Key: KeyWatchCauseTemplate}},
	)

	messenger := &fakeHTMLMessenger{}
	notifier := NewCatalogNotifier(mustCatalog(t, nil), messenger, "123", zap.NewNop())
	if err := notifier.Notify(msgs[0]); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	if len(messenger.sent) != 1 || !strings.Contains(messenger.sent[0].text, "🧩 Pod template changed") {
		t.Errorf("rendered message = %+v, want 🧩 Pod template changed", messenger.sent)
	}
}

func TestSurgeNotCompleteThenFails(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	gen1 := makeDeployment("internal-apps", "hub", 1, 1, 1, 1, 1, 1, "1", []string{"app:v1"})
	r.Seed([]kube.Deployment{gen1}, t0.Add(-time.Minute))

	surge := makeDeployment("internal-apps", "hub", 2, 2, 1, 1, 1, 1, "2", []string{"app:v2"})
	surge.StatusReplicas = 2
	failed := makeDeployment("internal-apps", "hub", 2, 2, 1, 1, 0, 0, "2", []string{"app:v2"},
		kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"})

	steps := []reducerStep{
		{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: surge}},
		{at: t0.Add(10 * time.Second), kind: "sweep", wantKeys: []string{KeyWatchStarted}, wantRev: "2"},
		{at: t0.Add(5 * time.Minute), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: failed}, wantKeys: []string{KeyWatchFailed}, wantRev: "2"},
	}
	runReducerSteps(t, r, steps)
}

func TestStaleProgressDeadlineCondition(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	staleCond := kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"}
	gen1Failed := makeDeployment("internal-apps", "hub", 1, 1, 1, 1, 0, 0, "1", []string{"app:v1"}, staleCond)
	gen2Stale := makeDeployment("internal-apps", "hub", 2, 1, 1, 1, 0, 0, "2", []string{"app:v2"}, staleCond)
	gen2Healthy := makeDeployment("internal-apps", "hub", 2, 2, 1, 1, 1, 1, "2", []string{"app:v2"})

	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	r.Seed([]kube.Deployment{gen1Failed}, t0.Add(-time.Minute))

	steps := []reducerStep{
		{at: t0, kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: gen2Stale}},
		{at: t0.Add(30 * time.Second), kind: "apply", ev: Event[kube.Deployment]{Type: EventModified, Object: gen2Healthy}, wantKeys: []string{KeyWatchCompleted}, wantRev: "2"},
	}
	runReducerSteps(t, r, steps)
}

type deploymentRelistCase struct {
	name         string
	initialSeed  []kube.Deployment
	beforeRelist []Event[kube.Deployment]
	relistSeed   []kube.Deployment
	wantKeys     []string
	wantDuration string
}

func TestDeploymentReducerRelist(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	failCond := kube.DeploymentCondition{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded"}

	stable7 := makeDeployment("internal-apps", "hub", 7, 7, 1, 1, 1, 1, "7", []string{"app:v1"})
	inFlight8 := makeDeployment("internal-apps", "hub", 8, 7, 1, 0, 0, 0, "8", []string{"app:v2"})
	done8 := makeDeployment("internal-apps", "hub", 8, 8, 1, 1, 1, 1, "8", []string{"app:v2"})
	failed8 := makeDeployment("internal-apps", "hub", 8, 8, 1, 1, 0, 0, "8", []string{"app:v2"}, failCond)
	unknown9 := makeDeployment("internal-apps", "new-app", 9, 9, 1, 1, 1, 1, "9", []string{"new:v1"})

	tests := []deploymentRelistCase{
		{
			name:         "rollout completed in the gap",
			initialSeed:  []kube.Deployment{stable7},
			beforeRelist: []Event[kube.Deployment]{{Type: EventModified, Object: inFlight8}},
			relistSeed:   []kube.Deployment{done8},
			wantKeys:     []string{KeyWatchCompleted},
			wantDuration: "30s",
		},
		{
			name:         "rollout failed in the gap",
			initialSeed:  []kube.Deployment{stable7},
			beforeRelist: []Event[kube.Deployment]{{Type: EventModified, Object: inFlight8}},
			relistSeed:   []kube.Deployment{failed8},
			wantKeys:     []string{KeyWatchFailed},
			wantDuration: "30s",
		},
		{
			name:         "new generation completed in the gap omits duration",
			initialSeed:  []kube.Deployment{stable7},
			relistSeed:   []kube.Deployment{done8},
			wantKeys:     []string{KeyWatchCompleted},
			wantDuration: "",
		},
		{
			name:        "new generation still in flight in the gap omits duration when completed later",
			initialSeed: []kube.Deployment{stable7},
			relistSeed:  []kube.Deployment{inFlight8},
		},
		{
			name:        "unknown deployment in relist is recorded silently",
			initialSeed: []kube.Deployment{stable7},
			relistSeed:  []kube.Deployment{stable7, unknown9},
		},
		{
			name:        "unchanged deployment in relist stays silent",
			initialSeed: []kube.Deployment{stable7},
			relistSeed:  []kube.Deployment{stable7},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runDeploymentRelistCase(t, t0, tt)
		})
	}
}

func runDeploymentRelistCase(t *testing.T, t0 time.Time, tt deploymentRelistCase) {
	t.Helper()
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	if msgs := r.Seed(tt.initialSeed, t0.Add(-time.Minute)); len(msgs) != 0 {
		t.Fatalf("first Seed() emitted %+v, want nil", msgs)
	}
	for _, ev := range tt.beforeRelist {
		r.Apply(ev, t0)
	}
	got := r.Seed(tt.relistSeed, t0.Add(30*time.Second))
	assertMessageKeys(t, 0, got, tt.wantKeys)
	if len(got) == 1 && got[0].Vars["duration"] != tt.wantDuration {
		t.Errorf("duration = %q, want %q", got[0].Vars["duration"], tt.wantDuration)
	}
	if tt.name == "new generation still in flight in the gap omits duration when completed later" {
		done := tt.relistSeed[0]
		done.ObservedGeneration = done.Generation
		done.StatusReplicas, done.UpdatedReplicas, done.ReadyReplicas, done.AvailableReplicas = done.Replicas, done.Replicas, done.Replicas, done.Replicas
		later := r.Apply(Event[kube.Deployment]{Type: EventModified, Object: done}, t0.Add(time.Minute))
		assertMessageKeys(t, 1, later, []string{KeyWatchCompleted})
		if later[0].Vars["duration"] != "" {
			t.Errorf("later duration = %q, want empty", later[0].Vars["duration"])
		}
	}
}

func TestDeploymentReducerRelistDropsMissing(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := NewDeploymentReducer(DeploymentReducerConfig{Debounce: 10 * time.Second, RolloutTimeout: 10 * time.Minute})
	inFlight := makeDeployment("internal-apps", "hub", 8, 7, 1, 0, 0, 0, "8", []string{"app:v1"})
	r.Seed([]kube.Deployment{inFlight}, t0)
	if msgs := r.Seed(nil, t0.Add(time.Minute)); len(msgs) != 0 {
		t.Fatalf("relist Seed(nil) emitted %+v, want nil", msgs)
	}
	if msgs := r.Sweep(t0.Add(20 * time.Minute)); len(msgs) != 0 {
		t.Fatalf("Sweep() after missing deployment emitted %+v, want nil", msgs)
	}
}
