package deploywatch

import (
	"context"
	"strings"
)

// Filter decorates an EventSource to retain only objects whose namespace is in the allowlist.
// Bookmark events carry no resource namespace and are always forwarded so resourceVersion stays current.
type Filter[T any] struct {
	inner     EventSource[T]
	allowed   map[string]struct{}
	namespace func(T) string
}

// NewFilter wraps inner so List and Watch yield only objects whose namespace appears in allowedNamespaces.
func NewFilter[T any](inner EventSource[T], allowedNamespaces []string, namespace func(T) string) *Filter[T] {
	allowed := make(map[string]struct{}, len(allowedNamespaces))
	for _, ns := range allowedNamespaces {
		if trimmed := strings.TrimSpace(ns); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}
	return &Filter[T]{
		inner:     inner,
		allowed:   allowed,
		namespace: namespace,
	}
}

// List returns the inner list filtered to allowlisted namespaces, preserving the list resourceVersion.
func (f *Filter[T]) List(ctx context.Context) ([]T, string, error) {
	items, rv, err := f.inner.List(ctx)
	if err != nil {
		return nil, "", err
	}
	filtered := make([]T, 0, len(items))
	for _, item := range items {
		if f.allows(f.namespace(item)) {
			filtered = append(filtered, item)
		}
	}
	return filtered, rv, nil
}

// Watch forwards bookmark events and events whose object namespace is allowlisted.
func (f *Filter[T]) Watch(ctx context.Context, resourceVersion string, handle func(Event[T])) error {
	return f.inner.Watch(ctx, resourceVersion, func(ev Event[T]) {
		if handle == nil {
			return
		}
		if ev.Type == EventBookmark || f.allows(f.namespace(ev.Object)) {
			handle(ev)
		}
	})
}

func (f *Filter[T]) allows(ns string) bool {
	_, ok := f.allowed[ns]
	return ok
}
