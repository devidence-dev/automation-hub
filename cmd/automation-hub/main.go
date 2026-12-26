package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"automation-hub/internal/config"
	"automation-hub/internal/handlers"
	"automation-hub/internal/services/deploywatch"
	"automation-hub/internal/services/email"
	"automation-hub/internal/services/emailsync"
	"automation-hub/internal/services/github"
	"automation-hub/internal/services/kube"
	"automation-hub/internal/services/processor"
	"automation-hub/internal/services/scheduler"
	"automation-hub/internal/services/telegram"
)

func main() {
	// Initialize logger
	logger, _ := zap.NewProduction()
	defer func(logger *zap.Logger) {
		_ = logger.Sync() // Ignore sync errors for stdout/stderr
	}(logger)

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		logger.Fatal("Failed to load config", zap.Error(err))
	}

	// The zone is validated by config.Load and loaded from the embedded database.
	loc := cfg.Location
	logger.Info("Timezone loaded", zap.String("timezone", loc.String()))

	// Initialize services
	telegramClient := newTelegramClient(cfg, cfg.Telegram.BotToken, logger)
	lazy := &lazyScheduler{loc: loc, logger: logger}
	workflowBotClient, botHandler, err := setupWorkflowBot(cfg, lazy, logger)
	if err != nil {
		logger.Fatal("Failed to setup workflow bot", zap.Error(err))
	}
	if err := setupEmailRoutingSync(cfg, telegramClient, lazy, logger); err != nil {
		logger.Fatal("Failed to register email routing sync", zap.Error(err))
	}
	sched := lazy.sched
	if sched != nil {
		sched.Start()
	}

	// Initialize processor manager with dynamic configuration
	processorManager, err := processor.NewProcessorManager(cfg.Email, telegramClient, logger)
	if err != nil {
		logger.Fatal("Failed to build email processors", zap.Error(err))
	}

	// Start email monitoring: the poller reads unread mail and dispatches it through the manager
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	poller := email.NewPoller(email.NewIMAPSource(cfg.Email, logger), processorManager, cfg.Email.EffectivePollingInterval(), logger)
	go poller.Run(ctx)
	if workflowBotClient != nil {
		go workflowBotClient.StartPolling(ctx, botHandler.Handle)
	}
	startDeploymentWatch(ctx, cfg, newDeploymentWatchClient(cfg, logger), telegramClient, logger)
	startApplicationWatch(ctx, cfg, newApplicationWatchClient(cfg, logger), telegramClient, logger)

	var deliveries sync.WaitGroup
	srv := newHTTPServer(cfg, telegramClient, &deliveries, logger)
	startServer(srv, logger)

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	shutdownServer(srv, sched, &deliveries, cfg.Server.ShutdownTimeout, logger)
	logger.Info("Server exited")
}

// setupWorkflowBot builds the command bot and its handler when any workflow,
// restart, job or deployment menu is configured, and registers their commands and schedules.
// Without commands it returns nil values.
func setupWorkflowBot(cfg *config.Config, adder scheduleAdder, logger *zap.Logger) (*telegram.Client, *handlers.BotHandler, error) {
	if !hasBotCommands(cfg) {
		return nil, nil, nil
	}
	if cfg.WorkflowBot.BotToken == "" {
		return nil, nil, errors.New("workflow_bot bot_token is required when workflows, restarts, jobs or deployment_menu are configured")
	}
	workflowBotClient := newTelegramClient(cfg, cfg.WorkflowBot.BotToken, logger)

	kubeClient := newKubeClient(cfg, logger)
	var watchedNamespaces []string
	if cfg.DeploymentWatch != nil {
		watchedNamespaces = cfg.Kubernetes.AllowedNamespaces
	}
	deps := handlers.BotHandlerDeps{
		GitHubClient:      newGitHubClient(cfg, logger),
		KubeClient:        kubeClient,
		DeploymentLister:  kubeClient,
		TelegramClient:    workflowBotClient,
		HTMLClient:        workflowBotClient,
		InlineClient:      workflowBotClient,
		JobClient:         kubeClient,
		Workflows:         cfg.Workflows,
		Restarts:          cfg.Restarts,
		Jobs:              cfg.Jobs,
		DeploymentMenu:    cfg.DeploymentMenu,
		AllowedNamespaces: cfg.Kubernetes.AllowedNamespaces,
		WatchedNamespaces: watchedNamespaces,
		OriginAnnotation:  cfg.Kubernetes.RestartOriginAnnotation,
		GitHubWebURL:      cfg.GitHub.WebURL,
		RestartReady:      cfg.RestartReady,
		Catalog:           cfg.Catalog,
		Logger:            logger,
	}
	specs := handlers.NewCommandSpecs(deps)
	botHandler := handlers.NewBotHandler(deps, specs)

	if err := registerCommands(workflowBotClient, adder, handlers.NewScheduledRunner(deps), specs); err != nil {
		return nil, nil, fmt.Errorf("register bot commands: %w", err)
	}
	return workflowBotClient, botHandler, nil
}

