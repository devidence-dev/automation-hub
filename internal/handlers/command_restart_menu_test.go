package handlers

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
			Name:      fmt.Sprintf("app-%03d", i+1),
		}
	}
	return items
}

func callbackQuery(id string, chatID int64, messageID int, data string) *tgbotapi.CallbackQuery {
	return &tgbotapi.CallbackQuery{
		ID:   id,
		From: &tgbotapi.User{UserName: "px1"},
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

func assertReplyWithoutKeyboard(t *testing.T, kind string, got sentInline, want string) {
	t.Helper()
	if got.text != want || len(got.rows) != 0 {
		t.Errorf("%s reply = (%q, %d rows), want (%q, 0 rows)", kind, got.text, len(got.rows), want)
	}
}

func rowWidths(rows [][]telegram.CallbackButton) []int {
	widths := make([]int, len(rows))
	for i, r := range rows {
		widths[i] = len(r)
	}
	return widths
}

type namespacePickerCase struct {
	name          string
	items         []kube.Deployment
	allowedNS     []string
	columns       int
	pageSize      int
	listErr       error
	wantEmptyText string
	wantFailText  string
	wantPages     int
	wantRowWidths []int
	wantLabels    []string
	wantFirstNav  []string
	wantLastNav   []string
	forbidSubstr  []string
}

func TestNamespacePicker(t *testing.T) {
	fiveNS := append(makeDeployments("ns-a", 1), makeDeployments("ns-b", 2)...)
	fiveNS = append(fiveNS, makeDeployments("ns-c", 3)...)
	fiveNS = append(fiveNS, makeDeployments("ns-d", 4)...)
	fiveNS = append(fiveNS, makeDeployments("ns-e", 5)...)

	withHiddenAndEmpty := append(makeDeployments("internal-apps", 3), makeDeployments("infrastructure", 1)...)
	withHiddenAndEmpty = append(withHiddenAndEmpty, kube.Deployment{Namespace: "monitoring", Name: "grafana"})

	tests := []namespacePickerCase{
		{
			name:          "two columns with allowlisted counts hides empty and non-allowlisted namespaces",
			items:         withHiddenAndEmpty,
			allowedNS:     []string{"internal-apps", "infrastructure", "media"},
			columns:       2,
			pageSize:      20,
			wantPages:     1,
			wantRowWidths: []int{2, 1}, // [infrastructure (1), internal-apps (3)], [Cancel]
			wantLabels:    []string{"infrastructure (1)", "internal-apps (3)"},
			forbidSubstr:  []string{"media", "monitoring", "grafana"},
		},
		{
			name:          "2 columns with 5 namespaces give rows of 2, 2, 1 plus Cancel",
			items:         fiveNS,
			allowedNS:     []string{"ns-a", "ns-b", "ns-c", "ns-d", "ns-e"},
			columns:       2,
			pageSize:      20,
			wantPages:     1,
			wantRowWidths: []int{2, 2, 1, 1},
			wantLabels:    []string{"ns-a (1)", "ns-b (2)", "ns-c (3)", "ns-d (4)", "ns-e (5)"},
		},
		{
			name:          "paging at page_size 2 over 5 namespaces gives 3 pages with nav and Cancel",
			items:         fiveNS,
			allowedNS:     []string{"ns-a", "ns-b", "ns-c", "ns-d", "ns-e"},
			columns:       2,
			pageSize:      2,
			wantPages:     3,
			wantRowWidths: []int{2, 1, 1}, // 1 row of 2 ns, 1 nav row (Next), 1 Cancel row
			wantLabels:    []string{"ns-a (1)", "ns-b (2)"},
			wantFirstNav:  []string{"p|2"},
			wantLastNav:   []string{"p|2"},
		},
		{
			name:          "empty list gives menu.empty with no keyboard",
			items:         []kube.Deployment{{Namespace: "monitoring", Name: "grafana"}},
			allowedNS:     []string{"internal-apps"},
			columns:       2,
			pageSize:      20,
			wantEmptyText: "ℹ️ No Deployments found in the allowed namespaces.",
		},
		{
			name:         "list error gives menu.failed with no keyboard",
			allowedNS:    []string{"internal-apps"},
			columns:      2,
			pageSize:     20,
			listErr:      errors.New("status 500"),
			wantFailText: "❌ Failed to load Deployments. Check the hub logs or try again later.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNamespacePickerCase(t, tt)
		})
	}
}

func runNamespacePickerCase(t *testing.T, tt namespacePickerCase) {
	t.Helper()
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
		Columns:        tt.columns,
		PageSize:       tt.pageSize,
		ConfirmTimeout: 2 * time.Minute,
	})

	menu.Run(context.Background(), "123456789", "@px1")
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

	assertPickerPageOne(t, first, tt)
	if tt.wantPages > 1 {
		assertPickerOtherPages(t, menu, inline, tt)
	}
}

