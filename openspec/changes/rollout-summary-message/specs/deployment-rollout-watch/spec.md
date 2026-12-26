# deployment-rollout-watch Delta

## MODIFIED Requirements

### Requirement: Rollout started notification
A Deployment's generation increase SHALL start a rollout. The system SHALL send one "rollout started" message after the configured `deployment_watch.debounce` has passed without a further generation increase, and only if the rollout is still in progress at that moment. When grouping is enabled and the rollout is not the first of its window, the started state SHALL be a line of the grouped summary and SHALL NOT create a message (see Requirement: Summary message is the first rollout message edited in place). A started message SHALL NOT be sent twice for the same generation. A rollout that is in progress at seed time SHALL NOT send a started message.

#### Scenario: Rollout started after debounce
- **WHEN** `internal-apps/automation-hub` changes from generation 7 to generation 8 at 10:00:00 and `debounce` is `10s` and it is the first rollout of its window
- **THEN** the chat receives one started message for `automation-hub` in `internal-apps` at 10:00:10 or later, with revision 8 and its image tags

#### Scenario: Bumps coalesced
- **WHEN** generation goes from 7 to 8 at 10:00:00, to 9 at 10:00:04, and `debounce` is `10s`
- **THEN** exactly one started message is sent, for generation 9, at 10:00:14

#### Scenario: Fast rollout sends no start message
- **WHEN** generation 8 reaches `rolloutComplete` at 10:00:05 and `debounce` is `10s`
- **THEN** no started message is sent for generation 8
- **AND** one completed message is sent for generation 8

#### Scenario: Started inside a grouped window
- **WHEN** `infrastructure/github-runner` starts generation 5 at 10:01:00 while `internal-apps/automation-hub` is already the open window's first message, and `group_window` is `5m`
- **THEN** no new message is sent for the started state
- **AND** the summary message gains a line for `github-runner` in progress

### Requirement: Completed notification
The system SHALL send one completed message for a generation when the Deployment reports `observedGeneration` at least equal to `generation`, updated, ready and available replicas equal to the desired replicas, and `status.replicas` equal to `updatedReplicas` (so old pods still terminating or surging do not count as complete). When grouping is enabled and the Deployment is part of an open summary, the completed state SHALL update its line in that summary in place (see Requirement: Summary message is the first rollout message edited in place).

#### Scenario: Completed
- **WHEN** generation 8 of `internal-apps/automation-hub` with 2 desired replicas reports 2 total (`status.replicas`), 2 updated, 2 ready and 2 available and it is the only Deployment of its window
- **THEN** the chat receives one completed message for `automation-hub` in `internal-apps`, with revision 8
- **AND** the message includes the duration line when the rollout start was observed (see Requirement: Duration line)

#### Scenario: Surge pods still present
- **WHEN** generation 8 of a 1-replica Deployment reports 1 updated, 1 ready, 1 available and `status.replicas` 2
- **THEN** the rollout is not treated as complete and no completed message is sent

#### Scenario: Completed inside a grouped window
- **WHEN** `internal-apps/automation-hub` completes generation 8 while the open summary lists it as in progress
- **THEN** its summary line changes to completed in the same message
- **AND** no new message is sent

### Requirement: Failed notification
The system SHALL send one failed message for a generation when the Deployment has `observedGeneration` at least equal to `generation` and its `Progressing` condition has reason `ProgressDeadlineExceeded`. A stale condition left from an earlier generation SHALL NOT fail the new generation. A failed message SHALL always be a new message, even inside a grouped window; it SHALL NOT be an edit of the summary. The summary line of that Deployment SHALL be edited to show it as failed.

#### Scenario: Progress deadline exceeded
- **WHEN** the `Progressing` condition of `infrastructure/github-runner` generation 5 with `observedGeneration` 5 has reason `ProgressDeadlineExceeded`
- **THEN** the chat receives one failed message for `github-runner` in `infrastructure`, with revision 5

