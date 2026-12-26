package deploywatch

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"automation-hub/internal/services/kube"
)

// Catalog message keys emitted by DeploymentReducer and rendered by CatalogNotifier.
const (
	KeyWatchStarted                 = "watch.started"
	KeyWatchCompleted               = "watch.completed"
	KeyWatchFailed                  = "watch.failed"
	KeyWatchTimedOut                = "watch.timed_out"
	KeyWatchOriginLine              = "watch.origin_line"
	KeyWatchDurationReadyLine       = "watch.duration_ready_line"
	KeyWatchDurationFailedLine      = "watch.duration_failed_line"
	KeyWatchImageTag                = "watch.image_tag"
	KeyWatchImageChange             = "watch.image_change"
	KeyWatchImageSeparator          = "watch.image_separator"
	KeyWatchCauseRestart            = "watch.cause_restart"
	KeyWatchCauseScaled             = "watch.cause_scaled"
	KeyWatchCauseTemplate           = "watch.cause_template"
	KeyWatchSummaryHeader           = "watch.summary.header"
	KeyWatchSummaryStarted          = "watch.summary.started"
	KeyWatchSummaryCompleted        = "watch.summary.completed"
	KeyWatchSummaryFailed           = "watch.summary.failed"
	KeyWatchSummaryTimedOut         = "watch.summary.timed_out"
	KeyWatchSummaryCompletedPart    = "watch.summary.completed_part"
	KeyWatchSummaryInProgressPart   = "watch.summary.in_progress_part"
	KeyWatchSummaryFailedPart       = "watch.summary.failed_part"
	KeyWatchSummaryTimedOutPart     = "watch.summary.timed_out_part"
	KeyWatchSummaryChangesPart      = "watch.summary.changes_part"
	KeyWatchSummaryDurationPart     = "watch.summary.duration_part"
	KeyWatchSummaryCauseRestart     = "watch.summary.cause_restart"
	KeyWatchSummaryCauseTemplate    = "watch.summary.cause_template"
	KeyWatchSummaryCauseScaled      = "watch.summary.cause_scaled"
	KeyWatchSummaryIconSeparator    = "watch.summary.icon_separator"
	KeyWatchSummarySegmentSeparator = "watch.summary.segment_separator"
)

const (
	conditionTypeProgressing       = "Progressing"
	reasonProgressDeadlineExceeded = "ProgressDeadlineExceeded"
)

// DeploymentReducerConfig holds the rollout timing and annotation settings from configuration.
type DeploymentReducerConfig struct {
	Debounce         time.Duration
	RolloutTimeout   time.Duration
	OriginAnnotation string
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
	origin        string
	current       kube.Deployment
	baseline      *kube.Deployment
	startedAt     time.Time
	startObserved bool
	debounceUntil time.Time
	reportedStart bool
	terminal      bool
	inFlight      bool
}

// DeploymentReducer is a pure state machine that tracks Kubernetes Deployment rollouts
// and produces catalog Messages for started, completed, failed and timed out outcomes.
type DeploymentReducer struct {
	debounce         time.Duration
	rolloutTimeout   time.Duration
	originAnnotation string
	seeded           bool
	state            map[deploymentKey]*rolloutState
}

// NewDeploymentReducer builds a DeploymentReducer with the configured debounce, timeout and origin annotation key.
func NewDeploymentReducer(cfg DeploymentReducerConfig) *DeploymentReducer {
	return &DeploymentReducer{
		debounce:         cfg.Debounce,
		rolloutTimeout:   cfg.RolloutTimeout,
		originAnnotation: cfg.OriginAnnotation,
		state:            make(map[deploymentKey]*rolloutState),
	}
}

// Seed records initial or relisted Deployment state. The first seed is silent for everything.
// On a later seed (relist after 410), already-known Deployments go through the same transition
// logic as a watch event and return their messages (with startObserved=false when a new generation
// is first seen on the relist), unknown Deployments are recorded silently, and missing Deployments
// are dropped.
func (r *DeploymentReducer) Seed(items []kube.Deployment, now time.Time) []Message {
	firstSeed := !r.seeded
	r.seeded = true
	next := make(map[deploymentKey]*rolloutState, len(items))
	var msgs []Message
	for _, d := range items {
		key := deploymentKey{namespace: d.Namespace, name: d.Name}
		prev, exists := r.state[key]
		if firstSeed || !exists {
			next[key] = r.seedDeploymentState(d, now)
			continue
		}
		st, out := r.relistDeployment(prev, d, now)
		next[key] = st
		msgs = append(msgs, out...)
	}
	r.state = next
	return msgs
}

func (r *DeploymentReducer) relistDeployment(prev *rolloutState, d kube.Deployment, now time.Time) (*rolloutState, []Message) {
	if d.Generation < prev.generation {
		return prev, nil
	}
	if d.Generation > prev.generation {
		return prev, r.applyGenerationBump(prev, d, now, false)
	}
	prev.revision = deploymentRevision(d)
	prev.origin = r.originOf(d)
	prev.current = *cloneDeployment(d)
	if !prev.inFlight || prev.terminal {
		return prev, nil
	}
	return prev, r.checkTerminal(prev, d, now)
}

func (r *DeploymentReducer) seedDeploymentState(d kube.Deployment, now time.Time) *rolloutState {
	st := &rolloutState{
		namespace:     d.Namespace,
		name:          d.Name,
		generation:    d.Generation,
		revision:      deploymentRevision(d),
		origin:        r.originOf(d),
		current:       *cloneDeployment(d),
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
		return r.applyGenerationBump(st, d, now, true)
	}

	st.revision = deploymentRevision(d)
	st.origin = r.originOf(d)
	st.current = *cloneDeployment(d)
	if !st.inFlight || st.terminal {
		return nil
	}
	return r.checkTerminal(st, d, now)
}

