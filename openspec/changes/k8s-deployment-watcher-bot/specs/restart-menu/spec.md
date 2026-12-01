# Spec Delta

## Purpose

Lets an allowed chat pick a Kubernetes Deployment from a paginated Telegram menu, confirm the restart, and get the same readiness report as the static restart commands. Every tap is checked against the live list of allowlisted Deployments, so a stale or forged button cannot restart the wrong workload.

## ADDED Requirements

### Requirement: Menu lists allowlisted Deployments
The menu command, `deployment_menu.command` (default `restart`), SHALL reply with a page of Deployments from `kubernetes.allowed_namespaces`, sorted by namespace and then name, with `deployment_menu.page_size` entries per page (default `8`). Each entry SHALL be one inline button labelled `<namespace>/<name>`, followed by a navigation row with previous and next buttons when they exist. Listing SHALL be done at the time of the request.

#### Scenario: First page
- **WHEN** allowed chat `123456789` sends `/restart` and `page_size` is `8` and 39 Deployments exist in the allowlisted namespaces
- **THEN** the chat receives a message with 8 Deployment buttons and a next button only

#### Scenario: Last page
- **WHEN** chat `123456789` taps next on page 4 of 5
- **THEN** the message is edited to page 5 with 7 Deployment buttons and a previous button only

#### Scenario: Non-allowlisted namespace hidden
- **WHEN** `monitoring/grafana` exists but `monitoring` is not in `kubernetes.allowed_namespaces`
- **THEN** `grafana` does not appear in any page

#### Scenario: Empty list
- **WHEN** chat `123456789` sends `/restart` and no Deployment exists in the allowlisted namespaces
- **THEN** the chat receives the `menu.empty` text and no keyboard

### Requirement: Confirmation before restart
Tapping a Deployment button SHALL edit the message to a confirmation with Yes and Cancel buttons that name the Deployment and its namespace. No restart SHALL happen before Yes.

#### Scenario: Select and confirm
- **WHEN** chat `123456789` taps `infrastructure/github-runner`
- **THEN** the message is edited to ask for confirmation of `infrastructure/github-runner` with Yes and Cancel buttons
- **AND** no restart request is sent to the API server

#### Scenario: Cancel
- **WHEN** chat `123456789` taps Cancel on that confirmation
- **THEN** the message is edited to the `menu.cancelled` text with no buttons
- **AND** no restart request is sent

### Requirement: Confirmed restart reuses the restart path
Tapping Yes SHALL call the same restart and readiness code path as the static restart commands: `RestartDeployment` for the selected namespace and name, then the `WaitForRollout` wait in the background with `restart_ready` timeout and poll interval. The chat SHALL receive the same `bot.restart_triggered`, `bot.restart_ready` and `bot.restart_timeout` texts.

#### Scenario: Restart confirmed
- **WHEN** chat `123456789` taps Yes on the confirmation for `infrastructure/github-runner`
- **THEN** `RestartDeployment` is called for namespace `infrastructure` and name `github-runner`
- **AND** the chat receives `🔄 Deployment *github-runner* restart triggered. Waiting for it to come back online...`

#### Scenario: Restart API error
- **WHEN** the API server answers the restart with 403
- **THEN** the chat receives `❌ Failed to restart the deployment. Check the hub logs or try again later.`
- **AND** no readiness wait starts

### Requirement: Callback data is validated against the live list
Callback data SHALL contain only a prefix, a page number, a list index or a short pending id, and SHALL be at most 64 bytes. A Deployment name SHALL NOT be taken from callback data. A selection index outside the live list SHALL be answered with the `menu.expired` text and SHALL cause no action. The selection SHALL resolve to the Deployment at that index in the live list at the time of the tap, and the confirmation SHALL name the resolved Deployment.

#### Scenario: Index out of range
- **WHEN** a callback `s|57` arrives and the live list has 39 Deployments
- **THEN** the callback is answered with the `menu.expired` text
- **AND** no message is edited and no restart is sent

#### Scenario: Forged name ignored
- **WHEN** a callback carries the text `s|kube-system/coredns` in its data
- **THEN** the callback is rejected as an unknown action and no Deployment is selected from its text

