package handlers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/config"
	"automation-hub/internal/services/kube"
	"automation-hub/internal/services/telegram"
)

type fakeDeploymentLister struct {
	mu    sync.Mutex
	items []kube.Deployment
	err   error
	calls int
}

func (f *fakeDeploymentLister) ListDeployments(_ context.Context) ([]kube.Deployment, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, "", f.err
	}
	return append([]kube.Deployment(nil), f.items...), "rv-1", nil
}

type sentInline struct {
	chatID string
	text   string
	rows   [][]telegram.CallbackButton
}

type editedInline struct {
	chatID    string
	messageID int
	text      string
	rows      [][]telegram.CallbackButton
}

type answeredCallback struct {
	id   string
	text string
}

type fakeInlineMessenger struct {
	mu        sync.Mutex
	sent      []sentInline
	edits     []editedInline
	answers   []answeredCallback
	sendErr   error
	editErr   error
	answerErr error
}

func (f *fakeInlineMessenger) SendInlineKeyboard(chatID, text string, rows [][]telegram.CallbackButton) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentInline{chatID: chatID, text: text, rows: rows})
	return f.sendErr
}

func (f *fakeInlineMessenger) EditInlineKeyboard(chatID string, messageID int, text string, rows [][]telegram.CallbackButton) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, editedInline{chatID: chatID, messageID: messageID, text: text, rows: rows})
	return f.editErr
}

func (f *fakeInlineMessenger) AnswerCallback(callbackID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, answeredCallback{id: callbackID, text: text})
	return f.answerErr
}

func makeDeployments(ns string, count int) []kube.Deployment {
	items := make([]kube.Deployment, count)
	for i := range count {
		items[i] = kube.Deployment{
			Namespace: ns,
			Name:      fmt.Sprintf("app-%02d", i+1),
		}
	}
	return items
}

func callbackQuery(id string, chatID int64, messageID int, data string) *tgbotapi.CallbackQuery {
	return &tgbotapi.CallbackQuery{
		ID:   id,
		From: &tgbotapi.User{UserName: "tester"},
		Message: &tgbotapi.Message{
			MessageID: messageID,
			Chat:      &tgbotapi.Chat{ID: chatID},
		},
		Data: data,
	}
}

func assertCallbackDataBounds(t *testing.T, rows [][]telegram.CallbackButton) {
	t.Helper()
	for _, row := range rows {
		for _, b := range row {
			if len(b.Data) > telegram.MaxCallbackDataBytes {
				t.Errorf("button %q callback data %q is %d bytes, max %d", b.Text, b.Data, len(b.Data), telegram.MaxCallbackDataBytes)
			}
			if strings.Contains(b.Data, "app-") || strings.Contains(b.Data, "github-runner") {
				t.Errorf("button %q callback data %q leaks deployment name", b.Text, b.Data)
			}
		}
	}
}

