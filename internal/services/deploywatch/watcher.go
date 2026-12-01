package deploywatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.uber.org/zap"
)

// WatcherConfig holds the loop timing values from configuration.
type WatcherConfig struct {
	PollInterval time.Duration
	BackoffMin   time.Duration
	BackoffMax   time.Duration
}

// Watcher runs the list/seed/watch/sweep loop for a resource type T.
type Watcher[T any] struct {
	source   EventSource[T]
	reducer  Reducer[T]
	notifier Notifier
	cfg      WatcherConfig
	logger   *zap.Logger

	mu     sync.Mutex
	seeded bool

	// Overridden in tests for deterministic time, backoff and sweep ticks.
	now       func() time.Time
	sleep     func(ctx context.Context, d time.Duration) error
	newTicker func(d time.Duration) (<-chan time.Time, func())
}

// loopState is the per-Run cursor: the watch resourceVersion, whether it was seeded by a list,
// and the current retry backoff.
type loopState struct {
	rv      string
	listed  bool
	backoff time.Duration
}

// NewWatcher builds a Watcher from its stages and loop timing config.
func NewWatcher[T any](
	source EventSource[T],
	reducer Reducer[T],
	notifier Notifier,
	cfg WatcherConfig,
	logger *zap.Logger,
) *Watcher[T] {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Watcher[T]{
		source:    source,
		reducer:   reducer,
		notifier:  notifier,
		cfg:       cfg,
		logger:    logger,
		now:       time.Now,
		sleep:     sleepWithContext,
		newTicker: realTicker,
	}
}

// Run lists and seeds initial state, streams watch events, periodically runs Reducer.Sweep,
// relists on ErrResourceVersionGone, and retries failures with exponential backoff until ctx is cancelled.
func (w *Watcher[T]) Run(ctx context.Context) {
	var wg sync.WaitGroup
	if w.cfg.PollInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.runSweep(ctx)
		}()
	}
	defer wg.Wait()

	st := &loopState{backoff: w.cfg.BackoffMin}
	for ctx.Err() == nil {
		if !w.cycle(ctx, st) {
			return
		}
	}
}

// cycle performs one list-or-watch step and reports whether Run should keep looping.
func (w *Watcher[T]) cycle(ctx context.Context, st *loopState) bool {
	if !st.listed {
		if !w.listAndSeed(ctx, st) {
			return false
		}
		if !st.listed {
			return true
		}
	}
	return w.watchOnce(ctx, st)
}

// listAndSeed lists the resources and seeds the reducer. It reports false when Run must stop.
// A failed list is logged and backed off, leaving st.listed unset so the cycle retries.
func (w *Watcher[T]) listAndSeed(ctx context.Context, st *loopState) bool {
	items, listRV, err := w.source.List(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		w.logger.Error("Watch list failed", zap.Error(err), zap.Duration("backoff", st.backoff))
		return w.backoffWait(ctx, st)
	}
	w.mu.Lock()
	w.reducer.Seed(items, w.now())
	w.seeded = true
	w.mu.Unlock()
	st.rv = listRV
	st.listed = true
	st.backoff = w.cfg.BackoffMin
	return true
}

// watchOnce streams events from the current resourceVersion until the stream ends, then handles its error.
// It reports false when Run must stop.
func (w *Watcher[T]) watchOnce(ctx context.Context, st *loopState) bool {
	err := w.source.Watch(ctx, st.rv, func(ev Event[T]) {
		w.handleEvent(st, ev)
	})
	if ctx.Err() != nil {
		return false
	}
	if err == nil {
		return true
	}
	if errors.Is(err, ErrResourceVersionGone) {
		return w.relist(st, err)
	}
	w.logger.Error("Watch stream failed",
		zap.String("resource_version", st.rv),
		zap.Error(err),
		zap.Duration("backoff", st.backoff))
	return w.backoffWait(ctx, st)
}

// relist marks the state unlisted so the next cycle lists again after the resourceVersion expired.
func (w *Watcher[T]) relist(st *loopState, err error) bool {
	w.logger.Warn("Watch resource version expired; relisting",
		zap.String("resource_version", st.rv),
		zap.Error(err))
	st.listed = false
	st.rv = ""
	return true
}

// handleEvent applies one watch event: it advances the resourceVersion and resets backoff, then
// dispatches the reducer messages. Bookmarks only advance the resourceVersion.
func (w *Watcher[T]) handleEvent(st *loopState, ev Event[T]) {
	st.backoff = w.cfg.BackoffMin
	if ev.ResourceVersion != "" {
		st.rv = ev.ResourceVersion
	}
	if ev.Type == EventBookmark {
		return
	}
	w.mu.Lock()
	msgs := w.reducer.Apply(ev, w.now())
	w.dispatch(msgs)
	w.mu.Unlock()
}

// backoffWait sleeps for the current backoff and advances it toward BackoffMax.
// It reports false when ctx ends during the wait.
func (w *Watcher[T]) backoffWait(ctx context.Context, st *loopState) bool {
	if err := w.sleep(ctx, st.backoff); err != nil {
		return false
	}
	st.backoff = nextBackoff(st.backoff, w.cfg.BackoffMax)
	return true
}

func (w *Watcher[T]) runSweep(ctx context.Context) {
	ticks, stop := w.newTicker(w.cfg.PollInterval)
	defer stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			w.mu.Lock()
			if w.seeded {
				msgs := w.reducer.Sweep(w.now())
				w.dispatch(msgs)
			}
			w.mu.Unlock()
		}
	}
}

func (w *Watcher[T]) dispatch(msgs []Message) {
	if w.notifier == nil {
		return
	}
	for _, msg := range msgs {
		if err := w.notifier.Notify(msg); err != nil {
			w.logger.Error("Failed to deliver watch notification",
				zap.String("key", msg.Key),
				zap.String("namespace", msg.Vars["namespace"]),
				zap.String("deployment", msg.Vars["deployment"]),
				zap.Error(err))
		}
	}
}

func nextBackoff(current, ceiling time.Duration) time.Duration {
	if ceiling <= 0 {
		return current
	}
	if current <= 0 {
		return ceiling
	}
	if current >= ceiling || current > ceiling/2 {
		return ceiling
	}
	return current * 2
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}
