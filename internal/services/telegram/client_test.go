package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type failingHTTPClient struct{}

func (failingHTTPClient) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("network unavailable")
}

// testConfig is a Config with the production defaults, for tests that do not change them.
func testConfig() Config {
	return Config{
		Token:         "test-token",
		Logger:        zap.NewNop(),
		PollTimeout:   30 * time.Second,
		MaxAttempts:   3,
		RetryBackoff:  time.Second,
		MaxRetryAfter: 30 * time.Second,
	}
}

func noSleep(time.Duration) {}

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	return newTestClientWithSleep(t, handler, noSleep)
}

func newTestClientWithSleep(t *testing.T, handler http.HandlerFunc, sleep func(time.Duration)) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	return newClient(testConfig(), server.Client(), server.URL+"/bot%s/%s", sleep)
}

func writeTelegramResponse(w http.ResponseWriter, result interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
}

// writeTelegramError answers with an HTTP status and a Telegram error body.
func writeTelegramError(w http.ResponseWriter, status, code int, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error_code": code, "description": description})
}

// sleepRecorder records the waits instead of sleeping.
type sleepRecorder struct {
	waits []time.Duration
}

func (s *sleepRecorder) sleep(d time.Duration) {
	s.waits = append(s.waits, d)
}

func TestParseInt64(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int64
		wantErr bool
	}{
		{
			name:    "Valid positive integer",
			input:   "123456789",
			want:    123456789,
			wantErr: false,
		},
		{
			name:    "Valid negative integer",
			input:   "-987654321",
			want:    -987654321,
			wantErr: false,
		},
		{
			name:    "Invalid string",
			input:   "not_a_number",
			want:    0,
			wantErr: true,
		},
		{
			name:    "Empty string",
			input:   "",
			want:    0,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseInt64(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseInt64() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("parseInt64() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSendRejectsInvalidChatIDWithoutRequest(t *testing.T) {
	var requests atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
	})
	before := requests.Load()

	tests := map[string]func() error{
		"SendMessage":  func() error { return client.SendMessage("dependency-report", "x") },
		"SendHTML":     func() error { return client.SendHTML("dependency-report", "x") },
		"SendDocument": func() error { return client.SendDocument("dependency-report", "r.html", "c", []byte("x")) },
	}
	for name, send := range tests {
		t.Run(name, func(t *testing.T) {
			err := send()
			if err == nil || !strings.HasPrefix(err.Error(), "invalid chat ID") {
				t.Errorf("error = %v, want one beginning with \"invalid chat ID\"", err)
			}
		})
	}
	if got := requests.Load(); got != before {
		t.Errorf("requests after invalid chat ID = %d, want %d", got, before)
	}
}

func TestNilClientSendsNothing(t *testing.T) {
	var nilClient *Client
	withoutBot := &Client{logger: zap.NewNop()}

	for name, client := range map[string]*Client{"nil client": nilClient, "client without bot": withoutBot} {
		t.Run(name, func(t *testing.T) {
			if err := client.SendMessage("123456", "Hello"); err != nil {
				t.Errorf("SendMessage() = %v, want nil", err)
			}
			if err := client.SendHTML("123456", "Hello"); err != nil {
				t.Errorf("SendHTML() = %v, want nil", err)
			}
			if err := client.SendDocument("123456", "r.html", "c", []byte("x")); err != nil {
				t.Errorf("SendDocument() = %v, want nil", err)
			}
			if err := client.SendHTMLButtons("123456", "Hello", LinkButton{Text: "Open", URL: "https://example.com"}); err != nil {
				t.Errorf("SendHTMLButtons() = %v, want nil", err)
			}
		})
	}
}

func TestSendMessageSuccess(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/sendMessage":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if r.Form.Get("chat_id") != "123" || r.Form.Get("text") != "Hello" {
				t.Errorf("unexpected form: %v", r.Form)
			}
			writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}, "text": "Hello"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	if err := client.SendMessage("123", "Hello"); err != nil {
		t.Fatalf("SendMessage() error = %v", err)
	}
}

func TestSendParseMode(t *testing.T) {
	tests := []struct {
		name     string
		send     func(*Client) error
		wantMode string
	}{
		{name: "SendMessage keeps Markdown", send: func(c *Client) error { return c.SendMessage("123", "<b>x</b>") }, wantMode: "Markdown"},
		{name: "SendHTML uses HTML", send: func(c *Client) error { return c.SendHTML("123", "<b>x</b>") }, wantMode: "HTML"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMode, gotText string
			client := newTestClient(t, sendRecorder(t, &gotMode, &gotText))
			if err := tt.send(client); err != nil {
				t.Fatalf("send error = %v", err)
			}
			if gotMode != tt.wantMode || gotText != "<b>x</b>" {
				t.Errorf("parse_mode = %q text = %q, want %q and the text unchanged", gotMode, gotText, tt.wantMode)
			}
		})
	}
}

// sendRecorder answers getMe and sendMessage, and records the parse mode and text of each send.
func sendRecorder(t *testing.T, mode, text *string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/sendMessage":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			*mode, *text = r.Form.Get("parse_mode"), r.Form.Get("text")
			writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}
}

