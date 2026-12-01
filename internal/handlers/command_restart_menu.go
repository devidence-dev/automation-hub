package handlers

import (
	"cmp"
	"context"
	"errors"
	"html"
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

// Callback data prefixes owned by deploymentMenuCommand. Each payload carries only small
// integers or a short counter id so callback data stays well within Telegram's 64-byte limit
// and never exposes Kubernetes resource names.
const (
	callbackPrefixPage    = "p|"
	callbackPrefixGroup   = "g|"
	callbackPrefixSelect  = "s|"
	callbackPrefixBack    = "b|"
	callbackPrefixClose   = "c|"
	callbackPrefixConfirm = "y|"
	callbackPrefixCancel  = "n|"
)

// errMenuNotScheduled is returned when the deployment menu command is asked to run from the scheduler.
var errMenuNotScheduled = errors.New("deployment menu command has no schedule")

// namespaceGroup holds one allowed namespace and its Deployments sorted by name.
type namespaceGroup struct {
	name        string
	deployments []kube.Deployment
}

// deploymentMenuCommand lists allowlisted namespaces and their Deployments as paginated inline
// buttons, asks for confirmation, and triggers restarts through the shared rolloutRunner.
type deploymentMenuCommand struct {
	command
	lister            DeploymentLister
	inline            InlineMessenger
	runner            *rolloutRunner
	pending           *pendingStore
	allowedNamespaces map[string]struct{}
	columns           int
	pageSize          int
	now               func() time.Time
}

func newDeploymentMenuCommand(deps BotHandlerDeps, cfg config.DeploymentMenuConfig) *deploymentMenuCommand {
	d := deps.withDefaults()
	allowed := make(map[string]struct{}, len(d.AllowedNamespaces))
	for _, ns := range d.AllowedNamespaces {
		allowed[ns] = struct{}{}
	}
	columns := cfg.Columns
	if columns <= 0 {
		columns = config.DefaultDeploymentMenuColumns
	}
	pageSize := cfg.PageSize
	if pageSize <= 0 {
		pageSize = config.DefaultDeploymentMenuPageSize
	}
	return &deploymentMenuCommand{
		command:           newCommand(d, cfg.Command, cfg.Description, "", "", cfg.AllowedChatIDs),
		lister:            d.DeploymentLister,
		inline:            d.InlineClient,
		runner:            newRolloutRunner(d),
		pending:           newPendingStore(cfg.ConfirmTimeout),
		allowedNamespaces: allowed,
		columns:           columns,
		pageSize:          pageSize,
		now:               time.Now,
	}
}

// Prefixes returns the callback data prefixes handled by the deployment menu.
func (m *deploymentMenuCommand) Prefixes() []string {
	return []string{
		callbackPrefixPage,
		callbackPrefixGroup,
		callbackPrefixSelect,
		callbackPrefixBack,
		callbackPrefixClose,
		callbackPrefixConfirm,
		callbackPrefixCancel,
	}
}

// Run lists allowlisted Deployments live and sends the first page of the namespace picker to chatID.
func (m *deploymentMenuCommand) Run(ctx context.Context, chatID, _ string) {
	groups, err := m.listNamespaceGroups(ctx)
	if err != nil {
		m.logListError(chatID, err)
		if text, ok := m.render("menu.failed", nil); ok {
			m.sendInline(chatID, text, nil)
		}
		return
	}
	if len(groups) == 0 {
		if text, ok := m.render("menu.empty", nil); ok {
			m.sendInline(chatID, text, nil)
		}
		return
	}
	text, rows, ok := m.renderPickerPage(groups, 1)
	if !ok {
		return
	}
	m.sendInline(chatID, text, rows)
}

// RunScheduled always fails: the interactive deployment menu has no schedule.
func (m *deploymentMenuCommand) RunScheduled(context.Context) ([]zap.Field, error) {
	return []zap.Field{zap.String("command", m.name)}, errMenuNotScheduled
}

// HandleCallback validates authorization first and routes menu button taps. Every callback is answered once.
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
	m.dispatchCallback(ctx, cb, chatID, messageID)
}

