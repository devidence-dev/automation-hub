package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestLoadSuccess(t *testing.T) {
	// Create a temporary directory for test configs
	tmpDir, err := os.MkdirTemp("", "config_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	configContent := `
server:
  address: ":8080"
email:
  host: "imap.example.com"
  port: 993
  username: "user@example.com"
  password: "secretpassword"
  polling_interval: 30
  services:
    - name: "cloudflare"
      config:
        email_from: "no-reply@cloudflare.com"
        email_subject: ["Verification Code"]
        telegram_chat_id: "123456"
        telegram_message: "Code: %s"
        code_pattern: "\\b\\d{6}\\b"
telegram:
  bot_token: "test_bot_token"
hook:
  - name: "qbittorrent"
    path: "/webhook/qbittorrent"
    config:
      telegram_chat_id: "123456"
      telegram_message: "Downloaded: %s"
`
	configFilePath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configFilePath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write test config file: %v", err)
	}

	viper.Reset()
	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(tmpDir)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() returned unexpected error: %v", err)
	}

	if cfg.Server.Address != ":8080" {
		t.Errorf("Expected Server.Address :8080, got %s", cfg.Server.Address)
	}
	if cfg.Email.Host != "imap.example.com" {
		t.Errorf("Expected Email.Host imap.example.com, got %s", cfg.Email.Host)
	}
	if cfg.Email.Port != 993 {
		t.Errorf("Expected Email.Port 993, got %d", cfg.Email.Port)
	}
	if len(cfg.Email.Services) != 1 {
		t.Fatalf("Expected 1 service, got %d", len(cfg.Email.Services))
	}
	if cfg.Email.Services[0].Name != "cloudflare" {
		t.Errorf("Expected service name cloudflare, got %s", cfg.Email.Services[0].Name)
	}
	if cfg.Telegram.BotToken != "test_bot_token" {
		t.Errorf("Expected Telegram.BotToken test_bot_token, got %s", cfg.Telegram.BotToken)
	}
	if len(cfg.Hook) != 1 {
		t.Fatalf("Expected 1 hook, got %d", len(cfg.Hook))
	}
	if cfg.Hook[0].Name != "qbittorrent" {
		t.Errorf("Expected hook name qbittorrent, got %s", cfg.Hook[0].Name)
	}
}

func TestLoadErrorMissingConfig(t *testing.T) {
	// Search only an empty directory: Load() also checks /app, which is the
	// repo when tests run in Docker and may contain a real configs/config.yaml.
	viper.Reset()

	_, err := loadFrom([]string{t.TempDir()})
	if err == nil {
		t.Error("Expected error when config file does not exist, got nil")
	}
}

func TestLoadInvalidYaml(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config_invalid_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	invalidContent := `
server:
  address: :8080
email:
  invalid_yaml: [unclosed bracket
`
	if err := os.WriteFile(filepath.Join(tmpDir, "config.yaml"), []byte(invalidContent), 0600); err != nil {
		t.Fatalf("Failed to write invalid config file: %v", err)
	}

	viper.Reset()
	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(tmpDir)

	_, err = Load()
	if err == nil {
		t.Error("Expected error for invalid YAML syntax, got nil")
	}
}

func TestValidateBotCommands(t *testing.T) {
	tests := []struct {
		name      string
		workflows []WorkflowCommandConfig
		restarts  []RestartCommandConfig
		jobs      []JobCommandConfig
		wantErr   bool
	}{
		{name: "valid workflow", workflows: []WorkflowCommandConfig{{Command: "run_cleanup"}}},
		{name: "valid restart", restarts: []RestartCommandConfig{{Command: "restart_runner"}}},
		{name: "invalid characters", workflows: []WorkflowCommandConfig{{Command: "run-cleanup"}}, wantErr: true},
		{name: "duplicate within workflows", workflows: []WorkflowCommandConfig{{Command: "run_cleanup"}, {Command: "run_cleanup"}}, wantErr: true},
		{
			name:      "duplicate across workflows and restarts",
			workflows: []WorkflowCommandConfig{{Command: "run_cleanup"}},
			restarts:  []RestartCommandConfig{{Command: "run_cleanup"}},
			wantErr:   true,
		},
		{name: "valid job", jobs: []JobCommandConfig{{Command: "run_dependency_report"}}},
		{
			name:      "duplicate across workflows and jobs",
			workflows: []WorkflowCommandConfig{{Command: "run_check_updates"}},
			jobs:      []JobCommandConfig{{Command: "run_check_updates"}},
			wantErr:   true,
		},
		{
			name:     "duplicate across restarts and jobs",
			restarts: []RestartCommandConfig{{Command: "restart_runner"}},
			jobs:     []JobCommandConfig{{Command: "restart_runner"}},
			wantErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateBotCommands(tt.workflows, tt.restarts, tt.jobs, nil); (err != nil) != tt.wantErr {
				t.Errorf("validateBotCommands() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateSchedules(t *testing.T) {
	tests := []struct {
		name     string
		workflow WorkflowCommandConfig
		job      JobCommandConfig
		wantErr  []string
	}{
		{name: "job schedule accepted", job: JobCommandConfig{Command: "run_dependency_report", Schedule: "0 9 * * 1"}},
		{name: "job four fields rejected", job: JobCommandConfig{Command: "run_dependency_report", Schedule: "0 9 * *"}, wantErr: []string{"run_dependency_report", "0 9 * *"}},
		{name: "weekday list accepted", workflow: WorkflowCommandConfig{Command: "run_check_updates", Schedule: "0 9 * * 1,3,5"}},
		{name: "empty schedule accepted", workflow: WorkflowCommandConfig{Command: "run_cleanup"}},
		{name: "four fields rejected", workflow: WorkflowCommandConfig{Command: "run_cleanup", Schedule: "0 9 * *"}, wantErr: []string{"run_cleanup", "0 9 * *"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertScheduleError(t, validateSchedules([]WorkflowCommandConfig{tt.workflow}, []JobCommandConfig{tt.job}), tt.wantErr)
		})
	}
}

// assertScheduleError requires no error when wantErr is empty, else an error containing each wantErr text.
func assertScheduleError(t *testing.T, err error, wantErr []string) {
	t.Helper()
	if len(wantErr) == 0 {
		if err != nil {
			t.Fatalf("validateSchedules() error = %v, want nil", err)
		}
		return
	}
	if err == nil {
		t.Fatal("validateSchedules() error = nil, want error")
	}
	for _, want := range wantErr {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// loadExampleConfig loads configs/config.yaml.example with its placeholders filled, as TestLoadExampleConfig does.
func loadExampleConfig(t *testing.T) *Config {
	t.Helper()
	example, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.yaml.example"))
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}
	filled := regexp.MustCompile(`\{\{[A-Z_]+\}\}`).ReplaceAll(example, []byte("123"))
	filled = bytes.ReplaceAll(filled, []byte("${DEPENDENCY_REPORT_FORKS}"), []byte(`["devidence-dev/discord-tts-bot"]`))
	filled = regexp.MustCompile(`\$\{[A-Z_]+\}`).ReplaceAll(filled, []byte("123"))

	cfg, err := loadYAML(t, string(filled))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return cfg
}

// loadYAML writes content as config.yaml in a temp dir and loads it.
func loadYAML(t *testing.T, content string) (*Config, error) {
	t.Helper()
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "config.yaml"), []byte(content), 0600); err != nil { //nolint:gosec // G703 false positive: tmpDir comes from t.TempDir()
		t.Fatalf("write config: %v", err)
	}
	viper.Reset()
	return loadFrom([]string{tmpDir})
}

func TestLoadJobsAndDependencyReport(t *testing.T) {
	const jobsOnly = `
jobs:
  - command: "run_dependency_report"
    namespace: "internal-apps"
    cronjob: "dependency-report"
    schedule: "0 9 * * 1"
    allowed_chat_ids: ["123"]
`
	const report = `
dependency_report:
  webhook_token: "tok"
  telegram_chat_id: "456"
  forks: %s
`
	tests := []struct {
		name      string
		content   string
		wantErr   string
		wantJobs  int
		wantForks []string
	}{
		{name: "jobs-only config accepted", content: jobsOnly, wantJobs: 1},
		{name: "duplicate across types rejected", wantErr: "run_dependency_report", content: jobsOnly + `
workflows:
  - command: "run_dependency_report"
`},
		{name: "invalid job schedule rejected", wantErr: "0 9 * *", content: `
jobs:
  - {command: "run_dependency_report", namespace: "ns", cronjob: "cj", schedule: "0 9 * *"}
`},
		{name: "job without cronjob rejected", wantErr: "namespace and cronjob", content: `
jobs:
  - {command: "run_dependency_report", namespace: "ns"}
`},
		{name: "unquoted JSON array is a list", content: strings.Replace(report, "%s", `["devidence-dev/a", "devidence-dev/b"]`, 1), wantForks: []string{"devidence-dev/a", "devidence-dev/b"}},
		{name: "quoted array is rejected", wantErr: "forks", content: strings.Replace(report, "%s", `'["devidence-dev/a", "devidence-dev/b"]'`, 1)},
		{name: "quoted plain string is rejected", wantErr: "forks", content: strings.Replace(report, "%s", `"devidence-dev/a"`, 1)},
		{name: "missing token rejected", wantErr: "webhook_token", content: "dependency_report:\n  telegram_chat_id: \"456\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJobsAndReportLoad(t, tt.content, tt.wantErr, tt.wantJobs, tt.wantForks)
		})
	}
}

// assertJobsAndReportLoad loads content and checks either the error it must
// contain (wantErr) or the number of jobs and the forks of the report section.
func assertJobsAndReportLoad(t *testing.T, content, wantErr string, wantJobs int, wantForks []string) {
	t.Helper()
	cfg, err := loadYAML(t, content)
	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("Load() error = %v, want it to contain %q", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Jobs) != wantJobs {
		t.Errorf("jobs = %d, want %d", len(cfg.Jobs), wantJobs)
	}
	if wantJobs > 0 && cfg.DependencyReport != nil {
		t.Errorf("DependencyReport = %+v, want nil when the section is absent", cfg.DependencyReport)
	}
	if wantForks != nil && !reflect.DeepEqual(cfg.DependencyReport.Forks, wantForks) {
		t.Errorf("forks = %v, want %v", cfg.DependencyReport.Forks, wantForks)
	}
}

// TestLoadExampleConfig keeps configs/config.yaml.example loadable. Its
// {{PLACEHOLDER}} values are filled with a dummy value first, since they are
// not valid YAML until replaced. The ${INFISICAL_REFERENCE} values are
// substituted by Infisical in production: the forks one becomes a JSON array.
func TestLoadExampleConfig(t *testing.T) {
	cfg := loadExampleConfig(t)
	// run_check_updates was retired with icr (the example lists run_cleanup only).
	if len(cfg.Workflows) != 1 || cfg.Workflows[0].Command != "run_cleanup" {
		t.Errorf("workflows = %+v, want only run_cleanup", cfg.Workflows)
	}
	if len(cfg.Jobs) != 1 || cfg.Jobs[0].Schedule != "0 9 * * 1" {
		t.Errorf("jobs = %+v, want run_dependency_report with schedule 0 9 * * 1", cfg.Jobs)
	}
	if cfg.DependencyReport == nil || len(cfg.DependencyReport.Forks) != 1 {
		t.Errorf("dependency_report = %+v, want one fork", cfg.DependencyReport)
	}
	if cfg.Kubernetes.RestartOriginAnnotation != defaultRestartOriginAnnotation {
		t.Errorf("kubernetes.restart_origin_annotation = %q, want %q", cfg.Kubernetes.RestartOriginAnnotation, defaultRestartOriginAnnotation)
	}
	if cfg.DeploymentMenu == nil || cfg.DeploymentMenu.Columns != DefaultDeploymentMenuColumns || cfg.DeploymentMenu.PageSize != DefaultDeploymentMenuPageSize {
		t.Errorf("deployment_menu = %+v, want columns=%d page_size=%d", cfg.DeploymentMenu, DefaultDeploymentMenuColumns, DefaultDeploymentMenuPageSize)
	}
}

func TestLoadDefaults(t *testing.T) {
	tests := []struct {
		name         string
		content      string
		wantURL      string
		wantTimeout  time.Duration
		wantInterval time.Duration
	}{
		{name: "defaults without the sections", content: serverOnly, wantURL: "https://github.com", wantTimeout: 3 * time.Minute, wantInterval: 5 * time.Second},
		{
			name:         "overrides and trailing slash trimmed",
			content:      serverOnly + "github:\n  web_url: \"https://github.example.com/\"\nrestart_ready:\n  timeout: \"1m\"\n  poll_interval: \"2s\"\n",
			wantURL:      "https://github.example.com",
			wantTimeout:  time.Minute,
			wantInterval: 2 * time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadYAML(t, tt.content)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.GitHub.WebURL != tt.wantURL {
				t.Errorf("WebURL = %q, want %q", cfg.GitHub.WebURL, tt.wantURL)
			}
			if cfg.RestartReady.Timeout != tt.wantTimeout || cfg.RestartReady.PollInterval != tt.wantInterval {
				t.Errorf("RestartReady = %+v, want timeout %s and poll interval %s", cfg.RestartReady, tt.wantTimeout, tt.wantInterval)
			}
		})
	}
}

func TestValidateGitHubWebURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "https accepted", raw: "https://github.com"},
		{name: "http accepted", raw: "http://github.example.com"},
		{name: "no scheme rejected", raw: "github.com", wantErr: true},
		{name: "other scheme rejected", raw: "ftp://github.com", wantErr: true},
		{name: "no host rejected", raw: "https://", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGitHubWebURL(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateGitHubWebURL(%q) error = %v, wantErr %v", tt.raw, err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "github.web_url") {
				t.Errorf("error %q does not name github.web_url", err)
			}
		})
	}
}

func TestValidateRestartReady(t *testing.T) {
	tests := []struct {
		name    string
		section string
		wantErr string
	}{
		{name: "valid durations", section: "timeout: \"5s\"\n  poll_interval: \"1s\""},
		{name: "zero timeout", section: "timeout: \"0s\"", wantErr: "restart_ready.timeout"},
		{name: "poll interval longer than timeout", section: "timeout: \"5s\"\n  poll_interval: \"10s\"", wantErr: "restart_ready.poll_interval"},
		{name: "unparsable timeout", section: "timeout: \"soon\"", wantErr: "restart_ready.timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAML(t, serverOnly+"restart_ready:\n  "+tt.section+"\n")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %v, want it to name %s", err, tt.wantErr)
			}
		})
	}
}

func TestDependencyReportIgnored(t *testing.T) {
	cfg := DependencyReportConfig{Ignore: []IgnoreRule{{Repo: "o/Homelab", Paths: []string{"k/apps/off/", "k/x.yaml"}}}}
	for _, tc := range []struct {
		repo, file string
		want       bool
	}{
		{"o/homelab", "k/apps/off/values.yaml", true},
		{"o/homelab", "k/x.yaml", true},
		{"o/homelab", "k/apps/offline/values.yaml", false},
		{"o/other", "k/apps/off/values.yaml", false},
	} {
		if got := cfg.Ignored(tc.repo, tc.file); got != tc.want {
			t.Errorf("Ignored(%q, %q) = %v, want %v", tc.repo, tc.file, got, tc.want)
		}
	}
}

func TestLoadIgnoreRules(t *testing.T) {
	cfg, err := loadYAML(t, `
dependency_report:
  webhook_token: "t"
  telegram_chat_id: "1"
  ignore:
    - repo: "devidence-dev/homelab"
      paths: ["kubernetes/apps/bitwarden"]
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.DependencyReport.Ignored("devidence-dev/homelab", "kubernetes/apps/bitwarden/values.yaml") {
		t.Errorf("Ignore = %+v, want bitwarden ignored", cfg.DependencyReport.Ignore)
	}
}

func TestDeploymentConfig(t *testing.T) {
	const allowedNS = "kubernetes:\n  allowed_namespaces: [\"internal-apps\", \"infrastructure\"]\n"
	const validWatch = allowedNS + "deployment_watch:\n  telegram_chat_id: \"123456789\"\n"
	const validMenu = allowedNS + "deployment_menu:\n  allowed_chat_ids: [\"123456789\"]\n"

	t.Run("sections omitted leave pointers nil", func(t *testing.T) {
		assertSectionsOmittedNil(t, serverOnly)
	})

	t.Run("defaults applied when keys omitted", func(t *testing.T) {
		assertDefaultsApplied(t, validWatch+"deployment_menu:\n  allowed_chat_ids: [\"123456789\"]\n")
	})

	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "custom valid watch and menu",
			yaml: allowedNS + `
deployment_watch:
  telegram_chat_id: "123"
  debounce: "5s"
  rollout_timeout: "5m"
  poll_interval: "10s"
  reconnect_backoff:
    min: "2s"
    max: "30s"
deployment_menu:
  command: "pick_restart"
  description: "Restart a Deployment"
  allowed_chat_ids: []
  page_size: 10
  confirm_timeout: "1m"
`,
		},
		{
			name:    "watch without allowlist",
			yaml:    "deployment_watch:\n  telegram_chat_id: \"123\"\n",
			wantErr: "kubernetes.allowed_namespaces",
		},
		{
			name:    "watch with empty allowlist",
			yaml:    "kubernetes:\n  allowed_namespaces: []\ndeployment_watch:\n  telegram_chat_id: \"123\"\n",
			wantErr: "kubernetes.allowed_namespaces",
		},
		{
			name:    "menu with empty allowlist",
			yaml:    "kubernetes:\n  allowed_namespaces: []\ndeployment_menu:\n  allowed_chat_ids: [\"123\"]\n",
			wantErr: "kubernetes.allowed_namespaces",
		},
		{
			name:    "allowlist as string rejected",
			yaml:    "kubernetes:\n  allowed_namespaces: \"internal-apps\"\ndeployment_watch:\n  telegram_chat_id: \"123\"\n",
			wantErr: "kubernetes.allowed_namespaces",
		},
		{
			name:    "missing telegram_chat_id",
			yaml:    allowedNS + "deployment_watch:\n  debounce: \"10s\"\n",
			wantErr: "deployment_watch.telegram_chat_id",
		},
		{
			name:    "zero debounce",
			yaml:    validWatch + "  debounce: \"0s\"\n",
			wantErr: "deployment_watch.debounce",
		},
		{
			name:    "zero rollout_timeout",
			yaml:    validWatch + "  rollout_timeout: \"0s\"\n",
			wantErr: "deployment_watch.rollout_timeout",
		},
		{
			name:    "zero poll_interval",
			yaml:    validWatch + "  poll_interval: \"0s\"\n",
			wantErr: "deployment_watch.poll_interval",
		},
		{
			name:    "zero reconnect_backoff.min",
			yaml:    validWatch + "  reconnect_backoff:\n    min: \"0s\"\n",
			wantErr: "deployment_watch.reconnect_backoff.min",
		},
		{
			name:    "zero reconnect_backoff.max",
			yaml:    validWatch + "  reconnect_backoff:\n    max: \"0s\"\n",
			wantErr: "deployment_watch.reconnect_backoff.max",
		},
		{
			name:    "inverted backoff bounds",
			yaml:    validWatch + "  reconnect_backoff:\n    min: \"2m\"\n    max: \"1m\"\n",
			wantErr: "deployment_watch.reconnect_backoff.min",
		},
		{
			name:    "unparsable rollout_timeout",
			yaml:    validWatch + "  rollout_timeout: \"soon\"\n",
			wantErr: "deployment_watch.rollout_timeout",
		},
		{
			name:    "unitless debounce rejected",
			yaml:    validWatch + "  debounce: 10\n",
			wantErr: "deployment_watch.debounce",
		},
		{
			name:    "zero confirm_timeout rejected",
			yaml:    validMenu + "  confirm_timeout: \"0s\"\n",
			wantErr: "deployment_menu.confirm_timeout",
		},
		{
			name:    "unparsable confirm_timeout rejected",
			yaml:    validMenu + "  confirm_timeout: \"soon\"\n",
			wantErr: "deployment_menu.confirm_timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertDeploymentLoad(t, serverOnly+tt.yaml, tt.wantErr)
		})
	}
}

