// Package selfupdate resolves gbx release versions, downloads and verifies
// release binaries against SHA256SUMS, and performs atomic in-place updates.
package selfupdate

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/termutil"
)

// RepoReleasesBase is the base URL for gbx's GitHub release asset downloads.
// Asset names are produced by .github/workflows/release.yml.
const RepoReleasesBase = "https://github.com/acpldev/gbx/releases/download"

// ReleaseArchiveSuffix is appended to a binary's asset name on GitHub releases:
// binaries ship gzip-compressed (about a third of their size).
const ReleaseArchiveSuffix = ".gz"

// MaxReleaseBinaryBytes caps the decompressed download so a corrupt or hostile
// archive cannot fill the disk. Release binaries are about 30 MiB.
var MaxReleaseBinaryBytes int64 = 256 << 20

const (
	defaultLatestReleaseAPI    = "https://api.github.com/repos/acpldev/gbx/releases/latest"
	defaultLatestReleaseWebURL = "https://github.com/acpldev/gbx/releases/latest"
)

// LatestReleaseAPI is the GitHub endpoint naming the newest published release.
var LatestReleaseAPI = defaultLatestReleaseAPI

// LatestReleaseWebURL is the non-API GitHub release redirect fallback used when
// LatestReleaseAPI is rate-limited (HTTP 403/429) or unreachable.
var LatestReleaseWebURL = defaultLatestReleaseWebURL

// HTTPClient is used for GitHub release metadata lookups.
var HTTPClient = &http.Client{Timeout: 10 * time.Second}

// RunCommand executes an external update command (go) attached to stdio.
func RunCommand(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Stdout, command.Stderr, command.Stdin = os.Stdout, os.Stderr, os.Stdin
	return command.Run()
}

// DefaultUpdateMethod returns "self" whenever a prebuilt release binary is
// published for this platform (including binaries under GOPATH/bin or GOBIN),
// falling back to "go" only on unsupported OS/architecture combinations.
func DefaultUpdateMethod() string {
	return DefaultUpdateMethodFor(runtime.GOOS, runtime.GOARCH)
}

// DefaultUpdateMethodFor picks the default update method for a GOOS/GOARCH pair.
func DefaultUpdateMethodFor(goos, goarch string) string {
	if _, err := ReleaseAssetNameFor(goos, goarch); err == nil {
		return "self"
	}
	return "go"
}

// GoInstallTarget returns the module@version argument for `go install`.
// Pinning a known release tag avoids waiting for GOPROXY's /@latest cache.
func GoInstallTarget(version string) string {
	if version != "" && version != "unknown" {
		return "github.com/acpldev/gbx@" + CanonicalReleaseTag(version)
	}
	return "github.com/acpldev/gbx@latest"
}

// DetectInstallMethod infers how this gbx was installed from where its binary
// lives: in a Go bin directory, or anywhere else (a downloaded release binary).
func DetectInstallMethod() string {
	path, err := os.Executable()
	if err != nil {
		return "self"
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return InstallMethodForPath(path, GoBinDirs())
}

// InstallMethodForPath classifies an executable path as "go" or "self".
func InstallMethodForPath(path string, goBins []string) string {
	dir := filepath.Dir(path)
	for _, bin := range goBins {
		if bin != "" && filepath.Clean(bin) == dir {
			return "go"
		}
	}
	return "self"
}

// GoBinDirs returns the directories where `go install` places binaries.
func GoBinDirs() []string {
	var dirs []string
	if gobin := os.Getenv("GOBIN"); gobin != "" {
		dirs = append(dirs, gobin)
	}
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			gopath = filepath.Join(home, "go")
		}
	}
	for _, entry := range filepath.SplitList(gopath) {
		dirs = append(dirs, filepath.Join(entry, "bin"))
	}
	return dirs
}

