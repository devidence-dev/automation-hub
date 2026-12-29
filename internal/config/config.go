package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // zone database: the image may have no /usr/share/zoneinfo

	"github.com/spf13/viper"

	"automation-hub/internal/httpx"
	"automation-hub/internal/messages"
	"automation-hub/internal/services/scheduler"
)

var (
	telegramCommandPattern      = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	kubeAnnotationPrefixPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	kubeAnnotationNamePattern   = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)
)

// Config keys that more than one place uses: the defaults, the validation and the duration table.
const (
	keyServerReadTimeout                 = "server.read_timeout"
	keyServerWriteTimeout                = "server.write_timeout"
	keyServerShutdownTimeout             = "server.shutdown_timeout"
	keyEmailTimeout                      = "email.timeout"
	keyTelegramPollTimeout               = "telegram.http.poll_timeout"
	keyTelegramResponseHeaderTimeout     = "telegram.http.response_header_timeout"
	keyTelegramExpectContinueTimeout     = "telegram.http.expect_continue_timeout"
	keyTelegramRetryBackoff              = "telegram.http.retry_backoff"
	keyTelegramMaxRetryAfter             = "telegram.http.max_retry_after"
	keyKubernetesRestartOriginAnnotation = "kubernetes.restart_origin_annotation"
	keyDeploymentWatchDebounce           = "deployment_watch.debounce"
	keyDeploymentWatchRolloutTimeout     = "deployment_watch.rollout_timeout"
	keyDeploymentWatchPollInterval       = "deployment_watch.poll_interval"
	keyDeploymentWatchBackoffMin         = "deployment_watch.reconnect_backoff.min"
	keyDeploymentWatchBackoffMax         = "deployment_watch.reconnect_backoff.max"
	keyDeploymentWatchGroupWindow        = "deployment_watch.group_window"
	keyDeploymentMenuConfirmTimeout      = "deployment_menu.confirm_timeout"
	keyApplicationWatchNamespace         = "application_watch.namespace"
	keyApplicationWatchTelegramChatID    = "application_watch.telegram_chat_id"
)

// Defaults for the values the config may leave out. They keep today's behavior.
const (
	defaultTimezone     = "America/Guayaquil"
	defaultReportPath   = "/webhook/dependency-report"
	defaultTokenHeader  = "X-Report-Token"
	defaultMaxBodyBytes = 10 << 20 // 10 MiB
	defaultDocumentName = "dependency-report-{date}.html"
	defaultExportName   = "dependency-updates-{date}.yaml"
	defaultDateLayout   = "2006-01-02"
)

// Defaults of the email and webhook processing settings. Each applies when its key is absent or zero.
const (
	DefaultPollingInterval     = 60 * time.Second
	DefaultEmailTimeout        = 30 * time.Second
	DefaultNotFoundText        = "Not found"
	DefaultLogPreviewLength    = 200
	DefaultWebhookMaxBodyBytes = 1 << 20           // 1 MiB
	DefaultWebhookTokenHeader  = "X-Webhook-Token" //nolint:gosec // G101 false positive: HTTP header name, not a credential
)

// Extractor values of a service: the regex strategy and the marker strategy.
const (
	ExtractorPattern = "pattern"
	ExtractorMarker  = "marker"
)

// Defaults of the bot settings. The handlers fall back to them too, so a zero value never reaches a command.
const (
	DefaultGitHubWebURL        = "https://github.com"
	DefaultRestartTimeout      = 3 * time.Minute
	DefaultRestartPollInterval = 5 * time.Second
)

// Defaults of the deployment menu layout. Exported so handlers fall back to the same values as config.
const (
	DefaultDeploymentMenuColumns  = 2
	DefaultDeploymentMenuPageSize = 20
)

// Defaults of the watch reconnect backoff. Exported so watchers that share the backoff
// fall back to the same values when deployment_watch is absent.
const (
	DefaultWatchBackoffMin = time.Second
	DefaultWatchBackoffMax = time.Minute
)

// Defaults and bounds of deployment_watch, deployment_menu and application_watch.
// They apply only when their section is present.
const (
	defaultRestartOriginAnnotation       = "automation-hub.devidence.dev/restart-origin"
	maxKubeAnnotationPrefixLen           = 253
	maxKubeAnnotationNameLen             = 63
	maxKubeDNSLabelLen                   = 63
	defaultDeploymentWatchDebounce       = 10 * time.Second
	defaultDeploymentWatchRolloutTimeout = 10 * time.Minute
	defaultDeploymentWatchPollInterval   = 15 * time.Second
	defaultDeploymentWatchBackoffMin     = DefaultWatchBackoffMin
	defaultDeploymentWatchBackoffMax     = DefaultWatchBackoffMax
	defaultDeploymentWatchGroupWindow    = 5 * time.Minute
	defaultDeploymentMenuCommand         = "restart"
	defaultDeploymentMenuColumns         = DefaultDeploymentMenuColumns
	minDeploymentMenuColumns             = 1
	maxDeploymentMenuColumns             = 3
	defaultDeploymentMenuPageSize        = DefaultDeploymentMenuPageSize
	minDeploymentMenuPageSize            = 1
	maxDeploymentMenuPageSize            = 40
	defaultDeploymentMenuConfirmTimeout  = 2 * time.Minute
	defaultApplicationWatchNamespace     = "argocd"
)

// Defaults of the HTTP settings. Each equals the value the code used before the settings were configurable.
const (
	defaultServerReadTimeout          = 15 * time.Second
	defaultServerWriteTimeout         = 15 * time.Second
	defaultServerShutdownTimeout      = 30 * time.Second
	defaultGitHubAPIURL               = "https://api.github.com"
	defaultGitHubTimeout              = 30 * time.Second
	defaultGitHubDialTimeout          = 30 * time.Second
	defaultKubernetesTimeout          = 15 * time.Second
	defaultKubernetesMaxResponseBytes = int64(16 << 20)  // 16 MiB; cluster-wide Deployment lists exceed 1 MiB
	defaultDialTimeout                = 10 * time.Second // Telegram and Kubernetes
	defaultTLSHandshakeTimeout        = 10 * time.Second
	defaultKeepAlive                  = 30 * time.Second
	defaultMaxIdleConns               = 100
	defaultIdleConnTimeout            = 90 * time.Second
	defaultTelegramPollTimeout        = 30 * time.Second
	// The Telegram request and header timeouts are poll_timeout plus these margins, when their keys are absent.
	defaultTelegramTimeoutMargin = 10 * time.Second
	defaultTelegramHeaderMargin  = 5 * time.Second
	defaultExpectContinueTimeout = time.Second
	defaultMaxAttempts           = 3
	defaultRetryBackoff          = time.Second
	defaultMaxRetryAfter         = 30 * time.Second
)

