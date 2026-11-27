package emailsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.uber.org/zap"

	"automation-hub/internal/httpx"
)

const (
	// cloudflarePerPage is the maximum page size accepted by GET /accounts/{id}/email/routing/addresses (5..50).
	cloudflarePerPage = 50
	// cloudflareMaxPages caps pagination loops (50 * 100 = 5000 destinations, far above the 200 account limit).
	cloudflareMaxPages = 100
)

// Destination is a Cloudflare Email Routing destination address (pending or verified).
type Destination struct {
	ID       string  `json:"id"`
	Email    string  `json:"email"`
	Verified *string `json:"verified"`
}

// CloudflareConfig holds the settings for the Cloudflare Email Routing destinations client.
type CloudflareConfig struct {
	AccountID        string
	APIToken         string
	APIURL           string
	HTTP             httpx.Settings
	MaxResponseBytes int64
}

// CloudflareClient lists and creates Cloudflare Email Routing destination addresses.
// It intentionally exposes no delete or update operations.
type CloudflareClient struct {
	accountID        string
	apiToken         string
	apiURL           string
	httpClient       *http.Client
	maxResponseBytes int64
	logger           *zap.Logger
}

// NewCloudflareClient builds a Cloudflare client with an httpx transport built from cfg.HTTP.
func NewCloudflareClient(cfg CloudflareConfig, logger *zap.Logger) *CloudflareClient {
	return NewCloudflareClientWithHTTP(cfg.AccountID, cfg.APIToken, cfg.APIURL, httpx.NewClient(cfg.HTTP), cfg.MaxResponseBytes, logger)
}

// NewCloudflareClientWithHTTP builds a Cloudflare client using a caller-supplied http.Client (for tests).
func NewCloudflareClientWithHTTP(accountID, apiToken, apiURL string, httpClient *http.Client, maxResponseBytes int64, logger *zap.Logger) *CloudflareClient {
	if logger == nil {
		logger = zap.NewNop()
	}
	if maxResponseBytes <= 0 {
		maxResponseBytes = httpx.DefaultMaxResponseBytes
	}
	return &CloudflareClient{
		accountID:        accountID,
		apiToken:         apiToken,
		apiURL:           strings.TrimRight(apiURL, "/"),
		httpClient:       httpClient,
		maxResponseBytes: maxResponseBytes,
		logger:           logger,
	}
}

type cfAPIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cfResultInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	Count      int `json:"count"`
	TotalCount int `json:"total_count"`
	TotalPages int `json:"total_pages"`
}

type cfListResponse struct {
	Success    bool          `json:"success"`
	Errors     []cfAPIError  `json:"errors"`
	Result     []Destination `json:"result"`
	ResultInfo *cfResultInfo `json:"result_info"`
}

type cfCreateResponse struct {
	Success bool         `json:"success"`
	Errors  []cfAPIError `json:"errors"`
}

// ListDestinations fetches every page of Email Routing destination addresses for the configured account.
// If any page fails or pagination metadata indicates a partial result, it returns an error.
func (c *CloudflareClient) ListDestinations(ctx context.Context) ([]Destination, error) {
	var all []Destination
	for page := 1; page <= cloudflareMaxPages; page++ {
		parsed, err := c.fetchDestinationPage(ctx, page)
		if err != nil {
			return nil, err
		}
		totalPages, err := validateDestinationPage(parsed, page)
		if err != nil {
			return nil, err
		}
		all = append(all, parsed.Result...)
		if page >= totalPages {
			if len(all) < parsed.ResultInfo.TotalCount {
				return nil, fmt.Errorf("cloudflare destination list is partial: got %d of %d", len(all), parsed.ResultInfo.TotalCount)
			}
			return all, nil
		}
	}
	return nil, fmt.Errorf("cloudflare destination list exceeded %d pages", cloudflareMaxPages)
}