// hasBotCommands reports whether any command that runs on the workflow bot is configured.
func hasBotCommands(cfg *config.Config) bool {
	return len(cfg.Workflows) > 0 || len(cfg.Restarts) > 0 || len(cfg.Jobs) > 0 || cfg.DeploymentMenu != nil
}

// setupDeploymentWatch builds the Deployment rollout watcher when deployment_watch is configured.
// Without the section it returns nil, so no Kubernetes watch request is started.
func setupDeploymentWatch(
	cfg *config.Config,
	kubeClient deploywatch.DeploymentClient,
	messenger deploywatch.HTMLPublisher,
	logger *zap.Logger,
) *deploywatch.Watcher[kube.Deployment] {
	if cfg.DeploymentWatch == nil || kubeClient == nil {
		return nil
	}
	w := cfg.DeploymentWatch
	source := deploywatch.NewFilter(
		deploywatch.NewKubeDeploymentSource(kubeClient),
		cfg.Kubernetes.AllowedNamespaces,
		func(d kube.Deployment) string { return d.Namespace },
	)
	reducer := deploywatch.NewDeploymentReducer(deploywatch.DeploymentReducerConfig{
		Debounce:         w.Debounce,
		RolloutTimeout:   w.RolloutTimeout,
		OriginAnnotation: cfg.Kubernetes.RestartOriginAnnotation,
	})
	notifier := newDeploymentNotifier(w, cfg.Catalog, messenger, logger)
	return deploywatch.NewWatcher(source, reducer, notifier, deploywatch.WatcherConfig{
		PollInterval: w.PollInterval,
		BackoffMin:   w.ReconnectBackoff.Min,
		BackoffMax:   w.ReconnectBackoff.Max,
	}, logger)
}

// newDeploymentNotifier returns the grouping notifier when w.GroupWindow is positive, and the
// plain CatalogNotifier otherwise.
func newDeploymentNotifier(
	w *config.DeploymentWatchConfig,
	catalog deploywatch.CatalogRenderer,
	publisher deploywatch.HTMLPublisher,
	logger *zap.Logger,
) deploywatch.Notifier {
	base := deploywatch.NewCatalogNotifier(catalog, publisher, w.TelegramChatID, logger)
	if w.GroupWindow > 0 {
		return deploywatch.NewGroupingNotifier(base, publisher, deploywatch.GroupingConfig{
			ChatID:  w.TelegramChatID,
			Window:  w.GroupWindow,
			MaxHold: w.RolloutTimeout + w.PollInterval,
			Logger:  logger,
		})
	}
	return base
}

// startDeploymentWatch starts the Deployment rollout watcher in a goroutine tied to ctx.
// It returns a channel closed when the goroutine exits, or nil when the watcher is disabled.
func startDeploymentWatch(
	ctx context.Context,
	cfg *config.Config,
	kubeClient deploywatch.DeploymentClient,
	messenger deploywatch.HTMLPublisher,
	logger *zap.Logger,
) <-chan struct{} {
	watcher := setupDeploymentWatch(cfg, kubeClient, messenger, logger)
	if watcher == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		watcher.Run(ctx)
	}()
	return done
}

