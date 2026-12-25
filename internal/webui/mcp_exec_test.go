package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/mcpbridge"
)

func TestMCPExecEndpointAuthLockCwdTimeoutAndUnixBridge(t *testing.T) {
	wsAllowed := t.TempDir()
	subDir := filepath.Join(wsAllowed, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsOutside := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(wsOutside, filepath.Join(wsAllowed, "escape-link")); err != nil {
			t.Fatal(err)
		}
	}
	storeRoot := t.TempDir()

	// Create a managed worktree directory belonging to wsAllowed under storeRoot/.worktrees/<wsID>/wt-1.
	wsID, _, err := mcpbridge.WorkspaceID(wsAllowed)
	if err != nil {
		t.Fatalf("WorkspaceID: %v", err)
	}
	managedWT := filepath.Join(storeRoot, ".worktrees", wsID, "wt-1")
	if err := os.MkdirAll(managedWT, 0o755); err != nil {
		t.Fatal(err)
	}

	var autoExited atomic.Bool
	srv, err := New(Config{
		Workspaces:     []string{wsAllowed},
		LockWorkspaces: true,
		StoreRoot:      storeRoot,
		MCPWorktreeDir: storeRoot,
		Token:          "exec-secret-token",
		AutoExitGrace:  120 * time.Millisecond,
		OnAutoExit: func() {
			autoExited.Store(true)
		},
	})
	if err != nil {
		t.Fatalf("webui.New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	t.Setenv("GBX_SERVE_TOKEN", "must-not-leak-serve")
	t.Setenv("GBX_MCP_SERVE_TOKEN", "must-not-leak-mcp")

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Capabilities advertises mcpExec=true.
	capReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/capabilities", nil)
	capReq.Header.Set("Authorization", "Bearer exec-secret-token")
	capResp, err := http.DefaultClient.Do(capReq)
	if err != nil {
		t.Fatalf("GET /api/capabilities: %v", err)
	}
	var caps map[string]any
	_ = json.NewDecoder(capResp.Body).Decode(&caps)
	_ = capResp.Body.Close()
	if capResp.StatusCode != http.StatusOK || caps["mcpExec"] != true {
		t.Fatalf("expected mcpExec=true in capabilities, status=%d caps=%+v", capResp.StatusCode, caps)
	}

	postExec := func(token string, body mcpbridge.ExecRequest) *http.Response {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/mcp/exec", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 2. Missing/invalid token rejected with 401.
	resp := postExec("", mcpbridge.ExecRequest{WorkspacePath: wsAllowed, Command: "echo hi"})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 3. Locked workspaces reject outside paths with 403.
	resp = postExec("exec-secret-token", mcpbridge.ExecRequest{WorkspacePath: wsOutside, Command: "echo hi"})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for locked outside workspace, got %d", resp.StatusCode)
	}

	// 4. Invalid cwds (.., absolute, .git, escaping symlink) rejected with 400.
	badCwds := []string{"../", wsOutside, ".git", ".GIT/hooks"}
	if runtime.GOOS != "windows" {
		badCwds = append(badCwds, "escape-link")
	}
	for _, bad := range badCwds {
		r := postExec("exec-secret-token", mcpbridge.ExecRequest{WorkspacePath: wsAllowed, Cwd: bad, Command: "echo hi"})
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for cwd %q, got %d", bad, r.StatusCode)
		}
	}

	// 5. Successful command inside subdirectory + secret scrubbing + managed worktree allowed under lock.
	client, err := mcpbridge.NewRemoteHTTPClient(ts.URL, "exec-secret-token")
	if err != nil {
		t.Fatalf("NewRemoteHTTPClient: %v", err)
	}
	defer client.Close()

	if err := client.ProbeExec(context.Background()); err != nil {
		t.Fatalf("ProbeExec: %v", err)
	}

	cmdText := "pwd && printf 's=%s m=%s' \"$GBX_SERVE_TOKEN\" \"$GBX_MCP_SERVE_TOKEN\""
	if runtime.GOOS == "windows" {
		cmdText = "cd && echo s=%GBX_SERVE_TOKEN% m=%GBX_MCP_SERVE_TOKEN%"
	}
	res, err := client.ExecCommand(context.Background(), mcpbridge.ExecRequest{
		WorkspacePath:  wsAllowed,
		Cwd:            "sub",
		Command:        cmdText,
		TimeoutSeconds: 15,
	})
	if err != nil {
		t.Fatalf("ExecCommand: %v", err)
	}
	if res.ExitCode != 0 || res.TimedOut || res.ExecutionBackend != mcpbridge.BackendServe {
		t.Fatalf("unexpected ExecResult: %+v", res)
	}
	if !strings.Contains(res.Stdout, "sub") {
		t.Fatalf("expected cwd 'sub' in stdout, got %q", res.Stdout)
	}
	if strings.Contains(res.Stdout, "must-not-leak") {
		t.Fatalf("serve secrets leaked into mcp exec stdout: %q", res.Stdout)
	}

	// Managed worktree for locked wsAllowed must succeed.
	wtRes, err := client.ExecCommand(context.Background(), mcpbridge.ExecRequest{
		WorkspacePath:  managedWT,
		Command:        "echo wt-ok",
		TimeoutSeconds: 15,
	})
	if err != nil || wtRes.ExitCode != 0 || !strings.Contains(wtRes.Stdout, "wt-ok") {
		t.Fatalf("expected managed worktree under locked server to succeed: err=%v res=%+v", err, wtRes)
	}

	// 6. Non-zero exit code & timeout behavior.
	failCmd := "echo boom >&2; exit 7"
	if runtime.GOOS == "windows" {
		failCmd = "echo boom 1>&2 & exit /b 7"
	}
	failRes, err := client.ExecCommand(context.Background(), mcpbridge.ExecRequest{
		WorkspacePath:  wsAllowed,
		Command:        failCmd,
		TimeoutSeconds: 15,
	})
	if err != nil {
		t.Fatalf("ExecCommand non-zero should return structured result, got err: %v", err)
	}
	if failRes.ExitCode != 7 || !strings.Contains(failRes.Stderr, "boom") {
		t.Fatalf("unexpected non-zero result: %+v", failRes)
	}

	if runtime.GOOS != "windows" {
		// Hold a presence lease while executing a 1s command so AutoExitGrace (120ms) does not fire.
		disconnectTab := srv.presence.connect()
		go func() {
			time.Sleep(50 * time.Millisecond)
			disconnectTab()
		}()
		toRes, err := client.ExecCommand(context.Background(), mcpbridge.ExecRequest{
			WorkspacePath:  wsAllowed,
			Command:        "sleep 5",
			TimeoutSeconds: 1,
		})
		if err != nil {
			t.Fatalf("ExecCommand timeout: %v", err)
		}
		if !toRes.TimedOut || toRes.ExitCode != -1 {
			t.Fatalf("expected timed_out=true exit_code=-1, got %+v", toRes)
		}
		if autoExited.Load() {
			t.Fatal("AutoExit fired while POST /api/mcp/exec held a presence lease")
		}

		// 7. Explicit `gbx serve --socket` (RequireToken=false) serves /api/mcp/exec over Unix socket.
		shortDir, err := os.MkdirTemp("", "gbx-exec-sock")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
		sockSrv, err := New(Config{
			Workspaces:     []string{wsAllowed},
			LockWorkspaces: true,
			StoreRoot:      storeRoot,
			MCPWorktreeDir: storeRoot,
		})
		if err != nil {
			t.Fatalf("webui.New socket: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = sockSrv.Close(ctx)
		})
		sockPath := filepath.Join(shortDir, "gbx.sock")
		listener, err := ListenUnix(sockPath)
		if err != nil {
			t.Fatalf("ListenUnix: %v", err)
		}
		bridgeSrv := &http.Server{Handler: sockSrv.Handler()}
		go func() { _ = bridgeSrv.Serve(listener) }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = bridgeSrv.Shutdown(ctx)
		})

		unixClient, err := mcpbridge.NewRemoteUnixClient(sockPath, "")
		if err != nil {
			t.Fatalf("NewRemoteUnixClient: %v", err)
		}
		defer unixClient.Close()
		if err := unixClient.ProbeExec(context.Background()); err != nil {
			t.Fatalf("unix ProbeExec: %v", err)
		}
		uRes, err := unixClient.ExecCommand(context.Background(), mcpbridge.ExecRequest{
			WorkspacePath:  wsAllowed,
			Command:        "echo unix-exec-ok",
			TimeoutSeconds: 10,
		})
		if err != nil || uRes.ExitCode != 0 || !strings.Contains(uRes.Stdout, "unix-exec-ok") {
			t.Fatalf("unix ExecCommand failed: err=%v res=%+v", err, uRes)
		}
	}
}
