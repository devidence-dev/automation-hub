# Spec Delta

## MODIFIED Requirements

### Requirement: Command routing by name
The system SHALL resolve each Telegram command to exactly one configured entry, whose type (workflow, restart, job or deployment menu) decides how it runs. A command that matches no entry SHALL get the bot text `bot.unknown_command` (default `❓ Unknown command.`) and nothing SHALL run.

#### Scenario: Unknown command
- **WHEN** an allowed chat sends `/deploy_everything`, which no entry defines
- **THEN** the chat receives `❓ Unknown command.`
- **AND** no workflow is dispatched, no deployment is restarted and no Job is created

#### Scenario: Known commands reach their own type
- **WHEN** the config defines `run_cleanup` (workflow), `restart_runner` (restart), `run_dependency_report` (job) and the deployment menu command `restart`
- **THEN** `/run_cleanup` dispatches the workflow, `/restart_runner` restarts the deployment, `/run_dependency_report` creates a Job and `/restart` opens the Deployment menu, each through its own executor

### Requirement: Single publication of Telegram commands
At startup the system SHALL publish every configured workflow, restart and job command, and the deployment menu command when configured, to Telegram in one `setMyCommands` call, in config order: workflows, then restarts, then jobs, then the deployment menu. If Telegram rejects the call, the process MUST exit with an error before it starts the bot.

#### Scenario: Three command types published together
- **WHEN** the config defines `run_cleanup` (workflow), `restart_runner` (restart) and `run_dependency_report` (job)
- **THEN** one `setMyCommands` call publishes those three commands in that order

#### Scenario: Menu command published last
- **WHEN** the config defines `run_cleanup` (workflow), `restart_runner` (restart) and `deployment_menu.command: "restart"`
- **THEN** one `setMyCommands` call publishes `run_cleanup`, `restart_runner` and `restart` in that order

#### Scenario: Telegram rejects the menu
- **WHEN** `setMyCommands` returns an error at startup
- **THEN** the process exits with an error and does not start polling

## ADDED Requirements

### Requirement: Callback queries are routed to their owner
The bot SHALL handle Telegram callback queries in the same update loop as commands. A callback query SHALL be routed to the deployment menu, which owns callback data with the menu prefixes. A callback query with an unknown prefix SHALL be answered with `bot.unknown_command` and SHALL cause no action. Every callback query SHALL be answered once so that Telegram stops its loading indicator.

#### Scenario: Menu callback routed
- **WHEN** chat `123456789` taps a button with callback data `p|2` from the deployment menu
- **THEN** the menu handles it and the callback is answered

#### Scenario: Unknown callback prefix
- **WHEN** a callback arrives with data `x|1`
- **THEN** the callback is answered with `❓ Unknown command.` and no message is edited

#### Scenario: Command handling continues
- **WHEN** a callback query fails to answer because Telegram returns an error
- **THEN** the error is logged and the next update, `/restart_runner`, is still handled
