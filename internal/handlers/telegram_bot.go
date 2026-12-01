package handlers

import (
	"context"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"automation-hub/internal/config"
	"automation-hub/internal/messages"
	"automation-hub/internal/services/kube"
	"automation-hub/internal/services/telegram"
)

// The interfaces below are what the command types need. They are consumer-defined: each one lists
// only the methods its caller uses.

// WorkflowDispatcher starts a GitHub Actions workflow.
type WorkflowDispatcher interface {
	DispatchWorkflow(ctx context.Context, owner, repo, workflowFile, ref string) (string, error)
}

// DeploymentRestarter restarts a Deployment and waits for its rollout.
type DeploymentRestarter interface {
	RestartDeployment(ctx context.Context, namespace, deployment, originAnnotation, origin string) error
	WaitForRollout(ctx context.Context, namespace, deployment string, pollInterval time.Duration) error
}

// DeploymentLister lists Deployments from the Kubernetes API.
type DeploymentLister interface {
	ListDeployments(ctx context.Context) ([]kube.Deployment, string, error)
}

// JobCreator creates a Job from a CronJob.
type JobCreator interface {
	CreateJobFromCronJob(ctx context.Context, namespace, name string) (string, error)
}

// KubeClient is the Kubernetes client that serves restarts, jobs and the deployment menu.
type KubeClient interface {
	DeploymentRestarter
	JobCreator
	DeploymentLister
}

// TelegramMessenger sends a text to a chat.
type TelegramMessenger interface {
	SendMessage(string, string) error
}

// HTMLMessenger sends an HTML-formatted message to a chat.
type HTMLMessenger interface {
	SendHTML(chatID, text string) error
}

// InlineMessenger sends and edits inline keyboards and answers callback queries.
type InlineMessenger interface {
	SendInlineKeyboard(chatID, text string, rows [][]telegram.CallbackButton) error
	EditInlineKeyboard(chatID string, messageID int, text string, rows [][]telegram.CallbackButton) error
	AnswerCallback(callbackID, text string) error
}

// CallbackHandler handles Telegram callback queries whose data starts with one of its Prefixes.
// Implementations must answer every callback query once.
type CallbackHandler interface {
	Prefixes() []string
	HandleCallback(ctx context.Context, cb *tgbotapi.CallbackQuery)
}

// BotHandlerDeps holds the clients and the command configuration of the bot. A client may be nil
// when no configured command uses it. The settings left at zero take their defaults.
type BotHandlerDeps struct {
	GitHubClient      WorkflowDispatcher
	KubeClient        DeploymentRestarter
	DeploymentLister  DeploymentLister
	TelegramClient    TelegramMessenger
	HTMLClient        HTMLMessenger
	InlineClient      InlineMessenger
	JobClient         JobCreator
	Workflows         []config.WorkflowCommandConfig
	Restarts          []config.RestartCommandConfig
	Jobs              []config.JobCommandConfig
	DeploymentMenu    *config.DeploymentMenuConfig
	AllowedNamespaces []string
	WatchedNamespaces []string
	OriginAnnotation  string
	GitHubWebURL      string
	RestartReady      config.RestartReadyConfig
	Catalog           *messages.Catalog
	Logger            *zap.Logger
}

type callbackRoute struct {
	prefix  string
	handler CallbackHandler
}

// BotHandler routes the command updates received through Telegram long polling. It checks that
// the command exists and that the chat may run it, then hands it to the command's spec.
type BotHandler struct {
	replier
	inline    InlineMessenger
	specs     map[string]CommandSpec
	callbacks []callbackRoute
}

// NewBotHandler routes updates to specs, which the caller builds once with NewCommandSpecs and shares
// with the menu and the scheduler. deps supplies only the messenger, catalog and logger.
func NewBotHandler(deps BotHandlerDeps, specs []CommandSpec) *BotHandler {
	d := deps.withDefaults()
	byName := make(map[string]CommandSpec, len(specs))
	var callbacks []callbackRoute
	for _, spec := range specs {
		byName[spec.Name()] = spec
		if cbHandler, ok := spec.(CallbackHandler); ok {
			for _, prefix := range cbHandler.Prefixes() {
				callbacks = append(callbacks, callbackRoute{prefix: prefix, handler: cbHandler})
			}
		}
	}
	return &BotHandler{
		replier:   newReplier(d),
		inline:    d.InlineClient,
		specs:     byName,
		callbacks: callbacks,
	}
}

func (h *BotHandler) Handle(update tgbotapi.Update) {
	if update.CallbackQuery != nil {
		h.handleCallback(update.CallbackQuery)
		return
	}
	if update.Message == nil || !update.Message.IsCommand() {
		return
	}

	commandName := update.Message.Command()
	chatID := strconv.FormatInt(update.Message.Chat.ID, 10)

	spec, exists := h.specs[commandName]
	if !exists {
		h.reply(chatID, "bot.unknown_command", nil)
		return
	}
	if !spec.Authorize(chatID) {
		h.logger.Warn("Unauthorized Telegram workflow command attempt",
			zap.String("command", commandName),
			zap.String("chat_id", chatID),
			zap.String("username", username(update.Message)))
		h.reply(chatID, "bot.unauthorized", nil)
		return
	}
	spec.Run(context.Background(), chatID, telegramUserLabel(update.Message.From))
}

// handleCallback routes cb to the registered CallbackHandler matching its data prefix, or answers
// with bot.unknown_command when no handler owns the prefix.
func (h *BotHandler) handleCallback(cb *tgbotapi.CallbackQuery) {
	for _, route := range h.callbacks {
		if strings.HasPrefix(cb.Data, route.prefix) {
			route.handler.HandleCallback(context.Background(), cb)
			return
		}
	}
	text, err := h.catalog.Render("bot.unknown_command", nil)
	if err != nil {
		h.logger.Error("Failed to render bot text", zap.String("key", "bot.unknown_command"), zap.Error(err))
		return
	}
	if h.inline == nil {
		return
	}
	if err := h.inline.AnswerCallback(cb.ID, text); err != nil {
		h.logger.Error("Failed to answer Telegram callback query",
			zap.String("callback_id", cb.ID),
			zap.Error(err))
	}
}

func username(message *tgbotapi.Message) string {
	if message.From == nil {
		return ""
	}
	return message.From.UserName
}

// telegramUserLabel formats a Telegram sender as @username, falling back to FirstName,
// or empty when the sender is nil or has neither field.
func telegramUserLabel(user *tgbotapi.User) string {
	if user == nil {
		return ""
	}
	if name := strings.TrimSpace(user.UserName); name != "" {
		return "@" + name
	}
	return strings.TrimSpace(user.FirstName)
}
