package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"automation-hub/internal/httpx"
)

type tmdbClient struct {
	baseURL, accessToken string
	client               *http.Client
}

// NewTMDB constructs a resolver that finds IMDb ids by original, translated and alternative titles.
// timeout limits each request, and a resolution makes two.
func NewTMDB(baseURL, accessToken string, timeout time.Duration) IDResolver {
	return &tmdbClient{baseURL: strings.TrimRight(baseURL, "/"), accessToken: accessToken, client: httpx.NewClient(httpx.Settings{Timeout: timeout})}
}

// ResolveIMDbID returns the IMDb id of the best TMDB match for release, or ErrNotFound.
func (c *tmdbClient) ResolveIMDbID(ctx context.Context, release Release) (string, error) {
	kind, yearParam := "movie", "year"
	if release.Episode != "" {
		kind, yearParam = "tv", "first_air_date_year"
	}
	q := url.Values{"query": {release.Title}}
	if release.Year != "" {
		q.Set(yearParam, release.Year)
	}
	var found struct {
		Results []struct{ ID int }
	}
	if err := c.get(ctx, "/search/"+kind+"?"+q.Encode(), &found); err != nil {
		return "", err
	}
	if len(found.Results) == 0 {
		return "", ErrNotFound
	}
	var ids struct {
		IMDbID string `json:"imdb_id"`
	}
	if err := c.get(ctx, fmt.Sprintf("/%s/%d/external_ids", kind, found.Results[0].ID), &ids); err != nil {
		return "", err
	}
	if ids.IMDbID == "" {
		return "", ErrNotFound
	}
	return ids.IMDbID, nil
}

// get decodes the JSON answer of path into out.
func (c *tmdbClient) get(ctx context.Context, path string, out any) error {
	header := http.Header{"Authorization": {"Bearer " + c.accessToken}, "Accept": {"application/json"}}
	resp, err := httpx.Send(ctx, c.client, httpx.Request{Method: http.MethodGet, URL: c.baseURL + path, Header: header}, httpx.DefaultMaxResponseBytes)
	if err != nil {
		return fmt.Errorf("title resolver request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("title resolver returned HTTP %d", resp.StatusCode)
	}
	if json.Unmarshal(resp.Body, out) != nil {
		return errors.New("invalid title resolver response")
	}
	return nil
}
