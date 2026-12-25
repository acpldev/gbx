package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/mcpbridge"
	"github.com/acpldev/gbx/internal/process"
)

const maxMCPExecConcurrency = 8

type limitedExecBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedExecBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedExecBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedExecBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func mcpExecShellCommand(command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd.exe", "/d", "/s", "/c", command)
	}
	return exec.Command("/bin/sh", "-c", command)
}

// mcpExecEnv builds an unsandboxed host command environment that scrubs GBX
// serve/MCP secrets and enriches developer PATH without injecting any LLM
// provider credentials.
func mcpExecEnv() []string {
	inherited := os.Environ()
	out := make([]string, 0, len(inherited)+4)
	var pathVal string
	pathIdx := -1
	for _, entry := range inherited {
		key, val, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GBX_SERVE_") ||
			strings.HasPrefix(upper, "GBX_MCP_SERVE_") {
			continue
		}
		if upper == "PATH" {
			pathIdx = len(out)
			pathVal = val
		}
		out = append(out, entry)
	}
	enriched := mcpbridge.EnrichDeveloperPath(pathVal)
	if pathIdx >= 0 {
		out[pathIdx] = "PATH=" + enriched
	} else if enriched != "" {
		out = append(out, "PATH="+enriched)
	}
	out = append(out, "CI=1", "GIT_TERMINAL_PROMPT=0")
	return out
}

func resolveMCPExecCwd(wsDir, rawCwd string) (string, error) {
	trimmed := strings.TrimSpace(rawCwd)
	if trimmed == "" || trimmed == "." {
		return wsDir, nil
	}
	if filepath.IsAbs(trimmed) {
		return "", errors.New("cwd must be a workspace-relative path")
	}
	cleanRel := filepath.Clean(trimmed)
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("cwd escapes workspace")
	}
	for _, seg := range strings.Split(filepath.ToSlash(cleanRel), "/") {
		if strings.EqualFold(seg, ".git") {
			return "", errors.New("cwd cannot point inside .git")
		}
	}
	realWS, err := filepath.EvalSymlinks(wsDir)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	candidate := filepath.Join(wsDir, cleanRel)
	realCand, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve cwd %q: %w", trimmed, err)
	}
	if !pathWithinDir(realCand, realWS) {
		return "", errors.New("cwd symlink resolves outside workspace")
	}
	info, err := os.Stat(realCand)
	if err != nil {
		return "", fmt.Errorf("stat cwd %q: %w", trimmed, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cwd %q is not a directory", trimmed)
	}
	return realCand, nil
}

// handleMCPExec executes a non-interactive build/test/lint command directly on
// the unsandboxed host for `gbx mcp-server` clients (zero LLM / provider calls).
func (s *Server) handleMCPExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.closing.Load() {
		writeError(w, http.StatusServiceUnavailable, ErrClosing.Error())
		return
	}

	var req mcpbridge.ExecRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	commandStr := strings.TrimSpace(req.Command)
	if commandStr == "" {
		writeError(w, http.StatusBadRequest, "command is required")
		return
	}
	wsDir, err := s.validateMCPWorkspace(req.WorkspacePath)
	if err != nil {
		if errors.Is(err, ErrWorkspaceNotServed) {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	targetDir, err := resolveMCPExecCwd(wsDir, req.Cwd)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = mcpbridge.DefaultExecTimeoutSec
	} else if timeoutSec > mcpbridge.MaxExecTimeoutSec {
		timeoutSec = mcpbridge.MaxExecTimeoutSec
	}

	if s.mcpExecSem != nil {
		select {
		case s.mcpExecSem <- struct{}{}:
			defer func() { <-s.mcpExecSem }()
		case <-r.Context().Done():
			return
		}
	}
	if s.closing.Load() {
		writeError(w, http.StatusServiceUnavailable, ErrClosing.Error())
		return
	}
	if s.presence != nil {
		release := s.presence.acquireLease()
		defer release()
	}

	execCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := mcpExecShellCommand(commandStr)
	cmd.Dir = targetDir
	cmd.Env = mcpExecEnv()
	process.ConfigureGroup(cmd)

	stdout := &limitedExecBuffer{limit: mcpbridge.MaxExecOutputBytes}
	stderr := &limitedExecBuffer{limit: mcpbridge.MaxExecOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	started := time.Now()
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("start command: %v", err))
		return
	}
	stopKill := context.AfterFunc(execCtx, func() {
		process.KillTree(cmd)
	})
	waitErr := cmd.Wait()
	stopKill()
	durationMs := time.Since(started).Milliseconds()

	timedOut := errors.Is(execCtx.Err(), context.DeadlineExceeded)
	if !timedOut && r.Context().Err() != nil {
		// Caller disconnected / cancelled request.
		return
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if timedOut {
			exitCode = -1
		} else {
			writeError(w, http.StatusInternalServerError, waitErr.Error())
			return
		}
	}
	if timedOut && exitCode == 0 {
		exitCode = -1
	}

	writeJSON(w, http.StatusOK, mcpbridge.ExecResult{
		ExitCode:         exitCode,
		TimedOut:         timedOut,
		DurationMs:       durationMs,
		Stdout:           stdout.String(),
		Stderr:           stderr.String(),
		StdoutTruncated:  stdout.Truncated(),
		StderrTruncated:  stderr.Truncated(),
		ExecutionBackend: mcpbridge.BackendServe,
	})
}
