package kube

import (
	"net/http"
	"time"

	"automation-hub/internal/httpx"

	"go.uber.org/zap"
)

// defaultTestTimeout is the request timeout of the NewClientWithBaseURL fallback client.
// Production clients take their timeout from kubernetes.http.timeout.
const defaultTestTimeout = 15 * time.Second

// NewClientWithBaseURL lets tests point the client at an httptest.Server.
func NewClientWithBaseURL(token, baseURL string, httpClient *http.Client, logger *zap.Logger) *Client {
	if httpClient == nil {
		httpClient = httpx.NewClient(httpx.Settings{Timeout: defaultTestTimeout})
	}
	watchClient := *httpClient
	watchClient.Timeout = 0
	return newClient(func() (string, error) { return token, nil }, httpClient, &watchClient, baseURL, httpx.DefaultMaxResponseBytes, logger)
}
