package deploywatch

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type publishOp struct {
	op     string
	chatID string
	id     int
	text   string
	err    error
}

type recordingPublisher struct {
	mu       sync.Mutex
	nextID   int
	ops      []publishOp
	editErrs []error
	sendErrs []error
}

func (p *recordingPublisher) SendHTMLMessage(chatID, text string) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var err error
	if len(p.sendErrs) > 0 {
		err = p.sendErrs[0]
		p.sendErrs = p.sendErrs[1:]
	}
	if err != nil {
		p.ops = append(p.ops, publishOp{op: "send", chatID: chatID, text: text, err: err})
		return 0, err
	}
	p.nextID++
	id := p.nextID
	p.ops = append(p.ops, publishOp{op: "send", chatID: chatID, id: id, text: text})
	return id, nil
}

func (p *recordingPublisher) EditHTML(chatID string, messageID int, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	var err error
	if len(p.editErrs) > 0 {
		err = p.editErrs[0]
		p.editErrs = p.editErrs[1:]
	}
	p.ops = append(p.ops, publishOp{op: "edit", chatID: chatID, id: messageID, text: text, err: err})
	return err
}

func (p *recordingPublisher) snapshot() []publishOp {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ops)
}

func (p *recordingPublisher) lastText() string {
	ops := p.snapshot()
	for i := len(ops) - 1; i >= 0; i-- {
		if ops[i].err == nil {
			return ops[i].text
		}
	}
	return ""
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// testRolloutTimeout and testPollInterval stand in for the deployment_watch defaults the wiring uses
// to derive MaxHold (rollout_timeout plus poll_interval).
const (
	testRolloutTimeout = 10 * time.Minute
	testPollInterval   = 15 * time.Second
)

func newTestGrouping(t *testing.T, clock *fakeClock, pub *recordingPublisher, window time.Duration, logger *zap.Logger) Notifier {
	t.Helper()
	return newTestGroupingHold(t, clock, pub, window, testRolloutTimeout+testPollInterval, logger)
}

func newTestGroupingHold(t *testing.T, clock *fakeClock, pub *recordingPublisher, window, maxHold time.Duration, logger *zap.Logger) Notifier {
	t.Helper()
	cat := mustCatalog(t, nil)
	base := NewCatalogNotifier(cat, pub, "chat-1", logger)
	return NewGroupingNotifier(base, pub, GroupingConfig{
		ChatID:  "chat-1",
		Window:  window,
		MaxHold: maxHold,
		Now:     clock.Now,
		Logger:  logger,
	})
}

func startedMsg(ns, deploy, rev string, images []Item, causes []Item, origin string) Message {
	return Message{
		Key: KeyWatchStarted,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  ns,
			"deployment": deploy,
			"revision":   rev,
			"origin":     origin,
		}),
		Images: images,
		Causes: causes,
		Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
	}
}

func completedMsg(ns, deploy, rev, duration string, images []Item, causes []Item, origin string) Message {
	return Message{
		Key: KeyWatchCompleted,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  ns,
			"deployment": deploy,
			"revision":   rev,
			"duration":   duration,
			"origin":     origin,
		}),
		Images: images,
		Causes: causes,
		Lines: []OptionalLine{
			{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
			{Placeholder: "duration_line", Key: KeyWatchDurationReadyLine, Var: "duration"},
		},
	}
}

func failedMsg(ns, deploy, rev, duration string, images []Item, causes []Item) Message {
	return Message{
		Key: KeyWatchFailed,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  ns,
			"deployment": deploy,
			"revision":   rev,
			"duration":   duration,
		}),
		Images: images,
		Causes: causes,
		Lines: []OptionalLine{
			{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
			{Placeholder: "duration_line", Key: KeyWatchDurationFailedLine, Var: "duration"},
		},
	}
}