func assertPickerPageOne(t *testing.T, first sentInline, tt namespacePickerCase) {
	t.Helper()
	assertCallbackDataBounds(t, first.rows)
	if !strings.Contains(first.text, "Select a namespace") {
		t.Errorf("picker text = %q, want title", first.text)
	}
	if got := rowWidths(first.rows); !reflect.DeepEqual(got, tt.wantRowWidths) {
		t.Errorf("row widths = %v, want %v", got, tt.wantRowWidths)
	}
	lastRow := first.rows[len(first.rows)-1]
	if len(lastRow) != 1 || lastRow[0].Data != "c|" {
		t.Errorf("last row = %+v, want single Cancel (c|) button", lastRow)
	}
	assertPickerLabels(t, first.rows, tt)
}

func assertPickerLabels(t *testing.T, rows [][]telegram.CallbackButton, tt namespacePickerCase) {
	t.Helper()
	end := len(rows) - 1
	if tt.wantPages > 1 {
		end--
		assertPickerNavData(t, rows[end], tt.wantFirstNav)
	}
	var gotLabels []string
	for _, r := range rows[:end] {
		for _, b := range r {
			gotLabels = append(gotLabels, b.Text)
			assertNoForbiddenSubstr(t, b.Text, tt.forbidSubstr)
		}
	}
	if !reflect.DeepEqual(gotLabels, tt.wantLabels) {
		t.Errorf("picker labels = %v, want %v", gotLabels, tt.wantLabels)
	}
}

func assertPickerNavData(t *testing.T, navRow []telegram.CallbackButton, want []string) {
	t.Helper()
	var got []string
	for _, b := range navRow {
		got = append(got, b.Data)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("picker nav = %v, want %v", got, want)
	}
}

func assertNoForbiddenSubstr(t *testing.T, text string, forbidden []string) {
	t.Helper()
	for _, bad := range forbidden {
		if strings.Contains(text, bad) {
			t.Errorf("forbidden substring %q appeared in button %q", bad, text)
		}
	}
}

func assertPickerOtherPages(t *testing.T, menu *deploymentMenuCommand, inline *fakeInlineMessenger, tt namespacePickerCase) {
	t.Helper()
	for p := 2; p <= tt.wantPages; p++ {
		before := len(inline.edits)
		menu.HandleCallback(context.Background(), callbackQuery(fmt.Sprintf("cb-p-%d", p), 123456789, 10, fmt.Sprintf("p|%d", p)))
		if len(inline.edits) != before+1 {
			t.Fatalf("page %d edits = %d, want %d", p, len(inline.edits), before+1)
		}
		edit := inline.edits[len(inline.edits)-1]
		assertCallbackDataBounds(t, edit.rows)
		wantInd := fmt.Sprintf("Page %d of %d", p, tt.wantPages)
		if !strings.Contains(edit.text, wantInd) {
			t.Errorf("page %d text = %q, want %q", p, edit.text, wantInd)
		}
		if p == tt.wantPages {
			navRow := edit.rows[len(edit.rows)-2]
			var gotNav []string
			for _, b := range navRow {
				gotNav = append(gotNav, b.Data)
			}
			if !reflect.DeepEqual(gotNav, tt.wantLastNav) {
				t.Errorf("last page nav = %v, want %v", gotNav, tt.wantLastNav)
			}
		}
	}
}

