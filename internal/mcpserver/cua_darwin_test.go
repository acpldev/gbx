//go:build darwin

package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestDarwinCUAHelperCompilesAndSelfTests(t *testing.T) {
	if _, err := exec.LookPath("swiftc"); err != nil {
		t.Skip("swiftc not installed")
	}
	b := &darwinCUABackend{cacheDir: t.TempDir()}
	defer b.Close()
	binPath, err := b.ensureBinary(context.Background())
	if err != nil {
		t.Fatalf("failed to compile embedded cua_helper_darwin.swift: %v", err)
	}
	if binPath == "" {
		t.Fatal("expected non-empty compiled binary path")
	}

	// Execute Swift helper pure-function selftest on macOS CI.
	raw, err := b.Call(context.Background(), "selftest", map[string]any{})
	if err != nil {
		t.Fatalf("macOS CUA helper selftest failed: %v", err)
	}
	var selfRes struct {
		OK     bool     `json:"ok"`
		Checks []string `json:"checks"`
	}
	if err := json.Unmarshal(raw, &selfRes); err != nil {
		t.Fatalf("decode selftest result failed: %v (%s)", err, string(raw))
	}
	if !selfRes.OK || len(selfRes.Checks) < 10 {
		t.Fatalf("unexpected selftest output: %+v", selfRes)
	}

	// Verify helper status op works and generation increments on start.
	if b.Generation() == 0 {
		t.Fatal("expected helper generation > 0 after Call")
	}
	statusRaw, err := b.Call(context.Background(), "status", map[string]any{})
	if err != nil {
		t.Fatalf("macOS CUA helper status failed: %v", err)
	}
	if !strings.Contains(string(statusRaw), `"accessibility"`) {
		t.Fatalf("unexpected status response: %s", string(statusRaw))
	}

	// Verify fail-closed behavior when allowed_apps policy key is omitted on guarded ops.
	if _, err := b.Call(context.Background(), "act", map[string]any{
		"action": "wait",
	}); err == nil || (!strings.Contains(strings.ToLower(err.Error()), "allowed_apps") && !strings.Contains(strings.ToLower(err.Error()), "accessibility")) {
		t.Fatalf("expected missing allowed_apps or accessibility error, got %v", err)
	}
}