func (m *deploymentMenuCommand) dispatchCallback(ctx context.Context, cb *tgbotapi.CallbackQuery, chatID string, messageID int) {
	switch {
	case strings.HasPrefix(cb.Data, callbackPrefixPage):
		m.handlePickerPage(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixPage))
	case strings.HasPrefix(cb.Data, callbackPrefixGroup):
		m.handleNamespacePage(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixGroup))
	case strings.HasPrefix(cb.Data, callbackPrefixSelect):
		m.handleSelect(ctx, cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixSelect))
	case cb.Data == callbackPrefixBack:
		m.handlePickerPage(ctx, cb.ID, chatID, messageID, "1")
	case cb.Data == callbackPrefixClose:
		m.handleClose(cb.ID, chatID, messageID)
	case strings.HasPrefix(cb.Data, callbackPrefixConfirm):
		m.handleConfirm(ctx, cb, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixConfirm))
	case strings.HasPrefix(cb.Data, callbackPrefixCancel):
		m.handleCancel(cb.ID, chatID, messageID, strings.TrimPrefix(cb.Data, callbackPrefixCancel))
	default:
		m.answerKey(cb.ID, "bot.unknown_command", nil)
	}
}

func (m *deploymentMenuCommand) handlePickerPage(ctx context.Context, callbackID, chatID string, messageID int, rawPage string) {
	page, err := strconv.Atoi(rawPage)
	if err != nil {
		m.answerKey(callbackID, "bot.unknown_command", nil)
		return
	}
	groups, err := m.listNamespaceGroups(ctx)
	if err != nil {
		m.logListError(chatID, err)
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	if len(groups) == 0 {
		m.editEmptyAndAnswer(callbackID, chatID, messageID)
		return
	}
	if page < 1 || page > pageCount(len(groups), m.pageSize) {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	text, rows, ok := m.renderPickerPage(groups, page)
	if !ok {
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	m.editInline(chatID, messageID, text, rows)
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleNamespacePage(ctx context.Context, callbackID, chatID string, messageID int, raw string) {
	nsIdx, page, ok := parseTwoInts(raw)
	if !ok || nsIdx < 0 {
		m.answerKey(callbackID, "bot.unknown_command", nil)
		return
	}
	groups, err := m.listNamespaceGroups(ctx)
	if err != nil {
		m.logListError(chatID, err)
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	if nsIdx >= len(groups) {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	group := groups[nsIdx]
	if page < 1 || page > pageCount(len(group.deployments), m.pageSize) {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	text, rows, ok := m.renderNamespacePage(nsIdx, group, page)
	if !ok {
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	m.editInline(chatID, messageID, text, rows)
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleSelect(ctx context.Context, callbackID, chatID string, messageID int, raw string) {
	nsIdx, depIdx, ok := parseTwoInts(raw)
	if !ok || nsIdx < 0 || depIdx < 0 {
		m.answerKey(callbackID, "bot.unknown_command", nil)
		return
	}
	groups, err := m.listNamespaceGroups(ctx)
	if err != nil {
		m.logListError(chatID, err)
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	if nsIdx >= len(groups) || depIdx >= len(groups[nsIdx].deployments) {
		m.answerKey(callbackID, "menu.expired", nil)
		return
	}
	dep := groups[nsIdx].deployments[depIdx]
	m.showConfirmation(callbackID, chatID, messageID, dep)
}

func (m *deploymentMenuCommand) showConfirmation(callbackID, chatID string, messageID int, dep kube.Deployment) {
	text, ok := m.render("menu.confirm", map[string]string{
		"namespace":  html.EscapeString(dep.Namespace),
		"deployment": html.EscapeString(dep.Name),
	})
	yesLabel, okYes := m.render("menu.button_yes", nil)
	cancelLabel, okCancel := m.render("menu.button_cancel", nil)
	if !ok || !okYes || !okCancel {
		m.answerKey(callbackID, "menu.failed", nil)
		return
	}
	id := m.pending.Add(chatID, dep.Namespace, dep.Name, m.now())
	rows := [][]telegram.CallbackButton{{
		{Text: yesLabel, Data: callbackPrefixConfirm + id},
		{Text: cancelLabel, Data: callbackPrefixCancel + id},
	}}
	m.editInline(chatID, messageID, text, rows)
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleClose(callbackID, chatID string, messageID int) {
	if text, ok := m.render("menu.cancelled", nil); ok {
		m.editInline(chatID, messageID, text, nil)
	}
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) handleConfirm(ctx context.Context, cb *tgbotapi.CallbackQuery, chatID string, messageID int, id string) {
	entry, ok := m.takePending(cb.ID, chatID, id, "Cross-chat restart confirmation attempt")
	if !ok {
		return
	}
	if text, ok := m.render("menu.confirm", map[string]string{
		"namespace":  html.EscapeString(entry.namespace),
		"deployment": html.EscapeString(entry.name),
	}); ok {
		m.editInline(chatID, messageID, text, nil)
	}
	m.answer(cb.ID, "")
	m.runner.Start(ctx, rolloutRequest{
		chatID:    chatID,
		command:   m.name,
		from:      telegramUserLabel(cb.From),
		namespace: entry.namespace,
		name:      entry.name,
		ack: func(text string) {
			m.editInline(chatID, messageID, text, nil)
		},
	})
}

func (m *deploymentMenuCommand) handleCancel(callbackID, chatID string, messageID int, id string) {
	if _, ok := m.takePending(callbackID, chatID, id, "Cross-chat restart cancel attempt"); !ok {
		return
	}
	m.handleClose(callbackID, chatID, messageID)
}

func (m *deploymentMenuCommand) takePending(callbackID, chatID, id, crossChatMsg string) (pendingRestart, bool) {
	if id == "" {
		m.answerKey(callbackID, "menu.expired", nil)
		return pendingRestart{}, false
	}
	entry, err := m.pending.Take(id, chatID, m.now())
	if errors.Is(err, errPendingUnauthorized) {
		m.logger.Warn(crossChatMsg,
			zap.String("command", m.name),
			zap.String("chat_id", chatID))
		m.answerKey(callbackID, "menu.unauthorized", nil)
		return pendingRestart{}, false
	}
	if err != nil {
		m.answerKey(callbackID, "menu.expired", nil)
		return pendingRestart{}, false
	}
	return entry, true
}

func (m *deploymentMenuCommand) editEmptyAndAnswer(callbackID, chatID string, messageID int) {
	if text, ok := m.render("menu.empty", nil); ok {
		m.editInline(chatID, messageID, text, nil)
	}
	m.answer(callbackID, "")
}

func (m *deploymentMenuCommand) logListError(chatID string, err error) {
	m.logger.Error("Failed to list deployments for menu",
		zap.Error(err),
		zap.String("command", m.name),
		zap.String("chat_id", chatID))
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

// listNamespaceGroups returns allowlisted namespaces that have at least one Deployment,
// sorted by namespace name, each containing its Deployments sorted by name.
func (m *deploymentMenuCommand) listNamespaceGroups(ctx context.Context) ([]namespaceGroup, error) {
	items, err := m.listAllowed(ctx)
	if err != nil {
		return nil, err
	}
	var groups []namespaceGroup
	for _, dep := range items {
		if n := len(groups); n == 0 || groups[n-1].name != dep.Namespace {
			groups = append(groups, namespaceGroup{name: dep.Namespace, deployments: []kube.Deployment{dep}})
			continue
		}
		last := len(groups) - 1
		groups[last].deployments = append(groups[last].deployments, dep)
	}
	return groups, nil
}

// renderPickerPage builds the text and inline keyboard rows for 1-indexed page of the namespace picker.
func (m *deploymentMenuCommand) renderPickerPage(groups []namespaceGroup, page int) (string, [][]telegram.CallbackButton, bool) {
	totalPages := pageCount(len(groups), m.pageSize)
	if totalPages == 0 || page < 1 || page > totalPages {
		return "", nil, false
	}
	text, ok := m.renderPickerHeader(page, totalPages)
	if !ok {
		return "", nil, false
	}
	buttons, ok := m.pickerButtons(groups, page)
	if !ok {
		return "", nil, false
	}
	rows := chunkButtons(buttons, m.columns)
	rows, ok = m.appendNavRow(rows, page, totalPages, callbackPrefixPage)
	if !ok {
		return "", nil, false
	}
	cancelLabel, ok := m.render("menu.button_cancel", nil)
	if !ok {
		return "", nil, false
	}
	rows = append(rows, []telegram.CallbackButton{{Text: cancelLabel, Data: callbackPrefixClose}})
	return text, rows, true
}

func (m *deploymentMenuCommand) renderPickerHeader(page, totalPages int) (string, bool) {
	title, ok := m.render("menu.title", nil)
	if !ok {
		return "", false
	}
	if totalPages <= 1 {
		return title, true
	}
	pageLine, ok := m.render("menu.page", map[string]string{
		"page":  strconv.Itoa(page),
		"total": strconv.Itoa(totalPages),
	})
	if !ok {
		return "", false
	}
	return title + "\n" + pageLine, true
}

func (m *deploymentMenuCommand) pickerButtons(groups []namespaceGroup, page int) ([]telegram.CallbackButton, bool) {
	start := (page - 1) * m.pageSize
	end := min(start+m.pageSize, len(groups))
	buttons := make([]telegram.CallbackButton, 0, end-start)
	for i := start; i < end; i++ {
		g := groups[i]
		label, ok := m.render("menu.namespace_button", map[string]string{
			"namespace": g.name,
			"count":     strconv.Itoa(len(g.deployments)),
		})
		if !ok {
			return nil, false
		}
		buttons = append(buttons, telegram.CallbackButton{
			Text: label,
			Data: callbackPrefixGroup + strconv.Itoa(i) + "|1",
		})
	}
	return buttons, true
}

// renderNamespacePage builds the text and inline keyboard rows for 1-indexed page of one namespace's Deployments.
func (m *deploymentMenuCommand) renderNamespacePage(nsIdx int, group namespaceGroup, page int) (string, [][]telegram.CallbackButton, bool) {
	totalPages := pageCount(len(group.deployments), m.pageSize)
	if totalPages == 0 || page < 1 || page > totalPages {
		return "", nil, false
	}
	title, ok := m.render("menu.deployments", map[string]string{
		"namespace": html.EscapeString(group.name),
	})
	pageLine, okPage := m.render("menu.page", map[string]string{
		"page":  strconv.Itoa(page),
		"total": strconv.Itoa(totalPages),
	})
	if !ok || !okPage {
		return "", nil, false
	}

	buttons := namespaceButtons(nsIdx, group.deployments, page, m.pageSize)
	rows := chunkButtons(buttons, m.columns)
	rows, ok = m.appendNavRow(rows, page, totalPages, callbackPrefixGroup+strconv.Itoa(nsIdx)+"|")
	if !ok {
		return "", nil, false
	}
	backLabel, okBack := m.render("menu.button_back", nil)
	cancelLabel, okCancel := m.render("menu.button_cancel", nil)
	if !okBack || !okCancel {
		return "", nil, false
	}
	rows = append(rows, []telegram.CallbackButton{
		{Text: backLabel, Data: callbackPrefixBack},
		{Text: cancelLabel, Data: callbackPrefixClose},
	})
	return title + "\n" + pageLine, rows, true
}

func namespaceButtons(nsIdx int, deps []kube.Deployment, page, pageSize int) []telegram.CallbackButton {
	start := (page - 1) * pageSize
	end := min(start+pageSize, len(deps))
	prefix := callbackPrefixSelect + strconv.Itoa(nsIdx) + "|"
	buttons := make([]telegram.CallbackButton, 0, end-start)
	for i := start; i < end; i++ {
		buttons = append(buttons, telegram.CallbackButton{
			Text: deps[i].Name,
			Data: prefix + strconv.Itoa(i),
		})
	}
	return buttons
}

func (m *deploymentMenuCommand) appendNavRow(rows [][]telegram.CallbackButton, page, totalPages int, dataPrefix string) ([][]telegram.CallbackButton, bool) {
	if totalPages <= 1 {
		return rows, true
	}
	var nav []telegram.CallbackButton
	if page > 1 {
		prevLabel, ok := m.render("menu.button_prev", nil)
		if !ok {
			return nil, false
		}
		nav = append(nav, telegram.CallbackButton{
			Text: prevLabel,
			Data: dataPrefix + strconv.Itoa(page-1),
		})
	}
	if page < totalPages {
		nextLabel, ok := m.render("menu.button_next", nil)
		if !ok {
			return nil, false
		}
		nav = append(nav, telegram.CallbackButton{
			Text: nextLabel,
			Data: dataPrefix + strconv.Itoa(page+1),
		})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	return rows, true
}

func chunkButtons(buttons []telegram.CallbackButton, columns int) [][]telegram.CallbackButton {
	if len(buttons) == 0 || columns <= 0 {
		return nil
	}
	rows := make([][]telegram.CallbackButton, 0, (len(buttons)+columns-1)/columns)
	for i := 0; i < len(buttons); i += columns {
		end := min(i+columns, len(buttons))
		rows = append(rows, buttons[i:end])
	}
	return rows
}

func parseTwoInts(raw string) (int, int, bool) {
	left, right, ok := strings.Cut(raw, "|")
	if !ok {
		return 0, 0, false
	}
	a, errA := strconv.Atoi(left)
	b, errB := strconv.Atoi(right)
	if errA != nil || errB != nil {
		return 0, 0, false
	}
	return a, b, true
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
