package main

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/config"
	"automation-hub/internal/handlers"
	"automation-hub/internal/messages"
	"automation-hub/internal/services/deploywatch"
	"automation-hub/internal/services/kube"
)

type noopSender struct{}

func (noopSender) SendHTML(string, string) error { return nil }

func (noopSender) SendDocument(string, string, string, []byte) error { return nil }

// routesFor registers the routes of cfg on a fresh router, with the default catalog and zone.
func routesFor(t *testing.T, cfg *config.Config) *mux.Router {
	t.Helper()
	return routesWith(t, cfg, zap.NewNop())
}

// routesWith is routesFor with the given logger, so a test can read what the registration logged.
func routesWith(t *testing.T, cfg *config.Config, logger *zap.Logger) *mux.Router {
	t.Helper()
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/Guayaquil")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Catalog, cfg.Location = cat, loc
	router := mux.NewRouter()
	registerRoutes(router, cfg, handlers.RouteEnv{
		DependencyReport: cfg.DependencyReport,
		Catalog:          cat,
		Location:         loc,
		Sender:           noopSender{},
		Logger:           logger,
	})
	return router
}

// jobPost is a Job request for a failed Renovate run, which needs no report file.
func jobPost(t *testing.T, path, token string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("exit_code", "1"); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Report-Token", token)
	return req
}

func TestRegisterRoutesDependencyReport(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		token      string
		wantStatus int
	}{
		{name: "custom path is accepted", path: "/hooks/deps", token: "secret", wantStatus: http.StatusAccepted},
		{name: "custom path needs the token", path: "/hooks/deps", wantStatus: http.StatusUnauthorized},
		{name: "old path is gone", path: "/webhook/dependency-report", token: "secret", wantStatus: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := routesFor(t, &config.Config{DependencyReport: &config.DependencyReportConfig{
				WebhookToken: "secret", TelegramChatID: "1", Path: "/hooks/deps", TokenHeader: "X-Report-Token",
				MaxBodyBytes: 1 << 20, DocumentName: "dependency-report-{date}.html", ExportName: "dependency-updates-{date}.yaml", DateLayout: "2006-01-02",
			}})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, jobPost(t, tt.path, tt.token))
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestRegisterRoutesNotConfigured(t *testing.T) {
	router := routesFor(t, &config.Config{})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, jobPost(t, "/webhook/dependency-report", "secret"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 without the dependency_report section", rec.Code)
	}
}

func TestRegisterRoutesQbittorrent(t *testing.T) {
	cfg := &config.Config{Hook: []config.WebhookConfig{{
		Name: "qbittorrent", Path: "/webhook/qbittorrent",
		Config: config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "Downloaded: %s at %s"},
	}}}
	router := routesFor(t, cfg)
	post := httptest.NewRecorder()
	router.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Debian ISO","save_path":"/downloads"}`)))
	if post.Code != http.StatusOK {
		t.Errorf("POST status = %d, want 200", post.Code)
	}
	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/webhook/qbittorrent", nil))
	if get.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", get.Code)
	}
}

func TestRegisterRoutesUnknownHookWarns(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := &config.Config{Hook: []config.WebhookConfig{{Name: "unknown-hook", Path: "/webhook/unknown"}}}
	router := routesWith(t, cfg, zap.New(core))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhook/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 for an unknown hook", rec.Code)
	}
	warned := logs.FilterMessage("Unknown webhook type").All()
	if len(warned) != 1 || warned[0].ContextMap()["name"] != "unknown-hook" {
		t.Errorf("warnings = %v, want one naming unknown-hook", warned)
	}
}

// TestRegisterRoutesQbittorrentMissing checks that without a qbittorrent hook its path has no route.
func TestRegisterRoutesQbittorrentMissing(t *testing.T) {
	cfg := &config.Config{Hook: []config.WebhookConfig{{Name: "sonarr", Path: "/webhook/sonarr"}}}
	router := routesWith(t, cfg, zap.NewNop())

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhook/qbittorrent", strings.NewReader("{")))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 without a qbittorrent hook", rec.Code)
	}
}