// TestDarwinCUAFakeHelperSubprocess acts as a lightweight helper binary for
// process-group, semaphore, and leaked-fd shutdown tests when invoked with
// GBX_TEST_DARWIN_CUA_HELPER=1.
func TestDarwinCUAFakeHelperSubprocess(t *testing.T) {
	if os.Getenv("GBX_TEST_DARWIN_CUA_HELPER") != "1" {
		return
	}
	if os.Getenv("GBX_TEST_DARWIN_CUA_SLEEP_CHILD") == "1" {
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var req struct {
			Op     string         `json:"op"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			fmt.Printf(`{"ok":false,"error":%q}`+"\n", err.Error())
			continue
		}
		switch req.Op {
		case "ping":
			fmt.Printf(`{"ok":true,"result":{"pid":%d}}`+"\n", os.Getpid())
		case "slow":
			ms := 400
			if v, ok := paramInt(req.Params["ms"]); ok && v > 0 {
				ms = v
			}
			time.Sleep(time.Duration(ms) * time.Millisecond)
			fmt.Printf(`{"ok":true,"result":{"pid":%d,"slept_ms":%d}}`+"\n", os.Getpid(), ms)
		case "hang":
			time.Sleep(30 * time.Second)
			fmt.Printf(`{"ok":true,"result":{"pid":%d}}`+"\n", os.Getpid())
		case "spawn_pgid_child":
			child := exec.Command(os.Args[0], "-test.run=^TestDarwinCUAFakeHelperSubprocess$")
			child.Env = append(os.Environ(),
				"GBX_TEST_DARWIN_CUA_HELPER=1",
				"GBX_TEST_DARWIN_CUA_SLEEP_CHILD=1",
			)
			if err := child.Start(); err != nil {
				fmt.Printf(`{"ok":false,"error":%q}`+"\n", err.Error())
				continue
			}
			fmt.Printf(`{"ok":true,"result":{"pid":%d,"child_pid":%d}}`+"\n", os.Getpid(), child.Process.Pid)
		case "spawn_detached_fd_holder":
			// Spawn a grandchild in a new session (Setsid) that inherits stdout and
			// stderr so killing the helper's process group leaves stdout/stderr fds open.
			child := exec.Command(os.Args[0], "-test.run=^TestDarwinCUAFakeHelperSubprocess$")
			child.Env = append(os.Environ(),
				"GBX_TEST_DARWIN_CUA_HELPER=1",
				"GBX_TEST_DARWIN_CUA_SLEEP_CHILD=1",
			)
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := child.Start(); err != nil {
				fmt.Printf(`{"ok":false,"error":%q}`+"\n", err.Error())
				continue
			}
			fmt.Printf(`{"ok":true,"result":{"pid":%d,"detached_pid":%d}}`+"\n", os.Getpid(), child.Process.Pid)
		default:
			fmt.Printf(`{"ok":true,"result":{"op":%q,"pid":%d}}`+"\n", req.Op, os.Getpid())
		}
	}
	os.Exit(0)
}

func writeFakeHelperWrapper(t *testing.T) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "fake-cua-helper.sh")
	script := fmt.Sprintf("#!/bin/sh\nexport GBX_TEST_DARWIN_CUA_HELPER=1\nexec %q -test.run='^TestDarwinCUAFakeHelperSubprocess$'\n", os.Args[0])
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake helper wrapper: %v", err)
	}
	return wrapper
}

func TestDarwinCUACallSemaphoreRespectsContextCancelAndPreventsLockStorm(t *testing.T) {
	wrapper := writeFakeHelperWrapper(t)
	b := &darwinCUABackend{
		commandPath: wrapper,
		waitTimeout: 300 * time.Millisecond,
	}
	defer b.Close()

	// Warm up helper and record initial PID and generation.
	raw, err := b.Call(context.Background(), "ping", nil)
	if err != nil {
		t.Fatalf("initial ping failed: %v", err)
	}
	var firstResp struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(raw, &firstResp); err != nil || firstResp.PID <= 0 {
		t.Fatalf("unexpected initial ping response: %s (err=%v)", string(raw), err)
	}
	if b.Generation() != 1 {
		t.Fatalf("expected generation=1, got %d", b.Generation())
	}

	// Already-cancelled ctx must fail fast without touching or killing the helper.
	alreadyCancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := b.Call(alreadyCancelled, "ping", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for already-cancelled caller, got %v", err)
	}

	// Start a slow op that holds the semaphore for ~450ms.
	var slowErr error
	var slowRaw json.RawMessage
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		slowRaw, slowErr = b.Call(context.Background(), "slow", map[string]any{"ms": 450})
	}()

	// Give the slow call a moment to acquire the semaphore.
	time.Sleep(60 * time.Millisecond)

	// A second caller with a tight 60ms timeout must bail out on ctx.Done()
	// while waiting for the semaphore—NOT block 450ms and NOT kill the helper.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer shortCancel()
	start := time.Now()
	_, err = b.Call(shortCtx, "ping", nil)
	waited := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded waiting on semaphore, got %v", err)
	}
	if waited > 300*time.Millisecond {
		t.Fatalf("semaphore waiter stalled for %v instead of failing fast on ctx.Done()", waited)
	}

	// The in-flight slow call must complete intact on the exact same helper instance.
	wg.Wait()
	if slowErr != nil {
		t.Fatalf("in-flight slow call was disrupted by cancelled waiter: %v", slowErr)
	}
	var slowResp struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(slowRaw, &slowResp); err != nil || slowResp.PID != firstResp.PID {
		t.Fatalf("expected slow call on same helper PID %d, got %s (err=%v)", firstResp.PID, string(slowRaw), err)
	}
	if b.Generation() != 1 {
		t.Fatalf("cancelled waiter should not restart helper: expected generation=1, got %d", b.Generation())
	}
}

func TestDarwinCUAStopKillsProcessGroupAndBoundsWaitWithLeakedFDs(t *testing.T) {
	t.Run("process_group_kill", func(t *testing.T) {
		wrapper := writeFakeHelperWrapper(t)
		b := &darwinCUABackend{
			commandPath: wrapper,
			waitTimeout: 500 * time.Millisecond,
		}
		defer b.Close()

		raw, err := b.Call(context.Background(), "spawn_pgid_child", nil)
		if err != nil {
			t.Fatalf("spawn_pgid_child failed: %v", err)
		}
		var resp struct {
			PID      int `json:"pid"`
			ChildPID int `json:"child_pid"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.ChildPID <= 0 {
			t.Fatalf("invalid spawn_pgid_child response: %s (err=%v)", string(raw), err)
		}
		t.Cleanup(func() {
			_ = syscall.Kill(resp.ChildPID, syscall.SIGKILL)
		})

		// Verify child is currently alive.
		if err := syscall.Kill(resp.ChildPID, 0); err != nil {
			t.Fatalf("expected child pid %d to be alive before stop, err=%v", resp.ChildPID, err)
		}

		// Close kills the process group (-pid), terminating both helper and child.
		if err := b.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(resp.ChildPID, 0); errors.Is(err, syscall.ESRCH) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("child pid %d survived process-group kill in stopLocked()", resp.ChildPID)
	})

	t.Run("bounded_wait_with_detached_fd_holder", func(t *testing.T) {
		wrapper := writeFakeHelperWrapper(t)
		b := &darwinCUABackend{
			commandPath: wrapper,
			waitTimeout: 250 * time.Millisecond,
		}
		defer b.Close()

		raw, err := b.Call(context.Background(), "spawn_detached_fd_holder", nil)
		if err != nil {
			t.Fatalf("spawn_detached_fd_holder failed: %v", err)
		}
		var resp struct {
			PID         int `json:"pid"`
			DetachedPID int `json:"detached_pid"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.DetachedPID <= 0 {
			t.Fatalf("invalid spawn_detached_fd_holder response: %s (err=%v)", string(raw), err)
		}
		t.Cleanup(func() {
			_ = syscall.Kill(resp.DetachedPID, syscall.SIGKILL)
		})

		// Trigger stopLocked via cancelled hanging call; inherited stdout/stderr in
		// the detached grandchild must NOT hang stopLocked beyond waitTimeout.
		hangCtx, hangCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer hangCancel()
		start := time.Now()
		_, err = b.Call(hangCtx, "hang", nil)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on hang call, got %v", err)
		}
		if elapsed > 1200*time.Millisecond {
			t.Fatalf("stopLocked hung %v despite leaked fds (expected bounded ~250ms wait)", elapsed)
		}
	})
}

func TestDarwinCUACompileIndependentBudgetAndCommandEnv(t *testing.T) {
	t.Setenv("GBX_SERVE_TOKEN", "secret-serve-token")
	t.Setenv("GBX_MCP_SERVE_TOKEN", "secret-mcp-token")

	writeFakeSwiftc := func(t *testing.T, sleepSec string, envLogPath string) string {
		t.Helper()
		scriptPath := filepath.Join(t.TempDir(), "fake-swiftc.sh")
		helperWrapper := writeFakeHelperWrapper(t)
		script := fmt.Sprintf(`#!/bin/sh
set -eu
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    out="$arg"
  fi
  prev="$arg"
done
if [ -n %q ]; then
  printf "GBX_SERVE_TOKEN=%%s\nGBX_MCP_SERVE_TOKEN=%%s\nPATH=%%s\n" "${GBX_SERVE_TOKEN:-}" "${GBX_MCP_SERVE_TOKEN:-}" "${PATH:-}" > %q
fi
if [ -n "${GBX_SERVE_TOKEN:-}" ] || [ -n "${GBX_MCP_SERVE_TOKEN:-}" ]; then
  echo "secrets leaked into swiftc env" >&2
  exit 2
fi
sleep %s
cp %q "$out"
chmod 700 "$out"
`, envLogPath, envLogPath, sleepSec, helperWrapper)
		if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
			t.Fatalf("write fake swiftc: %v", err)
		}
		return scriptPath
	}

	t.Run("policy_wrapper_gives_compile_independent_budget_and_passes_commandEnv", func(t *testing.T) {
		envLog := filepath.Join(t.TempDir(), "swiftc-env.txt")
		fakeSwiftc := writeFakeSwiftc(t, "0.35", envLog)
		inner := &darwinCUABackend{
			cacheDir:      t.TempDir(),
			swiftcPath:    fakeSwiftc,
			compileBudget: 5 * time.Second,
			waitTimeout:   300 * time.Millisecond,
		}
		defer inner.Close()

		// Per-op timeout (150ms) is deliberately shorter than fake swiftc compile (350ms).
		// policyCUABackend must invoke Prepare() before starting the 150ms op clock.
		policy := &policyCUABackend{
			inner: inner,
			timeoutFn: func(string, map[string]any) time.Duration {
				return 150 * time.Millisecond
			},
		}
		raw, err := policy.Call(context.Background(), "ping", nil)
		if err != nil {
			t.Fatalf("first Call with slow compile + short op timeout failed: %v", err)
		}
		if !strings.Contains(string(raw), `"pid"`) {
			t.Fatalf("unexpected ping result: %s", string(raw))
		}
		envBytes, err := os.ReadFile(envLog)
		if err != nil {
			t.Fatalf("read env log: %v", err)
		}
		envText := string(envBytes)
		if strings.Contains(envText, "secret-serve-token") || strings.Contains(envText, "secret-mcp-token") {
			t.Fatalf("commandEnv did not scrub GBX_SERVE_* secrets from swiftc env:\n%s", envText)
		}
		if !strings.Contains(envText, "PATH=") || !strings.Contains(envText, "/usr/bin") {
			t.Fatalf("expected enriched PATH in swiftc env, got:\n%s", envText)
		}
	})

	t.Run("direct_ensureBinary_not_killed_by_short_op_deadline", func(t *testing.T) {
		fakeSwiftc := writeFakeSwiftc(t, "0.35", "")
		b := &darwinCUABackend{
			cacheDir:      t.TempDir(),
			swiftcPath:    fakeSwiftc,
			compileBudget: 5 * time.Second,
		}
		defer b.Close()

		shortCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		binPath, err := b.ensureBinary(shortCtx)
		if err != nil {
			t.Fatalf("ensureBinary should use independent compile budget rather than short op deadline: %v", err)
		}
		if info, statErr := os.Stat(binPath); statErr != nil || info.Size() == 0 {
			t.Fatalf("expected compiled binary at %q, statErr=%v", binPath, statErr)
		}
	})

	t.Run("explicit_cancel_aborts_compile_promptly", func(t *testing.T) {
		fakeSwiftc := writeFakeSwiftc(t, strconv.Itoa(15), "")
		b := &darwinCUABackend{
			cacheDir:      t.TempDir(),
			swiftcPath:    fakeSwiftc,
			compileBudget: 30 * time.Second,
		}
		defer b.Close()

		cancelCtx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		_, err := b.ensureBinary(cancelCtx)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected error when compile is explicitly cancelled")
		}
		if elapsed > 3*time.Second {
			t.Fatalf("explicit cancel took %v to abort compile", elapsed)
		}
	})
}

func TestDarwinCUAIdleReapStopsAndRestartsHelper(t *testing.T) {
	wrapper := writeFakeHelperWrapper(t)
	b := &darwinCUABackend{
		commandPath: wrapper,
		waitTimeout: 300 * time.Millisecond,
		idleTimeout: 180 * time.Millisecond,
	}
	defer b.Close()

	pingPID := func() int {
		t.Helper()
		raw, err := b.Call(context.Background(), "ping", nil)
		if err != nil {
			t.Fatalf("ping failed: %v", err)
		}
		var resp struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.PID <= 0 {
			t.Fatalf("invalid ping response: %s (err=%v)", string(raw), err)
		}
		return resp.PID
	}

	pid1 := pingPID()
	if b.Generation() != 1 {
		t.Fatalf("expected generation=1 after initial ping, got %d", b.Generation())
	}

	// Activity within idleTimeout keeps the warm helper alive.
	time.Sleep(80 * time.Millisecond)
	if got := pingPID(); got != pid1 || b.Generation() != 1 {
		t.Fatalf("active helper restarted prematurely: pid=%d (want %d), gen=%d", got, pid1, b.Generation())
	}

	// An in-flight call longer than idleTimeout must never be interrupted.
	slowRaw, err := b.Call(context.Background(), "slow", map[string]any{"ms": 260})
	if err != nil {
		t.Fatalf("slow call longer than idleTimeout failed: %v", err)
	}
	var slowResp struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(slowRaw, &slowResp); err != nil || slowResp.PID != pid1 {
		t.Fatalf("slow call disrupted helper: got %s (want pid %d, err=%v)", string(slowRaw), pid1, err)
	}
	if b.Generation() != 1 {
		t.Fatalf("slow call should preserve generation=1, got %d", b.Generation())
	}

	// After idleTimeout elapses with no activity, helper process must be reaped.
	deadline := time.Now().Add(2 * time.Second)
	reaped := false
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid1, 0); errors.Is(err, syscall.ESRCH) {
			reaped = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !reaped {
		t.Fatalf("idle helper pid %d was not reaped after idleTimeout", pid1)
	}

	// Subsequent Call transparently restarts the helper and bumps Generation.
	pid2 := pingPID()
	if pid2 == pid1 {
		t.Fatalf("expected restarted helper to have a new PID (still %d)", pid2)
	}
	if b.Generation() != 2 {
		t.Fatalf("expected generation=2 after idle restart, got %d", b.Generation())
	}
}

func TestDarwinCUAConcurrentHelpersAndSCKSubcommand(t *testing.T) {
	if _, err := exec.LookPath("swiftc"); err != nil {
		t.Skip("swiftc not installed")
	}
	sharedCache := t.TempDir()
	b1 := &darwinCUABackend{cacheDir: sharedCache, waitTimeout: 500 * time.Millisecond}
	b2 := &darwinCUABackend{cacheDir: sharedCache, waitTimeout: 500 * time.Millisecond}
	defer b1.Close()
	defer b2.Close()

	binPath, err := b1.ensureBinary(context.Background())
	if err != nil {
		t.Fatalf("compile macOS CUA helper: %v", err)
	}

	// Verify --sck-capture subcommand exits immediately on malformed payload
	// rather than entering the persistent stdin RunLoop.
	sckCtx, sckCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sckCancel()
	sckCmd := exec.CommandContext(sckCtx, binPath, "--sck-capture", filepath.Join(t.TempDir(), "out.rgba"), "not-json")
	if err := sckCmd.Run(); err == nil {
		t.Fatal("expected --sck-capture with invalid JSON to exit non-zero")
	} else if sckCtx.Err() != nil {
		t.Fatalf("--sck-capture hung instead of exiting promptly: %v", sckCtx.Err())
	}

	// Launch two concurrent helpers pointing at the exact same compiled binary path
	// and verify both run selftest + status cleanly and exit promptly on Close().
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i, backend := range []*darwinCUABackend{b1, b2} {
		wg.Add(1)
		go func(idx int, b *darwinCUABackend) {
			defer wg.Done()
			if _, err := b.Call(context.Background(), "selftest", map[string]any{}); err != nil {
				errs <- fmt.Errorf("helper %d selftest: %w", idx, err)
				return
			}
			raw, err := b.Call(context.Background(), "status", map[string]any{})
			if err != nil {
				errs <- fmt.Errorf("helper %d status: %w", idx, err)
				return
			}
			if !strings.Contains(string(raw), `"helper_pid"`) {
				errs <- fmt.Errorf("helper %d status missing helper_pid: %s", idx, string(raw))
			}
		}(i, backend)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Verify RunLoop-driven helpers close promptly without hanging on shutdown.
	closeStart := time.Now()
	if err := b1.Close(); err != nil {
		t.Fatalf("b1.Close: %v", err)
	}
	if err := b2.Close(); err != nil {
		t.Fatalf("b2.Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed > 2*time.Second {
		t.Fatalf("closing two RunLoop-driven helpers took %v (expected prompt exit)", elapsed)
	}
}
