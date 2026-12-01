package handlers

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"automation-hub/internal/config"
	"automation-hub/internal/services/kube"
	"automation-hub/internal/services/telegram"
)

// Callback data prefixes owned by deploymentMenuCommand. Each payload carries only a page number,
// a live-list index, or a short counter id so callback data stays well within Telegram's 64-byte limit.
const (
	callbackPrefixPage    = "p|"
	callbackPrefixSelect  = "s|"
	callbackPrefixConfirm = "y|"
	callbackPrefixCancel  = "n|"

	menuButtonPrev   = "⬅️ Previous"
	menuButtonNext   = "Next ➡️"
	menuButtonYes    = "✅ Yes"
	menuButtonCancel = "❌ Cancel"
)

// errMenuNotScheduled is returned when the deployment menu command is asked to run from the scheduler.
var errMenuNotScheduled = errors.New("deployment menu command has no schedule")

// deploymentMenuCommand lists allowlisted Deployments as paginated inline buttons, asks for
// confirmation, and triggers restarts through the shared rolloutRunner.
type deploymentMenuCommand struct {
	command
	lister            DeploymentLister
	inline            InlineMessenger
	runner            *rolloutRunner
	pending           *pendingStore
	allowedNamespaces map[string]struct{}
	pageSize          int
	now               func() time.Time
}

func newDeploymentMenuCommand(deps BotHandlerDeps, cfg config.DeploymentMenuConfig) *deploymentMenuCommand {
	d := deps.withDefaults()
	allowed := make(map[string]struct{}, len(d.AllowedNamespaces))
	for _, ns := range d.AllowedNamespaces {
		allowed[ns] = struct{}{}
	}
	return &deploymentMenuCommand{
		command:           newCommand(d, cfg.Command, cfg.Description, "", "", cfg.AllowedChatIDs),
		lister:            d.DeploymentLister,
		inline:            d.InlineClient,
		runner:            newRolloutRunner(d),
		pending:           newPendingStore(cfg.ConfirmTimeout),
		allowedNamespaces: allowed,
		pageSize:          cfg.PageSize,
		now:               time.Now,
	}
}

// Prefixes returns the callback data prefixes handled by the deployment menu.
func (m *deploymentMenuCommand) Prefixes() []string {
	return []string{
		callbackPrefixPage,
		callbackPrefixSelect,
		callbackPrefixConfirm,
		callbackPrefixCancel,
	}
}

// Run lists allowlisted Deployments live and sends the first page to chatID.
func (m *deploymentMenuCommand) Run(ctx context.Context, chatID string) {
	items, err := m.listAllowed(ctx)
	if err != nil {
		m.logger.Error("Failed to list deployments for menu",
			zap.Error(err),
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		if text, ok := m.render("menu.failed", nil); ok {
			m.sendInline(chatID, text, nil)
		}
		return
	}
	if len(items) == 0 {
		if text, ok := m.render("menu.empty", nil); ok {
			m.sendInline(chatID, text, nil)
		}
		return
	}
	text, rows, ok := m.renderPage(items, 1)
	if !ok {
		return
	}
	m.sendInline(chatID, text, rows)
}

// RunScheduled always fails: the interactive deployment menu has no schedule.
func (m *deploymentMenuCommand) RunScheduled(context.Context) ([]zap.Field, error) {
	return []zap.Field{zap.String("command", m.name)}, errMenuNotScheduled
}

// HandleCallback validates authorization and routes menu button taps. Every callback is answered once.
func (m *deploymentMenuCommand) HandleCallback(ctx context.Context, cb *tgbotapi.CallbackQuery) {
	chatID, messageID, ok := callbackTarget(cb)
	if !ok || !m.Authorize(chatID) {
		m.logger.Warn("Unauthorized Telegram menu callback attempt",
			zap.String("command", m.name),
			zap.String("chat_id", chatID),
			zap.String("username", callbackUsername(cb)))
		m.answerKey(cb.ID, "menu.unauthorized", nil)
		return
	}

	switch {
	case strings.HasPrefix(cb.Data, callbackPrefixPage):
		m.handlePage(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixPage))
	case strings.HasPrefix(cb.Data, callbackPrefixSelect):
		m.handleSelect(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixSelect))
	case strings.HasPrefix(cb.Data, callbackPrefixConfirm):
		m.handleConfirm(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixConfirm))
	case strings.HasPrefix(cb.Data, callbackPrefixCancel):
		m.handleCancel(cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixCancel))
	default:
		m.answerKey(cb.ID, "bot.unknown_command", nil)
	}
}