type Config struct {
	// Timezone is the zone of every schedule and of the dependency report's dates.
	Timezone    string                  `mapstructure:"timezone"`
	Server      ServerConfig            `mapstructure:"server"`
	Email       EmailConfig             `mapstructure:"email"`
	Telegram    TelegramConfig          `mapstructure:"telegram"`
	WorkflowBot WorkflowBotConfig       `mapstructure:"workflow_bot"`
	GitHub      GitHubConfig            `mapstructure:"github"`
	Kubernetes  KubernetesConfig        `mapstructure:"kubernetes"`
	Workflows   []WorkflowCommandConfig `mapstructure:"workflows"`
	Restarts    []RestartCommandConfig  `mapstructure:"restarts"`
	Jobs        []JobCommandConfig      `mapstructure:"jobs"`
	// RestartReady bounds the wait for a restarted Deployment to report ready, for every restart command.
	RestartReady RestartReadyConfig `mapstructure:"restart_ready"`
	// DependencyReport is nil when the section is absent, which disables its webhook.
	DependencyReport *DependencyReportConfig `mapstructure:"dependency_report"`
	// EmailRoutingSync is nil when the section is absent, which disables the sync task.
	EmailRoutingSync *EmailRoutingSyncConfig `mapstructure:"email_routing_sync"`
	// DeploymentWatch is nil when the section is absent, which disables the Deployment rollout watcher.
	DeploymentWatch *DeploymentWatchConfig `mapstructure:"deployment_watch"`
	// DeploymentMenu is nil when the section is absent, which disables the Deployment restart menu command.
	DeploymentMenu *DeploymentMenuConfig `mapstructure:"deployment_menu"`
	// ApplicationWatch is nil when the section is absent, which disables the ArgoCD Application watcher.
	ApplicationWatch *ApplicationWatchConfig `mapstructure:"application_watch"`
	Hook             []WebhookConfig         `mapstructure:"hook"`
	// Messages overrides single keys of the message catalog, with the nested keys of the defaults.
	Messages map[string]any `mapstructure:"messages"`
	// Location and Catalog are set by Load from Timezone and Messages.
	Location *time.Location    `mapstructure:"-"`
	Catalog  *messages.Catalog `mapstructure:"-"`
}

type ServerConfig struct {
	Address string `mapstructure:"address"`
	// ReadTimeout and WriteTimeout bound each webhook request; ShutdownTimeout bounds the graceful stop.
	ReadTimeout     time.Duration `mapstructure:"read_timeout"`
	WriteTimeout    time.Duration `mapstructure:"write_timeout"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`
}

type EmailConfig struct {
	Host             string          `mapstructure:"host"`
	Port             int             `mapstructure:"port"`
	Username         string          `mapstructure:"username"`
	Password         string          `mapstructure:"password"`
	PollingInterval  int             `mapstructure:"polling_interval"`   // en segundos
	Timeout          time.Duration   `mapstructure:"timeout"`            // per-dial and per-command IMAP timeout
	LogPreviewLength int             `mapstructure:"log_preview_length"` // characters of searched text in warnings
	Services         []ServiceConfig `mapstructure:"services"`
}

// EffectivePollingInterval returns the poll interval, DefaultPollingInterval when unset.
func (e EmailConfig) EffectivePollingInterval() time.Duration {
	if e.PollingInterval <= 0 {
		return DefaultPollingInterval
	}
	return time.Duration(e.PollingInterval) * time.Second
}

// EffectiveTimeout returns the IMAP timeout, DefaultEmailTimeout when unset.
func (e EmailConfig) EffectiveTimeout() time.Duration {
	if e.Timeout <= 0 {
		return DefaultEmailTimeout
	}
	return e.Timeout
}

// EffectiveLogPreviewLength returns the preview cap of log warnings, DefaultLogPreviewLength when unset.
func (e EmailConfig) EffectiveLogPreviewLength() int {
	if e.LogPreviewLength <= 0 {
		return DefaultLogPreviewLength
	}
	return e.LogPreviewLength
}

type ServiceConfig struct {
	Name   string                 `mapstructure:"name"`
	Config ServiceProcessorConfig `mapstructure:"config"`
}

type ServiceProcessorConfig struct {
	EmailFrom       string   `mapstructure:"email_from"`
	EmailSubject    []string `mapstructure:"email_subject"`
	TelegramChatID  string   `mapstructure:"telegram_chat_id"`
	TelegramMessage string   `mapstructure:"telegram_message"`
	CodePattern     string   `mapstructure:"code_pattern,omitempty"` // required for pattern, optional fallback for marker
	// Extractor selects the code strategy: "pattern" (default) or "marker".
	Extractor string `mapstructure:"extractor"`
	// CodeMarkers are the phrases that precede a code, tried in order (extractor marker).
	CodeMarkers []string `mapstructure:"code_markers"`
	// CodeCandidates are the regexes tried after a marker, in order (extractor marker).
	CodeCandidates []string `mapstructure:"code_candidates"`
	// NotFoundText replaces the code in the template when no code is found.
	NotFoundText string `mapstructure:"not_found_text"`
	// StripMIMEHeaders removes the header block before extraction. Nil means true.
	StripMIMEHeaders *bool `mapstructure:"strip_mime_headers"`
}

// EffectiveExtractor returns the extractor, ExtractorPattern when unset.
func (c ServiceProcessorConfig) EffectiveExtractor() string {
	if c.Extractor == "" {
		return ExtractorPattern
	}
	return c.Extractor
}

// EffectiveNotFoundText returns not_found_text, DefaultNotFoundText when unset.
func (c ServiceProcessorConfig) EffectiveNotFoundText() string {
	if c.NotFoundText == "" {
		return DefaultNotFoundText
	}
	return c.NotFoundText
}

// EffectiveStripMIMEHeaders reports whether the header block is removed. It is true when unset.
func (c ServiceProcessorConfig) EffectiveStripMIMEHeaders() bool {
	if c.StripMIMEHeaders == nil {
		return true
	}
	return *c.StripMIMEHeaders
}

type TelegramConfig struct {
	BotToken string `mapstructure:"bot_token"`
	// HTTP is shared by the notifications bot and the workflow bot.
	HTTP TelegramHTTPConfig `mapstructure:"http"`
}

// WorkflowBotConfig controls the github-runner bot that receives workflow commands.
type WorkflowBotConfig struct {
	BotToken string `mapstructure:"bot_token"`
}

type GitHubConfig struct {
	Token string `mapstructure:"token"`
	// WebURL is the GitHub web address the run links fall back to. Trailing slashes are trimmed.
	WebURL string `mapstructure:"web_url"`
	// APIURL is the base of the REST API requests, GitHub Enterprise Server included. Trailing slashes are trimmed.
	APIURL string           `mapstructure:"api_url"`
	HTTP   GitHubHTTPConfig `mapstructure:"http"`
}

// KubernetesConfig holds the settings of the in-cluster Kubernetes client.
type KubernetesConfig struct {
	HTTP                    ClientHTTPConfig `mapstructure:"http"`
	AllowedNamespaces       []string         `mapstructure:"allowed_namespaces"`
	RestartOriginAnnotation string           `mapstructure:"restart_origin_annotation"`
}

// ReconnectBackoffConfig bounds exponential reconnect delays between watch attempts.
type ReconnectBackoffConfig struct {
	Min time.Duration `mapstructure:"min"`
	Max time.Duration `mapstructure:"max"`
}

// DeploymentWatchConfig configures the cluster-wide Deployment rollout watcher.
// It is nil when the section is absent, which disables the watcher.
type DeploymentWatchConfig struct {
	TelegramChatID   string                 `mapstructure:"telegram_chat_id"`
	Debounce         time.Duration          `mapstructure:"debounce"`
	RolloutTimeout   time.Duration          `mapstructure:"rollout_timeout"`
	PollInterval     time.Duration          `mapstructure:"poll_interval"`
	ReconnectBackoff ReconnectBackoffConfig `mapstructure:"reconnect_backoff"`
	GroupWindow      time.Duration          `mapstructure:"group_window"`
}

// DeploymentMenuConfig configures the interactive Telegram Deployment restart menu.
// It is nil when the section is absent, which disables the menu command.
type DeploymentMenuConfig struct {
	Command        string        `mapstructure:"command"`
	Description    string        `mapstructure:"description"`
	AllowedChatIDs []string      `mapstructure:"allowed_chat_ids"`
	Columns        int           `mapstructure:"columns"`
	PageSize       int           `mapstructure:"page_size"`
	ConfirmTimeout time.Duration `mapstructure:"confirm_timeout"`
}