func TestNewClient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bottest-token/getMe" {
			t.Errorf("path = %s, want getMe", r.URL.Path)
		}
		writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
	}))
	defer server.Close()

	previousEndpoint := telegramAPIEndpoint
	telegramAPIEndpoint = server.URL + "/bot%s/%s"
	t.Cleanup(func() { telegramAPIEndpoint = previousEndpoint })

	client := NewClient(testConfig())
	if client == nil || client.bot == nil || client.retrier == nil {
		t.Fatal("NewClient() returned an uninitialized client")
	}
}

func TestNewClientUsesConfiguredPollTimeout(t *testing.T) {
	timeouts := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getUpdates") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		select {
		case timeouts <- r.Form.Get("timeout"):
		default:
		}
		writeTelegramResponse(w, []interface{}{})
	}))
	t.Cleanup(server.Close)

	cfg := testConfig()
	cfg.PollTimeout = 50 * time.Second
	client := newClient(cfg, server.Client(), server.URL+"/bot%s/%s", noSleep)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		client.StartPolling(ctx, func(tgbotapi.Update) {})
		close(done)
	}()

	select {
	case got := <-timeouts:
		if got != "50" {
			t.Errorf("getUpdates timeout = %q, want \"50\"", got)
		}
	case <-time.After(time.Second):
		t.Fatal("polling did not send getUpdates")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("polling did not stop after context cancellation")
	}
}

func TestSendMessageReturnsErrorAfterRetries(t *testing.T) {
	client := newClientWithBot(testConfig(), &tgbotapi.BotAPI{Client: failingHTTPClient{}}, noSleep)

	if err := client.SendMessage("123", "Hello"); err == nil {
		t.Fatal("SendMessage() error = nil, want an error")
	}
}

func TestSendMessageRetriesGatewayError(t *testing.T) {
	var attempts atomic.Int32
	rec := &sleepRecorder{}
	client := newTestClientWithSleep(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/sendMessage":
			if attempts.Add(1) == 1 {
				writeTelegramError(w, http.StatusBadGateway, http.StatusBadGateway, "Bad Gateway")
				return
			}
			writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}, rec.sleep)

	if err := client.SendMessage("123", "Hello"); err != nil {
		t.Fatalf("SendMessage() error = %v, want success on the second attempt", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Errorf("sendMessage attempts = %d, want 2", got)
	}
	if len(rec.waits) != 1 || rec.waits[0] != time.Second {
		t.Errorf("waits = %v, want [1s]", rec.waits)
	}
}

func TestSendMessageLogsChatIDOnEachAttempt(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := testConfig()
	cfg.Logger = zap.New(core)
	client := newClientWithBot(cfg, &tgbotapi.BotAPI{Client: failingHTTPClient{}}, noSleep)

	_ = client.SendMessage("123", "Hello")

	warnings := logs.FilterLevelExact(zap.WarnLevel).FilterMessage("Failed to send Telegram message")
	if got := warnings.Len(); got != cfg.MaxAttempts {
		t.Fatalf("per-attempt warnings = %d, want %d", got, cfg.MaxAttempts)
	}
	if got := warnings.FilterField(zap.String("chatID", "123")).Len(); got != cfg.MaxAttempts {
		t.Errorf("%d of %d per-attempt warnings carry chatID 123", got, cfg.MaxAttempts)
	}
}

func TestSetMyCommands(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/setMyCommands":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(r.Form.Get("commands"), "run_cleanup") {
				t.Errorf("commands = %q", r.Form.Get("commands"))
			}
			writeTelegramResponse(w, true)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	if err := client.SetMyCommands([]tgbotapi.BotCommand{{Command: "run_cleanup", Description: "Cleanup"}}); err != nil {
		t.Fatalf("SetMyCommands() error = %v", err)
	}
}

func TestSetMyCommandsReturnsTelegramError(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/setMyCommands":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "description": "Bad Request"})
		}
	})

	if err := client.SetMyCommands(nil); err == nil {
		t.Fatal("SetMyCommands() error = nil, want an error")
	}
}

func TestStartPollingNilClient(t *testing.T) {
	var client *Client
	client.StartPolling(context.Background(), func(tgbotapi.Update) {})
}

func TestStartPollingReceivesUpdatesUntilContextIsCancelled(t *testing.T) {
	requests := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/getUpdates":
			requests++
			if requests == 1 {
				writeTelegramResponse(w, []interface{}{map[string]interface{}{"update_id": 1, "message": map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}, "text": "/run_cleanup"}}})
				return
			}
			writeTelegramResponse(w, []interface{}{})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	received := make(chan tgbotapi.Update, 1)
	done := make(chan struct{})
	go func() {
		client.StartPolling(ctx, func(update tgbotapi.Update) {
			received <- update
			cancel()
		})
		close(done)
	}()

	select {
	case update := <-received:
		if update.UpdateID != 1 {
			t.Errorf("update ID = %d, want 1", update.UpdateID)
		}
	case <-time.After(time.Second):
		t.Fatal("polling did not receive the update")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("polling did not stop after context cancellation")
	}
}

// maxDocumentBody bounds the multipart upload the fake endpoint reads.
const maxDocumentBody = 1 << 20