// assertSectionsOmittedNil loads content and checks that deployment_watch and deployment_menu stay nil.
func assertSectionsOmittedNil(t *testing.T, content string) {
	t.Helper()
	cfg, err := loadYAML(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.DeploymentWatch != nil || cfg.DeploymentMenu != nil {
		t.Errorf("DeploymentWatch=%+v DeploymentMenu=%+v, want both nil", cfg.DeploymentWatch, cfg.DeploymentMenu)
	}
}

// assertDefaultsApplied loads content and checks the allowlist and the defaults that fill omitted keys.
func assertDefaultsApplied(t *testing.T, content string) {
	t.Helper()
	cfg, err := loadYAML(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !reflect.DeepEqual(cfg.Kubernetes.AllowedNamespaces, []string{"internal-apps", "infrastructure"}) {
		t.Errorf("AllowedNamespaces = %v", cfg.Kubernetes.AllowedNamespaces)
	}
	w := cfg.DeploymentWatch
	if w == nil {
		t.Fatal("DeploymentWatch = nil")
	}
	if w.Debounce != 10*time.Second || w.RolloutTimeout != 10*time.Minute || w.PollInterval != 15*time.Second ||
		w.ReconnectBackoff.Min != time.Second || w.ReconnectBackoff.Max != time.Minute || w.GroupWindow != 5*time.Minute {
		t.Errorf("DeploymentWatch defaults = %+v, want 10s/10m/15s/1s..1m/5m", w)
	}
	m := cfg.DeploymentMenu
	if m == nil {
		t.Fatal("DeploymentMenu = nil")
	}
	if m.Command != "restart" || m.Columns != 2 || m.PageSize != 20 || m.ConfirmTimeout != 2*time.Minute {
		t.Errorf("DeploymentMenu defaults = %+v, want restart/2/20/2m", m)
	}
	if cfg.Kubernetes.RestartOriginAnnotation != defaultRestartOriginAnnotation {
		t.Errorf("RestartOriginAnnotation = %q, want %q", cfg.Kubernetes.RestartOriginAnnotation, defaultRestartOriginAnnotation)
	}
}

// assertDeploymentLoad loads content and checks that it fails naming wantErr, or loads cleanly when wantErr is empty.
func assertDeploymentLoad(t *testing.T, content, wantErr string) {
	t.Helper()
	_, err := loadYAML(t, content)
	if wantErr == "" {
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Load() error = %v, want it to name %s", err, wantErr)
	}
}

func TestDeploymentWatchGroupWindowDefault(t *testing.T) {
	const base = serverOnly + "kubernetes:\n  allowed_namespaces: [\"internal-apps\"]\ndeployment_watch:\n  telegram_chat_id: \"123456789\"\n"

	tests := []struct {
		name    string
		extra   string
		want    time.Duration
		wantErr string
	}{
		{name: "unset defaults to 5m", extra: "", want: 5 * time.Minute},
		{name: "custom 2m", extra: "  group_window: \"2m\"\n", want: 2 * time.Minute},
		{name: "explicit 0s kept as zero", extra: "  group_window: \"0s\"\n", want: 0},
		{name: "unitless integer fails", extra: "  group_window: 5\n", wantErr: "deployment_watch.group_window"},
		{name: "string without unit fails", extra: "  group_window: \"5\"\n", wantErr: "deployment_watch.group_window"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGroupWindowLoad(t, base+tt.extra, tt.want, tt.wantErr)
		})
	}
}

func TestDeploymentWatchGroupWindowValidation(t *testing.T) {
	const base = serverOnly + "kubernetes:\n  allowed_namespaces: [\"internal-apps\"]\ndeployment_watch:\n  telegram_chat_id: \"123456789\"\n"

	tests := []struct {
		name    string
		extra   string
		want    time.Duration
		wantErr string
	}{
		{name: "negative fails naming key", extra: "  group_window: \"-1m\"\n", wantErr: "deployment_watch.group_window"},
		{name: "zero passes", extra: "  group_window: \"0s\"\n", want: 0},
		{name: "positive passes", extra: "  group_window: \"1m\"\n", want: time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGroupWindowLoad(t, base+tt.extra, tt.want, tt.wantErr)
		})
	}
}