// ApplicationWatchConfig configures the ArgoCD Application sync and health watcher.
// It is nil when the section is absent, which disables the watcher.
type ApplicationWatchConfig struct {
	Namespace      string `mapstructure:"namespace"`
	TelegramChatID string `mapstructure:"telegram_chat_id"`
}

// HTTPConfig holds the transport values of one client section. Each section embeds it, so the keys
// are the same under telegram.http, github.http and kubernetes.http.
type HTTPConfig struct {
	Timeout             time.Duration `mapstructure:"timeout"`
	DialTimeout         time.Duration `mapstructure:"dial_timeout"`
	TLSHandshakeTimeout time.Duration `mapstructure:"tls_handshake_timeout"`
	KeepAlive           time.Duration `mapstructure:"keep_alive"`
	MaxIdleConns        int           `mapstructure:"max_idle_conns"`
	IdleConnTimeout     time.Duration `mapstructure:"idle_conn_timeout"`
}

// Settings returns the transport values for httpx.NewClient.
func (h HTTPConfig) Settings() httpx.Settings {
	return httpx.Settings{
		Timeout:             h.Timeout,
		DialTimeout:         h.DialTimeout,
		TLSHandshakeTimeout: h.TLSHandshakeTimeout,
		KeepAlive:           h.KeepAlive,
		MaxIdleConns:        h.MaxIdleConns,
		IdleConnTimeout:     h.IdleConnTimeout,
	}
}

// GitHubHTTPConfig is the github.http section. MaxResponseBytes caps every response body the client reads.
type GitHubHTTPConfig struct {
	HTTPConfig       `mapstructure:",squash"`
	MaxResponseBytes int64 `mapstructure:"max_response_bytes"`
}

// Settings returns the transport values for httpx.NewClient. GitHub keeps the environment proxy and
// HTTP/2 of the default transport it used before this section existed, so both are on here only.
func (h GitHubHTTPConfig) Settings() httpx.Settings {
	s := h.HTTPConfig.Settings()
	s.EnvProxy = true
	s.ForceHTTP2 = true
	return s
}

// TelegramHTTPConfig is the telegram.http section: the transport, the long-poll window and the send retry policy.
type TelegramHTTPConfig struct {
	HTTPConfig            `mapstructure:",squash"`
	PollTimeout           time.Duration `mapstructure:"poll_timeout"`
	ResponseHeaderTimeout time.Duration `mapstructure:"response_header_timeout"`
	ExpectContinueTimeout time.Duration `mapstructure:"expect_continue_timeout"`
	MaxAttempts           int           `mapstructure:"max_attempts"`
	RetryBackoff          time.Duration `mapstructure:"retry_backoff"`
	MaxRetryAfter         time.Duration `mapstructure:"max_retry_after"`
}

// Settings returns the transport values for httpx.NewClient, including the Telegram header and expect-continue limits.
func (h TelegramHTTPConfig) Settings() httpx.Settings {
	s := h.HTTPConfig.Settings()
	s.ResponseHeaderTimeout = h.ResponseHeaderTimeout
	s.ExpectContinueTimeout = h.ExpectContinueTimeout
	return s
}

// RestartReadyConfig sets how long a restart waits for the rollout, and how often it checks.
type RestartReadyConfig struct {
	Timeout      time.Duration `mapstructure:"timeout"`
	PollInterval time.Duration `mapstructure:"poll_interval"`
}

type WorkflowCommandConfig struct {
	Command        string   `mapstructure:"command"`
	Description    string   `mapstructure:"description"`
	Owner          string   `mapstructure:"owner"`
	Repo           string   `mapstructure:"repo"`
	WorkflowFile   string   `mapstructure:"workflow_file"`
	Ref            string   `mapstructure:"ref"`
	AllowedChatIDs []string `mapstructure:"allowed_chat_ids"`
	// Schedule is an optional 5-field cron expression evaluated in the top-level timezone.
	Schedule string `mapstructure:"schedule"`
}

// RestartCommandConfig maps a Telegram command to a Kubernetes Deployment
// rollout restart (equivalent to `kubectl rollout restart deployment/...`).
type RestartCommandConfig struct {
	Command        string   `mapstructure:"command"`
	Description    string   `mapstructure:"description"`
	Namespace      string   `mapstructure:"namespace"`
	Deployment     string   `mapstructure:"deployment"`
	AllowedChatIDs []string `mapstructure:"allowed_chat_ids"`
}

// JobCommandConfig maps a Telegram command (and an optional schedule) to a
// Kubernetes Job created from a CronJob template, like
// `kubectl create job --from=cronjob/<cronjob>`.
type JobCommandConfig struct {
	Command        string   `mapstructure:"command"`
	Description    string   `mapstructure:"description"`
	Namespace      string   `mapstructure:"namespace"`
	CronJob        string   `mapstructure:"cronjob"`
	AllowedChatIDs []string `mapstructure:"allowed_chat_ids"`
	// Schedule is an optional 5-field cron expression evaluated in the top-level timezone.
	Schedule string `mapstructure:"schedule"`
}

// DependencyReportConfig configures the dependency report webhook. The defaults of the
// settings below are filled by applyDefaults only when the section exists.
type DependencyReportConfig struct {
	WebhookToken   string `mapstructure:"webhook_token"`
	TelegramChatID string `mapstructure:"telegram_chat_id"`
	// Forks are repositories the report tags as informational-only forks.
	// In production the value is an unquoted Infisical reference holding a JSON
	// array, so YAML reads a list; a quoted reference becomes a string and is rejected.
	Forks []string `mapstructure:"forks"`
	// Ignore lists package files the report leaves out, for example the folders of disabled apps.
	Ignore []IgnoreRule `mapstructure:"ignore"`
	// Path is the route the Job posts to, TokenHeader the header that carries WebhookToken.
	Path        string `mapstructure:"path"`
	TokenHeader string `mapstructure:"token_header"`
	// MaxBodyBytes caps the multipart body; a larger one gets 413.
	MaxBodyBytes int64 `mapstructure:"max_body_bytes"`
	// DocumentName is the file name pattern, with {date} replaced by the day in the timezone.
	DocumentName string `mapstructure:"document_name"`
	// ExportName is the file name pattern of the YAML export, with {date} replaced the same way.
	ExportName string `mapstructure:"export_name"`
	// DateLayout is the Go time layout of that date.
	DateLayout string `mapstructure:"date_layout"`
}

// IgnoreRule hides package files of one repo: each path is a file or a folder (matches everything under it).
type IgnoreRule struct {
	Repo  string   `mapstructure:"repo"`
	Paths []string `mapstructure:"paths"`
}

// Ignored reports whether the package file of repo matches an ignore rule.
func (r DependencyReportConfig) Ignored(repo, file string) bool {
	for _, rule := range r.Ignore {
		if !strings.EqualFold(rule.Repo, repo) {
			continue
		}
		for _, p := range rule.Paths {
			p = strings.TrimSuffix(p, "/")
			if file == p || strings.HasPrefix(file, p+"/") {
				return true
			}
		}
	}
	return false
}

type WebhookConfig struct {
	Name   string                 `mapstructure:"name"`
	Path   string                 `mapstructure:"path"`
	Config WebhookProcessorConfig `mapstructure:"config"`
}

const DefaultMetadataBaseURL = "https://www.omdbapi.com"
const DefaultMetadataTimeout = 5 * time.Second
const DefaultTMDBBaseURL = "https://api.themoviedb.org/3"

