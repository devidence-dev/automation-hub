package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/config"
	"automation-hub/internal/messages"
	"automation-hub/internal/services/telegram"
)

func TestNewWebhookHandler(t *testing.T) {
	logger := zap.NewNop()
	handler := NewWebhookHandler(nil, config.WebhookProcessorConfig{}, logger)

	if handler == nil {
		t.Fatal("Expected NewWebhookHandler to return non-nil instance")
	}
}

func TestHandleTorrentComplete_InvalidJSON(t *testing.T) {
	logger := zap.NewNop()
	handler := NewWebhookHandler(nil, config.WebhookProcessorConfig{}, logger)

	req := httptest.NewRequest("POST", "/webhook/qbittorrent", bytes.NewBufferString("{invalid_json"))
	w := httptest.NewRecorder()

	handler.HandleTorrentComplete(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("Expected status 400 Bad Request, got %d", resp.StatusCode)
	}
}

func TestHandleTorrentComplete_Success(t *testing.T) {
	logger := zap.NewNop()
	hook := config.WebhookProcessorConfig{
		TelegramChatID:  "123",
		TelegramMessage: "Downloaded: %s at %s",
	}
	handler := NewWebhookHandler(&webhookSender{}, hook, logger)

	validPayload := `{"torrent_name": "Debian ISO", "save_path": "/downloads/iso"}`
	req := httptest.NewRequest("POST", "/webhook/qbittorrent", bytes.NewBufferString(validPayload))
	w := httptest.NewRecorder()

	handler.HandleTorrentComplete(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200 OK, got %d", resp.StatusCode)
	}
	if body := strings.TrimSpace(w.Body.String()); body != `{"status":"success"}` {
		t.Errorf("body = %q, want the success status", body)
	}
}

// webhookSender records the messages the handler sends, and fails them when err is set.
type webhookSender struct {
	messages []string
	err      error
}

func (s *webhookSender) SendMessage(chatID, message string) error {
	s.messages = append(s.messages, message)
	return s.err
}

func TestHandleTorrentCompleteProcessingError(t *testing.T) {
	sender := &webhookSender{err: errors.New("telegram unavailable")}
	hook := config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "Downloaded: %s at %s"}
	handler := NewWebhookHandler(sender, hook, zap.NewNop())

	req := httptest.NewRequest("POST", "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Debian ISO","save_path":"/downloads/iso"}`))
	w := httptest.NewRecorder()

	handler.HandleTorrentComplete(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if body := strings.TrimSpace(w.Body.String()); body != "Processing failed" {
		t.Errorf("body = %q, want Processing failed", body)
	}
}

// torrentBody returns a JSON body of exactly size bytes: the torrent name is padded with 'a'.
func torrentBody(size int) string {
	prefix := `{"torrent_name":"`
	suffix := `","save_path":"/d"}`
	return prefix + strings.Repeat("a", size-len(prefix)-len(suffix)) + suffix
}

func TestTorrentCompleteBodyCap(t *testing.T) {
	const defaultCap = 1 << 20
	tests := []struct {
		name     string
		maxBody  int64
		size     int
		wantCode int
	}{
		{name: "default cap accepts exactly 1 MiB", size: defaultCap, wantCode: http.StatusOK},
		{name: "default cap rejects one byte more", size: defaultCap + 1, wantCode: http.StatusRequestEntityTooLarge},
		{name: "configured cap rejects 2048 bytes", maxBody: 1024, size: 2048, wantCode: http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := &webhookSender{}
			hook := config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "%s %s", MaxBodyBytes: tt.maxBody}
			handler := NewWebhookHandler(sender, hook, zap.NewNop())

			req := httptest.NewRequest("POST", "/webhook/qbittorrent", strings.NewReader(torrentBody(tt.size)))
			w := httptest.NewRecorder()
			handler.HandleTorrentComplete(w, req)

			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", w.Code, tt.wantCode)
			}
			wantSent := 0
			if tt.wantCode == http.StatusOK {
				wantSent = 1
			}
			if len(sender.messages) != wantSent {
				t.Errorf("sent %d messages, want %d", len(sender.messages), wantSent)
			}
		})
	}
}

type metadataWebhookSender struct {
	photoErr, textErr        error
	photos, texts, templates int
	posterURLs               []string
}

