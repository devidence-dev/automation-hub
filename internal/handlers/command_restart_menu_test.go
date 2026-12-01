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

type menuPagesCase struct {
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
}

func TestMenuPages(t *testing.T) {
	// 39 allowlisted deployments across two namespaces + 2 non-allowlisted deployments.
	thirtyNine := append(makeDeployments("internal-apps", 29), makeDeployments("infrastructure", 10)...)
	withHidden := append(append([]kube.Deployment(nil), thirtyNine...),
		kube.Deployment{Namespace: "monitoring", Name: "grafana"},
		kube.Deployment{Namespace: "kube-system", Name: "coredns"},
	)

	tests := []menuPagesCase{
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
			runMenuPagesCase(t, tt)
		})
	}
}

func runMenuPagesCase(t *testing.T, tt menuPagesCase) {
	lister := &fakeDeploymentLister{items: tt.items, err: tt.listErr}
	inline := &fakeInlineMessenger{}
	menu := newDeploymentMenuCommand(BotHandlerDeps{
		DeploymentLister:  lister,
		InlineClient:      inline,
		AllowedNamespaces: tt.allowedNS,
		Logger:            zap.NewNop(),
	}, config.DeploymentMenuConfig{
		Command:        "restart",
		AllowedChatIDs: []string{"123456789"},
		PageSize:       tt.pageSize,
		ConfirmTimeout: 2 * time.Minute,
	})

	menu.Run(context.Background(), "123456789")

	if len(inline.sent) != 1 {
		t.Fatalf("sent count = %d, want 1", len(inline.sent))
	}
	first := inline.sent[0]
	if tt.wantEmptyText != "" {
		assertReplyWithoutKeyboard(t, "empty", first, tt.wantEmptyText)
		return
	}
	if tt.wantFailText != "" {
		assertReplyWithoutKeyboard(t, "fail", first, tt.wantFailText)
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
		rows, text := menuPageContent(t, menu, inline, first, p)

		assertCallbackDataBounds(t, rows)
		wantIndicator := fmt.Sprintf("Page %d of %d", p, totalPages)
		if !strings.Contains(text, wantIndicator) {
			t.Errorf("page %d text = %q, want %q", p, text, wantIndicator)
		}

		depRows, navRow := splitPageRows(rows, totalPages)
		seenLabels = append(seenLabels, assertPageDeployments(t, p, depRows, tt.wantPageCounts[p-1])...)
		assertPageNav(t, tt, p, totalPages, navRow)
	}

	// Verify sorted order by namespace then name across all pages.
	assertSortedLabels(t, seenLabels)
}

func assertReplyWithoutKeyboard(t *testing.T, kind string, got sentInline, want string) {
	t.Helper()
	if got.text != want || len(got.rows) != 0 {
		t.Errorf("%s reply = (%q, %d rows), want (%q, 0 rows)", kind, got.text, len(got.rows), want)
	}
}

// menuPageContent returns the keyboard and text for page p: page 1 comes from the
// initial send, later pages from the p|<n> callback edit.
func menuPageContent(t *testing.T, menu *deploymentMenuCommand, inline *fakeInlineMessenger, first sentInline, p int) ([][]telegram.CallbackButton, string) {
	t.Helper()
	if p == 1 {
		return first.rows, first.text
	}
	before := len(inline.edits)
	menu.HandleCallback(context.Background(), callbackQuery(fmt.Sprintf("cb-%d", p), 123456789, 10, fmt.Sprintf("p|%d", p)))
	if len(inline.edits) != before+1 {
		t.Fatalf("page %d edit count = %d, want %d", p, len(inline.edits), before+1)
	}
	edit := inline.edits[len(inline.edits)-1]
	return edit.rows, edit.text
}

// splitPageRows separates the deployment rows from the trailing navigation row.
func splitPageRows(rows [][]telegram.CallbackButton, totalPages int) ([][]telegram.CallbackButton, []telegram.CallbackButton) {
	if totalPages <= 1 {
		return rows, nil
	}
	return rows[:len(rows)-1], rows[len(rows)-1]
}

