# Proposal

## Why

When several Deployments are upgraded at once (9 apps today), the chat gets one message per rollout plus one "started" each, in waves up to about 2.5 minutes apart because of ArgoCD polling. The batch never reads as one event.

## What Changes

- Rollout events of Deployments that arrive within `deployment_watch.group_window` (default `5m`) of each other form one window. A zero value disables grouping and keeps today's behavior.
- The first rollout of a window is sent immediately in today's detailed format.
- From the second Deployment on, that same message is edited in place into a summary: a header with the total and the count per state, then one compact line per Deployment.
- A "started" line turns into "completed" in place. It never creates an extra message inside a window.
- `failed`, `timed out`, ArgoCD `sync failed` and `Degraded` are always new messages, never edits, so they notify. The summary line of a failed Deployment is also marked failed.
- Every rollout event restarts the window, and a line still in progress keeps it open. A summary that would exceed Telegram's 4096 characters continues in a new message.
- If an edit fails, the full summary is sent as a new message. Summary state is in memory, so a hub restart starts a new summary.
- The Telegram client returns sent message IDs and edits HTML messages.

## Capabilities

### New Capabilities

None. Grouping is part of the existing rollout notification behavior.

### Modified Capabilities

- `deployment-rollout-watch`: the started, completed, failed, timed out, bot-restart, catalog, timing config and failure requirements change for grouped windows, and a new grouped summary requirement is added.

## Non-goals

- No delayed or batched queue: the first message is sent immediately.
- No timers: windows close lazily on the next event.
- No persistence of summary state across restarts.
- No grouping of ArgoCD Application messages (`argocd-application-watch` is unchanged).
- No origin text in summary lines; causes appear only as compact icons.
- No change to single-rollout messages.

## Impact

- `internal/services/telegram/client.go` and `retry.go`: sent-message ID, HTML edit, "message is not modified" handling.
- `internal/services/deploywatch`: notifier split into render and publish, new grouping notifier.
- `internal/config/config.go`: `deployment_watch.group_window`.
- `internal/messages/default.yaml`: `watch.summary.*` texts.
- `cmd/automation-hub/main.go`: wiring of the grouping notifier.
- `configs/config.yaml.example`, `README.md`: documentation.
- No new dependency and no RBAC change (the bot edits only its own messages).
