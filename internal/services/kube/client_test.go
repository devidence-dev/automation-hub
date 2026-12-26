package kube

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"automation-hub/internal/httpx"

	"go.uber.org/zap"
)

type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network unavailable")
}

// fixedClock is 2026-10-11 09:07:00 UTC, which is 1791709620 in Unix seconds.
func fixedClock() time.Time {
	return time.Date(2026, time.October, 11, 9, 7, 0, 0, time.UTC)
}

type restartPatchBody struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"template"`
	} `json:"spec"`
}

func decodeRestartPatch(t *testing.T, r *http.Request) restartPatchBody {
	t.Helper()

	if r.Method != http.MethodPatch {
		t.Errorf("method = %s, want PATCH", r.Method)
	}
	if r.URL.Path != "/apis/apps/v1/namespaces/infrastructure/deployments/github-runner" {
		t.Errorf("path = %s", r.URL.Path)
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		t.Errorf("Authorization header = %q", r.Header.Get("Authorization"))
	}
	if ct := r.Header.Get("Content-Type"); ct != mediaTypeStrategicMergePatch {
		t.Errorf("Content-Type = %q", ct)
	}

	body, _ := io.ReadAll(r.Body)
	var patch restartPatchBody
	if err := json.Unmarshal(body, &patch); err != nil {
		t.Fatalf("invalid patch body: %v", err)
	}
	if got := patch.Spec.Template.Metadata.Annotations["kubectl.kubernetes.io/restartedAt"]; got != "2026-10-11T09:07:00Z" {
		t.Errorf("restartedAt = %q, want 2026-10-11T09:07:00Z (body %s)", got, body)
	}
	return patch
}

type restartDeploymentCase struct {
	name             string
	originAnnotation string
	origin           string
	statusCode       int
	wantMetaAnn      map[string]string
	wantErr          bool
}

func TestRestartDeployment(t *testing.T) {
	tests := []restartDeploymentCase{
		{
			name:             "one PATCH carries both annotations with the same timestamp",
			originAnnotation: "automation-hub.devidence.dev/restart-origin",
			origin:           "Telegram /restart by @px1",
			statusCode:       http.StatusOK,
			wantMetaAnn: map[string]string{
				"automation-hub.devidence.dev/restart-origin": "2026-10-11T09:07:00Z Telegram /restart by @px1",
			},
		},
		{
			name:             "custom annotation key writes only under that key",
			originAnnotation: "ops.example.com/origin",
			origin:           "Telegram /restart_runner",
			statusCode:       http.StatusOK,
			wantMetaAnn: map[string]string{
				"ops.example.com/origin": "2026-10-11T09:07:00Z Telegram /restart_runner",
			},
		},
		{
			name:             "empty origin writes only restartedAt",
			originAnnotation: "automation-hub.devidence.dev/restart-origin",
			origin:           "",
			statusCode:       http.StatusOK,
			wantMetaAnn:      nil,
		},
		{
			name:             "empty annotation key writes only restartedAt",
			originAnnotation: "",
			origin:           "Telegram /restart",
			statusCode:       http.StatusOK,
			wantMetaAnn:      nil,
		},
		{
			name:             "403 forbidden returns an error",
			originAnnotation: "automation-hub.devidence.dev/restart-origin",
			origin:           "Telegram /restart by @px1",
			statusCode:       http.StatusForbidden,
			wantMetaAnn: map[string]string{
				"automation-hub.devidence.dev/restart-origin": "2026-10-11T09:07:00Z Telegram /restart by @px1",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRestartDeploymentCase(t, tt)
		})
	}
}

func runRestartDeploymentCase(t *testing.T, tt restartDeploymentCase) {
	t.Helper()
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		patch := decodeRestartPatch(t, r)
		if !reflect.DeepEqual(patch.Metadata.Annotations, tt.wantMetaAnn) {
			t.Errorf("metadata.annotations = %v, want %v", patch.Metadata.Annotations, tt.wantMetaAnn)
		}
		w.WriteHeader(tt.statusCode)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	client.now = fixedClock
	err := client.RestartDeployment(context.Background(), "infrastructure", "github-runner", tt.originAnnotation, tt.origin)
	if (err != nil) != tt.wantErr {
		t.Fatalf("RestartDeployment() error = %v, wantErr %v", err, tt.wantErr)
	}
	if requests != 1 {
		t.Errorf("PATCH requests = %d, want 1", requests)
	}
}

func TestRestartDeploymentErrorStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
	}{
		{name: "forbidden", statusCode: http.StatusForbidden},
		{name: "not found", statusCode: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				decodeRestartPatch(t, r)
				w.WriteHeader(tt.statusCode)
			}))
			defer server.Close()

			client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
			client.now = fixedClock
			if err := client.RestartDeployment(context.Background(), "infrastructure", "github-runner", "", ""); err == nil {
				t.Fatal("RestartDeployment() error = nil, want error")
			}
		})
	}
}

func TestRestartDeploymentNetworkError(t *testing.T) {
	client := NewClientWithBaseURL("token", "https://example.test", &http.Client{Transport: failingRoundTripper{}}, zap.NewNop())
	err := client.RestartDeployment(context.Background(), "infrastructure", "github-runner", "", "")
	if err == nil || !strings.Contains(err.Error(), "network unavailable") {
		t.Fatalf("RestartDeployment() error = %v", err)
	}
}

func TestNewInClusterClientOutsideCluster(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	if _, err := NewInClusterClient(zap.NewNop(), httpx.Settings{}, httpx.DefaultMaxResponseBytes); err == nil {
		t.Fatal("NewInClusterClient() error = nil, want error when not running in a cluster")
	}
}

func TestInClusterSettingsUseCA(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})

	got, err := withServiceAccountCA(httpx.Settings{Timeout: 20 * time.Second, MaxIdleConns: 7}, caPEM)
	if err != nil {
		t.Fatalf("withServiceAccountCA() error = %v", err)
	}
	if got.Timeout != 20*time.Second || got.MaxIdleConns != 7 {
		t.Errorf("settings not kept: timeout %v, max idle %d", got.Timeout, got.MaxIdleConns)
	}
	if got.TLSConfig == nil || got.TLSConfig.RootCAs == nil {
		t.Fatal("TLSConfig.RootCAs not set")
	}
	opts := x509.VerifyOptions{Roots: got.TLSConfig.RootCAs, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if _, err := server.Certificate().Verify(opts); err != nil {
		t.Errorf("CA pool does not trust the service account CA: %v", err)
	}

	if _, err := withServiceAccountCA(httpx.Settings{}, []byte("not a certificate")); err == nil {
		t.Error("withServiceAccountCA() accepted a non-PEM CA")
	}
}

func TestDoJSONCapsErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, strings.Repeat("x", 4096))
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	client.maxBytes = 1024
	err := client.doJSON(context.Background(), apiCall{method: http.MethodGet, endpoint: server.URL, wantStatus: http.StatusOK})
	if !errors.Is(err, httpx.ErrResponseTooLarge) {
		t.Fatalf("doJSON() error = %v, want errors.Is(ErrResponseTooLarge)", err)
	}
	if !strings.Contains(err.Error(), "500 Internal Server Error") || !strings.Contains(err.Error(), "1024") {
		t.Errorf("error = %q, want status 500 Internal Server Error and limit 1024", err.Error())
	}
}

// TestDoJSONAcceptsTrailingBytes checks that a 200 body is decoded from its first JSON value, as
// json.Decoder did before, so bytes after the object do not fail the call.
func TestDoJSONAcceptsTrailingBytes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"metadata":{"generation":7}} trailing bytes`)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	var out struct {
		Metadata struct {
			Generation int64 `json:"generation"`
		} `json:"metadata"`
	}
	err := client.doJSON(context.Background(), apiCall{method: http.MethodGet, endpoint: server.URL, wantStatus: http.StatusOK, out: &out})
	if err != nil {
		t.Fatalf("doJSON() error = %v, want the first JSON value decoded", err)
	}
	if out.Metadata.Generation != 7 {
		t.Errorf("generation = %d, want 7", out.Metadata.Generation)
	}
}