func (r *DeploymentReducer) applyGenerationBump(st *rolloutState, d kube.Deployment, now time.Time, startObserved bool) []Message {
	if !st.inFlight {
		st.baseline = cloneDeployment(st.current)
	}
	st.generation = d.Generation
	st.revision = deploymentRevision(d)
	st.origin = r.originOf(d)
	st.current = *cloneDeployment(d)
	st.startedAt = now
	st.startObserved = startObserved
	st.debounceUntil = now.Add(r.debounce)
	st.reportedStart = false
	st.terminal = false
	st.inFlight = true
	return r.checkTerminal(st, d, now)
}

func (r *DeploymentReducer) applyNew(key deploymentKey, d kube.Deployment, now time.Time) []Message {
	st := &rolloutState{
		namespace:  d.Namespace,
		name:       d.Name,
		generation: d.Generation,
		revision:   deploymentRevision(d),
		origin:     r.originOf(d),
		current:    *cloneDeployment(d),
	}
	r.state[key] = st
	if progressDeadlineExceeded(d) {
		st.reportedStart = true
		st.terminal = true
		return []Message{r.terminalMessage(KeyWatchFailed, KeyWatchDurationFailedLine, st, now)}
	}
	if d.RolloutComplete() {
		st.reportedStart = true
		st.terminal = true
		return nil
	}
	st.startedAt = now
	st.startObserved = true
	st.debounceUntil = now.Add(r.debounce)
	st.inFlight = true
	return nil
}

func (r *DeploymentReducer) checkTerminal(st *rolloutState, d kube.Deployment, now time.Time) []Message {
	if progressDeadlineExceeded(d) {
		msg := r.terminalMessage(KeyWatchFailed, KeyWatchDurationFailedLine, st, now)
		st.terminal = true
		st.inFlight = false
		st.baseline = nil
		return []Message{msg}
	}
	if d.RolloutComplete() {
		msg := r.terminalMessage(KeyWatchCompleted, KeyWatchDurationReadyLine, st, now)
		st.terminal = true
		st.inFlight = false
		st.baseline = nil
		return []Message{msg}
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
			msg := r.timedOutMessage(st)
			st.terminal = true
			st.inFlight = false
			st.baseline = nil
			msgs = append(msgs, msg)
			continue
		}
		if !st.reportedStart && !now.Before(st.debounceUntil) {
			st.reportedStart = true
			msgs = append(msgs, r.startedMessage(st))
		}
	}
	return msgs
}

func (r *DeploymentReducer) startedMessage(st *rolloutState) Message {
	images, causes := changeCauses(st.baseline, st.current)
	return Message{
		Key: KeyWatchStarted,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  st.namespace,
			"deployment": st.name,
			"revision":   st.revision,
			"origin":     st.origin,
		}),
		Images: images,
		Causes: causes,
		Lines: []OptionalLine{
			{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
		},
	}
}

func (r *DeploymentReducer) terminalMessage(key, durationLineKey string, st *rolloutState, now time.Time) Message {
	images, causes := changeCauses(st.baseline, st.current)
	duration := ""
	if st.startObserved {
		duration = formatDuration(st.startedAt, now)
	}
	return Message{
		Key: key,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  st.namespace,
			"deployment": st.name,
			"revision":   st.revision,
			"origin":     st.origin,
			"duration":   duration,
		}),
		Images: images,
		Causes: causes,
		Lines: []OptionalLine{
			{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
			{Placeholder: "duration_line", Key: durationLineKey, Var: "duration"},
		},
	}
}

func (r *DeploymentReducer) timedOutMessage(st *rolloutState) Message {
	images, causes := changeCauses(st.baseline, st.current)
	return Message{
		Key: KeyWatchTimedOut,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  st.namespace,
			"deployment": st.name,
			"revision":   st.revision,
			"timeout":    r.rolloutTimeout.String(),
			"origin":     st.origin,
		}),
		Images: images,
		Causes: causes,
		Lines: []OptionalLine{
			{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
		},
	}
}

func (r *DeploymentReducer) originOf(d kube.Deployment) string {
	return extractOrigin(d, r.originAnnotation)
}

// extractOrigin returns the restart origin only when the configured annotation splits at the
// first space into a timestamp equal to d.RestartedAt and a non-empty origin string.
func extractOrigin(d kube.Deployment, annotationKey string) string {
	if annotationKey == "" || d.RestartedAt == "" {
		return ""
	}
	raw := d.Annotations[annotationKey]
	if raw == "" {
		return ""
	}
	ts, origin, ok := strings.Cut(raw, " ")
	if !ok || ts != d.RestartedAt {
		return ""
	}
	return strings.TrimSpace(origin)
}

func formatDuration(start, end time.Time) string {
	d := end.Sub(start).Round(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String()
}

func cloneDeployment(d kube.Deployment) *kube.Deployment {
	cp := d
	cp.Annotations = maps.Clone(d.Annotations)
	cp.Images = slices.Clone(d.Images)
	cp.Containers = slices.Clone(d.Containers)
	cp.Conditions = slices.Clone(d.Conditions)
	return &cp
}

func progressDeadlineExceeded(d kube.Deployment) bool {
	if d.ObservedGeneration < d.Generation {
		return false
	}
	for _, c := range d.Conditions {
		if c.Type == conditionTypeProgressing && c.Reason == reasonProgressDeadlineExceeded {
			return true
		}
	}
	return false
}
