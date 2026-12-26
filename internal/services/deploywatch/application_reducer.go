package deploywatch

import (
	"strings"
	"time"

	"automation-hub/internal/services/kube"
)

// Catalog message keys emitted by ApplicationReducer.
const (
	KeyApplicationSyncFailed   = "application.sync_failed"
	KeyApplicationDegraded     = "application.degraded"
	KeyApplicationRevisionLine = "application.revision_line"
)

const (
	operationPhaseFailed = "Failed"
	operationPhaseError  = "Error"
	healthStatusDegraded = "Degraded"

	gitSHALength      = 40
	gitShortSHALength = 7
)

type applicationKey struct {
	namespace string
	name      string
}

type failedOperation struct {
	startedAt string
	phase     string
}

type applicationState struct {
	lastFailed failedOperation
	degraded   bool
}

// ApplicationReducer is a pure state machine that tracks ArgoCD Application sync failures
// and Degraded health transitions without emitting recovery messages.
type ApplicationReducer struct {
	seeded bool
	state  map[applicationKey]*applicationState
}

// NewApplicationReducer builds an empty ApplicationReducer.
func NewApplicationReducer() *ApplicationReducer {
	return &ApplicationReducer{
		state: make(map[applicationKey]*applicationState),
	}
}

// Seed records initial or relisted Application state. The first seed stays silent for everything.
// On a later seed (relist after 410), already-known Applications go through the same transition
// logic as a watch event and return their messages, unknown Applications are recorded silently,
// and missing Applications are dropped.
func (r *ApplicationReducer) Seed(items []kube.Application, _ time.Time) []Message {
	firstSeed := !r.seeded
	r.seeded = true
	next := make(map[applicationKey]*applicationState, len(items))
	var msgs []Message
	for _, app := range items {
		key := applicationKey{namespace: app.Namespace, name: app.Name}
		prev, exists := r.state[key]
		if firstSeed || !exists {
			next[key] = seedApplicationState(app)
			continue
		}
		msgs = append(msgs, applyApplicationState(prev, app)...)
		next[key] = prev
	}
	r.state = next
	return msgs
}

func seedApplicationState(app kube.Application) *applicationState {
	st := &applicationState{
		degraded: app.HealthStatus == healthStatusDegraded,
	}
	if isFailedOperation(app.OperationPhase) {
		st.lastFailed = failedOperation{
			startedAt: app.OperationStartedAt,
			phase:     app.OperationPhase,
		}
	}
	return st
}

// Apply transitions the state of one Application for a watch event and returns any
// sync failure or Degraded transition messages.
func (r *ApplicationReducer) Apply(ev Event[kube.Application], _ time.Time) []Message {
	if ev.Type == EventBookmark {
		return nil
	}
	app := ev.Object
	key := applicationKey{namespace: app.Namespace, name: app.Name}
	if ev.Type == EventDeleted {
		delete(r.state, key)
		return nil
	}

	st := r.state[key]
	if st == nil {
		st = &applicationState{}
		r.state[key] = st
	}
	return applyApplicationState(st, app)
}

func applyApplicationState(st *applicationState, app kube.Application) []Message {
	var msgs []Message
	if msg, ok := checkSyncFailed(st, app); ok {
		msgs = append(msgs, msg)
	}
	if msg, ok := checkHealthDegraded(st, app); ok {
		msgs = append(msgs, msg)
	}
	return msgs
}

// Sweep returns nothing because Application notifications are event-driven, not time-based.
func (r *ApplicationReducer) Sweep(_ time.Time) []Message {
	return nil
}

func checkSyncFailed(st *applicationState, app kube.Application) (Message, bool) {
	if !isFailedOperation(app.OperationPhase) {
		return Message{}, false
	}
	op := failedOperation{
		startedAt: app.OperationStartedAt,
		phase:     app.OperationPhase,
	}
	if st.lastFailed == op {
		return Message{}, false
	}
	st.lastFailed = op
	return applicationMessage(KeyApplicationSyncFailed, app), true
}

func checkHealthDegraded(st *applicationState, app kube.Application) (Message, bool) {
	isDegraded := app.HealthStatus == healthStatusDegraded
	wasDegraded := st.degraded
	st.degraded = isDegraded
	if !isDegraded || wasDegraded {
		return Message{}, false
	}
	return applicationMessage(KeyApplicationDegraded, app), true
}

func isFailedOperation(phase string) bool {
	return phase == operationPhaseFailed || phase == operationPhaseError
}

func applicationMessage(key string, app kube.Application) Message {
	return Message{
		Key: key,
		Vars: dropEmptyVars(map[string]string{
			"namespace":   app.Namespace,
			"application": app.Name,
			"revision":    applicationRevision(app),
		}),
		Lines: []OptionalLine{
			{Placeholder: "revision_line", Key: KeyApplicationRevisionLine, Var: "revision"},
		},
	}
}

// applicationRevision selects the first non-empty revision from the fallback chain:
// syncResult.revision, last of syncResult.revisions, sync.revision, last of sync.revisions.
// A 40-character hex commit SHA is shortened to 7 characters; any other value is kept as is.
func applicationRevision(app kube.Application) string {
	candidates := [4]string{
		app.SyncResultRevision,
		lastElement(app.SyncResultRevisions),
		app.SyncRevision,
		lastElement(app.SyncRevisions),
	}
	for _, c := range candidates {
		if rev := strings.TrimSpace(c); rev != "" {
			return shortenRevision(rev)
		}
	}
	return ""
}

func lastElement(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[len(items)-1]
}

func shortenRevision(rev string) string {
	if isHex40(rev) {
		return rev[:gitShortSHALength]
	}
	return rev
}

func isHex40(s string) bool {
	if len(s) != gitSHALength {
		return false
	}
	for i := range len(s) {
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