// assertPageDeployments checks the deployment buttons on one page and returns their labels.
func assertPageDeployments(t *testing.T, p int, depRows [][]telegram.CallbackButton, wantCount int) []string {
	t.Helper()
	if len(depRows) != wantCount {
		t.Errorf("page %d deployment buttons = %d, want %d", p, len(depRows), wantCount)
	}
	var labels []string
	for _, r := range depRows {
		if len(r) != 1 {
			t.Errorf("page %d deployment row has %d buttons, want 1", p, len(r))
		}
		if strings.Contains(r[0].Text, "grafana") || strings.Contains(r[0].Text, "coredns") {
			t.Errorf("non-allowlisted deployment %q appeared on page %d", r[0].Text, p)
		}
		labels = append(labels, r[0].Text)
	}
	return labels
}

func assertPageNav(t *testing.T, tt menuPagesCase, p, totalPages int, navRow []telegram.CallbackButton) {
	t.Helper()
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

func assertSortedLabels(t *testing.T, labels []string) {
	t.Helper()
	for i := 1; i < len(labels); i++ {
		if labels[i-1] > labels[i] {
			t.Errorf("deployments not sorted: %q before %q", labels[i-1], labels[i])
		}
	}
}

// callbackFixture holds the fakes and the menu shared by the TestMenuCallbacks cases.
type callbackFixture struct {
	now       time.Time
	lister    *fakeDeploymentLister
	inline    *fakeInlineMessenger
	restarter *recordingRestarter
	messenger *fakeMessenger
	menu      *deploymentMenuCommand
}

func callbackMenuItems() []kube.Deployment {
	return append(
		[]kube.Deployment{{Namespace: "infrastructure", Name: "github-runner"}},
		makeDeployments("internal-apps", 38)...,
	)
}

func newCallbackFixture(allowedChats []string, logger *zap.Logger) *callbackFixture {
	f := &callbackFixture{
		now:       time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		lister:    &fakeDeploymentLister{items: callbackMenuItems()},
		inline:    &fakeInlineMessenger{},
		restarter: &recordingRestarter{},
		messenger: &fakeMessenger{},
	}
	f.menu = newDeploymentMenuCommand(BotHandlerDeps{
		KubeClient:        f.restarter,
		DeploymentLister:  f.lister,
		TelegramClient:    f.messenger,
		InlineClient:      f.inline,
		AllowedNamespaces: []string{"infrastructure", "internal-apps"},
		RestartReady:      config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
		Logger:            logger,
	}, config.DeploymentMenuConfig{
		Command:        "restart",
		AllowedChatIDs: allowedChats,
		PageSize:       8,
		ConfirmTimeout: 2 * time.Minute,
	})
	f.menu.now = func() time.Time { return f.now }
	return f
}

// assertConfirmShown checks the confirmation edit after a select tap, before any Yes.
func assertConfirmShown(t *testing.T, f *callbackFixture) {
	t.Helper()
	if len(f.inline.edits) != 1 {
		t.Fatalf("edits = %d, want 1", len(f.inline.edits))
	}
	if !strings.Contains(f.inline.edits[0].text, "infrastructure/github-runner") {
		t.Errorf("confirm text = %q, want infrastructure/github-runner", f.inline.edits[0].text)
	}
	if len(f.inline.edits[0].rows) != 1 || len(f.inline.edits[0].rows[0]) != 2 {
		t.Fatalf("confirm buttons = %#v, want 1 row with Yes and Cancel", f.inline.edits[0].rows)
	}
	if atomic.LoadInt32(&f.restarter.rolloutCnt) != 0 || f.restarter.restartedDp != "" {
		t.Fatalf("restart must not run before Yes")
	}
	if len(f.inline.answers) != 1 || f.inline.answers[0].id != "cb-s" {
		t.Fatalf("answers = %#v, want 1 answer for cb-s", f.inline.answers)
	}
}

func TestMenuCallbacks(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "select shows confirmation without restarting, then Yes restarts via shared runner",
			run:  testCallbackSelectThenYes,
		},
		{
			name: "Yes API error replies restart_failed and starts no readiness wait",
			run:  testCallbackYesAPIError,
		},
		{
			name: "Cancel edits message to menu.cancelled with no buttons and no restart",
			run:  testCallbackCancel,
		},
		{
			name: "forged deployment name in s| callback is rejected as unknown",
			run:  testCallbackForgedName,
		},
		{
			name: "index 57 of 39 is answered with menu.expired and performs no edit or restart",
			run:  testCallbackIndexOutOfRange,
		},
		{
			name: "Yes after expiry is answered with menu.expired and performs no restart",
			run:  testCallbackYesAfterExpiry,
		},
		{
			name: "Yes twice restarts once and answers second tap with menu.expired",
			run:  testCallbackYesTwice,
		},
		{
			name: "cross-chat Yes is rejected as menu.unauthorized with no restart",
			run:  testCallbackCrossChatYes,
		},
		{
			name: "unauthorized page tap answers menu.unauthorized, logs warning with chat_id, and does not edit",
			run:  testCallbackUnauthorizedPage,
		},
		{
			name: "empty allowed_chat_ids denies every chat",
			run:  testCallbackEmptyAllowedChats,
		},
		{
			name: "list error during page tap logs error and answers menu.failed",
			run:  testCallbackListError,
		},
		{
			name: "message is not modified edit error is logged at debug and ignored",
			run:  testCallbackMessageUnchanged,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t)
		})
	}
}