#### Scenario: Stale failure condition on new generation
- **WHEN** generation 1 failed with `ProgressDeadlineExceeded`, then an event arrives with generation 2, `observedGeneration` 1 and the old condition
- **THEN** no failed message is sent for generation 2

#### Scenario: Failure inside a grouped window
- **WHEN** `infrastructure/github-runner` fails while the open summary lists eight other Deployments
- **THEN** one new failed message is sent with the detailed failed text
- **AND** the summary message is edited so that the `github-runner` line is marked failed

### Requirement: Timed out notification
The system SHALL send one timed out message for a generation that has neither completed nor failed within `deployment_watch.rollout_timeout` of its first observed generation change, or of the seed for a rollout that is in progress at startup. The check SHALL run every `deployment_watch.poll_interval`. Inside a grouped window the timed out message SHALL be a new message, and the summary line of that Deployment SHALL be edited to show it as timed out.

#### Scenario: Timed out
- **WHEN** generation 8 of `internal-apps/automation-hub` has not completed 10 minutes after it was first observed, and `rollout_timeout` is `10m` and `poll_interval` is `15s`
- **THEN** the chat receives one timed out message for generation 8

#### Scenario: Timed out inside a grouped window
- **WHEN** generation 8 of `internal-apps/automation-hub` times out while the open summary lists it as in progress
- **THEN** one new timed out message is sent
- **AND** the summary line of `automation-hub` is edited to show timed out

### Requirement: Bot restarts in a watched namespace are reported by the watcher only
When the bot triggers a restart in a namespace this watcher covers, the watcher SHALL send the rollout's terminal message as for any other rollout, and it is the only result message for that restart. The watcher SHALL NOT suppress or change its messages because of the restart origin; the origin is shown as an additional line (Requirement: Origin line). When the rollout is part of a grouped window, its result is a line of the summary, and the origin is shown only in the detailed message of a window that has a single Deployment. This resolves the duplicate of the earlier design: the bot sends only an acknowledgement (`restart-commands`).

#### Scenario: One result for a bot restart
- **WHEN** `@px1` restarts `infrastructure/github-runner` through `/restart` and the rollout completes as the only rollout of its window
- **THEN** the chat receives exactly one completed message for `github-runner` in `infrastructure`, with the origin line `Telegram /restart by @px1`
- **AND** the bot sends no other result message for that restart

#### Scenario: Restart inside a grouped window
- **WHEN** `@px1` restarts `infrastructure/github-runner` through `/restart` while the summary lists two other Deployments and the rollout completes
- **THEN** the summary gains a completed line for `github-runner`
- **AND** the summary shows no origin line

#### Scenario: Restart in a namespace outside the watch
- **WHEN** the bot restarts `media/jellyfin` and `media` is not in `kubernetes.allowed_namespaces`
- **THEN** the watcher sends nothing for it and the bot sends its own result (`restart-commands`)

### Requirement: Messages come from the catalog
The texts of started, completed, failed and timed out messages SHALL come from the catalog keys `watch.started`, `watch.completed`, `watch.failed` and `watch.timed_out`, and the origin and duration lines from `watch.origin_line`, `watch.duration_ready_line` and `watch.duration_failed_line`. The grouped summary texts SHALL come from the catalog keys under `watch.summary`: `header`, the count parts `completed_part`, `in_progress_part`, `failed_part` and `timed_out_part`, the line texts `started`, `completed`, `failed` and `timed_out`, and the parts `changes_part`, `duration_part`, `cause_restart`, `cause_template`, `cause_scaled`, `icon_separator` and `segment_separator`. A `messages:` override SHALL replace one of them. A template with a placeholder the code does not supply SHALL fail config loading, naming the key.

#### Scenario: Override replaces started text
- **WHEN** the config sets `messages: {watch.started: "Rollout de {deployment} en {namespace}, revision {revision}."}`
- **THEN** a started message reads `Rollout de automation-hub en internal-apps, revision 8.`