// Defaults of the poster and plot settings of the metadata card. Each applies when its key is absent.
const (
	DefaultMetadataPosterWidth  = 1000
	DefaultMetadataPlotMaxChars = 200
)

type MetadataConfig struct {
	Provider string        `mapstructure:"provider"`
	APIKey   string        `mapstructure:"api_key"`
	BaseURL  string        `mapstructure:"base_url"`
	Timeout  time.Duration `mapstructure:"timeout"`
	// PosterWidth and PlotMaxChars are pointers so that an absent key (default) differs from 0 (off).
	PosterWidth  *int `mapstructure:"poster_width"`
	PlotMaxChars *int `mapstructure:"plot_max_chars"`
	// TMDB enables title resolution when the provider does not know the title; nil looks up by title only.
	TMDB *TMDBConfig `mapstructure:"tmdb"`
}

// TMDBConfig configures the TMDB search that finds the IMDb id of translated titles. It shares the metadata timeout.
type TMDBConfig struct {
	AccessToken string `mapstructure:"access_token"`
	BaseURL     string `mapstructure:"base_url"`
}

// EffectivePosterWidth returns poster_width, DefaultMetadataPosterWidth when unset.
func (m MetadataConfig) EffectivePosterWidth() int {
	if m.PosterWidth == nil {
		return DefaultMetadataPosterWidth
	}
	return *m.PosterWidth
}

// EffectivePlotMaxChars returns plot_max_chars, DefaultMetadataPlotMaxChars when unset.
func (m MetadataConfig) EffectivePlotMaxChars() int {
	if m.PlotMaxChars == nil {
		return DefaultMetadataPlotMaxChars
	}
	return *m.PlotMaxChars
}

type WebhookProcessorConfig struct {
	Metadata        *MetadataConfig `mapstructure:"metadata"`
	TelegramChatID  string          `mapstructure:"telegram_chat_id"`
	TelegramMessage string          `mapstructure:"telegram_message"`
	// WebhookToken enables constant-time token authentication when non-empty.
	WebhookToken string `mapstructure:"webhook_token"`
	// TokenHeader is the header carrying WebhookToken; empty means DefaultWebhookTokenHeader.
	TokenHeader string `mapstructure:"token_header"`
	// MaxBodyBytes caps the request body; a larger one gets 413. Zero means DefaultWebhookMaxBodyBytes.
	MaxBodyBytes int64 `mapstructure:"max_body_bytes"`
}

// EffectiveTokenHeader returns the token header, DefaultWebhookTokenHeader when unset.
func (c WebhookProcessorConfig) EffectiveTokenHeader() string {
	if c.TokenHeader == "" {
		return DefaultWebhookTokenHeader
	}
	return c.TokenHeader
}

// EffectiveMaxBodyBytes returns the body cap, DefaultWebhookMaxBodyBytes when unset.
func (c WebhookProcessorConfig) EffectiveMaxBodyBytes() int64 {
	if c.MaxBodyBytes <= 0 {
		return DefaultWebhookMaxBodyBytes
	}
	return c.MaxBodyBytes
}

// defaultConfigPaths are searched in order: container paths first, then the working directory.
var defaultConfigPaths = []string{"/app", "./configs", "/app/configs", "."}

func Load() (*Config, error) {
	return loadFrom(defaultConfigPaths)
}

// envBindings are the keys that also read an AUTOMATION_ environment variable, even when absent from the file.
var envBindings = []string{
	"github.token",
	"telegram.bot_token",
	"workflow_bot.bot_token",
	"email_routing_sync.lldap.password",
	"email_routing_sync.cloudflare.api_token",
}

func loadFrom(configPaths []string) (*Config, error) {
	setupViper(configPaths)

	if err := viper.ReadInConfig(); err != nil {
		return nil, err
	}
	if err := validateDurationUnits(); err != nil {
		return nil, err
	}

	var config Config
	if err := viper.Unmarshal(&config); err != nil {
		return nil, err
	}

	if err := resolve(&config); err != nil {
		return nil, err
	}
	if err := validateBotSections(&config); err != nil {
		return nil, err
	}
	if err := validateServiceSections(&config); err != nil {
		return nil, err
	}

	return &config, nil
}

// setupViper registers the config search paths, the environment overrides and the defaults.
func setupViper(configPaths []string) {
	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	for _, path := range configPaths {
		viper.AddConfigPath(path)
	}

	// Environment variables override
	viper.AutomaticEnv()
	viper.SetEnvPrefix("AUTOMATION")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	for _, key := range envBindings {
		_ = viper.BindEnv(key)
	}
	setBotDefaults()
	setHTTPDefaults()
}

// validateBotSections checks the bot command namespace, schedules, jobs, the Kubernetes allowlist and the deployment sections.
func validateBotSections(config *Config) error {
	if err := validateBotCommands(config.Workflows, config.Restarts, config.Jobs, config.DeploymentMenu); err != nil {
		return err
	}
	if err := validateSchedules(config.Workflows, config.Jobs); err != nil {
		return err
	}
	if err := validateJobs(config.Jobs); err != nil {
		return err
	}
	if err := validateAllowedNamespaces(config.Kubernetes.AllowedNamespaces, config.DeploymentWatch != nil || config.DeploymentMenu != nil); err != nil {
		return err
	}
	if err := validateRestartOriginAnnotation(config.Kubernetes.RestartOriginAnnotation); err != nil {
		return err
	}
	if err := validateDeploymentWatch(config.DeploymentWatch); err != nil {
		return err
	}
	if err := validateDeploymentMenu(config.DeploymentMenu); err != nil {
		return err
	}
	return validateApplicationWatch(config.ApplicationWatch)
}

// validateServiceSections checks the dependency report, email, GitHub, restart readiness, HTTP settings and hooks.
func validateServiceSections(config *Config) error {
	if err := validateDependencyReport(config.DependencyReport); err != nil {
		return err
	}
	if err := validateEmailRoutingSync(config.EmailRoutingSync); err != nil {
		return err
	}
	if err := validateGitHubWebURL(config.GitHub.WebURL); err != nil {
		return err
	}
	if err := validateRestartReady(config.RestartReady); err != nil {
		return err
	}
	if err := validateHTTPSettings(config); err != nil {
		return err
	}
	if err := validateEmail(config.Email); err != nil {
		return err
	}
	return validateHooks(config.Hook)
}

// setHTTPDefaults registers the defaults of the HTTP keys with viper, so an absent key decodes to them.
// The Telegram request and header timeouts are not registered: they derive from poll_timeout, and
// applyTelegramHTTPDefaults fills them.
func setHTTPDefaults() {
	viper.SetDefault(keyServerReadTimeout, defaultServerReadTimeout)
	viper.SetDefault(keyServerWriteTimeout, defaultServerWriteTimeout)
	viper.SetDefault(keyServerShutdownTimeout, defaultServerShutdownTimeout)
	viper.SetDefault(keyEmailTimeout, DefaultEmailTimeout)
	viper.SetDefault("github.api_url", defaultGitHubAPIURL)
	viper.SetDefault("github.http.timeout", defaultGitHubTimeout)
	viper.SetDefault("github.http.dial_timeout", defaultGitHubDialTimeout)
	viper.SetDefault("github.http.max_response_bytes", httpx.DefaultMaxResponseBytes)
	viper.SetDefault("kubernetes.http.timeout", defaultKubernetesTimeout)
	viper.SetDefault("kubernetes.http.dial_timeout", defaultDialTimeout)
	viper.SetDefault("kubernetes.http.max_response_bytes", defaultKubernetesMaxResponseBytes)
	viper.SetDefault("telegram.http.dial_timeout", defaultDialTimeout)
	viper.SetDefault(keyTelegramPollTimeout, defaultTelegramPollTimeout)
	viper.SetDefault(keyTelegramExpectContinueTimeout, defaultExpectContinueTimeout)
	viper.SetDefault("telegram.http.max_attempts", defaultMaxAttempts)
	viper.SetDefault(keyTelegramRetryBackoff, defaultRetryBackoff)
	viper.SetDefault(keyTelegramMaxRetryAfter, defaultMaxRetryAfter)
	for _, section := range []string{"telegram.http", "github.http", "kubernetes.http"} {
		viper.SetDefault(section+".tls_handshake_timeout", defaultTLSHandshakeTimeout)
		viper.SetDefault(section+".keep_alive", defaultKeepAlive)
		viper.SetDefault(section+".max_idle_conns", defaultMaxIdleConns)
		viper.SetDefault(section+".idle_conn_timeout", defaultIdleConnTimeout)
	}
}