type namespaceViewCase struct {
	name            string
	items           []kube.Deployment
	columns         int
	pageSize        int
	wantPageCounts  []int
	wantPage1Widths []int
}

func TestNamespaceView(t *testing.T) {
	three := []kube.Deployment{
		{Namespace: "internal-apps", Name: "it-tools"},
		{Namespace: "internal-apps", Name: "automation-hub"},
		{Namespace: "internal-apps", Name: "dependency-report"},
	}

	tests := []namespaceViewCase{
		{
			name:            "bare names in 2 columns with Back and Cancel row",
			items:           three,
			columns:         2,
			pageSize:        20,
			wantPageCounts:  []int{3},
			wantPage1Widths: []int{2, 1, 2}, // [2, 1] deps + [Back, Cancel]
		},
		{
			name:            "45 items at page_size 20 give pages of 20, 20 and 5",
			items:           makeDeployments("internal-apps", 45),
			columns:         2,
			pageSize:        20,
			wantPageCounts:  []int{20, 20, 5},
			wantPage1Widths: []int{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2},
		},
		{
			name:            "columns 1 lays out one button per row",
			items:           three,
			columns:         1,
			pageSize:        20,
			wantPageCounts:  []int{3},
			wantPage1Widths: []int{1, 1, 1, 2},
		},
		{
			name:            "columns 3 lays out three buttons per row",
			items:           makeDeployments("internal-apps", 5),
			columns:         3,
			pageSize:        20,
			wantPageCounts:  []int{5},
			wantPage1Widths: []int{3, 2, 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNamespaceViewCase(t, tt)
		})
	}
}

func runNamespaceViewCase(t *testing.T, tt namespaceViewCase) {
	t.Helper()
	lister := &fakeDeploymentLister{items: tt.items}
	inline := &fakeInlineMessenger{}
	menu := newDeploymentMenuCommand(BotHandlerDeps{
		DeploymentLister:  lister,
		InlineClient:      inline,
		AllowedNamespaces: []string{"internal-apps"},
		Logger:            zap.NewNop(),
	}, config.DeploymentMenuConfig{
		Command:        "restart",
		AllowedChatIDs: []string{"123456789"},
		Columns:        tt.columns,
		PageSize:       tt.pageSize,
		ConfirmTimeout: 2 * time.Minute,
	})

	totalPages := len(tt.wantPageCounts)
	var allNames []string
	for p := 1; p <= totalPages; p++ {
		menu.HandleCallback(context.Background(), callbackQuery(fmt.Sprintf("cb-g-%d", p), 123456789, 42, fmt.Sprintf("g|0|%d", p)))
		edit := inline.edits[len(inline.edits)-1]
		assertCallbackDataBounds(t, edit.rows)
		if !strings.Contains(edit.text, "internal-apps") || !strings.Contains(edit.text, fmt.Sprintf("Page %d of %d", p, totalPages)) {
			t.Errorf("page %d text = %q, want namespace and page indicator", p, edit.text)
		}
		if p == 1 && !reflect.DeepEqual(rowWidths(edit.rows), tt.wantPage1Widths) {
			t.Errorf("page 1 widths = %v, want %v", rowWidths(edit.rows), tt.wantPage1Widths)
		}
		allNames = append(allNames, assertNamespaceViewRows(t, edit.rows, p, totalPages, tt.wantPageCounts[p-1])...)
	}
	assertSortedNames(t, allNames)
}

func assertNamespaceViewRows(t *testing.T, rows [][]telegram.CallbackButton, page, totalPages, wantCount int) []string {
	t.Helper()
	lastRow := rows[len(rows)-1]
	if len(lastRow) != 2 || lastRow[0].Data != "b|" || lastRow[1].Data != "c|" {
		t.Errorf("last row = %+v, want [Back (b|), Cancel (c|)]", lastRow)
	}
	depEnd := len(rows) - 1
	if totalPages > 1 {
		depEnd--
		assertNamespaceNavRow(t, rows[depEnd], page, totalPages)
	}
	var names []string
	for _, r := range rows[:depEnd] {
		for _, b := range r {
			if strings.Contains(b.Text, "/") {
				t.Errorf("deployment button %q must be bare name without '/'", b.Text)
			}
			names = append(names, b.Text)
		}
	}
	if len(names) != wantCount {
		t.Errorf("page %d deployment buttons = %d, want %d", page, len(names), wantCount)
	}
	return names
}