func (c *CloudflareClient) fetchDestinationPage(ctx context.Context, page int) (cfListResponse, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+c.apiToken)
	header.Set("Accept", "application/json")

	endpoint := fmt.Sprintf("%s?page=%d&per_page=%d", c.addressesURL(), page, cloudflarePerPage)
	resp, err := httpx.Send(ctx, c.httpClient, httpx.Request{
		Method: http.MethodGet,
		URL:    endpoint,
		Header: header,
	}, c.maxResponseBytes)
	if err != nil {
		return cfListResponse{}, fmt.Errorf("cloudflare list destinations page %d: %w", page, err)
	}
	if resp.StatusCode != http.StatusOK {
		return cfListResponse{}, fmt.Errorf("cloudflare list destinations page %d failed: status %s", page, resp.Status)
	}

	var parsed cfListResponse
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return cfListResponse{}, fmt.Errorf("decode cloudflare destinations page %d: %w", page, err)
	}
	if !parsed.Success || len(parsed.Errors) > 0 {
		return cfListResponse{}, fmt.Errorf("cloudflare list destinations page %d error: %s", page, formatCFErrors(parsed.Errors))
	}
	return parsed, nil
}

func validateDestinationPage(parsed cfListResponse, page int) (int, error) {
	if parsed.Result == nil || parsed.ResultInfo == nil {
		return 0, fmt.Errorf("cloudflare destinations page %d missing result or result_info", page)
	}
	info := parsed.ResultInfo
	if info.TotalCount < 0 || info.Page != page {
		return 0, fmt.Errorf("cloudflare destinations page %d has inconsistent result_info (page=%d, total_count=%d)", page, info.Page, info.TotalCount)
	}
	if info.Count != 0 && info.Count != len(parsed.Result) {
		return 0, fmt.Errorf("cloudflare destinations page %d count mismatch: result_info.count=%d, got=%d", page, info.Count, len(parsed.Result))
	}
	totalPages, err := resolveTotalPages(info, len(parsed.Result))
	if err != nil {
		return 0, fmt.Errorf("cloudflare destinations page %d: %w", page, err)
	}
	if totalPages > cloudflareMaxPages {
		return 0, fmt.Errorf("cloudflare destinations reported %d pages (max %d)", totalPages, cloudflareMaxPages)
	}
	if page < totalPages && len(parsed.Result) == 0 {
		return 0, fmt.Errorf("cloudflare destinations page %d of %d returned empty result", page, totalPages)
	}
	return totalPages, nil
}

func resolveTotalPages(info *cfResultInfo, got int) (int, error) {
	if info.TotalPages > 0 {
		return info.TotalPages, nil
	}
	if info.TotalCount == 0 && got == 0 {
		return 1, nil
	}
	if info.PerPage > 0 {
		return (info.TotalCount + info.PerPage - 1) / info.PerPage, nil
	}
	return 0, fmt.Errorf("missing pagination metadata in result_info")
}

// CreateDestination registers email as a pending Cloudflare Email Routing destination address.
func (c *CloudflareClient) CreateDestination(ctx context.Context, email string) error {
	body, err := json.Marshal(struct {
		Email string `json:"email"`
	}{Email: email})
	if err != nil {
		return fmt.Errorf("marshal cloudflare create destination request: %w", err)
	}

	header := http.Header{}
	header.Set("Authorization", "Bearer "+c.apiToken)
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")

	resp, err := httpx.Send(ctx, c.httpClient, httpx.Request{
		Method: http.MethodPost,
		URL:    c.addressesURL(),
		Header: header,
		Body:   body,
	}, c.maxResponseBytes)
	if err != nil {
		return fmt.Errorf("cloudflare create destination request: %w", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("cloudflare create destination failed: status %s", resp.Status)
	}

	var parsed cfCreateResponse
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return fmt.Errorf("decode cloudflare create destination response: %w", err)
	}
	if !parsed.Success || len(parsed.Errors) > 0 {
		return fmt.Errorf("cloudflare create destination error: %s", formatCFErrors(parsed.Errors))
	}
	return nil
}

func (c *CloudflareClient) addressesURL() string {
	return fmt.Sprintf("%s/accounts/%s/email/routing/addresses", c.apiURL, url.PathEscape(c.accountID))
}

func formatCFErrors(errs []cfAPIError) string {
	if len(errs) == 0 {
		return "success=false"
	}
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("%d: %s", e.Code, e.Message))
	}
	return strings.Join(parts, "; ")
}
