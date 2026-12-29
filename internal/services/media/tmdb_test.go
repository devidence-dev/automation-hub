package media

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const hungerGamesTitle = "Los juegos del hambre Amanecer en la cosecha"

// tmdbCase is one release, the fake TMDB answers by request URI, and the outcome of the resolution.
type tmdbCase struct {
	name     string
	release  Release
	answers  map[string]string
	status   int
	want     string
	wantErr  bool
	notFound bool
}

func TestTMDBResolveIMDbID(t *testing.T) {
	movie := Release{Title: hungerGamesTitle, Year: "2026"}
	const movieSearch = "/search/movie?query=Los+juegos+del+hambre+Amanecer+en+la+cosecha&year=2026"
	for _, tt := range []tmdbCase{
		{name: "translated movie title", release: movie, want: "tt123", answers: map[string]string{movieSearch: `{"results":[{"id":7},{"id":8}]}`, "/movie/7/external_ids": `{"imdb_id":"tt123"}`}},
		{name: "movie without year", release: Release{Title: "Dune"}, want: "tt1", answers: map[string]string{"/search/movie?query=Dune": `{"results":[{"id":1}]}`, "/movie/1/external_ids": `{"imdb_id":"tt1"}`}},
		{name: "series", release: Release{Title: "El oso", Year: "2022", Episode: "S03E02"}, want: "tt9", answers: map[string]string{"/search/tv?first_air_date_year=2022&query=El+oso": `{"results":[{"id":9}]}`, "/tv/9/external_ids": `{"imdb_id":"tt9"}`}},
		{name: "no results", release: movie, wantErr: true, notFound: true, answers: map[string]string{movieSearch: `{"results":[]}`}},
		{name: "no IMDb id", release: movie, wantErr: true, notFound: true, answers: map[string]string{movieSearch: `{"results":[{"id":7}]}`, "/movie/7/external_ids": `{"imdb_id":null}`}},
		{name: "external ids fail", release: movie, wantErr: true, answers: map[string]string{movieSearch: `{"results":[{"id":7}]}`, "/movie/7/external_ids": `{`}},
		{name: "unauthorized", release: movie, status: http.StatusUnauthorized, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTMDBTestServer(t, tt)
			defer s.Close()
			got, err := NewTMDB(s.URL+"/", "secret", time.Second).ResolveIMDbID(context.Background(), tt.release)
			if got != tt.want || (err != nil) != tt.wantErr || errors.Is(err, ErrNotFound) != tt.notFound {
				t.Fatalf("got %q, error %v", got, err)
			}
		})
	}
}

func TestTMDBRequestFailureHidesToken(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	_, err := NewTMDB(s.URL, "secret", time.Second).ResolveIMDbID(context.Background(), Release{Title: "Dune"})
	if err == nil || errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error %v", err)
	}
}

// newTMDBTestServer serves the case's status or answers, and checks the token and every request URI.
func newTMDBTestServer(t *testing.T, tt tmdbCase) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("missing access token")
		}
		if tt.status != 0 {
			w.WriteHeader(tt.status)
			return
		}
		answer, ok := tt.answers[r.URL.RequestURI()]
		if !ok {
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
		_, _ = w.Write([]byte(answer))
	}))
}