func assertGroupWindowLoad(t *testing.T, content string, want time.Duration, wantErr string) {
	t.Helper()
	cfg, err := loadYAML(t, content)
	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("Load() error = %v, want one naming %s", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if cfg.DeploymentWatch.GroupWindow != want {
		t.Errorf("GroupWindow = %s, want %s", cfg.DeploymentWatch.GroupWindow, want)
	}
}

func TestValidateBotCommandsMenu(t *testing.T) {
	tests := []struct {
		name      string
		workflows []WorkflowCommandConfig
		restarts  []RestartCommandConfig
		jobs      []JobCommandConfig
		menu      *DeploymentMenuConfig
		wantErr   string
	}{
		{
			name:      "valid distinct menu command",
			workflows: []WorkflowCommandConfig{{Command: "run_cleanup"}},
			restarts:  []RestartCommandConfig{{Command: "restart_runner"}},
			jobs:      []JobCommandConfig{{Command: "run_dependency_report"}},
			menu:      &DeploymentMenuConfig{Command: "restart"},
		},
		{
			name:    "invalid menu command characters",
			menu:    &DeploymentMenuConfig{Command: "restart-app"},
			wantErr: "deployment_menu.command",
		},
		{
			name:    "empty menu command rejected",
			menu:    &DeploymentMenuConfig{Command: ""},
			wantErr: "deployment_menu.command",
		},
		{
			name:     "duplicate restart_runner rejected",
			restarts: []RestartCommandConfig{{Command: "restart_runner"}},
			menu:     &DeploymentMenuConfig{Command: "restart_runner"},
			wantErr:  "deployment_menu.command",
		},
		{
			name:      "duplicate workflow command rejected",
			workflows: []WorkflowCommandConfig{{Command: "run_cleanup"}},
			menu:      &DeploymentMenuConfig{Command: "run_cleanup"},
			wantErr:   "deployment_menu.command",
		},
		{
			name:    "duplicate job command rejected",
			jobs:    []JobCommandConfig{{Command: "run_dependency_report"}},
			menu:    &DeploymentMenuConfig{Command: "run_dependency_report"},
			wantErr: "deployment_menu.command",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBotCommands(tt.workflows, tt.restarts, tt.jobs, tt.menu)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateBotCommands() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("validateBotCommands() error = %v, want it to name %s", err, tt.wantErr)
			}
		})
	}

	t.Run("full config load rejects duplicate restart_runner", func(t *testing.T) {
		_, err := loadYAML(t, serverOnly+`
kubernetes:
  allowed_namespaces: ["internal-apps"]
restarts:
  - command: "restart_runner"
    namespace: "infrastructure"
    deployment: "github-runner"
deployment_menu:
  command: "restart_runner"
`)
		if err == nil || !strings.Contains(err.Error(), "deployment_menu.command") {
			t.Errorf("Load() error = %v, want it to name deployment_menu.command", err)
		}
	})
}