#### Scenario: Data length
- **WHEN** the menu is built for 39 Deployments with 2 pages
- **THEN** every callback data value is at most 64 bytes

### Requirement: Pending confirmations are single-use and expire
Each selection SHALL create a pending entry with a short id, bound to the chat that made the selection and to the Deployment it resolved to. A pending entry SHALL be removed when Yes or Cancel uses it and SHALL expire after `deployment_menu.confirm_timeout` (default `2m`). Using an expired, removed or unknown id SHALL be answered with `menu.expired` and SHALL cause no action.

#### Scenario: Yes after expiry
- **WHEN** chat `123456789` taps Yes 3 minutes after selecting `infrastructure/github-runner` with `confirm_timeout` `2m`
- **THEN** the callback is answered with the `menu.expired` text
- **AND** no restart is sent

#### Scenario: Yes twice
- **WHEN** chat `123456789` taps Yes and then taps the same Yes button again
- **THEN** the restart is sent once
- **AND** the second tap is answered with the `menu.expired` text

#### Scenario: Confirmation from another chat
- **WHEN** chat `555000111` sends the Yes callback for an entry created by chat `123456789`
- **THEN** no restart is sent and chat `555000111` receives the `menu.unauthorized` text

### Requirement: Per-command authorization
Every menu callback SHALL check that the callback's chat ID is in `deployment_menu.allowed_chat_ids`. A chat that is not allowed SHALL cause no action, SHALL receive the `menu.unauthorized` text, and SHALL produce a warning log with the chat ID. An empty `allowed_chat_ids` SHALL deny every chat.

#### Scenario: Unauthorized page tap
- **WHEN** chat `555000111` taps next on a menu that `deployment_menu.allowed_chat_ids` does not include
- **THEN** the chat receives `🚫 You are not authorized to run this command.` and the menu is not edited

### Requirement: Menu texts from the catalog
Every menu text SHALL come from the message catalog keys `menu.title`, `menu.confirm`, `menu.cancelled`, `menu.empty`, `menu.expired`, `menu.unauthorized`, `menu.failed` and `menu.page`. A `messages:` override SHALL replace one of them, and a template with a placeholder the code does not supply SHALL fail config loading naming the key.

#### Scenario: Page indicator
- **WHEN** the first page of 5 is shown
- **THEN** the message includes the text from `menu.page` with page 1 of 5

### Requirement: Menu configuration with defaults and validation
`deployment_menu` SHALL accept `command` (default `restart`), `description`, `allowed_chat_ids`, `page_size` (default `8`) and `confirm_timeout` (default `2m`). `page_size` MUST be at least 1 and at most 10 so that a page with navigation fits Telegram limits. `confirm_timeout` MUST be positive. The command name MUST match the existing Telegram command format and MUST NOT duplicate another command. Each failure SHALL fail config loading naming the key.

#### Scenario: Page size zero rejected
- **WHEN** the config sets `deployment_menu.page_size: 0`
- **THEN** config loading fails with an error that names `deployment_menu.page_size`

#### Scenario: Duplicate command name rejected
- **WHEN** the config sets `deployment_menu.command: "restart_runner"` and a restart entry already uses that command
- **THEN** config loading fails with an error that names `deployment_menu.command`

#### Scenario: Custom command name
- **WHEN** the config sets `deployment_menu.command: "pick_restart"` and `page_size: 5`
- **THEN** `/pick_restart` shows pages of 5 Deployments and `/restart` is not registered by the menu

### Requirement: Menu failures never stop the bot
A failed Telegram edit or answer, or a Kubernetes list error, SHALL be logged and reported to the chat with its failure text where one exists, and SHALL NOT stop the bot's update loop. An edit that Telegram rejects because the message is unchanged SHALL be logged at debug level and ignored.

#### Scenario: List fails
- **WHEN** the API server returns 500 for the list of Deployments during a page tap
- **THEN** the error is logged and the callback is answered with the `menu.failed` text
- **AND** the next update is still handled