// FetchLatestReleaseVersion names the newest published GitHub release.
// When the default GitHub JSON API is rate-limited or unreachable, it falls
// back to the unthrottled /releases/latest HTTP redirect header.
func FetchLatestReleaseVersion() (string, error) {
	tag, unstable, err := fetchLatestReleaseAPI(LatestReleaseAPI)
	if err == nil {
		return tag, nil
	}
	// If the API returned an explicit draft/prerelease status, honor that
	// rejection instead of bypassing it through the web redirect.
	if unstable {
		return "", err
	}
	if LatestReleaseAPI == defaultLatestReleaseAPI && LatestReleaseWebURL != "" {
		if webTag, webErr := fetchLatestReleaseRedirect(LatestReleaseWebURL); webErr == nil {
			return webTag, nil
		}
	}
	return "", err
}

func fetchLatestReleaseAPI(endpoint string) (tag string, unstable bool, err error) {
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gbx-selfupdate")
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}

	var result struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return "", false, err
	}
	if result.TagName == "" {
		return "", false, fmt.Errorf("empty tag in response")
	}
	if result.Draft || result.Prerelease {
		return "", true, fmt.Errorf("latest release %s is not a stable release", result.TagName)
	}
	return CanonicalReleaseTag(result.TagName), false, nil
}

func fetchLatestReleaseRedirect(webURL string) (string, error) {
	client := &http.Client{
		Timeout:   HTTPClient.Timeout,
		Transport: HTTPClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest(http.MethodHead, webURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "gbx-selfupdate")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return parseReleaseTagFromRedirect(resp.Header.Get("Location"))
}

func parseReleaseTagFromRedirect(location string) (string, error) {
	const marker = "/releases/tag/"
	idx := strings.Index(location, marker)
	if idx < 0 {
		return "", fmt.Errorf("unexpected release redirect %q", location)
	}
	tag := location[idx+len(marker):]
	if cut := strings.IndexAny(tag, "?#/"); cut >= 0 {
		tag = tag[:cut]
	}
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "", fmt.Errorf("empty release tag in redirect %q", location)
	}
	return CanonicalReleaseTag(tag), nil
}

// ReleaseAssetName returns the GitHub release asset name for the current
// GOOS/GOARCH, matching the names produced by .github/workflows/release.yml.
func ReleaseAssetName() (string, error) {
	return ReleaseAssetNameFor(runtime.GOOS, runtime.GOARCH)
}

