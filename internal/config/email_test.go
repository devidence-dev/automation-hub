package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEffectiveDefaults(t *testing.T) {
	strip := false
	tests := []struct {
		name string
		got  any
		want any
	}{
		{"polling interval unset", EmailConfig{}.EffectivePollingInterval(), 60 * time.Second},
		{"polling interval set", EmailConfig{PollingInterval: 20}.EffectivePollingInterval(), 20 * time.Second},
		{"email timeout unset", EmailConfig{}.EffectiveTimeout(), 30 * time.Second},
		{"email timeout set", EmailConfig{Timeout: 12 * time.Second}.EffectiveTimeout(), 12 * time.Second},
		{"preview unset", EmailConfig{}.EffectiveLogPreviewLength(), 200},
		{"preview set", EmailConfig{LogPreviewLength: 50}.EffectiveLogPreviewLength(), 50},
		{"extractor unset", ServiceProcessorConfig{}.EffectiveExtractor(), ExtractorPattern},
		{"extractor set", ServiceProcessorConfig{Extractor: ExtractorMarker}.EffectiveExtractor(), ExtractorMarker},
		{"not found unset", ServiceProcessorConfig{}.EffectiveNotFoundText(), "Not found"},
		{"not found set", ServiceProcessorConfig{NotFoundText: "No code in email"}.EffectiveNotFoundText(), "No code in email"},
		{"strip unset", ServiceProcessorConfig{}.EffectiveStripMIMEHeaders(), true},
		{"strip false", ServiceProcessorConfig{StripMIMEHeaders: &strip}.EffectiveStripMIMEHeaders(), false},
		{"body cap unset", WebhookProcessorConfig{}.EffectiveMaxBodyBytes(), int64(1048576)},
		{"body cap set", WebhookProcessorConfig{MaxBodyBytes: 1024}.EffectiveMaxBodyBytes(), int64(1024)},
		{"token header unset", WebhookProcessorConfig{}.EffectiveTokenHeader(), DefaultWebhookTokenHeader},
		{"token header set", WebhookProcessorConfig{TokenHeader: "X-Custom-Token"}.EffectiveTokenHeader(), "X-Custom-Token"}, //nolint:gosec // G101 false positive: HTTP header name, not a credential
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !reflect.DeepEqual(tt.got, tt.want) {
				t.Errorf("got %v (%T), want %v (%T)", tt.got, tt.got, tt.want, tt.want)
			}
		})
	}
}

func TestLoad_NegativePollingInterval(t *testing.T) {
	_, err := loadYAML(t, "email:\n  polling_interval: -5\n")
	if err == nil || !strings.Contains(err.Error(), "email.polling_interval") {
		t.Fatalf("error = %v, want one naming email.polling_interval", err)
	}
}

func TestLoad_NegativeMaxBodyBytes(t *testing.T) {
	content := "hook:\n  - name: qbittorrent\n    path: /webhook/qbittorrent\n    config:\n      max_body_bytes: -1\n"
	_, err := loadYAML(t, content)
	if err == nil || !strings.Contains(err.Error(), "hook.qbittorrent.config.max_body_bytes") {
		t.Fatalf("error = %v, want one naming hook.qbittorrent.config.max_body_bytes", err)
	}
}

func TestLoad_WebhookTokenHeaderValidation(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		wantErr string
	}{
		{name: "valid custom header", header: "X-My-Token"},
		{name: "empty header uses default", header: ""},
		{name: "header with space rejected", header: "X My Token", wantErr: "hook.qbittorrent.config.token_header"},
		{name: "header with tab rejected", header: "X\tToken", wantErr: "hook.qbittorrent.config.token_header"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := "hook:\n  - name: qbittorrent\n    path: /webhook/qbittorrent\n    config:\n      token_header: \"" + tt.header + "\"\n"
			_, err := loadYAML(t, content)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one naming %s", err, tt.wantErr)
			}
		})
	}
}

func TestLoad_EmailDefaults(t *testing.T) {
	cfg, err := loadYAML(t, "email:\n  host: imap.example.com\n")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := cfg.Email.EffectivePollingInterval(); got != 60*time.Second {
		t.Errorf("poll interval = %s, want 60s", got)
	}
	if got := cfg.Email.Timeout; got != 30*time.Second {
		t.Errorf("timeout = %s, want 30s", got)
	}
	if got := cfg.Email.EffectiveLogPreviewLength(); got != 200 {
		t.Errorf("log preview = %d, want 200", got)
	}
}

