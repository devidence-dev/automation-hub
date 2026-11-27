package emailsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"automation-hub/internal/httpx"
)

const lldapUsersQuery = "query { users { id email } }"

// User is the minimal lldap user record needed for Email Routing sync.
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

// LLDAPConfig holds the connection settings for the read-only lldap HTTP/GraphQL client.
type LLDAPConfig struct {
	BaseURL          string
	Username         string
	Password         string
	HTTP             httpx.Settings
	MaxResponseBytes int64
}

// LLDAPClient reads users and emails from lldap over its HTTP/GraphQL API.
type LLDAPClient struct {
	baseURL          string
	username         string
	password         string
	httpClient       *http.Client
	maxResponseBytes int64
	logger           *zap.Logger
}

// NewLLDAPClient builds an lldap client with an httpx transport built from cfg.HTTP.
func NewLLDAPClient(cfg LLDAPConfig, logger *zap.Logger) *LLDAPClient {
	return NewLLDAPClientWithHTTP(cfg.BaseURL, cfg.Username, cfg.Password, httpx.NewClient(cfg.HTTP), cfg.MaxResponseBytes, logger)
}

// NewLLDAPClientWithHTTP builds an lldap client using a caller-supplied http.Client (for tests).
func NewLLDAPClientWithHTTP(baseURL, username, password string, httpClient *http.Client, maxResponseBytes int64, logger *zap.Logger) *LLDAPClient {
	if logger == nil {
		logger = zap.NewNop()
	}
	if maxResponseBytes <= 0 {
		maxResponseBytes = httpx.DefaultMaxResponseBytes
	}
	return &LLDAPClient{
		baseURL:          strings.TrimRight(baseURL, "/"),
		username:         username,
		password:         password,
		httpClient:       httpClient,
		maxResponseBytes: maxResponseBytes,
		logger:           logger,
	}
}

// ListUsers authenticates via POST /auth/simple/login and queries users { id email } on /api/graphql.
func (c *LLDAPClient) ListUsers(ctx context.Context) ([]User, error) {
	token, err := c.login(ctx)
	if err != nil {
		return nil, err
	}
	return c.queryUsers(ctx, token)
}

func (c *LLDAPClient) login(ctx context.Context) (string, error) {
	body, err := json.Marshal(struct { //nolint:gosec // G117: lldap /auth/simple/login requires the password in the JSON body
		Username string `json:"username"`
		Password string `json:"password"`
	}{Username: c.username, Password: c.password})
	if err != nil {
		return "", fmt.Errorf("marshal lldap login request: %w", err)
	}

	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")

	resp, err := httpx.Send(ctx, c.httpClient, httpx.Request{
		Method: http.MethodPost,
		URL:    c.baseURL + "/auth/simple/login",
		Header: header,
		Body:   body,
	}, c.maxResponseBytes)
	if err != nil {
		return "", fmt.Errorf("lldap login request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("lldap login failed: status %s", resp.Status)
	}

	var parsed struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return "", fmt.Errorf("decode lldap login response: %w", err)
	}
	if parsed.Token == "" {
		return "", fmt.Errorf("lldap login response missing token")
	}
	return parsed.Token, nil
}

func (c *LLDAPClient) queryUsers(ctx context.Context, token string) ([]User, error) {
	body, err := json.Marshal(struct {
		Query string `json:"query"`
	}{Query: lldapUsersQuery})
	if err != nil {
		return nil, fmt.Errorf("marshal lldap graphql request: %w", err)
	}

	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")

	resp, err := httpx.Send(ctx, c.httpClient, httpx.Request{
		Method: http.MethodPost,
		URL:    c.baseURL + "/api/graphql",
		Header: header,
		Body:   body,
	}, c.maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("lldap graphql request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lldap graphql failed: status %s", resp.Status)
	}

	var parsed struct {
		Data *struct {
			Users []User `json:"users"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return nil, fmt.Errorf("decode lldap graphql response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		return nil, fmt.Errorf("lldap graphql error: %s", parsed.Errors[0].Message)
	}
	if parsed.Data == nil || parsed.Data.Users == nil {
		return nil, fmt.Errorf("lldap graphql response missing users")
	}
	return parsed.Data.Users, nil
}
