package deploywatch

import (
	"errors"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"automation-hub/internal/messages"
)

type sentMessage struct {
	chatID string
	text   string
}

type fakeHTMLMessenger struct {
	sent   []sentMessage
	nextID int
	err    error
}

func (f *fakeHTMLMessenger) SendHTMLMessage(chatID, message string) (int, error) {
	f.sent = append(f.sent, sentMessage{chatID: chatID, text: message})
	if f.err != nil {
		return 0, f.err
	}
	f.nextID++
	return f.nextID, nil
}

func (f *fakeHTMLMessenger) EditHTML(string, int, string) error {
	return f.err
}

type stubRenderer struct {
	templates map[string]string
	gotVars   map[string]string
}

func (r *stubRenderer) Render(key string, vars map[string]string) (string, error) {
	r.gotVars = vars
	tmpl, ok := r.templates[key]
	if !ok {
		return "", errors.New("unknown key")
	}
	out := tmpl
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out, nil
}

func mustCatalog(t *testing.T, overrides map[string]any) *messages.Catalog {
	t.Helper()
	cat, err := messages.Load(overrides)
	if err != nil {
		t.Fatalf("messages.Load() error = %v", err)
	}
	return cat
}

// notifierCase is one CatalogNotifier scenario: inputs plus the expected send and log outcome.
type notifierCase struct {
	name           string
	catalog        CatalogRenderer
	messenger      *fakeHTMLMessenger
	chatID         string
	msg            Message
	wantErr        bool
	wantSentCount  int
	wantSentText   string
	wantLogDeploy  string
	wantLogNS      string
	wantOmittedVar string
}

func TestCatalogNotifier(t *testing.T) {
	sendErr := errors.New("telegram 500")

	tests := []notifierCase{
		{
			name: "override text renders Rollout de automation-hub en internal-apps, revision 8.",
			catalog: &stubRenderer{
				templates: map[string]string{
					KeyWatchStarted: "Rollout de {deployment} en {namespace}, revision {revision}.",
				},
			},
			messenger: &fakeHTMLMessenger{},
			chatID:    "123456789",
			msg: Message{
				Key: KeyWatchStarted,
				Vars: map[string]string{
					"deployment": "automation-hub",
					"namespace":  "internal-apps",
					"revision":   "8",
					"images":     "",
				},
			},
			wantSentCount:  1,
			wantSentText:   "Rollout de automation-hub en internal-apps, revision 8.",
			wantOmittedVar: "images",
		},
		{
			name: "real catalog override renders with placeholders",
			catalog: mustCatalog(t, map[string]any{
				"watch": map[string]any{
					"started": "Rollout de {deployment} en {namespace}, revision {revision} ({images}).{causes}{origin_line}",
				},
			}),
			messenger: &fakeHTMLMessenger{},
			chatID:    "123456789",
			msg: Message{
				Key: KeyWatchStarted,
				Vars: map[string]string{
					"deployment": "automation-hub",
					"namespace":  "internal-apps",
					"revision":   "8",
				},
				Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1.2.3"}}},
				Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
			},
			wantSentCount: 1,
			wantSentText:  "Rollout de automation-hub en internal-apps, revision 8 (v1.2.3).",
		},
		{
			name:      "default catalog HTML-escapes placeholder values",
			catalog:   mustCatalog(t, nil),
			messenger: &fakeHTMLMessenger{},
			chatID:    "123456789",
			msg: Message{
				Key: KeyWatchCompleted,
				Vars: map[string]string{
					"namespace":  "internal&apps",
					"deployment": "<hub>",
					"revision":   "8",
				},
				Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1<2>&3"}}},
				Lines: []OptionalLine{
					{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
					{Placeholder: "duration_line", Key: KeyWatchDurationReadyLine, Var: "duration"},
				},
			},
			wantSentCount: 1,
			wantSentText:  "✅ <b>Rollout completed</b> · <code>internal&amp;apps/&lt;hub&gt;</code> (rev 8)\n🏷️ v1&lt;2&gt;&amp;3",
		},
		{
			name:      "empty required var is dropped so empty field is never rendered",
			catalog:   mustCatalog(t, nil),
			messenger: &fakeHTMLMessenger{},
			chatID:    "123456789",
			msg: Message{
				Key: KeyWatchStarted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
				},
				Lines: []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
			},
			wantErr:       true,
			wantSentCount: 0,
			wantLogDeploy: "automation-hub",
			wantLogNS:     "internal-apps",
		},
		{
			name:      "messenger error is logged with deployment and namespace and returned",
			catalog:   mustCatalog(t, nil),
			messenger: &fakeHTMLMessenger{err: sendErr},
			chatID:    "123456789",
			msg: Message{
				Key: KeyWatchCompleted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
				},
				Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1.2.3"}}},
				Lines: []OptionalLine{
					{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
					{Placeholder: "duration_line", Key: KeyWatchDurationReadyLine, Var: "duration"},
				},
			},
			wantErr:       true,
			wantSentCount: 1,
			wantLogDeploy: "automation-hub",
			wantLogNS:     "internal-apps",
		},
		{
			name:      "nil catalog returns error without calling messenger",
			catalog:   nil,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123456789",
			msg: Message{
				Key:  KeyWatchFailed,
				Vars: map[string]string{"namespace": "infrastructure", "deployment": "github-runner"},
			},
			wantErr:       true,
			wantSentCount: 0,
			wantLogDeploy: "github-runner",
			wantLogNS:     "infrastructure",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNotifierCase(t, tt)
		})
	}
}

