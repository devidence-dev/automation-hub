package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"automation-hub/internal/httpx"
)

const validEmailRoutingSyncYAML = `
server:
  address: ":8080"
email_routing_sync:
  schedule: "*/15 * * * *"
  telegram_chat_id: "123456"
  lldap:
    url: "http://lldap.apps.svc.cluster.local:17170/"
    username: "cf-sync"
    password: "dummy"
  cloudflare:
    account_id: "acc123"
    api_token: "dummy"
`

func TestEmailRoutingSyncDisabledWhenOmitted(t *testing.T) {
	cfg, err := loadYAML(t, serverOnly)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.EmailRoutingSync != nil {
		t.Fatalf("EmailRoutingSync = %+v, want nil when section is omitted", cfg.EmailRoutingSync)
	}
}

func TestEmailRoutingSyncDefaults(t *testing.T) {
	cfg, err := loadYAML(t, validEmailRoutingSyncYAML)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	s := cfg.EmailRoutingSync
	if s == nil {
		t.Fatal("EmailRoutingSync = nil, want populated config")
	}
	if !reflect.DeepEqual(s.ExcludeUsers, []string{"admin", "authelia"}) {
		t.Errorf("ExcludeUsers = %v, want [admin authelia]", s.ExcludeUsers)
	}
	if s.WarnThreshold != DefaultEmailRoutingWarnThreshold {
		t.Errorf("WarnThreshold = %d, want %d", s.WarnThreshold, DefaultEmailRoutingWarnThreshold)
	}
	if s.LLDAP.URL != "http://lldap.apps.svc.cluster.local:17170" {
		t.Errorf("LLDAP.URL = %q, want trailing slash trimmed", s.LLDAP.URL)
	}
	if s.Cloudflare.APIURL != DefaultCloudflareAPIURL {
		t.Errorf("Cloudflare.APIURL = %q, want %q", s.Cloudflare.APIURL, DefaultCloudflareAPIURL)
	}
	wantLLDAP := httpx.Settings{
		Timeout: 15 * time.Second, DialTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		KeepAlive: 30 * time.Second, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second,
	}
	if got := s.LLDAP.HTTP.Settings(); got != wantLLDAP {
		t.Errorf("LLDAP.HTTP = %+v, want %+v", got, wantLLDAP)
	}
	if s.LLDAP.HTTP.MaxResponseBytes != httpx.DefaultMaxResponseBytes {
		t.Errorf("LLDAP.HTTP.MaxResponseBytes = %d, want %d", s.LLDAP.HTTP.MaxResponseBytes, httpx.DefaultMaxResponseBytes)
	}
	wantCF := httpx.Settings{
		Timeout: 30 * time.Second, DialTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		KeepAlive: 30 * time.Second, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second,
	}
	if got := s.Cloudflare.HTTP.Settings(); got != wantCF {
		t.Errorf("Cloudflare.HTTP = %+v, want %+v", got, wantCF)
	}
	if s.Cloudflare.HTTP.MaxResponseBytes != httpx.DefaultMaxResponseBytes {
		t.Errorf("Cloudflare.HTTP.MaxResponseBytes = %d, want %d", s.Cloudflare.HTTP.MaxResponseBytes, httpx.DefaultMaxResponseBytes)
	}
}

