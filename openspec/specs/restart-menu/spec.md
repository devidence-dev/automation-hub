# restart-menu Specification

## Purpose
Lets an allowed chat pick a Kubernetes Deployment from a Telegram menu (first a namespace, then one of its Deployments), confirm the restart, and get the restart outcome. When the watcher covers the Deployment, the outcome is the one message the watcher sends. Every tap is checked against the live list of allowlisted Deployments, so a stale or forged button cannot restart the wrong workload.

## Requirements

### Requirement: Menu shows a namespace picker
The menu command, `deployment_menu.command`, SHALL reply with a namespace picker: one inline button per namespace in `kubernetes.allowed_namespaces` that has at least one Deployment, labelled by `menu.namespace_button`, sorted by namespace, `deployment_menu.columns` per row. The picker SHALL be paginated by `deployment_menu.page_size` with previous and next buttons, and its last row SHALL hold Cancel.

#### Scenario: Picker with counts in two columns
- **WHEN** allowed chat `123456789` sends `/restart`, `columns` is `2`, `internal-apps` has 3 Deployments, `infrastructure` has 1, `media` has none, and all three are in `kubernetes.allowed_namespaces`
- **THEN** the chat receives one row with `internal-apps (3)` and `infrastructure (1)`, a Cancel row, and no `media` button

#### Scenario: Non-allowlisted namespace hidden
- **WHEN** `monitoring/grafana` exists but `monitoring` is not in `kubernetes.allowed_namespaces`
- **THEN** `monitoring` does not appear in the picker and `grafana` does not appear in any menu

#### Scenario: Empty list
- **WHEN** chat `123456789` sends `/restart` and no Deployment exists in the allowlisted namespaces
- **THEN** the chat receives the `menu.empty` text and no keyboard

### Requirement: Namespace view lists its Deployments by bare name
Tapping a namespace button SHALL edit the message to the `menu.deployments` text for that namespace, followed by one button per Deployment in that namespace, labelled with the bare Deployment name (no namespace prefix), sorted by name, `deployment_menu.columns` per row, with `deployment_menu.page_size` buttons per page and previous and next buttons when they exist. The last row SHALL hold Back (returns to the picker) and Cancel.

#### Scenario: Bare names in two columns
- **WHEN** chat `123456789` taps the `internal-apps` button and `internal-apps` has `automation-hub`, `dependency-report` and `it-tools`
- **THEN** the message lists `automation-hub` and `dependency-report` in one row, `it-tools` in the next row, then a row with Back and Cancel
- **AND** no button label contains a `/`

#### Scenario: Paging
- **WHEN** `internal-apps` has 45 Deployments and `page_size` is `20`, and chat `123456789` taps next on page 2
- **THEN** the message shows page 3 with 5 Deployment buttons and a previous button only

#### Scenario: Back to the picker
- **WHEN** chat `123456789` taps Back in the `internal-apps` view
- **THEN** the message is edited to the namespace picker, page 1

### Requirement: Confirmation before restart
Tapping a Deployment button SHALL edit the message to a confirmation with Yes and Cancel buttons that name the Deployment and its namespace. No restart SHALL happen before Yes.

#### Scenario: Select and confirm
- **WHEN** chat `123456789` taps `it-tools` in the `infrastructure` namespace view
- **THEN** the message is edited to ask `⚠️ Restart infrastructure/it-tools?` with Yes and Cancel buttons
- **AND** no restart request is sent to the API server

#### Scenario: Cancel
- **WHEN** chat `123456789` taps Cancel on that confirmation
- **THEN** the message is edited to the `menu.cancelled` text with no buttons
- **AND** no restart request is sent

### Requirement: Confirmed restart reuses the restart path
Tapping Yes SHALL call the same restart code path as the fixed restart commands, with the menu command name (`deployment_menu.command`) and the sender's label as the origin. The restart SHALL follow the rules of the `restart-commands` capability: in a watched namespace the confirmation message is edited to the `restart.requested` acknowledgement and the watcher sends the one result message; otherwise the bot sends its own result as the fixed commands do.

#### Scenario: Restart confirmed in a watched namespace
- **WHEN** chat `123456789` taps Yes on the confirmation for `infrastructure/it-tools` sent by `@px1`, and `deployment_watch` is configured with `infrastructure` in the allowlist
- **THEN** a PATCH is sent with the restart annotations and origin `Telegram /restart by @px1`
- **AND** the confirmation message is edited to `🔄 Restart requested · infrastructure/it-tools`
- **AND** no readiness wait starts in the bot

#### Scenario: Restart confirmed without a watcher
- **WHEN** chat `123456789` taps Yes on the confirmation for `infrastructure/it-tools` and `deployment_watch` is not configured
- **THEN** the chat receives `🔄 Deployment *it-tools* restart triggered. Waiting for it to come back online...`
- **AND** the chat later receives the `bot.restart_ready` text when the rollout is ready

#### Scenario: Restart API error
- **WHEN** the API server answers the restart with 403
- **THEN** the chat receives the `bot.restart_failed` text
- **AND** no readiness wait starts

### Requirement: Callback data is validated against the live list
Callback data SHALL contain only a prefix, small integers or a short pending id, and SHALL be at most 64 bytes. The prefixes are `p|<page>`, `g|<n>|<page>`, `s|<n>|<i>`, `b|`, `c|`, `y|<id>` and `n|<id>`. A name SHALL NOT be taken from callback data. Each index or page SHALL resolve against the live list at the tap; one outside it SHALL be answered with `menu.expired` and cause no action.

