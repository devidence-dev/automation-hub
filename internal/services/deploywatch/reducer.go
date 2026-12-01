package deploywatch

import (
	"cmp"
	"slices"
	"time"

	"automation-hub/internal/services/kube"
)

// Catalog message keys emitted by DeploymentReducer.
const (
	KeyWatchStarted   = "watch.started"
	KeyWatchCompleted = "watch.completed"
	KeyWatchFailed    = "watch.failed"
	KeyWatchTimedOut  = "watch.timed_out"
)

const (
	conditionTypeProgressing       = "Progressing"
	reasonProgressDeadlineExceeded = "ProgressDeadlineExceeded"
)

// DeploymentReducerConfig holds the rollout timing settings from configuration.
type DeploymentReducerConfig struct {
	Debounce       time.Duration
	RolloutTimeout time.Duration
}

type deploymentKey struct {
	namespace string
	name      string
}

type rolloutState struct {
	namespace     string
	name          string
	generation    int64
	revision      string
	images        string
	startedAt     time.Time
	debounceUntil time.Time
	reportedStart bool
	terminal      bool
	inFlight      bool
}

// DeploymentReducer is a pure state machine that tracks Kubernetes Deployment rollouts
// and produces catalog Messages for started, completed, failed and timed out outcomes.
type DeploymentReducer struct {
	debounce       time.Duration
	rolloutTimeout time.Duration
	state          map[deploymentKey]*rolloutState
}

// NewDeploymentReducer builds a DeploymentReducer with the configured debounce and timeout.
func NewDeploymentReducer(cfg DeploymentReducerConfig) *DeploymentReducer {
	return &DeploymentReducer{
		debounce:       cfg.Debounce,
		rolloutTimeout: cfg.RolloutTimeout,
		state:          make(map[deploymentKey]*rolloutState),
	}
}

// Seed records initial or relisted Deployment state silently without emitting any messages.
// A rollout already in progress at seed time has reportedStart=true (so it never sends started)
// and startedAt=now (so rollout_timeout counts from seed time). A Deployment already at
// ProgressDeadlineExceeded or already RolloutComplete is marked terminal and sends nothing.
func (r *DeploymentReducer) Seed(items []kube.Deployment, now time.Time) {
	next := make(map[deploymentKey]*rolloutState, len(items))
	for _, d := range items {
		key := deploymentKey{namespace: d.Namespace, name: d.Name}
		if prev, ok := r.state[key]; ok && prev.generation == d.Generation {
			cp := *prev
			cp.revision = deploymentRevision(d)
			cp.images = formatImages(d.Images)
			if !cp.terminal && (progressDeadlineExceeded(d) || d.RolloutComplete()) {
				cp.terminal = true
				cp.inFlight = false
				cp.reportedStart = true
			}
			next[key] = &cp
			continue
		}
		next[key] = seedDeploymentState(d, now)
	}
	r.state = next
}

func seedDeploymentState(d kube.Deployment, now time.Time) *rolloutState {
	st := &rolloutState{
		namespace:     d.Namespace,
		name:          d.Name,
		generation:    d.Generation,
		revision:      deploymentRevision(d),
		images:        formatImages(d.Images),
		reportedStart: true,
	}
	if progressDeadlineExceeded(d) || d.RolloutComplete() {
		st.terminal = true
		st.inFlight = false
		return st
	}
	st.startedAt = now
	st.inFlight = true
	st.terminal = false
	return st
}

// Apply transitions the state of one Deployment for a watch event and returns any
// immediate terminal messages (completed or failed).
func (r *DeploymentReducer) Apply(ev Event[kube.Deployment], now time.Time) []Message {
	if ev.Type == EventBookmark {
		return nil
	}
	d := ev.Object
	key := deploymentKey{namespace: d.Namespace, name: d.Name}
	if ev.Type == EventDeleted {
		delete(r.state, key)
		return nil
	}

	st, exists := r.state[key]
	if !exists {
		return r.applyNew(key, d, now)
	}
	if d.Generation < st.generation {
		return nil
	}
	if d.Generation > st.generation {
		st.generation = d.Generation
		st.revision = deploymentRevision(d)
		st.images = formatImages(d.Images)
		st.startedAt = now
		st.debounceUntil = now.Add(r.debounce)
		st.reportedStart = false
		st.terminal = false
		st.inFlight = true
		return r.checkTerminal(st, d)
	}

	st.revision = deploymentRevision(d)
	st.images = formatImages(d.Images)
	if !st.inFlight || st.terminal {
		return nil
	}
	return r.checkTerminal(st, d)
}

func (r *DeploymentReducer) applyNew(key deploymentKey, d kube.Deployment, now time.Time) []Message {
	st := &rolloutState{
		namespace:  d.Namespace,
		name:       d.Name,
		generation: d.Generation,
		revision:   deploymentRevision(d),
		images:     formatImages(d.Images),
	}
	r.state[key] = st
	if progressDeadlineExceeded(d) {
		st.reportedStart = true
		st.terminal = true
		return []Message{r.message(KeyWatchFailed, st)}
	}
	if d.RolloutComplete() {
		st.reportedStart = true
		st.terminal = true
		return nil
	}
	st.startedAt = now
	st.debounceUntil = now.Add(r.debounce)
	st.inFlight = true
	return nil
}

func (r *DeploymentReducer) checkTerminal(st *rolloutState, d kube.Deployment) []Message {
	if progressDeadlineExceeded(d) {
		st.terminal = true
		st.inFlight = false
		return []Message{r.message(KeyWatchFailed, st)}
	}
	if d.RolloutComplete() {
		st.terminal = true
		st.inFlight = false
		return []Message{r.message(KeyWatchCompleted, st)}
	}
	return nil
}

// Sweep evaluates time-based outcomes (debounced rollout started and rollout timed out)
// for all tracked Deployments at timestamp now.
func (r *DeploymentReducer) Sweep(now time.Time) []Message {
	keys := make([]deploymentKey, 0, len(r.state))
	for k := range r.state {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b deploymentKey) int {
		if c := cmp.Compare(a.namespace, b.namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})

	var msgs []Message
	for _, k := range keys {
		st := r.state[k]
		if !st.inFlight || st.terminal {
			continue
		}
		if now.Sub(st.startedAt) >= r.rolloutTimeout {
			st.terminal = true
			st.inFlight = false
			msgs = append(msgs, r.timedOutMessage(st))
			continue
		}
		if !st.reportedStart && !now.Before(st.debounceUntil) {
			st.reportedStart = true
			msgs = append(msgs, r.message(KeyWatchStarted, st))
		}
	}
	return msgs
}

func (r *DeploymentReducer) message(key string, st *rolloutState) Message {
	return Message{
		Key: key,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  st.namespace,
			"deployment": st.name,
			"revision":   st.revision,
			"images":     st.images,
		}),
	}
}

func (r *DeploymentReducer) timedOutMessage(st *rolloutState) Message {
	return Message{
		Key: KeyWatchTimedOut,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  st.namespace,
			"deployment": st.name,
			"revision":   st.revision,
			"images":     st.images,
			"timeout":    r.rolloutTimeout.String(),
		}),
	}
}

func progressDeadlineExceeded(d kube.Deployment) bool {
	for _, c := range d.Conditions {
		if c.Type == conditionTypeProgressing && c.Reason == reasonProgressDeadlineExceeded {
			return true
		}
	}
	return false
}