func TestMenuPages(t *testing.T) {
	// 39 allowlisted deployments across two namespaces + 2 non-allowlisted deployments.
	thirtyNine := append(makeDeployments("internal-apps", 29), makeDeployments("infrastructure", 10)...)
	withHidden := append(append([]kube.Deployment(nil), thirtyNine...),
		kube.Deployment{Namespace: "monitoring", Name: "grafana"},
		kube.Deployment{Namespace: "kube-system", Name: "coredns"},
	)

	tests := []struct {
		name           string
		items          []kube.Deployment
		allowedNS      []string
		pageSize       int
		listErr        error
		wantPageCounts []int
		wantFirstNav   []string
		wantLastNav    []string
		wantEmptyText  string
		wantFailText   string
	}{
		{
			name:           "39 allowlisted items at page size 8 produce 5 pages 8,8,8,8,7 and hide non-allowlisted",
			items:          withHidden,
			allowedNS:      []string{"internal-apps", "infrastructure"},
			pageSize:       8,
			wantPageCounts: []int{8, 8, 8, 8, 7},
			wantFirstNav:   []string{"p|2"},
			wantLastNav:    []string{"p|4"},
		},
		{
			name:           "custom page size 5",
			items:          makeDeployments("internal-apps", 12),
			allowedNS:      []string{"internal-apps"},
			pageSize:       5,
			wantPageCounts: []int{5, 5, 2},
			wantFirstNav:   []string{"p|2"},
			wantLastNav:    []string{"p|2"},
		},
		{
			name:           "single page has no navigation row",
			items:          makeDeployments("internal-apps", 3),
			allowedNS:      []string{"internal-apps"},
			pageSize:       8,
			wantPageCounts: []int{3},
		},
		{
			name:          "empty list sends menu.empty with no keyboard",
			items:         []kube.Deployment{{Namespace: "monitoring", Name: "grafana"}},
			allowedNS:     []string{"internal-apps"},
			pageSize:      8,
			wantEmptyText: "ℹ️ No Deployments found in the allowed namespaces.",
		},
		{
			name:         "list error sends menu.failed with no keyboard",
			allowedNS:    []string{"internal-apps"},
			pageSize:     8,
			listErr:      errors.New("status 500"),
			wantFailText: "❌ Failed to load Deployments. Check the hub logs or try again later.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lister := &fakeDeploymentLister{items: tt.items, err: tt.listErr}
			inline := &fakeInlineMessenger{}
			cfg := config.DeploymentMenuConfig{
				Command:        "restart",
				AllowedChatIDs: []string{"123456789"},
				PageSize:       tt.pageSize,
				ConfirmTimeout: 2 * time.Minute,
			}
			menu := newDeploymentMenuCommand(BotHandlerDeps{
				DeploymentLister:  lister,
				InlineClient:      inline,
				AllowedNamespaces: tt.allowedNS,
				Logger:            zap.NewNop(),
			}, cfg)

			menu.Run(context.Background(), "123456789")

			if len(inline.sent) != 1 {
				t.Fatalf("sent count = %d, want 1", len(inline.sent))
			}
			first := inline.sent[0]
			if tt.wantEmptyText != "" {
				if first.text != tt.wantEmptyText || len(first.rows) != 0 {
					t.Errorf("empty reply = (%q, %d rows), want (%q, 0 rows)", first.text, len(first.rows), tt.wantEmptyText)
				}
				return
			}
			if tt.wantFailText != "" {
				if first.text != tt.wantFailText || len(first.rows) != 0 {
					t.Errorf("fail reply = (%q, %d rows), want (%q, 0 rows)", first.text, len(first.rows), tt.wantFailText)
				}
				return
			}

			totalPages := len(tt.wantPageCounts)
			wantPage1Indicator := fmt.Sprintf("Page 1 of %d", totalPages)
			if !strings.Contains(first.text, wantPage1Indicator) {
				t.Errorf("page 1 text = %q, want it to contain %q", first.text, wantPage1Indicator)
			}

			// Verify every page through Run (page 1) and p|<n> callbacks (pages 2..N).
			var seenLabels []string
			for p := 1; p <= totalPages; p++ {
				var rows [][]telegram.CallbackButton
				var text string
				if p == 1 {
					rows = first.rows
					text = first.text
				} else {
					before := len(inline.edits)
					menu.HandleCallback(context.Background(), callbackQuery(fmt.Sprintf("cb-%d", p), 123456789, 10, fmt.Sprintf("p|%d", p)))
					if len(inline.edits) != before+1 {
						t.Fatalf("page %d edit count = %d, want %d", p, len(inline.edits), before+1)
					}
					edit := inline.edits[len(inline.edits)-1]
					rows = edit.rows
					text = edit.text
				}

				assertCallbackDataBounds(t, rows)
				wantIndicator := fmt.Sprintf("Page %d of %d", p, totalPages)
				if !strings.Contains(text, wantIndicator) {
					t.Errorf("page %d text = %q, want %q", p, text, wantIndicator)
				}

				depRows := rows
				var navRow []telegram.CallbackButton
				if totalPages > 1 {
					navRow = rows[len(rows)-1]
					depRows = rows[:len(rows)-1]
				}
				if len(depRows) != tt.wantPageCounts[p-1] {
					t.Errorf("page %d deployment buttons = %d, want %d", p, len(depRows), tt.wantPageCounts[p-1])
				}
				for _, r := range depRows {
					if len(r) != 1 {
						t.Errorf("page %d deployment row has %d buttons, want 1", p, len(r))
					}
					if strings.Contains(r[0].Text, "grafana") || strings.Contains(r[0].Text, "coredns") {
						t.Errorf("non-allowlisted deployment %q appeared on page %d", r[0].Text, p)
					}
					seenLabels = append(seenLabels, r[0].Text)
				}

				var gotNav []string
				for _, b := range navRow {
					gotNav = append(gotNav, b.Data)
				}
				if p == 1 && strings.Join(gotNav, ",") != strings.Join(tt.wantFirstNav, ",") {
					t.Errorf("page 1 nav = %v, want %v", gotNav, tt.wantFirstNav)
				}
				if p == totalPages && totalPages > 1 && strings.Join(gotNav, ",") != strings.Join(tt.wantLastNav, ",") {
					t.Errorf("last page nav = %v, want %v", gotNav, tt.wantLastNav)
				}
				if p > 1 && p < totalPages {
					wantMid := []string{fmt.Sprintf("p|%d", p-1), fmt.Sprintf("p|%d", p+1)}
					if strings.Join(gotNav, ",") != strings.Join(wantMid, ",") {
						t.Errorf("page %d nav = %v, want %v", p, gotNav, wantMid)
					}
				}
			}

			// Verify sorted order by namespace then name across all pages.
			for i := 1; i < len(seenLabels); i++ {
				if seenLabels[i-1] > seenLabels[i] {
					t.Errorf("deployments not sorted: %q before %q", seenLabels[i-1], seenLabels[i])
				}
			}
		})
	}
}

