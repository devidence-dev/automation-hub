package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"go.uber.org/zap"
)

type applicationDecodeCase struct {
	name string
	raw  string
	want Application
}

func TestApplicationDecode(t *testing.T) {
	tests := []applicationDecodeCase{
		{
			name: "single-source revision decoded",
			raw: `{
				"metadata": {"name": "grafana", "namespace": "argocd", "resourceVersion": "55100"},
				"status": {
					"operationState": {
						"phase": "Failed",
						"startedAt": "2026-12-01T09:00:00Z",
						"syncResult": {"revision": "3f9c1ab"}
					},
					"sync": {"revision": "3f9c1ab"},
					"health": {"status": "Degraded"}
				}
			}`,
			want: Application{
				Name:               "grafana",
				Namespace:          "argocd",
				ResourceVersion:    "55100",
				OperationPhase:     "Failed",
				OperationStartedAt: "2026-12-01T09:00:00Z",
				SyncResultRevision: "3f9c1ab",
				SyncRevision:       "3f9c1ab",
				HealthStatus:       "Degraded",
			},
		},
		{
			name: "homelab multi-source sample with empty revision strings and revisions arrays",
			raw: `{
				"metadata": {"name": "media-stack", "namespace": "argocd", "resourceVersion": "55210"},
				"status": {
					"operationState": {
						"phase": "Succeeded",
						"startedAt": "2026-12-01T08:30:00Z",
						"syncResult": {
							"revision": "",
							"revisions": ["5.3.0","904c40b82f463f8c749e2914f28bf19e3a15afc3","904c40b82f463f8c749e2914f28bf19e3a15afc3"]
						}
					},
					"sync": {
						"revision": "",
						"revisions": ["5.3.0","904c40b82f463f8c749e2914f28bf19e3a15afc3","904c40b82f463f8c749e2914f28bf19e3a15afc3"]
					},
					"health": {"status": "Healthy"}
				}
			}`,
			want: Application{
				Name:               "media-stack",
				Namespace:          "argocd",
				ResourceVersion:    "55210",
				OperationPhase:     "Succeeded",
				OperationStartedAt: "2026-12-01T08:30:00Z",
				SyncResultRevision: "",
				SyncResultRevisions: []string{
					"5.3.0",
					"904c40b82f463f8c749e2914f28bf19e3a15afc3",
					"904c40b82f463f8c749e2914f28bf19e3a15afc3",
				},
				SyncRevision: "",
				SyncRevisions: []string{
					"5.3.0",
					"904c40b82f463f8c749e2914f28bf19e3a15afc3",
					"904c40b82f463f8c749e2914f28bf19e3a15afc3",
				},
				HealthStatus: "Healthy",
			},
		},
		{
			name: "missing status.health gives empty health status",
			raw: `{
				"metadata": {"name": "pending-app", "namespace": "argocd", "resourceVersion": "55211"},
				"status": {
					"sync": {"revisions": ["5.3.0"]}
				}
			}`,
			want: Application{
				Name:            "pending-app",
				Namespace:       "argocd",
				ResourceVersion: "55211",
				SyncRevisions:   []string{"5.3.0"},
				HealthStatus:    "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertApplicationDecodeCase(t, tt)
		})
	}
}

func assertApplicationDecodeCase(t *testing.T, tt applicationDecodeCase) {
	t.Helper()
	var raw rawApplication
	if err := json.Unmarshal([]byte(tt.raw), &raw); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	got := raw.summary()
	if !reflect.DeepEqual(got, tt.want) {
		t.Errorf("summary() = %+v, want %+v", got, tt.want)
	}
}

type applicationWatchCase struct {
	name        string
	namespace   string
	listBody    string
	watchStatus int
	watchStream string
	wantPath    string
	wantListRV  string
	wantListLen int
	wantTypes   []WatchEventType
	wantRVs     []string
	wantErrIs   error
	wantErrText string
}