func TestSendDocumentSuccess(t *testing.T) {
	data := []byte("<html>\n<b>report</b> & more\n</html>")
	const caption = "<b>📦 Dependency report</b> · 2026-10-12"
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case strings.HasSuffix(r.URL.Path, "/sendDocument"):
			checkDocumentRequest(t, w, r, caption, data)
			writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": -1001234567890, "type": "supergroup"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	if err := client.SendDocument("-1001234567890", "dependency-report-2026-10-12.html", caption, data); err != nil {
		t.Fatalf("SendDocument() error = %v", err)
	}
}

// checkDocumentRequest checks the multipart form of a sendDocument request: chat, caption,
// parse mode, file name and file bytes.
func checkDocumentRequest(t *testing.T, w http.ResponseWriter, r *http.Request, caption string, data []byte) {
	t.Helper()
	r.Body = http.MaxBytesReader(w, r.Body, maxDocumentBody)
	mr, err := r.MultipartReader()
	if err != nil {
		t.Fatal(err)
	}
	form, err := mr.ReadForm(maxDocumentBody)
	if err != nil {
		t.Fatal(err)
	}
	checkFormValue(t, form, "chat_id", "-1001234567890")
	checkFormValue(t, form, "caption", caption)
	checkFormValue(t, form, "parse_mode", "HTML")
	files := form.File["document"]
	if len(files) != 1 || files[0].Filename != "dependency-report-2026-10-12.html" {
		t.Fatalf("document part = %+v", files)
	}
	checkFileBytes(t, files[0], data)
}

// checkFormValue checks that a multipart form has exactly one value for key, equal to want.
func checkFormValue(t *testing.T, form *multipart.Form, key, want string) {
	t.Helper()
	if got := form.Value[key]; len(got) != 1 || got[0] != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

// checkFileBytes checks the content of an uploaded file part.
func checkFileBytes(t *testing.T, fh *multipart.FileHeader, want []byte) {
	t.Helper()
	f, err := fh.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("file bytes = %q, want %q", got, want)
	}
}

func TestSendDocumentDoesNotRetryBadRequest(t *testing.T) {
	var attempts atomic.Int32
	rec := &sleepRecorder{}
	client := newTestClientWithSleep(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case strings.HasSuffix(r.URL.Path, "/sendDocument"):
			attempts.Add(1)
			writeTelegramError(w, http.StatusBadRequest, http.StatusBadRequest, "Bad Request: can't parse entities")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}, rec.sleep)

	if err := client.SendDocument("123", "r.html", "c", []byte("x")); err == nil {
		t.Fatal("SendDocument() error = nil, want an error")
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("sendDocument attempts = %d, want 1", got)
	}
	if len(rec.waits) != 0 {
		t.Errorf("waits = %v, want none", rec.waits)
	}
}

func TestSendPhotoSuccess(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("photo") != "https://example.com/poster.jpg" || r.Form.Get("caption") != "<b>Title</b>" || r.Form.Get("parse_mode") != "HTML" {
			t.Errorf("unexpected form %v", r.Form)
		}
		writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}})
	})
	if err := client.SendPhoto("123", "https://example.com/poster.jpg", "<b>Title</b>"); err != nil {
		t.Fatal(err)
	}
	var nilClient *Client
	if err := nilClient.SendPhoto("123", "url", "caption"); err != nil {
		t.Fatal(err)
	}
}

// keyboard is the reply_markup of a sent message, as Telegram receives it.
type keyboard struct {
	InlineKeyboard [][]struct {
		Text string `json:"text"`
		URL  string `json:"url"`
	} `json:"inline_keyboard"`
}

// capturedForm sends through send and returns the form of the one request to method.
func capturedForm(t *testing.T, method string, send func(*Client) error) url.Values {
	t.Helper()
	forms := make(chan url.Values, 1)
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/"+method) {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		forms <- r.Form
		writeTelegramResponse(w, map[string]interface{}{"message_id": 1, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}})
	})
	if err := send(client); err != nil {
		t.Fatalf("send error = %v", err)
	}
	select {
	case form := <-forms:
		return form
	default:
		t.Fatalf("no %s request reached the fake API", method)
		return nil
	}
}

// checkReplyMarkup checks that form has no reply_markup when want is empty, and otherwise one
// reply_markup holding one row of URL buttons that match want.
func checkReplyMarkup(t *testing.T, form url.Values, want []LinkButton) {
	t.Helper()
	raw, present := form["reply_markup"]
	if len(want) == 0 {
		if present {
			t.Errorf("reply_markup = %q, want none", raw)
		}
		return
	}
	if !present || len(raw) != 1 {
		t.Fatalf("reply_markup = %q, want one row of URL buttons", raw)
	}
	checkKeyboard(t, raw[0], want)
}

// checkKeyboard decodes the JSON keyboard and checks that its one row holds the buttons of want.
func checkKeyboard(t *testing.T, raw string, want []LinkButton) {
	t.Helper()
	var kb keyboard
	if err := json.Unmarshal([]byte(raw), &kb); err != nil {
		t.Fatalf("reply_markup %s is not JSON: %v", raw, err)
	}
	if len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != len(want) {
		t.Fatalf("reply_markup = %s, want one row of %d button(s)", raw, len(want))
	}
	for i, b := range want {
		got := kb.InlineKeyboard[0][i]
		if got.Text != b.Text || got.URL != b.URL {
			t.Errorf("button %d = %+v, want %+v", i, got, b)
		}
	}
}

