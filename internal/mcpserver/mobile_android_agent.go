package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/process"
)

//go:embed gbx_touch_agent.jar
var androidTouchAgentJAR []byte

const (
	androidTouchAgentClass  = "com.acpldev.gbx.GbxTouchAgent"
	androidAgentRetryWindow = 30 * time.Second
)

// androidTouchClient is a persistent on-device input injector session for one Android serial.
type androidTouchClient interface {
	Command(ctx context.Context, line string) (string, error)
	DisplayInfo() (width, height, rotation int)
	Close() error
}

type androidAgentLine struct {
	text string
	err  error
}

type execAndroidTouchClient struct {
	sem      chan struct{} // 1-slot cancellable command lock ([M-P1-4])
	stateMu  sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    <-chan androidAgentLine
	done     <-chan struct{}
	stop     chan struct{}
	closedCh chan struct{}
	closed   bool
	width    int
	height   int
	rot      int
}

type androidTailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *androidTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit := b.max
	if limit <= 0 {
		limit = 8 << 10
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > limit {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-limit:]...)
	}
	return len(p), nil
}

func (b *androidTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

func androidTouchAgentRemotePath() string {
	sum := sha256.Sum256(androidTouchAgentJAR)
	return "/data/local/tmp/gbx-touch-" + hex.EncodeToString(sum[:8]) + ".jar"
}

func ensureAndroidTouchAgentDeployed(ctx context.Context, runner mobileCmdRunner, adbPath, serial string) (string, error) {
	if len(androidTouchAgentJAR) == 0 {
		return "", errors.New("embedded Android touch agent JAR is empty")
	}
	remote := androidTouchAgentRemotePath()

	// Fast path: already deployed on device; ensure read-only mode (required by Android 14+ DCL).
	probeCtx, probeCancel := context.WithTimeout(ctx, 4*time.Second)
	out, _, err := runner.Run(probeCtx, nil, adbPath, "-s", serial, "shell",
		fmt.Sprintf("[ -f %s ] && chmod 444 %s && echo READY", singleQuotePOSIX(remote), singleQuotePOSIX(remote)))
	probeCancel()
	if err == nil && strings.Contains(string(out), "READY") {
		return remote, nil
	}

	tmpFile, err := os.CreateTemp("", "gbx-touch-agent-*.jar")
	if err != nil {
		return "", fmt.Errorf("create temp android touch jar: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(androidTouchAgentJAR); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	defer func() { _ = os.Remove(tmpPath) }()

	// Clean stale older hashed jars before pushing so /data/local/tmp stays tidy.
	cleanCtx, cleanCancel := context.WithTimeout(ctx, 4*time.Second)
	_, _, _ = runner.Run(cleanCtx, nil, adbPath, "-s", serial, "shell", "rm -f /data/local/tmp/gbx-touch-*.jar")
	cleanCancel()

	pushCtx, pushCancel := context.WithTimeout(ctx, 8*time.Second)
	_, stderr, err := runner.Run(pushCtx, nil, adbPath, "-s", serial, "push", tmpPath, remote)
	pushCancel()
	if err != nil {
		return "", fmt.Errorf("adb push touch agent failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}

	chmodCtx, chmodCancel := context.WithTimeout(ctx, 4*time.Second)
	_, stderr, err = runner.Run(chmodCtx, nil, adbPath, "-s", serial, "shell", "chmod 444 "+singleQuotePOSIX(remote))
	chmodCancel()
	if err != nil {
		return "", fmt.Errorf("adb chmod touch agent failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return remote, nil
}

func startExecAndroidTouchClient(ctx context.Context, runner mobileCmdRunner, adbPath, serial string) (androidTouchClient, error) {
	if adbPath == "" {
		return nil, errors.New("adb binary not found")
	}
	if _, err := os.Stat(adbPath); err != nil {
		return nil, fmt.Errorf("adb executable unavailable: %w", err)
	}
	remote, err := ensureAndroidTouchAgentDeployed(ctx, runner, adbPath, serial)
	if err != nil {
		return nil, err
	}

	shellCmd := fmt.Sprintf("CLASSPATH=%s app_process / %s", singleQuotePOSIX(remote), androidTouchAgentClass)
	cmd := exec.Command(adbPath, "-s", serial, "shell", shellCmd)
	process.ConfigureGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderrBuf := &androidTailBuffer{max: 8 << 10}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start android touch agent: %w", err)
	}

	lines := make(chan androidAgentLine, 8)
	done := make(chan struct{})
	stop := make(chan struct{})
	go func(stopCh <-chan struct{}) {
		defer close(done)
		br := bufio.NewReaderSize(stdout, 64<<10)
		for {
			line, rErr := br.ReadString('\n')
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed != "" || rErr != nil {
				select {
				case lines <- androidAgentLine{text: trimmed, err: rErr}:
				case <-stopCh:
					return
				}
			}
			if rErr != nil {
				return
			}
		}
	}(stop)

	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	client := &execAndroidTouchClient{
		sem:      sem,
		cmd:      cmd,
		stdin:    stdin,
		lines:    lines,
		done:     done,
		stop:     stop,
		closedCh: make(chan struct{}),
	}

	// Wait for initial "READY <w> <h> <rot>" banner (skipping harmless ART warning lines).
	startDeadline := time.NewTimer(5 * time.Second)
	defer startDeadline.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = client.Close()
			return nil, ctx.Err()
		case <-startDeadline.C:
			_ = client.Close()
			return nil, fmt.Errorf("timed out waiting for android touch agent READY (%s)", stderrBuf.String())
		case msg := <-lines:
			if msg.err != nil && msg.text == "" {
				_ = client.Close()
				return nil, fmt.Errorf("android touch agent exited during startup: %v (%s)", msg.err, stderrBuf.String())
			}
			line := strings.TrimSpace(msg.text)
			if strings.HasPrefix(line, "READY") {
				w, h, rot := parseAgentDisplayTuple(strings.TrimPrefix(line, "READY"))
				client.width, client.height, client.rot = w, h, rot
				return client, nil
			}
			if strings.HasPrefix(line, "ERR ") {
				_ = client.Close()
				return nil, formatAndroidInjectError(errors.New(strings.TrimSpace(strings.TrimPrefix(line, "ERR "))))
			}
			// Ignore stray stderr/warning lines printed on stdout by some OEM ROMs before READY.
			if msg.err != nil {
				_ = client.Close()
				return nil, fmt.Errorf("android touch agent failed before READY: %v (%s)", msg.err, stderrBuf.String())
			}
		}
	}
}

func (c *execAndroidTouchClient) DisplayInfo() (int, int, int) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.width, c.height, c.rot
}

// acquireCommandLock takes the 1-slot command semaphore. Unlike a sync.Mutex it
// gives up as soon as ctx is done or the client is closed, so a caller queued
// behind a stuck command never outlives its own deadline.
func (c *execAndroidTouchClient) acquireCommandLock(ctx context.Context) error {
	select {
	case <-c.closedCh:
		return errors.New("android touch agent is closed")
	case <-ctx.Done():
		return ctx.Err()
	case <-c.sem:
		c.stateMu.Lock()
		closed := c.closed
		c.stateMu.Unlock()
		if closed {
			c.sem <- struct{}{}
			return errors.New("android touch agent is closed")
		}
		return nil
	}
}

func (c *execAndroidTouchClient) releaseCommandLock() {
	c.sem <- struct{}{}
}

func (c *execAndroidTouchClient) Command(ctx context.Context, line string) (string, error) {
	if err := c.acquireCommandLock(ctx); err != nil {
		return "", err
	}
	defer c.releaseCommandLock()

	c.stateMu.Lock()
	stdin := c.stdin
	closed := c.closed
	c.stateMu.Unlock()
	if closed || stdin == nil {
		return "", errors.New("android touch agent is closed")
	}
	if _, err := io.WriteString(stdin, strings.TrimSpace(line)+"\n"); err != nil {
		_ = c.Close()
		return "", fmt.Errorf("write to android touch agent: %w", err)
	}
	for {
		select {
		case <-c.closedCh:
			return "", errors.New("android touch agent is closed")
		case <-ctx.Done():
			_ = c.Close()
			return "", ctx.Err()
		case msg := <-c.lines:
			text := strings.TrimSpace(msg.text)
			if strings.HasPrefix(text, "OK") {
				payload := strings.TrimSpace(strings.TrimPrefix(text, "OK"))
				if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "DISPLAY") {
					if w, h, rot := parseAgentDisplayTuple(payload); w > 0 && h > 0 {
						c.stateMu.Lock()
						c.width, c.height, c.rot = w, h, rot
						c.stateMu.Unlock()
					}
				}
				return payload, nil
			}
			if strings.HasPrefix(text, "ERR") {
				errMsg := strings.TrimSpace(strings.TrimPrefix(text, "ERR"))
				return "", formatAndroidInjectError(errors.New(errMsg))
			}
			if msg.err != nil {
				_ = c.Close()
				return "", fmt.Errorf("android touch agent terminated unexpectedly: %w", msg.err)
			}
		}
	}
}

func (c *execAndroidTouchClient) Close() error {
	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		return nil
	}
	c.closed = true
	if c.closedCh != nil {
		close(c.closedCh)
	}
	stdin := c.stdin
	c.stdin = nil
	stop := c.stop
	c.stop = nil
	cmd := c.cmd
	done := c.done
	c.stateMu.Unlock()

	if stdin != nil {
		_, _ = io.WriteString(stdin, "QUIT\n")
		_ = stdin.Close()
	}
	if stop != nil {
		close(stop)
	}
	if cmd != nil && cmd.Process != nil {
		// Wait for the stdout reader goroutine to stop before calling cmd.Wait()
		// (required by os/exec.StdoutPipe). If the child stays silent and keeps
		// stdout open, kill the process tree so ReadString receives EOF.
		if done != nil {
			grace := time.NewTimer(200 * time.Millisecond)
			select {
			case <-done:
				grace.Stop()
			case <-grace.C:
				process.KillTree(cmd)
				killWait := time.NewTimer(500 * time.Millisecond)
				select {
				case <-done:
					killWait.Stop()
				case <-killWait.C:
				}
			}
		}
		// Closing stop may let the reader exit while a misbehaving child is
		// still running (for example flooding stdout while ignoring QUIT). Bound
		// cmd.Wait() with a short grace window and kill the process tree if needed.
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(waitDone)
		}()
		waitGrace := time.NewTimer(200 * time.Millisecond)
		select {
		case <-waitDone:
			waitGrace.Stop()
		case <-waitGrace.C:
			process.KillTree(cmd)
			<-waitDone
		}
	}
	return nil
}

