package deploywatch

import (
	"errors"
	"fmt"
	"strings"

	"go.uber.org/zap"
)

// HTMLPublisher sends and edits HTML-formatted messages in Telegram.
// *telegram.Client implements this interface.
type HTMLPublisher interface {
	SendHTMLMessage(chatID, text string) (int, error)
	EditHTML(chatID string, messageID int, text string) error
}

// CatalogRenderer renders a message catalog key with placeholder values.
// *messages.Catalog implements this interface.
type CatalogRenderer interface {
	Render(key string, vars map[string]string) (string, error)
}

// CatalogNotifier renders Messages through a CatalogRenderer and publishes them via HTMLPublisher.
type CatalogNotifier struct {
	catalog   CatalogRenderer
	publisher HTMLPublisher
	chatID    string
	logger    *zap.Logger
}

// NewCatalogNotifier returns a CatalogNotifier that drops empty vars, HTML-escapes remaining values,
// renders msg through catalog, and sends it to chatID via publisher.
func NewCatalogNotifier(catalog CatalogRenderer, publisher HTMLPublisher, chatID string, logger *zap.Logger) *CatalogNotifier {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &CatalogNotifier{
		catalog:   catalog,
		publisher: publisher,
		chatID:    chatID,
		logger:    logger,
	}
}

// Render builds escaped placeholder values and renders msg through the catalog without performing I/O.
func (n *CatalogNotifier) Render(msg Message) (string, error) {
	if n.catalog == nil {
		err := errors.New("message catalog is nil")
		n.logError("Failed to render watch message", msg, err)
		return "", err
	}
	vars, err := n.buildVars(msg)
	if err != nil {
		n.logError("Failed to render watch message", msg, err)
		return "", fmt.Errorf("render %s: %w", msg.Key, err)
	}
	text, err := n.catalog.Render(msg.Key, vars)
	if err != nil {
		n.logError("Failed to render watch message", msg, err)
		return "", fmt.Errorf("render %s: %w", msg.Key, err)
	}
	return text, nil
}

// Fragment renders a catalog key with raw vars and no HTML escaping, for composing summary changes
// before the outer Render escapes them once.
func (n *CatalogNotifier) Fragment(key string, vars map[string]string) (string, error) {
	if n.catalog == nil {
		return "", errors.New("message catalog is nil")
	}
	return n.catalog.Render(key, vars)
}

// Publish renders msg and delivers it via HTMLPublisher, returning the Telegram message ID.
// Render or send failures are logged with the Deployment name and namespace and returned so the
// watcher loop can isolate them.
func (n *CatalogNotifier) Publish(msg Message) (int, error) {
	text, err := n.Render(msg)
	if err != nil {
		return 0, err
	}
	if n.publisher == nil {
		err := errors.New("telegram publisher is nil")
		n.logError("Failed to send watch notification", msg, err)
		return 0, err
	}
	id, err := n.publisher.SendHTMLMessage(n.chatID, text)
	if err != nil {
		n.logger.Error("Failed to send watch notification",
			messageLogFields(msg, zap.String("chat_id", n.chatID), zap.Error(err))...)
		return 0, fmt.Errorf("send %s: %w", msg.Key, err)
	}
	return id, nil
}

// Notify renders msg and delivers it via HTMLPublisher, discarding the returned message ID.
func (n *CatalogNotifier) Notify(msg Message) error {
	_, err := n.Publish(msg)
	return err
}

func (n *CatalogNotifier) logError(text string, msg Message, err error) {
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

func (n *CatalogNotifier) buildVars(msg Message) (map[string]string, error) {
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

func (n *CatalogNotifier) applyImages(vars map[string]string, items []Item) error {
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

func (n *CatalogNotifier) applyCauses(vars map[string]string, items []Item) error {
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

func (n *CatalogNotifier) renderItems(items []Item) ([]string, error) {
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

func (n *CatalogNotifier) applyLines(vars map[string]string, lines []OptionalLine) error {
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