// setupApplicationWatch builds the ArgoCD Application watcher when application_watch is configured.
// Without the section it returns nil, so no Kubernetes watch request is started.
func setupApplicationWatch(
	cfg *config.Config,
	kubeClient deploywatch.ApplicationClient,
	messenger deploywatch.HTMLPublisher,
	logger *zap.Logger,
) *deploywatch.Watcher[kube.Application] {
	if cfg.ApplicationWatch == nil || kubeClient == nil {
		return nil
	}
	w := cfg.ApplicationWatch
	backoff := applicationWatchBackoff(cfg)
	source := deploywatch.NewFilter(
		deploywatch.NewKubeApplicationSource(kubeClient, w.Namespace),
		[]string{w.Namespace},
		func(a kube.Application) string { return a.Namespace },
	)
	reducer := deploywatch.NewApplicationReducer()
	notifier := deploywatch.NewCatalogNotifier(cfg.Catalog, messenger, w.TelegramChatID, logger)
	return deploywatch.NewWatcher(source, reducer, notifier, deploywatch.WatcherConfig{
		BackoffMin: backoff.Min,
		BackoffMax: backoff.Max,
	}, logger)
}

// applicationWatchBackoff returns deployment_watch.reconnect_backoff when deployment_watch
// is configured, or the default watch backoff bounds otherwise.
func applicationWatchBackoff(cfg *config.Config) config.ReconnectBackoffConfig {
	if cfg.DeploymentWatch != nil {
		return cfg.DeploymentWatch.ReconnectBackoff
	}
	return config.ReconnectBackoffConfig{
		Min: config.DefaultWatchBackoffMin,
		Max: config.DefaultWatchBackoffMax,
	}
}

// startApplicationWatch starts the ArgoCD Application watcher in a goroutine tied to ctx.
// It returns a channel closed when the goroutine exits, or nil when the watcher is disabled.
func startApplicationWatch(
	ctx context.Context,
	cfg *config.Config,
	kubeClient deploywatch.ApplicationClient,
	messenger deploywatch.HTMLPublisher,
	logger *zap.Logger,
) <-chan struct{} {
	watcher := setupApplicationWatch(cfg, kubeClient, messenger, logger)
	if watcher == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		watcher.Run(ctx)
	}()
	return done
}

// setupEmailRoutingSync registers the scheduled lldap -> Cloudflare Email Routing destination sync
// when the email_routing_sync section is configured.
func setupEmailRoutingSync(cfg *config.Config, notifier emailsync.Notifier, adder scheduleAdder, logger *zap.Logger) error {
	if cfg.EmailRoutingSync == nil {
		return nil
	}
	s := cfg.EmailRoutingSync
	lldapClient := emailsync.NewLLDAPClient(emailsync.LLDAPConfig{
		BaseURL:          s.LLDAP.URL,
		Username:         s.LLDAP.Username,
		Password:         s.LLDAP.Password,
		HTTP:             s.LLDAP.HTTP.Settings(),
		MaxResponseBytes: s.LLDAP.HTTP.MaxResponseBytes,
	}, logger)
	cfClient := emailsync.NewCloudflareClient(emailsync.CloudflareConfig{
		AccountID:        s.Cloudflare.AccountID,
		APIToken:         s.Cloudflare.APIToken,
		APIURL:           s.Cloudflare.APIURL,
		HTTP:             s.Cloudflare.HTTP.Settings(),
		MaxResponseBytes: s.Cloudflare.HTTP.MaxResponseBytes,
	}, logger)
	syncer := emailsync.NewSyncer(lldapClient, cfClient, notifier, cfg.Catalog, emailsync.SyncerConfig{
		ExcludeUsers:   s.ExcludeUsers,
		WarnThreshold:  s.WarnThreshold,
		Limit:          config.CloudflareEmailDestinationLimit,
		TelegramChatID: s.TelegramChatID,
	}, logger)
	return adder.Add("email_routing_sync", s.Schedule, syncer.RunScheduled)
}

// menuPublisher publishes the command menu to Telegram.
type menuPublisher interface {
	SetMyCommands(commands []tgbotapi.BotCommand) error
}

// scheduleAdder registers a named cron entry.
type scheduleAdder interface {
	Add(name, spec string, fn func()) error
}