func TestButtonsReplyMarkup(t *testing.T) {
	imdb := LinkButton{Text: "Open on IMDb", URL: "https://www.imdb.com/title/tt1756855/"}
	sendPhoto := func(c *Client, b ...LinkButton) error {
		return c.SendPhoto("123", "https://example.com/poster.jpg", "<b>Title</b>", b...)
	}
	sendMessage := func(c *Client, b ...LinkButton) error {
		return c.SendHTMLButtons("123", "<b>Title</b>", b...)
	}
	tests := []struct {
		name    string
		method  string
		buttons []LinkButton
		send    func(*Client, ...LinkButton) error
	}{
		{name: "photo with button", method: "sendPhoto", buttons: []LinkButton{imdb}, send: sendPhoto},
		{name: "photo without button", method: "sendPhoto", send: sendPhoto},
		{name: "message with button", method: "sendMessage", buttons: []LinkButton{imdb}, send: sendMessage},
		{name: "message without button", method: "sendMessage", send: sendMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := capturedForm(t, tt.method, func(c *Client) error { return tt.send(c, tt.buttons...) })
			checkReplyMarkup(t, form, tt.buttons)
		})
	}
}

type callbackKeyboard struct {
	InlineKeyboard [][]struct {
		Text         string `json:"text"`
		CallbackData string `json:"callback_data"`
	} `json:"inline_keyboard"`
}

// inlineKeyboardCase is one inline keyboard entry point: call runs it against a client,
// and wantMethod and checkForm inspect the single request it must send.
type inlineKeyboardCase struct {
	name         string
	useNilClient bool
	uninitClient bool
	call         func(*Client) error
	wantMethod   string
	wantErr      string
	checkForm    func(*testing.T, url.Values)
}

func TestInlineKeyboardEntryPoints(t *testing.T) {
	twoButtons := [][]CallbackButton{
		{
			{Text: "Yes", Data: "y|1"},
			{Text: "Cancel", Data: "n|1"},
		},
	}
	maxDataButtons := [][]CallbackButton{
		{{Text: "Max", Data: strings.Repeat("a", MaxCallbackDataBytes)}},
	}
	tooLongButtons := [][]CallbackButton{
		{{Text: "TooLong", Data: strings.Repeat("a", MaxCallbackDataBytes+1)}},
	}

	tests := []inlineKeyboardCase{
		{
			name: "SendInlineKeyboard sends callback buttons",
			call: func(c *Client) error {
				return c.SendInlineKeyboard("123456789", "Pick one", twoButtons)
			},
			wantMethod: "sendMessage",
			checkForm:  checkSendInlineKeyboardForm,
		},
		{
			name: "SendInlineKeyboard accepts 64-byte callback data",
			call: func(c *Client) error {
				return c.SendInlineKeyboard("123456789", "Max", maxDataButtons)
			},
			wantMethod: "sendMessage",
		},
		{
			name: "EditInlineKeyboard edits message 42 with two buttons",
			call: func(c *Client) error {
				return c.EditInlineKeyboard("123456789", 42, "Confirm?", twoButtons)
			},
			wantMethod: "editMessageText",
			checkForm:  checkEditInlineKeyboardForm,
		},
		{
			name: "EditInlineKeyboard with empty rows clears keyboard",
			call: func(c *Client) error {
				return c.EditInlineKeyboard("123456789", 42, "Cancelled.", nil)
			},
			wantMethod: "editMessageText",
			checkForm:  checkClearedInlineKeyboardForm,
		},
		{
			name: "AnswerCallback sends callback_query_id and text",
			call: func(c *Client) error {
				return c.AnswerCallback("cbq-99", "Done")
			},
			wantMethod: "answerCallbackQuery",
			checkForm:  checkAnswerCallbackForm,
		},
		{
			name: "SendInlineKeyboard rejects non-numeric chat ID without request",
			call: func(c *Client) error {
				return c.SendInlineKeyboard("not-a-number", "Pick", twoButtons)
			},
			wantErr: "invalid chat ID",
		},
		{
			name: "EditInlineKeyboard rejects non-numeric chat ID without request",
			call: func(c *Client) error {
				return c.EditInlineKeyboard("not-a-number", 42, "Edit", twoButtons)
			},
			wantErr: "invalid chat ID",
		},
		{
			name: "SendInlineKeyboard rejects 65-byte callback data without request",
			call: func(c *Client) error {
				return c.SendInlineKeyboard("123456789", "Pick", tooLongButtons)
			},
			wantErr: "exceeds 64 bytes",
		},
		{
			name: "EditInlineKeyboard rejects 65-byte callback data without request",
			call: func(c *Client) error {
				return c.EditInlineKeyboard("123456789", 42, "Edit", tooLongButtons)
			},
			wantErr: "exceeds 64 bytes",
		},
		{
			name:         "nil client SendInlineKeyboard returns nil",
			useNilClient: true,
			call: func(c *Client) error {
				return c.SendInlineKeyboard("123456789", "Pick", twoButtons)
			},
		},
		{
			name:         "nil client EditInlineKeyboard returns nil",
			useNilClient: true,
			call: func(c *Client) error {
				return c.EditInlineKeyboard("123456789", 42, "Edit", twoButtons)
			},
		},
		{
			name:         "nil client AnswerCallback returns nil",
			useNilClient: true,
			call: func(c *Client) error {
				return c.AnswerCallback("cbq-1", "ok")
			},
		},
		{
			name:         "uninitialized client returns nil without request",
			uninitClient: true,
			call: func(c *Client) error {
				return callAllInlineKeyboardEntryPoints(c, twoButtons)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runInlineKeyboardCase(t, tt)
		})
	}
}

