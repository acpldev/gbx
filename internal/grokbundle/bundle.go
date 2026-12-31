// Package grokbundle manages the open-source agent runtime that a gbx release
// pins. Releases consume prebuilt archives published by
// haiboyuwen/gbx-runtime-gb at the tag in third_party/grok-build/VERSION and
// stamp the tag, version, commit, and each platform's archive digest into gbx
// with -ldflags. gbx downloads the archive on first use, so upgrades that keep
// the same runtime release download nothing.
// Development builds pin nothing and use a system binary.
package grokbundle

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/fsutil"
)

// Set with -ldflags -X by scripts/build-release.sh.
var (
	// Tag is the GitHub Release tag in haiboyuwen/gbx-runtime-gb (e.g. v1.0.45 or v1.0.45-1).
	Tag = ""
	// Version is the runtime version declared by the pinned release (e.g. 1.0.45 or 1.0.45-1).
	Version = ""
	// Revision is the full haiboyuwen/gbx-runtime-gb commit gbx pins.
	Revision = ""
	// SHA256 is the digest of this platform's gbx-runtime-<platform>.gz archive.
	SHA256 = ""
)

// SourceRepository is where the pinned runtime source lives.
const SourceRepository = "https://github.com/haiboyuwen/gbx-runtime-gb"

// DownloadEnv overrides the release download base, for mirrors and tests.
const DownloadEnv = "GBX_GROK_DOWNLOAD_URL"

const defaultDownloadBase = "https://github.com/haiboyuwen/gbx-runtime-gb/releases/download"

// maxBinaryBytes caps the unpacked size of a download.
var maxBinaryBytes int64 = 512 << 20

// maxArchiveTrailingBytes caps trailing bytes hashed after the gzip stream.
const maxArchiveTrailingBytes int64 = 4 << 20

// Replaceable in tests.
var (
	homeDir              = os.UserHomeDir
	httpClient           = &http.Client{Timeout: 15 * time.Minute}
	progressTo io.Writer = os.Stderr
	goos                 = runtime.GOOS
	goarch               = runtime.GOARCH
)

var resolved struct {
	sync.Mutex
	path string
}

// Available reports whether this gbx pins a Grok Build runtime for its platform.
func Available() bool {
	return ReleaseTag() != "" && Revision != "" && SHA256 != "" && platform() != ""
}

// ShortRevision is the first 12 characters of Revision.
func ShortRevision() string {
	if len(Revision) > 12 {
		return Revision[:12]
	}
	return Revision
}

// ReleaseTag names the GitHub release in haiboyuwen/gbx-runtime-gb that hosts
// this runtime's binaries.
func ReleaseTag() string {
	if tag := strings.TrimSpace(Tag); tag != "" {
		return tag
	}
	if ver := strings.TrimSpace(Version); ver != "" {
		if strings.HasPrefix(ver, "v") {
			return ver
		}
		return "v" + ver
	}
	if rev := ShortRevision(); rev != "" {
		return "gbx-runtime-" + rev
	}
	return ""
}

// platform is the release asset suffix, matching the gbx assets.
func platform() string {
	switch goos + "/" + goarch {
	case "darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64":
		return goos + "-" + goarch
	}
	return ""
}

// AssetName is this platform's archive in the pinned runtime release.
func AssetName() string { return "gbx-runtime-" + platform() + ".gz" }

// Describe is the one-line summary printed by gbx version and doctor.
func Describe() string {
	if !Available() {
		return "not pinned by this build"
	}
	version := Version
	if version == "" {
		version = strings.TrimPrefix(ReleaseTag(), "v")
	}
	if version == "" {
		version = "unknown"
	}
	return fmt.Sprintf("%s (haiboyuwen/gbx-runtime-gb@%s)", version, ShortRevision())
}

// Dir is where the pinned binary lives: ~/.gbx/grok/<tag>-<commit>/.
func Dir() (string, error) {
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gbx", "grok", ReleaseTag()+"-"+ShortRevision()), nil
}

func binaryPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "grok"), nil
}

// Installed returns the pinned binary when it is already on disk, without
// downloading anything.
func Installed() (string, bool) {
	if !Available() {
		return "", false
	}
	path, err := binaryPath()
	if err != nil {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", false
	}
	if goos != "windows" && info.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	return path, true
}

// DownloadURL is where this platform's archive is published.
func DownloadURL() string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(DownloadEnv)), "/")
	if base == "" {
		base = defaultDownloadBase
	}
	return base + "/" + ReleaseTag() + "/" + AssetName()
}

// Path returns the pinned Grok Build runtime, downloading and verifying it the
// first time this release is needed. A gbx upgrade that keeps the release
// reuses it.
func Path(ctx context.Context) (string, error) {
	if !Available() {
		return "", errors.New("this gbx build does not pin a Grok Build")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved.Lock()
	defer resolved.Unlock()
	if resolved.path != "" {
		return resolved.path, nil
	}
	if path, ok := Installed(); ok {
		resolved.path = path
		return path, nil
	}
	path, err := binaryPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	root := filepath.Dir(dir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	unlock, err := fsutil.AcquireFileLock(ctx, filepath.Join(root, ".download.lock"))
	if err != nil {
		return "", fmt.Errorf("lock Grok Build cache: %w", err)
	}
	defer unlock()
	// Re-check after acquiring cross-process lock in case another process
	// completed the download while we waited.
	if installed, ok := Installed(); ok {
		resolved.path = installed
		return installed, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fmt.Fprintf(progressTo, "gbx: downloading open-source runtime %s (haiboyuwen/gbx-runtime-gb@%s), once per runtime release...\n", Version, ShortRevision())
	if err := download(ctx, DownloadURL(), path); err != nil {
		return "", fmt.Errorf("download Grok Build %s: %w", ReleaseTag(), err)
	}
	pruneOld(root, filepath.Base(dir))
	resolved.path = path
	return path, nil
}

func download(ctx context.Context, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	staging, err := os.CreateTemp(filepath.Dir(dest), ".grok.download-*")
	if err != nil {
		return err
	}
	tmp := staging.Name()
	defer os.Remove(tmp)
	defer staging.Close()

	digest := sha256.New()
	archive, err := gzip.NewReader(io.TeeReader(resp.Body, digest))
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	written, err := io.Copy(staging, io.LimitReader(archive, maxBinaryBytes+1))
	if err != nil {
		return err
	}
	if written > maxBinaryBytes {
		return fmt.Errorf("archive expands beyond %d bytes", maxBinaryBytes)
	}
	if err := archive.Close(); err != nil {
		return err
	}
	// Hash any bounded trailing bytes after the gzip stream so the digest covers
	// the complete archive without allowing an unbounded slowloris drain.
	trailing, err := io.Copy(io.Discard, io.LimitReader(io.TeeReader(resp.Body, digest), maxArchiveTrailingBytes+1))
	if err != nil {
		return err
	}
	if trailing > maxArchiveTrailingBytes {
		return fmt.Errorf("archive contains unexpected trailing data beyond %d bytes", maxArchiveTrailingBytes)
	}
	if got := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(got, SHA256) {
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, SHA256)
	}
	if err := staging.Sync(); err != nil {
		return err
	}
	if err := staging.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// pruneOld removes binaries for runtime releases or legacy rev-* commits this
// gbx no longer pins. A binary an older gbx is still running stays usable on Unix.
func pruneOld(root, keep string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != keep &&
			(strings.HasPrefix(entry.Name(), "rev-") || strings.HasPrefix(entry.Name(), "v")) {
			_ = os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
}
