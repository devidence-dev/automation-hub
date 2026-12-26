# deployment-rollout-watch Specification

## Purpose
Watches Kubernetes Deployments in allowlisted namespaces and tells the operator in Telegram when a rollout starts and when it ends, whatever triggered it. Startup, reconnects and repeated updates must not produce bursts of messages.

## Requirements

### Requirement: Namespace allowlist scope
The system SHALL watch Deployments only in the namespaces listed in `kubernetes.allowed_namespaces`. Changes in any other namespace SHALL NOT produce messages. An empty or missing list SHALL fail config loading when `deployment_watch` or `deployment_menu` is configured, naming `kubernetes.allowed_namespaces`. RBAC is cluster-wide, so this allowlist is the scope control and SHALL be enforced in code for the watch and for the restart menu.

#### Scenario: Other namespaces ignored
- **WHEN** `kubernetes.allowed_namespaces` is `["internal-apps", "infrastructure"]` and Deployment `monitoring/grafana` gets a new generation
- **THEN** no message is sent for `monitoring/grafana`

#### Scenario: Empty allowlist rejected
- **WHEN** `deployment_watch` is configured and `kubernetes.allowed_namespaces` is `[]`
- **THEN** config loading fails with an error that names `kubernetes.allowed_namespaces`

#### Scenario: New namespace needs no RBAC change
- **WHEN** `media` is added to `kubernetes.allowed_namespaces` and the bot restarts
- **THEN** Deployments in `media` are watched and listed
- **AND** no change to the cluster RBAC is needed

### Requirement: Startup seeds state silently
The first list of Deployments SHALL only record each Deployment's generation and rollout state. The seed itself SHALL NOT send any message. A rollout that is in progress at seed time SHALL send no "rollout started" message, and SHALL send only its terminal message (completed, failed or timed out) when that outcome occurs. A stable Deployment SHALL send no message.

#### Scenario: Healthy deployments at startup
- **WHEN** the bot starts and `internal-apps/automation-hub` and `infrastructure/github-runner` are fully rolled out
- **THEN** no message is sent for either Deployment, at seed time or on later events that do not change the generation

#### Scenario: Rollout already running at startup
- **WHEN** the bot starts while `internal-apps/automation-hub` has generation 7 and `observedGeneration` 6
- **THEN** no start message is sent for generation 7 at any time
- **AND** when generation 7 reaches completed, exactly one completed message is sent for it

#### Scenario: Rollout already running at startup fails
- **WHEN** the bot starts while `infrastructure/github-runner` has generation 5 in flight, and its `Progressing` condition later reports `ProgressDeadlineExceeded`
- **THEN** exactly one failed message is sent for generation 5 and no started message is sent

#### Scenario: Rollout already failed at startup
- **WHEN** the bot starts while `infrastructure/github-runner` generation 5 already has `Progressing` reason `ProgressDeadlineExceeded`
- **THEN** no message is sent for generation 5

### Requirement: Rollout started notification
A Deployment's generation increase SHALL start a rollout. The system SHALL send one "rollout started" message after the configured `deployment_watch.debounce` has passed without a further generation increase, and only if the rollout is still in progress at that moment. A started message SHALL NOT be sent twice for the same generation. A rollout that is in progress at seed time SHALL NOT send a started message.

#### Scenario: Rollout started after debounce
- **WHEN** `internal-apps/automation-hub` changes from generation 7 to generation 8 at 10:00:00 and `debounce` is `10s`
- **THEN** the chat receives one started message for `automation-hub` in `internal-apps` at 10:00:10 or later, with revision 8 and its image tags

#### Scenario: Bumps coalesced
- **WHEN** generation goes from 7 to 8 at 10:00:00, to 9 at 10:00:04, and `debounce` is `10s`
- **THEN** exactly one started message is sent, for generation 9, at 10:00:14

#### Scenario: Fast rollout sends no start message
- **WHEN** generation 8 reaches `rolloutComplete` at 10:00:05 and `debounce` is `10s`
- **THEN** no started message is sent for generation 8
- **AND** one completed message is sent for generation 8

