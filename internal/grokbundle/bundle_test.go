package grokbundle

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testRevision = "665f1da765cd377746bb941b5a253993abd28d1f"

func gz(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pin stands in for a release build pinning tag/version/revision on linux/amd64
// and serves archive from a local release host; it returns the request counter.
func pin(t *testing.T, home, tag, version, revision string, archive []byte) *atomic.Int32 {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/"+tag+"/gbx-runtime-linux-amd64.gz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(archive)
	}))
	t.Cleanup(server.Close)
	t.Setenv(DownloadEnv, server.URL)
	sum := sha256.Sum256(archive)
	saved := []string{Tag, Version, Revision, SHA256, goos, goarch}
	oldHome, oldProgress, oldIsTTY, oldNow := homeDir, progressTo, progressIsTTY, nowFn
	Tag, Version, Revision, SHA256, goos, goarch = tag, version, revision, hex.EncodeToString(sum[:]), "linux", "amd64"
	homeDir = func() (string, error) { return home, nil }
	progressTo = io.Discard
	progressIsTTY = isTerminalWriter
	nowFn = time.Now
	resolved.path = ""
	t.Cleanup(func() {
		Tag, Version, Revision, SHA256, goos, goarch = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
		homeDir, progressTo, progressIsTTY, nowFn = oldHome, oldProgress, oldIsTTY, oldNow
		resolved.path = ""
	})
	return &requests
}

func TestPathDownloadsOncePerReleaseAndPrunesLegacy(t *testing.T) {
	home := t.TempDir()
	// Seed a legacy rev-* directory from older gbx builds to confirm cleanup.
	legacyDir := filepath.Join(home, ".gbx", "grok", "rev-2bdd1d6a6369")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "grok"), []byte("legacy"), 0o755); err != nil {
		t.Fatal(err)
	}

	requests := pin(t, home, "v1.0.45", "1.0.45", testRevision, gz(t, "grok binary"))
	if _, ok := Installed(); ok {
		t.Fatal("Installed before any download")
	}
	path, err := Path(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".gbx", "grok", "v1.0.45-665f1da765cd", "grok"); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if got, _ := os.ReadFile(path); string(got) != "grok binary" {
		t.Fatalf("binary = %q", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary is not executable: %v", info.Mode())
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy rev-* directory kept: %v", err)
	}

	// A later gbx release pinning the same runtime release downloads nothing.
	requests2 := pin(t, home, "v1.0.45", "1.0.45", testRevision, gz(t, "grok binary"))
	if again, err := Path(context.Background()); err != nil || again != path {
		t.Fatalf("same release: %q, %v", again, err)
	}
	if requests.Load() != 1 || requests2.Load() != 0 {
		t.Fatalf("downloads = %d then %d; want 1 then 0", requests.Load(), requests2.Load())
	}

	// A new runtime release downloads once and removes the old binary.
	newRevision := strings.Repeat("9", 40)
	requests3 := pin(t, home, "v1.0.45-1", "1.0.45-1", newRevision, gz(t, "new grok"))
	newPath, err := Path(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".gbx", "grok", "v1.0.45-1-999999999999", "grok"); newPath != want {
		t.Fatalf("newPath = %q, want %q", newPath, want)
	}
	if got, _ := os.ReadFile(newPath); string(got) != "new grok" || requests3.Load() != 1 {
		t.Fatalf("new release = %q after %d downloads", got, requests3.Load())
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("old release kept: %v", err)
	}
}

