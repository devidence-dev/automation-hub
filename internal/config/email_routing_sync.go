package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/viper"

	"automation-hub/internal/httpx"
	"automation-hub/internal/services/scheduler"
)

// CloudflareEmailDestinationLimit is Cloudflare's documented account limit for Email Routing destination addresses.
const CloudflareEmailDestinationLimit = 200

// Defaults of the email_routing_sync section. They apply only when the section is present.
const (
	DefaultCloudflareAPIURL          = "https://api.cloudflare.com/client/v4"
	DefaultEmailRoutingWarnThreshold = 180
	defaultLLDAPTimeout              = 15 * time.Second
	defaultCloudflareTimeout         = 30 * time.Second
)

// DefaultEmailRoutingExcludeUsers is the default list of lldap usernames skipped by email_routing_sync.
var DefaultEmailRoutingExcludeUsers = []string{"admin", "authelia"}

// EmailRoutingSyncConfig configures the scheduled sync of lldap user emails into Cloudflare Email Routing
// destination addresses. It is nil when the section is absent, which disables the task.
type EmailRoutingSyncConfig struct {
	Schedule       string                    `mapstructure:"schedule"`
	TelegramChatID string                    `mapstructure:"telegram_chat_id"`
	ExcludeUsers   []string                  `mapstructure:"exclude_users"`
	WarnThreshold  int                       `mapstructure:"warn_threshold"`
	LLDAP          LLDAPSyncConfig           `mapstructure:"lldap"`
	Cloudflare     CloudflareEmailSyncConfig `mapstructure:"cloudflare"`
}

// LLDAPSyncConfig holds the read-only lldap HTTP/GraphQL connection settings.
type LLDAPSyncConfig struct {
	URL      string           `mapstructure:"url"`
	Username string           `mapstructure:"username"`
	Password string           `mapstructure:"password"`
	HTTP     ClientHTTPConfig `mapstructure:"http"`
}

// CloudflareEmailSyncConfig holds the Cloudflare Email Routing destination API settings.
type CloudflareEmailSyncConfig struct {
	AccountID string           `mapstructure:"account_id"`
	APIToken  string           `mapstructure:"api_token"`
	APIURL    string           `mapstructure:"api_url"`
	HTTP      ClientHTTPConfig `mapstructure:"http"`
}

// ClientHTTPConfig is an outbound HTTP client section with a response body cap.
type ClientHTTPConfig struct {
	HTTPConfig       `mapstructure:",squash"`
	MaxResponseBytes int64 `mapstructure:"max_response_bytes"`
}

func applyEmailRoutingSyncDefaults(s *EmailRoutingSyncConfig) {
	if !viper.IsSet("email_routing_sync.exclude_users") {
		s.ExcludeUsers = append([]string(nil), DefaultEmailRoutingExcludeUsers...)
	}
	if !viper.IsSet("email_routing_sync.warn_threshold") {
		s.WarnThreshold = DefaultEmailRoutingWarnThreshold
	}
	if !viper.IsSet("email_routing_sync.cloudflare.api_url") {
		s.Cloudflare.APIURL = DefaultCloudflareAPIURL
	}
	s.LLDAP.URL = strings.TrimRight(s.LLDAP.URL, "/")
	s.Cloudflare.APIURL = strings.TrimRight(s.Cloudflare.APIURL, "/")
	applyClientHTTPDefaults("email_routing_sync.lldap.http", &s.LLDAP.HTTP, defaultLLDAPTimeout)
	applyClientHTTPDefaults("email_routing_sync.cloudflare.http", &s.Cloudflare.HTTP, defaultCloudflareTimeout)
}

func applyClientHTTPDefaults(prefix string, h *ClientHTTPConfig, timeout time.Duration) {
	if !viper.IsSet(prefix + ".timeout") {
		h.Timeout = timeout
	}
	if !viper.IsSet(prefix + ".dial_timeout") {
		h.DialTimeout = defaultDialTimeout
	}
	if !viper.IsSet(prefix + ".tls_handshake_timeout") {
		h.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
	}
	if !viper.IsSet(prefix + ".keep_alive") {
		h.KeepAlive = defaultKeepAlive
	}
	if !viper.IsSet(prefix + ".max_idle_conns") {
		h.MaxIdleConns = defaultMaxIdleConns
	}
	if !viper.IsSet(prefix + ".idle_conn_timeout") {
		h.IdleConnTimeout = defaultIdleConnTimeout
	}
	if !viper.IsSet(prefix + ".max_response_bytes") {
		h.MaxResponseBytes = httpx.DefaultMaxResponseBytes
	}
}

func validateEmailRoutingSync(s *EmailRoutingSyncConfig) error {
	if s == nil {
		return nil
	}
	if err := validateEmailRoutingSyncCore(s); err != nil {
		return err
	}
	if err := validateLLDAPSync(s.LLDAP); err != nil {
		return err
	}
	return validateCloudflareSync(s.Cloudflare)
}

func validateEmailRoutingSyncCore(s *EmailRoutingSyncConfig) error {
	if strings.TrimSpace(s.Schedule) == "" {
		return fmt.Errorf("email_routing_sync.schedule is required")
	}
	if _, err := scheduler.ParseSpec(s.Schedule); err != nil {
		return fmt.Errorf("email_routing_sync.schedule %q: %w", s.Schedule, err)
	}
	if strings.TrimSpace(s.TelegramChatID) == "" {
		return fmt.Errorf("email_routing_sync.telegram_chat_id is required")
	}
	if _, isString := viper.Get("email_routing_sync.exclude_users").(string); isString {
		return fmt.Errorf("email_routing_sync.exclude_users must be a YAML list")
	}
	if s.WarnThreshold < 0 || s.WarnThreshold > CloudflareEmailDestinationLimit {
		return fmt.Errorf("email_routing_sync.warn_threshold must be between 0 and %d, got %d",
			CloudflareEmailDestinationLimit, s.WarnThreshold)
	}
	return nil
}

func validateLLDAPSync(l LLDAPSyncConfig) error {
	u, err := url.Parse(l.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("email_routing_sync.lldap.url must be an absolute http or https URL: %q", l.URL)
	}
	if strings.TrimSpace(l.Username) == "" {
		return fmt.Errorf("email_routing_sync.lldap.username is required")
	}
	if strings.TrimSpace(l.Password) == "" {
		return fmt.Errorf("email_routing_sync.lldap.password is required")
	}
	return validateClientHTTP("email_routing_sync.lldap.http", l.HTTP.HTTPConfig, l.HTTP.MaxResponseBytes)
}

func validateCloudflareSync(c CloudflareEmailSyncConfig) error {
	if strings.TrimSpace(c.AccountID) == "" {
		return fmt.Errorf("email_routing_sync.cloudflare.account_id is required")
	}
	if strings.TrimSpace(c.APIToken) == "" {
		return fmt.Errorf("email_routing_sync.cloudflare.api_token is required")
	}
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("email_routing_sync.cloudflare.api_url must be an absolute https URL: %q", c.APIURL)
	}
	return validateClientHTTP("email_routing_sync.cloudflare.http", c.HTTP.HTTPConfig, c.HTTP.MaxResponseBytes)
}