// TestRegisterRoutesHookNamedDependencyReportIgnored checks that a hook entry named dependency-report
// is unknown: the report route mounts once, from its section, and the entry only logs a warning.
func TestRegisterRoutesHookNamedDependencyReportIgnored(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	cfg := &config.Config{
		Hook: []config.WebhookConfig{{Name: "dependency-report", Path: "/hooks/deps"}},
		DependencyReport: &config.DependencyReportConfig{
			WebhookToken: "secret", TelegramChatID: "1", Path: "/hooks/deps", TokenHeader: "X-Report-Token",
			MaxBodyBytes: 1 << 20, DocumentName: "dependency-report-{date}.html", ExportName: "dependency-updates-{date}.yaml", DateLayout: "2006-01-02",
		},
	}
	router := routesWith(t, cfg, zap.New(core))

	warned := logs.FilterMessage("Unknown webhook type").All()
	if len(warned) != 1 || warned[0].ContextMap()["name"] != "dependency-report" {
		t.Errorf("warnings = %v, want one naming dependency-report", warned)
	}
	if registered := logs.FilterMessage("Registered webhook route").All(); len(registered) != 1 {
		t.Errorf("registered routes = %d, want 1", len(registered))
	}
	mounted := 0
	err := router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tmpl, err := route.GetPathTemplate()
		if err != nil {
			return err
		}
		if tmpl == "/hooks/deps" {
			mounted++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if mounted != 1 {
		t.Errorf("routes on /hooks/deps = %d, want 1", mounted)
	}
}

// TestJobSchedulesUseConfiguredZone registers a job schedule in a non-default zone: the scheduler
// runs in that zone, so the next run is Monday 09:00 in Europe/Madrid.
func TestJobSchedulesUseConfiguredZone(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Location: madrid,
		Jobs: []config.JobCommandConfig{{
			Command: "run_dependency_report", Namespace: "internal-apps", CronJob: "dependency-report", Schedule: "0 9 * * 1",
		}},
	}
	core, logs := observer.New(zap.InfoLevel)
	deps := handlers.BotHandlerDeps{Jobs: cfg.Jobs, Logger: zap.New(core)}
	lazy := &lazyScheduler{loc: cfg.Location, logger: zap.New(core)}
	if err := registerCommands(&fakeMenu{}, lazy, handlers.NewScheduledRunner(deps), handlers.NewCommandSpecs(deps)); err != nil {
		t.Fatalf("registerCommands() error = %v", err)
	}
	sched := lazy.sched
	if sched == nil {
		t.Fatal("registerCommands() created no scheduler for a scheduled job")
	}
	sched.Start()
	defer sched.Stop()

	started := logs.FilterMessage("Scheduler started").All()
	if len(started) != 1 || started[0].ContextMap()["timezone"] != "Europe/Madrid" {
		t.Fatalf("scheduler started = %v, want timezone Europe/Madrid", started)
	}
	next := logs.FilterMessage("Next scheduled run").All()
	if len(next) != 1 {
		t.Fatalf("next runs logged = %d, want 1", len(next))
	}
	nextRun, _ := next[0].ContextMap()["next_run"].(string)
	at, err := time.Parse(time.RFC3339, nextRun)
	if err != nil {
		t.Fatalf("next_run %q: %v", nextRun, err)
	}
	if local := at.In(madrid); local.Weekday() != time.Monday || local.Hour() != 9 || local.Minute() != 0 {
		t.Errorf("next run = %s, want Monday 09:00 in Europe/Madrid", local)
	}
}

// fakeMenu records the commands published to Telegram, and returns err when it is set.
type fakeMenu struct {
	commands []tgbotapi.BotCommand
	err      error
}

func (f *fakeMenu) SetMyCommands(commands []tgbotapi.BotCommand) error {
	f.commands = commands
	return f.err
}

// fakeAdder records the names of the schedules registered.
type fakeAdder struct {
	names []string
}

func (f *fakeAdder) Add(name, _ string, _ func()) error {
	f.names = append(f.names, name)
	return nil
}

func TestRegisterCommandsOneLoop(t *testing.T) {
	deps := handlers.BotHandlerDeps{
		Workflows: []config.WorkflowCommandConfig{{Command: "run_cleanup", Description: "Cleanup", Schedule: "0 9 * * 2,5"}},
		Restarts:  []config.RestartCommandConfig{{Command: "restart_runner", Description: "Restart"}},
		Jobs:      []config.JobCommandConfig{{Command: "run_dependency_report", Description: "Report", Schedule: "0 9 * * 1"}},
	}
	menu, adder := &fakeMenu{}, &fakeAdder{}
	if err := registerCommands(menu, adder, handlers.NewScheduledRunner(deps), handlers.NewCommandSpecs(deps)); err != nil {
		t.Fatalf("registerCommands() error = %v", err)
	}

	var got []string
	for _, c := range menu.commands {
		got = append(got, c.Command)
	}
	if want := []string{"run_cleanup", "restart_runner", "run_dependency_report"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("menu = %v, want %v", got, want)
	}
	if want := []string{"run_cleanup", "run_dependency_report"}; strings.Join(adder.names, ",") != strings.Join(want, ",") {
		t.Errorf("schedules = %v, want %v: the restart has no schedule", adder.names, want)
	}
}