// runInlineKeyboardCase runs tt with a nil or uninitialized client, or against a recording fake API.
func runInlineKeyboardCase(t *testing.T, tt inlineKeyboardCase) {
	t.Helper()
	switch {
	case tt.useNilClient:
		var nilClient *Client
		if err := tt.call(nilClient); err != nil {
			t.Fatalf("nil client call returned %v, want nil", err)
		}
	case tt.uninitClient:
		if err := tt.call(&Client{logger: zap.NewNop()}); err != nil {
			t.Fatalf("uninitialized client call returned %v, want nil", err)
		}
	default:
		runRecordedInlineKeyboardCase(t, tt)
	}
}

// inlineRequestRecorder is the fake Telegram API of one case: it counts the requests other than getMe
// and keeps the method and form of the latest one.
type inlineRequestRecorder struct {
	requests atomic.Int32
	method   string
	form     url.Values
}

// serve answers getMe and records every other request.
func (rec *inlineRequestRecorder) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if strings.HasSuffix(r.URL.Path, "/getMe") {
		writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		return
	}
	rec.requests.Add(1)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	rec.method = parts[len(parts)-1]
	if err := r.ParseForm(); err != nil {
		t.Error(err)
		return
	}
	rec.form = r.Form
	if rec.method == "answerCallbackQuery" {
		writeTelegramResponse(w, true)
		return
	}
	writeTelegramResponse(w, map[string]interface{}{"message_id": 42, "date": 1, "chat": map[string]interface{}{"id": 123456789, "type": "private"}})
}

// runRecordedInlineKeyboardCase runs tt against the recording fake API and checks the one request it sends.
func runRecordedInlineKeyboardCase(t *testing.T, tt inlineKeyboardCase) {
	t.Helper()
	rec := &inlineRequestRecorder{}
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		rec.serve(t, w, r)
	})

	err := tt.call(client)
	if tt.wantErr != "" {
		assertRejectedWithoutRequest(t, err, tt.wantErr, rec)
		return
	}
	if err != nil {
		t.Fatalf("unexpected error = %v", err)
	}
	if got := rec.requests.Load(); got != 1 {
		t.Fatalf("requests sent = %d, want 1", got)
	}
	if rec.method != tt.wantMethod {
		t.Errorf("method = %q, want %q", rec.method, tt.wantMethod)
	}
	if tt.checkForm != nil {
		tt.checkForm(t, rec.form)
	}
}

// assertRejectedWithoutRequest checks err names wantErr and that no request reached the API.
func assertRejectedWithoutRequest(t *testing.T, err error, wantErr string, rec *inlineRequestRecorder) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("error = %v, want substring %q", err, wantErr)
	}
	if got := rec.requests.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
}

// callAllInlineKeyboardEntryPoints calls every inline keyboard entry point and stops at the first error.
func callAllInlineKeyboardEntryPoints(c *Client, buttons [][]CallbackButton) error {
	if err := c.SendInlineKeyboard("123456789", "Pick", buttons); err != nil {
		return err
	}
	if err := c.EditInlineKeyboard("123456789", 42, "Edit", buttons); err != nil {
		return err
	}
	return c.AnswerCallback("cbq-1", "ok")
}

// decodeReplyMarkup unmarshals the reply_markup form field into a callbackKeyboard.
func decodeReplyMarkup(t *testing.T, form url.Values) callbackKeyboard {
	t.Helper()
	var kb callbackKeyboard
	if err := json.Unmarshal([]byte(form.Get("reply_markup")), &kb); err != nil {
		t.Fatalf("unmarshal reply_markup: %v", err)
	}
	return kb
}

// checkSendInlineKeyboardForm checks the sendMessage form of the labelled two-button keyboard.
func checkSendInlineKeyboardForm(t *testing.T, form url.Values) {
	t.Helper()
	if form.Get("chat_id") != "123456789" || form.Get("text") != "Pick one" {
		t.Errorf("unexpected form: %v", form)
	}
	kb := decodeReplyMarkup(t, form)
	if len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != 2 ||
		kb.InlineKeyboard[0][0].Text != "Yes" || kb.InlineKeyboard[0][0].CallbackData != "y|1" ||
		kb.InlineKeyboard[0][1].Text != "Cancel" || kb.InlineKeyboard[0][1].CallbackData != "n|1" {
		t.Errorf("keyboard = %+v", kb)
	}
}

