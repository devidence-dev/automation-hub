# Design

## Phases

- **Phase 1**: Deployment watch (`deployment-rollout-watch`), `/restart` menu (`restart-menu`), Telegram callbacks and inline keyboards, config and RBAC documentation.
- **Phase 2**: ArgoCD Application watch (`argocd-application-watch`). It adds one event source, one reducer and two message templates. It changes no phase 1 code. Phase 2 tasks are not applied with phase 1.

## Architecture

Three stages with one-way dependencies. Each stage is a small interface, so a new resource kind plugs in at the reducer.

```
EventSource[T]  --Event[T]-->  Watcher[T] (loop)  --Message-->  Notifier
 (kube list/watch,              |  holds Reducer[T]              (catalog render,
  allowlist filter)             v                                 HTML escape, send)
                          Reducer[T] (pure state machine)
```

- `EventSource[T]` (consumer: `Watcher`): `List(ctx) ([]T, resourceVersion string, error)` and `Watch(ctx, resourceVersion string, handle func(Event[T])) error`. `ErrResourceVersionGone` signals `410`.
- `Event[T]`: `{Type: Added|Modified|Deleted|Bookmark, Object T, ResourceVersion string}`.
- `Reducer[T]` (consumer: `Watcher`, implemented per resource): `Seed(items []T, now time.Time)` records state silently; `Apply(ev Event[T], now time.Time) []Message`; `Sweep(now time.Time) []Message` for time-based outcomes.
- `Message`: `{Key string, Vars map[string]string}`. It is a catalog key plus values, with no text. Reducers never render or send.
- `Notifier` (consumer: `Watcher`): `Notify(Message) error`. Implementation `catalogNotifier` renders with `messages.Catalog.Render`, HTML-escapes each value, and sends through `HTMLMessenger` (`SendHTML`, existing method). Vars that are empty are dropped before render so the catalog text can make a line optional.
- `Filter[T]` is a decorator on `EventSource[T]` that keeps objects whose namespace is in `kubernetes.allowed_namespaces`.

The watch loop (`Watcher.Run`): list, `Seed`, watch from the last `resourceVersion`, `Apply` each event, call `Sweep` on a ticker of `poll_interval`, relist on `ErrResourceVersionGone`, and back off between failed attempts with `reconnect_backoff`. Bookmark events only update `resourceVersion`. Errors are logged. The loop does not return until its context is cancelled.

### Kube client changes (phase 1)

- Generic helpers `listResource(ctx, path, out)` and `watchResource(ctx, path, rv, handle)` on the existing `Client`. Phase 1 uses `/apis/apps/v1/deployments` (cluster-wide). Phase 2 uses `/apis/argoproj.io/v1alpha1/namespaces/argocd/applications`.
- `watchResource` cannot use `httpx.Send`, which buffers the whole body. It reads lines with a `bufio.Scanner` whose buffer is `kubernetes.http.max_response_bytes`. A longer line returns `event too large` (`bufio.ErrTooLong`). A `410` status or an `ERROR` event with code 410 returns `ErrResourceVersionGone`.
- The watch uses a second `http.Client` built from the kubernetes settings with `Timeout: 0`, so `kubernetes.http.timeout` does not cut it. It sends no `timeoutSeconds`, so the API server chooses when to close the stream and the loop reconnects. No duration is hardcoded.
- `RestartDeployment`, `WaitForRollout` and `rolloutComplete` stay as they are. `WaitForRollout` remains the readiness path for the menu.

### RBAC (phase 1)

- One global watch: a single `list` and `watch` on `/apis/apps/v1/deployments` covers every namespace. The `kubernetes.allowed_namespaces` allowlist is enforced in code, by `Filter` for the watch and by the menu listing. Cluster-wide RBAC does not widen the scope.
- Adding a namespace to `kubernetes.allowed_namespaces` needs no RBAC change.
- Homelab, documented only (user step, task 6.2): one ClusterRole `automation-hub-deployment-watch` and one ClusterRoleBinding to ServiceAccount `automation-hub` in `internal-apps`. Per-namespace RoleBindings are not used.
- Minimum verbs on `apps/deployments`: `get` (`getDeployment` in `WaitForRollout`), `list` and `watch` (the watch and its relist), `patch` (`RestartDeployment`).
- No `pods` or `replicasets` rule. `WaitForRollout` reads only the Deployment status through `rolloutComplete`, and the reducer reads only the Deployment object, including its `Progressing` condition. Add a rule only if that changes.
- Mitigation (context, not a task in this change): the user plans to run the hub as a distroless, non-root image with a read-only root filesystem. That limits what a compromised pod can do with the cluster-wide token.