// runNotifierCase delivers tt.msg through a CatalogNotifier and checks error, sends, dropped vars and logs.
func runNotifierCase(t *testing.T, tt notifierCase) {
	t.Helper()
	core, logs := observer.New(zap.ErrorLevel)
	notifier := NewCatalogNotifier(tt.catalog, tt.messenger, tt.chatID, zap.New(core))

	err := notifier.Notify(tt.msg)
	assertNotifyErr(t, tt, err)
	assertSentMessages(t, tt)
	assertOmittedVar(t, tt)
	assertErrorLog(t, tt, logs)
}

func assertNotifyErr(t *testing.T, tt notifierCase, err error) {
	t.Helper()
	if tt.wantErr && err == nil {
		t.Fatalf("Notify() error = nil, want error")
	}
	if !tt.wantErr && err != nil {
		t.Fatalf("Notify() error = %v, want nil", err)
	}
}

func assertSentMessages(t *testing.T, tt notifierCase) {
	t.Helper()
	if len(tt.messenger.sent) != tt.wantSentCount {
		t.Fatalf("sent count = %d, want %d", len(tt.messenger.sent), tt.wantSentCount)
	}
	if tt.wantSentText == "" {
		return
	}
	got := tt.messenger.sent[0]
	if got.chatID != tt.chatID {
		t.Errorf("chatID = %q, want %q", got.chatID, tt.chatID)
	}
	if got.text != tt.wantSentText {
		t.Errorf("text = %q, want %q", got.text, tt.wantSentText)
	}
}

func assertOmittedVar(t *testing.T, tt notifierCase) {
	t.Helper()
	if tt.wantOmittedVar == "" {
		return
	}
	if sr, ok := tt.catalog.(*stubRenderer); ok {
		if _, exists := sr.gotVars[tt.wantOmittedVar]; exists {
			t.Errorf("var %q should have been dropped before render, got %v", tt.wantOmittedVar, sr.gotVars)
		}
	}
}

