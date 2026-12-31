// Package grokbundle manages the open-source agent runtime that a gbx release
// pins. Releases consume prebuilt archives published by
// acpldev/gbx-runtime-gb at the tag in third_party/grok-build/VERSION and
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
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/fsutil"
	"github.com/acpldev/gbx/internal/termutil"
)

// Set with -ldflags -X by scripts/build-release.sh.
var (
	// Tag is the GitHub Release tag in acpldev/gbx-runtime-gb (e.g. v1.0.45 or v1.0.45-1).
	Tag = ""
	// Version is the runtime version declared by the pinned release (e.g. 1.0.45 or 1.0.45-1).
	Version = ""
	// Revision is the full acpldev/gbx-runtime-gb commit gbx pins.
	Revision = ""
	// SHA256 is the digest of this platform's gbx-runtime-<platform>.gz archive.
	SHA256 = ""
)

// SourceRepository is where the pinned runtime source lives.
const SourceRepository = "https://github.com/acpldev/gbx-runtime-gb"

// DownloadEnv overrides the release download base, for mirrors and tests.
const DownloadEnv = "GBX_GROK_DOWNLOAD_URL"

const defaultDownloadBase = "https://github.com/acpldev/gbx-runtime-gb/releases/download"

// maxBinaryBytes caps the unpacked size of a download.
var maxBinaryBytes int64 = 512 << 20

// maxArchiveTrailingBytes caps trailing bytes hashed after the gzip stream.
const maxArchiveTrailingBytes int64 = 4 << 20

// Replaceable in tests.
var (
	homeDir                 = os.UserHomeDir
	httpClient              = &http.Client{Timeout: 15 * time.Minute}
	progressTo    io.Writer = os.Stderr
	progressIsTTY           = isTerminalWriter
	nowFn                   = time.Now
	goos                    = runtime.GOOS
	goarch                  = runtime.GOARCH
)