// TestRegisterCommandsMenuRejectedReturnsError checks that a menu Telegram rejects comes back as an
// error, so main exits before it starts polling.
func TestRegisterCommandsMenuRejectedReturnsError(t *testing.T) {
	rejected := errors.New("telegram: 400 Bad Request")
	deps := handlers.BotHandlerDeps{Workflows: []config.WorkflowCommandConfig{{Command: "run_cleanup", Description: "Cleanup"}}}
	err := registerCommands(&fakeMenu{err: rejected}, &fakeAdder{}, handlers.NewScheduledRunner(deps), handlers.NewCommandSpecs(deps))
	if !errors.Is(err, rejected) {
		t.Errorf("registerCommands() error = %v, want it to wrap %v", err, rejected)
	}
}

// TestNewHTTPServerUsesConfiguredTimeouts checks that the server takes its read and write timeouts from the config.
func TestNewHTTPServerUsesConfiguredTimeouts(t *testing.T) {
	cfg := &config.Config{Server: config.ServerConfig{
		Address:         ":0",
		ReadTimeout:     7 * time.Second,
		WriteTimeout:    9 * time.Second,
		ShutdownTimeout: 11 * time.Second,
	}}
	srv := newHTTPServer(cfg, nil, nil, zap.NewNop())
	if srv.ReadTimeout != 7*time.Second || srv.WriteTimeout != 9*time.Second {
		t.Errorf("timeouts = read %s, write %s; want 7s and 9s", srv.ReadTimeout, srv.WriteTimeout)
	}
}

func TestNewGitHubClientNilWhenUnconfigured(t *testing.T) {
	if client := newGitHubClient(&config.Config{}, zap.NewNop()); client != nil {
		t.Errorf("newGitHubClient() = %#v, want a nil interface without workflows", client)
	}
}

func TestNewKubeClientNilWhenUnconfigured(t *testing.T) {
	if client := newKubeClient(&config.Config{}, zap.NewNop()); client != nil {
		t.Errorf("newKubeClient() = %#v, want a nil interface without restarts or jobs", client)
	}
}

func TestRegisterCommandsOrder(t *testing.T) {
	tests := []struct {
		name          string
		deps          handlers.BotHandlerDeps
		wantCommands  []string
		wantSchedules []string
	}{
		{
			name: "workflow, restart, job, then deployment menu",
			deps: handlers.BotHandlerDeps{
				Workflows:      []config.WorkflowCommandConfig{{Command: "run_cleanup", Description: "Cleanup", Schedule: "0 9 * * 2,5"}},
				Restarts:       []config.RestartCommandConfig{{Command: "restart_runner", Description: "Restart"}},
				Jobs:           []config.JobCommandConfig{{Command: "run_dependency_report", Description: "Report", Schedule: "0 9 * * 1"}},
				DeploymentMenu: &config.DeploymentMenuConfig{Command: "restart", Description: "Restart a Deployment", PageSize: 8, ConfirmTimeout: 2 * time.Minute},
			},
			wantCommands:  []string{"run_cleanup", "restart_runner", "run_dependency_report", "restart"},
			wantSchedules: []string{"run_cleanup", "run_dependency_report"},
		},
		{
			name: "custom menu command published last without default restart",
			deps: handlers.BotHandlerDeps{
				Workflows:      []config.WorkflowCommandConfig{{Command: "run_cleanup", Description: "Cleanup"}},
				Restarts:       []config.RestartCommandConfig{{Command: "restart_runner", Description: "Restart"}},
				DeploymentMenu: &config.DeploymentMenuConfig{Command: "pick_restart", Description: "Pick Deployment", PageSize: 5, ConfirmTimeout: 2 * time.Minute},
			},
			wantCommands: []string{"run_cleanup", "restart_runner", "pick_restart"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			menu, adder := &fakeMenu{}, &fakeAdder{}
			if err := registerCommands(menu, adder, handlers.NewScheduledRunner(tt.deps), handlers.NewCommandSpecs(tt.deps)); err != nil {
				t.Fatalf("registerCommands() error = %v", err)
			}
			var got []string
			for _, c := range menu.commands {
				got = append(got, c.Command)
			}
			if strings.Join(got, ",") != strings.Join(tt.wantCommands, ",") {
				t.Errorf("commands = %v, want %v", got, tt.wantCommands)
			}
			if strings.Join(adder.names, ",") != strings.Join(tt.wantSchedules, ",") {
				t.Errorf("schedules = %v, want %v", adder.names, tt.wantSchedules)
			}
		})
	}
}

