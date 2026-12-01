package handlers

import (
	"context"
	"errors"

	"go.uber.org/zap"

	"automation-hub/internal/config"
)

// rolloutRunner restarts a Deployment and waits, in the background, for its rollout to report ready.
// Both the static restart commands and the interactive deployment menu share this path.
type rolloutRunner struct {
	replier
	restarter DeploymentRestarter
	ready     config.RestartReadyConfig
}

func newRolloutRunner(deps BotHandlerDeps) *rolloutRunner {
	d := deps.withDefaults()
	return &rolloutRunner{
		replier:   newReplier(d),
		restarter: d.KubeClient,
		ready:     d.RestartReady,
	}
}

// Start triggers the rollout restart for namespace/deployment and replies to chatID.
// On success, the readiness wait runs in a background goroutine so the bot handles the next
// update while the new pods start.
func (r *rolloutRunner) Start(ctx context.Context, chatID, namespace, deployment string) {
	if r.restarter == nil {
		r.logger.Error("Failed to restart deployment",
			zap.Error(errors.New("deployment restarter is not configured")),
			zap.String("namespace", namespace),
			zap.String("deployment", deployment),
			zap.String("chat_id", chatID))
		r.reply(chatID, "bot.restart_failed", nil)
		return
	}
	if err := r.restarter.RestartDeployment(ctx, namespace, deployment); err != nil {
		r.logger.Error("Failed to restart deployment",
			zap.Error(err),
			zap.String("namespace", namespace),
			zap.String("deployment", deployment),
			zap.String("chat_id", chatID))
		r.reply(chatID, "bot.restart_failed", nil)
		return
	}
	r.reply(chatID, "bot.restart_triggered", map[string]string{"deployment": deployment})
	go r.awaitReady(ctx, chatID, namespace, deployment)
}

// awaitReady waits for the rollout up to the configured timeout. It keeps the update context
// values but not its cancellation, so the wait outlives the update that started it.
func (r *rolloutRunner) awaitReady(ctx context.Context, chatID, namespace, deployment string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.ready.Timeout)
	defer cancel()

	if err := r.restarter.WaitForRollout(ctx, namespace, deployment, r.ready.PollInterval); err != nil {
		r.logger.Warn("Deployment did not report ready in time",
			zap.Error(err),
			zap.String("namespace", namespace),
			zap.String("deployment", deployment),
			zap.String("chat_id", chatID))
		r.reply(chatID, "bot.restart_timeout", map[string]string{"deployment": deployment, "timeout": r.ready.Timeout.String()})
		return
	}
	r.reply(chatID, "bot.restart_ready", map[string]string{"deployment": deployment})
}
