package media

import (
	"context"
	"errors"

	"go.uber.org/zap"
)

// IDResolver finds the IMDb id of a release, whatever the language of its title.
type IDResolver interface {
	ResolveIMDbID(context.Context, Release) (string, error)
}

type resolvingProvider struct {
	resolver IDResolver
	next     Provider
	logger   *zap.Logger
}

// WithIDResolver returns a provider that looks a release up by its title, and by its resolved IMDb id when
// next does not know the title. A resolver failure is logged and reported as ErrNotFound.
func WithIDResolver(next Provider, resolver IDResolver, logger *zap.Logger) Provider {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &resolvingProvider{resolver: resolver, next: next, logger: logger}
}

func (p *resolvingProvider) Lookup(ctx context.Context, release Release) (*Metadata, error) {
	metadata, err := p.next.Lookup(ctx, release)
	if !errors.Is(err, ErrNotFound) {
		return metadata, err
	}
	id, err := p.resolver.ResolveIMDbID(ctx, release)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			p.logger.Warn("Title resolver failed", zap.String("title", release.Title), zap.Error(err))
		}
		return nil, ErrNotFound
	}
	release.IMDbID = id
	return p.next.Lookup(ctx, release)
}