const (
	progressDrawInterval     = 100 * time.Millisecond
	progressBarWidth         = 20
	progressUnknownChunkStep = 16 << 20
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

// ReleaseTag names the GitHub release in acpldev/gbx-runtime-gb that hosts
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

// RuntimeVersion returns the pinned gbx-runtime-gb version label (e.g. "1.0.45-1").
func RuntimeVersion() string {
	if version := strings.TrimSpace(Version); version != "" {
		return version
	}
	if tag := strings.TrimPrefix(ReleaseTag(), "v"); tag != "" {
		return tag
	}
	return "unknown"
}

// Describe is the one-line summary printed by gbx doctor.
func Describe() string {
	if !Available() {
		return "not pinned by this build"
	}
	return fmt.Sprintf("%s (acpldev/gbx-runtime-gb@%s)", RuntimeVersion(), ShortRevision())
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
	url := DownloadURL()
	out := progressWriter()
	fmt.Fprintf(out, "gbx: downloading open-source runtime %s (acpldev/gbx-runtime-gb@%s) — once per runtime release\n", runtimeVersionLabel(), ShortRevision())
	fmt.Fprintf(out, "  from: %s\n", url)
	if err := download(ctx, url, path); err != nil {
		return "", formatDownloadError(ReleaseTag(), url, err)
	}
	pruneOld(root, filepath.Base(dir))
	resolved.path = path
	return path, nil
}

func runtimeVersionLabel() string {
	if v := strings.TrimSpace(Version); v != "" {
		return v
	}
	if v := strings.TrimPrefix(ReleaseTag(), "v"); v != "" {
		return v
	}
	return "unknown"
}

func progressWriter() io.Writer {
	if progressTo == nil {
		return io.Discard
	}
	return progressTo
}

func isTerminalWriter(w io.Writer) bool {
	if w == nil {
		return false
	}
	if f, ok := w.(*os.File); ok {
		return termutil.IsTerminal(f.Fd())
	}
	return false
}

func formatDownloadError(tag, url string, err error) error {
	return fmt.Errorf(
		"download Grok Build %s: %w\n  url: %s\n  hint: you can download the runtime manually from GitHub Releases (%s/releases/tag/%s) and set GBX_GROK_BIN=/path/to/grok, or set a mirror via %s",
		tag, err, url, SourceRepository, tag, DownloadEnv,
	)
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

	out := progressWriter()
	progress := newDownloadProgress(resp.Body, resp.ContentLength, out, progressIsTTY(out), nowFn)
	defer progress.Abort()

	digest := sha256.New()
	archive, err := gzip.NewReader(io.TeeReader(progress, digest))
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
	trailing, err := io.Copy(io.Discard, io.LimitReader(io.TeeReader(progress, digest), maxArchiveTrailingBytes+1))
	if err != nil {
		return err
	}
	if trailing > maxArchiveTrailingBytes {
		return fmt.Errorf("archive contains unexpected trailing data beyond %d bytes", maxArchiveTrailingBytes)
	}
	progress.Finish()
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
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	fmt.Fprintf(out, "  verified SHA-256 -> %s\n", dest)
	return nil
}

type downloadProgress struct {
	reader        io.Reader
	total         int64
	done          int64
	w             io.Writer
	isTTY         bool
	now           func() time.Time
	startedAt     time.Time
	lastDraw      time.Time
	lastLineLen   int
	drewTTYLine   bool
	finished      bool
	nextMilestone int // index into nonTTYMilestones (25, 50, 75)
	nextUnknownAt int64
}

var nonTTYMilestones = [...]int{25, 50, 75}

func newDownloadProgress(r io.Reader, total int64, w io.Writer, isTTY bool, clock func() time.Time) *downloadProgress {
	if clock == nil {
		clock = time.Now
	}
	if w == nil {
		w = io.Discard
	}
	return &downloadProgress{
		reader:        r,
		total:         total,
		w:             w,
		isTTY:         isTTY,
		now:           clock,
		startedAt:     clock(),
		nextUnknownAt: progressUnknownChunkStep,
	}
}

func (p *downloadProgress) Read(buf []byte) (int, error) {
	n, err := p.reader.Read(buf)
	if n > 0 {
		p.done += int64(n)
		p.onProgress()
	}
	return n, err
}

func (p *downloadProgress) onProgress() {
	if p.w == nil || p.w == io.Discard {
		return
	}
	now := p.now()
	if p.isTTY {
		if !p.lastDraw.IsZero() && now.Sub(p.lastDraw) < progressDrawInterval {
			return
		}
		p.drawTTYLine(now, false)
		p.lastDraw = now
		return
	}
	if p.total > 0 {
		pct := int((p.done * 100) / p.total)
		if pct >= 100 {
			// Skip intermediate milestones when a single read completes the archive;
			// Finish() prints the final 100% summary line.
			p.nextMilestone = len(nonTTYMilestones)
			return
		}
		crossed := -1
		for p.nextMilestone < len(nonTTYMilestones) && pct >= nonTTYMilestones[p.nextMilestone] {
			crossed = nonTTYMilestones[p.nextMilestone]
			p.nextMilestone++
		}
		if crossed > 0 {
			p.writeNonTTYMilestone(crossed, now, false)
		}
		return
	}
	if p.done >= p.nextUnknownAt {
		p.writeNonTTYUnknown(now, false)
		for p.nextUnknownAt <= p.done {
			p.nextUnknownAt += progressUnknownChunkStep
		}
	}
}

func (p *downloadProgress) Finish() {
	if p.finished {
		return
	}
	p.finished = true
	if p.w == nil || p.w == io.Discard {
		return
	}
	now := p.now()
	if p.isTTY {
		p.drawTTYLine(now, true)
		fmt.Fprint(p.w, "\n")
		p.drewTTYLine = false
		return
	}
	if p.total > 0 {
		p.writeNonTTYMilestone(100, now, true)
	} else {
		p.writeNonTTYUnknown(now, true)
	}
}

func (p *downloadProgress) Abort() {
	if p.finished || !p.drewTTYLine || p.w == nil || p.w == io.Discard {
		return
	}
	p.finished = true
	p.drewTTYLine = false
	fmt.Fprint(p.w, "\n")
}

func (p *downloadProgress) drawTTYLine(now time.Time, final bool) {
	elapsed := now.Sub(p.startedAt)
	speed := computeBytesPerSec(p.done, elapsed)

	var line string
	if p.total > 0 {
		done := p.done
		if final && done < p.total {
			done = p.total
		}
		frac := float64(done) / float64(p.total)
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		pct := int(math.Round(frac * 100))
		if final {
			pct = 100
			frac = 1
		}
		filled := int(math.Round(frac * progressBarWidth))
		if filled < 0 {
			filled = 0
		}
		if filled > progressBarWidth {
			filled = progressBarWidth
		}
		bar := strings.Repeat("█", filled) + strings.Repeat("░", progressBarWidth-filled)
		sizePair := formatBytePair(done, p.total)
		var b strings.Builder
		fmt.Fprintf(&b, "  [%s] %3d%%  %s", bar, pct, sizePair)
		if speed > 0 {
			fmt.Fprintf(&b, "  %s/s", formatByteRate(speed))
		}
		if !final && speed > 0 && done < p.total {
			etaSec := float64(p.total-done) / speed
			if etaSec > 0 && etaSec < float64(24*365*time.Hour/time.Second) {
				eta := time.Duration(etaSec * float64(time.Second))
				fmt.Fprintf(&b, "  ETA %s", formatETA(eta))
			}
		}
		line = b.String()
	} else {
		label := "downloading..."
		if final {
			label = "downloaded"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "  %s  %s", label, formatByteSize(p.done))
		if speed > 0 {
			fmt.Fprintf(&b, "  %s/s", formatByteRate(speed))
		}
		line = b.String()
	}

	visLen := len([]rune(line))
	pad := ""
	if p.lastLineLen > visLen {
		pad = strings.Repeat(" ", p.lastLineLen-visLen)
	}
	p.lastLineLen = visLen
	p.drewTTYLine = true
	fmt.Fprintf(p.w, "\r%s%s", line, pad)
}

func (p *downloadProgress) writeNonTTYMilestone(pct int, now time.Time, final bool) {
	label := "downloading"
	if final {
		label = "downloaded"
	}
	elapsed := now.Sub(p.startedAt)
	speed := computeBytesPerSec(p.done, elapsed)
	sizePair := formatBytePair(p.done, p.total)
	if speed > 0 {
		fmt.Fprintf(p.w, "  %s: %d%% (%s, %s/s)\n", label, pct, sizePair, formatByteRate(speed))
	} else {
		fmt.Fprintf(p.w, "  %s: %d%% (%s)\n", label, pct, sizePair)
	}
}

func (p *downloadProgress) writeNonTTYUnknown(now time.Time, final bool) {
	label := "downloading"
	if final {
		label = "downloaded"
	}
	elapsed := now.Sub(p.startedAt)
	speed := computeBytesPerSec(p.done, elapsed)
	if speed > 0 {
		fmt.Fprintf(p.w, "  %s: %s (%s/s)\n", label, formatByteSize(p.done), formatByteRate(speed))
	} else {
		fmt.Fprintf(p.w, "  %s: %s\n", label, formatByteSize(p.done))
	}
}

func computeBytesPerSec(done int64, elapsed time.Duration) float64 {
	if done <= 0 || elapsed <= 0 {
		return 0
	}
	sec := elapsed.Seconds()
	if sec <= 0 {
		return 0
	}
	rate := float64(done) / sec
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return 0
	}
	return rate
}

