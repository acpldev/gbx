//go:build darwin

package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acpldev/gbx/internal/paths"
	"github.com/acpldev/gbx/internal/process"
)

//go:embed cua_helper_darwin.swift
var darwinCUAHelperSource string

var errCUABackendClosed = errors.New("macOS CUA backend closed")

type darwinCUABackend struct {
	initOnce   sync.Once
	sem        chan struct{}
	closedCh   chan struct{}
	closeOnce  sync.Once
	binPath    atomic.Value // string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdoutR    *os.File
	lines      <-chan cuaHelperLine
	readerDone <-chan struct{}
	readerStop chan struct{}
	stderr     *boundedTailBuffer
	cacheDir   string
	generation atomic.Uint64

	idleMu    sync.Mutex
	idleTimer *time.Timer
	idleSeq   uint64

	// Unexported test overrides (zero in production).
	swiftcPath    string
	commandPath   string
	compileBudget time.Duration
	waitTimeout   time.Duration
	idleTimeout   time.Duration // <0 disables idle reaping; 0 uses cuaIdleTimeout
}

func newDefaultCUABackend() CUABackend {
	b := &darwinCUABackend{}
	b.initSync()
	return b
}

func (b *darwinCUABackend) initSync() {
	b.initOnce.Do(func() {
		b.sem = make(chan struct{}, 1)
		b.closedCh = make(chan struct{})
	})
}

func (b *darwinCUABackend) acquire(ctx context.Context) error {
	b.initSync()
	select {
	case <-b.closedCh:
		return errCUABackendClosed
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case b.sem <- struct{}{}:
		// Re-check closedCh and ctx after acquiring because Go's select chooses
		// pseudo-randomly when multiple cases are simultaneously ready.
		select {
		case <-b.closedCh:
			<-b.sem
			return errCUABackendClosed
		default:
		}
		if err := ctx.Err(); err != nil {
			<-b.sem
			return err
		}
		return nil
	case <-b.closedCh:
		return errCUABackendClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *darwinCUABackend) release() {
	<-b.sem
}

func (b *darwinCUABackend) cachedBinPath() string {
	if v := b.binPath.Load(); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (b *darwinCUABackend) setCachedBinPath(p string) {
	b.binPath.Store(p)
}

func (b *darwinCUABackend) stopWaitTimeout() time.Duration {
	if b.waitTimeout > 0 {
		return b.waitTimeout
	}
	return cuaStopWaitTimeout
}

func (b *darwinCUABackend) effectiveIdleTimeout() time.Duration {
	if b.idleTimeout < 0 {
		return 0
	}
	if b.idleTimeout > 0 {
		return b.idleTimeout
	}
	return cuaIdleTimeout
}

func (b *darwinCUABackend) cancelIdleTimer() {
	b.idleMu.Lock()
	b.idleSeq++
	if b.idleTimer != nil {
		b.idleTimer.Stop()
		b.idleTimer = nil
	}
	b.idleMu.Unlock()
}

func (b *darwinCUABackend) armIdleTimerLocked() {
	d := b.effectiveIdleTimeout()
	if d <= 0 || b.cmd == nil {
		return
	}
	b.idleMu.Lock()
	b.idleSeq++
	seq := b.idleSeq
	if b.idleTimer != nil {
		b.idleTimer.Stop()
	}
	b.idleTimer = time.AfterFunc(d, func() {
		b.reapIfIdle(seq)
	})
	b.idleMu.Unlock()
}

func (b *darwinCUABackend) reapIfIdle(seq uint64) {
	b.initSync()
	select {
	case <-b.closedCh:
		return
	default:
	}
	// Non-blocking try-acquire: if a Call() or Close() holds sem, skip reaping;
	// that caller will either re-arm the idle timer or tear down the helper.
	select {
	case b.sem <- struct{}{}:
	default:
		return
	}
	defer b.release()

	select {
	case <-b.closedCh:
		return
	default:
	}

	b.idleMu.Lock()
	stale := b.idleSeq != seq
	if !stale {
		b.idleTimer = nil
	}
	b.idleMu.Unlock()
	if stale || b.cmd == nil {
		return
	}
	b.stopLocked()
}

func (b *darwinCUABackend) compileContext(parent context.Context) (context.Context, context.CancelFunc) {
	b.initSync()
	budget := b.compileBudget
	if budget <= 0 {
		budget = cuaCompileTimeout
	}
	// Give swiftc first-compile an independent timeout budget (~90s) so a short
	// per-op deadline (15-25s) cannot kill compilation mid-flight, while still
	// honoring explicit cancellation (context.Canceled) and backend Close().
	compileCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), budget)
	stopParent := context.AfterFunc(parent, func() {
		if errors.Is(parent.Err(), context.Canceled) {
			cancel()
		}
	})
	stopClosed := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		select {
		case <-b.closedCh:
			cancel()
		case <-stopClosed:
		}
	}()
	return compileCtx, func() {
		stopParent()
		stopOnce.Do(func() {
			close(stopClosed)
		})
		cancel()
	}
}

