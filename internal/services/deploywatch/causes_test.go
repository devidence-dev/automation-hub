package deploywatch

import (
	"reflect"
	"testing"

	"automation-hub/internal/services/kube"
)

type changeCausesCase struct {
	name       string
	baseline   *kube.Deployment
	current    kube.Deployment
	wantImages []Item
	wantCauses []Item
}

func TestChangeCauses(t *testing.T) {
	base := kube.Deployment{
		Generation: 7,
		Replicas:   2,
		Images:     []string{"ghcr.io/example/app:1.2.0"},
	}

	tests := []changeCausesCase{
		{
			name:     "image bump 1.2.0 to 1.3.0 gives change item and no cause",
			baseline: &base,
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.3.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
			wantCauses: nil,
		},
		{
			name: "registry-only change gives plain tag and template cause",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{"ghcr.io/x/app:1.3.0"},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"registry.local/x/app:1.3.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.3.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseTemplate}},
		},
		{
			name:     "digest-only reference gives full reference",
			baseline: nil,
			current: kube.Deployment{
				Generation: 8,
				Replicas:   1,
				Images:     []string{"ghcr.io/example/app@sha256:abc123"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "ghcr.io/example/app@sha256:abc123"}}},
			wantCauses: nil,
		},
		{
			name:     "restart only gives plain tag and restart cause",
			baseline: &base,
			current: kube.Deployment{
				Generation:  8,
				Replicas:    2,
				RestartedAt: "2026-12-01T10:00:00Z",
				Images:      []string{"ghcr.io/example/app:1.2.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseRestart}},
		},
		{
			name:     "scale 2 to 3 gives plain tag and scaled cause",
			baseline: &base,
			current: kube.Deployment{
				Generation: 8,
				Replicas:   3,
				Images:     []string{"ghcr.io/example/app:1.2.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "2", "to": "3"}}},
		},
		{
			name:     "restart plus image bump gives change item and restart cause",
			baseline: &base,
			current: kube.Deployment{
				Generation:  8,
				Replicas:    2,
				RestartedAt: "2026-12-01T10:00:00Z",
				Images:      []string{"ghcr.io/example/app:1.3.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseRestart}},
		},
		{
			name:     "restart plus scale orders restart before scaled",
			baseline: &base,
			current: kube.Deployment{
				Generation:  8,
				Replicas:    4,
				RestartedAt: "2026-12-01T10:00:00Z",
				Images:      []string{"ghcr.io/example/app:1.2.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{
				{Key: KeyWatchCauseRestart},
				{Key: KeyWatchCauseScaled, Vars: map[string]string{"from": "2", "to": "4"}},
			},
		},
		{
			name:     "generation moved with nothing else gives template cause",
			baseline: &base,
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.2.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseTemplate}},
		},
		{
			name:     "nil baseline gives plain tags and no causes",
			baseline: nil,
			current: kube.Deployment{
				Generation:  7,
				Replicas:    2,
				RestartedAt: "2026-12-01T10:00:00Z",
				Images:      []string{"ghcr.io/example/app:1.2.0", "ghcr.io/example/sidecar:2.0.0"},
			},
			wantImages: []Item{
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}},
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
			},
			wantCauses: nil,
		},
		{
			name: "reorder only gives plain tags with no arrow and no cause line",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
					{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
				},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
				},
			},
			wantImages: []Item{
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}},
			},
			wantCauses: nil,
		},
		{
			name: "same names reordered with one tag bump gives one change item",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
					{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
				},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
					{Name: "app", Image: "ghcr.io/example/app:1.3.0"},
				},
			},
			wantImages: []Item{
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
				{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}},
			},
			wantCauses: nil,
		},
		{
			name: "added container shows plain tag with no arrow",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
				},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
					{Name: "metrics", Image: "ghcr.io/example/metrics:0.9.0"},
				},
			},
			wantImages: []Item{
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}},
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "0.9.0"}},
			},
			wantCauses: []Item{{Key: KeyWatchCauseTemplate}},
		},
		{
			name: "removed container is not shown",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
					{Name: "sidecar", Image: "ghcr.io/example/sidecar:2.0.0"},
				},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "app", Image: "ghcr.io/example/app:1.2.0"},
				},
			},
			wantImages: []Item{
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}},
			},
			wantCauses: []Item{{Key: KeyWatchCauseTemplate}},
		},
		{
			name: "duplicate container names match one-to-one in order",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "worker", Image: "ghcr.io/example/worker:1.0.0"},
				},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Containers: []kube.Container{
					{Name: "worker", Image: "ghcr.io/example/worker:1.1.0"},
					{Name: "worker", Image: "ghcr.io/example/worker:2.0.0"},
				},
			},
			wantImages: []Item{
				{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.0.0", "new": "1.1.0"}},
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
			},
			wantCauses: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertChangeCausesCase(t, tt)
		})
	}
}

func TestMissingValuesOmitted(t *testing.T) {
	tests := []changeCausesCase{
		{
			name: "no baseline container at index gives plain tag",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.2.0"},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.3.0", "ghcr.io/example/sidecar:2.0.0"},
			},
			wantImages: []Item{
				{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}},
				{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "2.0.0"}},
			},
			wantCauses: nil,
		},
		{
			name: "empty current tag is dropped",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.2.0", "ghcr.io/example/sidecar:1.0.0"},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.3.0", "   "},
			},
			wantImages: []Item{
				{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}},
			},
			wantCauses: nil,
		},
		{
			name: "empty baseline tag gives plain tag",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{""},
			},
			current: kube.Deployment{
				Generation: 8,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.3.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.3.0"}}},
			wantCauses: []Item{{Key: KeyWatchCauseTemplate}},
		},
		{
			name: "empty restartedAt on both sides and unchanged replicas give no restart or scale item",
			baseline: &kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.2.0"},
			},
			current: kube.Deployment{
				Generation: 7,
				Replicas:   2,
				Images:     []string{"ghcr.io/example/app:1.2.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageTag, Vars: map[string]string{"tag": "1.2.0"}}},
			wantCauses: nil,
		},
		{
			name: "removed restartedAt on sync gives no restart cause",
			baseline: &kube.Deployment{
				Generation:  7,
				Replicas:    2,
				RestartedAt: "2026-12-01T09:00:00Z",
				Images:      []string{"ghcr.io/example/app:1.2.0"},
			},
			current: kube.Deployment{
				Generation:  8,
				Replicas:    2,
				RestartedAt: "",
				Images:      []string{"ghcr.io/example/app:1.3.0"},
			},
			wantImages: []Item{{Key: KeyWatchImageChange, Vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}}},
			wantCauses: nil,
		},
		{
			name:       "all empty images produce empty image list",
			baseline:   nil,
			current:    kube.Deployment{Generation: 8, Replicas: 1, Images: []string{"", "  "}},
			wantImages: []Item{},
			wantCauses: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertChangeCausesCase(t, tt)
		})
	}
}

func assertChangeCausesCase(t *testing.T, tt changeCausesCase) {
	t.Helper()
	gotImages, gotCauses := changeCauses(tt.baseline, tt.current)
	if !reflect.DeepEqual(gotImages, tt.wantImages) {
		t.Errorf("images = %+v, want %+v", gotImages, tt.wantImages)
	}
	if !reflect.DeepEqual(gotCauses, tt.wantCauses) {
		t.Errorf("causes = %+v, want %+v", gotCauses, tt.wantCauses)
	}
}