func timedOutMsg(ns, deploy, rev, timeout string, images []Item) Message {
	return Message{
		Key: KeyWatchTimedOut,
		Vars: dropEmptyVars(map[string]string{
			"namespace":  ns,
			"deployment": deploy,
			"revision":   rev,
			"timeout":    timeout,
		}),
		Images: images,
		Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
	}
}

func imgTag(tag string) []Item {
	return []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": tag}}}
}

func imgChange(oldTag, newTag string) []Item {
	return []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": oldTag, "new": newTag}}}
}

type timedEvent struct {
	at  time.Time
	msg Message
}

type opSpec struct {
	op string
	id int
}

type lifecycleCase struct {
	name    string
	steps   []timedEvent
	wantOps []opSpec
}

func TestGroupingWindowLifecycle(t *testing.T) {
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	at := func(m, s int) time.Time { return base.Add(time.Duration(m)*time.Minute + time.Duration(s)*time.Second) }

	hubStart := startedMsg("internal-apps", "automation-hub", "8", imgTag("v1.0.0"), nil, "")
	hubDone := completedMsg("internal-apps", "automation-hub", "8", "10s", imgTag("v1.0.0"), nil, "")
	runnerStart := startedMsg("infrastructure", "github-runner", "5", imgTag("v2.0.0"), nil, "")
	runnerDone := completedMsg("infrastructure", "github-runner", "5", "4s", imgTag("v2.0.0"), nil, "")
	runnerTimeout := timedOutMsg("infrastructure", "github-runner", "5", "10m0s", imgTag("v2.0.0"))
	dozzleDone := completedMsg("apps", "dozzle", "3", "3s", imgTag("v11.6.0"), nil, "")
	argoMsg := Message{
		Key:  KeyApplicationSyncFailed,
		Vars: map[string]string{"namespace": "argocd", "application": "media-stack"},
		Lines: []OptionalLine{
			{Placeholder: "revision_line", Key: KeyApplicationRevisionLine, Var: "revision"},
		},
	}

	tests := []lifecycleCase{
		{
			name: "events within 5m keep one summary",
			steps: []timedEvent{
				{at: at(0, 10), msg: hubDone},
				{at: at(4, 30), msg: runnerDone},
				{at: at(8, 50), msg: dozzleDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}, {op: "edit", id: 1}},
		},
		{
			name: "event after 5m with no line in progress starts new detailed message",
			steps: []timedEvent{
				{at: at(0, 10), msg: hubDone},
				{at: at(8, 50), msg: runnerDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "send", id: 2}},
		},
		{
			name: "in-progress line keeps the window open past 5m",
			steps: []timedEvent{
				{at: at(0, 10), msg: hubStart},
				{at: at(9, 0), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}},
		},
		{
			name: "orphaned line under max hold keeps the window",
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(8, 0), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}},
		},
		{
			name: "timed out one poll after rollout timeout still closes its line in the window",
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(10, 24), msg: runnerTimeout},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "send", id: 2}, {op: "edit", id: 1}},
		},
		{
			name: "orphaned line at exactly max hold opens a new message",
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(10, 25), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "send", id: 2}},
		},
		{
			name: "orphaned line past max hold opens a new message",
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(16, 0), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "send", id: 2}},
		},
		{
			name: "stuck line closes through timeout",
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(10, 10), msg: runnerTimeout},
				{at: at(14, 0), msg: dozzleDone},
				{at: at(20, 30), msg: hubDone},
			},
			wantOps: []opSpec{
				{op: "send", id: 1},
				{op: "send", id: 2},
				{op: "edit", id: 1},
				{op: "edit", id: 1},
				{op: "send", id: 3},
			},
		},
		{
			name: "unknown key is passed directly to Publish",
			steps: []timedEvent{
				{at: at(0, 10), msg: argoMsg},
			},
			wantOps: []opSpec{{op: "send", id: 1}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runLifecycleCase(t, tt)
		})
	}
}