### Requirement: Completed notification
The system SHALL send one completed message for a generation when the Deployment reports `observedGeneration` at least equal to `generation`, updated, ready and available replicas equal to the desired replicas, and `status.replicas` equal to `updatedReplicas` (so old pods still terminating or surging do not count as complete).

#### Scenario: Completed
- **WHEN** generation 8 of `internal-apps/automation-hub` with 2 desired replicas reports 2 total (`status.replicas`), 2 updated, 2 ready and 2 available
- **THEN** the chat receives one completed message for `automation-hub` in `internal-apps`, with revision 8
- **AND** the message includes the duration line when the rollout start was observed (see Requirement: Duration line)

#### Scenario: Surge pods still present
- **WHEN** generation 8 of a 1-replica Deployment reports 1 updated, 1 ready, 1 available and `status.replicas` 2
- **THEN** the rollout is not treated as complete and no completed message is sent

### Requirement: Bot restarts in a watched namespace are reported by the watcher only
When the bot triggers a restart in a namespace this watcher covers, the watcher SHALL send the rollout's terminal message as for any other rollout, and it is the only result message for that restart. The watcher SHALL NOT suppress or change its messages because of the restart origin; the origin is shown as an additional line (Requirement: Origin line). This resolves the duplicate of the earlier design: the bot sends only an acknowledgement (`restart-commands`).

#### Scenario: One result for a bot restart
- **WHEN** `@px1` restarts `infrastructure/github-runner` through `/restart` and the rollout completes
- **THEN** the chat receives exactly one completed message for `github-runner` in `infrastructure`, with the origin line `Telegram /restart by @px1`
- **AND** the bot sends no other result message for that restart

#### Scenario: Restart in a namespace outside the watch
- **WHEN** the bot restarts `media/jellyfin` and `media` is not in `kubernetes.allowed_namespaces`
- **THEN** the watcher sends nothing for it and the bot sends its own result (`restart-commands`)

### Requirement: Origin line
A watch message SHALL show the line `👤 <origin>` only when the restart origin annotation (key `kubernetes.restart_origin_annotation`) has a timestamp equal to the pod template's `kubectl.kubernetes.io/restartedAt` of the same object. In every other case, including a missing or malformed annotation, the line SHALL be omitted, not printed empty. The origin SHALL be HTML-escaped.

#### Scenario: Bot restart shows the origin
- **WHEN** `infrastructure/github-runner` has template `restartedAt` `2026-12-01T10:00:00Z` and annotation value `2026-12-01T10:00:00Z Telegram /restart by @px1`, and it completes
- **THEN** the completed message has the line `👤 Telegram /restart by @px1`

#### Scenario: Later kubectl restart shows no stale origin
- **WHEN** the annotation value is `2026-12-01T10:00:00Z Telegram /restart by @px1` but the template `restartedAt` is now `2026-12-02T08:00:00Z` after a `kubectl rollout restart`
- **THEN** the started and completed messages have no origin line

#### Scenario: ArgoCD sync without the bot
- **WHEN** an ArgoCD sync changes the template and the annotation is absent
- **THEN** the messages have no origin line and no empty placeholder text

#### Scenario: Origin is escaped
- **WHEN** the origin is `Telegram /restart by <b>x</b>`
- **THEN** the line shows the escaped text, not an HTML tag

### Requirement: Duration line
The completed and failed messages SHALL show the time from the rollout start to the terminal state, as `⏱️ ready in <duration>` for completed and `⏱️ failed after <duration>` for failed. The duration is rounded to the second. It SHALL be omitted when the rollout start was not observed, which is the case for a rollout in flight at seed time or a generation first seen on a relist, and SHALL NOT be printed empty. The timed out message keeps its `{timeout}` value and has no duration line.

#### Scenario: Duration rendered
- **WHEN** generation 8 starts at 10:00:00 and completes at 10:00:12
- **THEN** the completed message has the line `⏱️ ready in 12s`

