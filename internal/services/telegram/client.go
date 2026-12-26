package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"automation-hub/internal/httpx"
)

// Config holds what the client needs. The caller maps its own configuration onto it.
type Config struct {
	Token  string
	Logger *zap.Logger
	// HTTP are the transport settings of the client's HTTP client.
	HTTP httpx.Settings
	// PollTimeout is the long-polling window sent to Telegram in getUpdates.
	PollTimeout time.Duration
	// MaxAttempts is the number of attempts per send, including the first.
	MaxAttempts int
	// RetryBackoff is the wait after the first failed attempt; it doubles after each further one.
	RetryBackoff time.Duration
	// MaxRetryAfter is the longest wait the client honours; a retry_after above it fails at once.
	MaxRetryAfter time.Duration
}

type Client struct {
	bot         *tgbotapi.BotAPI
	retrier     *RetryingSender // nil when the client is uninitialized
	logger      *zap.Logger
	pollTimeout time.Duration
}

var telegramAPIEndpoint = tgbotapi.APIEndpoint

// NewClient builds a client whose HTTP traffic uses an httpx client built from cfg.HTTP.
func NewClient(cfg Config) *Client {
	return newClient(cfg, httpx.NewClient(cfg.HTTP), telegramAPIEndpoint, time.Sleep)
}

// redactingHTTPClient wraps a tgbotapi.HTTPClient so transport errors never include the request URL,
// which contains the bot token.
type redactingHTTPClient struct {
	next tgbotapi.HTTPClient
}

func (c redactingHTTPClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.next.Do(req)
	if err == nil {
		return resp, nil
	}
	return nil, stripURLError(err)
}

// stripURLError replaces a *url.Error chain with an error wrapping only its inner cause so callers
// still match context errors and retry logic still treats the failure as retryable.
func stripURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	inner := urlErr.Err
	for errors.As(inner, &urlErr) {
		inner = urlErr.Err
	}
	if inner == nil {
		return errors.New("telegram request failed")
	}
	return fmt.Errorf("telegram request failed: %w", inner)
}

// EscapeMarkdown escapes text for Telegram's legacy Markdown parse mode.
func EscapeMarkdown(text string) string {
	return tgbotapi.EscapeText(tgbotapi.ModeMarkdown, text)
}

// newClient builds a client that talks to apiEndpoint through httpClient and waits between
// retries with sleep.
func newClient(cfg Config, httpClient tgbotapi.HTTPClient, apiEndpoint string, sleep func(time.Duration)) *Client {
	bot, err := tgbotapi.NewBotAPIWithClient(cfg.Token, apiEndpoint, redactingHTTPClient{next: httpClient})
	if err != nil {
		cfg.Logger.Fatal("Failed to create Telegram bot", zap.Error(err))
	}

	return newClientWithBot(cfg, bot, sleep)
}

// newClientWithBot wraps an existing bot with the retry policy of cfg.
func newClientWithBot(cfg Config, bot *tgbotapi.BotAPI, sleep func(time.Duration)) *Client {
	backoff := ExponentialBackoff{Base: cfg.RetryBackoff, Ceiling: cfg.MaxRetryAfter}
	retrier := NewRetryingSender(bot, backoff, cfg.MaxAttempts, sleep, cfg.Logger)
	return &Client{
		bot:         bot,
		retrier:     &retrier,
		logger:      cfg.Logger,
		pollTimeout: cfg.PollTimeout,
	}
}

// MaxCallbackDataBytes is Telegram's byte limit for inline button callback_data.
const MaxCallbackDataBytes = 64

// telegramErrNotModified is Telegram's error description fragment when an edit leaves a message unchanged.
const telegramErrNotModified = "message is not modified"

// LinkButton is an inline button that opens URL.
type LinkButton struct{ Text, URL string }

// CallbackButton is an inline button that sends Data back to the bot as a callback query.
type CallbackButton struct{ Text, Data string }

// SendMessage sends a Markdown message.
func (c *Client) SendMessage(chatID, message string) error {
	return c.sendText(chatID, message, tgbotapi.ModeMarkdown)
}

// SendHTML sends a message with HTML parse mode. The caller must escape variable text.
func (c *Client) SendHTML(chatID, message string) error {
	_, err := c.SendHTMLMessage(chatID, message)
	return err
}