func (m *deploymentMenuCommand) handlePage(ctx context.Context, callbackID, chatID string, messageID int, rawPage string) {
	page, err := strconv.Atoi(rawPage)
	if err != nil {
		m.answerKey(callbackID, "bot.unknown_command", nil)
		return
	}
	items, err := m.listAllowed(ctx)
	if err != nil {
		m.logger.Error("Failed to list deployments for menu",
			zap.Error(err),
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	if len(items) == 0 {
		if text, ok := m.render("menu.empty", nil); ok {
			m.editInline(chatID, messageID, text, nil)
		}
		m.answer(callbackID, "")
		return
	}
	totalPages := pageCount(len(items), m.pageSize)
	if page < 1 || page > totalPages {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	text, rows, ok := m.renderPage(items, page)
	if !ok {
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	m.editInline(chatID, messageID, text, rows)
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleSelect(ctx context.Context, callbackID, chatID string, messageID int, rawIndex string) {
	idx, err := strconv.Atoi(rawIndex)
	if err != nil || idx < 0 {
		m.answerKey(callbackID, "bot.unknown_command", nil)
		return
	}
	items, err := m.listAllowed(ctx)
	if err != nil {
		m.logger.Error("Failed to list deployments for menu",
			zap.Error(err),
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	if idx >= len(items) {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	dep := items[idx]
	id := m.pending.Add(chatID, dep.Namespace, dep.Name, m.now())
	text, ok := m.render("menu.confirm", map[string]string{
		"namespace":  dep.Namespace,
		"deployment": dep.Name,
	})
	if !ok {
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	rows := [][]telegram.CallbackButton{{
		{Text: menuButtonYes, Data: callbackPrefixConfirm + id},
		{Text: menuButtonCancel, Data: callbackPrefixCancel + id},
	}}
	m.editInline(chatID, messageID, text, rows)
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleConfirm(ctx context.Context, callbackID, chatID string, messageID int, id string) {
	if id == "" {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	entry, err := m.pending.Take(id, chatID, m.now())
	if errors.Is(err, errPendingUnauthorized) {
		m.logger.Warn("Cross-chat restart confirmation attempt",
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		m.answerKey(callbackID, "menu.unauthorized", nil)
		return
	}
	if err != nil {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	if text, ok := m.render("menu.confirm", map[string]string{
		"namespace":  entry.namespace,
		"deployment": entry.name,
	}); ok {
		m.editInline(chatID, messageID, text, nil)
	}
	m.answer(callbackID, "")
	m.runner.Start(ctx, chatID, entry.namespace, entry.name)
}

func (m *deploymentMenuCommand) handleCancel(callbackID, chatID string, messageID int, id string) {
	if id == "" {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	_, err := m.pending.Take(id, chatID, m.now())
	if errors.Is(err, errPendingUnauthorized) {
		m.logger.Warn("Cross-chat restart cancel attempt",
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		m.answerKey(callbackID, "menu.unauthorized", nil)
		return
	}
	if err != nil {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	if text, ok := m.render("menu.cancelled", nil); ok {
		m.editInline(chatID, messageID, text, nil)
	}
	m.answer(callbackID, "")
}

// listAllowed lists Deployments from Kubernetes, filters to allowedNamespaces, and sorts by
// namespace then name so list indices are deterministic.
func (m *deploymentMenuCommand) listAllowed(ctx context.Context) ([]kube.Deployment, error) {
	if m.lister == nil {
		return nil, errors.New("deployment lister is not configured")
	}
	all, _, err := m.lister.ListDeployments(ctx)
	if err != nil {
		return nil, err
	}
	filtered := make([]kube.Deployment, 0, len(all))
	for _, dep := range all {
		if _, ok := m.allowedNamespaces[dep.Namespace]; ok {
			filtered = append(filtered, dep)
		}
	}
	slices.SortFunc(filtered, func(a, b kube.Deployment) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return filtered, nil
}

// renderPage builds the text and inline keyboard rows for 1-indexed page of items.
func (m *deploymentMenuCommand) renderPage(items []kube.Deployment, page int) (string, [][]telegram.CallbackButton, bool) {
	totalPages := pageCount(len(items), m.pageSize)
	if totalPages == 0 || page < 1 || page > totalPages {
		return "", nil, false
	}
	title, ok := m.render("menu.title", nil)
	if !ok {
		return "", nil, false
	}
	pageLine, ok := m.render("menu.page", map[string]string{
		"page":  strconv.Itoa(page),
		"total": strconv.Itoa(totalPages),
	})
	if !ok {
		return "", nil, false
	}

	start := (page - 1) * m.pageSize
	end := min(start+m.pageSize, len(items))
	rows := make([][]telegram.CallbackButton, 0, end-start+1)
	for i := start; i < end; i++ {
		dep := items[i]
		rows = append(rows, []telegram.CallbackButton{{
			Text: dep.Namespace + "/" + dep.Name,
			Data: callbackPrefixSelect + strconv.Itoa(i),
		}})
	}
	if nav := navigationRow(page, totalPages); len(nav) > 0 {
		rows = append(rows, nav)
	}
	return title + "\n" + pageLine, rows, true
}

func navigationRow(page, totalPages int) []telegram.CallbackButton {
	if totalPages <= 1 {
		return nil
	}
	var nav []telegram.CallbackButton
	if page > 1 {
		nav = append(nav, telegram.CallbackButton{
			Text: menuButtonPrev,
			Data: callbackPrefixPage + strconv.Itoa(page-1),
		})
	}
	if page < totalPages {
		nav = append(nav, telegram.CallbackButton{
			Text: menuButtonNext,
			Data: callbackPrefixPage + strconv.Itoa(page+1),
		})
	}
	return nav
}

func pageCount(totalItems, pageSize int) int {
	if totalItems <= 0 || pageSize <= 0 {
		return 0
	}
	return (totalItems + pageSize - 1) / pageSize
}

func (m *deploymentMenuCommand) render(key string, vars map[string]string) (string, bool) {
	text, err := m.catalog.Render(key, vars)
	if err != nil {
		m.logger.Error("Failed to render menu text", zap.String("key", key), zap.Error(err))
		return "", false
	}
	return text, true
}

func (m *deploymentMenuCommand) sendInline(chatID, text string, rows [][]telegram.CallbackButton) {
	if m.inline == nil {
		return
	}
	if err := m.inline.SendInlineKeyboard(chatID, text, rows); err != nil {
		m.logger.Error("Failed to send Telegram menu message",
			zap.String("chat_id", chatID),
			zap.Error(err))
	}
}

func (m *deploymentMenuCommand) editInline(chatID string, messageID int, text string, rows [][]telegram.CallbackButton) {
	if m.inline == nil {
		return
	}
	if err := m.inline.EditInlineKeyboard(chatID, messageID, text, rows); err != nil {
		if isMessageNotModified(err) {
			m.logger.Debug("Menu message unchanged",
				zap.String("chat_id", chatID),
				zap.Int("message_id", messageID))
			return
		}
		m.logger.Error("Failed to edit Telegram menu message",
			zap.String("chat_id", chatID),
			zap.Int("message_id", messageID),
			zap.Error(err))
	}
}

func (m *deploymentMenuCommand) answerKey(callbackID, key string, vars map[string]string) {
	text, ok := m.render(key, vars)
	if !ok {
		m.answer(callbackID, "")
		return
	}
	m.answer(callbackID, text)
}

func (m *deploymentMenuCommand) answer(callbackID, text string) {
	if m.inline == nil {
		return
	}
	if err := m.inline.AnswerCallback(callbackID, text); err != nil {
		m.logger.Error("Failed to answer Telegram callback query",
			zap.String("callback_id", callbackID),
			zap.Error(err))
	}
}

func isMessageNotModified(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "message is not modified")
}

func callbackTarget(cb *tgbotapi.CallbackQuery) (string, int, bool) {
	if cb == nil || cb.Message == nil || cb.Message.Chat == nil {
		return "", 0, false
	}
	return strconv.FormatInt(cb.Message.Chat.ID, 10), cb.Message.MessageID, true
}

func callbackUsername(cb *tgbotapi.CallbackQuery) string {
	if cb == nil || cb.From == nil {
		return ""
	}
	return cb.From.UserName
}
