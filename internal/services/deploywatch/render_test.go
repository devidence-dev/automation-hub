package deploywatch

import (
	"maps"
	"testing"

	"automation-hub/internal/services/kube"
)

func TestRevisionAndImages(t *testing.T) {
	t.Run("revision", testRevisionCases)
	t.Run("dropEmptyVars", testDropEmptyVarsCases)
}

func testRevisionCases(t *testing.T) {
	tests := []struct {
		name string
		dep  kube.Deployment
		want string
	}{
		{
			name: "annotation present",
			dep:  kube.Deployment{Generation: 8, Revision: "12"},
			want: "12",
		},
		{
			name: "annotation missing falls back to generation",
			dep:  kube.Deployment{Generation: 8},
			want: "8",
		},
		{
			name: "blank annotation falls back to generation",
			dep:  kube.Deployment{Generation: 8, Revision: "   "},
			want: "8",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRevision(t, tt.dep, tt.want)
		})
	}
}

func assertRevision(t *testing.T, dep kube.Deployment, want string) {
	t.Helper()
	if got := deploymentRevision(dep); got != want {
		t.Errorf("deploymentRevision() = %q, want %q", got, want)
	}
}

func testDropEmptyVarsCases(t *testing.T) {
	tests := []struct {
		name string
		in   map[string]string
		want map[string]string
	}{
		{
			name: "drops empty and whitespace-only values",
			in: map[string]string{
				"namespace":  "internal-apps",
				"deployment": "automation-hub",
				"revision":   "8",
				"images":     "",
				"timeout":    "   ",
			},
			want: map[string]string{
				"namespace":  "internal-apps",
				"deployment": "automation-hub",
				"revision":   "8",
			},
		},
		{
			name: "nil input returns empty map",
			in:   nil,
			want: map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertDroppedVars(t, tt.in, tt.want)
		})
	}
}

func assertDroppedVars(t *testing.T, in, want map[string]string) {
	t.Helper()
	got := dropEmptyVars(in)
	if !maps.Equal(got, want) {
		t.Errorf("dropEmptyVars() = %v, want %v", got, want)
	}
}

func TestImageTag(t *testing.T) {
	tests := []struct {
		name string
		ref  string
		want string
	}{
		{name: "tagged image", ref: "ghcr.io/example/app:v1.2.3", want: "v1.2.3"},
		{name: "digest only shows full reference", ref: "ghcr.io/example/app@sha256:abc123", want: "ghcr.io/example/app@sha256:abc123"},
		{name: "tag and digest extracts tag", ref: "ghcr.io/example/app:v1.2.3@sha256:abc123", want: "v1.2.3"},
		{name: "registry with port and tag extracts tag", ref: "registry.local:5000/org/app:2.0", want: "2.0"},
		{name: "registry with port and no tag shows full reference", ref: "registry.local:5000/org/app", want: "registry.local:5000/org/app"},
		{name: "bare image without tag shows full reference", ref: "nginx", want: "nginx"},
		{name: "empty reference", ref: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := imageTag(tt.ref); got != tt.want {
				t.Errorf("imageTag(%q) = %q, want %q", tt.ref, got, tt.want)
			}
		})
	}
}