#### Scenario: Override replaces a summary line
- **WHEN** the config sets `messages: {watch.summary.completed: "OK {target}{changes_part}{duration_part}"}`
- **THEN** a completed summary line reads `OK apps/dozzle  v11.5.0 → v11.6.0 · 3s`

#### Scenario: Unknown placeholder rejected
- **WHEN** the config sets `watch.completed` to a text containing `{pod}`
- **THEN** config loading fails with an error that names `watch.completed`

### Requirement: Timing values from config with defaults
`deployment_watch.debounce` SHALL default to `10s`, `rollout_timeout` to `10m`, `poll_interval` to `15s`, `reconnect_backoff` to `{min: "1s", max: "1m"}` and `group_window` to `5m`. Each of debounce, rollout timeout, poll interval and reconnect backoff MUST be positive. `group_window` MUST NOT be negative and MAY be zero, which disables grouping. Every duration MUST carry a unit; a value that fails a rule SHALL fail config loading naming the key.

#### Scenario: Defaults without values
- **WHEN** `deployment_watch` sets only `telegram_chat_id` and `kubernetes.allowed_namespaces` is `["internal-apps"]`
- **THEN** debounce is `10s`, rollout timeout is `10m`, poll interval is `15s`, reconnect backoff is `1s` to `1m` and group window is `5m`

#### Scenario: Unparsable duration
- **WHEN** the config sets `rollout_timeout: "soon"`
- **THEN** config loading fails with an error that names `deployment_watch.rollout_timeout`

#### Scenario: Zero group window accepted
- **WHEN** the config sets `group_window: "0s"`
- **THEN** config loading succeeds and grouping is disabled

#### Scenario: Negative group window rejected
- **WHEN** the config sets `group_window: "-1m"`
- **THEN** config loading fails with an error that names `deployment_watch.group_window`

### Requirement: Watch failures never stop the bot
An API error or a failed Telegram send in the watcher SHALL be logged and SHALL NOT stop the watcher loop or the bot. A failed send SHALL NOT be retried by the watcher beyond the Telegram client's own retry policy, except that a grouped summary whose edit fails is sent as a new message (Requirement: Edit fallback and length limit).

#### Scenario: Telegram send fails
- **WHEN** Telegram rejects the completed message for `automation-hub`
- **THEN** the error is logged with the Deployment name and namespace
- **AND** the watcher keeps watching and the next event is processed

#### Scenario: API server unreachable
- **WHEN** the API server is unreachable at startup
- **THEN** the bot starts, the watcher retries with backoff, and no message is sent until a list succeeds

## ADDED Requirements

### Requirement: Grouping window
When `deployment_watch.group_window` is greater than zero, rollout events (started, completed, failed and timed out) of Deployments SHALL be grouped into windows. Every rollout event restarts the window. A window closes when `group_window` passes without a rollout event and either no summary line is in progress or an in-progress line has been silent for `rollout_timeout` plus `poll_interval`. Window state is kept in memory only.

#### Scenario: Window restarts with each event
- **WHEN** rollout events of `internal-apps/automation-hub` arrive at 10:00:10, 10:04:30 and 10:08:50 with `group_window` `5m`
- **THEN** all three belong to one window and only one summary message exists for them

#### Scenario: Silence closes the window
- **WHEN** the last rollout event of a window was at 10:08:50, no summary line is in progress, and the next rollout event is at 10:14:00 with `group_window` `5m`
- **THEN** the event starts a new window
- **AND** its message is sent in detailed format as a new message

#### Scenario: Open line keeps the window open
- **WHEN** `internal-apps/automation-hub` starts at 10:00:10 (sent as `M1`) and completes at 10:09:00, with `group_window` `5m` and no other rollout event
- **THEN** the completion edits `M1` in place, because its line was in progress and the window stayed open
- **AND** no new message is sent