func TestMenuCallbacks(t *testing.T) {
	items := append(
		[]kube.Deployment{{Namespace: "infrastructure", Name: "github-runner"}},
		makeDeployments("internal-apps", 38)...,
	)

	newMenu := func(allowedChats []string, lister *fakeDeploymentLister, inline *fakeInlineMessenger, restarter *recordingRestarter, messenger *fakeMessenger, logger *zap.Logger, clock *time.Time) *deploymentMenuCommand {
		menu := newDeploymentMenuCommand(BotHandlerDeps{
			KubeClient:        restarter,
			DeploymentLister:  lister,
			TelegramClient:    messenger,
			InlineClient:      inline,
			AllowedNamespaces: []string{"infrastructure", "internal-apps"},
			RestartReady:      config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			Logger:            logger,
		}, config.DeploymentMenuConfig{
			Command:        "restart",
			AllowedChatIDs: allowedChats,
			PageSize:       8,
			ConfirmTimeout: 2 * time.Minute,
		})
		menu.now = func() time.Time { return *clock }
		return menu
	}

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "select shows confirmation without restarting, then Yes restarts via shared runner",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				messenger := &fakeMessenger{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, messenger, zap.NewNop(), &now)

				// Index 0 in sorted order is infrastructure/github-runner.
				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))

				if len(inline.edits) != 1 {
					t.Fatalf("edits = %d, want 1", len(inline.edits))
				}
				if !strings.Contains(inline.edits[0].text, "infrastructure/github-runner") {
					t.Errorf("confirm text = %q, want infrastructure/github-runner", inline.edits[0].text)
				}
				if len(inline.edits[0].rows) != 1 || len(inline.edits[0].rows[0]) != 2 {
					t.Fatalf("confirm buttons = %#v, want 1 row with Yes and Cancel", inline.edits[0].rows)
				}
				if atomic.LoadInt32(&restarter.rolloutCnt) != 0 || restarter.restartedDp != "" {
					t.Fatalf("restart must not run before Yes")
				}
				if len(inline.answers) != 1 || inline.answers[0].id != "cb-s" {
					t.Fatalf("answers = %#v, want 1 answer for cb-s", inline.answers)
				}

				yesData := inline.edits[0].rows[0][0].Data
				menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

				gotMsgs := waitForMessageCount(t, messenger, 2, time.Second)
				if !strings.Contains(gotMsgs[0], "🔄 Deployment *github-runner* restart triggered") {
					t.Errorf("first msg = %q, want restart_triggered", gotMsgs[0])
				}
				if !strings.Contains(gotMsgs[1], "✅ Deployment *github-runner* is up and running again.") {
					t.Errorf("second msg = %q, want restart_ready", gotMsgs[1])
				}
				if len(inline.edits) != 2 || len(inline.edits[1].rows) != 0 {
					t.Errorf("confirm edit after Yes = %#v, want buttons cleared", inline.edits)
				}
				if len(inline.answers) != 2 {
					t.Errorf("answers = %d, want 2", len(inline.answers))
				}
			},
		},
		{
			name: "Yes API error replies restart_failed and starts no readiness wait",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{restartErr: errors.New("status 403")}
				messenger := &fakeMessenger{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, messenger, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
				yesData := inline.edits[0].rows[0][0].Data
				menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

				gotMsgs := messenger.snapshot()
				if len(gotMsgs) != 1 || !strings.Contains(gotMsgs[0], "Failed to restart the deployment") {
					t.Errorf("messages = %#v, want restart_failed", gotMsgs)
				}
				if atomic.LoadInt32(&restarter.rolloutCnt) != 0 {
					t.Errorf("rollout wait started on 403 error")
				}
			},
		},
		{
			name: "Cancel edits message to menu.cancelled with no buttons and no restart",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				messenger := &fakeMessenger{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, messenger, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
				cancelData := inline.edits[0].rows[0][1].Data
				menu.HandleCallback(context.Background(), callbackQuery("cb-n", 123456789, 42, cancelData))

				if len(inline.edits) != 2 || inline.edits[1].text != "❎ Restart cancelled." || len(inline.edits[1].rows) != 0 {
					t.Errorf("cancel edit = %#v, want menu.cancelled with no buttons", inline.edits)
				}
				if restarter.restartedDp != "" {
					t.Errorf("restart ran on cancel: %q", restarter.restartedDp)
				}
			},
		},
		{
			name: "forged deployment name in s| callback is rejected as unknown",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, &fakeMessenger{}, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-forged", 123456789, 42, "s|kube-system/coredns"))

				if len(inline.edits) != 0 {
					t.Errorf("edits = %d, want 0", len(inline.edits))
				}
				if len(inline.answers) != 1 || inline.answers[0].text != "❓ Unknown command." {
					t.Errorf("answers = %#v, want unknown command", inline.answers)
				}
				if lister.calls != 0 || restarter.restartedDp != "" {
					t.Errorf("forged callback triggered list (%d) or restart (%q)", lister.calls, restarter.restartedDp)
				}
			},
		},
		{
			name: "index 57 of 39 is answered with menu.expired and performs no edit or restart",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, &fakeMessenger{}, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-oob", 123456789, 42, "s|57"))

				if len(inline.edits) != 0 {
					t.Errorf("edits = %d, want 0", len(inline.edits))
				}
				if len(inline.answers) != 1 || !strings.Contains(inline.answers[0].text, "expired") {
					t.Errorf("answers = %#v, want menu.expired", inline.answers)
				}
				if restarter.restartedDp != "" {
					t.Errorf("restart ran on out-of-range index")
				}
			},
		},
		{
			name: "Yes after expiry is answered with menu.expired and performs no restart",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, &fakeMessenger{}, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
				yesData := inline.edits[0].rows[0][0].Data
				now = now.Add(3 * time.Minute)
				menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

				if len(inline.edits) != 1 {
					t.Errorf("edits = %d, want 1 (no edit on expired Yes)", len(inline.edits))
				}
				if len(inline.answers) != 2 || !strings.Contains(inline.answers[1].text, "expired") {
					t.Errorf("answers = %#v, want second answer menu.expired", inline.answers)
				}
				if restarter.restartedDp != "" {
					t.Errorf("restart ran on expired Yes")
				}
			},
		},
		{
			name: "Yes twice restarts once and answers second tap with menu.expired",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				messenger := &fakeMessenger{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, messenger, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
				yesData := inline.edits[0].rows[0][0].Data
				menu.HandleCallback(context.Background(), callbackQuery("cb-y1", 123456789, 42, yesData))
				menu.HandleCallback(context.Background(), callbackQuery("cb-y2", 123456789, 42, yesData))

				waitForMessageCount(t, messenger, 2, time.Second)
				if atomic.LoadInt32(&restarter.rolloutCnt) != 1 {
					t.Errorf("rollout calls = %d, want 1", atomic.LoadInt32(&restarter.rolloutCnt))
				}
				if len(inline.answers) != 3 || !strings.Contains(inline.answers[2].text, "expired") {
					t.Errorf("answers = %#v, want third answer menu.expired", inline.answers)
				}
			},
		},
		{
			name: "cross-chat Yes is rejected as menu.unauthorized with no restart",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				core, logs := observer.New(zap.WarnLevel)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				// Both chats are in allowed_chat_ids to exercise pendingStore chat binding specifically.
				menu := newMenu([]string{"123456789", "555000111"}, lister, inline, restarter, &fakeMessenger{}, zap.New(core), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
				yesData := inline.edits[0].rows[0][0].Data
				menu.HandleCallback(context.Background(), callbackQuery("cb-y-other", 555000111, 42, yesData))

				if restarter.restartedDp != "" {
					t.Errorf("cross-chat Yes restarted %q", restarter.restartedDp)
				}
				if len(inline.answers) != 2 || inline.answers[1].text != "🚫 You are not authorized to run this command." {
					t.Errorf("answers = %#v, want menu.unauthorized", inline.answers)
				}
				if logs.FilterMessage("Cross-chat restart confirmation attempt").Len() != 1 {
					t.Errorf("expected warning log for cross-chat confirmation attempt")
				}
			},
		},
		{
			name: "unauthorized page tap answers menu.unauthorized, logs warning with chat_id, and does not edit",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				core, logs := observer.New(zap.WarnLevel)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				restarter := &recordingRestarter{}
				menu := newMenu([]string{"123456789"}, lister, inline, restarter, &fakeMessenger{}, zap.New(core), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-unauth", 555000111, 42, "p|2"))

				if len(inline.edits) != 0 || lister.calls != 0 {
					t.Errorf("unauthorized tap edited (%d) or listed (%d)", len(inline.edits), lister.calls)
				}
				if len(inline.answers) != 1 || inline.answers[0].text != "🚫 You are not authorized to run this command." {
					t.Errorf("answers = %#v, want menu.unauthorized", inline.answers)
				}
				warned := logs.FilterMessage("Unauthorized Telegram menu callback attempt").All()
				if len(warned) != 1 || warned[0].ContextMap()["chat_id"] != "555000111" {
					t.Errorf("warning logs = %v, want one with chat_id=555000111", warned)
				}
			},
		},
		{
			name: "empty allowed_chat_ids denies every chat",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{}
				menu := newMenu(nil, lister, inline, &recordingRestarter{}, &fakeMessenger{}, zap.NewNop(), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-empty", 123456789, 42, "p|1"))

				if len(inline.edits) != 0 {
					t.Errorf("edits = %d, want 0", len(inline.edits))
				}
				if len(inline.answers) != 1 || inline.answers[0].text != "🚫 You are not authorized to run this command." {
					t.Errorf("answers = %#v, want menu.unauthorized", inline.answers)
				}
			},
		},
		{
			name: "list error during page tap logs error and answers menu.failed",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				core, logs := observer.New(zap.ErrorLevel)
				lister := &fakeDeploymentLister{err: errors.New("status 500")}
				inline := &fakeInlineMessenger{}
				menu := newMenu([]string{"123456789"}, lister, inline, &recordingRestarter{}, &fakeMessenger{}, zap.New(core), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-err", 123456789, 42, "p|2"))

				if len(inline.edits) != 0 {
					t.Errorf("edits = %d, want 0", len(inline.edits))
				}
				if len(inline.answers) != 1 || inline.answers[0].text != "❌ Failed to load Deployments. Check the hub logs or try again later." {
					t.Errorf("answers = %#v, want menu.failed", inline.answers)
				}
				if logs.FilterMessage("Failed to list deployments for menu").Len() != 1 {
					t.Errorf("expected error log for failed list")
				}
			},
		},
		{
			name: "message is not modified edit error is logged at debug and ignored",
			run: func(t *testing.T) {
				now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
				core, logs := observer.New(zap.DebugLevel)
				lister := &fakeDeploymentLister{items: items}
				inline := &fakeInlineMessenger{editErr: errors.New("Bad Request: message is not modified")}
				menu := newMenu([]string{"123456789"}, lister, inline, &recordingRestarter{}, &fakeMessenger{}, zap.New(core), &now)

				menu.HandleCallback(context.Background(), callbackQuery("cb-same", 123456789, 42, "p|1"))

				if logs.FilterLevelExact(zap.ErrorLevel).Len() != 0 {
					t.Errorf("unexpected error logs: %v", logs.FilterLevelExact(zap.ErrorLevel).All())
				}
				if logs.FilterMessage("Menu message unchanged").Len() != 1 {
					t.Errorf("expected debug log for unchanged message")
				}
				if len(inline.answers) != 1 {
					t.Errorf("answers = %d, want 1", len(inline.answers))
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t)
		})
	}
}