// SendHTMLMessage sends a message with HTML parse mode and returns Telegram's message ID.
// The caller must escape variable text.
func (c *Client) SendHTMLMessage(chatID, message string) (int, error) {
	if !c.ready() {
		return 0, nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return 0, err
	}
	msg := tgbotapi.NewMessage(id, message)
	msg.ParseMode = tgbotapi.ModeHTML
	sent, err := c.sendMessage(chatID, msg)
	if err != nil {
		return 0, err
	}
	return sent.MessageID, nil
}

// EditHTML updates the HTML text of messageID in chatID without setting a reply markup.
// The caller must escape variable text.
func (c *Client) EditHTML(chatID string, messageID int, text string) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}
	edit := tgbotapi.NewEditMessageText(id, messageID, text)
	edit.ParseMode = tgbotapi.ModeHTML
	return c.send(chatID, edit)
}

// SendHTMLButtons sends a message with HTML parse mode and a row of URL buttons under it.
// The caller must escape variable text.
func (c *Client) SendHTMLButtons(chatID, message string, buttons ...LinkButton) error {
	return c.sendText(chatID, message, tgbotapi.ModeHTML, buttons...)
}

// SendInlineKeyboard sends HTML text with an inline keyboard of callback buttons.
// Callback data longer than MaxCallbackDataBytes is rejected before any request is sent.
func (c *Client) SendInlineKeyboard(chatID, text string, rows [][]CallbackButton) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}
	markup, err := callbackMarkup(rows)
	if err != nil {
		return err
	}
	msg := tgbotapi.NewMessage(id, text)
	msg.ParseMode = tgbotapi.ModeHTML
	if len(markup.InlineKeyboard) > 0 {
		msg.ReplyMarkup = markup
	}
	return c.send(chatID, msg)
}

// EditInlineKeyboard updates the HTML text and inline keyboard of messageID in chatID.
// Passing empty rows clears the keyboard. Callback data longer than MaxCallbackDataBytes
// is rejected before any request is sent.
func (c *Client) EditInlineKeyboard(chatID string, messageID int, text string, rows [][]CallbackButton) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}
	markup, err := callbackMarkup(rows)
	if err != nil {
		return err
	}
	edit := tgbotapi.NewEditMessageTextAndMarkup(id, messageID, text, markup)
	edit.ParseMode = tgbotapi.ModeHTML
	return c.send(chatID, edit)
}

// AnswerCallback acknowledges a callback query so Telegram stops its loading indicator.
func (c *Client) AnswerCallback(callbackID, text string) error {
	if !c.ready() {
		return nil
	}
	return c.send(callbackID, tgbotapi.NewCallback(callbackID, text))
}

// SendPhoto sends a URL as a photo with an HTML caption and, when given, a row of URL buttons.
func (c *Client) SendPhoto(chatID, photoURL, caption string, buttons ...LinkButton) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}
	photo := tgbotapi.NewPhoto(id, tgbotapi.FileURL(photoURL))
	photo.Caption = caption
	photo.ParseMode = tgbotapi.ModeHTML
	photo.ReplyMarkup = replyMarkup(buttons)
	return c.send(chatID, photo)
}

// SendDocument sends data as a file named filename, with caption as its HTML caption.
// The caller must escape variable text in the caption.
func (c *Client) SendDocument(chatID, filename, caption string, data []byte) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}

	doc := tgbotapi.NewDocument(id, tgbotapi.FileBytes{Name: filename, Bytes: data})
	doc.Caption = caption
	doc.ParseMode = tgbotapi.ModeHTML
	return c.send(chatID, doc)
}

func (c *Client) sendText(chatID, message, parseMode string, buttons ...LinkButton) error {
	if !c.ready() {
		return nil
	}
	id, err := resolveChat(chatID)
	if err != nil {
		return err
	}

	msg := tgbotapi.NewMessage(id, message)
	msg.ParseMode = parseMode
	msg.ReplyMarkup = replyMarkup(buttons)
	return c.send(chatID, msg)
}

// replyMarkup returns the inline keyboard of one row of URL buttons, or nil when there are none,
// so that a message without buttons carries no reply_markup.
func replyMarkup(buttons []LinkButton) any {
	if len(buttons) == 0 {
		return nil
	}
	row := make([]tgbotapi.InlineKeyboardButton, 0, len(buttons))
	for _, b := range buttons {
		row = append(row, tgbotapi.NewInlineKeyboardButtonURL(b.Text, b.URL))
	}
	return tgbotapi.NewInlineKeyboardMarkup(row)
}

