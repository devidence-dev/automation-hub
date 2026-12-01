package handlers

import (
	"context"
	"errors"
	"html"

	"go.uber.org/zap"

	"automation-hub/internal/config"
)

// rolloutCoverage reports whether the deployment rollout watcher covers a namespace.
type rolloutCoverage interface {
	Covers(namespace string) bool
}

type namespaceCoverage map[string]struct{}

func newNamespaceCoverage(namespaces []string) rolloutCoverage {
	if len(namespaces) == 0 {
		return namespaceCoverage(nil)
	}
	set := make(namespaceCoverage, len(namespaces))
	for _, ns := range namespaces {
		set[ns] = struct{}{}
	}
	return set
}

func (c namespaceCoverage) Covers(namespace string) bool {
	_, ok := c[namespace]
	return ok
}

// rolloutRequest describes one Telegram-triggered Deployment restart.
type rolloutRequest struct {
	chatID    string
	command   string
	from      string
	namespace string
	name      string
	ack       func(text string)
}

// rolloutRunner restarts a Deployment and either delegates reporting to the watcher (when covered)
// or waits, in the background, for its rollout to report ready. Both the static restart commands
// and the interactive deployment menu share this path.
type rolloutRunner struct {
	replier
	restarter        DeploymentRestarter
	ready            config.RestartReadyConfig
	coverage         rolloutCoverage
	originAnnotation string
}

func newRolloutRunner(deps BotHandlerDeps) *rolloutRunner {
	d := deps.withDefaults()
	return &rolloutRunner{
		replier:          newReplier(d),
		restarter:        d.KubeClient,
		ready:            d.RestartReady,
		coverage:         newNamespaceCoverage(d.WatchedNamespaces),
		originAnnotation: d.OriginAnnotation,
	}
}

// Start triggers the rollout restart for req.namespace/req.name. On failure it replies with
// bot.restart_failed and starts no wait. When the watcher covers the namespace it sends only
// the restart.requested acknowledgement via req.ack; otherwise it replies bot.restart_triggered
// and waits for readiness in a background goroutine.
func (r *rolloutRunner) Start(ctx context.Context, req rolloutRequest) {
	if r.restarter == nil {
		r.logger.Error("Failed to restart deployment",
			zap.Error(errors.New("deployment restarter is not configured")),
			zap.String("namespace", req.namespace),
			zap.String("deployment", req.name),
			zap.String("chat_id", req.chatID))
		r.reply(req.chatID, "bot.restart_failed", nil)
		return
	}
	origin := r.buildOrigin(req.command, req.from)
	if err := r.restarter.RestartDeployment(ctx, req.namespace, req.name, r.originAnnotation, origin); err != nil {
		r.logger.Error("Failed to restart deployment",
			zap.Error(err),
			zap.String("namespace", req.namespace),
			zap.String("deployment", req.name),
			zap.String("chat_id", req.chatID))
		r.reply(req.chatID, "bot.restart_failed", nil)
		return
	}
	if r.coverage != nil && r.coverage.Covers(req.namespace) {
		r.sendAck(req)
		return
	}
	r.reply(req.chatID, "bot.restart_triggered", map[string]string{"deployment": req.name})
	go r.awaitReady(ctx, req.chatID, req.namespace, req.name)
}

func (r *rolloutRunner) buildOrigin(command, from string) string {
	if command == "" {
		return ""
	}
	key := "origin.command"
	vars := map[string]string{"command": command}
	if from != "" {
		key = "origin.command_user"
		vars["user"] = from
	}
	text, err := r.catalog.Render(key, vars)
	if err != nil {
		r.logger.Error("Failed to render restart origin text", zap.String("key", key), zap.Error(err))
		return ""
	}
	return text
}

func (r *rolloutRunner) sendAck(req rolloutRequest) {
	if req.ack == nil {
		return
	}
	target := html.EscapeString(req.namespace + "/" + req.name)
	text, err := r.catalog.Render("restart.requested", map[string]string{"target": target})
	if err != nil {
		r.logger.Error("Failed to render bot text", zap.String("key", "restart.requested"), zap.Error(err))
		return
	}
	req.ack(text)
}

// awaitReady waits for the rollout up to the configured timeout. It keeps the update context
// values but not its cancellation, so the wait outlives the update that started it.
func (r *rolloutRunner) awaitReady(ctx context.Context, chatID, namespace, deployment string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.ready.Timeout)
	defer cancel()

	if err := r.restarter.WaitForRollout(ctx, namespace, deployment, r.ready.PollInterval); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			r.logger.Warn("Deployment did not report ready in time",
				zap.Error(err),
				zap.String("namespace", namespace),
				zap.String("deployment", deployment),
				zap.String("chat_id", chatID))
			r.reply(chatID, "bot.restart_timeout", map[string]string{"deployment": deployment, "timeout": r.ready.Timeout.String()})
			return
		}
		r.logger.Error("Failed while waiting for deployment rollout",
			zap.Error(err),
			zap.String("namespace", namespace),
			zap.String("deployment", deployment),
			zap.String("chat_id", chatID))
		r.reply(chatID, "bot.restart_failed", nil)
		return
	}
	r.reply(chatID, "bot.restart_ready", map[string]string{"deployment": deployment})
}
