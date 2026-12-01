package deploywatch

import (
	"maps"
	"testing"

	"automation-hub/internal/services/kube"
)

func TestRevisionAndImages(t *testing.T) {
	t.Run("revision", testRevisionCases)
	t.Run("images", testImageCases)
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

func testImageCases(t *testing.T) {
	tests := []struct {
		name   string
		images []string
		want   string
	}{
		{
			name:   "tagged image",
			images: []string{"ghcr.io/example/app:v1.2.3"},
			want:   "v1.2.3",
		},
		{
			name:   "digest only shows full reference",
			images: []string{"ghcr.io/example/app@sha256:abc123"},
			want:   "ghcr.io/example/app@sha256:abc123",
		},
		{
			name:   "tag and digest extracts tag",
			images: []string{"ghcr.io/example/app:v1.2.3@sha256:abc123"},
			want:   "v1.2.3",
		},
		{
			name:   "registry with port and tag extracts tag",
			images: []string{"registry.local:5000/org/app:2.0"},
			want:   "2.0",
		},
		{
			name:   "registry with port and no tag shows full reference",
			images: []string{"registry.local:5000/org/app"},
			want:   "registry.local:5000/org/app",
		},
		{
			name:   "bare image without tag shows full reference",
			images: []string{"nginx"},
			want:   "nginx",
		},
		{
			name:   "multiple containers join tags and skip empty entries",
			images: []string{"ghcr.io/example/app:v1.2.3", "", "ghcr.io/example/sidecar@sha256:def456"},
			want:   "v1.2.3, ghcr.io/example/sidecar@sha256:def456",
		},
		{
			name:   "no images returns empty string",
			images: nil,
			want:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertFormattedImages(t, tt.images, tt.want)
		})
	}
}

func assertFormattedImages(t *testing.T, images []string, want string) {
	t.Helper()
	if got := formatImages(images); got != want {
		t.Errorf("formatImages(%v) = %q, want %q", images, got, want)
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