func TestEmailRoutingSyncExplicitEmptyExcludeAndZeroThreshold(t *testing.T) {
	cfg, err := loadYAML(t, validEmailRoutingSyncYAML+`
  exclude_users: []
  warn_threshold: 0
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.EmailRoutingSync.ExcludeUsers) != 0 {
		t.Errorf("ExcludeUsers = %v, want empty slice", cfg.EmailRoutingSync.ExcludeUsers)
	}
	if cfg.EmailRoutingSync.WarnThreshold != 0 {
		t.Errorf("WarnThreshold = %d, want 0", cfg.EmailRoutingSync.WarnThreshold)
	}
}

func TestEmailRoutingSyncEnvSecrets(t *testing.T) {
	t.Setenv("AUTOMATION_EMAIL_ROUTING_SYNC_LLDAP_PASSWORD", "env-lldap-pass")
	t.Setenv("AUTOMATION_EMAIL_ROUTING_SYNC_CLOUDFLARE_API_TOKEN", "env-cf-token")

	cfg, err := loadYAML(t, `
server:
  address: ":8080"
email_routing_sync:
  schedule: "0 * * * *"
  telegram_chat_id: "123"
  lldap:
    url: "http://lldap.apps.svc.cluster.local:17170"
    username: "cf-sync"
  cloudflare:
    account_id: "acc123"
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.EmailRoutingSync.LLDAP.Password != "env-lldap-pass" {
		t.Errorf("LLDAP.Password = %q, want env-lldap-pass", cfg.EmailRoutingSync.LLDAP.Password)
	}
	if cfg.EmailRoutingSync.Cloudflare.APIToken != "env-cf-token" {
		t.Errorf("Cloudflare.APIToken = %q, want env-cf-token", cfg.EmailRoutingSync.Cloudflare.APIToken)
	}
}

func TestEmailRoutingSyncValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "missing schedule",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `schedule: "*/15 * * * *"`, "", 1),
			wantErr: "email_routing_sync.schedule",
		},
		{
			name:    "invalid schedule",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `schedule: "*/15 * * * *"`, `schedule: "0 9 * *"`, 1),
			wantErr: "email_routing_sync.schedule",
		},
		{
			name:    "missing telegram chat id",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `telegram_chat_id: "123456"`, "", 1),
			wantErr: "email_routing_sync.telegram_chat_id",
		},
		{
			name:    "exclude_users as string",
			yaml:    validEmailRoutingSyncYAML + "  exclude_users: \"admin,authelia\"\n",
			wantErr: "email_routing_sync.exclude_users",
		},
		{
			name:    "negative warn_threshold",
			yaml:    validEmailRoutingSyncYAML + "  warn_threshold: -1\n",
			wantErr: "email_routing_sync.warn_threshold",
		},
		{
			name:    "warn_threshold above limit",
			yaml:    validEmailRoutingSyncYAML + "  warn_threshold: 201\n",
			wantErr: "email_routing_sync.warn_threshold",
		},
		{
			name:    "invalid lldap url",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `url: "http://lldap.apps.svc.cluster.local:17170/"`, `url: "ldap://lldap:3890"`, 1),
			wantErr: "email_routing_sync.lldap.url",
		},
		{
			name:    "missing lldap username",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `username: "cf-sync"`, "", 1),
			wantErr: "email_routing_sync.lldap.username",
		},
		{
			name:    "missing lldap password",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `password: "dummy"`, "", 1),
			wantErr: "email_routing_sync.lldap.password",
		},
		{
			name:    "missing cloudflare account_id",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `account_id: "acc123"`, "", 1),
			wantErr: "email_routing_sync.cloudflare.account_id",
		},
		{
			name:    "missing cloudflare api_token",
			yaml:    strings.Replace(validEmailRoutingSyncYAML, `api_token: "dummy"`, "", 1),
			wantErr: "email_routing_sync.cloudflare.api_token",
		},
		{
			name:    "plain http cloudflare api_url rejected",
			yaml:    validEmailRoutingSyncYAML + "    api_url: \"http://api.cloudflare.com/client/v4\"\n",
			wantErr: "email_routing_sync.cloudflare.api_url",
		},
		{
			name:    "zero cloudflare max_response_bytes rejected",
			yaml:    validEmailRoutingSyncYAML + "    http:\n      max_response_bytes: 0\n",
			wantErr: "email_routing_sync.cloudflare.http.max_response_bytes",
		},
		{
			name: "zero lldap timeout rejected",
			yaml: strings.Replace(validEmailRoutingSyncYAML,
				`password: "dummy"`,
				"password: \"dummy\"\n    http:\n      timeout: \"0s\"", 1),
			wantErr: "email_routing_sync.lldap.http.timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAML(t, tt.yaml)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %v, want it to name %s", err, tt.wantErr)
			}
		})
	}
}

func TestConfigExampleDocumentsEmailRoutingSync(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.yaml.example"))
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}
	block := commentBlock(string(example), "# email_routing_sync:")
	if block == "" {
		t.Fatal("configs/config.yaml.example does not contain an # email_routing_sync: block")
	}
	filled := regexp.MustCompile(`\{\{[A-Z_]+\}\}`).ReplaceAllString(block, "dummy")
	cfg, err := loadYAML(t, serverOnly+filled+"\n")
	if err != nil {
		t.Fatalf("uncommented example email_routing_sync block failed to load: %v", err)
	}
	if cfg.EmailRoutingSync == nil {
		t.Fatal("EmailRoutingSync = nil after loading example block")
	}
}
