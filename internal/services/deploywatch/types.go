// Package deploywatch watches Kubernetes resources, reduces watch events into
// rollout notifications, and delivers them through the message catalog.
package deploywatch

import (
	"context"
	"errors"
	"time"
)

// ErrResourceVersionGone signals that the watch resourceVersion is too old (HTTP 410)
// and the watcher must relist before resuming.
var ErrResourceVersionGone = errors.New("resource version gone")

// EventType identifies the kind of watch event emitted by an EventSource.
type EventType string

const (
	EventAdded    EventType = "ADDED"
	EventModified EventType = "MODIFIED"
	EventDeleted  EventType = "DELETED"
	EventBookmark EventType = "BOOKMARK"
)

// Event is one resource update or bookmark delivered by an EventSource.
type Event[T any] struct {
	Type            EventType
	Object          T
	ResourceVersion string
}

// EventSource lists and streams resources of type T.
// Watch returns ErrResourceVersionGone when the server rejects resourceVersion with 410.
type EventSource[T any] interface {
	List(ctx context.Context) ([]T, string, error)
	Watch(ctx context.Context, resourceVersion string, handle func(Event[T])) error
}

// Reducer is a pure state machine that tracks resource state across list/watch events
// and time-based sweeps, returning catalog messages to notify.
type Reducer[T any] interface {
	Seed(items []T, now time.Time) []Message
	Apply(ev Event[T], now time.Time) []Message
	Sweep(now time.Time) []Message
}

// OptionalLine names a template placeholder populated by rendering Key with the escaped
// value of Var from Message.Vars, or left empty when Var is empty.
type OptionalLine struct {
	Placeholder string
	Key         string
	Var         string
}

// Item is a catalog fragment rendered with its own escaped placeholder values.
type Item struct {
	Key  string
	Vars map[string]string
}

// Message is a catalog message key and its unescaped template values.
// Reducers produce Messages without rendering or sending them.
type Message struct {
	Key    string
	Vars   map[string]string
	Images []Item
	Causes []Item
	Lines  []OptionalLine
}

// Notifier delivers a Message produced by a Reducer.
type Notifier interface {
	Notify(msg Message) error
}
