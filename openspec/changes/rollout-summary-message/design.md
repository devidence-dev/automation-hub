# Design

## Context

- `internal/services/deploywatch/watcher.go`: `Watcher.dispatch` calls `Notifier.Notify` for every message while holding `w.mu`, for both the event path and the sweep path. Messages of one watcher are therefore serialized, but the grouping state must still be guarded by its own mutex, because it must not depend on the caller.
- `notifier.go`: `catalogNotifier.Notify` builds vars (`dropEmptyVars`, `escapeVars`, images, causes, optional lines), renders the catalog key, and calls `SendHTML`, which discards the Telegram message ID.
- `reducer.go`: `DeploymentReducer` emits `Message` values with keys `watch.started`, `watch.completed`, `watch.failed`, `watch.timed_out`. The reducer stays unchanged.
- `internal/services/telegram/client.go`: `send` uses `retrier.Request` and drops the result. `RetryingSender.Send` returns the `tgbotapi.Message`, which carries `MessageID`. `EditInlineKeyboard` already edits text, but it sets a keyboard.
- `tgbotapi` v5.5.1 (`bot.go`): a Telegram error with `ok:false` becomes `&tgbotapi.Error{Code, Message: description}`. The `Message` field is what Telegram says, for example `Bad Request: message is not modified: ...`. A 400 is not retried by `retryable`.

## Goals and non-goals

Goals: one message per window, edited in place, with the rules in the proposal. Non-goals: a timer or delayed queue, persistence, grouping of ArgoCD messages, causes or origin in summary lines.

## Decisions

### 1. Telegram client (`internal/services/telegram/client.go`)

- Add `SendHTMLMessage(chatID, message string) (int, error)`. It sends with HTML parse mode through `c.retrier.Send` and returns `MessageID`. `SendHTML` keeps its signature and calls `SendHTMLMessage`, discarding the ID.
- Add `EditHTML(chatID string, messageID int, text string) error`. It uses `tgbotapi.NewEditMessageText`, sets `ParseMode = HTML`, and sends no reply markup. The caller escapes variable text.
- In `send`, when the error is a `*tgbotapi.Error` whose `Message` contains `message is not modified`, return nil and log at Debug, not Error. The check belongs in the Telegram package, because only it knows Telegram's wording.
- `chatID` is validated through `resolveChat` as in the other methods. A nil or uninitialized client sends nothing and returns `(0, nil)`, the same as `ready()` does elsewhere.

### 2. Notifier split (`internal/services/deploywatch/notifier.go`)

- Replace the `HTMLMessenger` interface with a consumer-side `HTMLPublisher { SendHTMLMessage; EditHTML }`. `*telegram.Client` implements it. Remove `HTMLMessenger` if nothing else uses it.
- `NewCatalogNotifier` returns an exported `*CatalogNotifier` with three methods:
  - `Render(msg Message) (string, error)`: the existing `buildVars` and `catalog.Render` path, with no I/O.
  - `Fragment(key string, vars map[string]string) (string, error)`: raw `catalog.Render` with no escaping, used only to compose summary changes (decision 4).
  - `Publish(msg Message) (int, error)`: `Render`, then `SendHTMLMessage`, returning the ID. Errors are logged as today.
  - `Notify(msg Message) error`: `Publish` and discard the ID. The behavior is identical to today.
- Header and summary lines are also `Message` values, so they use the same escaping, empty-field dropping and optional-line logic.

### 3. Grouping notifier (new file `internal/services/deploywatch/grouping.go`)

Consumer-side interfaces, defined in this file:

```go
type rolloutRenderer interface {          // *CatalogNotifier
    Render(msg Message) (string, error)
    Publish(msg Message) (int, error)
    Fragment(key string, vars map[string]string) (string, error)
}
// HTMLPublisher (defined in notifier.go) is used for the summary: SendHTMLMessage and EditHTML.
```

`GroupingConfig { ChatID string; Window time.Duration; MaxHold time.Duration; Now func() time.Time; Logger *zap.Logger }`. `NewGroupingNotifier(renderer rolloutRenderer, sender HTMLPublisher, cfg GroupingConfig) Notifier`.

The type is a Notifier that decorates the catalog notifier. It is installed only when `Window > 0`. The catalog notifier stays the only code that renders a `Message`.

State, guarded by one `sync.Mutex` held for the whole `Notify` call:

- `lastEvent time.Time`, `anchorID int` (0 means no summary message), `entries []*summaryEntry` in first-appearance order, and `index map[string]*summaryEntry` keyed by `namespace/deployment`.
- `summaryEntry { latest Message; state entryState }`, with `entryState` in `{inProgress, completed, failed, timedOut}`, derived from the message key.