func assertErrorLog(t *testing.T, tt notifierCase, logs *observer.ObservedLogs) {
	t.Helper()
	if tt.wantLogDeploy == "" {
		return
	}
	entries := logs.All()
	if len(entries) == 0 {
		t.Fatalf("expected error log entry, got none")
	}
	fields := entries[0].ContextMap()
	if fields["deployment"] != tt.wantLogDeploy || fields["namespace"] != tt.wantLogNS {
		t.Errorf("log fields = %v, want deployment=%q namespace=%q", fields, tt.wantLogDeploy, tt.wantLogNS)
	}
}

func TestCatalogNotifierOptionalLines(t *testing.T) {
	cat := mustCatalog(t, nil)
	completedLines := []OptionalLine{
		{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
		{Placeholder: "duration_line", Key: KeyWatchDurationReadyLine, Var: "duration"},
	}
	failedLines := []OptionalLine{
		{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
		{Placeholder: "duration_line", Key: KeyWatchDurationFailedLine, Var: "duration"},
	}
	plainImg := []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1.0.0"}}}

	tests := []notifierCase{
		{
			name:      "origin and ready duration present render both lines",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key: KeyWatchCompleted,
				Vars: map[string]string{
					"namespace":  "infrastructure",
					"deployment": "github-runner",
					"revision":   "5",
					"origin":     "Telegram /restart by @px1",
					"duration":   "12s",
				},
				Images: plainImg,
				Lines:  completedLines,
			},
			wantSentCount: 1,
			wantSentText:  "✅ <b>Rollout completed</b> · <code>infrastructure/github-runner</code> (rev 5)\n🏷️ v1.0.0\n👤 Telegram /restart by @px1\n⏱️ ready in 12s",
		},
		{
			name:      "origin empty renders no origin text and no placeholder text",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key: KeyWatchStarted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
					"origin":     "",
				},
				Images: plainImg,
				Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.0.0",
		},
		{
			name:      "origin HTML is escaped",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key: KeyWatchCompleted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
					"origin":     "Telegram /restart by <b>x</b>",
				},
				Images: plainImg,
				Lines:  completedLines,
			},
			wantSentCount: 1,
			wantSentText:  "✅ <b>Rollout completed</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.0.0\n👤 Telegram /restart by &lt;b&gt;x&lt;/b&gt;",
		},
		{
			name:      "empty duration drops its line",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key: KeyWatchFailed,
				Vars: map[string]string{
					"namespace":  "infrastructure",
					"deployment": "github-runner",
					"revision":   "5",
					"duration":   "",
				},
				Images: plainImg,
				Lines:  failedLines,
			},
			wantSentCount: 1,
			wantSentText:  "❌ <b>Rollout failed</b> · <code>infrastructure/github-runner</code> (rev 5)\n🏷️ v1.0.0",
		},
		{
			name:      "failed duration renders failed line",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key: KeyWatchFailed,
				Vars: map[string]string{
					"namespace":  "infrastructure",
					"deployment": "github-runner",
					"revision":   "5",
					"duration":   "3m0s",
				},
				Images: plainImg,
				Lines:  failedLines,
			},
			wantSentCount: 1,
			wantSentText:  "❌ <b>Rollout failed</b> · <code>infrastructure/github-runner</code> (rev 5)\n🏷️ v1.0.0\n⏱️ failed after 3m0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNotifierCase(t, tt)
		})
	}
}