func parseAgentDisplayTuple(s string) (int, int, int) {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) < 2 {
		return 0, 0, 0
	}
	w, _ := strconv.Atoi(fields[0])
	h, _ := strconv.Atoi(fields[1])
	rot := 0
	if len(fields) >= 3 {
		rot, _ = strconv.Atoi(fields[2])
	}
	return w, h, rot
}

// formatAndroidInjectError enriches Android OEM permission failures with an actionable tip.
func formatAndroidInjectError(err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "inject_events") || strings.Contains(lower, "securityexception") {
		return fmt.Errorf("%w (on Xiaomi/MIUI/HyperOS enable Developer Options -> 'USB debugging (Security settings)'; on OPPO/OnePlus/vivo enable 'Disable permission monitoring')", err)
	}
	return err
}

// isFastRawScreencapSerial reports whether serial is likely a local USB or emulator
// transport where uncompressed raw screencap beats on-device CPU PNG encoding.
func isFastRawScreencapSerial(serial string) bool {
	s := strings.TrimSpace(serial)
	if s == "" {
		return false
	}
	if strings.Contains(s, ":") || strings.Contains(s, "_adb-tls-") {
		return false
	}
	return true
}

// decodeAndroidRawScreencap decodes raw `adb exec-out screencap` output (no -p flag).
// Android 8-11 uses a 12-byte little-endian header (w, h, format); Android 12+ uses a
// 16-byte header (w, h, format, colorspace). Returns (*image.RGBA, true) on exact match.
func decodeAndroidRawScreencap(data []byte) (*image.RGBA, bool) {
	if len(data) < 16 {
		return nil, false
	}
	// Quick reject PNG/JPEG streams.
	if bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G'}) || bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}) {
		return nil, false
	}
	w := int(binary.LittleEndian.Uint32(data[0:4]))
	h := int(binary.LittleEndian.Uint32(data[4:8]))
	pixFmt := binary.LittleEndian.Uint32(data[8:12])
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return nil, false
	}
	// Android PixelFormat: 1 = RGBA_8888, 2 = RGBX_8888, 5 = BGRA_8888.
	if pixFmt != 1 && pixFmt != 2 && pixFmt != 5 {
		return nil, false
	}
	pixelBytes := w * h * 4
	var headerLen int
	switch len(data) - pixelBytes {
	case 16:
		headerLen = 16
	case 12:
		headerLen = 12
	default:
		return nil, false
	}

	pix := make([]uint8, pixelBytes)
	copy(pix, data[headerLen:])
	switch pixFmt {
	case 2: // RGBX_8888 -> force opaque alpha
		for i := 3; i < len(pix); i += 4 {
			pix[i] = 255
		}
	case 5: // BGRA_8888 -> swap R and B
		for i := 0; i < len(pix); i += 4 {
			pix[i], pix[i+2] = pix[i+2], pix[i]
		}
	}
	return &image.RGBA{
		Pix:    pix,
		Stride: w * 4,
		Rect:   image.Rect(0, 0, w, h),
	}, true
}

var (
	reSurfaceOrientation = regexp.MustCompile(`(?i)SurfaceOrientation\s*:\s*([0-3])`)
	reCurrentRotation    = regexp.MustCompile(`(?i)mCurrentRotation\s*=\s*(?:ROTATION_)?(0|90|180|270|[0-3])\b`)
)

// parseAndroidRotation extracts display rotation quadrant (0..3) from dumpsys output.
// Quadrants 1 (90°) and 3 (270°) indicate landscape orientation relative to natural portrait.
func parseAndroidRotation(out string) (int, bool) {
	if m := reSurfaceOrientation.FindStringSubmatch(out); len(m) == 2 {
		v, err := strconv.Atoi(m[1])
		if err == nil {
			return v, true
		}
	}
	if m := reCurrentRotation.FindStringSubmatch(out); len(m) == 2 {
		switch m[1] {
		case "0":
			return 0, true
		case "1", "90":
			return 1, true
		case "2", "180":
			return 2, true
		case "3", "270":
			return 3, true
		}
	}
	return 0, false
}
