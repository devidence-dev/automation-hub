package emailsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"automation-hub/internal/messages"
)

const testDestinationLimit = 200

type fakeUserLister struct {
	users []User
	err   error
}

func (f *fakeUserLister) ListUsers(context.Context) ([]User, error) {
	return f.users, f.err
}

type fakeDestinationClient struct {
	destinations []Destination
	listErr      error
	createErr    map[string]error
	created      []string
}

func (f *fakeDestinationClient) ListDestinations(context.Context) ([]Destination, error) {
	return f.destinations, f.listErr
}

func (f *fakeDestinationClient) CreateDestination(_ context.Context, email string) error {
	if err, ok := f.createErr[email]; ok {
		return err
	}
	f.created = append(f.created, email)
	return nil
}

type fakeNotifier struct {
	calls []struct {
		chatID string
		msg    string
	}
	err error
}

func (f *fakeNotifier) SendHTML(chatID, msg string) error {
	f.calls = append(f.calls, struct {
		chatID string
		msg    string
	}{chatID: chatID, msg: msg})
	return f.err
}

func mustCatalog(t *testing.T) *messages.Catalog {
	t.Helper()
	cat, err := messages.Load(nil)
	if err != nil {
		t.Fatalf("messages.Load() error = %v", err)
	}
	return cat
}

func TestSyncerNewUserCreatesAndNotifies(t *testing.T) {
	lldap := &fakeUserLister{users: []User{
		{ID: "alice", Email: "alice@example.com"},
		{ID: "bob", Email: "bob@example.com"},
	}}
	cf := &fakeDestinationClient{destinations: []Destination{
		{ID: "1", Email: "alice@example.com"},
	}}
	notifier := &fakeNotifier{}

	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		ExcludeUsers:   []string{"admin", "authelia"},
		WarnThreshold:  180,
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !reflect.DeepEqual(cf.created, []string{"bob@example.com"}) {
		t.Errorf("created = %v, want [bob@example.com]", cf.created)
	}
	if !reflect.DeepEqual(res.Created, []string{"bob@example.com"}) || res.TotalAfter != 2 || res.LimitWarning {
		t.Errorf("result = %+v", res)
	}
	if len(notifier.calls) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notifier.calls))
	}
	if notifier.calls[0].chatID != "999" || !strings.Contains(notifier.calls[0].msg, "<code>bob@example.com</code>") {
		t.Errorf("notification = %+v", notifier.calls[0])
	}
	if strings.Contains(notifier.calls[0].msg, "Approaching") {
		t.Errorf("unexpected limit warning in message: %s", notifier.calls[0].msg)
	}
}

func TestSyncerExistingDestinationNoChangesNoNotification(t *testing.T) {
	verified := "2026-01-01T00:00:00Z"
	lldap := &fakeUserLister{users: []User{
		{ID: "alice", Email: "Alice@Example.COM"},
		{ID: "bob", Email: "bob@example.com"},
	}}
	cf := &fakeDestinationClient{destinations: []Destination{
		{ID: "1", Email: "alice@example.com", Verified: &verified},
		{ID: "2", Email: "BOB@EXAMPLE.COM", Verified: nil}, // pending destination
	}}
	notifier := &fakeNotifier{}

	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		ExcludeUsers:   []string{"admin", "authelia"},
		WarnThreshold:  1, // even at/above threshold, nothing changed -> no message
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(cf.created) != 0 || len(res.Created) != 0 {
		t.Errorf("created = %v, want none", cf.created)
	}
	if len(notifier.calls) != 0 {
		t.Errorf("notifications = %v, want none when nothing changes", notifier.calls)
	}
}

func TestSyncerExclusionsEmptyInvalidAndDeduplication(t *testing.T) {
	lldap := &fakeUserLister{users: []User{
		{ID: "admin", Email: "admin@example.com"},
		{ID: "AUTHELIA", Email: "authelia@example.com"},
		{ID: "svc-reader", Email: "reader@example.com"},
		{ID: "noemail", Email: "   "},
		{ID: "badmail", Email: "not-an-email"},
		{ID: "nodot", Email: "user@localhost"},
		{ID: "displayname", Email: "Alice <alice@example.com>"},
		{ID: "user1", Email: "dup@example.com"},
		{ID: "user2", Email: "DUP@EXAMPLE.COM"},
		{ID: "charlie", Email: " charlie@example.com "},
	}}
	cf := &fakeDestinationClient{}
	notifier := &fakeNotifier{}

	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		ExcludeUsers:   []string{"admin", "authelia", "svc-reader"},
		WarnThreshold:  180,
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	_, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	want := []string{"charlie@example.com", "dup@example.com"}
	if !reflect.DeepEqual(cf.created, want) {
		t.Errorf("created = %v, want %v", cf.created, want)
	}
}