type menuLayoutCase struct {
	name         string
	extraYAML    string
	wantColumns  int
	wantPageSize int
	wantErr      string
}

func TestDeploymentMenuLayoutConfig(t *testing.T) {
	const base = serverOnly + "kubernetes:\n  allowed_namespaces: [\"internal-apps\"]\ndeployment_menu:\n  allowed_chat_ids: [\"123\"]\n"

	tests := []menuLayoutCase{
		{name: "defaults columns 2 and page_size 20", wantColumns: 2, wantPageSize: 20},
		{name: "columns 1 accepted", extraYAML: "  columns: 1\n", wantColumns: 1, wantPageSize: 20},
		{name: "columns 3 accepted", extraYAML: "  columns: 3\n", wantColumns: 3, wantPageSize: 20},
		{name: "columns 0 rejected", extraYAML: "  columns: 0\n", wantErr: "deployment_menu.columns"},
		{name: "columns 4 rejected", extraYAML: "  columns: 4\n", wantErr: "deployment_menu.columns"},
		{name: "page_size 1 accepted", extraYAML: "  page_size: 1\n", wantColumns: 2, wantPageSize: 1},
		{name: "page_size 40 accepted", extraYAML: "  page_size: 40\n", wantColumns: 2, wantPageSize: 40},
		{name: "page_size 0 rejected", extraYAML: "  page_size: 0\n", wantErr: "deployment_menu.page_size"},
		{name: "page_size 41 rejected", extraYAML: "  page_size: 41\n", wantErr: "deployment_menu.page_size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertMenuLayoutCase(t, base+tt.extraYAML, tt)
		})
	}
}