func TestCatalogNotifierItems(t *testing.T) {
	cat := mustCatalog(t, nil)
	startedLines := []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}}
	baseVars := map[string]string{
		"namespace":  "internal-apps",
		"deployment": "automation-hub",
		"revision":   "8",
	}

	tests := []notifierCase{
		{
			name:      "two images joined by watch.image_separator",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:  KeyWatchStarted,
				Vars: baseVars,
				Images: []Item{
					{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}},
					{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
				},
				Lines: startedLines,
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ 1.2.0, 2.0.0",
		},
		{
			name:      "image change item renders old to new",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:    KeyWatchStarted,
				Vars:   baseVars,
				Images: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
				Lines:  startedLines,
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0",
		},
		{
			name:      "causes concatenated with their leading newlines",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:    KeyWatchStarted,
				Vars:   baseVars,
				Images: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
				Causes: []Item{
					{Key: KeyWatchCauseRestart},
					{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "2", "to": "3"}},
				},
				Lines: startedLines,
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0\n🔁 Restart\n📈 Scaled 2 → 3",
		},
		{
			name:      "empty causes list leaves placeholder empty without stray emojis",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:    KeyWatchStarted,
				Vars:   baseVars,
				Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.3.0"}}},
				Causes: nil,
				Lines:  startedLines,
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ 1.3.0",
		},
		{
			name:      "HTML in image tag is escaped",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:    KeyWatchStarted,
				Vars:   baseVars,
				Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "<b>1.3.0</b>"}}},
				Lines:  startedLines,
			},
			wantSentCount: 1,
			wantSentText:  "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ &lt;b&gt;1.3.0&lt;/b&gt;",
		},
		{
			name:      "empty image list fails render so no empty tag line is sent",
			catalog:   cat,
			messenger: &fakeHTMLMessenger{},
			chatID:    "123",
			msg: Message{
				Key:    KeyWatchStarted,
				Vars:   baseVars,
				Images: nil,
				Lines:  startedLines,
			},
			wantErr:       true,
			wantSentCount: 0,
			wantLogDeploy: "automation-hub",
			wantLogNS:     "internal-apps",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runNotifierCase(t, tt)
		})
	}
}

func TestNotifySendsRenderedText(t *testing.T) {
	cat := mustCatalog(t, nil)
	pub := &fakeHTMLMessenger{}
	notifier := NewCatalogNotifier(cat, pub, "chat-42", zap.NewNop())

	msg := Message{
		Key: KeyWatchStarted,
		Vars: map[string]string{
			"namespace":  "internal-apps",
			"deployment": "automation-hub",
			"revision":   "8",
		},
		Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1.2.3"}}},
		Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
	}

	if err := notifier.Notify(msg); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	want := "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.2.3"
	if len(pub.sent) != 1 || pub.sent[0].chatID != "chat-42" || pub.sent[0].text != want {
		t.Errorf("sent = %+v, want chat-42 with %q", pub.sent, want)
	}
}

func TestRenderMatchesPublishedText(t *testing.T) {
	cat := mustCatalog(t, nil)
	baseImages := []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "v1.0.0", "new": "v1.0.1"}}}
	baseCauses := []Item{{Key: KeyWatchCauseRestart}}

	tests := []struct {
		name string
		msg  Message
	}{
		{
			name: "watch.started",
			msg: Message{
				Key: KeyWatchStarted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
					"origin":     "Telegram /restart by @px1",
				},
				Images: baseImages,
				Causes: baseCauses,
				Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
			},
		},
		{
			name: "watch.completed",
			msg: Message{
				Key: KeyWatchCompleted,
				Vars: map[string]string{
					"namespace":  "internal-apps",
					"deployment": "automation-hub",
					"revision":   "8",
					"origin":     "Telegram /restart by @px1",
					"duration":   "12s",
				},
				Images: baseImages,
				Causes: baseCauses,
				Lines: []OptionalLine{
					{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
					{Placeholder: "duration_line", Key: KeyWatchDurationReadyLine, Var: "duration"},
				},
			},
		},
		{
			name: "watch.failed",
			msg: Message{
				Key: KeyWatchFailed,
				Vars: map[string]string{
					"namespace":  "infrastructure",
					"deployment": "github-runner",
					"revision":   "5",
					"origin":     "Telegram /restart by @px1",
					"duration":   "3m0s",
				},
				Images: baseImages,
				Causes: baseCauses,
				Lines: []OptionalLine{
					{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"},
					{Placeholder: "duration_line", Key: KeyWatchDurationFailedLine, Var: "duration"},
				},
			},
		},
		{
			name: "watch.timed_out",
			msg: Message{
				Key: KeyWatchTimedOut,
				Vars: map[string]string{
					"namespace":  "infrastructure",
					"deployment": "github-runner",
					"revision":   "5",
					"timeout":    "10m0s",
					"origin":     "Telegram /restart by @px1",
				},
				Images: baseImages,
				Causes: baseCauses,
				Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRenderMatchesPublish(t, cat, tt.msg)
		})
	}
}