## Phase 1 rollout detection (`DeploymentReducer`)

Per Deployment, the reducer keeps `generation`, `startedAt`, `debounceUntil`, `reportedStart`, `terminal`, `inFlight`, revision and images.

- A generation increase starts a rollout: `startedAt = now`, `debounceUntil = now + debounce`, `reportedStart = false`, `terminal = false`. A further increase before the debounce resets `debounceUntil`, so bumps coalesce into one start message with the latest revision.
- `Sweep` emits `watch.started` once when `!reportedStart && !terminal && now >= debounceUntil`. Latency is up to `debounce + poll_interval`.
- `Apply` emits `watch.completed` when `rolloutComplete` holds for the current generation and `terminal` is false. Completion inside the debounce window emits completed without started.
- `Apply` emits `watch.failed` when the `Progressing` condition has reason `ProgressDeadlineExceeded`.
- `Sweep` emits `watch.timed_out` when `inFlight && !terminal && now - startedAt >= rollout_timeout`. Later completion of that generation emits nothing.
- `Seed` records state with no message. A Deployment in flight at seed time (current generation not `rolloutComplete`) gets `reportedStart = true`, so it never sends started. Its `startedAt` is the seed time, so `rollout_timeout` counts from seed. Its completed, failed or timed out message is still sent. If its `Progressing` condition already reports `ProgressDeadlineExceeded` at seed time, it gets `terminal = true` and sends nothing for that generation. A stable Deployment gets no message and no in-flight state. See Decision 2.
- `Deleted` drops the state.
- Revision: annotation `deployment.kubernetes.io/revision`, falling back to `generation`. Images: each container image's tag, or the full reference when there is no tag. Empty vars are dropped, so an empty value is never rendered.

Test strategy: `DeploymentReducer` is pure and takes `now` as an argument, so table-driven tests need no real clock. The `Watcher` loop uses a fake `EventSource` and a fake sleep for backoff.

## Restart menu (phase 1)

- **Command spec**: `deploymentMenuCommand` implements `CommandSpec` (name from `deployment_menu.command`, no schedule, `allowList` from `allowed_chat_ids`). `Run` lists deployments and sends page 1. It also implements a `CallbackHandler` interface.
- **Callback routing**: `BotHandler.Handle` checks `update.CallbackQuery` first. It finds the handler by prefix from `CallbackHandler.Prefixes()`. A prefix with no handler is answered with `bot.unknown_command`. Every callback is answered once.
- **Callback data** (each at most 64 bytes):
  - `p|<page>`: page navigation, re-lists live.
  - `s|<index>`: index into the live list sorted by namespace then name. The tap re-lists, resolves the index, and creates a pending entry. An index outside the list is `menu.expired`.
  - `y|<id>` and `n|<id>`: confirm or cancel the pending entry.
- **Pending store** (`pendingStore`, in memory, mutex-protected): entries `{id, chatID, namespace, name, expiresAt}`. Ids come from a counter. `Take(id, chatID, now)` removes and returns the entry, or fails when it is unknown, expired, or bound to another chat. Expired entries are swept on `Add`. Pending state is lost on restart, as the non-goals state.
- **Confirmation message** names the resolved Deployment. Yes edits to `menu.confirm` text, runs the shared rollout runner, and edits the message with the outcome.
- **Shared rollout runner**: extracted from `restartCommand`. It holds `DeploymentRestarter`, `RestartReadyConfig`, messenger and logger. `Start(ctx, chatID, namespace, name)` calls `RestartDeployment`, replies `restart_triggered` or `restart_failed`, and runs `WaitForRollout` in a goroutine with `context.WithoutCancel` and the configured timeout. `restartCommand.Run` and the menu's Yes both call it. Existing command tests must still pass unchanged.
- **Interfaces**: `DeploymentLister { ListDeployments(ctx) ([]kube.Deployment, error) }` (consumed by menu and watch wiring), `DeploymentRestarter` (existing), `InlineMessenger { SendInlineKeyboard; EditInlineKeyboard; AnswerCallback }` (consumed by menu).