func assertNamespaceNavRow(t *testing.T, navRow []telegram.CallbackButton, page, totalPages int) {
	t.Helper()
	var got []string
	for _, b := range navRow {
		got = append(got, b.Data)
	}
	var want []string
	if page > 1 {
		want = append(want, fmt.Sprintf("g|0|%d", page-1))
	}
	if page < totalPages {
		want = append(want, fmt.Sprintf("g|0|%d", page+1))
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("page %d nav = %v, want %v", page, got, want)
	}
}

func assertSortedNames(t *testing.T, names []string) {
	t.Helper()
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Errorf("names not sorted: %q before %q", names[i-1], names[i])
		}
	}
}

// callbackFixture holds the fakes and the menu shared by callback tests.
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
		makeDeployments("internal-apps", 39)...,
	)
}

func newCallbackFixture(allowedChats []string, logger *zap.Logger) *callbackFixture {
	return newCallbackFixtureWithWatch(allowedChats, nil, logger)
}

func newCallbackFixtureWithWatch(allowedChats, watchedNS []string, logger *zap.Logger) *callbackFixture {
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
		WatchedNamespaces: watchedNS,
		OriginAnnotation:  "automation-hub.devidence.dev/restart-origin",
		RestartReady:      config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
		Logger:            logger,
	}, config.DeploymentMenuConfig{
		Command:        "restart",
		AllowedChatIDs: allowedChats,
		Columns:        2,
		PageSize:       20,
		ConfirmTimeout: 2 * time.Minute,
	})
	f.menu.now = func() time.Time { return f.now }
	return f
}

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

type navCallbackCase struct {
	name             string
	chatID           int64
	data             string
	wantEdits        int
	wantEditContains string
	wantEditNoRows   bool
	wantAnswerSubstr string
	wantListerCalls  int
}

func TestMenuNavigationCallbacks(t *testing.T) {
	tests := []navCallbackCase{
		{
			name:             "b| returns to namespace picker page 1",
			chatID:           123456789,
			data:             "b|",
			wantEdits:        1,
			wantEditContains: "Select a namespace",
			wantListerCalls:  1,
		},
		{
			name:             "c| edits to menu.cancelled with no buttons",
			chatID:           123456789,
			data:             "c|",
			wantEdits:        1,
			wantEditContains: "Restart cancelled",
			wantEditNoRows:   true,
			wantListerCalls:  0,
		},
		{
			name:             "namespace index out of range answers menu.expired with no edit",
			chatID:           123456789,
			data:             "g|9|1",
			wantEdits:        0,
			wantAnswerSubstr: "expired",
			wantListerCalls:  1,
		},
		{
			name:             "namespace page out of range answers menu.expired with no edit",
			chatID:           123456789,
			data:             "g|0|5",
			wantEdits:        0,
			wantAnswerSubstr: "expired",
			wantListerCalls:  1,
		},
		{
			name:             "deployment index out of range answers menu.expired with no edit",
			chatID:           123456789,
			data:             "s|1|57",
			wantEdits:        0,
			wantAnswerSubstr: "expired",
			wantListerCalls:  1,
		},
		{
			name:             "forged deployment name in s| is rejected without listing",
			chatID:           123456789,
			data:             "s|kube-system/coredns",
			wantEdits:        0,
			wantAnswerSubstr: "Unknown command",
			wantListerCalls:  0,
		},
		{
			name:             "forged namespace name in g| is rejected without listing",
			chatID:           123456789,
			data:             "g|kube-system|1",
			wantEdits:        0,
			wantAnswerSubstr: "Unknown command",
			wantListerCalls:  0,
		},
		{
			name:             "unauthorized chat check runs before data validation or listing",
			chatID:           555000111,
			data:             "g|0|1",
			wantEdits:        0,
			wantAnswerSubstr: "not authorized",
			wantListerCalls:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNavCallbackCase(t, tt)
		})
	}
}

