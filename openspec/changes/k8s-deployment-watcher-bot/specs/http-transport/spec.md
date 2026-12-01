# Spec Delta

## MODIFIED Requirements

### Requirement: Bounded response bodies
The GitHub and Kubernetes clients SHALL read at most `github.http.max_response_bytes` and `kubernetes.http.max_response_bytes` bytes of any response body, including error bodies and successful JSON bodies. Both default to 1048576 (1 MiB). Config loading MUST fail on a value of zero or less. A Kubernetes watch stream is the only exception: it is read event by event, and each single event line SHALL be capped at `kubernetes.http.max_response_bytes`.

#### Scenario: GitHub dispatch answers 200 with an oversized body
- **WHEN** `github.http.max_response_bytes` is 1024 and GitHub answers 200 with a 2000-byte body
- **THEN** the body is cut at 1024 bytes, the decode fails, the warning is logged, and the dispatch counts as successful with an empty run URL

#### Scenario: Kubernetes CronJob response too large
- **WHEN** `kubernetes.http.max_response_bytes` is 1024 and the CronJob GET answers with a 4096-byte body
- **THEN** `CreateJobFromCronJob` returns an error wrapping `decode response` and no Job is created

#### Scenario: Watch event line too large
- **WHEN** `kubernetes.http.max_response_bytes` is 1024 and a Deployment watch event line is 4096 bytes
- **THEN** the watch stream ends with an error wrapping `event too large`
- **AND** the watcher relists and resumes as in the reconnect requirement

## ADDED Requirements

### Requirement: Long-lived watch timeouts
A Kubernetes watch stream SHALL use an HTTP client without an overall request timeout, so that a watch is not cut by `kubernetes.http.timeout`. The watch SHALL NOT send a client-chosen `timeoutSeconds`, so the API server decides when to close it. The client SHALL reconnect when the server closes the stream. Other Kubernetes requests SHALL keep `kubernetes.http.timeout`.

#### Scenario: Watch outlives the request timeout
- **WHEN** `kubernetes.http.timeout` is `15s` and the watch stream stays open for 5 minutes with events
- **THEN** the stream is not closed by the client timeout

#### Scenario: Server closes the watch
- **WHEN** the API server closes the watch stream after resourceVersion `104300`
- **THEN** the client reconnects from the last `resourceVersion` without sending a message

### Requirement: Telegram inline keyboard entry points
The Telegram client SHALL offer send, edit and answer entry points for inline keyboards with callback buttons, in addition to URL buttons. Each entry point SHALL parse the chat ID as a base-10 int64 as the other send entry points do, SHALL send through the retrying sender, and a nil or uninitialized client SHALL return nil without any request. A callback button whose data is longer than 64 bytes SHALL be rejected with an error before any request.

#### Scenario: Callback data too long
- **WHEN** a callback button with 65 bytes of data is sent
- **THEN** the call returns an error and the fake Telegram server receives no request

#### Scenario: Edit with keyboard
- **WHEN** an edit is sent for message 42 in chat `123456789` with a keyboard of two buttons
- **THEN** the fake Telegram server receives one `editMessageText` request with those two callback buttons

#### Scenario: Answer retried on rate limit
- **WHEN** Telegram answers the callback answer with 429 and `retry_after` 1
- **THEN** the retrying sender waits 1 second and sends it again