// durationKeys are the keys of every time.Duration value. A bare YAML integer decodes to nanoseconds
// without an error, so each of these must be a quoted string with a unit.
var durationKeys = []string{
	keyServerReadTimeout, keyServerWriteTimeout, keyServerShutdownTimeout,
	keyEmailTimeout,
	"telegram.http.timeout", "telegram.http.dial_timeout", "telegram.http.tls_handshake_timeout",
	"telegram.http.keep_alive", "telegram.http.idle_conn_timeout", keyTelegramPollTimeout,
	keyTelegramResponseHeaderTimeout, keyTelegramExpectContinueTimeout,
	keyTelegramRetryBackoff, keyTelegramMaxRetryAfter,
	"github.http.timeout", "github.http.dial_timeout", "github.http.tls_handshake_timeout",
	"github.http.keep_alive", "github.http.idle_conn_timeout",
	"kubernetes.http.timeout", "kubernetes.http.dial_timeout", "kubernetes.http.tls_handshake_timeout",
	"kubernetes.http.keep_alive", "kubernetes.http.idle_conn_timeout",
	"email_routing_sync.lldap.http.timeout", "email_routing_sync.lldap.http.dial_timeout",
	"email_routing_sync.lldap.http.tls_handshake_timeout", "email_routing_sync.lldap.http.keep_alive",
	"email_routing_sync.lldap.http.idle_conn_timeout",
	"email_routing_sync.cloudflare.http.timeout", "email_routing_sync.cloudflare.http.dial_timeout",
	"email_routing_sync.cloudflare.http.tls_handshake_timeout", "email_routing_sync.cloudflare.http.keep_alive",
	"email_routing_sync.cloudflare.http.idle_conn_timeout",
	"restart_ready.timeout", "restart_ready.poll_interval",
	keyDeploymentWatchDebounce, keyDeploymentWatchRolloutTimeout, keyDeploymentWatchPollInterval,
	keyDeploymentWatchBackoffMin, keyDeploymentWatchBackoffMax, keyDeploymentWatchGroupWindow,
	keyDeploymentMenuConfirmTimeout,
}

// validateDurationUnits rejects a duration key that the config file sets to a non-string value.
// It runs before unmarshal, while the raw value is still visible. Defaults and environment
// variables are not checked: defaults are durations already, and environment values are strings.
func validateDurationUnits() error {
	for _, key := range durationKeys {
		if !viper.InConfig(key) {
			continue
		}
		value := viper.Get(key)
		if _, isString := value.(string); !isString {
			return fmt.Errorf("%s: a unit is required, for example \"30s\", got %v", key, value)
		}
	}
	return nil
}

// namedDuration pairs a config key with its value, so a validation error can name the key.
type namedDuration struct {
	key   string
	value time.Duration
}

// requirePositive returns an error naming the first duration that is not positive.
func requirePositive(durations ...namedDuration) error {
	for _, d := range durations {
		if d.value <= 0 {
			return fmt.Errorf("%s must be positive, got %s", d.key, d.value)
		}
	}
	return nil
}

// validateHTTPSettings checks the HTTP keys of the server, the three clients and the GitHub API base URL.
func validateHTTPSettings(cfg *Config) error {
	if err := validateServerTimeouts(cfg.Server); err != nil {
		return err
	}
	if err := validateTelegramHTTP(cfg.Telegram.HTTP); err != nil {
		return err
	}
	if err := validateGitHubAPIURL(cfg.GitHub.APIURL); err != nil {
		return err
	}
	if err := validateClientHTTP("github.http", cfg.GitHub.HTTP.HTTPConfig, cfg.GitHub.HTTP.MaxResponseBytes); err != nil {
		return err
	}
	return validateClientHTTP("kubernetes.http", cfg.Kubernetes.HTTP.HTTPConfig, cfg.Kubernetes.HTTP.MaxResponseBytes)
}

func validateServerTimeouts(s ServerConfig) error {
	return requirePositive(
		namedDuration{keyServerReadTimeout, s.ReadTimeout},
		namedDuration{keyServerWriteTimeout, s.WriteTimeout},
		namedDuration{keyServerShutdownTimeout, s.ShutdownTimeout},
	)
}

// validateGitHubAPIURL requires an absolute https URL, the base of the GitHub API requests.
func validateGitHubAPIURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("github.api_url must be an absolute https URL: %q", raw)
	}
	return nil
}

// validateTransport requires positive durations and a positive idle connection count for one section.
func validateTransport(section string, h HTTPConfig) error {
	if err := requirePositive(
		namedDuration{section + ".timeout", h.Timeout},
		namedDuration{section + ".dial_timeout", h.DialTimeout},
		namedDuration{section + ".tls_handshake_timeout", h.TLSHandshakeTimeout},
		namedDuration{section + ".keep_alive", h.KeepAlive},
		namedDuration{section + ".idle_conn_timeout", h.IdleConnTimeout},
	); err != nil {
		return err
	}
	if h.MaxIdleConns <= 0 {
		return fmt.Errorf("%s.max_idle_conns must be positive, got %d", section, h.MaxIdleConns)
	}
	return nil
}

// validateClientHTTP checks the transport of a client section and its response body cap.
func validateClientHTTP(section string, h HTTPConfig, maxResponseBytes int64) error {
	if err := validateTransport(section, h); err != nil {
		return err
	}
	if maxResponseBytes <= 0 {
		return fmt.Errorf("%s.max_response_bytes must be positive, got %d", section, maxResponseBytes)
	}
	return nil
}

// validateTelegramHTTP checks the Telegram transport, the long-poll window and the retry policy. The
// request timeout and the response header timeout must each be greater than poll_timeout.
func validateTelegramHTTP(h TelegramHTTPConfig) error {
	if err := validateTransport("telegram.http", h.HTTPConfig); err != nil {
		return err
	}
	if err := requirePositive(
		namedDuration{keyTelegramPollTimeout, h.PollTimeout},
		namedDuration{keyTelegramResponseHeaderTimeout, h.ResponseHeaderTimeout},
		namedDuration{keyTelegramExpectContinueTimeout, h.ExpectContinueTimeout},
		namedDuration{keyTelegramRetryBackoff, h.RetryBackoff},
		namedDuration{keyTelegramMaxRetryAfter, h.MaxRetryAfter},
	); err != nil {
		return err
	}
	if h.Timeout <= h.PollTimeout {
		return fmt.Errorf("telegram.http.timeout %s must be greater than poll_timeout %s", h.Timeout, h.PollTimeout)
	}
	if h.ResponseHeaderTimeout <= h.PollTimeout {
		return fmt.Errorf(keyTelegramResponseHeaderTimeout+" %s must be greater than poll_timeout %s", h.ResponseHeaderTimeout, h.PollTimeout)
	}
	if h.MaxAttempts < 1 {
		return fmt.Errorf("telegram.http.max_attempts must be at least 1, got %d", h.MaxAttempts)
	}
	return nil
}