// registerCommands makes one pass over specs: each command goes into the Telegram menu, and each
// scheduled one is registered through adder. The menu is published last, in config order.
func registerCommands(menu menuPublisher, adder scheduleAdder, runner *handlers.ScheduledRunner, specs []handlers.CommandSpec) error {
	commands := make([]tgbotapi.BotCommand, 0, len(specs))
	for _, spec := range specs {
		commands = append(commands, tgbotapi.BotCommand{Command: spec.Name(), Description: spec.Description()})
		if spec.Schedule() == "" {
			continue
		}
		if err := adder.Add(spec.Name(), spec.Schedule(), runner.Wrap(spec)); err != nil {
			return fmt.Errorf("schedule %q: %w", spec.Name(), err)
		}
	}
	if err := menu.SetMyCommands(commands); err != nil {
		return fmt.Errorf("set Telegram commands: %w", err)
	}
	return nil
}

// lazyScheduler creates the scheduler when the first schedule is added, so no scheduler exists
// when no command has a schedule.
type lazyScheduler struct {
	loc    *time.Location
	logger *zap.Logger
	sched  *scheduler.Scheduler
}

func (l *lazyScheduler) Add(name, spec string, fn func()) error {
	if l.sched == nil {
		l.sched = scheduler.New(l.loc, l.logger)
	}
	return l.sched.Add(name, spec, fn)
}

// newTelegramClient builds a client for token. The notifications bot and the workflow bot share the
// telegram.http settings, each with its own token.
func newTelegramClient(cfg *config.Config, token string, logger *zap.Logger) *telegram.Client {
	h := cfg.Telegram.HTTP
	return telegram.NewClient(telegram.Config{
		Token:         token,
		Logger:        logger,
		HTTP:          h.Settings(),
		PollTimeout:   h.PollTimeout,
		MaxAttempts:   h.MaxAttempts,
		RetryBackoff:  h.RetryBackoff,
		MaxRetryAfter: h.MaxRetryAfter,
	})
}

// newGitHubClient returns nil, an untyped nil interface, when no workflow is configured.
func newGitHubClient(cfg *config.Config, logger *zap.Logger) handlers.WorkflowDispatcher {
	if len(cfg.Workflows) == 0 {
		return nil
	}
	if cfg.GitHub.Token == "" {
		logger.Fatal("GitHub token is required when workflows are configured")
	}
	return github.NewClient(github.Config{
		Token:            cfg.GitHub.Token,
		APIURL:           cfg.GitHub.APIURL,
		HTTP:             cfg.GitHub.HTTP.Settings(),
		MaxResponseBytes: cfg.GitHub.HTTP.MaxResponseBytes,
	}, logger)
}

// needsKubeClient reports whether any Kubernetes-backed bot feature is configured.
func needsKubeClient(cfg *config.Config) bool {
	return len(cfg.Restarts) > 0 || len(cfg.Jobs) > 0 || cfg.DeploymentMenu != nil
}

// newDeploymentWatchClient returns the Kubernetes client of the rollout watcher, or nil when
// deployment_watch is not configured.
func newDeploymentWatchClient(cfg *config.Config, logger *zap.Logger) deploywatch.DeploymentClient {
	if cfg.DeploymentWatch == nil {
		return nil
	}
	client, err := kube.NewInClusterClient(logger, cfg.Kubernetes.HTTP.Settings(), cfg.Kubernetes.HTTP.MaxResponseBytes)
	if err != nil {
		logger.Fatal("Failed to build Kubernetes client for the deployment watch", zap.Error(err))
	}
	return client
}

// newApplicationWatchClient returns the Kubernetes client of the ArgoCD Application watcher, or nil when
// application_watch is not configured.
func newApplicationWatchClient(cfg *config.Config, logger *zap.Logger) deploywatch.ApplicationClient {
	if cfg.ApplicationWatch == nil {
		return nil
	}
	client, err := kube.NewInClusterClient(logger, cfg.Kubernetes.HTTP.Settings(), cfg.Kubernetes.HTTP.MaxResponseBytes)
	if err != nil {
		logger.Fatal("Failed to build Kubernetes client for the application watch", zap.Error(err))
	}
	return client
}