#### Scenario: Stuck line closes through timeout
- **WHEN** `infrastructure/github-runner` starts at 10:00:10 and times out at 10:10:10 with `rollout_timeout` `10m` and `group_window` `5m`
- **THEN** one new timed out message is sent and the line is marked timed out
- **AND** a rollout event at 10:14:00 still belongs to the same window
- **AND** a rollout event at 10:20:30 starts a new window

#### Scenario: Orphaned line stops holding the window
- **WHEN** `infrastructure/github-runner` starts at 10:00:10 and no terminal event ever arrives for it (its Deployment was deleted mid-rollout), with `rollout_timeout` `10m`, `poll_interval` `15s` and `group_window` `5m`
- **AND** `internal-apps/automation-hub` completes at 10:10:25
- **THEN** the window has expired: the completion starts a new window
- **AND** its message is sent as a new detailed message, and no old summary message is edited

#### Scenario: Restart loses the summary
- **WHEN** the hub restarts while a window is open
- **THEN** the next rollout event opens a new window and is sent as a new detailed message

### Requirement: Summary message anchors on the first rollout
The first started or completed message of a window SHALL be sent immediately in its detailed format. Its message ID SHALL be the summary message for the rest of the window.

#### Scenario: First rollout of a window
- **WHEN** `internal-apps/automation-hub` starts generation 8 at 10:00:00 with `debounce` `10s` and no window is open
- **THEN** the chat receives one detailed started message `M1` at 10:00:10
- **AND** `M1` is the summary message of the window

### Requirement: Summary message is edited in place
When the window holds a second Deployment, or a Deployment has failed or timed out, the summary message SHALL be edited into the summary, not resent.

#### Scenario: Second Deployment edits the first message
- **WHEN** `internal-apps/automation-hub` starts generation 8 at 10:00:00 and is sent as the first message `M1` at 10:00:10, and `infrastructure/github-runner` starts generation 5 at 10:01:00 and `group_window` is `5m`
- **THEN** `M1` is edited into a summary with the header `2 rollouts`, the count `2 in progress`, and two lines in that order
- **AND** no new message is sent

### Requirement: Single Deployment shows its detailed state
While the window holds exactly one Deployment that has not failed, the summary message SHALL show that Deployment's detailed message for its latest state. A started line that later completes in the same window SHALL be updated in place and SHALL NOT create a message.

#### Scenario: Started becomes completed in place
- **WHEN** `internal-apps/automation-hub` starts generation 8 at 10:00:00, is sent as `M1` at 10:00:10, and completes at 10:00:20 with a duration of `10s` and no other rollout occurs
- **THEN** only one message exists for the window
- **AND** `M1` shows the completed detailed text with the line `⏱️ ready in 10s`

### Requirement: Summary header
A summary message SHALL start with the header `📦 Rollouts · <total> apps`, then the count per state, shown only for states with a non-zero count, in the order completed, in progress, failed, timed out. A blank line follows the header.

#### Scenario: Header and lines of a batch
- **WHEN** six Deployments are in the summary: four completed, one in progress and one failed, with the durations and changes shown below
- **THEN** the summary reads:
```
📦 Rollouts · 6 apps · ✅ 4 · 🔄 1 · ❌ 1

✅ infrastructure/adguardhome  v1.0.0 → v1.0.1 · 4s
✅ apps/dozzle  v11.5.0 → v11.6.0 · 3s
✅ apps/it-tools  🔁 2024.10.22-7ca5933 · 12s
✅ apps/dumbpad  📈 1 → 2 · 1.0.5 · 5s
🔄 infrastructure/netbird-router  0.84.0 → 0.84.1
❌ apps/webdav  v5.17.3 → v5.18.0
```

### Requirement: Summary line
Each Deployment SHALL have one line, in order of first appearance: the state icon, `namespace/deployment`, then after two spaces the changes. A completed or failed line with a known duration SHALL end with ` · <duration>`. Origin text SHALL NOT appear in summary lines. Empty parts SHALL NOT be rendered.