#### Scenario: Index out of range
- **WHEN** a callback `s|0|57` arrives and namespace 0 has 39 Deployments
- **THEN** the callback is answered with the `menu.expired` text
- **AND** no message is edited and no restart is sent

#### Scenario: Namespace index out of range
- **WHEN** a callback `g|9|1` arrives and the live picker has 2 namespaces
- **THEN** the callback is answered with the `menu.expired` text and no message is edited

#### Scenario: Forged name ignored
- **WHEN** a callback carries the text `s|kube-system/coredns` in its data
- **THEN** the callback is rejected as an unknown action and no Deployment is selected from its text

#### Scenario: Data length
- **WHEN** the menu is built for 200 Deployments in 3 namespaces with `page_size` 40
- **THEN** every callback data value is at most 64 bytes

### Requirement: Pending confirmations are single-use and expire
Each selection SHALL create a pending entry with a short id, bound to the chat that made the selection and to the Deployment it resolved to. A pending entry SHALL be removed when Yes or Cancel uses it and SHALL expire after `deployment_menu.confirm_timeout` (default `2m`). Using an expired, removed or unknown id SHALL be answered with `menu.expired` and SHALL cause no action.

#### Scenario: Yes after expiry
- **WHEN** chat `123456789` taps Yes 3 minutes after selecting `infrastructure/it-tools` with `confirm_timeout` `2m`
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

### Requirement: Button layout stays within Telegram limits
Every keyboard the menu sends SHALL have at most 100 buttons in total, at most 8 buttons per row, and callback data of at most 64 bytes. With `columns` at most 3 and `page_size` at most 40, a list page SHALL hold at most `page_size` Deployment buttons, at most 2 navigation buttons and the Back and Cancel buttons, so the total stays below 100 for any namespace or Deployment count.

#### Scenario: Limits over the config range
- **WHEN** the menu is built for every `columns` from 1 to 3 and every `page_size` from 1 to 40, with 0, 1, 45 and 200 items
- **THEN** every keyboard sent has at most 100 buttons, at most 8 per row and callback data of at most 64 bytes

### Requirement: Menu texts from the catalog
Every menu text and button label SHALL come from the message catalog keys `menu.title`, `menu.deployments`, `menu.namespace_button`, `menu.confirm`, `menu.cancelled`, `menu.empty`, `menu.expired`, `menu.unauthorized`, `menu.failed`, `menu.page`, `menu.button_prev`, `menu.button_next`, `menu.button_yes`, `menu.button_cancel` and `menu.button_back`. A `messages:` override SHALL replace one of them, and a template with a placeholder the code does not supply SHALL fail config loading naming the key.

#### Scenario: Page indicator
- **WHEN** the first page of 3 is shown in the `internal-apps` view
- **THEN** the message includes the text from `menu.page` with page 1 of 3

#### Scenario: Namespace button label
- **WHEN** the picker lists `internal-apps` with 3 Deployments
- **THEN** its label is the `menu.namespace_button` text with `{namespace}` `internal-apps` and `{count}` `3`, which reads `internal-apps (3)`

### Requirement: Menu configuration with defaults and validation
`deployment_menu` SHALL accept `command` (default `restart`), `description`, `allowed_chat_ids`, `columns` (default `2`, range 1 to 3), `page_size` (default `20`, range 1 to 40) and `confirm_timeout` (default `2m`, positive). The command name MUST match the Telegram command format and MUST NOT duplicate another command. Each failure SHALL fail config loading naming the key.

#### Scenario: Page size zero rejected
- **WHEN** the config sets `deployment_menu.page_size: 0`
- **THEN** config loading fails with an error that names `deployment_menu.page_size`

#### Scenario: Page size forty-one rejected
- **WHEN** the config sets `deployment_menu.page_size: 41`
- **THEN** config loading fails with an error that names `deployment_menu.page_size`

#### Scenario: Columns out of range rejected
- **WHEN** the config sets `deployment_menu.columns: 4`
- **THEN** config loading fails with an error that names `deployment_menu.columns`

#### Scenario: Defaults
- **WHEN** the config sets no `columns` and no `page_size`
- **THEN** the picker and the namespace views use 2 columns and 20 buttons per page

#### Scenario: Duplicate command name rejected
- **WHEN** the config sets `deployment_menu.command: "restart_runner"` and a restart entry already uses that command
- **THEN** config loading fails with an error that names `deployment_menu.command`

#### Scenario: Custom command name
- **WHEN** the config sets `deployment_menu.command: "pick_restart"` and `page_size: 5`
- **THEN** `/pick_restart` shows the namespace picker and namespace views with pages of 5 buttons, and `/restart` is not registered by the menu

### Requirement: Menu failures never stop the bot
A failed Telegram edit or answer, or a Kubernetes list error, SHALL be logged and reported to the chat with its failure text where one exists, and SHALL NOT stop the bot's update loop. An edit that Telegram rejects because the message is unchanged SHALL be logged at debug level and ignored.

#### Scenario: List fails
- **WHEN** the API server returns 500 for the list of Deployments during a namespace tap
- **THEN** the error is logged and the callback is answered with the `menu.failed` text
- **AND** the next update is still handled

#### Scenario: Acknowledgement edit fails
- **WHEN** Telegram rejects the edit of the confirmation to `restart.requested`
- **THEN** the error is logged, the restart is not repeated, and the next update is still handled
