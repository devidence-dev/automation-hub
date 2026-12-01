package handlers

import (
	"context"
	"errors"

	"go.uber.org/zap"

	"automation-hub/internal/config"
)

// errRestartNotScheduled is returned for a restart asked to run from the scheduler. Restarts have no schedule.
var errRestartNotScheduled = errors.New("restart commands have no schedule")

// restartCommand restarts a Deployment and then waits, in the background, for it to report ready.
type restartCommand struct {
	command
	restart config.RestartCommandConfig
	runner  *rolloutRunner
}

func newRestartCommand(deps BotHandlerDeps, restart config.RestartCommandConfig) *restartCommand {
	return &restartCommand{
		command: newCommand(deps, restart.Command, restart.Description, "", "", restart.AllowedChatIDs),
		restart: restart,
		runner:  newRolloutRunner(deps),
	}
}

// Run triggers the rollout restart. The readiness wait runs in the background, so the bot
// handles the next update while the new pods start.
func (r *restartCommand) Run(ctx context.Context, chatID string) {
	r.runner.Start(ctx, chatID, r.restart.Namespace, r.restart.Deployment)
}

// RunScheduled always fails: a restart has no schedule.
func (r *restartCommand) RunScheduled(context.Context) ([]zap.Field, error) {
	return []zap.Field{zap.String("command", r.name)}, errRestartNotScheduled
}