func TestLoad_EmailTimeoutValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		want    time.Duration
		wantErr string
	}{
		{name: "valid duration", yaml: "email:\n  timeout: \"15s\"\n", want: 15 * time.Second},
		{name: "bare integer rejected", yaml: "email:\n  timeout: 15\n", wantErr: "email.timeout"},
		{name: "zero rejected", yaml: "email:\n  timeout: \"0s\"\n", wantErr: "email.timeout"},
		{name: "negative rejected", yaml: "email:\n  timeout: \"-5s\"\n", wantErr: "email.timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadYAML(t, tt.yaml)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Email.Timeout != tt.want {
				t.Errorf("timeout = %s, want %s", cfg.Email.Timeout, tt.want)
			}
		})
	}
}

func TestValidateEmailServices(t *testing.T) {
	const from = "        email_from: noreply@example.com\n"
	tests := []struct {
		name    string
		setting string // email-level key, indented under email:
		service string
		wantErr string
	}{
		{
			name:    "invalid pattern names the service",
			service: "    - name: github\n      config:\n" + from + "        code_pattern: \"[invalid regex (\"\n",
			wantErr: `service "github"`,
		},
		{
			name:    "unknown extractor names the value",
			service: "    - name: perplexity\n      config:\n" + from + "        extractor: regex\n",
			wantErr: `"regex"`,
		},
		{
			name:    "marker without markers names the service",
			service: "    - name: perplexity\n      config:\n" + from + "        extractor: marker\n",
			wantErr: `service "perplexity"`,
		},
		{
			name:    "invalid candidate names the service",
			service: "    - name: perplexity\n      config:\n" + from + "        extractor: marker\n        code_markers: [\"directly:\"]\n        code_candidates: [\"(\"]\n",
			wantErr: `service "perplexity"`,
		},
		{
			name:    "missing email_from names the service",
			service: "    - name: github\n      config:\n        telegram_chat_id: \"1\"\n",
			wantErr: `service "github": email_from`,
		},
		{
			name:    "empty email_from names the service",
			service: "    - name: github\n      config:\n        email_from: \"\"\n",
			wantErr: `service "github": email_from`,
		},
		{
			name:    "negative log preview length names the key",
			setting: "  log_preview_length: -1\n",
			wantErr: "email.log_preview_length",
		},
		{
			name:    "zero log preview length means the default",
			setting: "  log_preview_length: 0\n",
		},
		{
			name:    "marker without code_pattern loads",
			service: "    - name: perplexity\n      config:\n" + from + "        extractor: marker\n        code_markers: [\"directly:\"]\n",
		},
		{
			name:    "pattern without code_pattern fails naming service and key",
			service: "    - name: github\n      config:\n" + from + "        email_subject: [\"code\"]\n",
			wantErr: `service "github": extractor pattern requires code_pattern`,
		},
		{
			name: "minimal service loads with defaults",
			service: "    - name: github\n      config:\n        email_from: noreply@github.com\n" +
				"        email_subject: [\"verification code\"]\n        telegram_chat_id: \"1\"\n" +
				"        telegram_message: \"Code: %s\"\n        code_pattern: \"\\\\b\\\\d{6}\\\\b\"\n",
		},
		{
			name: "legacy mark_as_read key loads without error",
			service: "    - name: github\n      config:\n        email_from: noreply@github.com\n" +
				"        email_subject: [\"verification code\"]\n        telegram_chat_id: \"1\"\n" +
				"        telegram_message: \"Code: %s\"\n        code_pattern: \"\\\\b\\\\d{6}\\\\b\"\n" +
				"        mark_as_read: false\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAML(t, "email:\n"+tt.setting+"  services:\n"+tt.service)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one containing %s", err, tt.wantErr)
			}
		})
	}
}

