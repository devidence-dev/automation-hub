package emailsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"automation-hub/internal/httpx"
)

func TestLLDAPClientListUsersSuccess(t *testing.T) {
	const (
		wantUser  = "cf-readonly"
		wantPass  = "super-secret-lldap-pass"
		issuedJWT = "jwt-token-xyz"
		wantQuery = "query { users { id email } }"
	)

	srv := httptest.NewServer(newFakeLLDAPHandler(t, wantUser, wantPass, issuedJWT, wantQuery))
	defer srv.Close()

	client := NewLLDAPClient(LLDAPConfig{
		BaseURL:          srv.URL + "/",
		Username:         wantUser,
		Password:         wantPass,
		HTTP:             httpx.Settings{},
		MaxResponseBytes: httpx.DefaultMaxResponseBytes,
	}, nil)

	users, err := client.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("ListUsers() error = %v", err)
	}
	want := []User{
		{ID: "admin", Email: ""},
		{ID: "alice", Email: "alice@example.com"},
	}
	if !reflect.DeepEqual(users, want) {
		t.Errorf("ListUsers() = %+v, want %+v", users, want)
	}
}

func newFakeLLDAPHandler(t *testing.T, wantUser, wantPass, issuedJWT, wantQuery string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/simple/login":
			handleFakeLLDAPLogin(t, w, r, wantUser, wantPass, issuedJWT)
		case "/api/graphql":
			handleFakeLLDAPGraphQL(t, w, r, issuedJWT, wantQuery)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func handleFakeLLDAPLogin(t *testing.T, w http.ResponseWriter, r *http.Request, wantUser, wantPass, issuedJWT string) {
	t.Helper()
	if r.Method != http.MethodPost {
		t.Errorf("login method = %s, want POST", r.Method)
	}
	var creds struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
		t.Fatalf("decode login body: %v", err)
	}
	if creds.Username != wantUser || creds.Password != wantPass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"token":"` + issuedJWT + `","refreshToken":"r"}`))
}

func handleFakeLLDAPGraphQL(t *testing.T, w http.ResponseWriter, r *http.Request, issuedJWT, wantQuery string) {
	t.Helper()
	if r.Method != http.MethodPost {
		t.Errorf("graphql method = %s, want POST", r.Method)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+issuedJWT {
		t.Errorf("Authorization = %q, want Bearer %s", got, issuedJWT)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode graphql body: %v", err)
	}
	if body.Query != wantQuery {
		t.Errorf("query = %q, want %q", body.Query, wantQuery)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"data":{"users":[{"id":"admin","email":""},{"id":"alice","email":"alice@example.com"}]}}`))
}

func TestLLDAPClientErrors(t *testing.T) {
	const sentinel = "do-not-leak-lldap-value"

	tests := []struct {
		name        string
		maxBytes    int64
		loginStatus int
		loginBody   string
		gqlStatus   int
		gqlBody     string
		wantErr     string
	}{
		{
			name:        "login unauthorized",
			loginStatus: http.StatusUnauthorized,
			loginBody:   `invalid credentials`,
			wantErr:     "lldap login failed",
		},
		{
			name:        "login missing token",
			loginStatus: http.StatusOK,
			loginBody:   `{"token":""}`,
			wantErr:     "missing token",
		},
		{
			name:        "login bad json",
			loginStatus: http.StatusOK,
			loginBody:   `{bad`,
			wantErr:     "decode lldap login response",
		},
		{
			name:        "graphql http 500",
			loginStatus: http.StatusOK,
			loginBody:   `{"token":"tok"}`,
			gqlStatus:   http.StatusInternalServerError,
			gqlBody:     `server error`,
			wantErr:     "lldap graphql failed",
		},
		{
			name:        "graphql error field",
			loginStatus: http.StatusOK,
			loginBody:   `{"token":"tok"}`,
			gqlStatus:   http.StatusOK,
			gqlBody:     `{"data":null,"errors":[{"message":"Unauthorized"}]}`,
			wantErr:     "Unauthorized",
		},
		{
			name:        "graphql missing users",
			loginStatus: http.StatusOK,
			loginBody:   `{"token":"tok"}`,
			gqlStatus:   http.StatusOK,
			gqlBody:     `{"data":{}}`,
			wantErr:     "missing users",
		},
		{
			name:        "graphql oversized body rejected by maxResponseBytes",
			maxBytes:    32,
			loginStatus: http.StatusOK,
			loginBody:   `{"token":"tok"}`,
			gqlStatus:   http.StatusOK,
			gqlBody:     `{"data":{"users":[{"id":"alice","email":"alice@example.com"}]}}`,
			wantErr:     "response body too large",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/auth/simple/login":
					w.WriteHeader(tt.loginStatus)
					_, _ = w.Write([]byte(tt.loginBody))
				case "/api/graphql":
					w.WriteHeader(tt.gqlStatus)
					_, _ = w.Write([]byte(tt.gqlBody))
				}
			}))
			defer srv.Close()

			client := NewLLDAPClientWithHTTP(srv.URL, "reader", sentinel, srv.Client(), tt.maxBytes, nil)
			_, err := client.ListUsers(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ListUsers() error = %v, want substring %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("error leaked sentinel value: %v", err)
			}
		})
	}
}
