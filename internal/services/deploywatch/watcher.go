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

	backoff := w.cfg.BackoffMin
	var rv string
	listed := false

	for {
		if ctx.Err() != nil {
			return
		}

		if !listed {
			items, listRV, err := w.source.List(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				w.logger.Error("Watch list failed", zap.Error(err), zap.Duration("backoff", backoff))
				if err := w.sleep(ctx, backoff); err != nil {
					return
				}
				backoff = nextBackoff(backoff, w.cfg.BackoffMax)
				continue
			}
			w.mu.Lock()
			w.reducer.Seed(items, w.now())
			w.seeded = true
			w.mu.Unlock()
			rv = listRV
			listed = true
			backoff = w.cfg.BackoffMin
		}

		err := w.source.Watch(ctx, rv, func(ev Event[T]) {
			backoff = w.cfg.BackoffMin
			if ev.ResourceVersion != "" {
				rv = ev.ResourceVersion
			}
			if ev.Type == EventBookmark {
				return
			}
			w.mu.Lock()
			msgs := w.reducer.Apply(ev, w.now())
			w.dispatch(msgs)
			w.mu.Unlock()
		})

		if ctx.Err() != nil {
			return
		}
		if err == nil {
			continue
		}
		if errors.Is(err, ErrResourceVersionGone) {
			w.logger.Warn("Watch resource version expired; relisting",
				zap.String("resource_version", rv),
				zap.Error(err))
			listed = false
			rv = ""
			continue
		}

		w.logger.Error("Watch stream failed",
			zap.String("resource_version", rv),
			zap.Error(err),
			zap.Duration("backoff", backoff))
		if err := w.sleep(ctx, backoff); err != nil {
			return
		}
		backoff = nextBackoff(backoff, w.cfg.BackoffMax)
	}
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