func TestListWatchApplications(t *testing.T) {
	listJSON := `{
		"metadata": {"resourceVersion": "55210"},
		"items": [{
			"metadata": {"name": "media-stack", "namespace": "argocd", "resourceVersion": "55209"},
			"status": {
				"sync": {"revisions": ["5.3.0","904c40b82f463f8c749e2914f28bf19e3a15afc3"]},
				"health": {"status": "Healthy"}
			}
		}]
	}`

	tests := []applicationWatchCase{
		{
			name:        "list decode and watch events in default namespace",
			namespace:   "argocd",
			listBody:    listJSON,
			watchStatus: http.StatusOK,
			watchStream: strings.Join([]string{
				`{"type":"MODIFIED","object":{"metadata":{"name":"media-stack","namespace":"argocd","resourceVersion":"55211"},"status":{"operationState":{"phase":"Failed","startedAt":"2026-12-01T09:00:00Z"},"health":{"status":"Degraded"}}}}`,
				`{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"55212"}}}`,
				`{"type":"DELETED","object":{"metadata":{"name":"media-stack","namespace":"argocd","resourceVersion":"55213"}}}`,
			}, "\n") + "\n",
			wantPath:    "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications",
			wantListRV:  "55210",
			wantListLen: 1,
			wantTypes:   []WatchEventType{WatchModified, WatchBookmark, WatchDeleted},
			wantRVs:     []string{"55211", "55212", "55213"},
		},
		{
			name:        "HTTP 410 Gone returns ErrResourceVersionGone for relist",
			namespace:   "argocd",
			listBody:    listJSON,
			watchStatus: http.StatusGone,
			watchStream: `{"kind":"Status","code":410,"reason":"Expired","message":"too old resource version"}`,
			wantPath:    "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications",
			wantListRV:  "55210",
			wantListLen: 1,
			wantErrIs:   ErrResourceVersionGone,
		},
		{
			name:        "ERROR event code 410 returns ErrResourceVersionGone",
			namespace:   "gitops",
			listBody:    `{"metadata":{"resourceVersion":"10"},"items":[]}`,
			watchStatus: http.StatusOK,
			watchStream: `{"type":"ERROR","object":{"kind":"Status","code":410,"reason":"Expired","message":"too old"}}` + "\n",
			wantPath:    "/apis/argoproj.io/v1alpha1/namespaces/gitops/applications",
			wantListRV:  "10",
			wantListLen: 0,
			wantErrIs:   ErrResourceVersionGone,
		},
		{
			name:        "malformed watch object returns decode error",
			namespace:   "argocd",
			listBody:    `{"metadata":{"resourceVersion":"20"},"items":[]}`,
			watchStatus: http.StatusOK,
			watchStream: `{"type":"MODIFIED","object":"not-an-object"}` + "\n",
			wantPath:    "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications",
			wantListRV:  "20",
			wantListLen: 0,
			wantErrText: "decode application watch event",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runApplicationWatchCase(t, tt)
		})
	}
}

func runApplicationWatchCase(t *testing.T, tt applicationWatchCase) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveApplicationRequest(t, w, r, tt)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	items, rv, err := client.ListApplications(context.Background(), tt.namespace)
	if err != nil {
		t.Fatalf("ListApplications() error = %v", err)
	}
	if len(items) != tt.wantListLen || rv != tt.wantListRV {
		t.Fatalf("ListApplications() = (%d items, rv=%q), want (%d items, rv=%q)", len(items), rv, tt.wantListLen, tt.wantListRV)
	}

	gotTypes, gotRVs, err := collectApplicationWatchEvents(client, tt.namespace, rv)
	assertApplicationWatchError(t, err, tt)
	assertApplicationWatchEvents(t, tt, gotTypes, gotRVs)
}

func serveApplicationRequest(t *testing.T, w http.ResponseWriter, r *http.Request, tt applicationWatchCase) {
	t.Helper()
	if r.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", r.Method)
	}
	if r.URL.Path != tt.wantPath {
		t.Errorf("path = %s, want %s", r.URL.Path, tt.wantPath)
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	if r.URL.Query().Get("watch") == "true" {
		if r.URL.Query().Get("resourceVersion") != tt.wantListRV {
			t.Errorf("watch resourceVersion = %q, want %q", r.URL.Query().Get("resourceVersion"), tt.wantListRV)
		}
		w.WriteHeader(tt.watchStatus)
		_, _ = io.WriteString(w, tt.watchStream)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, tt.listBody)
}

func collectApplicationWatchEvents(client *Client, namespace, rv string) ([]WatchEventType, []string, error) {
	var gotTypes []WatchEventType
	var gotRVs []string
	err := client.WatchApplications(context.Background(), namespace, rv, func(ev WatchEvent[Application]) {
		gotTypes = append(gotTypes, ev.Type)
		gotRVs = append(gotRVs, ev.ResourceVersion)
	})
	return gotTypes, gotRVs, err
}

func assertApplicationWatchError(t *testing.T, err error, tt applicationWatchCase) {
	t.Helper()
	if tt.wantErrIs != nil {
		if !errors.Is(err, tt.wantErrIs) {
			t.Fatalf("WatchApplications() error = %v, want errors.Is(%v)", err, tt.wantErrIs)
		}
		return
	}
	if tt.wantErrText != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
			t.Fatalf("WatchApplications() error = %v, want substring %q", err, tt.wantErrText)
		}
		return
	}
	if err != nil {
		t.Fatalf("WatchApplications() error = %v, want nil", err)
	}
}

func assertApplicationWatchEvents(t *testing.T, tt applicationWatchCase, gotTypes []WatchEventType, gotRVs []string) {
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

func TestListApplicationsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "forbidden")
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	_, _, err := client.ListApplications(context.Background(), "argocd")
	if err == nil || !strings.Contains(err.Error(), "list applications") {
		t.Fatalf("ListApplications() error = %v, want list applications error", err)
	}
}
