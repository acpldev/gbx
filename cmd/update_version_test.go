package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/selfupdate"
)

func withReleaseEndpoint(t *testing.T, status int, body string) {
	t.Helper()
	release := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(release.Close)

	previousAPI, previousClient := selfupdate.LatestReleaseAPI, selfupdate.HTTPClient
	selfupdate.LatestReleaseAPI = release.URL
	selfupdate.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(func() { selfupdate.LatestReleaseAPI, selfupdate.HTTPClient = previousAPI, previousClient })
}

func TestFetchLatestReleaseVersion(t *testing.T) {
	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.6.6"}`)
	got, err := selfupdate.FetchLatestReleaseVersion()
	if err != nil || got != "v1.6.6" {
		t.Fatalf("FetchLatestReleaseVersion() = (%q, %v); want (v1.6.6, nil)", got, err)
	}

	withReleaseEndpoint(t, http.StatusForbidden, ``)
	if _, err := selfupdate.FetchLatestReleaseVersion(); err == nil {
		t.Fatal("expected error when release endpoint returns 403")
	}
}

// Draft and prerelease tags are not treated as the latest stable release.
func TestFetchLatestReleaseVersionRejectsUnstableRelease(t *testing.T) {
	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.6.6","draft":true}`)
	if got, err := selfupdate.FetchLatestReleaseVersion(); err == nil {
		t.Fatalf("draft release was used: %q", got)
	}
	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.6.6","prerelease":true}`)
	if got, err := selfupdate.FetchLatestReleaseVersion(); err == nil {
		t.Fatalf("prerelease was used: %q", got)
	}
}

func TestUpdateChoices(t *testing.T) {
	choices := updateChoices()
	if len(choices) != 2 || choices[0].method != "self" || choices[1].method != "go" {
		t.Fatalf("choices = %+v", choices)
	}
}

func TestRunUpdateNonTTYRequiresSelfOrGo(t *testing.T) {
	withReleaseEndpoint(t, http.StatusForbidden, ``)
	err := runUpdate("")
	if err == nil {
		t.Fatal("expected non-TTY error asking for --method")
	}
	if !strings.Contains(err.Error(), "self|go") {
		t.Fatalf("unexpected non-TTY error: %v", err)
	}
}
