package handlers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/config"
	"automation-hub/internal/services/kube"
)

type callbackRoutingCase struct {
	name              string
	updates           []tgbotapi.Update
	answerErr         error
	wantEdits         int
	wantAnswers       int
	wantFirstAnswer   string
	wantRestartCalls  int
	wantErrorLogCount int
}

func TestBotHandlerCallbackRouting(t *testing.T) {
	items := append(makeDeployments("infrastructure", 2), makeDeployments("internal-apps", 2)...)
	menuCfg := &config.DeploymentMenuConfig{
		Command:        "restart",
		Description:    "Restart a Deployment",
		AllowedChatIDs: []string{"123456789"},
		Columns:        2,
		PageSize:       1,
		ConfirmTimeout: 2 * time.Minute,
	}
	restartCfg := config.RestartCommandConfig{
		Command:        "restart_runner",
		Namespace:      "infrastructure",
		Deployment:     "github-runner",
		AllowedChatIDs: []string{"123456789"},
	}

	tests := []callbackRoutingCase{
		{
			name: "p|2 is routed to the deployment menu and answered once",
			updates: []tgbotapi.Update{
				{CallbackQuery: callbackQuery("cb-p2", 123456789, 10, "p|2")},
			},
			wantEdits:   1,
			wantAnswers: 1,
		},
		{
			name: "unknown prefix x|1 is answered with bot.unknown_command and does not edit",
			updates: []tgbotapi.Update{
				{CallbackQuery: callbackQuery("cb-x1", 123456789, 10, "x|1")},
			},
			wantEdits:       0,
			wantAnswers:     1,
			wantFirstAnswer: "❓ Unknown command.",
		},
		{
			name: "failed callback answer is logged and next command update is still handled",
			updates: []tgbotapi.Update{
				{CallbackQuery: callbackQuery("cb-fail", 123456789, 10, "x|1")},
				commandUpdate("/restart_runner", 123456789),
			},
			answerErr:         errors.New("telegram: 502 Bad Gateway"),
			wantEdits:         0,
			wantAnswers:       1,
			wantFirstAnswer:   "❓ Unknown command.",
			wantRestartCalls:  1,
			wantErrorLogCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runCallbackRoutingCase(t, tt, items, menuCfg, restartCfg)
		})
	}
}

func runCallbackRoutingCase(t *testing.T, tt callbackRoutingCase, items []kube.Deployment, menuCfg *config.DeploymentMenuConfig, restartCfg config.RestartCommandConfig) {
	core, logs := observer.New(zap.ErrorLevel)
	lister := &fakeDeploymentLister{items: items}
	inline := &fakeInlineMessenger{answerErr: tt.answerErr}
	restarter := &fakeRestarter{}
	messenger := &fakeMessenger{}
	deps := BotHandlerDeps{
		KubeClient:        restarter,
		DeploymentLister:  lister,
		TelegramClient:    messenger,
		InlineClient:      inline,
		Restarts:          []config.RestartCommandConfig{restartCfg},
		DeploymentMenu:    menuCfg,
		AllowedNamespaces: []string{"infrastructure", "internal-apps"},
		RestartReady:      config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
		Logger:            zap.New(core),
	}
	handler := newBotHandler(deps)

	for _, u := range tt.updates {
		handler.Handle(u)
	}

	assertRoutingResults(t, inline, restarter, messenger, logs, tt)
}

func assertRoutingResults(t *testing.T, inline *fakeInlineMessenger, restarter *fakeRestarter, messenger *fakeMessenger, logs *observer.ObservedLogs, tt callbackRoutingCase) {
	t.Helper()
	if len(inline.edits) != tt.wantEdits {
		t.Errorf("edits = %d, want %d", len(inline.edits), tt.wantEdits)
	}
	if len(inline.answers) != tt.wantAnswers {
		t.Fatalf("answers = %d, want %d", len(inline.answers), tt.wantAnswers)
	}
	if tt.wantFirstAnswer != "" && inline.answers[0].text != tt.wantFirstAnswer {
		t.Errorf("first answer = %q, want %q", inline.answers[0].text, tt.wantFirstAnswer)
	}
	if restarter.calls != tt.wantRestartCalls {
		t.Errorf("restart calls = %d, want %d", restarter.calls, tt.wantRestartCalls)
	}
	if tt.wantRestartCalls > 0 {
		msgs := waitForMessageCount(t, messenger, 2, time.Second)
		if !strings.Contains(msgs[0], "restart triggered") {
			t.Errorf("restart message = %q, want restart triggered", msgs[0])
		}
	}
	if got := logs.FilterMessage("Failed to answer Telegram callback query").Len(); got != tt.wantErrorLogCount {
		t.Errorf("answer failure logs = %d, want %d", got, tt.wantErrorLogCount)
	}
}

