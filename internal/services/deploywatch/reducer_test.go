package deploywatch

import (
	"testing"
	"time"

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
	if step.wantRev != "" && first.Vars["revision"] != step.wantRev {
		t.Errorf("step %d revision = %q, want %q", i, first.Vars["revision"], step.wantRev)
	}
	if step.wantImgs != "" && first.Vars["images"] != step.wantImgs {
		t.Errorf("step %d images = %q, want %q", i, first.Vars["images"], step.wantImgs)
	}
	if step.wantTO != "" && first.Vars["timeout"] != step.wantTO {
		t.Errorf("step %d timeout = %q, want %q", i, first.Vars["timeout"], step.wantTO)
	}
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