func deploymentJSON(generation, observedGeneration int64, replicas, updated, ready, available int32) string {
	body, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"generation": generation},
		"spec":     map[string]any{"replicas": replicas},
		"status": map[string]any{
			"observedGeneration": observedGeneration,
			"replicas":           replicas,
			"updatedReplicas":    updated,
			"readyReplicas":      ready,
			"availableReplicas":  available,
		},
	})
	return string(body)
}

func TestWaitForRolloutReturnsOnceReady(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/apis/apps/v1/namespaces/infrastructure/deployments/github-runner" {
			t.Errorf("path = %s", r.URL.Path)
		}
		n := atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
		if n < 3 {
			// Still rolling out: old pod terminating, new one not ready yet.
			_, _ = w.Write([]byte(deploymentJSON(2, 2, 1, 1, 0, 0)))
			return
		}
		_, _ = w.Write([]byte(deploymentJSON(2, 2, 1, 1, 1, 1)))
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	err := client.WaitForRollout(context.Background(), "infrastructure", "github-runner", 10*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitForRollout() error = %v", err)
	}
	if requests < 3 {
		t.Errorf("requests = %d, want at least 3 polls before ready", requests)
	}
}

func TestWaitForRolloutTimesOutWhileNotReady(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(deploymentJSON(2, 2, 1, 1, 0, 0)))
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	err := client.WaitForRollout(ctx, "infrastructure", "github-runner", 10*time.Millisecond)
	if err == nil {
		t.Fatal("WaitForRollout() error = nil, want a timeout error")
	}
}

func TestWaitForRolloutHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	err := client.WaitForRollout(context.Background(), "infrastructure", "github-runner", 10*time.Millisecond)
	if err == nil {
		t.Fatal("WaitForRollout() error = nil, want error")
	}
}

func TestNewClientWithBaseURLUsesDefaults(t *testing.T) {
	client := NewClientWithBaseURL("token", "https://example.test/", nil, nil)
	if client.httpClient == nil || client.logger == nil {
		t.Fatal("NewClientWithBaseURL() did not initialize defaults")
	}
	if client.baseURL != "https://example.test" {
		t.Errorf("baseURL = %q", client.baseURL)
	}
	if client.maxBytes != httpx.DefaultMaxResponseBytes {
		t.Errorf("maxBytes = %d, want %d", client.maxBytes, httpx.DefaultMaxResponseBytes)
	}
}

func TestCreateJobFromCronJob(t *testing.T) {
	const cronJobBody = `{
	  "metadata": {"name": "dependency-report", "uid": "uid-123"},
	  "spec": {"suspend": true, "jobTemplate": {
	    "metadata": {"labels": {"app.kubernetes.io/name": "dependency-report"}, "annotations": {"team": "ops"}},
	    "spec": {"backoffLimit": 0, "futureField": {"x": 1}, "template": {"spec": {"restartPolicy": "Never"}}}
	  }}
	}`
	tests := []struct {
		name       string
		postStatus int
		wantErr    string
	}{
		{name: "created", postStatus: http.StatusCreated},
		{name: "forbidden", postStatus: http.StatusForbidden, wantErr: "403"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runCreateJobCase(t, cronJobBody, tt.postStatus, tt.wantErr)
		})
	}
}

// runCreateJobCase runs CreateJobFromCronJob against a fake API server that
// serves body as the CronJob and answers the Job POST with postStatus.
func runCreateJobCase(t *testing.T, body string, postStatus int, wantErr string) {
	t.Helper()
	var posted map[string]any
	server := newCronJobAPIServer(t, body, postStatus, &posted)
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	client.now = func() time.Time { return time.Unix(1791763200, 0) }
	name, err := client.CreateJobFromCronJob(context.Background(), "internal-apps", "dependency-report")

	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("error = %v, want it to contain %q", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("CreateJobFromCronJob() error = %v", err)
	}
	if name != "dependency-report-manual-1791763200" {
		t.Errorf("name = %q", name)
	}
	assertPostedJob(t, posted, name)
}