func testCallbackSelectThenYes(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	// Index 0 in sorted order is infrastructure/github-runner.
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	assertConfirmShown(t, f)

	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

	gotMsgs := waitForMessageCount(t, f.messenger, 2, time.Second)
	if !strings.Contains(gotMsgs[0], "🔄 Deployment *github-runner* restart triggered") {
		t.Errorf("first msg = %q, want restart_triggered", gotMsgs[0])
	}
	if !strings.Contains(gotMsgs[1], "✅ Deployment *github-runner* is up and running again.") {
		t.Errorf("second msg = %q, want restart_ready", gotMsgs[1])
	}
	if len(f.inline.edits) != 2 || len(f.inline.edits[1].rows) != 0 {
		t.Errorf("confirm edit after Yes = %#v, want buttons cleared", f.inline.edits)
	}
	if len(f.inline.answers) != 2 {
		t.Errorf("answers = %d, want 2", len(f.inline.answers))
	}
}

func testCallbackYesAPIError(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())
	f.restarter.restartErr = errors.New("status 403")

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

	gotMsgs := f.messenger.snapshot()
	if len(gotMsgs) != 1 || !strings.Contains(gotMsgs[0], "Failed to restart the deployment") {
		t.Errorf("messages = %#v, want restart_failed", gotMsgs)
	}
	if atomic.LoadInt32(&f.restarter.rolloutCnt) != 0 {
		t.Errorf("rollout wait started on 403 error")
	}
}

func testCallbackCancel(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	cancelData := f.inline.edits[0].rows[0][1].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-n", 123456789, 42, cancelData))

	if len(f.inline.edits) != 2 || f.inline.edits[1].text != "❎ Restart cancelled." || len(f.inline.edits[1].rows) != 0 {
		t.Errorf("cancel edit = %#v, want menu.cancelled with no buttons", f.inline.edits)
	}
	if f.restarter.restartedDp != "" {
		t.Errorf("restart ran on cancel: %q", f.restarter.restartedDp)
	}
}

func testCallbackForgedName(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-forged", 123456789, 42, "s|kube-system/coredns"))

	if len(f.inline.edits) != 0 {
		t.Errorf("edits = %d, want 0", len(f.inline.edits))
	}
	if len(f.inline.answers) != 1 || f.inline.answers[0].text != "❓ Unknown command." {
		t.Errorf("answers = %#v, want unknown command", f.inline.answers)
	}
	if f.lister.calls != 0 || f.restarter.restartedDp != "" {
		t.Errorf("forged callback triggered list (%d) or restart (%q)", f.lister.calls, f.restarter.restartedDp)
	}
}

func testCallbackIndexOutOfRange(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-oob", 123456789, 42, "s|57"))

	if len(f.inline.edits) != 0 {
		t.Errorf("edits = %d, want 0", len(f.inline.edits))
	}
	if len(f.inline.answers) != 1 || !strings.Contains(f.inline.answers[0].text, "expired") {
		t.Errorf("answers = %#v, want menu.expired", f.inline.answers)
	}
	if f.restarter.restartedDp != "" {
		t.Errorf("restart ran on out-of-range index")
	}
}

func testCallbackYesAfterExpiry(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.now = f.now.Add(3 * time.Minute)
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

	if len(f.inline.edits) != 1 {
		t.Errorf("edits = %d, want 1 (no edit on expired Yes)", len(f.inline.edits))
	}
	if len(f.inline.answers) != 2 || !strings.Contains(f.inline.answers[1].text, "expired") {
		t.Errorf("answers = %#v, want second answer menu.expired", f.inline.answers)
	}
	if f.restarter.restartedDp != "" {
		t.Errorf("restart ran on expired Yes")
	}
}