// checkEditInlineKeyboardForm checks the editMessageText form of the two-button keyboard.
func checkEditInlineKeyboardForm(t *testing.T, form url.Values) {
	t.Helper()
	if form.Get("chat_id") != "123456789" || form.Get("message_id") != "42" || form.Get("text") != "Confirm?" {
		t.Errorf("unexpected form: %v", form)
	}
	kb := decodeReplyMarkup(t, form)
	if len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != 2 ||
		kb.InlineKeyboard[0][0].CallbackData != "y|1" || kb.InlineKeyboard[0][1].CallbackData != "n|1" {
		t.Errorf("keyboard = %+v", kb)
	}
}

// checkClearedInlineKeyboardForm checks that an edit with no rows sends an empty inline_keyboard.
func checkClearedInlineKeyboardForm(t *testing.T, form url.Values) {
	t.Helper()
	if got := form.Get("reply_markup"); got != `{"inline_keyboard":[]}` {
		t.Errorf("reply_markup = %q, want empty inline_keyboard", got)
	}
}

// checkAnswerCallbackForm checks the answerCallbackQuery form.
func checkAnswerCallbackForm(t *testing.T, form url.Values) {
	t.Helper()
	if form.Get("callback_query_id") != "cbq-99" || form.Get("text") != "Done" {
		t.Errorf("unexpected form: %v", form)
	}
}

func TestAnswerCallbackRetriesRateLimit(t *testing.T) {
	var attempts atomic.Int32
	rec := &sleepRecorder{}
	client := newTestClientWithSleep(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bottest-token/getMe":
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		case "/bottest-token/answerCallbackQuery":
			if attempts.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"ok":          false,
					"error_code":  http.StatusTooManyRequests,
					"description": "Too Many Requests: retry after 1",
					"parameters":  map[string]interface{}{"retry_after": 1},
				})
				return
			}
			writeTelegramResponse(w, true)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}, rec.sleep)

	if err := client.AnswerCallback("cbq-429", "Expired"); err != nil {
		t.Fatalf("AnswerCallback() error = %v, want success after retry", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Errorf("answerCallbackQuery attempts = %d, want 2", got)
	}
	if len(rec.waits) != 1 || rec.waits[0] != time.Second {
		t.Errorf("recorded sleeps = %v, want [1s]", rec.waits)
	}
}

func TestEditInlineKeyboardHTML(t *testing.T) {
	buttons := [][]CallbackButton{{{Text: "Cancel", Data: "c|"}}}
	tests := []inlineKeyboardCase{
		{
			name: "SendInlineKeyboard sets parse_mode HTML",
			call: func(c *Client) error {
				return c.SendInlineKeyboard("123456789", "🔄 Select a namespace:", buttons)
			},
			wantMethod: "sendMessage",
			checkForm:  checkInlineParseModeHTML,
		},
		{
			name: "EditInlineKeyboard sets parse_mode HTML",
			call: func(c *Client) error {
				return c.EditInlineKeyboard("123456789", 42, "🔄 Restart requested · <code>infrastructure/it-tools</code>", nil)
			},
			wantMethod: "editMessageText",
			checkForm:  checkInlineParseModeHTML,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRecordedInlineKeyboardCase(t, tt)
		})
	}
}

func checkInlineParseModeHTML(t *testing.T, form url.Values) {
	t.Helper()
	if got := form.Get("parse_mode"); got != tgbotapi.ModeHTML {
		t.Errorf("parse_mode = %q, want %q", got, tgbotapi.ModeHTML)
	}
}

type sendHTMLMessageCase struct {
	name         string
	useNilClient bool
	chatID       string
	status       int
	description  string
	respID       int
	wantID       int
	wantErr      bool
	wantRequests int32
}

func TestSendHTMLMessageReturnsID(t *testing.T) {
	tests := []sendHTMLMessageCase{
		{
			name:         "success returns message_id from API response",
			chatID:       "123456789",
			respID:       77,
			wantID:       77,
			wantRequests: 1,
		},
		{
			name:         "API 400 returns error",
			chatID:       "123456789",
			status:       http.StatusBadRequest,
			description:  "Bad Request: can't parse entities",
			wantErr:      true,
			wantRequests: 1,
		},
		{
			name:         "invalid chat ID returns error without request",
			chatID:       "not-a-number",
			wantErr:      true,
			wantRequests: 0,
		},
		{
			name:         "nil client returns 0, nil",
			useNilClient: true,
			chatID:       "123456789",
			wantID:       0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runSendHTMLMessageCase(t, tt)
		})
	}
}

