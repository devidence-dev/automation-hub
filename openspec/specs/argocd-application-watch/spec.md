# argocd-application-watch Specification

## Purpose
Phase 2, applied after phase 1. Watches ArgoCD Application resources and tells the operator in Telegram when a sync operation fails or an Application becomes Degraded, using the same watch loop as the Deployment watch. It is not part of the phase 1 apply.

## Requirements

### Requirement: Application scope
The system SHALL watch ArgoCD Applications (`argoproj.io/v1alpha1`) only in `application_watch.namespace`, which defaults to `argocd`. A missing `application_watch.telegram_chat_id` SHALL fail config loading naming that key. When `application_watch` is absent, no Application watch request SHALL be made.

#### Scenario: Default namespace
- **WHEN** `application_watch` sets only `telegram_chat_id` `123456789`
- **THEN** the watch request is sent to namespace `argocd`

#### Scenario: Absent section
- **WHEN** the config has no `application_watch` section
- **THEN** no Application watch request is sent to the API server

### Requirement: Application startup seeds state silently
The first list of Applications SHALL only record each Application's operation phase and start time, health status and revision. It SHALL NOT send any message. An Application already failed or Degraded at seed time SHALL be remembered, so that its recovery and any later failure or degradation are handled as below.

#### Scenario: Degraded Application at startup
- **WHEN** the bot starts while `argocd/grafana` has health `Degraded`
- **THEN** no message is sent for `grafana`

#### Scenario: Failed operation at startup stays silent
- **WHEN** the bot starts while `argocd/grafana` has operation `startedAt` `T1` with phase `Failed`
- **THEN** no message is sent for `grafana` and no event for the same operation sends one later

#### Scenario: Failure after a seeded failure
- **WHEN** `argocd/grafana` was seeded with a failed operation `T1`, then reports a new operation `T2` with phase `Failed`
- **THEN** the chat receives one sync failed message for `grafana`

### Requirement: Sync failure notification
The system SHALL send one "sync failed" message per Application operation whose `status.operationState.phase` is `Failed` or `Error`. An operation is identified by its `status.operationState.startedAt` together with the phase, and a repeated event for the same operation SHALL NOT send again. The message names the Application and its namespace, and the revision line when a revision is known.

#### Scenario: Sync fails
- **WHEN** `argocd/grafana` reports operation `startedAt` `2026-12-01T09:00:00Z` with phase `Failed` at revision `3f9c1ab`
- **THEN** the chat receives one sync failed message for `grafana` in `argocd` with revision `3f9c1ab`

#### Scenario: Error phase
- **WHEN** an operation of `argocd/grafana` reports phase `Error`
- **THEN** the chat receives one sync failed message for it

#### Scenario: Repeated event for the same operation
- **WHEN** a further event for `argocd/grafana` still reports the same `startedAt` and phase `Failed`
- **THEN** no new message is sent

#### Scenario: New operation fails again
- **WHEN** `argocd/grafana` starts a new operation with a later `startedAt` that also fails
- **THEN** one more sync failed message is sent

### Requirement: Degraded health notification
The system SHALL send one "degraded" message per transition of `status.health.status` into `Degraded`. An Application that stays Degraded SHALL NOT send again. After it leaves Degraded and enters it again, a new message SHALL be sent.

#### Scenario: Becomes Degraded
- **WHEN** `argocd/grafana` changes health from `Healthy` to `Degraded` at revision `3f9c1ab`
- **THEN** the chat receives one degraded message for `grafana` in `argocd` with revision `3f9c1ab`

#### Scenario: Stays Degraded
- **WHEN** `argocd/grafana` gets an unrelated status update while still `Degraded`
- **THEN** no message is sent

#### Scenario: Leaves and returns to Degraded
- **WHEN** `argocd/grafana` goes `Degraded`, then `Healthy`, then `Degraded` again
- **THEN** two degraded messages have been sent in total

#### Scenario: Recovery sends nothing
- **WHEN** `argocd/grafana` changes health from `Degraded` to `Healthy`
- **THEN** no message is sent

### Requirement: Revision line from the sync fallback chain
The revision SHALL be the first non-empty of: `status.operationState.syncResult.revision`, the last element of `status.operationState.syncResult.revisions`, `status.sync.revision`, and the last element of `status.sync.revisions`. A 40-character hex value SHALL be shortened to 7 characters; any other value SHALL be shown as is. When all four are empty, the revision line SHALL be omitted.

#### Scenario: Multi-source Application
- **WHEN** `argocd/media-stack` has empty `revision` strings and `status.sync.revisions` `["5.3.0","904c40b82f463f8c749e2914f28bf19e3a15afc3","904c40b82f463f8c749e2914f28bf19e3a15afc3"]`
- **THEN** the message shows revision `904c40b`

#### Scenario: Chart version
- **WHEN** `status.sync.revisions` is `["5.3.0"]` and the other revision fields are empty
- **THEN** the message shows revision `5.3.0`

#### Scenario: Single-source sha
- **WHEN** `status.operationState.syncResult.revision` is `3f9c1ab` and `status.sync.revision` is empty
- **THEN** the message shows revision `3f9c1ab`

#### Scenario: All revisions empty
- **WHEN** every revision field of `argocd/media-stack` is empty
- **THEN** the message has no revision line
- **AND** the message still names `media-stack` and `argocd`

### Requirement: Application messages come from the catalog
The texts SHALL come from the catalog keys `application.sync_failed`, `application.degraded` and `application.revision_line`. A `messages:` override SHALL replace one of them, and a placeholder the code does not supply SHALL fail config loading, naming the key.

#### Scenario: Unknown placeholder rejected
- **WHEN** the config sets `application.degraded` to a text containing `{cluster}`
- **THEN** config loading fails with an error that names `application.degraded`

### Requirement: Application watch shares the watch loop
The Application watch SHALL use the reconnect, `410 Gone` relist, backoff and failure isolation rules of the Deployment watch, with the `deployment_watch.reconnect_backoff` values, or their defaults when `deployment_watch` is absent. A failed watch or Telegram send SHALL be logged and SHALL NOT stop the bot.

#### Scenario: Expired resource version
- **WHEN** the Application watch returns `410 Gone` for resourceVersion `55210`
- **THEN** the system relists the Applications, sends no message for Applications whose state did not change, and sends once for any known Application that entered a new sync failure or `Degraded` state during the gap

#### Scenario: Telegram send fails
- **WHEN** Telegram rejects the degraded message for `grafana`
- **THEN** the error is logged with the Application name and namespace
- **AND** the watch continues