type menuTokenCase struct {
	name           string
	cfg            *config.Config
	wantErr        bool
	wantErrContain string
	wantNeedsKube  bool
}

func TestMenuRequiresWorkflowBotToken(t *testing.T) {
	tests := []menuTokenCase{
		{
			name:          "no commands returns nil without token",
			cfg:           &config.Config{},
			wantErr:       false,
			wantNeedsKube: false,
		},
		{
			name: "menu without workflow_bot.bot_token fails",
			cfg: &config.Config{
				DeploymentMenu: &config.DeploymentMenuConfig{
					Command:        "restart",
					PageSize:       8,
					ConfirmTimeout: 2 * time.Minute,
				},
			},
			wantErr:        true,
			wantErrContain: "workflow_bot bot_token",
			wantNeedsKube:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runMenuTokenCase(t, tt)
		})
	}
}

func runMenuTokenCase(t *testing.T, tt menuTokenCase) {
	if got := needsKubeClient(tt.cfg); got != tt.wantNeedsKube {
		t.Errorf("needsKubeClient() = %v, want %v", got, tt.wantNeedsKube)
	}
	client, handler, err := setupWorkflowBot(tt.cfg, &fakeAdder{}, zap.NewNop())
	nilBoth := client == nil && handler == nil
	if tt.wantErr {
		assertWorkflowBotErr(t, err, tt.wantErrContain)
		assertNilBot(t, nilBoth, "expected nil client and handler on error")
		return
	}
	if err != nil {
		t.Fatalf("setupWorkflowBot() unexpected error = %v", err)
	}
	assertNilBot(t, nilBoth, "expected nil client and handler when no commands configured")
}

func assertWorkflowBotErr(t *testing.T, err error, wantContain string) {
	t.Helper()
	if err == nil {
		t.Fatalf("setupWorkflowBot() error = nil, want error containing %q", wantContain)
	}
	if !strings.Contains(err.Error(), wantContain) {
		t.Errorf("setupWorkflowBot() error = %q, want it to contain %q", err.Error(), wantContain)
	}
}

func assertNilBot(t *testing.T, nilBoth bool, msg string) {
	t.Helper()
	if !nilBoth {
		t.Error(msg)
	}
}

func TestSetupEmailRoutingSync(t *testing.T) {
	t.Run("disabled when nil", func(t *testing.T) {
		adder := &fakeAdder{}
		if err := setupEmailRoutingSync(&config.Config{}, noopSender{}, adder, zap.NewNop()); err != nil {
			t.Fatalf("setupEmailRoutingSync() error = %v", err)
		}
		if len(adder.names) != 0 {
			t.Errorf("registered schedules = %v, want none", adder.names)
		}
	})

	t.Run("registers schedule when configured", func(t *testing.T) {
		cat, err := messages.Load(nil)
		if err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{
			Catalog: cat,
			EmailRoutingSync: &config.EmailRoutingSyncConfig{
				Schedule:       "*/15 * * * *",
				TelegramChatID: "123",
				ExcludeUsers:   []string{"admin", "authelia"},
				WarnThreshold:  180,
				LLDAP:          config.LLDAPSyncConfig{URL: "http://lldap:17170", Username: "r", Password: "p"},
				Cloudflare:     config.CloudflareEmailSyncConfig{AccountID: "a", APIToken: "t", APIURL: "https://api.cloudflare.com/client/v4"},
			},
		}
		adder := &fakeAdder{}
		if err := setupEmailRoutingSync(cfg, noopSender{}, adder, zap.NewNop()); err != nil {
			t.Fatalf("setupEmailRoutingSync() error = %v", err)
		}
		if len(adder.names) != 1 || adder.names[0] != "email_routing_sync" {
			t.Errorf("registered schedules = %v, want [email_routing_sync]", adder.names)
		}
	})
}

type fakeDeploymentWatchClient struct {
	listCalls  atomic.Int32
	watchCalls atomic.Int32
	items      []kube.Deployment
	events     []kube.WatchEvent[kube.Deployment]
}

func (f *fakeDeploymentWatchClient) ListDeployments(context.Context) ([]kube.Deployment, string, error) {
	f.listCalls.Add(1)
	return f.items, "100", nil
}

func (f *fakeDeploymentWatchClient) WatchDeployments(ctx context.Context, _ string, handle func(kube.WatchEvent[kube.Deployment])) error {
	f.watchCalls.Add(1)
	for _, ev := range f.events {
		handle(ev)
	}
	<-ctx.Done()
	return ctx.Err()
}

type captureHTMLMessenger struct {
	mu      sync.Mutex
	chatIDs []string
	texts   []string
	edits   int
	nextID  int
	notify  chan struct{}
}