// newKubeClient returns nil, an untyped nil interface, when no restart, job or deployment menu is configured.
func newKubeClient(cfg *config.Config, logger *zap.Logger) handlers.KubeClient {
	if !needsKubeClient(cfg) {
		return nil
	}
	kubeClient, err := kube.NewInClusterClient(logger, cfg.Kubernetes.HTTP.Settings(), cfg.Kubernetes.HTTP.MaxResponseBytes)
	if err != nil {
		logger.Fatal("Failed to build Kubernetes client for restarts, jobs or deployment menu", zap.Error(err))
	}
	return kubeClient
}

// newHTTPServer wires the webhook routes and returns the server, not yet listening.
func newHTTPServer(cfg *config.Config, telegramClient *telegram.Client, deliveries *sync.WaitGroup, logger *zap.Logger) *http.Server {
	router := mux.NewRouter()
	registerRoutes(router, cfg, handlers.RouteEnv{
		Telegram:         telegramClient,
		DependencyReport: cfg.DependencyReport,
		Catalog:          cfg.Catalog,
		Location:         cfg.Location,
		Sender:           telegramClient,
		Deliveries:       deliveries,
		Logger:           logger,
	})

	return &http.Server{
		Addr:         cfg.Server.Address,
		Handler:      router,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
	}
}

// startServer listens in the background; a listen failure is fatal.
func startServer(srv *http.Server, logger *zap.Logger) {
	go func() {
		logger.Info("Starting server", zap.String("address", srv.Addr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal("Failed to start server", zap.Error(err))
		}
	}()
}

// shutdownServer stops the scheduler, then the HTTP server, then waits for pending deliveries,
// all within the shutdown timeout.
func shutdownServer(srv *http.Server, sched *scheduler.Scheduler, deliveries *sync.WaitGroup, timeout time.Duration, logger *zap.Logger) {
	if sched != nil {
		logger.Info("Stopping scheduler...")
		sched.Stop()
	}
	logger.Info("Shutting down server...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), timeout)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Fatal("Server forced to shutdown", zap.Error(err))
	}
	waitDeliveries(shutdownCtx, deliveries, logger)
}

// waitDeliveries waits for deliveries to finish until ctx expires. A nil WaitGroup is a no-op.
func waitDeliveries(ctx context.Context, deliveries *sync.WaitGroup, logger *zap.Logger) {
	if deliveries == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		deliveries.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.Warn("Timed out waiting for pending deliveries", zap.Error(ctx.Err()))
	}
}

// routeEntry is one route to mount: a hook entry, or the dependency_report section.
type routeEntry struct {
	hook        config.WebhookConfig
	fromSection bool
}

// registerRoutes mounts a POST route for each configured hook, plus the dependency report when its
// section is set. Each route comes from the factory registered for its name and source.
func registerRoutes(router *mux.Router, cfg *config.Config, env handlers.RouteEnv) {
	entries := make([]routeEntry, 0, len(cfg.Hook)+1)
	for _, hook := range cfg.Hook {
		entries = append(entries, routeEntry{hook: hook})
	}
	// The section is top-level and its path comes from its settings, not from a hook entry.
	if cfg.DependencyReport != nil {
		entries = append(entries, routeEntry{hook: config.WebhookConfig{Name: handlers.DependencyReportRoute}, fromSection: true})
	}
	for _, entry := range entries {
		mountRoute(router, entry, env)
	}
}

// mountRoute builds the route of an entry through its factory and mounts it for POST. An unknown
// name, or a name the entry's source may not use, is logged and skipped.
func mountRoute(router *mux.Router, entry routeEntry, env handlers.RouteEnv) {
	hook := entry.hook
	factory, ok := handlers.LookupRouteFactory(hook.Name, entry.fromSection)
	if !ok {
		env.Logger.Warn("Unknown webhook type", zap.String("name", hook.Name))
		return
	}
	route, err := factory(hook, env)
	if err != nil {
		env.Logger.Warn("Skipped webhook route", zap.String("name", hook.Name), zap.Error(err))
		return
	}
	router.Handle(route.Path, route.Handler).Methods("POST")
	env.Logger.Info("Registered webhook route", zap.String("name", hook.Name), zap.String("path", route.Path))
}