#### Scenario: Failed duration
- **WHEN** generation 5 starts at 10:00:00 and fails at 10:03:00
- **THEN** the failed message has the line `⏱️ failed after 3m0s`

#### Scenario: Seeded rollout has no duration
- **WHEN** the bot starts with generation 7 in flight and it completes later
- **THEN** the completed message has no duration line

### Requirement: Timed out still reported during reconnect backoff
The timeout check SHALL keep running while the watch is reconnecting, so a rollout that does not finish within `rollout_timeout` reports its timed out message even when the watch is down.

#### Scenario: Timeout while the watch is down
- **WHEN** generation 8 of `internal-apps/automation-hub` starts, the watch loses its connection for 15 minutes, and `rollout_timeout` is `10m`
- **THEN** one timed out message is sent for generation 8 when the timeout passes, before the watch resumes

### Requirement: Failed notification
The system SHALL send one failed message for a generation when the Deployment has `observedGeneration` at least equal to `generation` and its `Progressing` condition has reason `ProgressDeadlineExceeded`. A stale condition left from an earlier generation SHALL NOT fail the new generation.

#### Scenario: Progress deadline exceeded
- **WHEN** the `Progressing` condition of `infrastructure/github-runner` generation 5 with `observedGeneration` 5 has reason `ProgressDeadlineExceeded`
- **THEN** the chat receives one failed message for `github-runner` in `infrastructure`, with revision 5

#### Scenario: Stale failure condition on new generation
- **WHEN** generation 1 failed with `ProgressDeadlineExceeded`, then an event arrives with generation 2, `observedGeneration` 1 and the old condition
- **THEN** no failed message is sent for generation 2

### Requirement: Timed out notification
The system SHALL send one timed out message for a generation that has neither completed nor failed within `deployment_watch.rollout_timeout` of its first observed generation change, or of the seed for a rollout that is in progress at startup. The check SHALL run every `deployment_watch.poll_interval`.

#### Scenario: Timed out
- **WHEN** generation 8 of `internal-apps/automation-hub` has not completed 10 minutes after it was first observed, and `rollout_timeout` is `10m` and `poll_interval` is `15s`
- **THEN** the chat receives one timed out message for generation 8

### Requirement: One terminal message per generation
Each generation SHALL get at most one terminal message, which is completed, failed or timed out. A terminal state reached after a timed out message for the same generation SHALL NOT send another message.

#### Scenario: Completion after timeout
- **WHEN** generation 8 of `internal-apps/automation-hub` is reported timed out and later reports completed
- **THEN** no message is sent for the completion

### Requirement: Message content is never empty
Every watch message SHALL include the Deployment name, its namespace, a revision and at least one image tag. The revision SHALL be the `deployment.kubernetes.io/revision` annotation, or the generation when that annotation is absent. The image tag SHALL be the tag of each container image, or the full image reference when the image has no tag. A value that is empty SHALL NOT be rendered.

#### Scenario: Revision annotation missing
- **WHEN** a started message is built for `internal-apps/automation-hub` at generation 8 without the revision annotation
- **THEN** the message shows revision `8`

#### Scenario: Image without tag
- **WHEN** a container image is `ghcr.io/example/app@sha256:abc123` with no tag
- **THEN** the message shows the full image reference in the images field

### Requirement: Messages come from the catalog
The texts of started, completed, failed and timed out messages SHALL come from the catalog keys `watch.started`, `watch.completed`, `watch.failed` and `watch.timed_out`, and the origin and duration lines from `watch.origin_line`, `watch.duration_ready_line` and `watch.duration_failed_line`. A `messages:` override SHALL replace one of them. A template with a placeholder the code does not supply SHALL fail config loading, naming the key.

#### Scenario: Override replaces started text
- **WHEN** the config sets `messages: {watch.started: "Rollout de {deployment} en {namespace}, revision {revision}."}`
- **THEN** a started message reads `Rollout de automation-hub en internal-apps, revision 8.`

#### Scenario: Unknown placeholder rejected
- **WHEN** the config sets `watch.completed` to a text containing `{pod}`
- **THEN** config loading fails with an error that names `watch.completed`

