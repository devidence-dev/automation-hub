package deploywatch

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/services/kube"
)

type listStep struct {
	items []kube.Deployment
	rv    string
	err   error
}

type watchStep struct {
	events []Event[kube.Deployment]
	err    error
	cancel bool // cancel ctx after delivering events (and before returning err)
}

type scriptedSource struct {
	mu           sync.Mutex
	lists        []listStep
	watches      []watchStep
	listCalls    int
	watchRVs     []string
	cancelOnDone context.CancelFunc
}

func (s *scriptedSource) List(ctx context.Context) ([]kube.Deployment, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.listCalls
	s.listCalls++
	if idx >= len(s.lists) {
		if s.cancelOnDone != nil {
			s.cancelOnDone()
		}
		return nil, "", ctx.Err()
	}
	step := s.lists[idx]
	return step.items, step.rv, step.err
}

func (s *scriptedSource) Watch(ctx context.Context, rv string, handle func(Event[kube.Deployment])) error {
	s.mu.Lock()
	idx := len(s.watchRVs)
	s.watchRVs = append(s.watchRVs, rv)
	if idx >= len(s.watches) {
		cancel := s.cancelOnDone
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return ctx.Err()
	}
	step := s.watches[idx]
	cancel := s.cancelOnDone
	s.mu.Unlock()

	for _, ev := range step.events {
		handle(ev)
	}
	if step.cancel && cancel != nil {
		cancel()
	}
	return step.err
}

type recordingNotifier struct {
	mu      sync.Mutex
	msgs    []Message
	failFor map[string]error // key -> error
}

func (n *recordingNotifier) Notify(msg Message) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.msgs = append(n.msgs, msg)
	if n.failFor != nil {
		if err, ok := n.failFor[msg.Key]; ok {
			return err
		}
	}
	return nil
}

func (n *recordingNotifier) snapshot() []Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.msgs)
}

func stableDeployment(ns, name string, gen int64) kube.Deployment {
	return kube.Deployment{
		Namespace:          ns,
		Name:               name,
		Generation:         gen,
		ObservedGeneration: gen,
		Replicas:           2,
		StatusReplicas:     2,
		UpdatedReplicas:    2,
		ReadyReplicas:      2,
		AvailableReplicas:  2,
		Images:             []string{"ghcr.io/example/" + name + ":v1.0.0"},
	}
}

// watcherLoopCase is one Watcher.Run scenario: scripted list and watch steps plus the expected calls, backoffs, notifications and logs.
type watcherLoopCase struct {
	name           string
	lists          []listStep
	watches        []watchStep
	failNotifyFor  map[string]error
	wantListCalls  int
	wantWatchRVs   []string
	wantBackoffs   []time.Duration
	wantMsgKeys    []string
	wantLogMessage string
}

