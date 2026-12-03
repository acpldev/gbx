package selfupdate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchLatestReleaseVersionFallsBackToWebRedirectOnRateLimit(t *testing.T) {
	var apiHits, webHits atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	defer apiSrv.Close()

	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webHits.Add(1)
		w.Header().Set("Location", "https://github.com/acpldev/gbx/releases/tag/v1.0.0-2")
		w.WriteHeader(http.StatusFound)
	}))
	defer webSrv.Close()

	prevAPI, prevWeb, prevClient := LatestReleaseAPI, LatestReleaseWebURL, HTTPClient
	t.Cleanup(func() { LatestReleaseAPI, LatestReleaseWebURL, HTTPClient = prevAPI, prevWeb, prevClient })

	// Keep LatestReleaseAPI at default URL while routing requests to local fixtures.
	LatestReleaseAPI = defaultLatestReleaseAPI
	LatestReleaseWebURL = defaultLatestReleaseWebURL
	HTTPClient = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			switch req.URL.Host {
			case "api.github.com":
				cloned.URL.Scheme = "http"
				cloned.URL.Host = strings.TrimPrefix(apiSrv.URL, "http://")
			case "github.com":
				cloned.URL.Scheme = "http"
				cloned.URL.Host = strings.TrimPrefix(webSrv.URL, "http://")
			}
			return http.DefaultTransport.RoundTrip(cloned)
		}),
	}

	got, err := FetchLatestReleaseVersion()
	if err != nil {
		t.Fatalf("FetchLatestReleaseVersion() error = %v", err)
	}
	if got != "v1.0.0-2" {
		t.Fatalf("FetchLatestReleaseVersion() = %q, want v1.0.0-2", got)
	}
	if apiHits.Load() != 1 || webHits.Load() != 1 {
		t.Fatalf("hits api=%d web=%d, want 1 and 1", apiHits.Load(), webHits.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