func TestSyncerApproachingLimitWarning(t *testing.T) {
	existing := make([]Destination, 179)
	for i := range existing {
		existing[i] = Destination{ID: fmt.Sprintf("%d", i), Email: fmt.Sprintf("u%d@example.com", i)}
	}
	lldap := &fakeUserLister{users: []User{{ID: "newbie", Email: "newbie@example.com"}}}
	cf := &fakeDestinationClient{destinations: existing}
	notifier := &fakeNotifier{}

	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		WarnThreshold:  180,
		Limit:          200,
		TelegramChatID: "999",
	}, nil)

	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !res.LimitWarning || res.TotalAfter != 180 {
		t.Errorf("res = %+v, want LimitWarning=true TotalAfter=180", res)
	}
	if len(notifier.calls) != 1 || !strings.Contains(notifier.calls[0].msg, "180/200") {
		t.Errorf("notification = %+v, want 180/200 limit warning", notifier.calls)
	}
}

func TestSyncerLLDAPFailureCreatesNothing(t *testing.T) {
	cf := &fakeDestinationClient{}
	notifier := &fakeNotifier{}
	s := NewSyncer(&fakeUserLister{err: errors.New("lldap down")}, cf, notifier, mustCatalog(t), SyncerConfig{
		TelegramChatID: "999",
	}, nil)

	if _, err := s.Run(context.Background()); err == nil {
		t.Fatal("Run() error = nil, want error")
	}
	if len(cf.created) != 0 {
		t.Errorf("created = %v, want none on lldap failure", cf.created)
	}
	if len(notifier.calls) != 1 || !strings.Contains(notifier.calls[0].msg, "lldap") {
		t.Errorf("notifications = %+v, want lldap failure message", notifier.calls)
	}
}

func TestSyncerCloudflareListFailureCreatesNothing(t *testing.T) {
	lldap := &fakeUserLister{users: []User{{ID: "alice", Email: "alice@example.com"}}}
	cf := &fakeDestinationClient{listErr: errors.New("partial listing")}
	notifier := &fakeNotifier{}
	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		TelegramChatID: "999",
	}, nil)

	if _, err := s.Run(context.Background()); err == nil {
		t.Fatal("Run() error = nil, want error")
	}
	if len(cf.created) != 0 {
		t.Errorf("created = %v, want none on cloudflare list failure", cf.created)
	}
	if len(notifier.calls) != 1 || !strings.Contains(notifier.calls[0].msg, "cloudflare list") {
		t.Errorf("notifications = %+v, want cloudflare list failure message", notifier.calls)
	}
}

func TestSyncerCloudflareCreatePartialFailure(t *testing.T) {
	lldap := &fakeUserLister{users: []User{
		{ID: "alice", Email: "alice@example.com"},
		{ID: "bob", Email: "bob@example.com"},
	}}
	cf := &fakeDestinationClient{createErr: map[string]error{"bob@example.com": errors.New("400 bad")}}
	notifier := &fakeNotifier{}
	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	res, err := s.Run(context.Background())
	if err == nil {
		t.Fatal("Run() error = nil, want error")
	}
	if !reflect.DeepEqual(res.Created, []string{"alice@example.com"}) {
		t.Errorf("created = %v, want [alice@example.com]", res.Created)
	}
	if len(notifier.calls) != 2 {
		t.Fatalf("notifications = %d, want 2 (created + failure)", len(notifier.calls))
	}
	if !strings.Contains(notifier.calls[0].msg, "alice@example.com") {
		t.Errorf("first notification = %s, want created alice", notifier.calls[0].msg)
	}
	if !strings.Contains(notifier.calls[1].msg, "cloudflare create: bob@example.com") {
		t.Errorf("second notification = %s, want cloudflare create failure naming bob@example.com", notifier.calls[1].msg)
	}
}

func TestSyncerMessageTruncatesOverTelegramLimit(t *testing.T) {
	users := make([]User, 150)
	for i := range users {
		users[i] = User{
			ID:    fmt.Sprintf("user-%03d", i),
			Email: fmt.Sprintf("very.long.user.address.%03d@subdomain.example.com", i),
		}
	}
	cf := &fakeDestinationClient{}
	notifier := &fakeNotifier{}

	s := NewSyncer(&fakeUserLister{users: users}, cf, notifier, mustCatalog(t), SyncerConfig{
		WarnThreshold:  100,
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	if _, err := s.Run(context.Background()); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(notifier.calls) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notifier.calls))
	}
	msg := notifier.calls[0].msg
	if n := utf8.RuneCountInString(msg); n > telegramMaxMessageRunes {
		t.Errorf("message length = %d runes, exceeds %d", n, telegramMaxMessageRunes)
	}
	if !strings.Contains(msg, "… and ") {
		t.Errorf("expected truncation indicator in message")
	}
}