func assertMenuLayoutCase(t *testing.T, content string, tt menuLayoutCase) {
	t.Helper()
	cfg, err := loadYAML(t, content)
	if tt.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Fatalf("Load() error = %v, want it to name %s", err, tt.wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if cfg.DeploymentMenu.Columns != tt.wantColumns || cfg.DeploymentMenu.PageSize != tt.wantPageSize {
		t.Errorf("DeploymentMenu layout = (columns=%d, page_size=%d), want (%d, %d)",
			cfg.DeploymentMenu.Columns, cfg.DeploymentMenu.PageSize, tt.wantColumns, tt.wantPageSize)
	}
}

type restartOriginAnnotationCase struct {
	name    string
	yaml    string
	wantKey string
	wantErr string
}

func TestRestartOriginAnnotationConfig(t *testing.T) {
	longName := strings.Repeat("a", 64)
	longLabel := strings.Repeat("a", 64)

	tests := []restartOriginAnnotationCase{
		{
			name:    "default when omitted",
			yaml:    serverOnly,
			wantKey: "automation-hub.devidence.dev/restart-origin",
		},
		{
			name:    "valid custom key with DNS prefix",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"ops.example.com/origin\"\n",
			wantKey: "ops.example.com/origin",
		},
		{
			name:    "valid key without prefix",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"restart-origin_1.0\"\n",
			wantKey: "restart-origin_1.0",
		},
		{
			name:    "empty key rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "uppercase prefix rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"Ops.Example.com/origin\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "multiple slashes rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"a/b/c\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "empty prefix before slash rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"/origin\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "empty name after slash rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"ops.example.com/\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "space in name rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"ops.example.com/bad name\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "name longer than 63 chars rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"ops.example.com/" + longName + "\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
		{
			name:    "prefix DNS label longer than 63 chars rejected",
			yaml:    serverOnly + "kubernetes:\n  restart_origin_annotation: \"" + longLabel + ".example.com/origin\"\n",
			wantErr: "kubernetes.restart_origin_annotation",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRestartOriginAnnotationCase(t, tt)
		})
	}
}

func assertRestartOriginAnnotationCase(t *testing.T, tt restartOriginAnnotationCase) {
	t.Helper()
	cfg, err := loadYAML(t, tt.yaml)
	if tt.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Fatalf("Load() error = %v, want it to name %s", err, tt.wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if cfg.Kubernetes.RestartOriginAnnotation != tt.wantKey {
		t.Errorf("RestartOriginAnnotation = %q, want %q", cfg.Kubernetes.RestartOriginAnnotation, tt.wantKey)
	}
}

type applicationWatchConfigCase struct {
	name          string
	yaml          string
	wantNil       bool
	wantNamespace string
	wantChatID    string
	wantErr       string
}

func TestApplicationWatchConfig(t *testing.T) {
	tests := []applicationWatchConfigCase{
		{
			name:    "absent section leaves ApplicationWatch nil",
			yaml:    serverOnly,
			wantNil: true,
		},
		{
			name:          "default namespace argocd when only telegram_chat_id is set",
			yaml:          serverOnly + "application_watch:\n  telegram_chat_id: \"123456789\"\n",
			wantNamespace: "argocd",
			wantChatID:    "123456789",
		},
		{
			name:          "custom namespace preserved",
			yaml:          serverOnly + "application_watch:\n  namespace: \"gitops\"\n  telegram_chat_id: \"123456789\"\n",
			wantNamespace: "gitops",
			wantChatID:    "123456789",
		},
		{
			name:    "explicit empty namespace rejected",
			yaml:    serverOnly + "application_watch:\n  namespace: \"\"\n  telegram_chat_id: \"123456789\"\n",
			wantErr: "application_watch.namespace",
		},
		{
			name:    "missing telegram_chat_id rejected naming key",
			yaml:    serverOnly + "application_watch:\n  namespace: \"argocd\"\n",
			wantErr: "application_watch.telegram_chat_id",
		},
		{
			name:    "unknown placeholder {cluster} in application.degraded rejected",
			yaml:    serverOnly + "application_watch:\n  telegram_chat_id: \"123456789\"\nmessages:\n  application:\n    degraded: \"Degraded {namespace}/{application} on {cluster}{revision_line}\"\n",
			wantErr: "application.degraded",
		},
		{
			name:          "valid override of application.degraded loads",
			yaml:          serverOnly + "application_watch:\n  telegram_chat_id: \"123456789\"\nmessages:\n  application:\n    degraded: \"App {application} in {namespace} degraded{revision_line}\"\n",
			wantNamespace: "argocd",
			wantChatID:    "123456789",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertApplicationWatchConfigCase(t, tt)
		})
	}
}

func assertApplicationWatchConfigCase(t *testing.T, tt applicationWatchConfigCase) {
	t.Helper()
	cfg, err := loadYAML(t, tt.yaml)
	if tt.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Fatalf("Load() error = %v, want it to name %s", err, tt.wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if tt.wantNil {
		if cfg.ApplicationWatch != nil {
			t.Errorf("ApplicationWatch = %+v, want nil", cfg.ApplicationWatch)
		}
		return
	}
	if cfg.ApplicationWatch == nil {
		t.Fatal("ApplicationWatch = nil, want non-nil")
	}
	if cfg.ApplicationWatch.Namespace != tt.wantNamespace || cfg.ApplicationWatch.TelegramChatID != tt.wantChatID {
		t.Errorf("ApplicationWatch = %+v, want namespace=%q chat=%q",
			cfg.ApplicationWatch, tt.wantNamespace, tt.wantChatID)
	}
}