func formatBytePair(done, total int64) string {
	const (
		kib = 1024
		mib = 1024 * 1024
	)
	switch {
	case total >= mib:
		return fmt.Sprintf("%.1f / %.1f MiB", float64(done)/mib, float64(total)/mib)
	case total >= kib:
		return fmt.Sprintf("%.1f / %.1f KiB", float64(done)/kib, float64(total)/kib)
	default:
		return fmt.Sprintf("%d / %d B", done, total)
	}
}

func formatByteSize(n int64) string {
	const (
		kib = 1024
		mib = 1024 * 1024
	)
	switch {
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/kib)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatByteRate(bytesPerSec float64) string {
	const (
		kib = 1024.0
		mib = 1024.0 * 1024.0
	)
	switch {
	case bytesPerSec >= mib:
		return fmt.Sprintf("%.1f MiB", bytesPerSec/mib)
	case bytesPerSec >= kib:
		return fmt.Sprintf("%.1f KiB", bytesPerSec/kib)
	default:
		return fmt.Sprintf("%.0f B", bytesPerSec)
	}
}

func formatETA(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	totalSec := int(math.Ceil(d.Seconds()))
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	mins := totalSec / 60
	secs := totalSec % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, secs)
	}
	hours := mins / 60
	mins = mins % 60
	return fmt.Sprintf("%dh%02dm", hours, mins)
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