func TestIsValidEmail(t *testing.T) {
	tests := []struct {
		email string
		want  bool
	}{
		{"user@example.com", true},
		{"User.Name+tag@sub.example.co.uk", true},
		{"", false},
		{"not-an-email", false},
		{"user@localhost", false},
		{"user@example.c", false},
		{"user@.example.com", false},
		{"user@example..com", false},
		{"user@-example.com", false},
		{"user@example-.com", false},
		{"Name <user@example.com>", false},
		{"user @example.com", false},
		{"user@example.com\n", false},
		{"@example.com", false},
	}
	for _, tt := range tests {
		if got := IsValidEmail(tt.email); got != tt.want {
			t.Errorf("IsValidEmail(%q) = %v, want %v", tt.email, got, tt.want)
		}
	}
}

func TestSyncerEndToEndHTTPTest(t *testing.T) {
	lldapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/simple/login":
			_, _ = w.Write([]byte(`{"token":"e2e-jwt"}`))
		case "/api/graphql":
			_, _ = w.Write([]byte(`{"data":{"users":[
				{"id":"admin","email":"admin@example.com"},
				{"id":"authelia","email":"authelia@example.com"},
				{"id":"existing","email":"Existing@Example.COM"},
				{"id":"pending","email":"pending@example.com"},
				{"id":"fresh","email":"fresh@example.com"}
			]}}`))
		}
	}))
	defer lldapSrv.Close()

	var createdEmails []string
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"existing@example.com","verified":"2026-01-01T00:00:00Z"}],"result_info":{"page":1,"per_page":1,"count":1,"total_count":2,"total_pages":2}}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"2","email":"pending@example.com","verified":null}],"result_info":{"page":2,"per_page":1,"count":1,"total_count":2,"total_pages":2}}`))
		case http.MethodPost:
			var body struct {
				Email string `json:"email"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode create body: %v", err)
			}
			createdEmails = append(createdEmails, body.Email)
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":{"id":"3","email":"` + body.Email + `","verified":null}}`))
		default:
			t.Fatalf("unexpected HTTP method %s (must never DELETE or PUT)", r.Method)
		}
	}))
	defer cfSrv.Close()

	lldapClient := NewLLDAPClientWithHTTP(lldapSrv.URL, "reader", "pass", lldapSrv.Client(), 0, nil)
	cfClient := NewCloudflareClientWithHTTP("acc1", "tok1", cfSrv.URL, cfSrv.Client(), 0, nil)
	notifier := &fakeNotifier{}

	syncer := NewSyncer(lldapClient, cfClient, notifier, mustCatalog(t), SyncerConfig{
		ExcludeUsers:   []string{"admin", "authelia"},
		WarnThreshold:  180,
		Limit:          testDestinationLimit,
		TelegramChatID: "12345",
	}, nil)

	syncer.RunScheduled()

	if !reflect.DeepEqual(createdEmails, []string{"fresh@example.com"}) {
		t.Errorf("createdEmails = %v, want [fresh@example.com]", createdEmails)
	}
	if len(notifier.calls) != 1 || !strings.Contains(notifier.calls[0].msg, "fresh@example.com") {
		t.Errorf("notifier.calls = %+v", notifier.calls)
	}
}

type syncFailureStep struct {
	lldapErr  error
	listErr   error
	createErr map[string]error
	notifyErr error
}

func TestSyncerFailureDeduplication(t *testing.T) {
	errBoom := errors.New("boom")
	tests := []struct {
		name      string
		steps     []syncFailureStep
		wantCount int
		wantLast  string
	}{
		{
			name:      "same failure twice sends once",
			steps:     []syncFailureStep{{lldapErr: errBoom}, {lldapErr: errBoom}},
			wantCount: 1,
			wantLast:  "lldap",
		},
		{
			name:      "different failure sends both",
			steps:     []syncFailureStep{{lldapErr: errBoom}, {listErr: errBoom}},
			wantCount: 2,
			wantLast:  "cloudflare list",
		},
		{
			name:      "failure, success, failure sends twice",
			steps:     []syncFailureStep{{lldapErr: errBoom}, {}, {lldapErr: errBoom}},
			wantCount: 2,
			wantLast:  "lldap",
		},
		{
			name:      "failed telegram send retries next run",
			steps:     []syncFailureStep{{lldapErr: errBoom, notifyErr: errBoom}, {lldapErr: errBoom}},
			wantCount: 2,
			wantLast:  "lldap",
		},
		{
			name: "different failed address sends again",
			steps: []syncFailureStep{
				{createErr: map[string]error{"a@example.com": errBoom}},
				{createErr: map[string]error{"a@example.com": errBoom}},
				{createErr: map[string]error{"b@example.com": errBoom}},
			},
			wantCount: 2,
			wantLast:  "cloudflare create: b@example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runFailureDedupCase(t, tt.steps, tt.wantCount, tt.wantLast)
		})
	}
}

