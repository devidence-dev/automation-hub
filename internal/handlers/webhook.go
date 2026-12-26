package handlers

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"go.uber.org/zap"

	"automation-hub/internal/config"
	"automation-hub/internal/messages"
	"automation-hub/internal/models"
	"automation-hub/internal/services/media"
	"automation-hub/internal/services/processor"
	"automation-hub/internal/services/telegram"
)

// messageSender is the Telegram call the handler needs. *telegram.Client satisfies it.
type messageSender interface {
	SendMessage(chatID, message string) error
}

// WebhookHandler turns the webhook of one configured hook into a Telegram message.
type WebhookHandler struct {
	sender   messageSender
	hook     *config.WebhookProcessorConfig
	logger   *zap.Logger
	provider media.Provider
	catalog  *messages.Catalog
	// plotMaxChars is the effective plot length limit of the metadata card.
	plotMaxChars int
}

// NewWebhookHandler returns the handler for hook. The hook is read once at registration, not per request.
func NewWebhookHandler(sender messageSender, hook config.WebhookProcessorConfig, logger *zap.Logger) *WebhookHandler {
	return &WebhookHandler{
		sender: sender,
		hook:   &hook,
		logger: logger,
	}
}

// validToken reports whether the request header carries expected, compared in constant time.
func validToken(r *http.Request, header, expected string) bool {
	got := []byte(r.Header.Get(header))
	return subtle.ConstantTimeCompare(got, []byte(expected)) == 1
}

func (h *WebhookHandler) HandleTorrentComplete(w http.ResponseWriter, r *http.Request) {
	if h.hook.WebhookToken != "" && !validToken(r, h.hook.EffectiveTokenHeader(), h.hook.WebhookToken) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var notification models.TorrentNotification

	// Read the body up to the hook's cap first, so a body over the cap is rejected whole, even when its JSON is valid.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.hook.EffectiveMaxBodyBytes()))
	if err != nil {
		h.rejectBody(w, err)
		return
	}

	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&notification); err != nil {
		h.logger.Error("Failed to decode request", zap.Error(err))
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}

	torrentProc := processor.NewTorrentProcessor(h.sender, h.hook, h.logger)
	if h.provider != nil {
		if cards, ok := h.sender.(interface {
			SendPhoto(string, string, string, ...telegram.LinkButton) error
			SendHTMLButtons(string, string, ...telegram.LinkButton) error
		}); ok {
			torrentProc.ConfigureMetadata(h.provider, cards, h.catalog, h.plotMaxChars)
		}
	}

	if err := torrentProc.Process(notification); err != nil {
		h.logger.Error("Failed to process torrent notification", zap.Error(err))
		http.Error(w, "Processing failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{"status": "success"}); err != nil {
		h.logger.Error("Failed to encode response", zap.Error(err))
	}
}

// rejectBody answers a body that could not be read: 413 when it is over the cap, 400 otherwise.
func (h *WebhookHandler) rejectBody(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		h.logger.Warn("Webhook body over the size cap", zap.Int64("max_body_bytes", tooLarge.Limit))
		http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	h.logger.Error("Failed to read request", zap.Error(err))
	http.Error(w, "Invalid request", http.StatusBadRequest)
}
