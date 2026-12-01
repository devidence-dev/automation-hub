package handlers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"

	"automation-hub/internal/config"
)

type recordingRestarter struct {
	mu               sync.Mutex
	restartedNS      string
	restartedDp      string
	originAnnotation string
	origin           string
	restartCalls     int
	restartErr       error
	rolloutErr       error
	rolloutCnt       int32
}

func (r *recordingRestarter) RestartDeployment(_ context.Context, namespace, deployment, originAnnotation, origin string) error {
	r.mu.Lock()
	r.restartCalls++
	r.restartedNS = namespace
	r.restartedDp = deployment
	r.originAnnotation = originAnnotation
	r.origin = origin
	r.mu.Unlock()
	return r.restartErr
}

func (r *recordingRestarter) WaitForRollout(_ context.Context, _, _ string, _ time.Duration) error {
	atomic.AddInt32(&r.rolloutCnt, 1)
	return r.rolloutErr
}

func (r *recordingRestarter) lastOrigin() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.originAnnotation, r.origin
}

func TestRolloutCoverage(t *testing.T) {
	tests := []struct {
		name       string
		watched    []string
		namespace  string
		wantCovers bool
	}{
		{name: "nil list covers nothing", watched: nil, namespace: "internal-apps", wantCovers: false},
		{name: "empty list covers nothing", watched: []string{}, namespace: "internal-apps", wantCovers: false},
		{name: "listed namespace is covered", watched: []string{"internal-apps", "infrastructure"}, namespace: "infrastructure", wantCovers: true},
		{name: "unlisted namespace is not covered", watched: []string{"internal-apps"}, namespace: "media", wantCovers: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cov := newNamespaceCoverage(tt.watched)
			if got := cov.Covers(tt.namespace); got != tt.wantCovers {
				t.Errorf("Covers(%q) = %v, want %v", tt.namespace, got, tt.wantCovers)
			}
		})
	}
}

type rolloutCase struct {
	name             string
	watched          []string
	originAnnotation string
	command          string
	from             string
	namespace        string
	deployment       string
	restartErr       error
	rolloutErr       error
	ready            config.RestartReadyConfig
	wantMessages     []string
	wantAck          string
	wantRollouts     int32
	wantOrigin       string
}

func TestRolloutRunnerStart(t *testing.T) {
	const defaultAnnotation = "automation-hub.devidence.dev/restart-origin"

	tests := []rolloutCase{
		{
			name:             "trigger error replies restart_failed and starts no wait",
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "@px1",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			restartErr:       errors.New("status 403 Forbidden"),
			ready:            config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantMessages:     []string{"❌ Failed to restart the deployment. Check the hub logs or try again later."},
			wantRollouts:     0,
			wantOrigin:       "Telegram /restart_runner by @px1",
		},
		{
			name:             "covered namespace sends only ack and starts no wait",
			watched:          []string{"infrastructure"},
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "@px1",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			ready:            config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantAck:          "🔄 Restart requested · <code>infrastructure/github-runner</code>",
			wantRollouts:     0,
			wantOrigin:       "Telegram /restart_runner by @px1",
		},
		{
			name:             "not covered replies restart_triggered then restart_ready",
			watched:          []string{"internal-apps"},
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "@px1",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			ready:            config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantMessages: []string{
				"🔄 Deployment *github-runner* restart triggered. Waiting for it to come back online...",
				"✅ Deployment *github-runner* is up and running again.",
			},
			wantRollouts: 1,
			wantOrigin:   "Telegram /restart_runner by @px1",
		},
		{
			name:             "rollout timeout replies restart_triggered then restart_timeout",
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "@px1",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			rolloutErr:       context.DeadlineExceeded,
			ready:            config.RestartReadyConfig{Timeout: 45 * time.Second, PollInterval: time.Second},
			wantMessages: []string{
				"restart triggered",
				"did not report ready within 45s",
			},
			wantRollouts: 1,
			wantOrigin:   "Telegram /restart_runner by @px1",
		},
		{
			name:             "non-timeout poll error replies restart_triggered then restart_failed",
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "@px1",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			rolloutErr:       errors.New("status 500 Internal Server Error"),
			ready:            config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantMessages: []string{
				"restart triggered",
				"❌ Failed to restart the deployment. Check the hub logs or try again later.",
			},
			wantRollouts: 1,
			wantOrigin:   "Telegram /restart_runner by @px1",
		},
		{
			name:             "empty sender gives Telegram /restart_runner without user",
			watched:          []string{"infrastructure"},
			originAnnotation: defaultAnnotation,
			command:          "restart_runner",
			from:             "",
			namespace:        "infrastructure",
			deployment:       "github-runner",
			ready:            config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantAck:          "🔄 Restart requested · <code>infrastructure/github-runner</code>",
			wantRollouts:     0,
			wantOrigin:       "Telegram /restart_runner",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRolloutCase(t, tt)
		})
	}
}