## Telegram client (phase 1)

Adds `CallbackButton{Text, Data string}`, `SendInlineKeyboard`, `EditInlineKeyboard` (`tgbotapi.NewEditMessageTextAndMarkup`) and `AnswerCallback` (`tgbotapi.NewCallback`). All go through `c.send` and the `RetryingSender`. Data longer than 64 bytes is an error before any request. The existing `LinkButton` API is unchanged. Constructor names come from tgbotapi v5 and are verified in the module source during apply.

## Configuration (phase 1)

```yaml
kubernetes:
  allowed_namespaces: ["internal-apps", "infrastructure"]   # shared by watch and menu
deployment_watch:
  telegram_chat_id: "123456789"          # main telegram client
  debounce: "10s"
  rollout_timeout: "10m"
  poll_interval: "15s"
  reconnect_backoff: {min: "1s", max: "1m"}
deployment_menu:
  command: "restart"
  description: "Restart a Deployment"
  allowed_chat_ids: ["123456789"]        # workflow_bot client
  page_size: 8                            # 1..10
  confirm_timeout: "2m"
```

- `kubernetes.allowed_namespaces` is required and non-empty when either section is set.
- Duration keys are added to the `validateDurationUnits` list. Each must be positive.
- The menu command name is checked with the existing `telegramCommandPattern` and against all other commands in `validateBotCommands`.
- Startup: `newKubeClient` runs when restarts, jobs, the watch or the menu is configured. `setupWorkflowBot` also runs when the menu is set and requires `workflow_bot.bot_token`. `registerCommands` publishes the menu command last.

## Messages (phase 1)

Keys: `watch.started`, `watch.completed`, `watch.failed`, `watch.timed_out` (vars: `deployment`, `namespace`, `revision`, `images`, `timeout`), and `menu.title`, `menu.confirm`, `menu.cancelled`, `menu.empty`, `menu.expired`, `menu.unauthorized`, `menu.failed`, `menu.page`. Placeholders use the `{name}` form that `Catalog.Render` checks.

## Phase 2 (ArgoCD Application watch)

- `ApplicationReducer` implements `Reducer[Application]` for `argoproj.io/v1alpha1` Applications. Source: the generic `watchResource` on the namespaced path, with `Filter` on the configured namespace (`application_watch.namespace`, default `argocd`).
- Seed records phase, health and revision silently.
- `Apply` emits `application.sync_failed` when `status.operationState.phase` is `Failed` or `Error`, once per (Application, revision). It emits `application.degraded` on a transition into `Degraded` health, once per (Application, revision).
- Revision: `status.operationState.syncResult.revision`, then `status.sync.revision`. The template is `{revision_line}`, which is built only when the revision is non-empty (`application.revision_line: "Revision: {revision}"`). This keeps an empty revision out of the message.
- No new Notifier, loop or detector interface. Only message keys and a new source and reducer are added.
- Config: `application_watch: {namespace, telegram_chat_id}`, uses the same `reconnect_backoff` as phase 1.

## Decisions

1. **Duplicate messages for bot restarts: accepted for v1.** A `/restart` sends `restart_triggered`, and the watcher then sends started and completed for the same generation. The option to skip the generation returned by the PATCH response is not implemented in phase 1.
2. **Rollouts in flight at startup: report the terminal outcome only.** The seed sends nothing. A rollout in flight at seed time sends no started message, and sends its completed, failed or timed out message when that outcome occurs. Its timeout clock starts at seed time. A Deployment whose `Progressing` condition already reports `ProgressDeadlineExceeded` at seed time sends nothing for that generation. A stable Deployment sends nothing. Tested by `TestSeedRollouts` (task 4.7).
3. **Watch messages use the main Telegram client** (`telegram.bot_token`), sent to `deployment_watch.telegram_chat_id`.
4. **RBAC: one ClusterRole and one ClusterRoleBinding, not per-namespace RoleBindings.** See "RBAC (phase 1)". The allowlist is enforced in code.

## Open questions

5. **Phase 2 multi-source revision.** `status.sync.revisions` is the multi-source field and is a candidate fallback. It is not in the requested order. Confirm against the homelab's ArgoCD version during phase 2.
6. **Stale spec text.** `bot-command-registry` says placeholders are `%s`, but `default.yaml` and `Catalog.Render` use `{name}`. This change uses `{name}`. The stale text is not fixed here.