func runLifecycleCase(t *testing.T, tt lifecycleCase) {
	t.Helper()
	clock := &fakeClock{}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	for _, step := range tt.steps {
		clock.Set(step.at)
		if err := n.Notify(step.msg); err != nil {
			t.Fatalf("Notify(%s) error = %v", step.msg.Key, err)
		}
	}
	assertOpSequence(t, pub.snapshot(), tt.wantOps)
}

func assertOpSequence(t *testing.T, got []publishOp, want []opSpec) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("op count = %d (%+v), want %d (%+v)", len(got), opsSummary(got), len(want), want)
	}
	for i, w := range want {
		if got[i].op != w.op || got[i].id != w.id {
			t.Errorf("op[%d] = (%s, %d), want (%s, %d)", i, got[i].op, got[i].id, w.op, w.id)
		}
	}
}

func opsSummary(ops []publishOp) []opSpec {
	out := make([]opSpec, len(ops))
	for i, o := range ops {
		out[i] = opSpec{op: o.op, id: o.id}
	}
	return out
}

type holdWindowCase struct {
	name    string
	maxHold time.Duration
	steps   []timedEvent
	wantOps []opSpec
}

// TestGroupingMaxHoldBelowWindow checks that a MaxHold shorter than the 5m window never closes the
// window before the window itself has elapsed.
func TestGroupingMaxHoldBelowWindow(t *testing.T) {
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	at := func(m, s int) time.Time { return base.Add(time.Duration(m)*time.Minute + time.Duration(s)*time.Second) }
	runnerStart := startedMsg("infrastructure", "github-runner", "5", imgTag("v2.0.0"), nil, "")
	hubDone := completedMsg("internal-apps", "automation-hub", "8", "10s", imgTag("v1.0.0"), nil, "")

	tests := []holdWindowCase{
		{
			name:    "idle past max hold but under window keeps the window",
			maxHold: 2 * time.Minute,
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(4, 0), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}},
		},
		{
			name:    "idle reaching window with max hold below it opens a new message",
			maxHold: 2 * time.Minute,
			steps: []timedEvent{
				{at: at(0, 10), msg: runnerStart},
				{at: at(5, 10), msg: hubDone},
			},
			wantOps: []opSpec{{op: "send", id: 1}, {op: "send", id: 2}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runHoldWindowCase(t, tt)
		})
	}
}

func runHoldWindowCase(t *testing.T, tt holdWindowCase) {
	t.Helper()
	clock := &fakeClock{}
	pub := &recordingPublisher{}
	n := newTestGroupingHold(t, clock, pub, 5*time.Minute, tt.maxHold, zap.NewNop())

	for _, step := range tt.steps {
		clock.Set(step.at)
		if err := n.Notify(step.msg); err != nil {
			t.Fatalf("Notify(%s) error = %v", step.msg.Key, err)
		}
	}
	assertOpSequence(t, pub.snapshot(), tt.wantOps)
}

type renderRuleCase struct {
	name     string
	events   []Message
	wantText string
}