func testCallbackYesTwice(t *testing.T) {
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y1", 123456789, 42, yesData))
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y2", 123456789, 42, yesData))

	waitForMessageCount(t, f.messenger, 2, time.Second)
	if atomic.LoadInt32(&f.restarter.rolloutCnt) != 1 {
		t.Errorf("rollout calls = %d, want 1", atomic.LoadInt32(&f.restarter.rolloutCnt))
	}
	if len(f.inline.answers) != 3 || !strings.Contains(f.inline.answers[2].text, "expired") {
		t.Errorf("answers = %#v, want third answer menu.expired", f.inline.answers)
	}
}

func testCallbackCrossChatYes(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	// Both chats are in allowed_chat_ids to exercise pendingStore chat binding specifically.
	f := newCallbackFixture([]string{"123456789", "555000111"}, zap.New(core))

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y-other", 555000111, 42, yesData))

	if f.restarter.restartedDp != "" {
		t.Errorf("cross-chat Yes restarted %q", f.restarter.restartedDp)
	}
	if len(f.inline.answers) != 2 || f.inline.answers[1].text != "🚫 You are not authorized to run this command." {
		t.Errorf("answers = %#v, want menu.unauthorized", f.inline.answers)
	}
	if logs.FilterMessage("Cross-chat restart confirmation attempt").Len() != 1 {
		t.Errorf("expected warning log for cross-chat confirmation attempt")
	}
}

func testCallbackUnauthorizedPage(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	f := newCallbackFixture([]string{"123456789"}, zap.New(core))

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-unauth", 555000111, 42, "p|2"))

	if len(f.inline.edits) != 0 || f.lister.calls != 0 {
		t.Errorf("unauthorized tap edited (%d) or listed (%d)", len(f.inline.edits), f.lister.calls)
	}
	if len(f.inline.answers) != 1 || f.inline.answers[0].text != "🚫 You are not authorized to run this command." {
		t.Errorf("answers = %#v, want menu.unauthorized", f.inline.answers)
	}
	warned := logs.FilterMessage("Unauthorized Telegram menu callback attempt").All()
	if len(warned) != 1 || warned[0].ContextMap()["chat_id"] != "555000111" {
		t.Errorf("warning logs = %v, want one with chat_id=555000111", warned)
	}
}

func testCallbackEmptyAllowedChats(t *testing.T) {
	f := newCallbackFixture(nil, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-empty", 123456789, 42, "p|1"))

	if len(f.inline.edits) != 0 {
		t.Errorf("edits = %d, want 0", len(f.inline.edits))
	}
	if len(f.inline.answers) != 1 || f.inline.answers[0].text != "🚫 You are not authorized to run this command." {
		t.Errorf("answers = %#v, want menu.unauthorized", f.inline.answers)
	}
}

func testCallbackListError(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	f := newCallbackFixture([]string{"123456789"}, zap.New(core))
	f.lister.err = errors.New("status 500")

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-err", 123456789, 42, "p|2"))

	if len(f.inline.edits) != 0 {
		t.Errorf("edits = %d, want 0", len(f.inline.edits))
	}
	if len(f.inline.answers) != 1 || f.inline.answers[0].text != "❌ Failed to load Deployments. Check the hub logs or try again later." {
		t.Errorf("answers = %#v, want menu.failed", f.inline.answers)
	}
	if logs.FilterMessage("Failed to list deployments for menu").Len() != 1 {
		t.Errorf("expected error log for failed list")
	}
}

func testCallbackMessageUnchanged(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	f := newCallbackFixture([]string{"123456789"}, zap.New(core))
	f.inline.editErr = errors.New("Bad Request: message is not modified")

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-same", 123456789, 42, "p|1"))

	if logs.FilterLevelExact(zap.ErrorLevel).Len() != 0 {
		t.Errorf("unexpected error logs: %v", logs.FilterLevelExact(zap.ErrorLevel).All())
	}
	if logs.FilterMessage("Menu message unchanged").Len() != 1 {
		t.Errorf("expected debug log for unchanged message")
	}
	if len(f.inline.answers) != 1 {
		t.Errorf("answers = %d, want 1", len(f.inline.answers))
	}
}