func runNavCallbackCase(t *testing.T, tt navCallbackCase) {
	t.Helper()
	f := newCallbackFixture([]string{"123456789"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-nav", tt.chatID, 42, tt.data))

	if len(f.inline.edits) != tt.wantEdits {
		t.Fatalf("edits = %d, want %d", len(f.inline.edits), tt.wantEdits)
	}
	if tt.wantEdits > 0 {
		edit := f.inline.edits[0]
		if !strings.Contains(edit.text, tt.wantEditContains) {
			t.Errorf("edit text = %q, want substring %q", edit.text, tt.wantEditContains)
		}
		if tt.wantEditNoRows && len(edit.rows) != 0 {
			t.Errorf("edit rows = %+v, want none", edit.rows)
		}
	}
	if len(f.inline.answers) != 1 || !strings.Contains(f.inline.answers[0].text, tt.wantAnswerSubstr) {
		t.Errorf("answers = %#v, want substring %q", f.inline.answers, tt.wantAnswerSubstr)
	}
	if f.lister.calls != tt.wantListerCalls {
		t.Errorf("lister calls = %d, want %d", f.lister.calls, tt.wantListerCalls)
	}
	if f.restarter.restartedDp != "" {
		t.Errorf("unexpected restart of %q", f.restarter.restartedDp)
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

	// Group 0 is infrastructure, deployment 0 is github-runner.
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-oob", 123456789, 42, "s|1|57"))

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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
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

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-err", 123456789, 42, "p|1"))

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

func TestMenuYesCovered(t *testing.T) {
	f := newCallbackFixtureWithWatch([]string{"123456789"}, []string{"infrastructure", "internal-apps"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

	if len(f.inline.edits) != 3 {
		t.Fatalf("edits = %d, want 3 (confirm prompt, cleared confirm, ack edit)", len(f.inline.edits))
	}
	last := f.inline.edits[2]
	wantAck := "🔄 Restart requested · <code>infrastructure/github-runner</code>"
	if last.text != wantAck || len(last.rows) != 0 {
		t.Errorf("ack edit = (%q, %d rows), want (%q, 0 rows)", last.text, len(last.rows), wantAck)
	}
	if got := f.messenger.snapshot(); len(got) != 0 {
		t.Errorf("SendMessage calls = %#v, want none when covered", got)
	}
	if calls := atomic.LoadInt32(&f.restarter.rolloutCnt); calls != 0 {
		t.Errorf("rollout wait calls = %d, want 0", calls)
	}
	ann, orig := f.restarter.lastOrigin()
	if ann != "automation-hub.devidence.dev/restart-origin" || orig != "Telegram /restart by @px1" {
		t.Errorf("origin = (%q, %q), want default annotation and Telegram /restart by @px1", ann, orig)
	}
}

func TestMenuYesUncovered(t *testing.T) {
	f := newCallbackFixtureWithWatch([]string{"123456789"}, []string{"internal-apps"}, zap.NewNop())

	f.menu.HandleCallback(context.Background(), callbackQuery("cb-s", 123456789, 42, "s|0|0"))
	yesData := f.inline.edits[0].rows[0][0].Data
	f.menu.HandleCallback(context.Background(), callbackQuery("cb-y", 123456789, 42, yesData))

	msgs := waitForMessageCount(t, f.messenger, 2, time.Second)
	if !strings.Contains(msgs[0], "restart triggered") || !strings.Contains(msgs[1], "up and running again") {
		t.Errorf("messages = %#v, want restart_triggered and restart_ready", msgs)
	}
	if calls := atomic.LoadInt32(&f.restarter.rolloutCnt); calls != 1 {
		t.Errorf("rollout wait calls = %d, want 1", calls)
	}
	ann, orig := f.restarter.lastOrigin()
	if ann != "automation-hub.devidence.dev/restart-origin" || orig != "Telegram /restart by @px1" {
		t.Errorf("origin = (%q, %q), want default annotation and Telegram /restart by @px1", ann, orig)
	}
}

func TestMenuKeyboardLimits(t *testing.T) {
	const (
		maxButtonsPerMessage = 100
		maxButtonsPerRow     = 8
	)
	pageSizes := []int{1, 2, 20, 40}
	for cols := 1; cols <= 3; cols++ {
		for _, pageSize := range pageSizes {
			counts := []int{0, 1, pageSize, 45, 200}
			for _, count := range counts {
				name := fmt.Sprintf("cols=%d_page=%d_items=%d", cols, pageSize, count)
				t.Run(name, func(t *testing.T) {
					checkKeyboardLimitsCase(t, cols, pageSize, count, maxButtonsPerMessage, maxButtonsPerRow)
				})
			}
		}
	}
}

func checkKeyboardLimitsCase(t *testing.T, cols, pageSize, count, maxButtons, maxPerRow int) {
	t.Helper()
	groups := makeNamespaceGroupsForLimit(count)
	menu := newDeploymentMenuCommand(BotHandlerDeps{Logger: zap.NewNop()}, config.DeploymentMenuConfig{
		Command:        "restart",
		Columns:        cols,
		PageSize:       pageSize,
		ConfirmTimeout: 2 * time.Minute,
	})
	if count == 0 {
		return
	}
	checkPickerPagesLimits(t, menu, groups, maxButtons, maxPerRow)
	checkNamespacePagesLimits(t, menu, makeDeployments("internal-apps", count), maxButtons, maxPerRow)
}

func makeNamespaceGroupsForLimit(count int) []namespaceGroup {
	groups := make([]namespaceGroup, count)
	for i := range count {
		ns := fmt.Sprintf("ns-%03d", i+1)
		groups[i] = namespaceGroup{
			name:        ns,
			deployments: []kube.Deployment{{Namespace: ns, Name: "app"}},
		}
	}
	return groups
}

func checkPickerPagesLimits(t *testing.T, menu *deploymentMenuCommand, groups []namespaceGroup, maxButtons, maxPerRow int) {
	t.Helper()
	total := pageCount(len(groups), menu.pageSize)
	for _, p := range samplePages(total) {
		_, rows, ok := menu.renderPickerPage(groups, p)
		if !ok {
			t.Fatalf("renderPickerPage(%d) failed", p)
		}
		assertTelegramKeyboardLimits(t, rows, maxButtons, maxPerRow)
	}
}

func checkNamespacePagesLimits(t *testing.T, menu *deploymentMenuCommand, deps []kube.Deployment, maxButtons, maxPerRow int) {
	t.Helper()
	group := namespaceGroup{name: "internal-apps", deployments: deps}
	total := pageCount(len(deps), menu.pageSize)
	for _, p := range samplePages(total) {
		_, rows, ok := menu.renderNamespacePage(0, group, p)
		if !ok {
			t.Fatalf("renderNamespacePage(%d) failed", p)
		}
		assertTelegramKeyboardLimits(t, rows, maxButtons, maxPerRow)
	}
}

func samplePages(total int) []int {
	if total <= 2 {
		pages := make([]int, total)
		for i := range total {
			pages[i] = i + 1
		}
		return pages
	}
	return []int{1, 2, total}
}

func assertTelegramKeyboardLimits(t *testing.T, rows [][]telegram.CallbackButton, maxButtons, maxPerRow int) {
	t.Helper()
	total := 0
	for i, row := range rows {
		if len(row) > maxPerRow {
			t.Errorf("row %d has %d buttons, max %d", i, len(row), maxPerRow)
		}
		total += len(row)
		for _, b := range row {
			if len(b.Data) > telegram.MaxCallbackDataBytes {
				t.Errorf("callback data %q is %d bytes, max %d", b.Data, len(b.Data), telegram.MaxCallbackDataBytes)
			}
		}
	}
	if total > maxButtons {
		t.Errorf("keyboard has %d buttons, max %d", total, maxButtons)
	}
}