// ReleaseAssetNameFor returns the GitHub release asset name for a GOOS/GOARCH pair.
func ReleaseAssetNameFor(goos, goarch string) (string, error) {
	platform, arch := goos, goarch
	switch platform {
	case "darwin", "linux":
		if arch != "amd64" && arch != "arm64" {
			return "", fmt.Errorf("unsupported architecture for self-update: %s/%s", goos, goarch)
		}
	case "windows":
		if arch != "amd64" && arch != "arm64" {
			return "", fmt.Errorf("unsupported architecture for self-update: %s/%s", goos, goarch)
		}
		platform = "win32"
		if arch == "amd64" {
			arch = "x64"
		}
	default:
		return "", fmt.Errorf("unsupported platform for self-update: %s/%s", goos, goarch)
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	return fmt.Sprintf("gbx-%s-%s%s", platform, arch, ext), nil
}

// ReleaseChecksum fetches the release's SHA256SUMS and returns the digest
// listed for asset. A release without one for the asset is refused rather than
// installed unchecked.
func ReleaseChecksum(ctx context.Context, version, asset string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseDownloadURL(version, "SHA256SUMS"), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download SHA256SUMS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download SHA256SUMS: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	return ChecksumFor(string(data), asset)
}

// ChecksumFor finds asset in sha256sum output ("<hex>  <name>" per line).
func ChecksumFor(sums, asset string) (string, error) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset && len(fields[0]) == 64 {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS lists no checksum for %s", asset)
}

// ReleaseDownloadURL resolves a release asset download URL. When the version is
// known it pins the exact release; otherwise it follows GitHub's /latest redirect.
func ReleaseDownloadURL(version, asset string) string {
	if version != "" && version != "unknown" {
		return fmt.Sprintf("%s/%s/%s", RepoReleasesBase, CanonicalReleaseTag(version), asset)
	}
	return fmt.Sprintf("https://github.com/acpldev/gbx/releases/latest/download/%s", asset)
}

// CanonicalReleaseTag names a version in release-tag form ("vX.Y.Z").
func CanonicalReleaseTag(version string) string {
	return "v" + strings.TrimPrefix(strings.TrimSpace(version), "v")
}

// DownloadReleaseBinary streams the gzip-compressed release asset at url into
// dest, decompressing on the way. A progress bar (of compressed bytes) is drawn
// on stderr when stderr is a terminal and the server reports a content length.
func DownloadReleaseBinary(ctx context.Context, url, dest, wantSHA256 string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(dest)
		}
	}()

	progress := &DownloadProgress{
		Reader: resp.Body,
		Total:  resp.ContentLength,
		IsTerm: termutil.IsTerminal(os.Stderr.Fd()),
	}
	digest := sha256.New()
	archive, err := gzip.NewReader(io.TeeReader(progress, digest))
	if err != nil {
		return fmt.Errorf("download is not a gzip release archive: %w", err)
	}
	// Read one byte past the limit so an oversized archive is detected rather
	// than silently truncated.
	written, err := io.Copy(f, io.LimitReader(archive, MaxReleaseBinaryBytes+1))
	if err != nil {
		return fmt.Errorf("decompress release archive: %w", err)
	}
	if written > MaxReleaseBinaryBytes {
		return fmt.Errorf("release archive expands beyond %s", HumanSize(MaxReleaseBinaryBytes))
	}
	if err = archive.Close(); err != nil {
		return fmt.Errorf("decompress release archive: %w", err)
	}
	// gzip stops at the end of its stream; drain any trailing bytes so the
	// digest covers the whole downloaded file.
	if _, err = io.Copy(digest, progress); err != nil {
		return fmt.Errorf("read release archive: %w", err)
	}
	if wantSHA256 != "" {
		if got := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(got, wantSHA256) {
			return fmt.Errorf("release archive checksum mismatch: got %s, want %s", got, wantSHA256)
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = ValidateReleaseBinary(dest); err != nil {
		return err
	}

	if progress.IsTerm {
		renderDownloadProgress(progress.Done, progress.Total)
		fmt.Fprintln(os.Stderr)
	} else {
		fmt.Fprintf(os.Stderr, "Downloaded %s (%s unpacked)\n", HumanSize(progress.Done), HumanSize(written))
	}
	return nil
}

// DownloadProgress counts the compressed bytes read from the response and
// redraws the progress bar at most every 60ms.
type DownloadProgress struct {
	Reader   io.Reader
	Total    int64
	Done     int64
	IsTerm   bool
	lastDraw time.Time
}

func (p *DownloadProgress) Read(buf []byte) (int, error) {
	n, err := p.Reader.Read(buf)
	p.Done += int64(n)
	if p.IsTerm && n > 0 && time.Since(p.lastDraw) >= 60*time.Millisecond {
		renderDownloadProgress(p.Done, p.Total)
		p.lastDraw = time.Now()
	}
	return n, err
}

// ValidateReleaseBinary inspects path without executing downloaded code.
// Accept both package builds and release builds made from main.go (which list
// this module as a dependency).
func ValidateReleaseBinary(path string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("download is not a Go executable: %w", err)
	}
	const module = "github.com/acpldev/gbx"
	ours := info.Path == module || info.Main.Path == module
	if info.Path == "command-line-arguments" {
		for _, dep := range info.Deps {
			if dep.Path == module {
				ours = true
			}
		}
	}
	if !ours {
		return fmt.Errorf("download is not a gbx executable")
	}
	settings := make(map[string]string)
	for _, entry := range info.Settings {
		settings[entry.Key] = entry.Value
	}
	if settings["GOOS"] != runtime.GOOS || settings["GOARCH"] != runtime.GOARCH {
		return fmt.Errorf("download targets %s/%s, expected %s/%s", settings["GOOS"], settings["GOARCH"], runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// renderDownloadProgress draws a single-line progress bar. A missing content
// length falls back to an unbounded byte counter.
func renderDownloadProgress(done, total int64) {
	const width = 30
	if total <= 0 {
		fmt.Fprintf(os.Stderr, "\rDownloading... %s", HumanSize(done))
		return
	}
	frac := float64(done) / float64(total)
	if frac > 1 {
		frac = 1
	}
	filled := int(frac * width)
	bar := strings.Repeat("=", filled) + strings.Repeat("-", width-filled)
	fmt.Fprintf(os.Stderr, "\r[%s] %5.1f%% (%s / %s)", bar, frac*100, HumanSize(done), HumanSize(total))
}

// HumanSize renders a byte count with a binary-prefix suffix.
func HumanSize(n int64) string {
	const unit = 1024.0
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	i := -1
	for v >= unit && i < len(suffixes)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", v, suffixes[i])
}

// SelfUpdate downloads the current platform's release binary and atomically
// replaces the running gbx binary at os.Executable().
func SelfUpdate(ctx context.Context, version string) (string, error) {
	target, err := os.Executable()
	if err != nil {
		return "", err
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	return SelfUpdateTo(ctx, version, target)
}

// SelfUpdateTo downloads the current platform's release binary and atomically
// replaces target (on Windows, moving the running executable aside first).
func SelfUpdateTo(ctx context.Context, version, target string) (string, error) {
	asset, err := ReleaseAssetName()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(target)
	staging, err := os.CreateTemp(dir, "."+filepath.Base(target)+".download-*")
	if err != nil {
		return "", err
	}
	tmp := staging.Name()
	if err := staging.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	defer os.Remove(tmp)

	archive := asset + ReleaseArchiveSuffix
	wantSHA256, err := ReleaseChecksum(ctx, version, archive)
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := DownloadReleaseBinary(ctx, ReleaseDownloadURL(version, archive), tmp, wantSHA256); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		os.Remove(tmp)
		return "", err
	}

	return InstallReleaseBinary(target, tmp)
}

// InstallReleaseBinary validates downloaded, backs up target if present, and
// replaces target. On Windows, a running .exe cannot be overwritten directly,
// so the previous binary is moved aside first and restored if the install fails.
func InstallReleaseBinary(target, downloaded string) (backupPath string, err error) {
	if err := ValidateReleaseBinary(downloaded); err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		return installReleaseBinaryByRenameAside(target, downloaded)
	}
	current, err := os.Open(target)
	if os.IsNotExist(err) {
		if err := os.Rename(downloaded, target); err != nil {
			return "", fmt.Errorf("install missing binary: %w", err)
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer current.Close()
	info, err := current.Stat()
	if err != nil {
		return "", err
	}
	backup, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".backup-*")
	if err != nil {
		return "", err
	}
	backupPath = backup.Name()
	defer func() {
		_ = backup.Close()
		if err != nil {
			_ = os.Remove(backupPath)
		}
	}()
	if err = backup.Chmod(info.Mode().Perm()); err != nil {
		return backupPath, err
	}
	if _, err = io.Copy(backup, current); err != nil {
		return backupPath, err
	}
	if err = backup.Sync(); err != nil {
		return backupPath, err
	}
	if err = backup.Close(); err != nil {
		return backupPath, err
	}
	if err = os.Rename(downloaded, target); err != nil {
		return backupPath, fmt.Errorf("install new binary: %w", err)
	}
	return backupPath, nil
}

// installReleaseBinaryByRenameAside moves an existing target aside before
// placing downloaded at target so a running Windows executable can be replaced
// in place.
func installReleaseBinaryByRenameAside(target, downloaded string) (backupPath string, err error) {
	if _, statErr := os.Stat(target); os.IsNotExist(statErr) {
		if err := os.Rename(downloaded, target); err != nil {
			return "", fmt.Errorf("install missing binary: %w", err)
		}
		return "", nil
	} else if statErr != nil {
		return "", statErr
	}
	placeholder, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".backup-*")
	if err != nil {
		return "", err
	}
	backupPath = placeholder.Name()
	if err := placeholder.Close(); err != nil {
		_ = os.Remove(backupPath)
		return "", err
	}
	if err := os.Remove(backupPath); err != nil {
		return "", err
	}
	if err := os.Rename(target, backupPath); err != nil {
		return "", fmt.Errorf("move previous binary aside: %w", err)
	}
	if err := os.Rename(downloaded, target); err != nil {
		_ = os.Rename(backupPath, target)
		return "", fmt.Errorf("install new binary: %w", err)
	}
	return backupPath, nil
}