Window expiry is lazy. On each `Notify`, let `idle = now - lastEvent`. The window (`entries`, `index`, `anchorID`) is cleared when it exists, `idle >= Window`, and either no entry is in progress or `idle >= MaxHold`. An in-progress line keeps the window open while `idle < MaxHold`; the line closes through its own completed, failed or timed out event, which sets `lastEvent`. `MaxHold` is `rollout_timeout + poll_interval`, set by the wiring: the reducer emits timed out on the poll after `rollout_timeout`, and the started event that sets `lastEvent` trails the observed generation change by `debounce`, so a live stuck line is never idle for `MaxHold`. A line idle that long lost its terminal event (its Deployment was deleted mid-rollout, or a relist or reseed dropped its state) and no longer holds the window. `MaxHold` never shortens the window: `idle >= Window` is always required. Then set `lastEvent = now`. No timers and no goroutines.

`Notify` algorithm:

1. Keys other than the four watch keys go to `renderer.Publish` and return its error.
2. Apply the expiry rule above and upsert the entry for the message (state and `latest` are replaced, so a redeployed Deployment updates its own line).
3. If the key is `failed` or `timed_out`, call `renderer.Publish(msg)`. This is always a new message and never an edit.
4. Compute `text` with the render rule (decision 4). If the text is longer than 4096 UTF-16 code units (decision 6), reset the window to contain only the current entry, set `anchorID = 0`, and recompute `text`.
5. If `anchorID != 0`, call `sender.EditHTML(chatID, anchorID, text)`. On success, stop. On any error, log at Warn with key, namespace and deployment, and fall through to step 6.
6. If `anchorID == 0` and the key is `started` or `completed`, or if step 5 failed, call `sender.SendHTMLMessage(chatID, text)`, store the ID as `anchorID`, and return the error if any. A failed send keeps the state, so the next event retries with the full text.
7. Combine the errors of steps 3 and 5-6 with `errors.Join`. The watcher logs them.

A `failed` or `timed_out` event with no anchor sends only its own message, which is what the spec requires.

### 4. Render rule for the summary message

- If the window holds exactly one entry and its state is not failed or timed out, the text is `Render(entry.latest)`. This is the detailed message of the latest state, so `started` becomes `completed` in place with its duration and causes.
- Otherwise the text is the header, then the summary lines joined with `"\n"`, in first-appearance order. The header text ends with a newline, so the catalog supplies the blank line after it.

Header: `Render` of a `Message` with key `watch.summary.header`. `Vars["total"]` is always set. `completed`, `in_progress`, `failed` and `timed_out` are set only when their count is above zero. Each has an `OptionalLine` (placeholders `completed_part`, `in_progress_part`, `failed_part`, `timed_out_part`, keys `watch.summary.<same name>`, `Var` the count name), so a zero count leaves no text. Example: `📦 Rollouts · 6 apps · ✅ 4 · 🔄 1 · ❌ 1`.

Summary line: `Render` of a `Message` with the state key (`watch.summary.started`, `.completed`, `.failed` or `.timed_out`), `Vars["target"] = namespace + "/" + deployment`, `Vars["changes"]` (the composed string below) and `Vars["duration"]` (completed and failed only, when known). `Lines` are `changes_part` (Var `changes`) and `duration_part` (Var `duration`). The line `Message` carries no `Images` and no `Causes`, so nothing is rendered twice. Origin is never copied.

Changes composition (`summaryChanges(msg Message) (string, error)` in `grouping.go`). It is built from raw values through `renderer.Fragment`, so `buildVars` escapes the result exactly once:
1. Scale part: when `msg.Causes` holds `KeyWatchCauseScaled`, `Fragment(watch.summary.cause_scaled, {from, to})`.
2. Image part: each `msg.Images` item rendered with `Fragment(item.Key, item.Vars)` (keys `watch.image_change` or `watch.image_tag`, as in the detailed message), joined with `Fragment(watch.image_separator)`.
3. Icons: for each cause in order, `watch.summary.cause_restart` for `KeyWatchCauseRestart` and `watch.summary.cause_template` for `KeyWatchCauseTemplate`, joined with `watch.summary.icon_separator`. The icons go before the image part, separated by `icon_separator`. The image part may be empty, and then only the icons appear.
4. `changes` = the non-empty parts of [scale part, icons + image part] joined with `watch.summary.segment_separator`.

Examples the tests must reproduce: `1 → 2 · 1.0.5` (scaled, tag unchanged), `🔁 2024.10.22-7ca5933` (restart), `🧩 2.4.0` (template change), `v1.0.0 → v1.0.1` (image change, no icon).

### 5. Catalog texts (`internal/messages/default.yaml`, `internal/services/deploywatch/reducer.go`)

```yaml
  summary:
    header: "📦 Rollouts · {total} apps{completed_part}{in_progress_part}{failed_part}{timed_out_part}\n"
    completed_part: " · ✅ {completed}"
    in_progress_part: " · 🔄 {in_progress}"
    failed_part: " · ❌ {failed}"
    timed_out_part: " · ⏱️ {timed_out}"
    started: "🔄 {target}{changes_part}"
    completed: "✅ {target}{changes_part}{duration_part}"
    failed: "❌ {target}{changes_part}{duration_part}"
    timed_out: "⏱️ {target}{changes_part}"
    changes_part: "  {changes}"
    duration_part: " · {duration}"
    cause_restart: "🔁"
    cause_template: "🧩"
    cause_scaled: "📈 {from} → {to}"
    icon_separator: " "
    segment_separator: " · "
```