func runRolloutCase(t *testing.T, tt rolloutCase) {
	t.Helper()
	restarter := &recordingRestarter{restartErr: tt.restartErr, rolloutErr: tt.rolloutErr}
	messenger := &fakeMessenger{}
	runner := newRolloutRunner(BotHandlerDeps{
		KubeClient:        restarter,
		TelegramClient:    messenger,
		WatchedNamespaces: tt.watched,
		OriginAnnotation:  tt.originAnnotation,
		RestartReady:      tt.ready,
		Logger:            zap.NewNop(),
	})

	var ackTexts []string
	runner.Start(context.Background(), rolloutRequest{
		chatID:    "123",
		command:   tt.command,
		from:      tt.from,
		namespace: tt.namespace,
		name:      tt.deployment,
		ack: func(text string) {
			ackTexts = append(ackTexts, text)
		},
	})

	assertRolloutMessages(t, messenger, tt.wantMessages)
	assertRolloutAck(t, ackTexts, tt.wantAck)
	assertRolloutCalls(t, restarter, tt)
}

func assertRolloutMessages(t *testing.T, messenger *fakeMessenger, want []string) {
	t.Helper()
	if len(want) == 0 {
		if got := messenger.snapshot(); len(got) != 0 {
			t.Errorf("messages = %#v, want none", got)
		}
		return
	}
	got := waitForMessageCount(t, messenger, len(want), time.Second)
	if len(got) != len(want) {
		t.Fatalf("messages = %#v, want %d", got, len(want))
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Errorf("message[%d] = %q, want it to contain %q", i, got[i], w)
		}
	}
}

func assertRolloutAck(t *testing.T, got []string, want string) {
	t.Helper()
	if want == "" {
		if len(got) != 0 {
			t.Errorf("ack texts = %#v, want none", got)
		}
		return
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("ack texts = %#v, want [%q]", got, want)
	}
}

func assertRolloutCalls(t *testing.T, restarter *recordingRestarter, tt rolloutCase) {
	t.Helper()
	if calls := atomic.LoadInt32(&restarter.rolloutCnt); calls != tt.wantRollouts {
		t.Errorf("rollout wait calls = %d, want %d", calls, tt.wantRollouts)
	}
	restarter.mu.Lock()
	ns, dp := restarter.restartedNS, restarter.restartedDp
	ann, orig := restarter.originAnnotation, restarter.origin
	restarter.mu.Unlock()
	if ns != tt.namespace || dp != tt.deployment {
		t.Errorf("RestartDeployment called with %s/%s, want %s/%s", ns, dp, tt.namespace, tt.deployment)
	}
	if ann != tt.originAnnotation || orig != tt.wantOrigin {
		t.Errorf("origin = (%q, %q), want (%q, %q)", ann, orig, tt.originAnnotation, tt.wantOrigin)
	}
}