// setBotDefaults registers the defaults of the bot keys with viper, so an absent key decodes to them.
func setBotDefaults() {
	viper.SetDefault("github.web_url", DefaultGitHubWebURL)
	viper.SetDefault("restart_ready.timeout", DefaultRestartTimeout)
	viper.SetDefault("restart_ready.poll_interval", DefaultRestartPollInterval)
}

// validateGitHubWebURL requires an absolute http or https URL, the base of the run links.
func validateGitHubWebURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("github.web_url must be an absolute http or https URL: %q", raw)
	}
	return nil
}

// validateRestartReady requires positive durations, and a poll interval that fits in the timeout.
func validateRestartReady(r RestartReadyConfig) error {
	switch {
	case r.Timeout <= 0:
		return fmt.Errorf("restart_ready.timeout must be positive, got %s", r.Timeout)
	case r.PollInterval <= 0:
		return fmt.Errorf("restart_ready.poll_interval must be positive, got %s", r.PollInterval)
	case r.PollInterval > r.Timeout:
		return fmt.Errorf("restart_ready.poll_interval %s must not exceed restart_ready.timeout %s", r.PollInterval, r.Timeout)
	}
	return nil
}

// resolve fills the defaults, then the zone and the message catalog the config names.
func resolve(cfg *Config) error {
	applyDefaults(cfg)
	loc, err := loadLocation(cfg.Timezone)
	if err != nil {
		return err
	}
	catalog, err := messages.Load(cfg.Messages)
	if err != nil {
		return err
	}
	cfg.Location = loc
	cfg.Catalog = catalog
	return nil
}

// applyDefaults fills the values the config leaves out. The dependency report defaults apply
// only when its section exists, so an absent section keeps its webhook off.
func applyDefaults(cfg *Config) {
	if cfg.Timezone == "" {
		cfg.Timezone = defaultTimezone
	}
	cfg.GitHub.WebURL = strings.TrimRight(cfg.GitHub.WebURL, "/")
	cfg.GitHub.APIURL = strings.TrimRight(cfg.GitHub.APIURL, "/")
	applyTelegramHTTPDefaults(&cfg.Telegram.HTTP)
	if !viper.IsSet(keyKubernetesRestartOriginAnnotation) {
		cfg.Kubernetes.RestartOriginAnnotation = defaultRestartOriginAnnotation
	}
	if cfg.DependencyReport != nil {
		applyReportDefaults(cfg.DependencyReport)
	}
	if cfg.EmailRoutingSync != nil {
		applyEmailRoutingSyncDefaults(cfg.EmailRoutingSync)
	}
	if cfg.DeploymentWatch != nil {
		applyDeploymentWatchDefaults(cfg.DeploymentWatch)
	}
	if cfg.DeploymentMenu != nil {
		applyDeploymentMenuDefaults(cfg.DeploymentMenu)
	}
	if cfg.ApplicationWatch != nil {
		applyApplicationWatchDefaults(cfg.ApplicationWatch)
	}
}

// applyTelegramHTTPDefaults derives the Telegram request and header timeouts from poll_timeout when
// their keys are absent. An explicit value, even an invalid one, reaches validation.
func applyTelegramHTTPDefaults(h *TelegramHTTPConfig) {
	if !viper.IsSet("telegram.http.timeout") {
		h.Timeout = h.PollTimeout + defaultTelegramTimeoutMargin
	}
	if !viper.IsSet(keyTelegramResponseHeaderTimeout) {
		h.ResponseHeaderTimeout = h.PollTimeout + defaultTelegramHeaderMargin
	}
}

// applyReportDefaults checks viper.IsSet, not the zero value, so an explicit empty or zero
// setting reaches validation instead of silently taking the default.
func applyReportDefaults(r *DependencyReportConfig) {
	if !viper.IsSet("dependency_report.path") {
		r.Path = defaultReportPath
	}
	if !viper.IsSet("dependency_report.token_header") {
		r.TokenHeader = defaultTokenHeader
	}
	if !viper.IsSet("dependency_report.max_body_bytes") {
		r.MaxBodyBytes = defaultMaxBodyBytes
	}
	if !viper.IsSet("dependency_report.document_name") {
		r.DocumentName = defaultDocumentName
	}
	if !viper.IsSet("dependency_report.export_name") {
		r.ExportName = defaultExportName
	}
	if !viper.IsSet("dependency_report.date_layout") {
		r.DateLayout = defaultDateLayout
	}
}

// loadLocation loads the configured zone from the embedded database.
func loadLocation(name string) (*time.Location, error) {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("timezone %q: %w", name, err)
	}
	return loc, nil
}

// validateBotCommands checks command names against Telegram's format rules
// and rejects duplicates across workflows, restarts, jobs AND deployment_menu together, since all
// are registered on the same bot and share one command namespace.
func validateBotCommands(workflows []WorkflowCommandConfig, restarts []RestartCommandConfig, jobs []JobCommandConfig, menu *DeploymentMenuConfig) error {
	commands := botCommandNames(workflows, restarts, jobs)
	seen := make(map[string]struct{}, len(commands)+1)
	for _, command := range commands {
		if err := checkBotCommand(command, seen); err != nil {
			return err
		}
	}
	return validateDeploymentMenuCommand(menu, seen)
}

// botCommandNames lists the command of every workflow, restart and job, in that order.
func botCommandNames(workflows []WorkflowCommandConfig, restarts []RestartCommandConfig, jobs []JobCommandConfig) []string {
	names := make([]string, 0, len(workflows)+len(restarts)+len(jobs))
	for _, workflow := range workflows {
		names = append(names, workflow.Command)
	}
	for _, restart := range restarts {
		names = append(names, restart.Command)
	}
	for _, job := range jobs {
		names = append(names, job.Command)
	}
	return names
}

// checkBotCommand rejects a command that breaks Telegram's format or is already in seen, then records it.
func checkBotCommand(command string, seen map[string]struct{}) error {
	if !telegramCommandPattern.MatchString(command) {
		return fmt.Errorf("invalid bot command %q: must match %s", command, telegramCommandPattern.String())
	}
	if _, exists := seen[command]; exists {
		return fmt.Errorf("duplicate bot command %q", command)
	}
	seen[command] = struct{}{}
	return nil
}

// validateDeploymentMenuCommand checks the deployment_menu command against seen, with its own messages.
func validateDeploymentMenuCommand(menu *DeploymentMenuConfig, seen map[string]struct{}) error {
	if menu == nil {
		return nil
	}
	if !telegramCommandPattern.MatchString(menu.Command) {
		return fmt.Errorf("deployment_menu.command %q is invalid: must match %s", menu.Command, telegramCommandPattern.String())
	}
	if _, exists := seen[menu.Command]; exists {
		return fmt.Errorf("deployment_menu.command %q duplicates another bot command", menu.Command)
	}
	return nil
}

