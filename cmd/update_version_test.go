package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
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

func TestRunUpdateDefaultsToSelfWithoutPrompt(t *testing.T) {
	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.0.0-12"}`)
	prevVer, prevSelf, prevDefault := Version, runSelfUpdate, defaultUpdateMethod
	Version = "v1.0.0-11"
	defaultUpdateMethod = func() string { return "self" }
	var calledVersion string
	runSelfUpdate = func(_ context.Context, version string) (string, error) {
		calledVersion = version
		return "", nil
	}
	t.Cleanup(func() {
		Version, runSelfUpdate, defaultUpdateMethod = prevVer, prevSelf, prevDefault
	})

	if err := runUpdate(""); err != nil {
		t.Fatalf("runUpdate(\"\") = %v", err)
	}
	if calledVersion != "v1.0.0-12" {
		t.Fatalf("self-update version = %q, want v1.0.0-12", calledVersion)
	}
}

func TestRunUpdateGoMethodPinsKnownVersionAndFallsBackToLatest(t *testing.T) {
	prevVer, prevCmd := Version, runUpdateCommand
	Version = "v1.0.0-11"
	var gotArgs []string
	runUpdateCommand = func(name string, args ...string) error {
		gotArgs = append([]string{name}, args...)
		return nil
	}
	t.Cleanup(func() { Version, runUpdateCommand = prevVer, prevCmd })

	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.6.6"}`)
	if err := runUpdate("go"); err != nil {
		t.Fatalf("runUpdate(\"go\") = %v", err)
	}
	if strings.Join(gotArgs, " ") != "go install github.com/acpldev/gbx@v1.6.6" {
		t.Fatalf("go args = %v", gotArgs)
	}

	withReleaseEndpoint(t, http.StatusForbidden, ``)
	if err := runUpdate("go"); err != nil {
		t.Fatalf("runUpdate(\"go\") offline = %v", err)
	}
	if strings.Join(gotArgs, " ") != "go install github.com/acpldev/gbx@latest" {
		t.Fatalf("go fallback args = %v", gotArgs)
	}
}

func TestRunUpdatePermissionErrorSuggestsSudoOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix sudo hint")
	}
	withReleaseEndpoint(t, http.StatusOK, `{"tag_name":"v1.0.0-12"}`)
	prevVer, prevSelf := Version, runSelfUpdate
	Version = "v1.0.0-11"
	runSelfUpdate = func(_ context.Context, _ string) (string, error) {
		return "", os.ErrPermission
	}
	t.Cleanup(func() { Version, runSelfUpdate = prevVer, prevSelf })

	err := runUpdate("self")
	if err == nil || !strings.Contains(err.Error(), "sudo gbx update") {
		t.Fatalf("permission error = %v, want sudo hint", err)
	}
}