func (b *darwinCUABackend) Generation() uint64 {
	return b.generation.Load()
}

// Prepare ensures the compiled macOS CUA helper binary is ready before
// policyCUABackend starts the per-op timeout clock.
func (b *darwinCUABackend) Prepare(ctx context.Context) error {
	if b.commandPath != "" {
		return nil
	}
	if p := b.cachedBinPath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			return nil
		}
	}
	if err := b.acquire(ctx); err != nil {
		return err
	}
	defer b.release()
	_, err := b.ensureBinary(ctx)
	return err
}

func (b *darwinCUABackend) ensureBinary(ctx context.Context) (string, error) {
	b.initSync()
	if b.commandPath != "" {
		return b.commandPath, nil
	}
	if p := b.cachedBinPath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	select {
	case <-b.closedCh:
		return "", errCUABackendClosed
	default:
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	cacheDir := b.cacheDir
	if cacheDir == "" {
		dir, err := paths.CacheDir()
		if err != nil {
			dir = filepath.Join(os.TempDir(), "gbx-cache")
		}
		cacheDir = dir
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("create CUA helper cache dir: %w", err)
	}

	sum := sha256.Sum256([]byte(darwinCUAHelperSource))
	hash := hex.EncodeToString(sum[:8])
	binPath := filepath.Join(cacheDir, "cua-helper-"+hash)
	if info, err := os.Stat(binPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		b.setCachedBinPath(binPath)
		return binPath, nil
	}

	compileCtx, compileCancel := b.compileContext(ctx)
	defer compileCancel()

	release, ready, err := acquireCompileLock(compileCtx, binPath)
	if err != nil {
		return "", fmt.Errorf("wait for macOS CUA helper build lock: %w", err)
	}
	if ready {
		b.setCachedBinPath(binPath)
		return binPath, nil
	}
	defer release()

	swiftc := b.swiftcPath
	if swiftc == "" {
		var lookErr error
		swiftc, lookErr = exec.LookPath("swiftc")
		if lookErr != nil {
			if _, statErr := os.Stat("/usr/bin/swiftc"); statErr == nil {
				swiftc = "/usr/bin/swiftc"
			} else {
				return "", errors.New("macOS swiftc not found; install Xcode Command Line Tools (`xcode-select --install`) to use --enable-computer-use")
			}
		}
	}

	tmpDir, err := os.MkdirTemp(cacheDir, "cua-build-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	srcFile := filepath.Join(tmpDir, "cua_helper.swift")
	if err := os.WriteFile(srcFile, []byte(darwinCUAHelperSource), 0o600); err != nil {
		return "", err
	}
	tmpOut := filepath.Join(tmpDir, "cua-helper")
	compileCmd := exec.CommandContext(compileCtx, swiftc,
		"-O",
		"-framework", "AppKit",
		"-framework", "ApplicationServices",
		"-framework", "Carbon",
		"-framework", "CoreGraphics",
		"-framework", "CoreText",
		"-framework", "ImageIO",
		"-framework", "ScreenCaptureKit",
		"-framework", "UniformTypeIdentifiers",
		srcFile,
		"-o", tmpOut,
	)
	compileCmd.Env = commandEnv()
	process.ConfigureGroup(compileCmd)
	compileCmd.Cancel = func() error {
		process.KillTree(compileCmd)
		return nil
	}
	compileCmd.WaitDelay = time.Second
	compileErr := boundedTailBuffer{max: 8 << 10}
	compileCmd.Stderr = &compileErr
	compileCmd.Stdout = &compileErr
	if err := compileCmd.Run(); err != nil {
		return "", fmt.Errorf("compile macOS CUA helper: %w: %s", err, strings.TrimSpace(compileErr.String()))
	}
	if err := os.Rename(tmpOut, binPath); err != nil {
		// Another process may have raced to populate the same hash binary.
		if _, statErr := os.Stat(binPath); statErr != nil {
			return "", err
		}
	}
	b.setCachedBinPath(binPath)
	return binPath, nil
}

func (b *darwinCUABackend) ensureProcess(ctx context.Context) error {
	if b.cmd != nil && b.cmd.Process != nil && b.cmd.ProcessState == nil && b.stdin != nil && b.lines != nil {
		return nil
	}
	b.stopLocked()
	binPath, err := b.ensureBinary(ctx)
	if err != nil {
		return err
	}
	select {
	case <-b.closedCh:
		return errCUABackendClosed
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(binPath)
	cmd.Env = commandEnv()
	process.ConfigureGroup(cmd)
	cmd.WaitDelay = b.stopWaitTimeout()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stdout = stdoutW
	stderrBuf := &boundedTailBuffer{max: 16 << 10}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return fmt.Errorf("start macOS CUA helper: %w", err)
	}
	// Close the child's write end in the parent so helper exit delivers EOF.
	_ = stdoutW.Close()

	lines := make(chan cuaHelperLine, 4)
	readerDone := make(chan struct{})
	readerStop := make(chan struct{})
	go func(r io.Reader, stop <-chan struct{}) {
		defer close(readerDone)
		br := bufio.NewReaderSize(r, 1<<20)
		for {
			line, rErr := br.ReadBytes('\n')
			select {
			case lines <- cuaHelperLine{line: line, err: rErr}:
			case <-stop:
				return
			}
			if rErr != nil {
				return
			}
		}
	}(stdoutR, readerStop)

	b.cmd = cmd
	b.stdin = stdin
	b.stdoutR = stdoutR
	b.stderr = stderrBuf
	b.lines = lines
	b.readerDone = readerDone
	b.readerStop = readerStop
	b.generation.Add(1)
	return nil
}

func (b *darwinCUABackend) stopLocked() {
	b.cancelIdleTimer()
	if b.readerStop != nil {
		close(b.readerStop)
		b.readerStop = nil
	}
	if b.stdin != nil {
		_ = b.stdin.Close()
		b.stdin = nil
	}
	if b.cmd != nil && b.cmd.Process != nil {
		process.KillTree(b.cmd)
	}
	if b.stdoutR != nil {
		_ = b.stdoutR.Close()
		b.stdoutR = nil
	}
	if b.readerDone != nil {
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-b.readerDone:
			timer.Stop()
		case <-timer.C:
		}
		b.readerDone = nil
	}
	if b.cmd != nil {
		cmd := b.cmd
		b.cmd = nil
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(waitDone)
		}()
		waitTimer := time.NewTimer(b.stopWaitTimeout())
		select {
		case <-waitDone:
			waitTimer.Stop()
		case <-waitTimer.C:
		}
	}
	b.lines = nil
}