func TestGroupingRenderRule(t *testing.T) {
	specBatch := []Message{
		completedMsg("infrastructure", "adguardhome", "1", "4s", imgChange("v1.0.0", "v1.0.1"), nil, ""),
		completedMsg("apps", "dozzle", "2", "3s", imgChange("v11.5.0", "v11.6.0"), nil, ""),
		completedMsg("apps", "it-tools", "3", "12s", imgTag("2024.10.22-7ca5933"), []Item{{Key: KeyWatchCauseRestart}}, "Telegram /restart by @px1"),
		completedMsg("apps", "dumbpad", "4", "5s", imgTag("1.0.5"), []Item{{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "1", "to": "2"}}}, ""),
		startedMsg("infrastructure", "netbird-router", "5", imgChange("0.84.0", "0.84.1"), nil, ""),
		failedMsg("apps", "webdav", "6", "", imgChange("v5.17.3", "v5.18.0"), nil),
	}
	wantSpecBatch := strings.Join([]string{
		"📦 Rollouts · 6 apps · ✅ 4 · 🔄 1 · ❌ 1",
		"",
		"✅ infrastructure/adguardhome  v1.0.0 → v1.0.1 · 4s",
		"✅ apps/dozzle  v11.5.0 → v11.6.0 · 3s",
		"✅ apps/it-tools  🔁 2024.10.22-7ca5933 · 12s",
		"✅ apps/dumbpad  📈 1 → 2 · 1.0.5 · 5s",
		"🔄 infrastructure/netbird-router  0.84.0 → 0.84.1",
		"❌ apps/webdav  v5.17.3 → v5.18.0",
	}, "\n")

	tests := []renderRuleCase{
		{
			name:     "single started uses detailed format",
			events:   []Message{startedMsg("internal-apps", "automation-hub", "8", imgTag("v1.0.0"), nil, "")},
			wantText: "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.0.0",
		},
		{
			name:     "single completed uses detailed format",
			events:   []Message{completedMsg("internal-apps", "automation-hub", "8", "10s", imgTag("v1.0.0"), nil, "Telegram /restart by @px1")},
			wantText: "✅ <b>Rollout completed</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.0.0\n👤 Telegram /restart by @px1\n⏱️ ready in 10s",
		},
		{
			name: "single failed after start renders failed summary",
			events: []Message{
				startedMsg("apps", "webdav", "6", imgChange("v5.17.3", "v5.18.0"), nil, ""),
				failedMsg("apps", "webdav", "6", "", imgChange("v5.17.3", "v5.18.0"), nil),
			},
			wantText: "📦 Rollouts · 1 apps · ❌ 1\n\n❌ apps/webdav  v5.17.3 → v5.18.0",
		},
		{
			name:     "six-Deployment batch from spec verbatim",
			events:   specBatch,
			wantText: wantSpecBatch,
		},
		{
			name: "re-started Deployment keeps its first-appearance place",
			events: []Message{
				completedMsg("apps", "first", "1", "2s", imgTag("v1"), nil, ""),
				completedMsg("apps", "second", "1", "3s", imgTag("v2"), nil, ""),
				startedMsg("apps", "first", "2", imgChange("v1", "v1.1"), nil, ""),
			},
			wantText: strings.Join([]string{
				"📦 Rollouts · 2 apps · ✅ 1 · 🔄 1",
				"",
				"🔄 apps/first  v1 → v1.1",
				"✅ apps/second  v2 · 3s",
			}, "\n"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRenderRuleCase(t, tt)
		})
	}
}

func runRenderRuleCase(t *testing.T, tt renderRuleCase) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	for _, msg := range tt.events {
		if err := n.Notify(msg); err != nil {
			t.Fatalf("Notify(%s) error = %v", msg.Key, err)
		}
	}
	if got := pub.lastText(); got != tt.wantText {
		t.Errorf("summary text =\n%s\n\nwant:\n%s", got, tt.wantText)
	}
}

type summaryLineCase struct {
	name     string
	msg      Message
	wantLine string
}

