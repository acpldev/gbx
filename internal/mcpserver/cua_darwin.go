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
)

//go:embed cua_helper_darwin.swift
var darwinCUAHelperSource string

type darwinCUABackend struct {
	mu         sync.Mutex
	binPath    string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	lines      <-chan cuaHelperLine
	readerDone <-chan struct{}
	readerStop chan struct{}
	stderr     boundedTailBuffer
	cacheDir   string
	generation atomic.Uint64
}

func newDefaultCUABackend() CUABackend {
	return &darwinCUABackend{stderr: boundedTailBuffer{max: 16 << 10}}
}

func (b *darwinCUABackend) Generation() uint64 {
	return b.generation.Load()
}

func (b *darwinCUABackend) ensureBinary(ctx context.Context) (string, error) {
	if b.binPath != "" {
		if _, err := os.Stat(b.binPath); err == nil {
			return b.binPath, nil
		}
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
		b.binPath = binPath
		return binPath, nil
	}

	release, ready, err := acquireCompileLock(ctx, binPath)
	if err != nil {
		return "", fmt.Errorf("wait for macOS CUA helper build lock: %w", err)
	}
	if ready {
		b.binPath = binPath
		return binPath, nil
	}
	defer release()

	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		if _, statErr := os.Stat("/usr/bin/swiftc"); statErr == nil {
			swiftc = "/usr/bin/swiftc"
		} else {
			return "", errors.New("macOS swiftc not found; install Xcode Command Line Tools (`xcode-select --install`) to use --enable-computer-use")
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
	compileCmd := exec.CommandContext(ctx, swiftc,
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
	b.binPath = binPath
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
	cmd := exec.Command(binPath)
	cmd.Env = commandEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	b.stderr.Reset()
	cmd.Stderr = &b.stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start macOS CUA helper: %w", err)
	}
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
	}(stdout, readerStop)

	b.cmd = cmd
	b.stdin = stdin
	b.lines = lines
	b.readerDone = readerDone
	b.readerStop = readerStop
	b.generation.Add(1)
	return nil
}

func (b *darwinCUABackend) stopLocked() {
	if b.readerStop != nil {
		close(b.readerStop)
		b.readerStop = nil
	}
	if b.stdin != nil {
		_ = b.stdin.Close()
		b.stdin = nil
	}
	if b.cmd != nil {
		if b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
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
		_ = b.cmd.Wait()
		b.cmd = nil
	}
	b.lines = nil
}

func (b *darwinCUABackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopLocked()
	return nil
}

func (b *darwinCUABackend) Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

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
	case res := <-b.lines:
		if res.err != nil {
			errMsg := strings.TrimSpace(b.stderr.String())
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