func (m *captureHTMLMessenger) SendHTMLMessage(chatID, message string) (int, error) {
	m.mu.Lock()
	m.chatIDs = append(m.chatIDs, chatID)
	m.texts = append(m.texts, message)
	m.nextID++
	id := m.nextID
	m.mu.Unlock()
	if m.notify != nil {
		select {
		case m.notify <- struct{}{}:
		default:
		}
	}
	return id, nil
}

func (m *captureHTMLMessenger) EditHTML(string, int, string) error {
	m.mu.Lock()
	m.edits++
	m.mu.Unlock()
	return nil
}

type deploymentWatchCase struct {
	name            string
	cfg             *config.Config
	events          []kube.WatchEvent[kube.Deployment]
	wantStarted     bool
	wantChatID      string
	wantTextContain string
}

func TestSetupDeploymentWatch(t *testing.T) {
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatal(err)
	}

	seedItems := []kube.Deployment{
		{
			Namespace:          "internal-apps",
			Name:               "automation-hub",
			Generation:         7,
			ObservedGeneration: 7,
			Replicas:           1,
			StatusReplicas:     1,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
			Revision:           "7",
			Images:             []string{"ghcr.io/example/hub:v1.0.0"},
		},
	}
	watchEvents := []kube.WatchEvent[kube.Deployment]{
		{
			Type:            kube.WatchModified,
			ResourceVersion: "101",
			Object: kube.Deployment{
				Namespace:          "monitoring",
				Name:               "grafana",
				Generation:         2,
				ObservedGeneration: 2,
				Replicas:           1,
				StatusReplicas:     1,
				UpdatedReplicas:    1,
				ReadyReplicas:      1,
				AvailableReplicas:  1,
				Revision:           "2",
				Images:             []string{"grafana/grafana:11.0"},
			},
		},
		{
			Type:            kube.WatchModified,
			ResourceVersion: "102",
			Object: kube.Deployment{
				Namespace:          "internal-apps",
				Name:               "automation-hub",
				Generation:         8,
				ObservedGeneration: 8,
				Replicas:           1,
				StatusReplicas:     1,
				UpdatedReplicas:    1,
				ReadyReplicas:      1,
				AvailableReplicas:  1,
				Revision:           "8",
				Images:             []string{"ghcr.io/example/hub:v1.1.0"},
			},
		},
	}
	customOriginEvents := []kube.WatchEvent[kube.Deployment]{
		{
			Type:            kube.WatchModified,
			ResourceVersion: "103",
			Object: kube.Deployment{
				Namespace:          "internal-apps",
				Name:               "automation-hub",
				Generation:         8,
				ObservedGeneration: 8,
				Replicas:           1,
				StatusReplicas:     1,
				UpdatedReplicas:    1,
				ReadyReplicas:      1,
				AvailableReplicas:  1,
				Revision:           "8",
				RestartedAt:        "2026-12-01T10:00:00Z",
				Annotations:        map[string]string{"ops.example.com/origin": "2026-12-01T10:00:00Z Telegram /restart by @px1"},
				Images:             []string{"ghcr.io/example/hub:v1.0.0"},
			},
		},
	}

	tests := []deploymentWatchCase{
		{
			name:        "disabled when deployment_watch is absent",
			cfg:         &config.Config{Catalog: cat},
			events:      watchEvents,
			wantStarted: false,
		},
		{
			name: "starts watcher goroutine and notifies configured chat",
			cfg: &config.Config{
				Catalog: cat,
				Kubernetes: config.KubernetesConfig{
					AllowedNamespaces: []string{"internal-apps"},
				},
				DeploymentWatch: &config.DeploymentWatchConfig{
					TelegramChatID: "987654321",
					Debounce:       10 * time.Second,
					RolloutTimeout: 10 * time.Minute,
					PollInterval:   time.Hour,
					ReconnectBackoff: config.ReconnectBackoffConfig{
						Min: time.Second,
						Max: time.Minute,
					},
				},
			},
			events:      watchEvents,
			wantStarted: true,
			wantChatID:  "987654321",
		},
		{
			name: "passes custom restart_origin_annotation key to reducer",
			cfg: &config.Config{
				Catalog: cat,
				Kubernetes: config.KubernetesConfig{
					AllowedNamespaces:       []string{"internal-apps"},
					RestartOriginAnnotation: "ops.example.com/origin",
				},
				DeploymentWatch: &config.DeploymentWatchConfig{
					TelegramChatID: "987654321",
					Debounce:       10 * time.Second,
					RolloutTimeout: 10 * time.Minute,
					PollInterval:   time.Hour,
					ReconnectBackoff: config.ReconnectBackoffConfig{
						Min: time.Second,
						Max: time.Minute,
					},
				},
			},
			events:          customOriginEvents,
			wantStarted:     true,
			wantChatID:      "987654321",
			wantTextContain: "👤 Telegram /restart by @px1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runDeploymentWatchCase(t, tt, seedItems)
		})
	}
}