func TestWatcherLoop(t *testing.T) {
	tests := []watcherLoopCase{
		{
			name: "seed sends no messages",
			lists: []listStep{
				{
					items: []kube.Deployment{
						stableDeployment("internal-apps", "automation-hub", 7),
						stableDeployment("infrastructure", "github-runner", 3),
					},
					rv: "100",
				},
			},
			watches: []watchStep{
				{cancel: true},
			},
			wantListCalls: 1,
			wantWatchRVs:  []string{"100"},
			wantMsgKeys:   nil,
		},
		{
			name: "dropped connection resumes from last resourceVersion without relisting",
			lists: []listStep{
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "104200",
				},
			},
			watches: []watchStep{
				{
					events: []Event[kube.Deployment]{
						{Type: EventModified, ResourceVersion: "104233", Object: stableDeployment("internal-apps", "automation-hub", 7)},
					},
					err: nil, // clean close
				},
				{
					events: []Event[kube.Deployment]{
						{Type: EventBookmark, ResourceVersion: "104300"},
					},
					err: nil,
				},
				{cancel: true},
			},
			wantListCalls: 1,
			wantWatchRVs:  []string{"104200", "104233", "104300"},
			wantMsgKeys:   nil,
		},
		{
			name: "410 relists and rebuilds state without duplicate notifications",
			lists: []listStep{
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "99120",
				},
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "105000",
				},
			},
			watches: []watchStep{
				{err: ErrResourceVersionGone},
				{
					events: []Event[kube.Deployment]{
						{Type: EventModified, ResourceVersion: "105001", Object: stableDeployment("internal-apps", "automation-hub", 7)},
					},
					cancel: true,
				},
			},
			wantListCalls:  2,
			wantWatchRVs:   []string{"99120", "105000"},
			wantMsgKeys:    nil,
			wantLogMessage: "Watch resource version expired; relisting",
		},
		{
			name: "410 relist dispatches messages returned by reducer",
			lists: []listStep{
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "99120",
				},
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 8)},
					rv:    "105000",
				},
			},
			watches: []watchStep{
				{err: ErrResourceVersionGone},
				{cancel: true},
			},
			wantListCalls:  2,
			wantWatchRVs:   []string{"99120", "105000"},
			wantMsgKeys:    []string{KeyWatchCompleted},
			wantLogMessage: "Watch resource version expired; relisting",
		},
		{
			name: "exponential backoff 1s 2s 4s 8s 16s 32s capped at 1m then reset on event",
			lists: []listStep{
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "500",
				},
			},
			watches: []watchStep{
				{err: errors.New("refused 1")},
				{err: errors.New("refused 2")},
				{err: errors.New("refused 3")},
				{err: errors.New("refused 4")},
				{err: errors.New("refused 5")},
				{err: errors.New("refused 6")},
				{err: errors.New("refused 7")},
				{
					events: []Event[kube.Deployment]{
						{Type: EventBookmark, ResourceVersion: "501"},
					},
					err: errors.New("dropped after event"),
				},
				{cancel: true},
			},
			wantListCalls:  1,
			wantWatchRVs:   []string{"500", "500", "500", "500", "500", "500", "500", "500", "501"},
			wantBackoffs:   []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Second},
			wantLogMessage: "Watch stream failed",
		},
		{
			name: "API server unreachable at startup retries list with backoff and sends nothing until list succeeds",
			lists: []listStep{
				{err: errors.New("dial refused 1")},
				{err: errors.New("dial refused 2")},
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "200",
				},
			},
			watches: []watchStep{
				{cancel: true},
			},
			wantListCalls:  3,
			wantWatchRVs:   []string{"200"},
			wantBackoffs:   []time.Duration{time.Second, 2 * time.Second},
			wantLogMessage: "Watch list failed",
		},
		{
			name: "watch error and notifier error are logged and loop continues processing next event",
			lists: []listStep{
				{
					items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
					rv:    "300",
				},
			},
			watches: []watchStep{
				{err: errors.New("temporary watch failure")},
				{
					events: []Event[kube.Deployment]{
						{Type: EventModified, ResourceVersion: "301", Object: stableDeployment("internal-apps", "automation-hub", 8)},
						{Type: EventModified, ResourceVersion: "302", Object: stableDeployment("internal-apps", "automation-hub", 9)},
					},
					cancel: true,
				},
			},
			failNotifyFor:  map[string]error{KeyWatchCompleted: errors.New("telegram rejected")},
			wantListCalls:  1,
			wantWatchRVs:   []string{"300", "300"},
			wantBackoffs:   []time.Duration{time.Second},
			wantMsgKeys:    []string{KeyWatchCompleted, KeyWatchCompleted},
			wantLogMessage: "Failed to deliver watch notification",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runWatcherLoopCase(t, tt)
		})
	}
}

