package emailsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"automation-hub/internal/httpx"
)

func TestCloudflareClientListDestinationsPagination(t *testing.T) {
	const (
		accountID = "acct-123"
		apiToken  = "cf-test-token"
	)

	var seenPages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/accounts/"+accountID+"/email/routing/addresses" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+apiToken {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.URL.Query().Get("per_page"); got != strconv.Itoa(cloudflarePerPage) {
			t.Errorf("per_page = %q, want %d", got, cloudflarePerPage)
		}
		page := r.URL.Query().Get("page")
		seenPages = append(seenPages, page)
		w.Header().Set("Content-Type", "application/json")
		switch page {
		case "1":
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com","verified":"2026-01-01T00:00:00Z"},{"id":"2","email":"b@example.com","verified":null}],"result_info":{"page":1,"per_page":2,"count":2,"total_count":3,"total_pages":2}}`))
		case "2":
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"3","email":"c@example.com","verified":null}],"result_info":{"page":2,"per_page":2,"count":1,"total_count":3,"total_pages":2}}`))
		default:
			t.Fatalf("unexpected page %q", page)
		}
	}))
	defer srv.Close()

	client := NewCloudflareClient(CloudflareConfig{
		AccountID:        accountID,
		APIToken:         apiToken,
		APIURL:           srv.URL + "/",
		HTTP:             httpx.Settings{},
		MaxResponseBytes: httpx.DefaultMaxResponseBytes,
	}, nil)

	got, err := client.ListDestinations(context.Background())
	if err != nil {
		t.Fatalf("ListDestinations() error = %v", err)
	}
	if !reflect.DeepEqual(seenPages, []string{"1", "2"}) {
		t.Errorf("seenPages = %v, want [1 2]", seenPages)
	}
	if len(got) != 3 || got[0].Email != "a@example.com" || got[1].Email != "b@example.com" || got[2].Email != "c@example.com" {
		t.Errorf("got = %+v, want 3 destinations", got)
	}
}

func TestCloudflareClientListDestinationsEmptyAndDerivedTotalPages(t *testing.T) {
	t.Run("empty account", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[],"result_info":{"page":1,"per_page":50,"count":0,"total_count":0,"total_pages":0}}`))
		}))
		defer srv.Close()

		client := NewCloudflareClientWithHTTP("acc", "tok", srv.URL, srv.Client(), 0, nil)
		got, err := client.ListDestinations(context.Background())
		if err != nil {
			t.Fatalf("ListDestinations() error = %v", err)
		}
		if len(got) != 0 {
			t.Errorf("got = %+v, want empty", got)
		}
	})

	t.Run("total_pages omitted derived from total_count and per_page", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":1,"count":1,"total_count":2}}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"2","email":"b@example.com"}],"result_info":{"page":2,"per_page":1,"count":1,"total_count":2}}`))
		}))
		defer srv.Close()

		client := NewCloudflareClientWithHTTP("acc", "tok", srv.URL, srv.Client(), 0, nil)
		got, err := client.ListDestinations(context.Background())
		if err != nil {
			t.Fatalf("ListDestinations() error = %v", err)
		}
		if len(got) != 2 {
			t.Errorf("len(got) = %d, want 2", len(got))
		}
	})
}

func TestCloudflareClientListDestinationsPartialAndErrors(t *testing.T) {
	const sentinel = "do-not-leak-cf-value"

	tests := []struct {
		name     string
		maxBytes int64
		handler  http.HandlerFunc
		wantErr  string
	}{
		{
			name: "http 500 on page 2",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":1,"count":1,"total_count":2,"total_pages":2}}`))
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantErr: "page 2 failed",
		},
		{
			name: "success false with api error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}],"result":null}`))
			},
			wantErr: "Authentication error",
		},
		{
			name: "missing result_info",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}]}`))
			},
			wantErr: "missing result or result_info",
		},
		{
			name: "page number mismatch",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":2,"per_page":50,"count":1,"total_count":1,"total_pages":1}}`))
			},
			wantErr: "inconsistent result_info",
		},
		{
			name: "count mismatch",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":50,"count":2,"total_count":2,"total_pages":1}}`))
			},
			wantErr: "count mismatch",
		},
		{
			name: "missing pagination metadata when total_count > 0",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":0,"count":1,"total_count":2,"total_pages":0}}`))
			},
			wantErr: "missing pagination metadata",
		},
		{
			name: "empty intermediate page",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[],"result_info":{"page":1,"per_page":50,"count":0,"total_count":5,"total_pages":2}}`))
			},
			wantErr: "returned empty result",
		},
		{
			name: "final count fewer than total_count",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":50,"count":1,"total_count":5,"total_pages":1}}`))
			},
			wantErr: "partial",
		},
		{
			name: "excessive total_pages rejected",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":1,"count":1,"total_count":500,"total_pages":500}}`))
			},
			wantErr: "max 100",
		},
		{
			name:     "oversized body rejected by maxResponseBytes",
			maxBytes: 24,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"1","email":"a@example.com"}],"result_info":{"page":1,"per_page":50,"count":1,"total_count":1,"total_pages":1}}`))
			},
			wantErr: "response body too large",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()

			client := NewCloudflareClientWithHTTP("acc", sentinel, srv.URL, srv.Client(), tt.maxBytes, nil)
			_, err := client.ListDestinations(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ListDestinations() error = %v, want substring %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("error leaked sentinel value: %v", err)
			}
		})
	}
}

func TestCloudflareClientCreateDestinationSuccess(t *testing.T) {
	const (
		accountID = "acct-123"
		sentinel  = "cf-create-test-value"
	)

	var gotEmail string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/accounts/"+accountID+"/email/routing/addresses" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+sentinel {
			t.Errorf("Authorization = %q", got)
		}
		var body struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		gotEmail = body.Email
		_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":{"id":"new1","email":"new@example.com","verified":null}}`))
	}))
	defer srv.Close()

	client := NewCloudflareClientWithHTTP(accountID, sentinel, srv.URL, srv.Client(), 0, nil)
	if err := client.CreateDestination(context.Background(), "new@example.com"); err != nil {
		t.Fatalf("CreateDestination() error = %v", err)
	}
	if gotEmail != "new@example.com" {
		t.Errorf("posted email = %q, want new@example.com", gotEmail)
	}
}

func TestCloudflareClientCreateDestinationErrors(t *testing.T) {
	const (
		accountID = "acct-123"
		sentinel  = "cf-create-test-value"
	)

	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "http 403", status: http.StatusForbidden, body: `{"success":false}`, wantErr: "status 403"},
		{name: "api success false", status: http.StatusOK, body: `{"success":false,"errors":[{"code":2002,"message":"limit reached"}]}`, wantErr: "limit reached"},
		{name: "invalid json", status: http.StatusOK, body: `{bad`, wantErr: "decode cloudflare create destination response"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			client := NewCloudflareClientWithHTTP(accountID, sentinel, srv.URL, srv.Client(), 0, nil)
			err := client.CreateDestination(context.Background(), "new@example.com")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CreateDestination() error = %v, want substring %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("error leaked sentinel value: %v", err)
			}
		})
	}
}
