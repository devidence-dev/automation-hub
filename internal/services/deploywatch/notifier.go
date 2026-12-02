package deploywatch

import (
	"errors"
	"fmt"
	"strings"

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
	if err := n.checkDeps(msg); err != nil {
		return err
	}

	vars, err := n.buildVars(msg)
	if err != nil {
		n.logError("Failed to render watch message", msg, err)
		return fmt.Errorf("render %s: %w", msg.Key, err)
	}
	text, err := n.catalog.Render(msg.Key, vars)
	if err != nil {
		n.logError("Failed to render watch message", msg, err)
		return fmt.Errorf("render %s: %w", msg.Key, err)
	}

	if err := n.messenger.SendHTML(n.chatID, text); err != nil {
		n.logger.Error("Failed to send watch notification",
			messageLogFields(msg, zap.String("chat_id", n.chatID), zap.Error(err))...)
		return fmt.Errorf("send %s: %w", msg.Key, err)
	}
	return nil
}

func (n *catalogNotifier) checkDeps(msg Message) error {
	if n.catalog == nil {
		err := errors.New("message catalog is nil")
		n.logError("Failed to render watch message", msg, err)
		return err
	}
	if n.messenger == nil {
		err := errors.New("telegram messenger is nil")
		n.logError("Failed to send watch notification", msg, err)
		return err
	}
	return nil
}

func (n *catalogNotifier) logError(text string, msg Message, err error) {
	n.logger.Error(text, messageLogFields(msg, zap.Error(err))...)
}

func messageLogFields(msg Message, extra ...zap.Field) []zap.Field {
	fields := make([]zap.Field, 0, len(extra)+4)
	fields = append(fields,
		zap.String("key", msg.Key),
		zap.String("namespace", msg.Vars["namespace"]),
		zap.String("deployment", msg.Vars["deployment"]),
	)
	if app := msg.Vars["application"]; app != "" {
		fields = append(fields, zap.String("application", app))
	}
	return append(fields, extra...)
}

func (n *catalogNotifier) buildVars(msg Message) (map[string]string, error) {
	vars := escapeVars(dropEmptyVars(msg.Vars))
	delete(vars, "images")
	if err := n.applyImages(vars, msg.Images); err != nil {
		return nil, err
	}
	if err := n.applyCauses(vars, msg.Causes); err != nil {
		return nil, err
	}
	if err := n.applyLines(vars, msg.Lines); err != nil {
		return nil, err
	}
	return vars, nil
}

func (n *catalogNotifier) applyImages(vars map[string]string, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	parts, err := n.renderItems(items)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return nil
	}
	sep := ""
	if len(parts) > 1 {
		sep, err = n.catalog.Render(KeyWatchImageSeparator, nil)
		if err != nil {
			return err
		}
	}
	vars["images"] = strings.Join(parts, sep)
	return nil
}

func (n *catalogNotifier) applyCauses(vars map[string]string, items []Item) error {
	if len(items) == 0 {
		vars["causes"] = ""
		return nil
	}
	parts, err := n.renderItems(items)
	if err != nil {
		return err
	}
	vars["causes"] = strings.Join(parts, "")
	return nil
}

func (n *catalogNotifier) renderItems(items []Item) ([]string, error) {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		rendered, err := n.catalog.Render(item.Key, escapeVars(dropEmptyVars(item.Vars)))
		if err != nil {
			return nil, err
		}
		if rendered != "" {
			parts = append(parts, rendered)
		}
	}
	return parts, nil
}

func (n *catalogNotifier) applyLines(vars map[string]string, lines []OptionalLine) error {
	for _, line := range lines {
		val, ok := vars[line.Var]
		if !ok {
			vars[line.Placeholder] = ""
			continue
		}
		rendered, err := n.catalog.Render(line.Key, map[string]string{line.Var: val})
		if err != nil {
			return err
		}
		vars[line.Placeholder] = rendered
	}
	return nil
}
