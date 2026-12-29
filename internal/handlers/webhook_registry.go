package handlers

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"

	"automation-hub/internal/config"
	"automation-hub/internal/messages"
	"automation-hub/internal/services/depreport"
	"automation-hub/internal/services/media"
	"automation-hub/internal/services/telegram"
)

// RouteEnv holds what the webhook routes are built from.
type RouteEnv struct {
	Telegram      *telegram.Client
	TorrentSender interface {
		messageSender
		SendPhoto(string, string, string, ...telegram.LinkButton) error
		SendHTMLButtons(string, string, ...telegram.LinkButton) error
	}
	DependencyReport *config.DependencyReportConfig
	Catalog          *messages.Catalog
	Location         *time.Location
	Sender           depreport.ReportSender
	Deliveries       *sync.WaitGroup
	Logger           *zap.Logger
}

// Route is a POST route: its path and the handler that serves it.
type Route struct {
	Path    string
	Handler http.Handler
}

// RouteFactory builds the route of a named webhook from its config entry.
type RouteFactory func(hook config.WebhookConfig, env RouteEnv) (Route, error)

// DependencyReportRoute is the name of the route that the dependency_report section configures.
const DependencyReportRoute = "dependency-report"

// routeFactories maps each webhook name the config may use to its factory.
var routeFactories = map[string]RouteFactory{
	"qbittorrent":         newTorrentRoute,
	DependencyReportRoute: newDependencyReportRoute,
}

// LookupRouteFactory returns the factory of a webhook name, and whether one exists for its source.
// fromSection is true for the dependency_report section and false for a hook entry. The
// dependency report comes only from its section, so a hook entry with that name finds no factory.
func LookupRouteFactory(name string, fromSection bool) (RouteFactory, bool) {
	if (name == DependencyReportRoute) != fromSection {
		return nil, false
	}
	factory, ok := routeFactories[name]
	return factory, ok
}

func newTorrentRoute(hook config.WebhookConfig, env RouteEnv) (Route, error) {
	sender := messageSender(env.Telegram)
	if env.TorrentSender != nil {
		sender = env.TorrentSender
	}
	if hook.Config.WebhookToken == "" {
		logger := env.Logger
		if logger == nil {
			logger = zap.NewNop()
		}
		logger.Warn("Webhook has no token configured; requests are unauthenticated",
			zap.String("name", hook.Name),
			zap.String("path", hook.Path))
	}
	handler := NewWebhookHandler(sender, hook.Config, env.Logger)
	if m := hook.Config.Metadata; m != nil {
		provider, err := media.NewProvider(m.Provider, m.BaseURL, m.APIKey, m.Timeout, m.EffectivePosterWidth())
		if err != nil {
			return Route{}, err
		}
		if m.TMDB != nil {
			provider = media.WithIDResolver(provider, media.NewTMDB(m.TMDB.BaseURL, m.TMDB.AccessToken, m.Timeout), env.Logger)
		}
		handler.provider = provider
		handler.catalog = env.Catalog
		handler.plotMaxChars = m.EffectivePlotMaxChars()
	}
	return Route{Path: hook.Path, Handler: http.HandlerFunc(handler.HandleTorrentComplete)}, nil
}

// newDependencyReportRoute reads its path and settings from the dependency_report section, not from a hook entry.
func newDependencyReportRoute(_ config.WebhookConfig, env RouteEnv) (Route, error) {
	if env.DependencyReport == nil {
		return Route{}, errors.New("dependency_report section is not configured")
	}
	handler := NewDependencyReportHandler(*env.DependencyReport, env.Catalog, env.Location, env.Sender, env.Logger)
	handler.deliveries = env.Deliveries
	return Route{Path: env.DependencyReport.Path, Handler: handler}, nil
}
