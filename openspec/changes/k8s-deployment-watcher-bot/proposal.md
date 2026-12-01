# Proposal

## Why

Rollouts start from several places: ArgoCD syncs, manual `kubectl rollout restart`, and the bot's own restart commands. Nothing tells the operator when a rollout starts or ends. Restarting one of the ~39 apps also means knowing its exact name in a static `restarts:` entry. The hub already has in-cluster credentials and a Telegram bot, so it can watch Deployments and offer a picker.

## What Changes

**Phase 1 (this change, implemented first)**

- Watch Deployments cluster-wide through the existing REST kube client, keeping only namespaces in an allowlist enforced in code. The initial list only seeds state; it sends nothing.
- A new generation sends one debounced "rollout started" message. Each rollout ends in exactly one of: completed, failed (`ProgressDeadlineExceeded`), or timed out.
- A rollout already in progress at startup sends only its terminal outcome, never a "started" message. A stable Deployment sends nothing.
- Reconnect the watch from the last `resourceVersion`, relist on `410 Gone`, and back off within configured bounds.
- Add a `/restart` command (name configurable). Its first layout (paginated `namespace/name` buttons) is replaced in phase 1b. A tap asks Yes/Cancel. Yes calls the existing `RestartDeployment` and reports through the existing `WaitForRollout` wait.
- Add callback-query support to the Telegram client and bot: answer callback, edit message, inline keyboards. Callback data carries only page numbers, indexes and short pending ids. Selections resolve against the live list and expire.
- Config: `kubernetes.allowed_namespaces`, `deployment_watch`, `deployment_menu`. Every text comes from the message catalog.

**Phase 1b (this change, after the phase 1 code)**

- `/restart` shows a namespace picker: one button per allowed namespace that has Deployments, labelled `<namespace> (<count>)`, `deployment_menu.columns` per row (default 2, range 1 to 3). A namespace then lists its Deployments by bare name, paginated by `deployment_menu.page_size` (default 20, range 1 to 40).
- One result message per bot restart. In a namespace the watcher covers (`deployment_watch` configured and the namespace allowlisted), the bot only acknowledges (`🔄 Restart requested`) and the watcher sends the completed, failed or timed out message. Outside that coverage the bot keeps its own result messages, so no restart ends silently.
- The bot's restart is recorded in a Deployment annotation, written in the same PATCH as the restart. The watcher shows an origin line (`👤 Telegram /restart by @user`) only for the rollout that bot restart started, and a duration line (`⏱️ ready in 12s`) on completed and failed messages. Both lines are omitted when unknown.
- Watcher messages show each changed image as `old → new`, and one cause line per detected cause: restart, scale, or a pod template change that no other cause explains. A ConfigMap-only change sends no message.

**Phase 2 (later, separate task group, not applied with phase 1 or 1b)**

- Watch ArgoCD `Application` resources in namespace `argocd` through the same watch machinery and notify on sync failed and health Degraded, deduplicated per Application and revision or state.

**Documented for the homelab repo, not edited**

- Phase 1: one ClusterRole and ClusterRoleBinding (cluster-wide, not per-namespace RoleBindings) with get, list, watch and patch on `apps/deployments`. See design, RBAC.
- Phase 2: get, list and watch on `argoproj.io/applications` in `argocd`.

## Capabilities

### New Capabilities
- `deployment-rollout-watch` (phase 1, extended in phase 1b): cluster-wide Deployment watch, rollout state detection, debounced and deduplicated notifications, origin and duration lines.
- `restart-menu` (phase 1, layout in phase 1b): `/restart` namespace picker, namespace view, confirmation, callback validation.
- `argocd-application-watch` (phase 2): Application sync and health notifications reusing the phase 1 watch loop.

### Modified Capabilities
- `bot-command-registry`: callback queries are routed to the command that owns them; the menu command is published with the other commands and must not collide with them.
- `http-transport`: Telegram inline keyboard entry points; long-lived Kubernetes watch streams are read incrementally and not bounded by the request timeout.
- `restart-commands`: a restart in a watched namespace is acknowledged by the bot and reported once by the watcher; every bot restart writes the origin annotation in the same PATCH. Outside coverage the existing behavior is unchanged.

## Impact

- Code (phase 1): `internal/services/kube` (list and watch on resources, streaming reader), new `internal/services/deploywatch` (watch loop, event model, reducer, notifier), `internal/services/telegram` (inline keyboard, edit, answer), `internal/handlers` (menu command, shared rollout runner, callback routing), `internal/config`, `internal/messages/default.yaml`, `cmd/automation-hub/main.go`.
- Code (phase 1b): `internal/services/kube` (`RestartDeployment` writes the origin annotation in the same PATCH; `Deployment` gains `Annotations` and `RestartedAt`), `internal/services/deploywatch` (origin and duration on the reducer state, optional message lines in the notifier), `internal/handlers` (coverage check, acknowledgement, menu layout, `CommandSpec.Run` takes the sender label), `internal/config` (`deployment_menu.columns`, `page_size` 1 to 40 default 20, `kubernetes.restart_origin_annotation`), `internal/messages/default.yaml`, `cmd/automation-hub/main.go` (`WatchedNamespaces`, `OriginAnnotation`).
- Code (phase 2): a new source and detector in the same packages; no phase 1 or 1b code changes.
- Dependencies: none. Standard library and the existing tgbotapi v5 and httpx stack.
- Homelab (documented only): RBAC in the phase 1 and phase 2 entries above; NetworkPolicy must allow the watch connection to the API server.
- Docs: `README.md` and `configs/config.yaml.example`. `docs/config` does not exist in this repository.

## Non-goals

- No ArgoCD Notifications controller, no client-go, no change to the homelab repository.
- No watch on resources other than Deployments (phase 1) and Applications (phase 2).
- No rollback, sync, scale or delete actions.
- No persistence of pending confirmations across bot restarts.
- No fallback result from the bot when the watcher covers a restart and the watch is down: the result waits for the watch to resume (design, Phase 1b, known limit).
