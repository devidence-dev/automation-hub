# Spec Delta

## Purpose

Phase 2, applied after phase 1. Watches ArgoCD Application resources and tells the operator in Telegram when a sync fails or an Application becomes Degraded, using the same watch loop as the Deployment watch. It is not part of the phase 1 apply.

## ADDED Requirements

### Requirement: Application scope
The system SHALL watch ArgoCD Applications (`argoproj.io/v1alpha1`) only in `application_watch.namespace`, which defaults to `argocd`. A missing `application_watch.telegram_chat_id` SHALL fail config loading naming that key. When `application_watch` is absent, no Application watch request SHALL be made.

#### Scenario: Default namespace
- **WHEN** `application_watch` sets only `telegram_chat_id` `123456789`
- **THEN** the watch request is sent to namespace `argocd`

#### Scenario: Absent section
- **WHEN** the config has no `application_watch` section
- **THEN** no Application watch request is sent to the API server

### Requirement: Application startup seeds state silently
The first list of Applications SHALL only record each Application's sync phase, health status and revision. It SHALL NOT send any message, including for Applications that are Degraded or whose last sync failed.

#### Scenario: Degraded Application at startup
- **WHEN** the bot starts while `argocd/grafana` has health `Degraded`
- **THEN** no message is sent for `grafana`

### Requirement: Sync failure notification
The system SHALL send one "sync failed" message when an Application's `status.operationState.phase` becomes `Failed` or `Error`. The message SHALL name the Application, its namespace and the revision. A sync failure SHALL be sent at most once per Application and revision.

#### Scenario: Sync fails
- **WHEN** `argocd/grafana` reports `status.operationState.phase` `Failed` for revision `3f9c1ab`
- **THEN** the chat receives one sync failed message for `grafana` in `argocd` with revision `3f9c1ab`

#### Scenario: Repeated failed event
- **WHEN** a further event for `argocd/grafana` at revision `3f9c1ab` still reports phase `Failed`
- **THEN** no new message is sent

### Requirement: Degraded health notification
The system SHALL send one "degraded" message when an Application's `status.health.status` changes to `Degraded`. The message SHALL name the Application, its namespace and the revision. It SHALL NOT be sent again while the Application stays Degraded at the same revision.

#### Scenario: Becomes Degraded
- **WHEN** `argocd/grafana` changes health from `Healthy` to `Degraded` at revision `3f9c1ab`
- **THEN** the chat receives one degraded message for `grafana` in `argocd` with revision `3f9c1ab`

#### Scenario: Stays Degraded
- **WHEN** `argocd/grafana` gets an unrelated status update while still `Degraded` at revision `3f9c1ab`
- **THEN** no message is sent

### Requirement: Revision never rendered empty
The revision SHALL be `status.operationState.syncResult.revision`, falling back to `status.sync.revision`. When both are empty, the revision line SHALL be omitted from the message. An Application with multiple sources, whose top-level revision is empty, SHALL NOT produce a message with an empty revision.

#### Scenario: Revision from sync result
- **WHEN** `status.operationState.syncResult.revision` is `3f9c1ab` and `status.sync.revision` is empty
- **THEN** the message shows revision `3f9c1ab`

#### Scenario: Both revisions empty
- **WHEN** a multi-source Application `argocd/media-stack` has empty `syncResult.revision` and empty `status.sync.revision`
- **THEN** the message has no revision line
- **AND** the message still names `media-stack` and `argocd`

### Requirement: Application messages come from the catalog
The texts SHALL come from the message catalog keys `application.sync_failed` and `application.degraded`. A `messages:` override SHALL replace one of them, and a placeholder the code does not supply SHALL fail config loading, naming the key.

#### Scenario: Unknown placeholder rejected
- **WHEN** the config sets `application.degraded` to a text containing `{cluster}`
- **THEN** config loading fails with an error that names `application.degraded`

### Requirement: Application watch shares the watch loop
The Application watch SHALL use the reconnect, `410 Gone` relist, backoff and failure isolation rules of the Deployment watch, with the same `deployment_watch.reconnect_backoff` values. A failed watch or Telegram send SHALL be logged and SHALL NOT stop the bot.

#### Scenario: Expired resource version
- **WHEN** the Application watch returns `410 Gone` for resourceVersion `55210`
- **THEN** the system relists the Applications and sends no message for Applications whose state did not change

#### Scenario: Telegram send fails
- **WHEN** Telegram rejects the degraded message for `grafana`
- **THEN** the error is logged with the Application name and namespace
- **AND** the watch continues
