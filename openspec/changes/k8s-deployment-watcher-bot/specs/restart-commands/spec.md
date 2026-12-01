# Spec Delta

## Purpose

Changes the outcome of a restart triggered from Telegram in a namespace the watcher covers: the bot acknowledges, and the watcher sends the one result message. Every restart the bot triggers also records who asked, in an annotation the watcher reads. Outside coverage, the restart behaves as before.

## MODIFIED Requirements

### Requirement: Restart a Deployment from Telegram
When an allowed chat sends a restart command, the system SHALL trigger a rollout restart of the configured Deployment in its namespace. On success the reply SHALL be `🔄 Deployment *<deployment>* restart triggered. Waiting for it to come back online...`, unless the watcher covers the Deployment (Requirement: Restart in a watched namespace is reported once). On failure the reply SHALL be `❌ Failed to restart the deployment. Check the hub logs or try again later.`, and no readiness wait starts. Each restart SHALL write the origin annotation in the same PATCH (Requirement: Restart origin annotation).

#### Scenario: Restart triggered
- **WHEN** an allowed chat sends `/restart_runner`, which points to Deployment `github-runner` in namespace `infrastructure`, and `infrastructure` is not covered by the watcher
- **THEN** the rollout restart is sent to `infrastructure/github-runner`
- **AND** the chat receives `🔄 Deployment *github-runner* restart triggered. Waiting for it to come back online...`

#### Scenario: Ready again
- **WHEN** the rollout of `github-runner` reports ready within the timeout and the restart is not covered by the watcher
- **THEN** the chat receives `✅ Deployment *github-runner* is up and running again.`

#### Scenario: Kubernetes API error
- **WHEN** the Kubernetes API answers the restart with 403
- **THEN** the chat receives `❌ Failed to restart the deployment. Check the hub logs or try again later.`
- **AND** no readiness wait is started and the error is logged

## ADDED Requirements

### Requirement: Restart in a watched namespace is reported once
A restart SHALL be covered by the watcher when `deployment_watch` is configured and the Deployment's namespace is in `kubernetes.allowed_namespaces`. For a covered restart the bot SHALL NOT start a readiness wait or send a result message; it SHALL only acknowledge with `restart.requested`. The watcher SHALL send exactly one terminal message for the rollout.

#### Scenario: Covered restart sends only the acknowledgement
- **WHEN** an allowed chat sends `/restart_runner` for `infrastructure/github-runner` and `deployment_watch` is configured with `infrastructure` in the allowlist
- **THEN** the chat receives `🔄 Restart requested · <code>infrastructure/github-runner</code>`
- **AND** no `WaitForRollout` call is made by the bot and no `restart triggered` or `ready` text is sent

#### Scenario: Watcher sends the result
- **WHEN** the rollout of the covered restart completes
- **THEN** the watcher sends one `watch.completed` message for `github-runner` in `infrastructure`, with the origin line and the duration

#### Scenario: Restart without coverage waits and reports
- **WHEN** an allowed chat sends `/restart_runner` for `media/jellyfin` and `media` is not in `kubernetes.allowed_namespaces`
- **THEN** the bot waits for the rollout and sends its own `restart triggered` and `ready`, timeout or failed text

### Requirement: Restart origin annotation
Every restart the bot triggers SHALL write, in one PATCH, the pod template annotation `kubectl.kubernetes.io/restartedAt` = `T` and the Deployment annotation named by `kubernetes.restart_origin_annotation` = `T` followed by one space and the origin text. The origin text is `Telegram /<command>`, with ` by <sender>` added when the sender label is known.

#### Scenario: Origin set in the same patch
- **WHEN** `@px1` triggers `/restart` for `infrastructure/it-tools` at `2026-12-01T10:00:00Z`
- **THEN** one PATCH sets the template `restartedAt` to `2026-12-01T10:00:00Z` and the annotation value to `2026-12-01T10:00:00Z Telegram /restart by @px1`

#### Scenario: Unknown sender
- **WHEN** a fixed command runs from an update with no sender label
- **THEN** the annotation value is the timestamp followed by `Telegram /<command>`

#### Scenario: Custom annotation key
- **WHEN** the config sets `kubernetes.restart_origin_annotation: "ops.example.com/origin"`
- **THEN** the PATCH writes the origin under `ops.example.com/origin` and no other key is written for the origin
