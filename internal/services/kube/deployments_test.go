package kube

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"go.uber.org/zap"
)

type deploymentAnnotationsCase struct {
	name            string
	body            string
	wantAnnotations map[string]string
	wantRestartedAt string
}

func TestDeploymentAnnotations(t *testing.T) {
	tests := []deploymentAnnotationsCase{
		{
			name: "object annotations and template restartedAt decoded",
			body: `{
				"metadata": {"resourceVersion": "100"},
				"items": [{
					"metadata": {
						"name": "github-runner",
						"namespace": "infrastructure",
						"generation": 5,
						"annotations": {
							"deployment.kubernetes.io/revision": "5",
							"automation-hub.devidence.dev/restart-origin": "2026-12-01T10:00:00Z Telegram /restart by @px1"
						}
					},
					"spec": {
						"template": {
							"metadata": {
								"annotations": {
									"kubectl.kubernetes.io/restartedAt": "2026-12-01T10:00:00Z"
								}
							}
						}
					}
				}]
			}`,
			wantAnnotations: map[string]string{
				"deployment.kubernetes.io/revision":           "5",
				"automation-hub.devidence.dev/restart-origin": "2026-12-01T10:00:00Z Telegram /restart by @px1",
			},
			wantRestartedAt: "2026-12-01T10:00:00Z",
		},
		{
			name: "missing template annotation gives empty RestartedAt",
			body: `{
				"metadata": {"resourceVersion": "101"},
				"items": [{
					"metadata": {
						"name": "automation-hub",
						"namespace": "internal-apps",
						"generation": 8,
						"annotations": {"deployment.kubernetes.io/revision": "8"}
					},
					"spec": {
						"template": {}
					}
				}]
			}`,
			wantAnnotations: map[string]string{
				"deployment.kubernetes.io/revision": "8",
			},
			wantRestartedAt: "",
		},
		{
			name: "missing object and template annotations decode as nil and empty",
			body: `{
				"metadata": {"resourceVersion": "102"},
				"items": [{
					"metadata": {"name": "app", "namespace": "internal-apps", "generation": 1}
				}]
			}`,
			wantAnnotations: nil,
			wantRestartedAt: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertDeploymentAnnotationsCase(t, tt)
		})
	}
}

func assertDeploymentAnnotationsCase(t *testing.T, tt deploymentAnnotationsCase) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, tt.body)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	items, _, err := client.ListDeployments(context.Background())
	if err != nil {
		t.Fatalf("ListDeployments() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	if !maps.Equal(items[0].Annotations, tt.wantAnnotations) {
		t.Errorf("Annotations = %v, want %v", items[0].Annotations, tt.wantAnnotations)
	}
	if items[0].RestartedAt != tt.wantRestartedAt {
		t.Errorf("RestartedAt = %q, want %q", items[0].RestartedAt, tt.wantRestartedAt)
	}
}

type deploymentDecodeCase struct {
	name           string
	body           string
	wantContainers []Container
	wantImages     []string
}

func TestKubeDeploymentDecode(t *testing.T) {
	tests := []deploymentDecodeCase{
		{
			name: "decodes container names and images from two-container pod template",
			body: `{
				"metadata": {"resourceVersion": "200"},
				"items": [{
					"metadata": {"name": "automation-hub", "namespace": "internal-apps", "generation": 4},
					"spec": {
						"template": {
							"spec": {
								"containers": [
									{"name": "app", "image": "ghcr.io/example/app:1.2.0"},
									{"name": "sidecar", "image": "ghcr.io/example/sidecar:2.0.0"}
								]
							}
						}
					}
				}]
			}`,
			wantContainers: []Container{
				{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
				{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
			},
			wantImages: []string{"ghcr.io/example/app:1.2.0", "ghcr.io/example/sidecar:2.0.0"},
		},
		{
			name: "empty container list decodes as nil slices",
			body: `{
				"metadata": {"resourceVersion": "201"},
				"items": [{
					"metadata": {"name": "empty", "namespace": "internal-apps", "generation": 1}
				}]
			}`,
			wantContainers: nil,
			wantImages:     nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertDeploymentDecodeCase(t, tt)
		})
	}
}

func assertDeploymentDecodeCase(t *testing.T, tt deploymentDecodeCase) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, tt.body)
	}))
	defer server.Close()

	client := NewClientWithBaseURL("test-token", server.URL, server.Client(), zap.NewNop())
	items, _, err := client.ListDeployments(context.Background())
	if err != nil {
		t.Fatalf("ListDeployments() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	if !reflect.DeepEqual(items[0].Containers, tt.wantContainers) {
		t.Errorf("Containers = %+v, want %+v", items[0].Containers, tt.wantContainers)
	}
	if !reflect.DeepEqual(items[0].Images, tt.wantImages) {
		t.Errorf("Images = %+v, want %+v", items[0].Images, tt.wantImages)
	}
}