#### Scenario: Line without changes
- **WHEN** `infrastructure/github-runner` is in progress and no image is known
- **THEN** its line reads `🔄 infrastructure/github-runner` with no separator and no empty part

#### Scenario: Origin is not shown
- **WHEN** `apps/it-tools` was restarted by `@px1` through `/restart` and it is in a summary
- **THEN** its line shows no origin text

### Requirement: Summary changes
The changes of a summary line SHALL be the scale part (`📈 <from> → <to>`, when scaled) followed by the image part, joined with ` · `. The image part is `old → new` for a changed image and the plain tag otherwise. A restart (`🔁`) or pod template change (`🧩`) icon goes before the image part, separated by a space. Every icon and format SHALL come from the message catalog.

#### Scenario: Restart line
- **WHEN** `apps/it-tools` completes after a bot restart with unchanged tag `2024.10.22-7ca5933` and duration `12s`
- **THEN** its line reads `✅ apps/it-tools  🔁 2024.10.22-7ca5933 · 12s`

#### Scenario: Scaled line with its tag
- **WHEN** `apps/dumbpad` completes with replicas scaled from 1 to 2, tag `1.0.5` unchanged and duration `5s`
- **THEN** its line reads `✅ apps/dumbpad  📈 1 → 2 · 1.0.5 · 5s`

#### Scenario: Pod template change line
- **WHEN** `apps/homepage` is in progress, its generation moved with no image, restart or scale change, and its tag is `2.4.0`
- **THEN** its line reads `🔄 apps/homepage  🧩 2.4.0`

#### Scenario: Image change line
- **WHEN** `infrastructure/adguardhome` completes with its image tag changed from `v1.0.0` to `v1.0.1` and duration `4s`
- **THEN** its line reads `✅ infrastructure/adguardhome  v1.0.0 → v1.0.1 · 4s` with no icon

### Requirement: Failures and timeouts are separate messages
A failed or timed out message in a grouped window SHALL always be a new message with detailed text and SHALL NOT be an edit. The summary line of that Deployment SHALL be edited to show the failure. Edits do not notify, so the failure message is the only alert. When the window has no summary message, only the failure message is sent.

#### Scenario: Failure is a new message
- **WHEN** a summary `M1` lists nine Deployments and `infrastructure/github-runner` reports `ProgressDeadlineExceeded` for generation 5 at 10:05:00
- **THEN** one new failed message is sent with ID different from `M1`
- **AND** `M1` is edited so that the `github-runner` line is marked failed and the header count of failed becomes `1`

#### Scenario: Failure without a summary message
- **WHEN** `infrastructure/github-runner` is the only Deployment of its window and fails
- **THEN** one failed message is sent and no summary message is edited or created

### Requirement: Edit fallback and length limit
If editing the summary message fails for any reason, the full summary SHALL be sent as a new message that becomes the summary message, so no event is lost. When the summary text would exceed 4096 characters, counted in UTF-16 code units, a new summary message SHALL start with the current Deployment only, and the earlier summary message SHALL keep its last text. A Telegram answer `message is not modified` (an edit with unchanged text) is not an error.

#### Scenario: Deleted summary message
- **WHEN** the summary message `M1` was deleted in the chat and the next rollout event arrives
- **THEN** the edit fails and the full summary is sent as a new message
- **AND** later events edit the new message

#### Scenario: Summary limit reached
- **WHEN** the next summary text would exceed 4096 characters
- **THEN** a new summary message starts with the current Deployment only
- **AND** the earlier summary message keeps its last text

### Requirement: Grouping disabled keeps the previous behavior
When `deployment_watch.group_window` is `0s`, every started, completed, failed and timed out message SHALL be sent as its own new message, as before this change.

#### Scenario: Zero window
- **WHEN** the config sets `group_window: "0s"` and `internal-apps/automation-hub` and `infrastructure/github-runner` complete within one minute
- **THEN** two completed messages are sent, one per Deployment, and none is edited