func runDeploymentWatchCase(t *testing.T, tt deploymentWatchCase, seed []kube.Deployment) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &fakeDeploymentWatchClient{items: seed, events: tt.events}
	messenger := &captureHTMLMessenger{notify: make(chan struct{}, 1)}

	done := startDeploymentWatch(ctx, tt.cfg, client, messenger, zap.NewNop())
	if !tt.wantStarted {
		if done != nil {
			t.Fatal("startDeploymentWatch() started a goroutine when disabled")
		}
		if client.listCalls.Load() != 0 || client.watchCalls.Load() != 0 {
			t.Errorf("kube calls = (list=%d, watch=%d), want (0, 0)", client.listCalls.Load(), client.watchCalls.Load())
		}
		return
	}
	if done == nil {
		t.Fatal("startDeploymentWatch() returned nil when deployment_watch is configured")
	}

	awaitWatchNotification(t, messenger)

	cancel()
	awaitWatchStopped(t, done)

	assertWatchKubeCalls(t, client)
	assertWatchNotification(t, messenger, tt.wantChatID, tt.wantTextContain)
}

func awaitWatchNotification(t *testing.T, messenger *captureHTMLMessenger) {
	t.Helper()
	select {
	case <-messenger.notify:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch notification")
	}
}

func awaitWatchStopped(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher goroutine did not stop after context cancellation")
	}
}

func assertWatchKubeCalls(t *testing.T, client *fakeDeploymentWatchClient) {
	t.Helper()
	if client.listCalls.Load() != 1 || client.watchCalls.Load() != 1 {
		t.Errorf("kube calls = (list=%d, watch=%d), want (1, 1)", client.listCalls.Load(), client.watchCalls.Load())
	}
}

func assertWatchNotification(t *testing.T, messenger *captureHTMLMessenger, wantChatID, wantContain string) {
	t.Helper()
	messenger.mu.Lock()
	defer messenger.mu.Unlock()
	if len(messenger.chatIDs) != 1 || messenger.chatIDs[0] != wantChatID {
		t.Errorf("notified chats = %v, want [%s]", messenger.chatIDs, wantChatID)
	}
	if !strings.Contains(messenger.texts[0], "internal-apps/automation-hub") {
		t.Errorf("message = %q, want internal-apps/automation-hub", messenger.texts[0])
	}
	if wantContain != "" && !strings.Contains(messenger.texts[0], wantContain) {
		t.Errorf("message = %q, want it to contain %q", messenger.texts[0], wantContain)
	}
}

type fakeApplicationWatchClient struct {
	mu             sync.Mutex
	listCalls      atomic.Int32
	watchCalls     atomic.Int32
	listNamespace  string
	watchNamespace string
	items          []kube.Application
	events         []kube.WatchEvent[kube.Application]
}

func (f *fakeApplicationWatchClient) ListApplications(_ context.Context, namespace string) ([]kube.Application, string, error) {
	f.mu.Lock()
	f.listNamespace = namespace
	f.mu.Unlock()
	f.listCalls.Add(1)
	return f.items, "55210", nil
}

func (f *fakeApplicationWatchClient) WatchApplications(ctx context.Context, namespace, _ string, handle func(kube.WatchEvent[kube.Application])) error {
	f.mu.Lock()
	f.watchNamespace = namespace
	f.mu.Unlock()
	f.watchCalls.Add(1)
	for _, ev := range f.events {
		handle(ev)
	}
	<-ctx.Done()
	return ctx.Err()
}

type applicationWatchTestCase struct {
	name            string
	cfg             *config.Config
	events          []kube.WatchEvent[kube.Application]
	wantStarted     bool
	wantNamespace   string
	wantChatID      string
	wantTextContain string
	wantBackoffMin  time.Duration
	wantBackoffMax  time.Duration
}