func runSendHTMLMessageCase(t *testing.T, tt sendHTMLMessageCase) {
	t.Helper()
	if tt.useNilClient {
		var nilClient *Client
		id, err := nilClient.SendHTMLMessage(tt.chatID, "<b>hi</b>")
		if id != tt.wantID || err != nil {
			t.Fatalf("SendHTMLMessage() = (%d, %v), want (%d, nil)", id, err, tt.wantID)
		}
		return
	}

	var requests atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		requests.Add(1)
		if tt.status != 0 {
			writeTelegramError(w, tt.status, tt.status, tt.description)
			return
		}
		writeTelegramResponse(w, map[string]interface{}{
			"message_id": tt.respID,
			"date":       1,
			"chat":       map[string]interface{}{"id": 123456789, "type": "private"},
		})
	})

	id, err := client.SendHTMLMessage(tt.chatID, "<b>hi</b>")
	if (err != nil) != tt.wantErr {
		t.Fatalf("SendHTMLMessage() error = %v, wantErr %v", err, tt.wantErr)
	}
	if id != tt.wantID {
		t.Errorf("SendHTMLMessage() id = %d, want %d", id, tt.wantID)
	}
	if got := requests.Load(); got != tt.wantRequests {
		t.Errorf("sendMessage requests = %d, want %d", got, tt.wantRequests)
	}
}

func TestEditHTMLSendsPlainHTML(t *testing.T) {
	tests := []inlineKeyboardCase{
		{
			name: "EditHTML sends message_id, HTML parse_mode and no reply_markup",
			call: func(c *Client) error {
				return c.EditHTML("123456789", 42, "<b>Summary</b>")
			},
			wantMethod: "editMessageText",
			checkForm:  checkEditHTMLForm,
		},
		{
			name: "EditHTML rejects invalid chat ID without request",
			call: func(c *Client) error {
				return c.EditHTML("not-a-number", 42, "<b>Summary</b>")
			},
			wantErr: "invalid chat ID",
		},
		{
			name:         "nil client EditHTML returns nil",
			useNilClient: true,
			call: func(c *Client) error {
				return c.EditHTML("123456789", 42, "<b>Summary</b>")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runInlineKeyboardCase(t, tt)
		})
	}
}

func checkEditHTMLForm(t *testing.T, form url.Values) {
	t.Helper()
	if form.Get("chat_id") != "123456789" || form.Get("message_id") != "42" || form.Get("text") != "<b>Summary</b>" {
		t.Errorf("unexpected form: %v", form)
	}
	if got := form.Get("parse_mode"); got != tgbotapi.ModeHTML {
		t.Errorf("parse_mode = %q, want %q", got, tgbotapi.ModeHTML)
	}
	if raw, present := form["reply_markup"]; present {
		t.Errorf("reply_markup = %q, want none", raw)
	}
}

func TestEditHTMLNotModifiedIsNil(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		writeTelegramError(w, http.StatusBadRequest, http.StatusBadRequest,
			"Bad Request: message is not modified: specified new message content")
	}))
	t.Cleanup(server.Close)

	cfg := testConfig()
	cfg.Logger = zap.New(core)
	client := newClient(cfg, server.Client(), server.URL+"/bot%s/%s", noSleep)

	if err := client.EditHTML("123456789", 42, "<b>Same</b>"); err != nil {
		t.Fatalf("EditHTML() error = %v, want nil", err)
	}
	if got := logs.FilterLevelExact(zap.ErrorLevel).Len(); got != 0 {
		t.Errorf("error log count = %d, want 0", got)
	}
	if got := logs.FilterLevelExact(zap.DebugLevel).Len(); got == 0 {
		t.Error("expected debug log for message is not modified, got none")
	}
}

type editHTMLErrorCase struct {
	name         string
	serve        func(attempt int32, w http.ResponseWriter)
	wantErr      bool
	wantAttempts int32
	wantWaits    int
}

func TestEditHTMLReturnsOtherErrors(t *testing.T) {
	tests := []editHTMLErrorCase{
		{
			name: "400 message to edit not found returns error without retry",
			serve: func(_ int32, w http.ResponseWriter) {
				writeTelegramError(w, http.StatusBadRequest, http.StatusBadRequest, "Bad Request: message to edit not found")
			},
			wantErr:      true,
			wantAttempts: 1,
			wantWaits:    0,
		},
		{
			name: "429 is retried and succeeds",
			serve: func(attempt int32, w http.ResponseWriter) {
				if attempt == 1 {
					writeTelegramRateLimit(w, 1)
					return
				}
				writeTelegramResponse(w, map[string]interface{}{"message_id": 42, "date": 1, "chat": map[string]interface{}{"id": 123, "type": "private"}})
			},
			wantErr:      false,
			wantAttempts: 2,
			wantWaits:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runEditHTMLErrorCase(t, tt)
		})
	}
}

func runEditHTMLErrorCase(t *testing.T, tt editHTMLErrorCase) {
	t.Helper()
	var attempts atomic.Int32
	rec := &sleepRecorder{}
	client := newTestClientWithSleep(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
			return
		}
		tt.serve(attempts.Add(1), w)
	}, rec.sleep)

	err := client.EditHTML("123", 42, "<b>Updated</b>")
	if (err != nil) != tt.wantErr {
		t.Fatalf("EditHTML() error = %v, wantErr %v", err, tt.wantErr)
	}
	if got := attempts.Load(); got != tt.wantAttempts {
		t.Errorf("editMessageText attempts = %d, want %d", got, tt.wantAttempts)
	}
	if len(rec.waits) != tt.wantWaits {
		t.Errorf("waits = %v, want %d wait(s)", rec.waits, tt.wantWaits)
	}
}