func TestSummaryLineChanges(t *testing.T) {
	tests := []summaryLineCase{
		{
			name:     "image change without icon",
			msg:      completedMsg("infrastructure", "adguardhome", "1", "4s", imgChange("v1.0.0", "v1.0.1"), nil, ""),
			wantLine: "✅ infrastructure/adguardhome  v1.0.0 → v1.0.1 · 4s",
		},
		{
			name:     "restart with unchanged tag",
			msg:      completedMsg("apps", "it-tools", "3", "12s", imgTag("2024.10.22-7ca5933"), []Item{{Key: KeyWatchCauseRestart}}, ""),
			wantLine: "✅ apps/it-tools  🔁 2024.10.22-7ca5933 · 12s",
		},
		{
			name:     "scaled with unchanged tag",
			msg:      completedMsg("apps", "dumbpad", "4", "5s", imgTag("1.0.5"), []Item{{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "1", "to": "2"}}}, ""),
			wantLine: "✅ apps/dumbpad  📈 1 → 2 · 1.0.5 · 5s",
		},
		{
			name:     "pod template change",
			msg:      startedMsg("apps", "homepage", "2", imgTag("2.4.0"), []Item{{Key: KeyWatchCauseTemplate}}, ""),
			wantLine: "🔄 apps/homepage  🧩 2.4.0",
		},
		{
			name:     "restart with image change",
			msg:      completedMsg("apps", "api", "2", "6s", imgChange("v1", "v2"), []Item{{Key: KeyWatchCauseRestart}}, ""),
			wantLine: "✅ apps/api  🔁 v1 → v2 · 6s",
		},
		{
			name:     "no changes yields no separator",
			msg:      startedMsg("infrastructure", "github-runner", "5", nil, nil, ""),
			wantLine: "🔄 infrastructure/github-runner",
		},
		{
			name:     "origin never appears in summary line",
			msg:      completedMsg("apps", "it-tools", "3", "12s", imgTag("v1.0.0"), nil, "Telegram /restart by @px1"),
			wantLine: "✅ apps/it-tools  v1.0.0 · 12s",
		},
		{
			name:     "value with angle bracket is escaped once",
			msg:      completedMsg("apps", "web", "1", "2s", imgTag("v1<2>&3"), nil, ""),
			wantLine: "✅ apps/web  v1&lt;2&gt;&amp;3 · 2s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runSummaryLineCase(t, tt)
		})
	}
}

func runSummaryLineCase(t *testing.T, tt summaryLineCase) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	// Seed a second Deployment so the window renders in summary format.
	seed := completedMsg("apps", "anchor", "1", "1s", imgTag("v0"), nil, "")
	if err := n.Notify(seed); err != nil {
		t.Fatalf("seed Notify() error = %v", err)
	}
	if err := n.Notify(tt.msg); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	lines := strings.Split(pub.lastText(), "\n")
	got := lines[len(lines)-1]
	if got != tt.wantLine {
		t.Errorf("summary line = %q, want %q", got, tt.wantLine)
	}
	if strings.Contains(got, "Telegram /restart") {
		t.Errorf("summary line unexpectedly contains origin: %q", got)
	}
}

type anchorSequenceCase struct {
	name        string
	events      []Message
	wantOps     []opSpec
	wantContain string
}

func TestGroupingAnchorSequence(t *testing.T) {
	hubStart := startedMsg("internal-apps", "automation-hub", "8", imgTag("v1.0.0"), nil, "")
	hubDone := completedMsg("internal-apps", "automation-hub", "8", "10s", imgTag("v1.0.0"), nil, "")
	runnerStart := startedMsg("infrastructure", "github-runner", "5", imgTag("v2.0.0"), nil, "")

	tests := []anchorSequenceCase{
		{
			name:        "second Deployment edits first message into summary",
			events:      []Message{hubStart, runnerStart},
			wantOps:     []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}},
			wantContain: "📦 Rollouts · 2 apps · 🔄 2",
		},
		{
			name:        "started becomes completed in place with one message",
			events:      []Message{hubStart, hubDone},
			wantOps:     []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}},
			wantContain: "⏱️ ready in 10s",
		},
		{
			name:        "restarted Deployment updates its own line",
			events:      []Message{hubDone, runnerStart, hubStart},
			wantOps:     []opSpec{{op: "send", id: 1}, {op: "edit", id: 1}, {op: "edit", id: 1}},
			wantContain: "📦 Rollouts · 2 apps · 🔄 2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runAnchorSequenceCase(t, tt)
		})
	}
}

func runAnchorSequenceCase(t *testing.T, tt anchorSequenceCase) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	for _, ev := range tt.events {
		if err := n.Notify(ev); err != nil {
			t.Fatalf("Notify(%s) error = %v", ev.Key, err)
		}
	}
	assertOpSequence(t, pub.snapshot(), tt.wantOps)
	if tt.wantContain != "" && !strings.Contains(pub.lastText(), tt.wantContain) {
		t.Errorf("last text = %q, want substring %q", pub.lastText(), tt.wantContain)
	}
}