// runWatcherLoopCase runs a Watcher against the scripted source and checks calls, backoffs, notifications and logs.
func runWatcherLoopCase(t *testing.T, tt watcherLoopCase) {
	t.Helper()
	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	src := &scriptedSource{
		lists:        tt.lists,
		watches:      tt.watches,
		cancelOnDone: cancel,
	}
	reducer := NewDeploymentReducer(DeploymentReducerConfig{
		Debounce:       10 * time.Second,
		RolloutTimeout: 10 * time.Minute,
	})
	notifier := &recordingNotifier{failFor: tt.failNotifyFor}
	core, logs := observer.New(zap.WarnLevel)

	w := NewWatcher[kube.Deployment](src, reducer, notifier, WatcherConfig{
		PollInterval: 0, // sweep tested separately in TestWatcherSweepTicker
		BackoffMin:   time.Second,
		BackoffMax:   time.Minute,
	}, zap.New(core))
	w.now = func() time.Time { return baseTime }
	var gotBackoffs []time.Duration
	w.sleep = func(_ context.Context, d time.Duration) error {
		gotBackoffs = append(gotBackoffs, d)
		return nil
	}

	w.Run(ctx)

	assertWatcherCalls(t, src, tt, gotBackoffs)
	assertWatcherMessages(t, notifier, tt)
	if tt.wantLogMessage != "" && logs.FilterMessage(tt.wantLogMessage).Len() == 0 {
		t.Errorf("expected log message %q, got logs %v", tt.wantLogMessage, logs.All())
	}
}

// assertWatcherCalls checks list count, watch resourceVersions and the recorded backoff sleeps.
func assertWatcherCalls(t *testing.T, src *scriptedSource, tt watcherLoopCase, gotBackoffs []time.Duration) {
	t.Helper()
	if src.listCalls != tt.wantListCalls {
		t.Errorf("list calls = %d, want %d", src.listCalls, tt.wantListCalls)
	}
	if !slices.Equal(src.watchRVs, tt.wantWatchRVs) {
		t.Errorf("watch RVs = %v, want %v", src.watchRVs, tt.wantWatchRVs)
	}
	if !slices.Equal(gotBackoffs, tt.wantBackoffs) {
		t.Errorf("backoffs = %v, want %v", gotBackoffs, tt.wantBackoffs)
	}
}

// assertWatcherMessages checks the delivered message keys in order.
func assertWatcherMessages(t *testing.T, notifier *recordingNotifier, tt watcherLoopCase) {
	t.Helper()
	msgs := notifier.snapshot()
	var gotKeys []string
	for _, m := range msgs {
		gotKeys = append(gotKeys, m.Key)
	}
	if !slices.Equal(gotKeys, tt.wantMsgKeys) {
		t.Errorf("message keys = %v, want %v", gotKeys, tt.wantMsgKeys)
	}
}