func (s *metadataWebhookSender) SendMessage(string, string) error { s.templates++; return s.textErr }
func (s *metadataWebhookSender) SendPhoto(_, photoURL, _ string, _ ...telegram.LinkButton) error {
	s.photos++
	s.posterURLs = append(s.posterURLs, photoURL)
	return s.photoErr
}
func (s *metadataWebhookSender) SendHTMLButtons(string, string, ...telegram.LinkButton) error {
	s.texts++
	return s.textErr
}
func TestWebhookMetadata(t *testing.T) {
	for _, tt := range []struct {
		name, body                     string
		photoErr, textErr              error
		want, photos, texts, templates int
	}{
		{name: "full", body: `{"Response":"True","Title":"Dune","Poster":"https://example.com/poster"}`, want: 200, photos: 1},
		{name: "fallback", body: `{"Response":"False"}`, want: 200, templates: 1},
		{name: "send failure", body: `{"Response":"True","Title":"Dune","Poster":"https://example.com/poster"}`, photoErr: errors.New("failed"), textErr: errors.New("failed"), want: 500, photos: 1, texts: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(tt.body)) }))
			defer server.Close()
			cat, err := messages.Load(nil)
			if err != nil {
				t.Fatal(err)
			}
			sender := &metadataWebhookSender{photoErr: tt.photoErr, textErr: tt.textErr}
			hook := config.WebhookConfig{Name: "qbittorrent", Path: "/webhook/qbittorrent", Config: config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "%s %s", Metadata: &config.MetadataConfig{Provider: "omdb", APIKey: "secret", BaseURL: server.URL, Timeout: time.Second}}}
			route, err := newTorrentRoute(hook, RouteEnv{TorrentSender: sender, Catalog: cat, Logger: zap.NewNop()})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Dune.2021.1080p","save_path":"/downloads"}`))
			w := httptest.NewRecorder()
			route.Handler.ServeHTTP(w, req)
			if w.Code != tt.want || sender.photos != tt.photos || sender.texts != tt.texts || sender.templates != tt.templates {
				t.Fatalf("status %d, sender %#v", w.Code, sender)
			}
		})
	}
}

// TestWebhookResolvesTranslatedTitle sends a Spanish release name that OMDb knows only by its IMDb id.
func TestWebhookResolvesTranslatedTitle(t *testing.T) {
	tmdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie/7/external_ids" {
			_, _ = w.Write([]byte(`{"imdb_id":"tt123"}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"id":7}]}`))
	}))
	defer tmdb.Close()
	omdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("i") != "tt123" {
			_, _ = w.Write([]byte(`{"Response":"False"}`))
			return
		}
		_, _ = w.Write([]byte(`{"Response":"True","Title":"The Hunger Games","Poster":"https://example.com/poster"}`))
	}))
	defer omdb.Close()
	sender := &metadataWebhookSender{}
	metadata := &config.MetadataConfig{Provider: "omdb", APIKey: "secret", BaseURL: omdb.URL, Timeout: time.Second, TMDB: &config.TMDBConfig{AccessToken: "token", BaseURL: tmdb.URL}}
	hook := config.WebhookConfig{Name: "qbittorrent", Path: "/webhook/qbittorrent", Config: config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "%s %s", Metadata: metadata}}
	route, err := newTorrentRoute(hook, RouteEnv{TorrentSender: sender, Catalog: loadCatalog(t), Logger: zap.NewNop()})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Los.juegos.del.hambre.Amanecer.en.la.cosecha.2026.WEB-DL.4k.HDR-Dual-Lat","save_path":"/downloads"}`))
	w := httptest.NewRecorder()
	route.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || sender.photos != 1 || sender.templates != 0 {
		t.Fatalf("status %d, sender %#v", w.Code, sender)
	}
}

// posterWidthCase is one poster_width setting and the poster URL that the webhook must send to Telegram.
type posterWidthCase struct {
	name     string
	width    *int
	wantPost string
}

