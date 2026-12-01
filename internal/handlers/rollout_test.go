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
	mu          sync.Mutex
	restartedNS string
	restartedDp string
	restartErr  error
	rolloutErr  error
	rolloutCnt  int32
}

func (r *recordingRestarter) RestartDeployment(_ context.Context, namespace, deployment string) error {
	r.mu.Lock()
	r.restartedNS = namespace
	r.restartedDp = deployment
	r.mu.Unlock()
	return r.restartErr
}

func (r *recordingRestarter) WaitForRollout(_ context.Context, _, _ string, _ time.Duration) error {
	atomic.AddInt32(&r.rolloutCnt, 1)
	return r.rolloutErr
}

type rolloutCase struct {
	name         string
	restartErr   error
	rolloutErr   error
	ready        config.RestartReadyConfig
	wantMessages []string
	wantRollouts int32
}

func TestRolloutRunnerStart(t *testing.T) {
	tests := []rolloutCase{
		{
			name:         "restart error replies restart_failed and starts no wait",
			restartErr:   errors.New("status 403 Forbidden"),
			ready:        config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantMessages: []string{"❌ Failed to restart the deployment. Check the hub logs or try again later."},
			wantRollouts: 0,
		},
		{
			name:  "success replies restart_triggered then restart_ready",
			ready: config.RestartReadyConfig{Timeout: time.Minute, PollInterval: time.Second},
			wantMessages: []string{
				"🔄 Deployment *github-runner* restart triggered. Waiting for it to come back online...",
				"✅ Deployment *github-runner* is up and running again.",
			},
			wantRollouts: 1,
		},
		{
			name:       "rollout timeout replies restart_triggered then restart_timeout",
			rolloutErr: context.DeadlineExceeded,
			ready:      config.RestartReadyConfig{Timeout: 45 * time.Second, PollInterval: time.Second},
			wantMessages: []string{
				"restart triggered",
				"did not report ready within 45s",
			},
			wantRollouts: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runRolloutCase(t, tt)
		})
	}
}

func runRolloutCase(t *testing.T, tt rolloutCase) {
	restarter := &recordingRestarter{restartErr: tt.restartErr, rolloutErr: tt.rolloutErr}
	messenger := &fakeMessenger{}
	runner := newRolloutRunner(BotHandlerDeps{
		KubeClient:     restarter,
		TelegramClient: messenger,
		RestartReady:   tt.ready,
		Logger:         zap.NewNop(),
	})

	runner.Start(context.Background(), "123", "infrastructure", "github-runner")

	assertRolloutMessages(t, messenger, tt.wantMessages)
	assertRolloutCalls(t, restarter, tt.wantRollouts)
}

func assertRolloutMessages(t *testing.T, messenger *fakeMessenger, want []string) {
	t.Helper()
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

func assertRolloutCalls(t *testing.T, restarter *recordingRestarter, wantRollouts int32) {
	t.Helper()
	if calls := atomic.LoadInt32(&restarter.rolloutCnt); calls != wantRollouts {
		t.Errorf("rollout wait calls = %d, want %d", calls, wantRollouts)
	}
	restarter.mu.Lock()
	ns, dp := restarter.restartedNS, restarter.restartedDp
	restarter.mu.Unlock()
	if ns != "infrastructure" || dp != "github-runner" {
		t.Errorf("RestartDeployment called with %s/%s, want infrastructure/github-runner", ns, dp)
	}
}