// TestLoad_MigratedEmailServices loads the CONFIG_YAML migration of task 6.1 and checks the resolved
// extractor settings of cloudflare and perplexity.
func TestLoad_MigratedEmailServices(t *testing.T) {
	content := `email:
  services:
    - name: "cloudflare"
      config:
        email_from: "noreply@notify.cloudflare.com"
        email_subject: ["devidence.dev"]
        telegram_chat_id: "1"
        telegram_message: "🛡️ Cloudflare App Code: \n` + "```%s```" + `"
        strip_mime_headers: false
        code_pattern: "\\b\\d{6}\\b"
    - name: "perplexity"
      config:
        email_from: "team@mail.perplexity.ai"
        email_subject: ["Sign in to Perplexity"]
        telegram_chat_id: "2"
        telegram_message: "🔮 Perplexity Code: ` + "```%s```" + `"
        extractor: marker
        code_markers: ["directly:", "directamente:"]
        code_candidates: ["\\b(\\d{5,6})\\b", "\\b([a-zA-Z0-9]+-[a-zA-Z0-9]+)\\b"]
        code_pattern: "(?:\\d{5,6}|[a-zA-Z0-9]+-[a-zA-Z0-9]+)"
`
	cfg, err := loadYAML(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Email.Services) != 2 {
		t.Fatalf("services = %d, want 2", len(cfg.Email.Services))
	}
	cloudflare := cfg.Email.Services[0].Config
	if got := cloudflare.EffectiveExtractor(); got != ExtractorPattern {
		t.Errorf("cloudflare extractor = %q, want pattern", got)
	}
	if got := cloudflare.CodePattern; got != `\b\d{6}\b` {
		t.Errorf("cloudflare code pattern = %q", got)
	}
	if cloudflare.EffectiveStripMIMEHeaders() {
		t.Error("cloudflare keeps its MIME headers, want strip_mime_headers false")
	}
	perplexity := cfg.Email.Services[1].Config
	if got := perplexity.EffectiveExtractor(); got != ExtractorMarker {
		t.Errorf("perplexity extractor = %q, want marker", got)
	}
	if want := []string{"directly:", "directamente:"}; !reflect.DeepEqual(perplexity.CodeMarkers, want) {
		t.Errorf("perplexity markers = %q, want %q", perplexity.CodeMarkers, want)
	}
	wantCandidates := []string{`\b(\d{5,6})\b`, `\b([a-zA-Z0-9]+-[a-zA-Z0-9]+)\b`}
	if !reflect.DeepEqual(perplexity.CodeCandidates, wantCandidates) {
		t.Errorf("perplexity candidates = %q, want %q", perplexity.CodeCandidates, wantCandidates)
	}
	if want := `(?:\d{5,6}|[a-zA-Z0-9]+-[a-zA-Z0-9]+)`; perplexity.CodePattern != want {
		t.Errorf("perplexity code pattern = %q, want %q", perplexity.CodePattern, want)
	}
	if !perplexity.EffectiveStripMIMEHeaders() {
		t.Error("perplexity strips headers by default, got strip_mime_headers false")
	}
}

// TestLoad_ExampleEmailServices checks that the shipped example resolves the task 6.1 keys, so the
// example and the migration cannot drift apart unnoticed.
func TestLoad_ExampleEmailServices(t *testing.T) {
	cfg := loadExampleConfig(t)
	byName := make(map[string]ServiceProcessorConfig, len(cfg.Email.Services))
	for _, service := range cfg.Email.Services {
		byName[service.Name] = service.Config
	}

	cloudflare, ok := byName["cloudflare"]
	if !ok {
		t.Fatal("example has no cloudflare service")
	}
	if cloudflare.EffectiveStripMIMEHeaders() {
		t.Error("cloudflare strips its MIME headers, want strip_mime_headers false")
	}
	if got := cloudflare.CodePattern; got != `\b\d{6}\b` {
		t.Errorf("cloudflare code pattern = %q, want %q", got, `\b\d{6}\b`)
	}

	perplexity, ok := byName["perplexity"]
	if !ok {
		t.Fatal("example has no perplexity service")
	}
	if got := perplexity.EffectiveExtractor(); got != ExtractorMarker {
		t.Errorf("perplexity extractor = %q, want marker", got)
	}
	if want := []string{"directly:", "directamente:"}; !reflect.DeepEqual(perplexity.CodeMarkers, want) {
		t.Errorf("perplexity markers = %q, want %q", perplexity.CodeMarkers, want)
	}
	wantCandidates := []string{`\b(\d{5,6})\b`, `\b([a-zA-Z0-9]+-[a-zA-Z0-9]+)\b`}
	if !reflect.DeepEqual(perplexity.CodeCandidates, wantCandidates) {
		t.Errorf("perplexity candidates = %q, want %q", perplexity.CodeCandidates, wantCandidates)
	}
	if want := `(?:\d{5,6}|[a-zA-Z0-9]+-[a-zA-Z0-9]+)`; perplexity.CodePattern != want {
		t.Errorf("perplexity fallback pattern = %q, want %q", perplexity.CodePattern, want)
	}
}