func runFailureDedupCase(t *testing.T, steps []syncFailureStep, wantCount int, wantLast string) {
	t.Helper()
	allUsers := []User{{ID: "a", Email: "a@example.com"}, {ID: "b", Email: "b@example.com"}}
	lldap := &fakeUserLister{users: allUsers}
	cf := &fakeDestinationClient{}
	notifier := &fakeNotifier{}
	s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	for _, step := range steps {
		lldap.err = step.lldapErr
		cf.listErr = step.listErr
		cf.createErr = step.createErr
		notifier.err = step.notifyErr
		cf.destinations = existingWithout(allUsers, step.createErr)
		_, _ = s.Run(context.Background())
	}

	if len(notifier.calls) != wantCount {
		t.Fatalf("notifications = %d, want %d: %+v", len(notifier.calls), wantCount, notifier.calls)
	}
	if !strings.Contains(notifier.calls[len(notifier.calls)-1].msg, wantLast) {
		t.Errorf("last message = %q, want it to contain %q", notifier.calls[len(notifier.calls)-1].msg, wantLast)
	}
}

func existingWithout(users []User, failing map[string]error) []Destination {
	var existing []Destination
	for _, u := range users {
		if _, isFailing := failing[u.Email]; !isFailing {
			existing = append(existing, Destination{ID: u.ID, Email: u.Email})
		}
	}
	return existing
}

func TestSyncerCreateFailureEscapesAndTruncates(t *testing.T) {
	t.Run("escapes html characters in address", func(t *testing.T) {
		lldap := &fakeUserLister{users: []User{{ID: "u", Email: "a&b@example.com"}}}
		cf := &fakeDestinationClient{createErr: map[string]error{"a&b@example.com": errors.New("400")}}
		notifier := &fakeNotifier{}
		s := NewSyncer(lldap, cf, notifier, mustCatalog(t), SyncerConfig{
			Limit:          testDestinationLimit,
			TelegramChatID: "999",
		}, nil)

		if _, err := s.Run(context.Background()); err == nil {
			t.Fatal("Run() error = nil, want error")
		}
		if len(notifier.calls) != 1 || !strings.Contains(notifier.calls[0].msg, "cloudflare create: a&amp;b@example.com") {
			t.Errorf("notifications = %+v, want escaped address", notifier.calls)
		}
	})

	t.Run("truncates long address list under telegram limit", func(t *testing.T) {
		users := make([]User, 150)
		createErr := make(map[string]error, len(users))
		for i := range users {
			addr := fmt.Sprintf("very.long.user.address.%03d@subdomain.example.com", i)
			users[i] = User{ID: fmt.Sprintf("u%03d", i), Email: addr}
			createErr[addr] = errors.New("400")
		}
		cf := &fakeDestinationClient{createErr: createErr}
		notifier := &fakeNotifier{}
		s := NewSyncer(&fakeUserLister{users: users}, cf, notifier, mustCatalog(t), SyncerConfig{
			Limit:          testDestinationLimit,
			TelegramChatID: "999",
		}, nil)

		if _, err := s.Run(context.Background()); err == nil {
			t.Fatal("Run() error = nil, want error")
		}
		if len(notifier.calls) != 1 {
			t.Fatalf("notifications = %d, want 1", len(notifier.calls))
		}
		msg := notifier.calls[0].msg
		if n := utf8.RuneCountInString(msg); n > telegramMaxMessageRunes {
			t.Errorf("message length = %d runes, exceeds %d", n, telegramMaxMessageRunes)
		}
		if !strings.Contains(msg, "… and ") {
			t.Errorf("message = %q, want truncation indicator", msg)
		}
	})
}

type threadSafeNotifier struct {
	mu    sync.Mutex
	calls int
}

func (n *threadSafeNotifier) SendHTML(string, string) error {
	n.mu.Lock()
	n.calls++
	n.mu.Unlock()
	return nil
}

func TestSyncerConcurrentFailuresSendOnce(t *testing.T) {
	notifier := &threadSafeNotifier{}
	s := NewSyncer(&fakeUserLister{err: errors.New("down")}, &fakeDestinationClient{}, notifier, mustCatalog(t), SyncerConfig{
		Limit:          testDestinationLimit,
		TelegramChatID: "999",
	}, nil)

	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.Run(context.Background())
		}()
	}
	wg.Wait()

	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if notifier.calls != 1 {
		t.Errorf("concurrent calls = %d, want 1", notifier.calls)
	}
}