func TestWebhookPosterWidth(t *testing.T) {
	const omdbPoster = "https://m.media-amazon.com/images/M/MV5BNzk@._V1_SX300.jpg"
	for _, tt := range []posterWidthCase{
		{name: "default width", wantPost: "https://m.media-amazon.com/images/M/MV5BNzk@._V1_SX1000.jpg"},
		{name: "configured width", width: intPtrHandler(500), wantPost: "https://m.media-amazon.com/images/M/MV5BNzk@._V1_SX500.jpg"},
		{name: "resizing off", width: intPtrHandler(0), wantPost: omdbPoster},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"Response":"True","Title":"Dune","Poster":"` + omdbPoster + `"}`))
			}))
			defer server.Close()
			sender := &metadataWebhookSender{}
			hook := config.WebhookConfig{Name: "qbittorrent", Path: "/webhook/qbittorrent", Config: config.WebhookProcessorConfig{TelegramChatID: "123", TelegramMessage: "%s %s", Metadata: &config.MetadataConfig{Provider: "omdb", APIKey: "secret", BaseURL: server.URL, Timeout: time.Second, PosterWidth: tt.width}}}
			route, err := newTorrentRoute(hook, RouteEnv{TorrentSender: sender, Catalog: loadCatalog(t), Logger: zap.NewNop()})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Dune.2021.1080p","save_path":"/downloads"}`))
			w := httptest.NewRecorder()
			route.Handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK || !reflect.DeepEqual(sender.posterURLs, []string{tt.wantPost}) {
				t.Fatalf("status %d, poster URLs %q, want %q", w.Code, sender.posterURLs, tt.wantPost)
			}
		})
	}
}

// intPtrHandler returns a pointer to v, for the optional poster_width setting.
func intPtrHandler(v int) *int {
	return &v
}

// loadCatalog returns the default message catalog for the card texts.
func loadCatalog(t *testing.T) *messages.Catalog {
	t.Helper()
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

type torrentAuthCase struct {
	name        string
	token       string
	header      string
	reqHeader   string
	reqToken    string
	wantCode    int
	wantSent    int
	wantWarning int
}

func TestHandleTorrentCompleteAuth(t *testing.T) {
	tests := []torrentAuthCase{
		{name: "no token configured allows request and warns", wantCode: http.StatusOK, wantSent: 1, wantWarning: 1},
		{name: "default header with matching token", token: "secret", reqHeader: "X-Webhook-Token", reqToken: "secret", wantCode: http.StatusOK, wantSent: 1},
		{name: "missing token returns 401", token: "secret", wantCode: http.StatusUnauthorized, wantSent: 0},
		{name: "wrong token returns 401", token: "secret", reqHeader: "X-Webhook-Token", reqToken: "nope", wantCode: http.StatusUnauthorized, wantSent: 0},
		{name: "custom header with matching token", token: "secret", header: "X-Custom-Token", reqHeader: "X-Custom-Token", reqToken: "secret", wantCode: http.StatusOK, wantSent: 1},
		{name: "default header rejected when custom header configured", token: "secret", header: "X-Custom-Token", reqHeader: "X-Webhook-Token", reqToken: "secret", wantCode: http.StatusUnauthorized, wantSent: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runTorrentAuthCase(t, tt)
		})
	}
}

func runTorrentAuthCase(t *testing.T, tt torrentAuthCase) {
	t.Helper()
	core, logs := observer.New(zap.WarnLevel)
	sender := &metadataWebhookSender{}
	hook := config.WebhookConfig{
		Name: "qbittorrent",
		Path: "/webhook/qbittorrent",
		Config: config.WebhookProcessorConfig{
			TelegramChatID:  "123",
			TelegramMessage: "%s %s",
			WebhookToken:    tt.token,
			TokenHeader:     tt.header,
		},
	}
	route, err := newTorrentRoute(hook, RouteEnv{TorrentSender: sender, Logger: zap.New(core)})
	if err != nil {
		t.Fatalf("newTorrentRoute() error = %v", err)
	}
	if got := logs.FilterMessage("Webhook has no token configured; requests are unauthenticated").Len(); got != tt.wantWarning {
		t.Errorf("warnings = %d, want %d", got, tt.wantWarning)
	}

	req := httptest.NewRequest(http.MethodPost, "/webhook/qbittorrent", strings.NewReader(`{"torrent_name":"Debian ISO","save_path":"/d"}`))
	if tt.reqHeader != "" {
		req.Header.Set(tt.reqHeader, tt.reqToken)
	}
	w := httptest.NewRecorder()
	route.Handler.ServeHTTP(w, req)

	if w.Code != tt.wantCode {
		t.Errorf("status = %d, want %d", w.Code, tt.wantCode)
	}
	if sender.templates != tt.wantSent {
		t.Errorf("sent = %d, want %d", sender.templates, tt.wantSent)
	}
}
