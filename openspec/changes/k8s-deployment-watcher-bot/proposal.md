# Proposal

## Why

Rollouts start from several places: ArgoCD syncs, manual `kubectl rollout restart`, and the bot's own restart commands. Nothing tells the operator when a rollout starts or ends. Restarting one of the ~39 apps also means knowing its exact name in a static `restarts:` entry. The hub already has in-cluster credentials and a Telegram bot, so it can watch Deployments and offer a picker.

## What Changes

**Phase 1 (this change, implemented first)**

- Watch Deployments cluster-wide through the existing REST kube client, keeping only namespaces in an allowlist enforced in code. The initial list only seeds state; it sends nothing.
- A new generation sends one debounced "rollout started" message. Each rollout ends in exactly one of: completed, failed (`ProgressDeadlineExceeded`), or timed out.
- A rollout already in progress at startup sends only its terminal outcome, never a "started" message. A stable Deployment sends nothing.
- Reconnect the watch from the last `resourceVersion`, relist on `410 Gone`, and back off within configured bounds.
- Add a `/restart` command (name configurable). It lists allowlisted Deployments as paginated inline buttons. A tap asks Yes/Cancel. Yes calls the existing `RestartDeployment` and reports through the existing `WaitForRollout` wait.
- Add callback-query support to the Telegram client and bot: answer callback, edit message, inline keyboards. Callback data carries only page numbers, indexes and short pending ids. Selections resolve against the live list and expire.
- Config: `kubernetes.allowed_namespaces`, `deployment_watch`, `deployment_menu`. Every text comes from the message catalog.

**Phase 2 (later, separate task group, not applied with phase 1)**

- Watch ArgoCD `Application` resources in namespace `argocd` through the same watch machinery and notify on sync failed and health Degraded, deduplicated per Application and revision or state.

**Documented for the homelab repo, not edited**

- Phase 1: one ClusterRole and ClusterRoleBinding (cluster-wide, not per-namespace RoleBindings) with get, list, watch and patch on `apps/deployments`. See design, RBAC.
- Phase 2: get, list and watch on `argoproj.io/applications` in `argocd`.

## Capabilities

### New Capabilities
- `deployment-rollout-watch` (phase 1): cluster-wide Deployment watch, rollout state detection, debounced and deduplicated notifications.
- `restart-menu` (phase 1): `/restart` paginated picker, confirmation, callback validation.
- `argocd-application-watch` (phase 2): Application sync and health notifications reusing the phase 1 watch loop.

### Modified Capabilities
- `bot-command-registry`: callback queries are routed to the command that owns them; the menu command is published with the other commands and must not collide with them.
- `http-transport`: Telegram inline keyboard entry points; long-lived Kubernetes watch streams are read incrementally and not bounded by the request timeout.

## Impact

- Code (phase 1): `internal/services/kube` (list and watch on resources, streaming reader), new `internal/services/deploywatch` (watch loop, event model, detector, notifier), `internal/services/telegram` (inline keyboard, edit, answer), `internal/handlers` (menu command, shared rollout runner, callback routing), `internal/config`, `internal/messages/default.yaml`, `cmd/automation-hub/main.go`.
- Code (phase 2): a new source and detector in the same packages; no phase 1 code changes.
- Dependencies: none. Standard library and the existing tgbotapi v5 and httpx stack.
- Homelab (documented only): RBAC in the phase 1 and phase 2 entries above; NetworkPolicy must allow the watch connection to the API server.
- Docs: `README.md` and `configs/config.yaml.example`.

## Non-goals

- No ArgoCD Notifications controller, no client-go, no change to the homelab repository.
- No watch on resources other than Deployments (phase 1) and Applications (phase 2).
- No rollback, sync, scale or delete actions.
- No persistence of pending confirmations across bot restarts.
- No suppression of watch messages for bot-initiated restarts in this change. Duplicate messages are accepted for v1 (design, Decisions 1).