func TestWatcherSweepTicker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		mu.Lock()
		defer mu.Unlock()
		now = ts
	}

	watchEntered := make(chan struct{})
	watchUnblock := make(chan struct{})

	src := &blockingSource{
		items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
		rv:    "10",
		onWatch: func(ctx context.Context, handle func(Event[kube.Deployment])) error {
			handle(Event[kube.Deployment]{
				Type:            EventModified,
				ResourceVersion: "11",
				Object: kube.Deployment{
					Namespace:          "internal-apps",
					Name:               "automation-hub",
					Generation:         8,
					ObservedGeneration: 7,
					Replicas:           2,
					UpdatedReplicas:    1,
					ReadyReplicas:      1,
					AvailableReplicas:  1,
					Images:             []string{"ghcr.io/example/automation-hub:v2.0.0"},
				},
			})
			close(watchEntered)
			select {
			case <-watchUnblock:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}

	ticks := make(chan time.Time)
	gotStarted := make(chan Message, 1)
	notifier := &chanNotifier{ch: gotStarted}

	reducer := NewDeploymentReducer(DeploymentReducerConfig{
		Debounce:       10 * time.Second,
		RolloutTimeout: 10 * time.Minute,
	})
	w := NewWatcher[kube.Deployment](src, reducer, notifier, WatcherConfig{
		PollInterval: 15 * time.Second,
		BackoffMin:   time.Second,
		BackoffMax:   time.Minute,
	}, zap.NewNop())
	w.now = getNow
	w.newTicker = func(time.Duration) (<-chan time.Time, func()) {
		return ticks, func() {}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	<-watchEntered

	// Advance past debounce and trigger sweep while Watch is still blocked.
	setNow(now.Add(15 * time.Second))
	ticks <- getNow()

	select {
	case msg := <-gotStarted:
		if msg.Key != KeyWatchStarted {
			t.Errorf("key = %q, want %q", msg.Key, KeyWatchStarted)
		}
		if msg.Vars["revision"] != "8" || joinCurrentTags(msg.Images) != "v2.0.0" {
			t.Errorf("msg = (vars=%v, images=%+v), want revision=8 images=v2.0.0", msg.Vars, msg.Images)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sweep started message")
	}

	cancel()
	close(watchUnblock)
	<-done
}

type blockingSource struct {
	items   []kube.Deployment
	rv      string
	onWatch func(ctx context.Context, handle func(Event[kube.Deployment])) error
}

func (b *blockingSource) List(context.Context) ([]kube.Deployment, string, error) {
	return b.items, b.rv, nil
}

func (b *blockingSource) Watch(ctx context.Context, _ string, handle func(Event[kube.Deployment])) error {
	return b.onWatch(ctx, handle)
}

type chanNotifier struct {
	ch chan<- Message
}

func (c *chanNotifier) Notify(msg Message) error {
	c.ch <- msg
	return nil
}

func TestWatcherSweepDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	ticks := make(chan time.Time)
	notifier := &recordingNotifier{}

	var timedOutBeforeResume int
	src := newBackoffSweepSource(clock, notifier, &timedOutBeforeResume, cancel)

	reducer := NewDeploymentReducer(DeploymentReducerConfig{
		Debounce:       10 * time.Second,
		RolloutTimeout: 10 * time.Minute,
	})
	w := NewWatcher[kube.Deployment](src, reducer, notifier, WatcherConfig{
		PollInterval: 15 * time.Second,
		BackoffMin:   time.Second,
		BackoffMax:   time.Minute,
	}, zap.NewNop())
	w.now = clock.Now
	w.newTicker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	w.sleep = func(sleepCtx context.Context, d time.Duration) error {
		ts := clock.Advance(d)
		return flushSweepTick(sleepCtx, ticks, ts)
	}

	w.Run(ctx)

	if timedOutBeforeResume != 1 {
		t.Errorf("timed_out messages before watch resumed = %d, want 1", timedOutBeforeResume)
	}
	assertSingleTimedOut(t, notifier.snapshot())
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

func flushSweepTick(ctx context.Context, ticks chan<- time.Time, ts time.Time) error {
	for range 2 {
		select {
		case ticks <- ts:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func newBackoffSweepSource(
	clock *fakeClock,
	notifier *recordingNotifier,
	timedOutBeforeResume *int,
	cancel context.CancelFunc,
) *blockingSource {
	start := clock.Now()
	inFlight := makeDeployment("internal-apps", "automation-hub", 8, 7, 2, 1, 1, 1, "8", []string{"ghcr.io/example/hub:v2.0.0"})
	complete := makeDeployment("internal-apps", "automation-hub", 8, 8, 2, 2, 2, 2, "8", []string{"ghcr.io/example/hub:v2.0.0"})
	var attempt int

	return &blockingSource{
		items: []kube.Deployment{stableDeployment("internal-apps", "automation-hub", 7)},
		rv:    "10",
		onWatch: func(_ context.Context, handle func(Event[kube.Deployment])) error {
			attempt++
			if attempt == 1 {
				handle(Event[kube.Deployment]{Type: EventModified, ResourceVersion: "11", Object: inFlight})
				return errors.New("watch connection dropped")
			}
			if clock.Now().Sub(start) < 15*time.Minute {
				return errors.New("api server unreachable")
			}
			*timedOutBeforeResume = countMessagesByKey(notifier.snapshot(), KeyWatchTimedOut)
			handle(Event[kube.Deployment]{Type: EventModified, ResourceVersion: "12", Object: complete})
			cancel()
			return context.Canceled
		},
	}
}

func countMessagesByKey(msgs []Message, key string) int {
	n := 0
	for _, m := range msgs {
		if m.Key == key {
			n++
		}
	}
	return n
}

func assertSingleTimedOut(t *testing.T, msgs []Message) {
	t.Helper()
	if got := countMessagesByKey(msgs, KeyWatchTimedOut); got != 1 {
		t.Errorf("total timed_out messages = %d, want 1 (all: %+v)", got, msgs)
	}
	if got := countMessagesByKey(msgs, KeyWatchCompleted); got != 0 {
		t.Errorf("completed messages after timeout = %d, want 0", got)
	}
}