// applyDeploymentWatchDefaults fills unset deployment_watch durations using viper.IsSet so
// explicit zero values reach validation instead of silently taking defaults.
func applyDeploymentWatchDefaults(w *DeploymentWatchConfig) {
	if !viper.IsSet(keyDeploymentWatchDebounce) {
		w.Debounce = defaultDeploymentWatchDebounce
	}
	if !viper.IsSet(keyDeploymentWatchRolloutTimeout) {
		w.RolloutTimeout = defaultDeploymentWatchRolloutTimeout
	}
	if !viper.IsSet(keyDeploymentWatchPollInterval) {
		w.PollInterval = defaultDeploymentWatchPollInterval
	}
	if !viper.IsSet(keyDeploymentWatchBackoffMin) {
		w.ReconnectBackoff.Min = defaultDeploymentWatchBackoffMin
	}
	if !viper.IsSet(keyDeploymentWatchBackoffMax) {
		w.ReconnectBackoff.Max = defaultDeploymentWatchBackoffMax
	}
	if !viper.IsSet(keyDeploymentWatchGroupWindow) {
		w.GroupWindow = defaultDeploymentWatchGroupWindow
	}
}

// applyDeploymentMenuDefaults fills unset deployment_menu settings using viper.IsSet so
// explicit zero or empty values reach validation instead of silently taking defaults.
func applyDeploymentMenuDefaults(m *DeploymentMenuConfig) {
	if !viper.IsSet("deployment_menu.command") {
		m.Command = defaultDeploymentMenuCommand
	}
	if !viper.IsSet("deployment_menu.columns") {
		m.Columns = defaultDeploymentMenuColumns
	}
	if !viper.IsSet("deployment_menu.page_size") {
		m.PageSize = defaultDeploymentMenuPageSize
	}
	if !viper.IsSet(keyDeploymentMenuConfirmTimeout) {
		m.ConfirmTimeout = defaultDeploymentMenuConfirmTimeout
	}
}

// applyApplicationWatchDefaults fills unset application_watch settings using viper.IsSet so
// an explicit empty namespace reaches validation instead of silently taking the default.
func applyApplicationWatchDefaults(w *ApplicationWatchConfig) {
	if !viper.IsSet(keyApplicationWatchNamespace) {
		w.Namespace = defaultApplicationWatchNamespace
	}
}

// validateAllowedNamespaces requires a non-empty YAML list of non-blank namespaces when
// deployment_watch or deployment_menu is configured.
func validateAllowedNamespaces(namespaces []string, required bool) error {
	if _, isString := viper.Get("kubernetes.allowed_namespaces").(string); isString {
		return fmt.Errorf("kubernetes.allowed_namespaces must be a YAML list")
	}
	if !required {
		return nil
	}
	if len(namespaces) == 0 {
		return fmt.Errorf("kubernetes.allowed_namespaces must not be empty when deployment_watch or deployment_menu is configured")
	}
	for _, ns := range namespaces {
		if strings.TrimSpace(ns) == "" {
			return fmt.Errorf("kubernetes.allowed_namespaces must not contain empty namespace names")
		}
	}
	return nil
}

// validateDeploymentWatch checks chat ID, positive durations, and backoff bounds for deployment_watch.
func validateDeploymentWatch(w *DeploymentWatchConfig) error {
	if w == nil {
		return nil
	}
	if strings.TrimSpace(w.TelegramChatID) == "" {
		return fmt.Errorf("deployment_watch.telegram_chat_id is required")
	}
	if err := requirePositive(
		namedDuration{keyDeploymentWatchDebounce, w.Debounce},
		namedDuration{keyDeploymentWatchRolloutTimeout, w.RolloutTimeout},
		namedDuration{keyDeploymentWatchPollInterval, w.PollInterval},
		namedDuration{keyDeploymentWatchBackoffMin, w.ReconnectBackoff.Min},
		namedDuration{keyDeploymentWatchBackoffMax, w.ReconnectBackoff.Max},
	); err != nil {
		return err
	}
	if w.ReconnectBackoff.Min > w.ReconnectBackoff.Max {
		return fmt.Errorf("%s (%s) must not exceed %s (%s)",
			keyDeploymentWatchBackoffMin, w.ReconnectBackoff.Min,
			keyDeploymentWatchBackoffMax, w.ReconnectBackoff.Max)
	}
	if w.GroupWindow < 0 {
		return fmt.Errorf("%s must not be negative, got %s", keyDeploymentWatchGroupWindow, w.GroupWindow)
	}
	return nil
}

// validateRestartOriginAnnotation requires a valid Kubernetes annotation key.
func validateRestartOriginAnnotation(key string) error {
	if !validKubeAnnotationKey(key) {
		return fmt.Errorf("%s %q must be a valid Kubernetes annotation key", keyKubernetesRestartOriginAnnotation, key)
	}
	return nil
}

// validKubeAnnotationKey reports whether key matches the Kubernetes qualified name form
// (optional DNS-subdomain prefix, '/', then a name of at most 63 characters).
func validKubeAnnotationKey(key string) bool {
	if key == "" {
		return false
	}
	prefix, name, hasSlash := strings.Cut(key, "/")
	if !hasSlash {
		name = prefix
	} else if !validKubeAnnotationPrefix(prefix) {
		return false
	}
	if name == "" || len(name) > maxKubeAnnotationNameLen || strings.Contains(name, "/") {
		return false
	}
	return kubeAnnotationNamePattern.MatchString(name)
}

func validKubeAnnotationPrefix(prefix string) bool {
	if prefix == "" || len(prefix) > maxKubeAnnotationPrefixLen || !kubeAnnotationPrefixPattern.MatchString(prefix) {
		return false
	}
	for label := range strings.SplitSeq(prefix, ".") {
		if len(label) > maxKubeDNSLabelLen {
			return false
		}
	}
	return true
}

// validateDeploymentMenu checks columns, page_size bounds and positive confirm_timeout for deployment_menu.
func validateDeploymentMenu(m *DeploymentMenuConfig) error {
	if m == nil {
		return nil
	}
	if m.Columns < minDeploymentMenuColumns || m.Columns > maxDeploymentMenuColumns {
		return fmt.Errorf("deployment_menu.columns must be between %d and %d, got %d",
			minDeploymentMenuColumns, maxDeploymentMenuColumns, m.Columns)
	}
	if m.PageSize < minDeploymentMenuPageSize || m.PageSize > maxDeploymentMenuPageSize {
		return fmt.Errorf("deployment_menu.page_size must be between %d and %d, got %d",
			minDeploymentMenuPageSize, maxDeploymentMenuPageSize, m.PageSize)
	}
	return requirePositive(namedDuration{keyDeploymentMenuConfirmTimeout, m.ConfirmTimeout})
}

// validateApplicationWatch checks namespace and telegram_chat_id for application_watch.
func validateApplicationWatch(w *ApplicationWatchConfig) error {
	if w == nil {
		return nil
	}
	if strings.TrimSpace(w.Namespace) == "" {
		return fmt.Errorf("%s must not be empty", keyApplicationWatchNamespace)
	}
	if strings.TrimSpace(w.TelegramChatID) == "" {
		return fmt.Errorf("%s is required", keyApplicationWatchTelegramChatID)
	}
	return nil
}

// validateSchedules parses every non-empty schedule with the scheduler's parser,
// so an invalid expression stops startup before any goroutine starts.
func validateSchedules(workflows []WorkflowCommandConfig, jobs []JobCommandConfig) error {
	check := func(command, schedule string) error {
		if schedule == "" {
			return nil
		}
		if _, err := scheduler.ParseSpec(schedule); err != nil {
			return fmt.Errorf("invalid schedule %q for command %q: %w", schedule, command, err)
		}
		return nil
	}
	for _, workflow := range workflows {
		if err := check(workflow.Command, workflow.Schedule); err != nil {
			return err
		}
	}
	for _, job := range jobs {
		if err := check(job.Command, job.Schedule); err != nil {
			return err
		}
	}
	return nil
}

func validateJobs(jobs []JobCommandConfig) error {
	for _, job := range jobs {
		if job.Namespace == "" || job.CronJob == "" {
			return fmt.Errorf("job command %q requires namespace and cronjob", job.Command)
		}
	}
	return nil
}