func TestSetupApplicationWatch(t *testing.T) {
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatal(err)
	}

	seedItems := []kube.Application{
		{
			Namespace:    "argocd",
			Name:         "media-stack",
			HealthStatus: "Healthy",
		},
	}
	watchEvents := []kube.WatchEvent[kube.Application]{
		{
			Type:            kube.WatchModified,
			ResourceVersion: "55211",
			Object: kube.Application{
				Namespace:    "other-ns",
				Name:         "ignored-app",
				HealthStatus: "Degraded",
			},
		},
		{
			Type:            kube.WatchModified,
			ResourceVersion: "55212",
			Object: kube.Application{
				Namespace:     "argocd",
				Name:          "media-stack",
				HealthStatus:  "Degraded",
				SyncRevisions: []string{"5.3.0", "904c40b82f463f8c749e2914f28bf19e3a15afc3"},
			},
		},
	}

	tests := []applicationWatchTestCase{
		{
			name:        "absent section makes no request",
			cfg:         &config.Config{Catalog: cat},
			events:      watchEvents,
			wantStarted: false,
		},
		{
			name: "present section starts watcher with configured chat and deployment_watch backoff",
			cfg: &config.Config{
				Catalog: cat,
				DeploymentWatch: &config.DeploymentWatchConfig{
					TelegramChatID: "111",
					ReconnectBackoff: config.ReconnectBackoffConfig{
						Min: 2 * time.Second,
						Max: 30 * time.Second,
					},
				},
				ApplicationWatch: &config.ApplicationWatchConfig{
					Namespace:      "argocd",
					TelegramChatID: "222333444",
				},
			},
			events:          watchEvents,
			wantStarted:     true,
			wantNamespace:   "argocd",
			wantChatID:      "222333444",
			wantTextContain: "Revision: 904c40b",
			wantBackoffMin:  2 * time.Second,
			wantBackoffMax:  30 * time.Second,
		},
		{
			name: "absent deployment_watch uses default backoff",
			cfg: &config.Config{
				Catalog: cat,
				ApplicationWatch: &config.ApplicationWatchConfig{
					Namespace:      "argocd",
					TelegramChatID: "555666777",
				},
			},
			events:          watchEvents,
			wantStarted:     true,
			wantNamespace:   "argocd",
			wantChatID:      "555666777",
			wantTextContain: "argocd/media-stack",
			wantBackoffMin:  config.DefaultWatchBackoffMin,
			wantBackoffMax:  config.DefaultWatchBackoffMax,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runApplicationWatchTestCase(t, tt, seedItems)
		})
	}
}

func runApplicationWatchTestCase(t *testing.T, tt applicationWatchTestCase, seed []kube.Application) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &fakeApplicationWatchClient{items: seed, events: tt.events}
	messenger := &captureHTMLMessenger{notify: make(chan struct{}, 1)}

	done := startApplicationWatch(ctx, tt.cfg, client, messenger, zap.NewNop())
	if !tt.wantStarted {
		if done != nil {
			t.Fatal("startApplicationWatch() started a goroutine when disabled")
		}
		if client.listCalls.Load() != 0 || client.watchCalls.Load() != 0 {
			t.Errorf("kube calls = (list=%d, watch=%d), want (0, 0)", client.listCalls.Load(), client.watchCalls.Load())
		}
		return
	}
	if done == nil {
		t.Fatal("startApplicationWatch() returned nil when application_watch is configured")
	}

	backoff := applicationWatchBackoff(tt.cfg)
	if backoff.Min != tt.wantBackoffMin || backoff.Max != tt.wantBackoffMax {
		t.Errorf("applicationWatchBackoff() = (%s, %s), want (%s, %s)",
			backoff.Min, backoff.Max, tt.wantBackoffMin, tt.wantBackoffMax)
	}

	awaitWatchNotification(t, messenger)
	cancel()
	awaitWatchStopped(t, done)

	assertApplicationWatchCalls(t, client, tt.wantNamespace)
	assertApplicationWatchNotification(t, messenger, tt.wantChatID, tt.wantTextContain)
}

func assertApplicationWatchCalls(t *testing.T, client *fakeApplicationWatchClient, wantNS string) {
	t.Helper()
	if client.listCalls.Load() != 1 || client.watchCalls.Load() != 1 {
		t.Errorf("kube calls = (list=%d, watch=%d), want (1, 1)", client.listCalls.Load(), client.watchCalls.Load())
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.listNamespace != wantNS || client.watchNamespace != wantNS {
		t.Errorf("namespaces = (list=%q, watch=%q), want (%q, %q)", client.listNamespace, client.watchNamespace, wantNS, wantNS)
	}
}

func assertApplicationWatchNotification(t *testing.T, messenger *captureHTMLMessenger, wantChatID, wantContain string) {
	t.Helper()
	messenger.mu.Lock()
	defer messenger.mu.Unlock()
	if len(messenger.chatIDs) != 1 || messenger.chatIDs[0] != wantChatID {
		t.Errorf("notified chats = %v, want [%s]", messenger.chatIDs, wantChatID)
	}
	if !strings.Contains(messenger.texts[0], "argocd/media-stack") {
		t.Errorf("message = %q, want argocd/media-stack", messenger.texts[0])
	}
	if wantContain != "" && !strings.Contains(messenger.texts[0], wantContain) {
		t.Errorf("message = %q, want it to contain %q", messenger.texts[0], wantContain)
	}
}

func TestNewDeploymentNotifier(t *testing.T) {
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		groupWindow time.Duration
		wantPlain   bool
		wantSends   int
		wantEdits   int
	}{
		{
			name:        "zero window returns plain CatalogNotifier",
			groupWindow: 0,
			wantPlain:   true,
			wantSends:   2,
			wantEdits:   0,
		},
		{
			name:        "positive window returns grouping notifier",
			groupWindow: 5 * time.Minute,
			wantPlain:   false,
			wantSends:   1,
			wantEdits:   1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertDeploymentNotifierSelection(t, cat, tt.groupWindow, tt.wantPlain, tt.wantSends, tt.wantEdits)
		})
	}
}