func TestPathRejectsAnArchiveWithTheWrongChecksum(t *testing.T) {
	home := t.TempDir()
	pin(t, home, "v1.0.45", "1.0.45", testRevision, gz(t, "grok binary"))
	SHA256 = strings.Repeat("0", 64)
	if _, err := Path(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	if _, ok := Installed(); ok {
		t.Fatal("a binary with the wrong checksum was installed")
	}
	entries, _ := os.ReadDir(filepath.Join(home, ".gbx", "grok", "v1.0.45-665f1da765cd"))
	if len(entries) != 0 {
		t.Fatalf("download left files behind: %v", entries)
	}
}

func TestDescribeAndUnpinnedBuilds(t *testing.T) {
	pin(t, t.TempDir(), "v1.0.45-1", "1.0.45-1", testRevision, gz(t, "grok"))
	if got := Describe(); got != "1.0.45-1 (haiboyuwen/gbx-runtime-gb@665f1da765cd)" {
		t.Fatalf("Describe() = %q", got)
	}
	goos = "windows"
	if Available() {
		t.Fatal("Windows has no pinned Grok Build")
	}
	goos, Tag, Version, Revision = "linux", "", "", ""
	if Available() || Describe() != "not pinned by this build" {
		t.Fatalf("unpinned: Available=%v Describe=%q", Available(), Describe())
	}
	if _, err := Path(context.Background()); err == nil {
		t.Fatal("Path() succeeded without a pin")
	}
}

// buildIncompressibleArchive produces a ~40 KiB gzipped payload so chunked
// streaming reliably crosses 25%/50%/75% progress milestones.
func buildIncompressibleArchive(t *testing.T, rawSize int) ([]byte, []byte) {
	t.Helper()
	raw := make([]byte, rawSize)
	var x uint32 = 0x12345678
	for i := range raw {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		raw[i] = byte(x)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return raw, buf.Bytes()
}

func TestDownloadProgressKnownLengthTTYAndNonTTY(t *testing.T) {
	raw, archive := buildIncompressibleArchive(t, 48<<10)
	if len(archive) < 16<<10 {
		t.Fatalf("expected incompressible archive >= 16 KiB, got %d", len(archive))
	}

	runCase := func(t *testing.T, tty bool) string {
		t.Helper()
		home := t.TempDir()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			// Write in 8 chunks so progress milestones and throttled TTY ticks both fire.
			chunk := len(archive) / 8
			for off := 0; off < len(archive); off += chunk {
				end := off + chunk
				if end > len(archive) {
					end = len(archive)
				}
				_, _ = w.Write(archive[off:end])
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		t.Cleanup(server.Close)
		t.Setenv(DownloadEnv, server.URL)

		sum := sha256.Sum256(archive)
		saved := []string{Tag, Version, Revision, SHA256, goos, goarch}
		oldHome, oldProgress, oldIsTTY, oldNow := homeDir, progressTo, progressIsTTY, nowFn
		t.Cleanup(func() {
			Tag, Version, Revision, SHA256, goos, goarch = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
			homeDir, progressTo, progressIsTTY, nowFn = oldHome, oldProgress, oldIsTTY, oldNow
			resolved.path = ""
		})

		var out bytes.Buffer
		var mu sync.Mutex
		tick := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		Tag, Version, Revision, SHA256, goos, goarch = "v1.0.45-1", "1.0.45-1", testRevision, hex.EncodeToString(sum[:]), "linux", "amd64"
		homeDir = func() (string, error) { return home, nil }
		progressTo = &out
		progressIsTTY = func(io.Writer) bool { return tty }
		nowFn = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			tick = tick.Add(250 * time.Millisecond)
			return tick
		}
		resolved.path = ""

		dest, err := Path(context.Background())
		if err != nil {
			t.Fatalf("Path(tty=%v): %v", tty, err)
		}
		gotBytes, err := os.ReadFile(dest)
		if err != nil || !bytes.Equal(gotBytes, raw) {
			t.Fatalf("unpacked binary mismatch (err=%v, len=%d want %d)", err, len(gotBytes), len(raw))
		}
		return out.String()
	}

	ttyOut := runCase(t, true)
	for _, want := range []string{
		"gbx: downloading open-source runtime 1.0.45-1 (haiboyuwen/gbx-runtime-gb@665f1da765cd)",
		"  from: http://",
		"/v1.0.45-1/gbx-runtime-linux-amd64.gz",
		"\r  [",
		"100%",
		"verified SHA-256 -> ",
	} {
		if !strings.Contains(ttyOut, want) {
			t.Fatalf("TTY output missing %q:\n%s", want, ttyOut)
		}
	}

	nonTTYOut := runCase(t, false)
	if strings.Contains(nonTTYOut, "\r") {
		t.Fatalf("non-TTY output must not contain carriage returns:\n%q", nonTTYOut)
	}
	for _, want := range []string{
		"  from: http://",
		"downloaded: 100%",
		"verified SHA-256 -> ",
	} {
		if !strings.Contains(nonTTYOut, want) {
			t.Fatalf("non-TTY output missing %q:\n%s", want, nonTTYOut)
		}
	}
}

func TestDownloadProgressUnknownContentLength(t *testing.T) {
	raw, archive := buildIncompressibleArchive(t, 24<<10)
	for _, tty := range []bool{false, true} {
		t.Run(map[bool]string{false: "non_tty", true: "tty"}[tty], func(t *testing.T) {
			home := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Flush headers without Content-Length so Go sends chunked encoding (ContentLength == -1).
				w.Header().Set("Content-Type", "application/gzip")
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				if flusher != nil {
					flusher.Flush()
				}
				mid := len(archive) / 2
				_, _ = w.Write(archive[:mid])
				if flusher != nil {
					flusher.Flush()
				}
				_, _ = w.Write(archive[mid:])
			}))
			t.Cleanup(server.Close)
			t.Setenv(DownloadEnv, server.URL)

			sum := sha256.Sum256(archive)
			saved := []string{Tag, Version, Revision, SHA256, goos, goarch}
			oldHome, oldProgress, oldIsTTY, oldNow := homeDir, progressTo, progressIsTTY, nowFn
			t.Cleanup(func() {
				Tag, Version, Revision, SHA256, goos, goarch = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
				homeDir, progressTo, progressIsTTY, nowFn = oldHome, oldProgress, oldIsTTY, oldNow
				resolved.path = ""
			})

			var out bytes.Buffer
			var mu sync.Mutex
			tick := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
			Tag, Version, Revision, SHA256, goos, goarch = "v1.0.45-1", "1.0.45-1", testRevision, hex.EncodeToString(sum[:]), "linux", "amd64"
			homeDir = func() (string, error) { return home, nil }
			progressTo = &out
			progressIsTTY = func(io.Writer) bool { return tty }
			nowFn = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				tick = tick.Add(200 * time.Millisecond)
				return tick
			}
			resolved.path = ""

			dest, err := Path(context.Background())
			if err != nil {
				t.Fatalf("Path(unknown len, tty=%v): %v", tty, err)
			}
			gotBytes, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(gotBytes, raw) {
				t.Fatalf("unpacked binary mismatch")
			}
			text := out.String()
			if !strings.Contains(text, "downloaded") || !strings.Contains(text, "verified SHA-256 -> ") {
				t.Fatalf("unexpected unknown-length output (tty=%v):\n%s", tty, text)
			}
			if !tty && strings.Contains(text, "\r") {
				t.Fatalf("non-TTY unknown-length output must not contain \\r:\n%q", text)
			}
		})
	}
}

