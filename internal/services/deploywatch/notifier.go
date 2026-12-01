package deploywatch

import (
	"errors"
	"fmt"

	"go.uber.org/zap"
)

// HTMLMessenger sends HTML-formatted messages to Telegram.
// *telegram.Client implements this interface.
type HTMLMessenger interface {
	SendHTML(chatID, message string) error
}

// CatalogRenderer renders a message catalog key with placeholder values.
// *messages.Catalog implements this interface.
type CatalogRenderer interface {
	Render(key string, vars map[string]string) (string, error)
}

type catalogNotifier struct {
	catalog   CatalogRenderer
	messenger HTMLMessenger
	chatID    string
	logger    *zap.Logger
}

// NewCatalogNotifier returns a Notifier that drops empty vars, HTML-escapes remaining values,
// renders msg through catalog, and sends it to chatID via messenger.
func NewCatalogNotifier(catalog CatalogRenderer, messenger HTMLMessenger, chatID string, logger *zap.Logger) Notifier {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &catalogNotifier{
		catalog:   catalog,
		messenger: messenger,
		chatID:    chatID,
		logger:    logger,
	}
}

// Notify renders msg and delivers it via HTMLMessenger. Render or send failures are logged
// with the Deployment name and namespace and returned so the watcher loop can isolate them.
func (n *catalogNotifier) Notify(msg Message) error {
	if n.catalog == nil {
		err := errors.New("message catalog is nil")
		n.logger.Error("Failed to render watch message",
			zap.String("key", msg.Key),
			zap.String("namespace", msg.Vars["namespace"]),
			zap.String("deployment", msg.Vars["deployment"]),
			zap.Error(err))
		return err
	}
	if n.messenger == nil {
		err := errors.New("telegram messenger is nil")
		n.logger.Error("Failed to send watch notification",
			zap.String("key", msg.Key),
			zap.String("namespace", msg.Vars["namespace"]),
			zap.String("deployment", msg.Vars["deployment"]),
			zap.Error(err))
		return err
	}

	vars := escapeVars(dropEmptyVars(msg.Vars))
	text, err := n.catalog.Render(msg.Key, vars)
	if err != nil {
		n.logger.Error("Failed to render watch message",
			zap.String("key", msg.Key),
			zap.String("namespace", msg.Vars["namespace"]),
			zap.String("deployment", msg.Vars["deployment"]),
			zap.Error(err))
		return fmt.Errorf("render %s: %w", msg.Key, err)
	}

	if err := n.messenger.SendHTML(n.chatID, text); err != nil {
		n.logger.Error("Failed to send watch notification",
			zap.String("key", msg.Key),
			zap.String("chat_id", n.chatID),
			zap.String("namespace", msg.Vars["namespace"]),
			zap.String("deployment", msg.Vars["deployment"]),
			zap.Error(err))
		return fmt.Errorf("send %s: %w", msg.Key, err)
	}
	return nil
}
