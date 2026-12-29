package media

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type fakeResolver struct {
	id  string
	err error
}

func (f fakeResolver) ResolveIMDbID(context.Context, Release) (string, error) { return f.id, f.err }

// fakeProvider records the IMDb id of every lookup, and fails by title with titleErr and by id with idErr.
type fakeProvider struct {
	titleErr, idErr error
	ids             []string
}

func (f *fakeProvider) Lookup(_ context.Context, r Release) (*Metadata, error) {
	f.ids = append(f.ids, r.IMDbID)
	err := f.titleErr
	if r.IMDbID != "" {
		err = f.idErr
	}
	if err != nil {
		return nil, err
	}
	return &Metadata{Title: r.Title}, nil
}

func TestWithIDResolver(t *testing.T) {
	failure := errors.New("failed")
	for _, tt := range []struct {
		name            string
		resolver        fakeResolver
		titleErr, idErr error
		wantIDs         []string // the IMDb id of each provider lookup, empty for a lookup by title
		warnings        int
		wantErr         error
	}{
		{name: "known title skips the resolver", resolver: fakeResolver{id: "tt1"}, wantIDs: []string{""}},
		{name: "provider fails by title", resolver: fakeResolver{id: "tt1"}, titleErr: failure, wantIDs: []string{""}, wantErr: failure},
		{name: "resolved", resolver: fakeResolver{id: "tt1"}, titleErr: ErrNotFound, wantIDs: []string{"", "tt1"}},
		{name: "not resolved", resolver: fakeResolver{err: ErrNotFound}, titleErr: ErrNotFound, wantIDs: []string{""}, wantErr: ErrNotFound},
		{name: "resolver fails", resolver: fakeResolver{err: failure}, titleErr: ErrNotFound, wantIDs: []string{""}, warnings: 1, wantErr: ErrNotFound},
		{name: "id unknown to the provider", resolver: fakeResolver{id: "tt1"}, titleErr: ErrNotFound, idErr: ErrNotFound, wantIDs: []string{"", "tt1"}, wantErr: ErrNotFound},
		{name: "provider fails by id", resolver: fakeResolver{id: "tt1"}, titleErr: ErrNotFound, idErr: failure, wantIDs: []string{"", "tt1"}, wantErr: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			next := &fakeProvider{titleErr: tt.titleErr, idErr: tt.idErr}
			_, err := WithIDResolver(next, tt.resolver, zap.New(core)).Lookup(context.Background(), Release{Title: "Dune"})
			if !errors.Is(err, tt.wantErr) || !slices.Equal(next.ids, tt.wantIDs) || logs.Len() != tt.warnings {
				t.Fatalf("error %v, lookups %q, warnings %d", err, next.ids, logs.Len())
			}
		})
	}
}

func TestWithIDResolverNilLogger(t *testing.T) {
	p := WithIDResolver(&fakeProvider{titleErr: ErrNotFound}, fakeResolver{err: errors.New("failed")}, nil)
	if _, err := p.Lookup(context.Background(), Release{Title: "Dune"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