func assertDeploymentNotifierSelection(
	t *testing.T,
	cat *messages.Catalog,
	groupWindow time.Duration,
	wantPlain bool,
	wantSends, wantEdits int,
) {
	t.Helper()
	pub := &captureHTMLMessenger{}
	w := &config.DeploymentWatchConfig{
		TelegramChatID: "123456789",
		GroupWindow:    groupWindow,
		RolloutTimeout: 10 * time.Minute,
	}
	notifier := newDeploymentNotifier(w, cat, pub, zap.NewNop())

	_, isPlain := notifier.(*deploywatch.CatalogNotifier)
	if isPlain != wantPlain {
		t.Errorf("notifier is *CatalogNotifier = %v, want %v", isPlain, wantPlain)
	}

	for _, deploy := range []string{"app-a", "app-b"} {
		msg := deploywatch.Message{
			Key: deploywatch.KeyWatchCompleted,
			Vars: map[string]string{
				"namespace":  "apps",
				"deployment": deploy,
				"revision":   "1",
			},
			Images: []deploywatch.Item{{Key: deploywatch.KeyWatchImageTag, Vars: map[string]string{"tag": "v1"}}},
			Lines: []deploywatch.OptionalLine{
				{Placeholder: "origin_line", Key: deploywatch.KeyWatchOriginLine, Var: "origin"},
				{Placeholder: "duration_line", Key: deploywatch.KeyWatchDurationReadyLine, Var: "duration"},
			},
		}
		if err := notifier.Notify(msg); err != nil {
			t.Fatalf("Notify(%s) error = %v", deploy, err)
		}
	}
	if len(pub.texts) != wantSends || pub.edits != wantEdits {
		t.Errorf("sends=%d edits=%d, want sends=%d edits=%d", len(pub.texts), pub.edits, wantSends, wantEdits)
	}
}

func TestShutdownServerWaitsForDeliveries(t *testing.T) {
	t.Run("waits until slow delivery finishes", func(t *testing.T) {
		var wg sync.WaitGroup
		var finished atomic.Bool
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(80 * time.Millisecond)
			finished.Store(true)
		}()

		core, logs := observer.New(zap.WarnLevel)
		srv := &http.Server{Handler: http.NewServeMux(), ReadHeaderTimeout: time.Second}
		shutdownServer(srv, nil, &wg, time.Second, zap.New(core))

		if !finished.Load() {
			t.Error("shutdownServer returned before slow delivery finished")
		}
		if logs.Len() != 0 {
			t.Errorf("unexpected warnings: %v", logs.All())
		}
	})

	t.Run("stops waiting at timeout and warns", func(t *testing.T) {
		var wg sync.WaitGroup
		release := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-release
		}()
		defer close(release)

		core, logs := observer.New(zap.WarnLevel)
		srv := &http.Server{Handler: http.NewServeMux(), ReadHeaderTimeout: time.Second}
		start := time.Now()
		shutdownServer(srv, nil, &wg, 50*time.Millisecond, zap.New(core))
		elapsed := time.Since(start)

		if elapsed >= 500*time.Millisecond {
			t.Errorf("shutdownServer waited %s, want it to stop near 50ms timeout", elapsed)
		}
		if logs.FilterMessage("Timed out waiting for pending deliveries").Len() != 1 {
			t.Errorf("warnings = %v, want one timeout warning", logs.All())
		}
	})

	t.Run("nil waitgroup is safe", func(t *testing.T) {
		srv := &http.Server{Handler: http.NewServeMux(), ReadHeaderTimeout: time.Second}
		shutdownServer(srv, nil, nil, time.Second, zap.NewNop())
	})
}