func (b *darwinCUABackend) Close() error {
	b.initSync()
	b.closeOnce.Do(func() {
		close(b.closedCh)
	})
	b.sem <- struct{}{}
	defer b.release()
	b.stopLocked()
	return nil
}

func (b *darwinCUABackend) Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	if err := b.acquire(ctx); err != nil {
		return nil, err
	}
	b.cancelIdleTimer()
	defer func() {
		b.armIdleTimerLocked()
		b.release()
	}()

	if err := b.ensureProcess(ctx); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]any{
		"op":     op,
		"params": params,
	})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	if _, err := b.stdin.Write(payload); err != nil {
		// One retry after restarting a crashed helper.
		b.stopLocked()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if startErr := b.ensureProcess(ctx); startErr != nil {
			return nil, startErr
		}
		if _, wErr := b.stdin.Write(payload); wErr != nil {
			b.stopLocked()
			return nil, fmt.Errorf("write CUA helper request: %w", wErr)
		}
	}

	var line []byte
	select {
	case <-ctx.Done():
		b.stopLocked()
		return nil, ctx.Err()
	case <-b.closedCh:
		b.stopLocked()
		return nil, errCUABackendClosed
	case res := <-b.lines:
		if res.err != nil {
			var errMsg string
			if b.stderr != nil {
				errMsg = strings.TrimSpace(b.stderr.String())
			}
			b.stopLocked()
			if errMsg != "" {
				return nil, fmt.Errorf("CUA helper exited: %w (%s)", res.err, errMsg)
			}
			return nil, fmt.Errorf("CUA helper read error: %w", res.err)
		}
		line = res.line
	}

	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &env); err != nil {
		b.stopLocked()
		return nil, fmt.Errorf("decode CUA helper response: %w", err)
	}
	if !env.OK {
		if env.Error == "" {
			env.Error = "CUA helper operation failed"
		}
		return nil, errors.New(env.Error)
	}
	return env.Result, nil
}