Constants in `reducer.go` next to the existing keys, one per entry above: `KeyWatchSummaryHeader = "watch.summary.header"`, `KeyWatchSummaryStarted`, `KeyWatchSummaryCompleted`, `KeyWatchSummaryFailed`, `KeyWatchSummaryTimedOut`, `KeyWatchSummaryCompletedPart`, `KeyWatchSummaryInProgressPart`, `KeyWatchSummaryFailedPart`, `KeyWatchSummaryTimedOutPart`, `KeyWatchSummaryChangesPart`, `KeyWatchSummaryDurationPart`, `KeyWatchSummaryCauseRestart`, `KeyWatchSummaryCauseTemplate`, `KeyWatchSummaryCauseScaled`, `KeyWatchSummaryIconSeparator`, `KeyWatchSummarySegmentSeparator`. The `OptionalLine` placeholders from decision 4 are supplied by code, so startup validation must accept them. The existing `applyLines` empties a placeholder whose var is absent, so no empty text appears.

### 6. Limits

- The 4096 limit is Telegram's protocol limit, so it is a named constant `maxMessageUnits = 4096` in `grouping.go`, with a comment naming it as the protocol limit.
- Length is counted in UTF-16 code units of the HTML text (`len(utf16.Encode([]rune(text)))`). This counts tags too, so it is conservative. It is the strictest simple measure, since an emoji counts as two units.
- A single line cannot realistically reach the limit. If one ever does, the send fails, the error is logged, and the state is kept. No truncation is added.

### 7. Config (`internal/config/config.go`)

- `DeploymentWatchConfig` gets `GroupWindow time.Duration \`mapstructure:"group_window"\``.
- Constant `defaultDeploymentWatchGroupWindow = 5 * time.Minute`.
- `applyDeploymentWatchDefaults` sets it when `!viper.IsSet("deployment_watch.group_window")`. An explicit zero is kept.
- Add `deployment_watch.group_window` to the duration-unit key list of `validateDurationUnits`.
- `validateDeploymentWatch` rejects a negative value with `deployment_watch.group_window must not be negative, got <value>`. Zero is valid. Do not use `requirePositive` for this key.

### 8. Wiring (`cmd/automation-hub/main.go`)

Extract the notifier choice into `newDeploymentNotifier(w *config.DeploymentWatchConfig, catalog, client, logger) deploywatch.Notifier`. It returns the grouping notifier when `w.GroupWindow > 0`, and the plain `*CatalogNotifier` otherwise. `setupDeploymentWatch` calls it. The reducer, source and watcher are unchanged.

### 9. Concurrency

The grouping mutex covers the whole `Notify`, including network calls. This keeps edits ordered. The watcher already serializes calls, so the lock is not contended. The decorator never calls back into the watcher, so there is no lock-order risk.

### 10. Logging

Edit fallbacks log at Warn with `key`, `namespace`, `deployment`, `message_id` and the error. Chat IDs are logged as the other senders do. No new log fields carry secrets.

### 11. Functions and complexity

`Notify` must stay within gocognit 15 by delegating to small helpers: `expireIfIdle`, `upsert`, `renderText`, `publishSummary`, `editOrSend`. Each helper gets its own table test.

## Test plan

- Fake clock: `Now` is a field in tests, set per step. No `time.Sleep`.
- Fakes: a recording `HTMLPublisher` that returns incrementing IDs, can fail the next edit or send, and records `(op, chatID, id, text)`. A `rolloutRenderer` built from the real `*CatalogNotifier` with the embedded catalog, so the text is real.
- Tables: every behavior in the spec has one row. Scenario-level assertions compare the recorded operations and the final summary text.
- Concurrency: one test runs many goroutines calling `Notify` under `-race` and checks that the final summary lists every Deployment once.

## Decisions after review

The first draft's open questions are closed by the coordinator's decisions:

1. The window stays open while any summary line is in progress, up to `MaxHold` (`rollout_timeout + poll_interval`) after the last event. `group_window` counts from the last event only once no line is in progress, or once an in-progress line has been silent for `MaxHold`. A stuck rollout ends through its `timed out` event, which closes its line (marked timed out), so the window can expire. A line whose terminal event never arrives (Deployment deleted mid-rollout, relist or reseed after a watch gap) stops holding the window after `MaxHold`, so the next rollout opens a new message instead of editing an old one. Proven by `TestGroupingWindowLifecycle` (rows "in-progress line keeps the window open", "stuck line closes through timeout", "timed out one poll after rollout timeout", and the "orphaned line" rows at, under and past `MaxHold`) and `TestGroupingMaxHoldBelowWindow` (a `MaxHold` shorter than `Window` never closes the window early).
2. Summary lines keep first-appearance order. The origin text is dropped from summary lines; the single-rollout detailed message keeps it. Compact cause icons are kept as in decision 4.

The README and the config example describe both rules (tasks 7.1 and 7.2).