// TestBotHandlerKnownCommandsReachOwnExecutor checks that workflows, restarts, jobs, and the
// deployment menu all route to their own executor under one BotHandler.
func TestBotHandlerKnownCommandsReachOwnExecutor(t *testing.T) {
	dispatcher := &fakeDispatcher{runURL: "https://github.com/org/repo/actions/runs/1"}
	restarter := &fakeRestarter{}
	creator := &fakeJobCreator{}
	lister := &fakeDeploymentLister{items: []kube.Deployment{{Namespace: "internal-apps", Name: "hub"}}}
	messenger := &fakeMessenger{}
	inline := &fakeInlineMessenger{}
	handler := newBotHandler(BotHandlerDeps{
		GitHubClient:      dispatcher,
		KubeClient:        restarter,
		DeploymentLister:  lister,
		JobClient:         creator,
		TelegramClient:    messenger,
		InlineClient:      inline,
		Workflows:         []config.WorkflowCommandConfig{{Command: "run_cleanup", AllowedChatIDs: []string{"123"}}},
		Restarts:          []config.RestartCommandConfig{{Command: "restart_runner", Namespace: "infrastructure", Deployment: "github-runner", AllowedChatIDs: []string{"123"}}},
		Jobs:              []config.JobCommandConfig{{Command: "run_dependency_report", Namespace: "internal-apps", CronJob: "dependency-report", AllowedChatIDs: []string{"123"}}},
		DeploymentMenu:    &config.DeploymentMenuConfig{Command: "restart", AllowedChatIDs: []string{"123"}, Columns: 2, PageSize: 20, ConfirmTimeout: 2 * time.Minute},
		AllowedNamespaces: []string{"internal-apps"},
		Logger:            zap.NewNop(),
	})

	handler.Handle(commandUpdate("/run_cleanup", 123))
	handler.Handle(commandUpdate("/restart_runner", 123))
	handler.Handle(commandUpdate("/run_dependency_report", 123))
	handler.Handle(commandUpdate("/restart", 123))

	waitForMessageCount(t, messenger, 4, time.Second)
	if dispatcher.calls != 1 {
		t.Errorf("workflow calls = %d, want 1", dispatcher.calls)
	}
	if restarter.calls != 1 {
		t.Errorf("restart calls = %d, want 1", restarter.calls)
	}
	if len(creator.cronJobs) != 1 {
		t.Errorf("job calls = %d, want 1", len(creator.cronJobs))
	}
	if len(inline.sent) != 1 {
		t.Errorf("menu inline messages = %d, want 1", len(inline.sent))
	}
}

type fakeHTMLTelegramClient struct {
	fakeMessenger
	htmlMessages []string
	htmlErr      error
}

func (f *fakeHTMLTelegramClient) SendHTML(chatID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chatIDs = append(f.chatIDs, chatID)
	f.htmlMessages = append(f.htmlMessages, text)
	return f.htmlErr
}

func TestWithDefaultsHTMLClient(t *testing.T) {
	htmlCapable := &fakeHTMLTelegramClient{}
	explicitHTML := &fakeHTMLTelegramClient{}
	plainOnly := &fakeMessenger{}

	tests := []struct {
		name           string
		deps           BotHandlerDeps
		wantHTMLClient HTMLMessenger
	}{
		{
			name:           "defaults HTMLClient from TelegramClient when it implements HTMLMessenger",
			deps:           BotHandlerDeps{TelegramClient: htmlCapable},
			wantHTMLClient: htmlCapable,
		},
		{
			name:           "keeps explicit HTMLClient over TelegramClient",
			deps:           BotHandlerDeps{TelegramClient: htmlCapable, HTMLClient: explicitHTML},
			wantHTMLClient: explicitHTML,
		},
		{
			name:           "leaves HTMLClient nil when TelegramClient does not implement HTMLMessenger",
			deps:           BotHandlerDeps{TelegramClient: plainOnly},
			wantHTMLClient: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.deps.withDefaults()
			if got.HTMLClient != tt.wantHTMLClient {
				t.Errorf("HTMLClient = %#v, want %#v", got.HTMLClient, tt.wantHTMLClient)
			}
		})
	}
}

func TestTelegramUserLabel(t *testing.T) {
	tests := []struct {
		name string
		user *tgbotapi.User
		want string
	}{
		{name: "username takes precedence with @ prefix", user: &tgbotapi.User{UserName: "px1", FirstName: "Pedro"}, want: "@px1"},
		{name: "first name used when username empty", user: &tgbotapi.User{FirstName: "Pedro"}, want: "Pedro"},
		{name: "nil sender gives empty string", user: nil, want: ""},
		{name: "empty fields give empty string", user: &tgbotapi.User{}, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := telegramUserLabel(tt.user); got != tt.want {
				t.Errorf("telegramUserLabel(%+v) = %q, want %q", tt.user, got, tt.want)
			}
		})
	}
}

type recordingSpec struct {
	name    string
	allowed bool
	gotChat string
	gotFrom string
	calls   int
}

func (s *recordingSpec) Name() string                                      { return s.name }
func (s *recordingSpec) Description() string                               { return "" }
func (s *recordingSpec) Schedule() string                                  { return "" }
func (s *recordingSpec) Authorize(string) bool                             { return s.allowed }
func (s *recordingSpec) Chats() []string                                   { return nil }
func (s *recordingSpec) FailureKey() string                                { return "" }
func (s *recordingSpec) RunScheduled(context.Context) ([]zap.Field, error) { return nil, nil }
func (s *recordingSpec) Run(_ context.Context, chatID, from string) {
	s.calls++
	s.gotChat = chatID
	s.gotFrom = from
}

func TestHandleSendsSenderLabel(t *testing.T) {
	tests := []struct {
		name     string
		user     *tgbotapi.User
		wantFrom string
	}{
		{name: "username sender", user: &tgbotapi.User{UserName: "px1"}, wantFrom: "@px1"},
		{name: "first name only sender", user: &tgbotapi.User{FirstName: "Pedro"}, wantFrom: "Pedro"},
		{name: "nil sender", user: nil, wantFrom: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := &recordingSpec{name: "ping", allowed: true}
			handler := NewBotHandler(BotHandlerDeps{Logger: zap.NewNop()}, []CommandSpec{spec})
			update := commandUpdate("/ping", 123)
			update.Message.From = tt.user

			handler.Handle(update)

			if spec.calls != 1 || spec.gotChat != "123" || spec.gotFrom != tt.wantFrom {
				t.Errorf("Run recorded (calls=%d, chat=%q, from=%q), want (1, \"123\", %q)", spec.calls, spec.gotChat, spec.gotFrom, tt.wantFrom)
			}
		})
	}
}