type failureCase struct {
	name        string
	events      []Message
	wantOps     []opSpec
	wantSummary string
}

func TestGroupingFailureAlwaysNew(t *testing.T) {
	hubDone := completedMsg("internal-apps", "automation-hub", "8", "4s", imgTag("v1.0.0"), nil, "")
	runnerFailed := failedMsg("infrastructure", "github-runner", "5", "3m0s", imgTag("v2.0.0"), nil)
	runnerTimedOut := timedOutMsg("infrastructure", "github-runner", "5", "10m0s", imgTag("v2.0.0"))

	tests := []failureCase{
		{
			name:        "failure with anchor publishes new message and edits summary",
			events:      []Message{hubDone, runnerFailed},
			wantOps:     []opSpec{{op: "send", id: 1}, {op: "send", id: 2}, {op: "edit", id: 1}},
			wantSummary: "❌ infrastructure/github-runner  v2.0.0 · 3m0s",
		},
		{
			name:        "timeout with anchor publishes new message and edits summary",
			events:      []Message{hubDone, runnerTimedOut},
			wantOps:     []opSpec{{op: "send", id: 1}, {op: "send", id: 2}, {op: "edit", id: 1}},
			wantSummary: "⏱️ infrastructure/github-runner  v2.0.0",
		},
		{
			name:    "failure with no anchor publishes once and creates no summary",
			events:  []Message{runnerFailed},
			wantOps: []opSpec{{op: "send", id: 1}},
		},
		{
			name:    "timeout with no anchor publishes once and creates no summary",
			events:  []Message{runnerTimedOut},
			wantOps: []opSpec{{op: "send", id: 1}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runFailureCase(t, tt)
		})
	}
}

func runFailureCase(t *testing.T, tt failureCase) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	for _, ev := range tt.events {
		if err := n.Notify(ev); err != nil {
			t.Fatalf("Notify(%s) error = %v", ev.Key, err)
		}
	}
	ops := pub.snapshot()
	assertOpSequence(t, ops, tt.wantOps)
	if tt.wantSummary == "" {
		return
	}
	if ops[1].id == ops[0].id {
		t.Errorf("failure message ID %d must differ from anchor ID %d", ops[1].id, ops[0].id)
	}
	if !strings.Contains(ops[len(ops)-1].text, tt.wantSummary) {
		t.Errorf("edited summary = %q, want substring %q", ops[len(ops)-1].text, tt.wantSummary)
	}
}

type fallbackCase struct {
	name      string
	editErrs  []error
	sendErrs  []error
	wantErrAt int // 1-based step index expecting an error, 0 if none
	wantOps   []opSpec
	wantWarn  bool
}

func TestGroupingEditFallback(t *testing.T) {
	editErr := errors.New("400 message to edit not found")
	sendErr := errors.New("502 bad gateway")

	tests := []fallbackCase{
		{
			name:     "edit fails and fallback send succeeds giving a new anchor for later events",
			editErrs: []error{editErr, nil},
			wantOps: []opSpec{
				{op: "send", id: 1},
				{op: "edit", id: 1},
				{op: "send", id: 2},
				{op: "edit", id: 2},
			},
			wantWarn: true,
		},
		{
			name:      "edit and send both fail keeping old anchor and retrying full summary on next event",
			editErrs:  []error{editErr, editErr},
			sendErrs:  []error{nil, sendErr, nil},
			wantErrAt: 2,
			wantOps: []opSpec{
				{op: "send", id: 1},
				{op: "edit", id: 1},
				{op: "send", id: 0},
				{op: "edit", id: 1},
				{op: "send", id: 2},
			},
			wantWarn: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runFallbackCase(t, tt)
		})
	}
}