### Requirement: Watch reconnects from the last resource version
The watch SHALL resume from the last `resourceVersion` it received after a dropped connection. When the API server answers the watch with `410 Gone` or an `ERROR` event with code 410, the system SHALL relist, send messages for known Deployments that transitioned during the gap (omitting duration when a new generation was first seen by the relist), record unknown Deployments silently, drop missing Deployments, send nothing for unchanged Deployments, and watch again.

#### Scenario: Dropped connection resumes
- **WHEN** the watch stream ends after resourceVersion `104233`
- **THEN** the next watch request uses `resourceVersion=104233`
- **AND** no Deployment is listed again

#### Scenario: Expired resource version
- **WHEN** the watch returns `410 Gone` for resourceVersion `99120`
- **THEN** the system relists all allowlisted Deployments
- **AND** a Deployment whose generation did not change sends no message

#### Scenario: Transition during relist gap
- **WHEN** the watch returns `410 Gone` and the relist shows a known Deployment that completed, failed, or started a new generation during the gap
- **THEN** the transition message is sent and, for a generation first seen on the relist, its duration line is omitted

### Requirement: Reconnect backoff bounded by config
Between failed watch attempts the system SHALL wait with exponential backoff that starts at `deployment_watch.reconnect_backoff.min` and never exceeds `deployment_watch.reconnect_backoff.max`. A successful event resets the backoff. Both values MUST be positive, and `min` MUST NOT exceed `max`; otherwise config loading fails naming the key.

#### Scenario: Backoff growth
- **WHEN** `reconnect_backoff` is `{min: "1s", max: "1m"}` and the API server refuses the watch six times in a row
- **THEN** the waits are 1s, 2s, 4s, 8s, 16s and 32s

#### Scenario: Backoff capped
- **WHEN** the API server refuses the watch seven times with `min: "1s"` and `max: "1m"`
- **THEN** the seventh wait is 1m

#### Scenario: Inverted bounds rejected
- **WHEN** the config sets `reconnect_backoff: {min: "2m", max: "1m"}`
- **THEN** config loading fails with an error that names `deployment_watch.reconnect_backoff.min`

### Requirement: Duplicate events are deduplicated
A watch event that does not change the generation or the rollout state SHALL NOT send a message. Each (Deployment, generation) pair SHALL be tracked so that repeated events for the same generation produce at most one started and one terminal message.

#### Scenario: Status-only update
- **WHEN** `internal-apps/automation-hub` generation 8 gets a MODIFIED event that only changes `status.readyReplicas` from 1 to 2 while still in progress
- **THEN** no new message is sent

### Requirement: Image lines show changes
A watch message SHALL show each container's image tag as `old → new` when the tag changed since the rollout's baseline, and as the plain tag otherwise. Containers SHALL be matched by name. A container only in the baseline SHALL NOT be shown. A reorder alone SHALL NOT produce an arrow or a cause line. Registry or digest changes with the same tag SHALL show the plain tag. Without a baseline (a rollout in flight at seed) only plain tags are shown.

#### Scenario: Image bump
- **WHEN** `internal-apps/automation-hub` changes its container from tag `1.2.0` to `1.3.0` at generation 8
- **THEN** the started and completed messages show the image line `🏷️ 1.2.0 → 1.3.0`

#### Scenario: Registry only
- **WHEN** the image changes from `ghcr.io/x/app:1.3.0` to `registry.local/x/app:1.3.0`
- **THEN** the image line shows `🏷️ 1.3.0`

#### Scenario: Seeded rollout
- **WHEN** the bot starts with generation 7 in flight
- **THEN** its image line shows only the current tag

### Requirement: Cause lines
A watch message SHALL show one line per cause that applies, in this order: `🔁 Restart` when the pod template `restartedAt` changed; `📈 Scaled <from> → <to>` when the desired replicas changed; `🧩 Pod template changed` when the generation moved and no image change, restart or scale explains it. The causes SHALL be computed from the baseline and the current Deployment.

