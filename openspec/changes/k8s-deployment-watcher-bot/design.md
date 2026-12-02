# Design

## Phases

- **Phase 1**: Deployment watch (`deployment-rollout-watch`), `/restart` menu (`restart-menu`), Telegram callbacks and inline keyboards, config and RBAC documentation. Code is implemented and verified.
- **Phase 1b**: menu layout (namespace picker, then one namespace's Deployments), one result message per bot restart (sent by the watcher when it covers the Deployment), the origin line and the duration on watcher messages. It changes phase 1 code and is specified in "Phase 1b" below. Tasks are section 9 of `tasks.md`.
- **Phase 2**: ArgoCD Application watch (`argocd-application-watch`). It adds one event source, one reducer and two message templates. It changes no phase 1 code. Phase 2 tasks are not applied with phase 1 or 1b.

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
- `Message`: `{Key string, Vars map[string]string, Lines []OptionalLine}`. It is a catalog key plus values, with no text. Reducers never render or send. `OptionalLine` is described in Phase 1b.
- `Notifier` (consumer: `Watcher`): `Notify(Message) error`. Implementation `catalogNotifier` renders with `messages.Catalog.Render`, HTML-escapes each value, and sends through `HTMLMessenger` (`SendHTML`, existing method). Vars that are empty are dropped before render so the catalog text can make a line optional.
- `Filter[T]` is a decorator on `EventSource[T]` that keeps objects whose namespace is in `kubernetes.allowed_namespaces`.

The watch loop (`Watcher.Run`): list, `Seed`, watch from the last `resourceVersion`, `Apply` each event, call `Sweep` on a ticker of `poll_interval`, relist on `ErrResourceVersionGone`, and back off between failed attempts with `reconnect_backoff`. Bookmark events only update `resourceVersion`. Errors are logged. The loop does not return until its context is cancelled.

### Kube client changes (phase 1)

- Generic helpers `listResource(ctx, path, out)` and `watchResource(ctx, path, rv, handle)` on the existing `Client`. Phase 1 uses `/apis/apps/v1/deployments` (cluster-wide). Phase 2 uses `/apis/argoproj.io/v1alpha1/namespaces/argocd/applications`.
- `watchResource` cannot use `httpx.Send`, which buffers the whole body. It reads lines with a `bufio.Scanner` whose buffer is `kubernetes.http.max_response_bytes`. A longer line returns `event too large` (`bufio.ErrTooLong`). A `410` status or an `ERROR` event with code 410 returns `ErrResourceVersionGone`.
- The watch uses a second `http.Client` built from the kubernetes settings with `Timeout: 0`, so `kubernetes.http.timeout` does not cut it. It sends no `timeoutSeconds`, so the API server chooses when to close the stream and the loop reconnects. No duration is hardcoded.
- `WaitForRollout` and `rolloutComplete` stay as they are. `WaitForRollout` remains the readiness path for the bot when the watcher does not cover the Deployment.
- Phase 1b changes `RestartDeployment` (one PATCH that also writes the origin annotation) and adds two fields to `Deployment` (`Annotations`, `RestartedAt`). See Phase 1b.

### RBAC (phase 1)

- One global watch: a single `list` and `watch` on `/apis/apps/v1/deployments` covers every namespace. The `kubernetes.allowed_namespaces` allowlist is enforced in code, by `Filter` for the watch and by the menu listing. Cluster-wide RBAC does not widen the scope.
- Adding a namespace to `kubernetes.allowed_namespaces` needs no RBAC change.
- Homelab, documented only (user step, task 6.2): one ClusterRole `automation-hub-deployment-watch` and one ClusterRoleBinding to ServiceAccount `automation-hub` in `internal-apps`. Per-namespace RoleBindings are not used.
- Minimum verbs on `apps/deployments`: `get` (`getDeployment` in `WaitForRollout`), `list` and `watch` (the watch and its relist), `patch` (`RestartDeployment`).
- No `pods` or `replicasets` rule. `WaitForRollout` reads only the Deployment status through `rolloutComplete`, and the reducer reads only the Deployment object, including its `Progressing` condition. Add a rule only if that changes.
- Mitigation (context, not a task in this change): the user plans to run the hub as a distroless, non-root image with a read-only root filesystem. That limits what a compromised pod can do with the cluster-wide token.

## Phase 1 rollout detection (`DeploymentReducer`)

Per Deployment, the reducer keeps `generation`, `startedAt`, `startObserved`, `debounceUntil`, `reportedStart`, `terminal`, `inFlight`, revision, images and origin.

- A generation increase starts a rollout: `startedAt = now`, `startObserved = true`, `debounceUntil = now + debounce`, `reportedStart = false`, `terminal = false`. A further increase before the debounce resets `debounceUntil`, so bumps coalesce into one start message with the latest revision.
- `Sweep` emits `watch.started` once when `!reportedStart && !terminal && now >= debounceUntil`. Latency is up to `debounce + poll_interval`.
- `Apply` emits `watch.completed` when `rolloutComplete` holds for the current generation and `terminal` is false. Completion inside the debounce window emits completed without started.
- `Apply` emits `watch.failed` when the `Progressing` condition has reason `ProgressDeadlineExceeded`.
- `Sweep` emits `watch.timed_out` when `inFlight && !terminal && now - startedAt >= rollout_timeout`. Later completion of that generation emits nothing.
- `Seed` records state with no message. A Deployment in flight at seed time (current generation not `rolloutComplete`) gets `reportedStart = true`, so it never sends started. Its `startedAt` is the seed time, so `rollout_timeout` counts from seed, and `startObserved = false`, so its duration is omitted (Phase 1b). Its completed, failed or timed out message is still sent. If its `Progressing` condition already reports `ProgressDeadlineExceeded` at seed time, it gets `terminal = true` and sends nothing for that generation. A stable Deployment gets no message and no in-flight state. See Decision 2.
- `Deleted` drops the state.
- Revision: annotation `deployment.kubernetes.io/revision`, falling back to `generation`. Images: each container image's tag, or the full reference when there is no tag. Empty vars are dropped, so an empty value is never rendered.

Test strategy: `DeploymentReducer` is pure and takes `now` as an argument, so table-driven tests need no real clock. The `Watcher` loop uses a fake `EventSource` and a fake sleep for backoff.

## Restart menu (phase 1, layout replaced in phase 1b)

- **Command spec**: `deploymentMenuCommand` implements `CommandSpec` (name from `deployment_menu.command`, no schedule, `allowList` from `allowed_chat_ids`). `Run` shows the namespace picker (page 1). It also implements a `CallbackHandler` interface.
- **Callback routing**: `BotHandler.Handle` checks `update.CallbackQuery` first. It finds the handler by prefix from `CallbackHandler.Prefixes()`. A prefix with no handler is answered with `bot.unknown_command`. Every callback is answered once. Phase 1b keeps this routing and adds prefixes (see "Phase 1b, callback data").
- **Pending store** (`pendingStore`, in memory, mutex-protected): entries `{id, chatID, namespace, name, expiresAt}`. Ids come from a counter. `Take(id, chatID, now)` removes and returns the entry, or fails when it is unknown, expired, or bound to another chat. Expired entries are swept on `Add`. Pending state is lost on restart, as the non-goals state.
- **Confirmation message** names the resolved Deployment. Yes edits to the `menu.confirm` text, runs the shared rollout runner, and the runner decides the outcome (Phase 1b).
- **Shared rollout runner** (`rolloutRunner`): used by `restartCommand.Run` and by the menu's Yes. Phase 1b changes its behavior for watched namespaces.
- **Interfaces**: `DeploymentLister { ListDeployments(ctx) ([]kube.Deployment, string, error) }` (consumed by menu and watch wiring), `DeploymentRestarter` (consumed by the runner), `InlineMessenger { SendInlineKeyboard; EditInlineKeyboard; AnswerCallback }` (consumed by menu).

## Telegram client (phase 1)

Adds `CallbackButton{Text, Data string}`, `SendInlineKeyboard`, `EditInlineKeyboard` (`tgbotapi.NewEditMessageTextAndMarkup`) and `AnswerCallback` (`tgbotapi.NewCallback`). All go through `c.send` and the `RetryingSender`. Data longer than 64 bytes is an error before any request. The existing `LinkButton` API is unchanged. Constructor names come from tgbotapi v5 and are verified in the module source during apply.

Phase 1b sends the acknowledgement `restart.requested`, which uses `<code>`, by editing the confirmation message. Task 9.20 confirms that `EditInlineKeyboard` sends HTML parse mode. If it does not, the parse mode is set there, and a test proves it.

## Configuration (phases 1 and 1b)

```yaml
kubernetes:
  allowed_namespaces: ["internal-apps", "infrastructure"]   # shared by watch, menu and the restart origin
  restart_origin_annotation: "automation-hub.devidence.dev/restart-origin"   # phase 1b, default shown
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
  columns: 2                              # buttons per row, 1..3 (phase 1b)
  page_size: 20                           # buttons per page, 1..40 (phase 1b; phase 1 was 8, 1..10)
  confirm_timeout: "2m"
```

- `kubernetes.allowed_namespaces` is required and non-empty when either section is set.
- Duration keys are added to the `validateDurationUnits` list. Each must be positive.
- The menu command name is checked with the existing `telegramCommandPattern` and against all other commands in `validateBotCommands`.
- `deployment_menu.columns` defaults to `2` and must be 1 to 3. `page_size` defaults to `20` and must be 1 to 40. Each error names its key. Both are constants in `internal/config/config.go`, not literals in the code paths.
- `kubernetes.restart_origin_annotation` defaults to `automation-hub.devidence.dev/restart-origin` and must match the Kubernetes annotation key form (optional DNS-subdomain prefix, `/`, then a name of at most 63 characters). It sits under `kubernetes`, not under `deployment_menu`, because the writers (the fixed restart commands and the menu) and the reader (the watcher) are in different sections.
- `WatchedNamespaces` for the runner is set by `main.go`: `kubernetes.allowed_namespaces` when `deployment_watch` is set, otherwise empty.
- Startup: `newKubeClient` runs when restarts, jobs, the watch or the menu is configured. `setupWorkflowBot` also runs when the menu is set and requires `workflow_bot.bot_token`. `registerCommands` publishes the menu command last.

## Messages

Phase 1 keys: `watch.started`, `watch.completed`, `watch.failed`, `watch.timed_out` (vars: `deployment`, `namespace`, `revision`, `images`, `timeout`), and `menu.confirm`, `menu.cancelled`, `menu.empty`, `menu.expired`, `menu.unauthorized`, `menu.failed`, `menu.page`. Placeholders use the `{name}` form that `Catalog.Render` checks. `Catalog.Render` fails when a placeholder has no entry in the vars map; an entry with an empty value is accepted.

Phase 1b keys (all in `internal/messages/default.yaml`, listed in tasks 9.2 to 9.4):

- Menu: `menu.title` (changed text: the namespace picker title), `menu.deployments` (`{namespace}`), `menu.namespace_button` (`{namespace}`, `{count}`), `menu.button_prev`, `menu.button_next`, `menu.button_yes`, `menu.button_cancel`, `menu.button_back`. The button labels move from Go constants to the catalog, so no label is hardcoded.
- Bot acknowledgement, used only when the watcher covers the Deployment: `restart.requested` (`{target}`) = `🔄 Restart requested · <code>{target}</code>`.
- Origin, written into the annotation value by the bot (the value is stored raw; it is escaped when rendered): `origin.command` (`{command}`) = `Telegram /{command}`, `origin.command_user` (`{command}`, `{user}`) = `Telegram /{command} by {user}`.
- Watcher lines, used through `OptionalLine` (see Phase 1b): `watch.origin_line` = `\n👤 {origin}`, `watch.duration_ready_line` = `\n⏱️ ready in {duration}`, `watch.duration_failed_line` = `\n⏱️ failed after {duration}`. Each starts with a newline, so a missing line leaves nothing behind.
- Watcher templates: `watch.started`, `watch.completed`, `watch.failed` and `watch.timed_out` each gain `{causes}` after the image line and `{origin_line}` after that. `watch.completed` and `watch.failed` also gain `{duration_line}`. The `{images}` placeholder is filled by the notifier from the `Message.Images` items, not from a plain var.
- Change cause and image keys: `watch.image_tag` (`{tag}`) = `{tag}`; `watch.image_change` (`{old}`, `{new}`) = `{old} → {new}`; `watch.image_separator` = `, `; `watch.cause_restart` = `\n🔁 Restart`; `watch.cause_scaled` (`{from}`, `{to}`) = `\n📈 Scaled {from} → {to}`; `watch.cause_template` = `\n🧩 Pod template changed`. The cause texts start with a newline, so an absent cause leaves no blank line.
- Unchanged: `bot.restart_triggered`, `bot.restart_ready`, `bot.restart_timeout`, `bot.restart_failed`. They are the bot's own result texts when the watcher does not cover the Deployment (Decision 1b.2).

## Phase 1b (menu layout, one result message, origin and duration)

### Constraints for every Phase 1b task

- SOLID. Each interface is small and defined where it is consumed. New interfaces: `rolloutCoverage` (handlers, one method `Covers(namespace string) bool`), `HTMLMessenger` (handlers, `SendHTML`). The rollout runner's acknowledgement is a function value, `ack func(text string)`.
- Every value is config-driven: columns, page size, timeouts, the annotation key, labels and texts come from config or the catalog. No hardcoded numbers or text in code paths.
- Table-driven tests with fakes (fake lister, restarter, messenger, clock, coverage). Test bodies are split into helpers so that no test function exceeds gocognit 15.
- Every function, tests included, stays at gocognit 15 or less. The CI gate `gate go --cognit` fails above 15.
- gosec clean. Coverage at least 80% overall.
- Telegram limits: at most 8 buttons per row, at most 100 buttons per message, callback data at most 64 bytes.

### Phase 1b, what the bot does on a restart

The runner decides by coverage, per restart:

- **Covered**: `Covers(namespace)` is true, which means `deployment_watch` is configured and the namespace is in `kubernetes.allowed_namespaces`. The runner sends one PATCH (see origin below), calls `ack` with `restart.requested`, and returns. It starts no wait and sends no result. The watcher sends the one result message: `watch.completed`, `watch.failed` or `watch.timed_out`. `watch.started` still comes first, as in phase 1.
- **Not covered** (`deployment_watch` unset, or the namespace is outside the allowlist): today's behavior, unchanged. The runner sends `bot.restart_triggered` by `SendMessage`, waits with `WaitForRollout` in the background, and sends `bot.restart_ready`, `bot.restart_timeout` or `bot.restart_failed` itself. Nothing ends silently.
- A trigger error (PATCH fails) sends `bot.restart_failed` in both cases and starts no wait. A wait error that is not a timeout is `bot.restart_failed` (Decision 1b.3).

Where `ack` goes: for `/restart` it edits the confirmation message to `restart.requested` (the menu's Yes has already set the confirmation text before it calls the runner). For the fixed commands, `ack` sends a new HTML message. `ack` is used only in the covered case.

### Phase 1b, origin annotation

- Every bot PATCH (covered or not, menu or fixed command) writes, in the same strategic merge patch:
  - `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]` = `T` (existing behavior);
  - `metadata.annotations[<restart_origin_annotation>]` = `T + " " + origin`, where `origin` is `origin.command` or `origin.command_user` with the sender label.
  `T` is one timestamp taken once in `RestartDeployment` (RFC3339, UTC). One patch means the two writes are atomic.
- The watcher shows the origin only when the annotation's timestamp equals the current `restartedAt` of the pod template. Splitting the value at the first space gives `T` and the origin. A stale annotation from an earlier bot restart therefore does not show for a later rollout, because a `kubectl rollout restart` or any template change gives a new or missing `restartedAt`.
- A rollout the bot did not start has no origin line. The origin line is also omitted when the annotation is absent or its value does not split cleanly.
- Limits: the next bot restart overwrites the annotation. An ArgoCD sync that rewrites the template removes `restartedAt`, so the origin stops showing. A restart within the same second gives the same `T`; the second restart overwrites the value anyway.
- The reducer reads the annotation from each event object for the current generation (`Deployment.Annotations` and `Deployment.RestartedAt`, new fields decoded from the existing raw object). The origin is stored with the generation state and used by every message of that generation.
- The annotation key is read from `kubernetes.restart_origin_annotation` and passed to the reducer and to the kube client. No key is hardcoded.

### Phase 1b, duration

- The reducer computes `duration = now - startedAt` at `watch.completed` and `watch.failed`, rounded to the second and formatted with `time.Duration.String`. It is set only when `startObserved` is true. A rollout in flight at seed has no observed start, so its duration is omitted.
- `watch.timed_out` keeps its `{timeout}` value and has no duration line.
- The duration and origin are passed as `Message.Vars` (raw values) plus `Message.Lines`.

### Phase 1b, optional lines

`Message` gains `Lines []OptionalLine`, where `OptionalLine{Placeholder, Key, Var string}`. The notifier renders `Key` with the escaped `Var` as its only value when `Var` is non-empty, and passes the result as the value of `Placeholder`. An empty `Var` gives an empty placeholder value, so no text is printed. This is the same pattern as the phase 2 `{revision_line}`, generalized. The fragment keys are `watch.origin_line` (`Var` `origin`), `watch.duration_ready_line` and `watch.duration_failed_line` (`Var` `duration`). The notifier escapes the `Var` value before rendering the fragment, as it escapes all values.

### Phase 1b, menu layout

Three screens, all built from the live list at each tap:

1. **Namespace picker** (`/restart`, `p|<page>`). Title `menu.title`. One button per allowed namespace that has at least one Deployment, label from `menu.namespace_button` (`<namespace> (<count>)`), sorted by namespace. `deployment_menu.columns` buttons per row. Paginated by `deployment_menu.page_size` namespaces with the Prev/Next row. Last row: Cancel.
2. **Namespace view** (`g|<n>|<page>`). Title `menu.deployments` with the namespace, then `menu.page`. One button per Deployment with its bare name, sorted by name, `columns` per row, `page_size` per page with the Prev/Next row. Last row: Back (`b|`) and Cancel (`c|`).
3. **Confirmation** (unchanged from phase 1): the Deployment's button (`s|<n>|<i>`) creates a pending entry and shows `menu.confirm` with Yes (`y|<id>`) and Cancel (`n|<id>`).

Layout arithmetic, enforced by task 9.21: a list page holds at most `page_size` (40) Deployment buttons, plus at most 2 nav buttons, plus 2 (Back and Cancel). That is at most 44 buttons, under the 100-per-message limit. Rows hold `columns` (at most 3) buttons, under the 8-per-row limit. Namespace count does not change this, because the picker paginates too.

### Phase 1b, callback data

Every payload is a prefix and small integers or a pending id, at most 64 bytes. Names never appear in callback data.

- `p|<page>`: namespace picker page. Page outside 1..pages gives `menu.expired`.
- `g|<n>|<page>`: namespace `n` (index into the sorted list of namespaces with Deployments, live) at `page`.
- `s|<n>|<i>`: Deployment `i` (index into the namespace's sorted list, live). Creates a pending entry, as in phase 1.
- `b|`: back to the namespace picker, page 1.
- `c|`: close the menu. The message is edited to `menu.cancelled` with no buttons.
- `y|<id>`, `n|<id>`: confirm or cancel the pending entry (unchanged).

Every callback is checked against the chat allowlist first, then against the live list. An index or page outside the live list is answered with `menu.expired` and causes no edit and no restart. The confirmation names the Deployment resolved at the tap.

### Phase 1b, interfaces and signatures

- `CommandSpec.Run(ctx context.Context, chatID, from string)`. `from` is the sender label. The only caller is `BotHandler.Handle`, which passes `telegramUserLabel` of the update's sender (`@username`, else first name, else empty). Workflow and job commands ignore it.
- `kube.Client.RestartDeployment(ctx, namespace, name, originAnnotation, origin string) error`: one PATCH with both writes (see origin). When `originAnnotation` or `origin` is empty, only `restartedAt` is written.
- `kube.Deployment` gains `Annotations map[string]string` (object metadata) and `RestartedAt string` (pod template annotation). Both come from the existing decoded raw object.
- `DeploymentRestarter` keeps `RestartDeployment` (new signature) and `WaitForRollout`. No `GetDeployment` is added in phase 1b.
- `rolloutCoverage { Covers(namespace string) bool }` (consumer: the runner). The implementation is a set built from `BotHandlerDeps.WatchedNamespaces`.
- `HTMLMessenger { SendHTML(chatID, text string) error }` (consumer: the runner, for `restart.requested` from the fixed commands). `BotHandlerDeps` gets `HTMLClient`, defaulted from `TelegramClient` by type assertion the same way `InlineClient` is.
- `BotHandlerDeps` gets `OriginAnnotation string` (from `kubernetes.restart_origin_annotation`) and `WatchedNamespaces []string` (set by `main.go`).
- `rolloutRequest{chatID, command, from, namespace, name string; ack func(text string)}`. `command` is the command name that triggered the restart (`restart_runner`, or `deployment_menu.command`). `from` is the sender label.
- `deploywatch` reducer constructor takes `originAnnotation string`, and `Message` gains `Lines`.

### Phase 1b, Decisions

- **1b.1 One result message per restart, from the watcher, when it covers the Deployment.** The covered runner sends no result. This resolves the duplicate message of phase 1 (Decision 1).
- **1b.2 Bot result texts kept.** `bot.restart_triggered`, `bot.restart_ready`, `bot.restart_timeout` and `bot.restart_failed` stay, because the uncovered path keeps today's behavior. No `restart.completed`, `restart.timeout` or `restart.failed` key is added.
- **1b.3 Wait errors are not timeouts.** On the uncovered path, a poll error is `bot.restart_failed`. Only `context.DeadlineExceeded` is `bot.restart_timeout`. Phase 1 reported every error as a timeout.
- **1b.4 Origin is written in the same PATCH as the restart.** The restartedAt match decides whether the watcher shows it (see origin).
- **1b.5 Namespace picker paginates.** The 100-button limit holds for any namespace count, not only the current config.
- **1b.6 Documentation targets.** `docs/config` does not exist in this repository. The config documentation goes to `configs/config.yaml.example` and `README.md`.
- **1b.7 Annotation key under `kubernetes`.** The brief suggested `deployment_menu.origin_annotation`. It sits under `kubernetes` because the fixed restart commands write it and the watcher reads it, and neither depends on the menu.
- **1b.8 `watch.started` is still sent** before the result, as in phase 1. The one result message for a bot restart is completed, failed or timed out.

### Phase 1b, change causes and image change

- **Baseline.** The reducer keeps `current` (the last Deployment summary observed) and `baseline` (a copy of the summary before the rollout started). `baseline` is set on a generation increase when no rollout is in flight, kept while the rollout is in flight so that bumps coalesce, and cleared at the terminal message. A rollout in flight at seed has `baseline == nil`.
- **Pure computation.** `changeCauses(baseline *kube.Deployment, current kube.Deployment)` lives in a new file `internal/services/deploywatch/causes.go`. It returns image items and cause items, and it reads no clock and no catalog.
  - Images: one item per container of `current`, matched by container name with the baseline. A container whose name exists in the baseline shows `old → new` when its tag is non-empty on both sides and differs; otherwise it shows the plain tag. A container present only in `current` shows its plain tag, with no arrow. A container present only in the baseline is not shown. A pure reorder of the containers therefore produces no arrow and no cause line by itself. A change of registry or digest with the same tag gives the plain tag. A reference without a tag gives the full reference (existing rule). Empty tags are dropped. Without a baseline every item is the plain tag. Init containers are out of scope.
  - Cause items, in this order: `watch.cause_restart` when `RestartedAt` differs; `watch.cause_scaled` (`from`, `to`) when `Replicas` differs; `watch.cause_template` when `current.Generation` is greater than `baseline.Generation` and no image change, restart or scale explains it. Without a baseline there are no cause items.
  - Every cause that applies is shown, one line each. An image change is shown only on the image line, not as a cause line.
- **Missing values.** Missing or empty values omit their part: an empty `RestartedAt` on both sides gives no restart item, unchanged replicas give no scale item, an empty tag is dropped, and a missing baseline container gives a plain tag. No empty `🏷️`, `📈` or `🧩` text reaches the notifier.
- **Message shape.** `Message` gains `Images []Item` and `Causes []Item`, where `Item{Key, Vars}`. The notifier renders images with `watch.image_separator` between items and concatenates causes. Both use the escaped render path. The `images` var is removed.
- **Kube fields.** The kube fields needed are `RestartedAt` (task 9.5), `Replicas` and `Generation` (existing), and `Containers []Container{Name, Image}` (task 9.36). `Containers` is decoded from `spec.template.spec.containers[].name` and `.image`. `Images` stays, with an `Images()` helper for existing users, so the phase 1 callers keep working.
- **Non-goals, documented.**
  - A ConfigMap or Secret change alone does not bump the Deployment generation, so it produces no message.
  - A Helm chart that adds a checksum annotation to the pod template does trigger a rollout, and shows `🧩 Pod template changed`.
  - A field-by-field diff of env, resources or other template fields is not shown.
  - Init containers are not compared; only `spec.template.spec.containers` is read.

### Phase 1b, known limit

A covered restart depends on the watcher. If the watch is disconnected for longer than `rollout_timeout`, the result is sent when the watcher resumes and sweeps, not earlier. There is no bot-side fallback. The watcher's sweep must keep running during reconnect backoff so that a timeout is still reported; task 9.10 proves this.

## Phase 2 (ArgoCD Application watch)

Phase 2 changes no phase 1 code except the wiring in `main.go` (task 8.4). It reuses the generic `watchResource`, the `Watcher` loop, the `Reducer[T]` interface and the `catalogNotifier` with `Message.Lines`.

- **Source.** `kube.Application` with its own raw decode, listed and watched through `listResource` and `watchResource` on `/apis/argoproj.io/v1alpha1/namespaces/<application_watch.namespace>/applications`. The namespace comes from config (default `argocd`). The decode reads `status.operationState.phase`, `status.operationState.startedAt`, `status.operationState.syncResult.revision` and `.revisions`, `status.sync.revision` and `.revisions`, and `status.health.status`. Both `revision` and `revisions` are read for both `sync` and `syncResult`.
- **Revision (resolved from cluster data).** In this homelab every Application uses `sources:` (a Helm chart plus two git sources), and the top-level `revision` strings are empty. The revisions live in arrays, for example `["5.3.0","904c40b82f463f8c749e2914f28bf19e3a15afc3","904c40b82f463f8c749e2914f28bf19e3a15afc3"]` (chart version, values repo sha, manifests repo sha). The shown revision is the first non-empty of: (1) `syncResult.revision`, (2) the last element of `syncResult.revisions`, (3) `sync.revision`, (4) the last element of `sync.revisions`. A 40-character hex value is shortened to 7 characters. Anything else, such as a chart version `5.3.0`, is shown as is. When all four are empty, `application.revision_line` is omitted through `Message.Lines`, never printed empty. Function `applicationRevision` in `application_reducer.go` implements the chain.
- **Reducer.** `ApplicationReducer` implements `Reducer[kube.Application]`. `Sweep` returns nothing, because no outcome is time-based.
  - Sync failed: `status.operationState.phase` is `Failed` or `Error`. The dedupe key is the pair (`startedAt`, phase). One message per operation. A new operation with a later `startedAt` that fails again sends again.
  - Degraded: `status.health.status == Degraded`. One message per transition into `Degraded`. The state is a boolean `degraded`, set when the Application enters Degraded and cleared when it leaves. A later re-entry sends again.
  - Recovery (leaving Degraded, or a successful sync) sends nothing. Recovery notification is out of scope.
- **Seed.** The seed records the same state silently. An Application already failed at seed records its operation key as notified, so the same operation never sends. An Application already Degraded at seed records `degraded = true`, so it sends nothing until it leaves and re-enters. Its later recovery and re-failure therefore behave as if it had been watched all along.
- **Messages.** `application.sync_failed` and `application.degraded` carry `application` and `namespace` vars and `Lines` with `application.revision_line` (`Var` `revision`). Keys: `application.sync_failed`, `application.degraded`, `application.revision_line` (`Revision: {revision}`).
- **Config.** `application_watch: {namespace (default argocd), telegram_chat_id (required)}`. The backoff comes from `deployment_watch.reconnect_backoff`, or its defaults when `deployment_watch` is absent. Messages go through the main Telegram client to `application_watch.telegram_chat_id`.
- **RBAC (homelab, documented only).** A Role and RoleBinding in namespace `argocd` with `get`, `list` and `watch` on `argoproj.io` `applications`, bound to ServiceAccount `automation-hub` in `internal-apps`. The main session writes this in the homelab repo. The implementer does not edit the homelab repo (task 8.5).

## Decisions

1. **Duplicate messages for bot restarts: resolved in phase 1b.** A restart the bot triggers in a watched namespace sends only the acknowledgement; the watcher sends the one result message. Outside coverage, the bot sends its own result as in phase 1. See Phase 1b, 1b.1.
2. **Rollouts in flight at startup: report the terminal outcome only.** The seed sends nothing. A rollout in flight at seed time sends no started message, and sends its completed, failed or timed out message when that outcome occurs. Its timeout clock starts at seed time. A Deployment whose `Progressing` condition already reports `ProgressDeadlineExceeded` at seed time sends nothing for that generation. A stable Deployment sends nothing. Tested by `TestSeedRollouts` (task 4.7).
3. **Watch messages use the main Telegram client** (`telegram.bot_token`), sent to `deployment_watch.telegram_chat_id`.
4. **RBAC: one ClusterRole and one ClusterRoleBinding, not per-namespace RoleBindings.** See "RBAC (phase 1)". The allowlist is enforced in code.

## Open questions

5. **Stale spec text.** `bot-command-registry` says placeholders are `%s`, but `default.yaml` and `Catalog.Render` use `{name}`. This change uses `{name}`. The stale text is not fixed here.
