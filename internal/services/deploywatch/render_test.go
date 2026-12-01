package deploywatch

import (
	"maps"
	"testing"

	"automation-hub/internal/services/kube"
)

func TestRevisionAndImages(t *testing.T) {
	t.Run("revision", func(t *testing.T) {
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
				if got := deploymentRevision(tt.dep); got != tt.want {
					t.Errorf("deploymentRevision() = %q, want %q", got, tt.want)
				}
			})
		}
	})

	t.Run("images", func(t *testing.T) {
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
				if got := formatImages(tt.images); got != tt.want {
					t.Errorf("formatImages(%v) = %q, want %q", tt.images, got, tt.want)
				}
			})
		}
	})

	t.Run("dropEmptyVars", func(t *testing.T) {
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
				got := dropEmptyVars(tt.in)
				if !maps.Equal(got, tt.want) {
					t.Errorf("dropEmptyVars() = %v, want %v", got, tt.want)
				}
			})
		}
	})
}