func runFallbackCase(t *testing.T, tt fallbackCase) {
	t.Helper()
	core, logs := observer.New(zap.WarnLevel)
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{editErrs: tt.editErrs, sendErrs: tt.sendErrs}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.New(core))

	events := []Message{
		completedMsg("apps", "one", "1", "1s", imgTag("v1"), nil, ""),
		completedMsg("apps", "two", "1", "2s", imgTag("v2"), nil, ""),
		completedMsg("apps", "three", "1", "3s", imgTag("v3"), nil, ""),
	}
	for i, ev := range events {
		err := n.Notify(ev)
		wantErr := tt.wantErrAt == i+1
		if (err != nil) != wantErr {
			t.Fatalf("step %d Notify() error = %v, wantErr %v", i+1, err, wantErr)
		}
	}

	assertOpSequence(t, pub.snapshot(), tt.wantOps)
	finalText := pub.lastText()
	for _, app := range []string{"apps/one", "apps/two", "apps/three"} {
		if !strings.Contains(finalText, app) {
			t.Errorf("final summary missing %q:\n%s", app, finalText)
		}
	}
	if tt.wantWarn && logs.FilterLevelExact(zap.WarnLevel).Len() == 0 {
		t.Error("expected Warn log on edit fallback, got none")
	}
}

func TestGroupingSplitsAtLimit(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	longTag := strings.Repeat("a", 450)
	// Nine entries fit comfortably under 4096 UTF-16 units; the 10th pushes over 4096.
	var splitIndex int
	for i := 1; i <= 15; i++ {
		beforeOps := len(pub.snapshot())
		msg := completedMsg("apps", fmt.Sprintf("svc-%02d", i), "1", "2s", imgTag(longTag), nil, "")
		if err := n.Notify(msg); err != nil {
			t.Fatalf("Notify(%d) error = %v", i, err)
		}
		ops := pub.snapshot()
		if i > 1 && ops[beforeOps].op == "send" {
			splitIndex = i
			break
		}
	}

	if splitIndex == 0 {
		t.Fatal("expected summary to split past 4096 UTF-16 units, never split")
	}

	ops := pub.snapshot()
	last := ops[len(ops)-1]
	prev := ops[len(ops)-2]
	if last.op != "send" || last.id != 2 {
		t.Fatalf("split op = (%s, %d), want (send, 2)", last.op, last.id)
	}
	if prev.op != "edit" || prev.id != 1 {
		t.Fatalf("op before split = (%s, %d), want (edit, 1)", prev.op, prev.id)
	}
	wantCurrent := fmt.Sprintf("apps/svc-%02d", splitIndex)
	if !strings.Contains(last.text, wantCurrent) {
		t.Errorf("new message missing %q:\n%s", wantCurrent, last.text)
	}
	if strings.Contains(last.text, "apps/svc-01") {
		t.Errorf("new message should only contain current Deployment, got:\n%s", last.text)
	}
	if utf16Units(prev.text) > maxMessageUnits {
		t.Errorf("earlier summary exceeded %d UTF-16 units: got %d", maxMessageUnits, utf16Units(prev.text))
	}
}

func TestGroupingConcurrentNotify(t *testing.T) {
	const count = 50
	clock := &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	pub := &recordingPublisher{}
	n := newTestGrouping(t, clock, pub, 5*time.Minute, zap.NewNop())

	var wg sync.WaitGroup
	wg.Add(count)
	for i := range count {
		go func(idx int) {
			defer wg.Done()
			msg := completedMsg("apps", fmt.Sprintf("deploy-%02d", idx), "1", "2s", imgTag("v1"), nil, "")
			if err := n.Notify(msg); err != nil {
				t.Errorf("Notify(%d) error = %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	summary := pub.lastText()
	for i := range count {
		target := fmt.Sprintf("apps/deploy-%02d", i)
		if got := strings.Count(summary, target); got != 1 {
			t.Errorf("%q appears %d times in final summary, want 1", target, got)
		}
	}
}