// callbackMarkup converts rows of CallbackButtons into a Telegram inline keyboard, rejecting
// any button whose callback data exceeds MaxCallbackDataBytes.
func callbackMarkup(rows [][]CallbackButton) (tgbotapi.InlineKeyboardMarkup, error) {
	kbRows := make([][]tgbotapi.InlineKeyboardButton, 0, len(rows))
	for _, row := range rows {
		if len(row) == 0 {
			continue
		}
		buttons := make([]tgbotapi.InlineKeyboardButton, 0, len(row))
		for _, b := range row {
			if len(b.Data) > MaxCallbackDataBytes {
				return tgbotapi.InlineKeyboardMarkup{}, fmt.Errorf("callback data for %q exceeds %d bytes: got %d", b.Text, MaxCallbackDataBytes, len(b.Data))
			}
			buttons = append(buttons, tgbotapi.NewInlineKeyboardButtonData(b.Text, b.Data))
		}
		kbRows = append(kbRows, buttons)
	}
	if len(kbRows) == 0 {
		return tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}}, nil
	}
	return tgbotapi.NewInlineKeyboardMarkup(kbRows...), nil
}

// ready reports whether the client can send. A nil or uninitialized client sends nothing.
func (c *Client) ready() bool {
	return c != nil && c.retrier != nil
}

// resolveChat parses a chat ID, which Telegram takes as a base-10 int64.
func resolveChat(chatID string) (int64, error) {
	id, err := parseInt64(chatID)
	if err != nil {
		return 0, fmt.Errorf("invalid chat ID: %w", err)
	}
	return id, nil
}

// send hands chattable to a per-call copy of the retrying sender, whose logs carry chatID, and
// logs the outcome for chatID. A "message is not modified" answer is treated as success.
func (c *Client) send(chatID string, chattable tgbotapi.Chattable) error {
	retrier := c.retrier.withLogger(c.logger.With(zap.String("chatID", chatID)))
	if _, err := retrier.Request(chattable); err != nil {
		if isMessageNotModified(err) {
			c.logger.Debug("Telegram message is not modified", zap.String("chatID", chatID))
			return nil
		}
		c.logger.Error("Failed to send Telegram message",
			zap.String("chatID", chatID),
			zap.Error(err))
		return err
	}
	c.logger.Info("Telegram message sent successfully", zap.String("chatID", chatID))
	return nil
}

// sendMessage hands chattable to a per-call copy of the retrying sender via Send, logs the
// outcome for chatID, and returns the Telegram message from the response.
func (c *Client) sendMessage(chatID string, chattable tgbotapi.Chattable) (tgbotapi.Message, error) {
	retrier := c.retrier.withLogger(c.logger.With(zap.String("chatID", chatID)))
	msg, err := retrier.Send(chattable)
	if err != nil {
		c.logger.Error("Failed to send Telegram message",
			zap.String("chatID", chatID),
			zap.Error(err))
		return tgbotapi.Message{}, err
	}
	c.logger.Info("Telegram message sent successfully", zap.String("chatID", chatID))
	return msg, nil
}

// isMessageNotModified reports whether err wraps Telegram's "message is not modified" error.
func isMessageNotModified(err error) bool {
	var apiErr *tgbotapi.Error
	return errors.As(err, &apiErr) && strings.Contains(apiErr.Message, telegramErrNotModified)
}

// SetMyCommands synchronizes the command menu displayed by Telegram clients.
func (c *Client) SetMyCommands(commands []tgbotapi.BotCommand) error {
	if c == nil || c.bot == nil {
		return fmt.Errorf("telegram client is not initialized")
	}
	_, err := c.bot.Request(tgbotapi.SetMyCommandsConfig{Commands: commands})
	if err != nil {
		return fmt.Errorf("set Telegram commands: %w", err)
	}
	return nil
}

// StartPolling receives updates through Telegram long polling until ctx is cancelled.
func (c *Client) StartPolling(ctx context.Context, handler func(tgbotapi.Update)) {
	if c == nil || c.bot == nil {
		if c != nil && c.logger != nil {
			c.logger.Error("Cannot start Telegram polling: client is not initialized")
		}
		return
	}

	updateConfig := tgbotapi.NewUpdate(0)
	updateConfig.Timeout = int(c.pollTimeout.Seconds())
	updates := c.bot.GetUpdatesChan(updateConfig)

	for {
		select {
		case <-ctx.Done():
			c.bot.StopReceivingUpdates()
			return
		case update, ok := <-updates:
			if !ok {
				return
			}
			handler(update)
		}
	}
}

func parseInt64(s string) (int64, error) {
	return strconv.ParseInt(s, 10, 64)
}
