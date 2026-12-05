package selfupdate

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestDefaultUpdateMethodAndAssetNames(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch string
		wantAsset    string
		wantMethod   string
	}{
		{"darwin", "arm64", "gbx-darwin-arm64", "self"},
		{"darwin", "amd64", "gbx-darwin-amd64", "self"},
		{"linux", "amd64", "gbx-linux-amd64", "self"},
		{"linux", "arm64", "gbx-linux-arm64", "self"},
		{"windows", "amd64", "gbx-win32-x64.exe", "self"},
		{"windows", "arm64", "gbx-win32-arm64.exe", "self"},
		{"windows", "386", "", "go"},
		{"freebsd", "amd64", "", "go"},
	} {
		asset, err := ReleaseAssetNameFor(tc.goos, tc.goarch)
		if tc.wantAsset == "" {
			if err == nil {
				t.Fatalf("ReleaseAssetNameFor(%s, %s) = %q, want error", tc.goos, tc.goarch, asset)
			}
		} else if err != nil || asset != tc.wantAsset {
			t.Fatalf("ReleaseAssetNameFor(%s, %s) = (%q, %v), want %q", tc.goos, tc.goarch, asset, err, tc.wantAsset)
		}
		if got := DefaultUpdateMethodFor(tc.goos, tc.goarch); got != tc.wantMethod {
			t.Fatalf("DefaultUpdateMethodFor(%s, %s) = %q, want %q", tc.goos, tc.goarch, got, tc.wantMethod)
		}
	}
}

func TestGoInstallTarget(t *testing.T) {
	for version, want := range map[string]string{
		"v1.0.0-12": "github.com/acpldev/gbx@v1.0.0-12",
		"1.0.0-12":  "github.com/acpldev/gbx@v1.0.0-12",
		"unknown":   "github.com/acpldev/gbx@latest",
		"":          "github.com/acpldev/gbx@latest",
	} {
		if got := GoInstallTarget(version); got != want {
			t.Fatalf("GoInstallTarget(%q) = %q, want %q", version, got, want)
		}
	}
}

func TestInstallReleaseBinaryByRenameAside(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "gbx.exe")
	downloaded := filepath.Join(dir, "new.exe")
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(downloaded, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	backup, err := installReleaseBinaryByRenameAside(target, downloaded)
	if err != nil {
		t.Fatalf("replace existing: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "new-binary" {
		t.Fatalf("target = %q, want new-binary", got)
	}
	if got, _ := os.ReadFile(backup); string(got) != "old-binary" {
		t.Fatalf("backup = %q, want old-binary", got)
	}

	// Rollback restores target if placing the replacement fails.
	if _, err := installReleaseBinaryByRenameAside(target, filepath.Join(dir, "missing.exe")); err == nil {
		t.Fatal("expected error when downloaded file is missing")
	}
	if got, _ := os.ReadFile(target); string(got) != "new-binary" {
		t.Fatalf("target not restored after failed rename: %q", got)
	}

	// Missing target installs cleanly with no backup.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(dir, "fresh.exe")
	if err := os.WriteFile(fresh, []byte("fresh-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if backup, err := installReleaseBinaryByRenameAside(target, fresh); err != nil || backup != "" {
		t.Fatalf("install missing: backup=%q err=%v", backup, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "fresh-binary" {
		t.Fatalf("fresh target = %q, want fresh-binary", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