#### Scenario: Restart only
- **WHEN** `kubectl rollout restart` changes `restartedAt` and the image is unchanged
- **THEN** the message has one line `🔁 Restart`

#### Scenario: Scale
- **WHEN** the desired replicas change from 2 to 3 and the image is unchanged
- **THEN** the message has the line `📈 Scaled 2 → 3`

#### Scenario: Combined causes
- **WHEN** the image changes from `1.2.0` to `1.3.0` and the bot restarts the Deployment in the same rollout
- **THEN** the message has the image line `🏷️ 1.2.0 → 1.3.0` and the line `🔁 Restart`

#### Scenario: Unknown cause
- **WHEN** the generation moves and nothing else changes that the bot can see
- **THEN** the message has the line `🧩 Pod template changed`

#### Scenario: Helm checksum annotation
- **WHEN** a chart adds or changes a checksum annotation on the pod template
- **THEN** the rollout is reported with the line `🧩 Pod template changed`

### Requirement: Missing values are omitted
A value that is missing or empty SHALL omit its part of the message. No restart line is shown when neither side has `restartedAt`, no scale line when the replicas are unchanged, and no arrow when the baseline has no tag for a container. No empty text SHALL be rendered.

#### Scenario: Container added
- **WHEN** the current Deployment has a container `metrics` that the baseline does not have
- **THEN** its image shows its plain tag and no arrow

#### Scenario: Reordered containers
- **WHEN** the containers `app` and `sidecar` swap their order in the pod template and no image changes
- **THEN** no arrow and no cause line are shown

### Requirement: ConfigMap-only changes send no message
A change that does not bump the Deployment generation SHALL send no message. A ConfigMap or Secret change alone does not bump the generation, so it sends nothing. Field-by-field diffs of env, resources or other template fields are not shown.

#### Scenario: ConfigMap change
- **WHEN** a ConfigMap used by `internal-apps/automation-hub` changes and the Deployment generation stays the same
- **THEN** no message is sent

### Requirement: Watch failures never stop the bot
An API error or a failed Telegram send in the watcher SHALL be logged and SHALL NOT stop the watcher loop or the bot. A failed send SHALL NOT be retried by the watcher beyond the Telegram client's own retry policy.

#### Scenario: Telegram send fails
- **WHEN** Telegram rejects the completed message for `automation-hub`
- **THEN** the error is logged with the Deployment name and namespace
- **AND** the watcher keeps watching and the next event is processed

#### Scenario: API server unreachable
- **WHEN** the API server is unreachable at startup
- **THEN** the bot starts, the watcher retries with backoff, and no message is sent until a list succeeds

### Requirement: Watch notifications go to one configured chat
Watch messages SHALL be sent to `deployment_watch.telegram_chat_id` through the main Telegram client. When `deployment_watch` is absent, the watcher SHALL NOT start and no Kubernetes watch request SHALL be made.

#### Scenario: Watch disabled
- **WHEN** the config has no `deployment_watch` section
- **THEN** no Deployment watch request is sent to the API server

#### Scenario: Chat missing
- **WHEN** `deployment_watch` is set without `telegram_chat_id`
- **THEN** config loading fails with an error that names `deployment_watch.telegram_chat_id`

### Requirement: Timing values from config with defaults
`deployment_watch.debounce` SHALL default to `10s`, `rollout_timeout` to `10m`, `poll_interval` to `15s`, and `reconnect_backoff` to `{min: "1s", max: "1m"}`. Each duration MUST be positive and MUST carry a unit; a value that fails either rule SHALL fail config loading naming the key.

#### Scenario: Defaults without values
- **WHEN** `deployment_watch` sets only `telegram_chat_id` and `kubernetes.allowed_namespaces` is `["internal-apps"]`
- **THEN** debounce is `10s`, rollout timeout is `10m`, poll interval is `15s`, and reconnect backoff is `1s` to `1m`

#### Scenario: Unparsable duration
- **WHEN** the config sets `rollout_timeout: "soon"`
- **THEN** config loading fails with an error that names `deployment_watch.rollout_timeout`