// validateDependencyReport rejects an empty token (it would match a missing
// header) and a non-list forks value. viper's weak typing would otherwise
// split a quoted string on commas instead of failing.
func validateDependencyReport(report *DependencyReportConfig) error {
	if report == nil {
		return nil
	}
	if report.WebhookToken == "" || report.TelegramChatID == "" {
		return fmt.Errorf("dependency_report requires webhook_token and telegram_chat_id")
	}
	if _, isString := viper.Get("dependency_report.forks").(string); isString {
		return fmt.Errorf("dependency_report.forks must be a YAML list: do not quote the reference")
	}
	for _, rule := range report.Ignore {
		if rule.Repo == "" || len(rule.Paths) == 0 {
			return fmt.Errorf("dependency_report.ignore entries need repo and paths")
		}
	}
	return validateReportSettings(report)
}

// validateReportSettings checks the webhook settings. Each error names the setting.
func validateReportSettings(r *DependencyReportConfig) error {
	switch {
	case !strings.HasPrefix(r.Path, "/"):
		return fmt.Errorf("dependency_report.path must start with /: %q", r.Path)
	case r.TokenHeader == "" || strings.ContainsAny(r.TokenHeader, " \t"):
		return fmt.Errorf("dependency_report.token_header must be a header name without spaces")
	case r.MaxBodyBytes <= 0:
		return fmt.Errorf("dependency_report.max_body_bytes must be a positive integer, got %d", r.MaxBodyBytes)
	case !validFileNamePattern(r.DocumentName):
		return fmt.Errorf("dependency_report.document_name must contain {date} and no / or \\: %q", r.DocumentName)
	case !validFileNamePattern(r.ExportName):
		return fmt.Errorf("dependency_report.export_name must contain {date} and no / or \\: %q", r.ExportName)
	case r.DateLayout == "":
		return fmt.Errorf("dependency_report.date_layout must not be empty")
	}
	return nil
}

// validFileNamePattern reports whether a file name pattern has {date} and no path separator.
func validFileNamePattern(pattern string) bool {
	return strings.Contains(pattern, "{date}") && !strings.ContainsAny(pattern, `/\`)
}

// validateEmail rejects a negative poll interval or log preview length and checks each email service.
func validateEmail(e EmailConfig) error {
	if e.PollingInterval < 0 {
		return fmt.Errorf("email.polling_interval must not be negative, got %d", e.PollingInterval)
	}
	if err := requirePositive(namedDuration{key: keyEmailTimeout, value: e.Timeout}); err != nil {
		return err
	}
	if e.LogPreviewLength < 0 {
		return fmt.Errorf("email.log_preview_length must not be negative, got %d", e.LogPreviewLength)
	}
	for _, service := range e.Services {
		if err := validateService(service); err != nil {
			return err
		}
	}
	return nil
}

// validateService checks the sender and the extractor of one email service. Each error names the service and the key.
func validateService(service ServiceConfig) error {
	c := service.Config
	// An empty email_from matches every sender, because strings.Contains(from, "") is true.
	if c.EmailFrom == "" {
		return fmt.Errorf("service %q: email_from is required", service.Name)
	}
	switch c.EffectiveExtractor() {
	case ExtractorPattern:
		if c.CodePattern == "" {
			return fmt.Errorf("service %q: extractor %s requires code_pattern", service.Name, ExtractorPattern)
		}
	case ExtractorMarker:
		if len(c.CodeMarkers) == 0 {
			return fmt.Errorf("service %q: extractor %s requires code_markers", service.Name, ExtractorMarker)
		}
	default:
		return fmt.Errorf("service %q: extractor %q must be %s or %s", service.Name, c.Extractor, ExtractorPattern, ExtractorMarker)
	}
	if err := validateRegexp(service.Name, "code_pattern", c.CodePattern); err != nil {
		return err
	}
	for _, candidate := range c.CodeCandidates {
		if err := validateRegexp(service.Name, "code_candidates", candidate); err != nil {
			return err
		}
	}
	return nil
}

// validateRegexp compiles an optional regex and names the service and key when it is invalid.
func validateRegexp(service, key, expression string) error {
	if expression == "" {
		return nil
	}
	if _, err := regexp.Compile(expression); err != nil {
		return fmt.Errorf("service %q: %s: %w", service, key, err)
	}
	return nil
}

// validateHooks rejects a negative body cap or invalid token header of a webhook hook.
// Each error names the hook and the key.
func validateHooks(hooks []WebhookConfig) error {
	for i := range hooks {
		hook := &hooks[i]
		if err := validateHookMetadata(hook); err != nil {
			return err
		}
		if hook.Config.MaxBodyBytes < 0 {
			return fmt.Errorf("hook.%s.config.max_body_bytes must not be negative, got %d", hook.Name, hook.Config.MaxBodyBytes)
		}
		if strings.ContainsAny(hook.Config.TokenHeader, " \t") {
			return fmt.Errorf("hook.%s.config.token_header must be a header name without spaces", hook.Name)
		}
	}
	return nil
}

// validateHookMetadata checks the metadata lookup of one hook, then fills its defaults.
func validateHookMetadata(hook *WebhookConfig) error {
	m := hook.Config.Metadata
	if m == nil {
		return nil
	}
	if err := validateMetadataFields(hook.Name, m); err != nil {
		return err
	}
	applyMetadataDefaults(m)
	return nil
}

// validateMetadataFields rejects an unsupported provider, an empty API key or TMDB token, and a negative timeout, poster width or plot length. The error names the hook and the key.
func validateMetadataFields(hookName string, m *MetadataConfig) error {
	if m.Provider != "omdb" {
		return fmt.Errorf("hook.%s.config.metadata.provider must be omdb", hookName)
	}
	if strings.TrimSpace(m.APIKey) == "" {
		return fmt.Errorf("hook.%s.config.metadata.api_key must not be empty", hookName)
	}
	if m.Timeout < 0 {
		return fmt.Errorf("hook.%s.config.metadata.timeout must not be negative", hookName)
	}
	if m.PosterWidth != nil && *m.PosterWidth < 0 {
		return fmt.Errorf("hook.%s.config.metadata.poster_width must not be negative, got %d", hookName, *m.PosterWidth)
	}
	if m.PlotMaxChars != nil && *m.PlotMaxChars < 0 {
		return fmt.Errorf("hook.%s.config.metadata.plot_max_chars must not be negative, got %d", hookName, *m.PlotMaxChars)
	}
	if m.TMDB != nil && strings.TrimSpace(m.TMDB.AccessToken) == "" {
		return fmt.Errorf("hook.%s.config.metadata.tmdb.access_token must not be empty", hookName)
	}
	return nil
}

// applyMetadataDefaults fills the timeout, base URLs, poster width and plot length that the metadata lookup leaves unset.
func applyMetadataDefaults(m *MetadataConfig) {
	if m.Timeout == 0 {
		m.Timeout = DefaultMetadataTimeout
	}
	if m.BaseURL == "" {
		m.BaseURL = DefaultMetadataBaseURL
	}
	if m.PosterWidth == nil {
		m.PosterWidth = intPtr(DefaultMetadataPosterWidth)
	}
	if m.PlotMaxChars == nil {
		m.PlotMaxChars = intPtr(DefaultMetadataPlotMaxChars)
	}
	if m.TMDB != nil && m.TMDB.BaseURL == "" {
		m.TMDB.BaseURL = DefaultTMDBBaseURL
	}
}

// intPtr returns a pointer to a copy of v.
func intPtr(v int) *int {
	return &v
}