// newCronJobAPIServer serves the CronJob GET with body and answers the Job POST
// with postStatus, storing the posted Job in posted.
func newCronJobAPIServer(t *testing.T, body string, postStatus int, posted *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/internal-apps/cronjobs/dependency-report":
			_, _ = io.WriteString(w, body)
		case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/internal-apps/jobs":
			if err := json.NewDecoder(r.Body).Decode(posted); err != nil {
				t.Errorf("decode job: %v", err)
			}
			w.WriteHeader(postStatus)
			_, _ = io.WriteString(w, `{"message":"jobs is forbidden"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
}

// assertPostedJob checks the Job posted for the dependency-report CronJob: its
// metadata, the copied template and the spec copied as-is.
func assertPostedJob(t *testing.T, posted map[string]any, name string) {
	t.Helper()
	meta := posted["metadata"].(map[string]any)
	if meta["name"] != name || meta["namespace"] != "internal-apps" {
		t.Errorf("metadata = %v", meta)
	}
	if got := meta["labels"].(map[string]any)["app.kubernetes.io/name"]; got != "dependency-report" {
		t.Errorf("label = %v", got)
	}
	ann := meta["annotations"].(map[string]any)
	if ann["cronjob.kubernetes.io/instantiate"] != "manual" || ann["team"] != "ops" {
		t.Errorf("annotations = %v", ann)
	}
	owner := meta["ownerReferences"].([]any)[0].(map[string]any)
	if owner["kind"] != "CronJob" || owner["name"] != "dependency-report" || owner["uid"] != "uid-123" || owner["controller"] != true {
		t.Errorf("ownerReference = %v", owner)
	}
	if _, set := owner["blockOwnerDeletion"]; set {
		t.Error("blockOwnerDeletion must not be set: kubectl omits it")
	}
	spec := posted["spec"].(map[string]any)
	if spec["backoffLimit"] != float64(0) || spec["futureField"] == nil {
		t.Errorf("job spec was not copied as-is: %v", spec)
	}
}

func TestCreateJobFromCronJobGetError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	if _, err := client.CreateJobFromCronJob(context.Background(), "internal-apps", "missing"); err == nil || !strings.Contains(err.Error(), "get cronjob") {
		t.Fatalf("error = %v, want get cronjob failure", err)
	}
}

func TestCreateJobFromCronJobCapsCronJobBody(t *testing.T) {
	body := `{"metadata":{"name":"dependency-report","uid":"uid-123"},"spec":{"jobTemplate":{"spec":{"pad":"` +
		strings.Repeat("a", 4096) + `"}}}}`
	var posted map[string]any
	server := newCronJobAPIServer(t, body, http.StatusCreated, &posted)
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	client.maxBytes = 1024
	_, err := client.CreateJobFromCronJob(context.Background(), "internal-apps", "dependency-report")
	if !errors.Is(err, httpx.ErrResponseTooLarge) {
		t.Fatalf("CreateJobFromCronJob() error = %v, want errors.Is(ErrResponseTooLarge)", err)
	}
	if !strings.Contains(err.Error(), "200 OK") || !strings.Contains(err.Error(), "1024") {
		t.Errorf("error = %q, want status 200 OK and limit 1024", err.Error())
	}
	if posted != nil {
		t.Errorf("a Job was posted for a truncated CronJob: %v", posted)
	}
}

func TestJobNameUsesInjectedClock(t *testing.T) {
	const cronJobBody = `{"metadata":{"name":"ops-cleanup","uid":"uid-456"},"spec":{"jobTemplate":{"spec":{}}}}`
	var posted map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/internal-apps/cronjobs/ops-cleanup":
			_, _ = io.WriteString(w, cronJobBody)
		case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/internal-apps/jobs":
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Errorf("decode job: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	client.now = fixedClock
	name, err := client.CreateJobFromCronJob(context.Background(), "internal-apps", "ops-cleanup")
	if err != nil {
		t.Fatalf("CreateJobFromCronJob() error = %v", err)
	}
	if name != "ops-cleanup-manual-1791709620" {
		t.Errorf("name = %q, want ops-cleanup-manual-1791709620", name)
	}
	if meta, _ := posted["metadata"].(map[string]any); meta["name"] != name {
		t.Errorf("posted metadata = %v", posted["metadata"])
	}
}

// listDeploymentsCase is one ListDeployments scenario: the reply the fake API serves and what the list must decode to.
type listDeploymentsCase struct {
	name      string
	status    int
	body      string
	maxBytes  int64
	wantRV    string
	wantItems []Deployment
	wantErr   string
}

func TestListDeployments(t *testing.T) {
	const listBody = `{
	  "metadata": {"resourceVersion": "104233"},
	  "items": [
	    {
	      "metadata": {
	        "name": "automation-hub",
	        "namespace": "internal-apps",
	        "resourceVersion": "104200",
	        "generation": 8,
	        "annotations": {"deployment.kubernetes.io/revision": "12"}
	      },
	      "spec": {
	        "replicas": 2,
	        "template": {
	          "spec": {
	            "containers": [
	              {"name": "hub", "image": "ghcr.io/example/automation-hub:v1.2.3"},
	              {"name": "sidecar", "image": "ghcr.io/example/proxy@sha256:abc123"}
	            ]
	          }
	        }
	      },
	      "status": {
	        "observedGeneration": 8,
	        "replicas": 2,
	        "updatedReplicas": 2,
	        "readyReplicas": 2,
	        "availableReplicas": 2,
	        "conditions": [
	          {"type": "Available", "status": "True", "reason": "MinimumReplicasAvailable", "message": "Deployment has minimum availability."},
	          {"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable", "message": "ReplicaSet has successfully progressed."}
	        ]
	      }
	    },
	    {
	      "metadata": {
	        "name": "github-runner",
	        "namespace": "infrastructure",
	        "resourceVersion": "104210",
	        "generation": 5
	      },
	      "spec": {
	        "template": {
	          "spec": {
	            "containers": [{"name": "runner", "image": "ghcr.io/example/runner:latest"}]
	          }
	        }
	      },
	      "status": {
	        "observedGeneration": 4,
	        "replicas": 1,
	        "updatedReplicas": 1,
	        "readyReplicas": 0,
	        "availableReplicas": 0,
	        "conditions": [
	          {"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "ReplicaSet timed out."}
	        ]
	      }
	    }
	  ]
	}`

	tests := []listDeploymentsCase{
		{
			name:   "decodes items, resourceVersion, conditions, revision annotation, and images",
			status: http.StatusOK,
			body:   listBody,
			wantRV: "104233",
			wantItems: []Deployment{
				{
					Name:               "automation-hub",
					Namespace:          "internal-apps",
					ResourceVersion:    "104200",
					Generation:         8,
					ObservedGeneration: 8,
					Replicas:           2,
					StatusReplicas:     2,
					UpdatedReplicas:    2,
					ReadyReplicas:      2,
					AvailableReplicas:  2,
					Revision:           "12",
					Annotations:        map[string]string{"deployment.kubernetes.io/revision": "12"},
					Images:             []string{"ghcr.io/example/automation-hub:v1.2.3", "ghcr.io/example/proxy@sha256:abc123"},
					Containers: []Container{
						{Name: "hub", Image: "ghcr.io/example/automation-hub:v1.2.3"},
						{Name: "sidecar", Image: "ghcr.io/example/proxy@sha256:abc123"},
					},
					Conditions: []DeploymentCondition{
						{Type: "Available", Status: "True", Reason: "MinimumReplicasAvailable", Message: "Deployment has minimum availability."},
						{Type: "Progressing", Status: "True", Reason: "NewReplicaSetAvailable", Message: "ReplicaSet has successfully progressed."},
					},
				},
				{
					Name:               "github-runner",
					Namespace:          "infrastructure",
					ResourceVersion:    "104210",
					Generation:         5,
					ObservedGeneration: 4,
					Replicas:           1, // spec.replicas omitted defaults to 1
					StatusReplicas:     1,
					UpdatedReplicas:    1,
					ReadyReplicas:      0,
					AvailableReplicas:  0,
					Revision:           "",
					Images:             []string{"ghcr.io/example/runner:latest"},
					Containers: []Container{
						{Name: "runner", Image: "ghcr.io/example/runner:latest"},
					},
					Conditions: []DeploymentCondition{
						{Type: "Progressing", Status: "False", Reason: "ProgressDeadlineExceeded", Message: "ReplicaSet timed out."},
					},
				},
			},
		},
		{
			name:    "forbidden status returns error",
			status:  http.StatusForbidden,
			body:    `{"message":"deployments is forbidden"}`,
			wantErr: "403",
		},
		{
			name:     "oversized body returns ErrResponseTooLarge",
			status:   http.StatusOK,
			body:     listBody,
			maxBytes: 64,
			wantErr:  httpx.ErrResponseTooLarge.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newListDeploymentsServer(t, tt)
			defer server.Close()

			client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
			if tt.maxBytes > 0 {
				client.maxBytes = tt.maxBytes
			}
			got, rv, err := client.ListDeployments(context.Background())
			if tt.wantErr != "" {
				assertListDeploymentsError(t, err, tt.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("ListDeployments() error = %v", err)
			}
			assertListDeploymentsResult(t, tt, got, rv)
		})
	}
}

// newListDeploymentsServer serves tt.body with tt.status and checks the request is an authorized GET of the deployments path.
func newListDeploymentsServer(t *testing.T, tt listDeploymentsCase) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != deploymentsPath {
			t.Errorf("path = %s, want %s", r.URL.Path, deploymentsPath)
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(tt.status)
		_, _ = io.WriteString(w, tt.body)
	}))
}

// assertListDeploymentsError checks err is set and names wantErr.
func assertListDeploymentsError(t *testing.T, err error, wantErr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("ListDeployments() error = %v, want substring %q", err, wantErr)
	}
}

// assertListDeploymentsResult checks the resourceVersion, the decoded items and the rollout state of each item.
func assertListDeploymentsResult(t *testing.T, tt listDeploymentsCase, got []Deployment, rv string) {
	t.Helper()
	if rv != tt.wantRV {
		t.Errorf("resourceVersion = %q, want %q", rv, tt.wantRV)
	}
	if !reflect.DeepEqual(got, tt.wantItems) {
		t.Errorf("items =\n%+v\nwant\n%+v", got, tt.wantItems)
	}
	if !got[0].RolloutComplete() {
		t.Errorf("got[0].RolloutComplete() = false, want true")
	}
	if got[1].RolloutComplete() {
		t.Errorf("got[1].RolloutComplete() = true, want false")
	}
}

func TestWatchClientHasNoOverallTimeout(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()

	saDir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(saDir, "token"), []byte("sa-token\n"), 0600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	if err := os.WriteFile(filepath.Join(saDir, "ca.crt"), caPEM, 0600); err != nil {
		t.Fatalf("write ca.crt: %v", err)
	}

	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")

	settings := httpx.Settings{
		Timeout:             15 * time.Second,
		DialTimeout:         10 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		KeepAlive:           30 * time.Second,
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
	}
	client, err := newInClusterClient(saDir, zap.NewNop(), settings, httpx.DefaultMaxResponseBytes)
	if err != nil {
		t.Fatalf("newInClusterClient() error = %v", err)
	}
	if client.httpClient.Timeout != 15*time.Second {
		t.Errorf("httpClient.Timeout = %v, want 15s", client.httpClient.Timeout)
	}
	if client.watchClient == nil {
		t.Fatal("watchClient = nil")
	}
	if client.watchClient.Timeout != 0 {
		t.Errorf("watchClient.Timeout = %v, want 0", client.watchClient.Timeout)
	}
	tr, ok := client.watchClient.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs == nil {
		t.Fatal("watchClient transport did not inherit service account CA")
	}
}

func TestWatchOutlivesRequestTimeout(t *testing.T) {
	const requestTimeout = 40 * time.Millisecond
	const streamDelay = 120 * time.Millisecond

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("timeoutSeconds") {
			t.Errorf("unexpected timeoutSeconds query parameter: %s", r.URL.RawQuery)
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("ResponseWriter does not support Flush")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"type":"ADDED","object":{"metadata":{"name":"app","namespace":"internal-apps","resourceVersion":"100","generation":1}}}`+"\n")
		flusher.Flush()

		time.Sleep(streamDelay)
		_, _ = io.WriteString(w, `{"type":"MODIFIED","object":{"metadata":{"name":"app","namespace":"internal-apps","resourceVersion":"101","generation":2}}}`+"\n")
		flusher.Flush()
	}))
	defer server.Close()

	httpClient := server.Client()
	httpClient.Timeout = requestTimeout
	client := NewClientWithBaseURL("test-token", server.URL, httpClient, zap.NewNop())

	var events []WatchEvent[Deployment]
	if err := client.WatchDeployments(context.Background(), "99", func(ev WatchEvent[Deployment]) {
		events = append(events, ev)
	}); err != nil {
		t.Fatalf("WatchDeployments() error = %v, want stream to outlive request timeout", err)
	}
	if len(events) != 2 {
		t.Fatalf("received %d events, want 2: %+v", len(events), events)
	}
	if events[0].ResourceVersion != "100" || events[1].ResourceVersion != "101" {
		t.Errorf("event resourceVersions = [%s, %s], want [100, 101]", events[0].ResourceVersion, events[1].ResourceVersion)
	}
}

func TestRolloutComplete(t *testing.T) {
	tests := []struct {
		name string
		dep  Deployment
		want bool
	}{
		{
			name: "complete single replica",
			dep:  Deployment{Generation: 2, ObservedGeneration: 2, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
			want: true,
		},
		{
			name: "surge state with old pod still present is not complete",
			dep:  Deployment{Generation: 2, ObservedGeneration: 2, Replicas: 1, StatusReplicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
			want: false,
		},
		{
			name: "scale to zero completes when no pods remain",
			dep:  Deployment{Generation: 3, ObservedGeneration: 3, Replicas: 0, StatusReplicas: 0, UpdatedReplicas: 0, ReadyReplicas: 0, AvailableReplicas: 0},
			want: true,
		},
		{
			name: "scale to zero is not complete while old pod terminates",
			dep:  Deployment{Generation: 3, ObservedGeneration: 3, Replicas: 0, StatusReplicas: 1, UpdatedReplicas: 0, ReadyReplicas: 0, AvailableReplicas: 0},
			want: false,
		},
		{
			name: "unobserved generation is not complete",
			dep:  Deployment{Generation: 3, ObservedGeneration: 2, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.dep.RolloutComplete(); got != tt.want {
				t.Errorf("RolloutComplete() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWaitForRolloutWaitsPastSurgeState(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&requests, 1)
		statusReplicas := int32(2) // old pod still surging
		if n >= 3 {
			statusReplicas = 1
		}
		w.WriteHeader(http.StatusOK)
		body, _ := json.Marshal(map[string]any{
			"metadata": map[string]any{"generation": 2},
			"spec":     map[string]any{"replicas": 1},
			"status": map[string]any{
				"observedGeneration": 2,
				"replicas":           statusReplicas,
				"updatedReplicas":    1,
				"readyReplicas":      1,
				"availableReplicas":  1,
			},
		})
		_, _ = w.Write(body)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	if err := client.WaitForRollout(context.Background(), "infrastructure", "github-runner", 10*time.Millisecond); err != nil {
		t.Fatalf("WaitForRollout() error = %v", err)
	}
	if requests < 3 {
		t.Errorf("requests = %d, want at least 3 polls while surge pod exists", requests)
	}
}

func TestServiceAccountTokenRotation(t *testing.T) {
	var gotAuth []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		if r.URL.Query().Get("watch") == "true" {
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"resourceVersion":"1"},"items":[]}`)
	}))
	defer server.Close()

	saDir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(saDir, "ca.crt"), caPEM, 0600); err != nil {
		t.Fatalf("write ca.crt: %v", err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")

	if _, err := newInClusterClient(saDir, zap.NewNop(), httpx.Settings{Timeout: time.Second}, httpx.DefaultMaxResponseBytes); err == nil {
		t.Fatal("newInClusterClient() succeeded without token file")
	}

	tokenFile := filepath.Join(saDir, "token")
	writeToken := func(val string) {
		t.Helper()
		if err := os.WriteFile(tokenFile, []byte(val), 0600); err != nil {
			t.Fatalf("write token: %v", err)
		}
	}
	writeToken("token-1\n")

	client, err := newInClusterClient(saDir, zap.NewNop(), httpx.Settings{Timeout: time.Second}, httpx.DefaultMaxResponseBytes)
	if err != nil {
		t.Fatalf("newInClusterClient() error = %v", err)
	}
	client.baseURL = server.URL
	client.httpClient = server.Client()
	watchClient := *server.Client()
	watchClient.Timeout = 0
	client.watchClient = &watchClient

	assertTokenSequence(t, client, tokenFile, writeToken, &gotAuth)
}

func assertTokenSequence(t *testing.T, client *Client, tokenFile string, writeToken func(string), gotAuth *[]string) {
	t.Helper()
	if _, _, err := client.ListDeployments(context.Background()); err != nil {
		t.Fatalf("first ListDeployments() error = %v", err)
	}
	writeToken("token-2\n")
	if _, _, err := client.ListDeployments(context.Background()); err != nil {
		t.Fatalf("second ListDeployments() error = %v", err)
	}
	writeToken("token-3\n")
	if err := client.WatchDeployments(context.Background(), "1", nil); err != nil {
		t.Fatalf("WatchDeployments() error = %v", err)
	}

	want := []string{"Bearer token-1", "Bearer token-2", "Bearer token-3"}
	if !reflect.DeepEqual(*gotAuth, want) {
		t.Errorf("Authorization headers = %v, want %v", *gotAuth, want)
	}

	if err := os.Remove(tokenFile); err != nil {
		t.Fatalf("remove token: %v", err)
	}
	if _, _, err := client.ListDeployments(context.Background()); err == nil || !strings.Contains(err.Error(), "read service account token") {
		t.Errorf("ListDeployments() after token removal error = %v, want read service account token", err)
	}
	if err := client.WatchDeployments(context.Background(), "1", nil); err == nil || !strings.Contains(err.Error(), "read service account token") {
		t.Errorf("WatchDeployments() after token removal error = %v, want read service account token", err)
	}
}
