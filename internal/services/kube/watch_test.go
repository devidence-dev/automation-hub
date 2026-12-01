package kube

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// watchTestCase is one WatchDeployments scenario: the stream the fake API serves and what the watch must report.
type watchTestCase struct {
	name        string
	rv          string
	maxBytes    int64
	status      int
	stream      string
	wantTypes   []WatchEventType
	wantRVs     []string
	wantErrIs   error
	wantErrText string
}

func TestWatchDeployments(t *testing.T) {
	tests := []watchTestCase{
		{
			name:   "normal events ADDED, MODIFIED, DELETED",
			rv:     "104200",
			status: http.StatusOK,
			stream: strings.Join([]string{
				`{"type":"ADDED","object":{"metadata":{"name":"hub","namespace":"internal-apps","resourceVersion":"104201","generation":1,"annotations":{"deployment.kubernetes.io/revision":"1"}},"spec":{"replicas":1,"template":{"spec":{"containers":[{"image":"ghcr.io/example/hub:v1"}]}}}}}`,
				`{"type":"MODIFIED","object":{"metadata":{"name":"hub","namespace":"internal-apps","resourceVersion":"104202","generation":2,"annotations":{"deployment.kubernetes.io/revision":"2"}},"spec":{"replicas":1,"template":{"spec":{"containers":[{"image":"ghcr.io/example/hub:v2"}]}}}}}`,
				`{"type":"DELETED","object":{"metadata":{"name":"hub","namespace":"internal-apps","resourceVersion":"104203","generation":2}}}`,
			}, "\n") + "\n",
			wantTypes: []WatchEventType{WatchAdded, WatchModified, WatchDeleted},
			wantRVs:   []string{"104201", "104202", "104203"},
		},
		{
			name:      "BOOKMARK event carries resourceVersion",
			rv:        "104233",
			status:    http.StatusOK,
			stream:    `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"104300"}}}` + "\n",
			wantTypes: []WatchEventType{WatchBookmark},
			wantRVs:   []string{"104300"},
		},
		{
			name:      "HTTP 410 Gone returns ErrResourceVersionGone",
			rv:        "99120",
			status:    http.StatusGone,
			stream:    `{"kind":"Status","code":410,"reason":"Expired","message":"too old resource version"}`,
			wantErrIs: ErrResourceVersionGone,
		},
		{
			name:      "ERROR event with code 410 returns ErrResourceVersionGone",
			rv:        "99120",
			status:    http.StatusOK,
			stream:    `{"type":"ERROR","object":{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Expired","message":"too old resource version: 99120 (104233)","code":410}}` + "\n",
			wantErrIs: ErrResourceVersionGone,
		},
		{
			name:        "ERROR event with non-410 code returns watch error",
			rv:          "104233",
			status:      http.StatusOK,
			stream:      `{"type":"ERROR","object":{"kind":"Status","code":500,"reason":"InternalError","message":"etcd timeout"}}` + "\n",
			wantErrText: "etcd timeout",
		},
		{
			name:        "oversized event line fails with event too large",
			rv:          "104233",
			maxBytes:    1024,
			status:      http.StatusOK,
			stream:      `{"type":"MODIFIED","object":{"metadata":{"name":"` + strings.Repeat("a", 4096) + `"}}}` + "\n",
			wantErrIs:   bufio.ErrTooLong,
			wantErrText: "event too large",
		},
		{
			name:   "clean stream close returns nil",
			rv:     "104300",
			status: http.StatusOK,
			stream: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newWatchServer(t, tt)
			defer server.Close()

			client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
			if tt.maxBytes > 0 {
				client.maxBytes = tt.maxBytes
			}

			gotTypes, gotRVs, err := collectWatchEvents(client, tt.rv)
			assertWatchError(t, err, tt)
			assertWatchEvents(t, tt, gotTypes, gotRVs)
		})
	}
}

// newWatchServer serves tt.stream with tt.status and checks each request against the watch contract.
func newWatchServer(t *testing.T, tt watchTestCase) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkWatchRequest(t, r, tt.rv)
		w.WriteHeader(tt.status)
		_, _ = io.WriteString(w, tt.stream)
	}))
}

// checkWatchRequest asserts the method, path, auth header and query of a watch request.
func checkWatchRequest(t *testing.T, r *http.Request, rv string) {
	t.Helper()
	if r.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", r.Method)
	}
	if r.URL.Path != deploymentsPath {
		t.Errorf("path = %s, want %s", r.URL.Path, deploymentsPath)
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	q := r.URL.Query()
	if q.Get("watch") != "true" {
		t.Errorf("watch query = %q, want true", q.Get("watch"))
	}
	if q.Get("resourceVersion") != rv {
		t.Errorf("resourceVersion query = %q, want %q", q.Get("resourceVersion"), rv)
	}
	if q.Has("timeoutSeconds") {
		t.Errorf("unexpected timeoutSeconds query param: %s", r.URL.RawQuery)
	}
}

// collectWatchEvents runs WatchDeployments and records each event's type and resourceVersion.
func collectWatchEvents(client *Client, rv string) ([]WatchEventType, []string, error) {
	var gotTypes []WatchEventType
	var gotRVs []string
	err := client.WatchDeployments(context.Background(), rv, func(ev WatchEvent[Deployment]) {
		gotTypes = append(gotTypes, ev.Type)
		gotRVs = append(gotRVs, ev.ResourceVersion)
	})
	return gotTypes, gotRVs, err
}

// assertWatchError checks err against the expected sentinel, message substring, or nil.
func assertWatchError(t *testing.T, err error, tt watchTestCase) {
	t.Helper()
	if tt.wantErrIs != nil {
		if !errors.Is(err, tt.wantErrIs) {
			t.Fatalf("WatchDeployments() error = %v, want errors.Is(%v)", err, tt.wantErrIs)
		}
	}
	if tt.wantErrText != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
			t.Fatalf("WatchDeployments() error = %v, want substring %q", err, tt.wantErrText)
		}
	}
	if tt.wantErrIs == nil && tt.wantErrText == "" && err != nil {
		t.Fatalf("WatchDeployments() error = %v, want nil", err)
	}
}

// assertWatchEvents checks the received event types and resourceVersions against the table.
func assertWatchEvents(t *testing.T, tt watchTestCase, gotTypes []WatchEventType, gotRVs []string) {
	t.Helper()
	if len(gotTypes) != len(tt.wantTypes) {
		t.Fatalf("event types = %v, want %v", gotTypes, tt.wantTypes)
	}
	for i := range tt.wantTypes {
		if gotTypes[i] != tt.wantTypes[i] || gotRVs[i] != tt.wantRVs[i] {
			t.Errorf("event[%d] = (%s, rv=%s), want (%s, rv=%s)", i, gotTypes[i], gotRVs[i], tt.wantTypes[i], tt.wantRVs[i])
		}
	}
}