func TestDownloadErrorIncludesDirectURLAndManualFallbackHints(t *testing.T) {
	home := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	t.Setenv(DownloadEnv, server.URL)

	saved := []string{Tag, Version, Revision, SHA256, goos, goarch}
	oldHome, oldProgress := homeDir, progressTo
	t.Cleanup(func() {
		Tag, Version, Revision, SHA256, goos, goarch = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
		homeDir, progressTo = oldHome, oldProgress
		resolved.path = ""
	})
	Tag, Version, Revision, SHA256, goos, goarch = "v1.0.45-1", "1.0.45-1", testRevision, strings.Repeat("a", 64), "linux", "amd64"
	homeDir = func() (string, error) { return home, nil }
	progressTo = io.Discard
	resolved.path = ""

	_, err := Path(context.Background())
	if err == nil {
		t.Fatal("expected HTTP 502 error")
	}
	msg := err.Error()
	for _, want := range []string{
		"HTTP 502",
		server.URL + "/v1.0.45-1/gbx-runtime-linux-amd64.gz",
		SourceRepository + "/releases/tag/v1.0.45-1",
		"GBX_GROK_BIN",
		DownloadEnv,
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q:\n%s", want, msg)
		}
	}
}

func TestDownloadProgressNonTTYMilestonesAndTTYAbort(t *testing.T) {
	// Deterministic unit test for milestone transitions (25/50/75/100) without \r.
	var nonTTY bytes.Buffer
	tick := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	p := newDownloadProgress(bytes.NewReader(make([]byte, 4000)), 4000, &nonTTY, false, func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	})
	buf := make([]byte, 1000)
	for range 4 {
		if _, err := io.ReadFull(p, buf); err != nil {
			t.Fatal(err)
		}
	}
	p.Finish()
	got := nonTTY.String()
	if strings.Contains(got, "\r") {
		t.Fatalf("non-TTY output contains \\r: %q", got)
	}
	for _, want := range []string{"25%", "50%", "75%", "100%"} {
		if !strings.Contains(got, want) {
			t.Fatalf("non-TTY milestones missing %q:\n%s", want, got)
		}
	}

	// TTY Abort after partial progress terminates the \r line cleanly with \n.
	var ttyBuf bytes.Buffer
	tp := newDownloadProgress(bytes.NewReader(make([]byte, 1000)), 4000, &ttyBuf, true, func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	})
	if _, err := io.ReadFull(tp, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	tp.Abort()
	if !strings.HasSuffix(ttyBuf.String(), "\n") || !strings.Contains(ttyBuf.String(), "ETA ") {
		t.Fatalf("unexpected TTY partial/abort output: %q", ttyBuf.String())
	}
}