func assertRenderMatchesPublish(t *testing.T, cat CatalogRenderer, msg Message) {
	t.Helper()
	pub := &fakeHTMLMessenger{}
	notifier := NewCatalogNotifier(cat, pub, "chat-1", zap.NewNop())

	rendered, err := notifier.Render(msg)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if len(pub.sent) != 0 {
		t.Fatalf("Render() performed I/O: sent %d message(s)", len(pub.sent))
	}
	if _, err := notifier.Publish(msg); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	if len(pub.sent) != 1 || pub.sent[0].text != rendered {
		t.Errorf("Publish() sent %+v, want single text %q", pub.sent, rendered)
	}
}

func TestPublishReturnsMessageID(t *testing.T) {
	cat := mustCatalog(t, nil)
	validMsg := Message{
		Key:    KeyWatchStarted,
		Vars:   map[string]string{"namespace": "apps", "deployment": "dozzle", "revision": "2"},
		Images: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "v1.0.0"}}},
		Lines:  []OptionalLine{{Placeholder: "origin_line", Key: KeyWatchOriginLine, Var: "origin"}},
	}

	tests := []struct {
		name     string
		pub      *fakeHTMLMessenger
		nilPub   bool
		msg      Message
		wantID   int
		wantSent int
		wantErr  bool
	}{
		{
			name:     "success returns publisher message ID",
			pub:      &fakeHTMLMessenger{nextID: 41},
			msg:      validMsg,
			wantID:   42,
			wantSent: 1,
		},
		{
			name:     "render error sends nothing",
			pub:      &fakeHTMLMessenger{},
			msg:      Message{Key: KeyWatchStarted, Vars: map[string]string{"namespace": "apps"}},
			wantID:   0,
			wantSent: 0,
			wantErr:  true,
		},
		{
			name:    "nil publisher returns error",
			nilPub:  true,
			msg:     validMsg,
			wantID:  0,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var publisher HTMLPublisher
			if !tt.nilPub {
				publisher = tt.pub
			}
			notifier := NewCatalogNotifier(cat, publisher, "chat-1", zap.NewNop())
			gotID, err := notifier.Publish(tt.msg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Publish() error = %v, wantErr %v", err, tt.wantErr)
			}
			if gotID != tt.wantID {
				t.Errorf("Publish() id = %d, want %d", gotID, tt.wantID)
			}
			if tt.pub != nil && len(tt.pub.sent) != tt.wantSent {
				t.Errorf("sent count = %d, want %d", len(tt.pub.sent), tt.wantSent)
			}
		})
	}
}

func TestFragmentIsUnescaped(t *testing.T) {
	cat := mustCatalog(t, nil)
	notifier := NewCatalogNotifier(cat, &fakeHTMLMessenger{}, "chat-1", zap.NewNop())

	got, err := notifier.Fragment(KeyWatchImageTag, map[string]string{"tag": "<b>v1</b>"})
	if err != nil {
		t.Fatalf("Fragment() error = %v", err)
	}
	if want := "<b>v1</b>"; got != want {
		t.Errorf("Fragment() = %q, want %q", got, want)
	}

	nilNotifier := NewCatalogNotifier(nil, &fakeHTMLMessenger{}, "chat-1", zap.NewNop())
	if _, err := nilNotifier.Fragment(KeyWatchImageTag, map[string]string{"tag": "v1"}); err == nil {
		t.Error("Fragment() with nil catalog = nil, want error")
	}
}