func writeTelegramRateLimit(w http.ResponseWriter, retryAfter int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":          false,
		"error_code":  http.StatusTooManyRequests,
		"description": "Too Many Requests: retry after 1",
		"parameters":  map[string]interface{}{"retry_after": retryAfter},
	})
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newClosedServerClient(t *testing.T, token string) (*Client, *observer.ObservedLogs) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeTelegramResponse(w, map[string]interface{}{"id": 1, "is_bot": true, "first_name": "Test"})
		}
	}))
	core, logs := observer.New(zap.DebugLevel)
	cfg := Config{
		Token:         token,
		Logger:        zap.New(core),
		PollTimeout:   time.Second,
		MaxAttempts:   1,
		RetryBackoff:  time.Millisecond,
		MaxRetryAfter: time.Second,
	}
	client := newClient(cfg, server.Client(), server.URL+"/bot%s/%s", noSleep)
	server.Close()
	return client, logs
}

func TestTokenNotLeakedOnRefusedConnection(t *testing.T) {
	const secret = "123456:SUPER_SECRET_TOKEN"
	tests := []struct {
		name string
		run  func(t *testing.T, c *Client, stdLog *syncBuffer) error
	}{
		{
			name: "send",
			run: func(_ *testing.T, c *Client, _ *syncBuffer) error {
				return c.SendMessage("123", "hello")
			},
		},
		{
			name: "SetMyCommands",
			run: func(_ *testing.T, c *Client, _ *syncBuffer) error {
				return c.SetMyCommands([]tgbotapi.BotCommand{{Command: "ping", Description: "ping"}})
			},
		},
		{
			name: "polling",
			run: func(t *testing.T, c *Client, stdLog *syncBuffer) error {
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					c.StartPolling(ctx, func(tgbotapi.Update) {})
				}()
				waitForStdLog(t, stdLog, "Failed to get updates")
				cancel()
				<-done
				return nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdLog := &syncBuffer{}
			prevOut := log.Writer()
			log.SetOutput(stdLog)
			_ = tgbotapi.SetLogger(log.New(stdLog, "", log.LstdFlags))
			t.Cleanup(func() {
				log.SetOutput(prevOut)
				_ = tgbotapi.SetLogger(log.Default())
			})

			client, logs := newClosedServerClient(t, secret)
			err := tt.run(t, client, stdLog)
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("returned error leaks token: %v", err)
			}
			if strings.Contains(stdLog.String(), secret) {
				t.Errorf("stdlib log leaks token: %s", stdLog.String())
			}
			assertNoTokenInLogs(t, logs, secret)
		})
	}
}

func assertNoTokenInLogs(t *testing.T, logs *observer.ObservedLogs, secret string) {
	t.Helper()
	for _, entry := range logs.All() {
		if strings.Contains(entry.Message, secret) {
			t.Errorf("zap log message leaks token: %+v", entry)
		}
		for k, v := range entry.ContextMap() {
			if strings.Contains(fmt.Sprint(v), secret) {
				t.Errorf("zap log field %q leaks token: %v", k, v)
			}
		}
	}
}

func waitForStdLog(t *testing.T, buf *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), want) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("stdlib log did not contain %q; got %q", want, buf.String())
}

func TestStripURLError(t *testing.T) {
	const secret = "123456:SECRET"
	tests := []struct {
		name      string
		err       error
		wantIs    error
		wantRetry bool
	}{
		{
			name:      "deadline exceeded preserved and retryable",
			err:       &url.Error{Op: "Post", URL: "https://api.telegram.org/bot" + secret + "/sendMessage", Err: context.DeadlineExceeded},
			wantIs:    context.DeadlineExceeded,
			wantRetry: true,
		},
		{
			name:      "canceled preserved and retryable",
			err:       &url.Error{Op: "Post", URL: "https://api.telegram.org/bot" + secret + "/getUpdates", Err: context.Canceled},
			wantIs:    context.Canceled,
			wantRetry: true,
		},
		{
			name:      "nested url.Error stripped",
			err:       &url.Error{Op: "Post", URL: "https://example.com/" + secret, Err: &url.Error{Op: "Get", URL: "https://inner/" + secret, Err: context.DeadlineExceeded}},
			wantIs:    context.DeadlineExceeded,
			wantRetry: true,
		},
		{
			name:      "nil inner error",
			err:       &url.Error{Op: "Post", URL: "https://example.com/" + secret},
			wantRetry: true,
		},
		{
			name:      "non-url error unchanged",
			err:       context.Canceled,
			wantIs:    context.Canceled,
			wantRetry: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripURLError(tt.err)
			if strings.Contains(got.Error(), secret) {
				t.Errorf("error leaks token: %v", got)
			}
			if tt.wantIs != nil && !errors.Is(got, tt.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false", got, tt.wantIs)
			}
			if retryable(got) != tt.wantRetry {
				t.Errorf("retryable(%v) = %v, want %v", got, retryable(got), tt.wantRetry)
			}
		})
	}
}

func TestEscapeMarkdown(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"/data/tv_shows", `/data/tv\_shows`},
		{"Show_*[1080p]`x`", `Show\_\*\[1080p]` + "\\`x\\`"},
	}
	for _, tt := range tests {
		if got := EscapeMarkdown(tt.in); got != tt.want {
			t.Errorf("EscapeMarkdown(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
