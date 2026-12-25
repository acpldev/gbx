package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/mcpserver"
)

type rpcFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type mockMCPHost struct {
	t      *testing.T
	toSrv  *io.PipeWriter
	fromBr *bufio.Reader

	mu        sync.Mutex
	rootsURIs []string
	respCh    map[int]chan rpcFrame
	nextID    int
	notes     []rpcFrame
	done      chan error
}

func startTestServer(t *testing.T, cfg mcpserver.Config, initialRoots []string) *mockMCPHost {
	t.Helper()
	if cfg.ConfigPath == "" {
		cfg.ConfigPath = filepath.Join(t.TempDir(), "mcp.json")
	}
	srvInR, srvInW := io.Pipe()
	srvOutR, srvOutW := io.Pipe()

	srv, err := mcpserver.New(cfg)
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}

	h := &mockMCPHost{
		t:         t,
		toSrv:     srvInW,
		fromBr:    bufio.NewReader(srvOutR),
		rootsURIs: append([]string(nil), initialRoots...),
		respCh:    make(map[int]chan rpcFrame),
		done:      make(chan error, 1),
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		_ = srvInW.Close()
		cancel()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Errorf("server did not shut down cleanly")
		}
		_ = srvOutR.Close()
	})

	go func() {
		err := srv.Serve(ctx, srvInR, srvOutW)
		_ = srvOutW.Close()
		h.done <- err
	}()

	go h.readLoop()
	return h
}

func (h *mockMCPHost) readLoop() {
	for {
		line, err := h.fromBr.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var frame rpcFrame
			if uErr := json.Unmarshal(line, &frame); uErr == nil {
				if frame.Method == "roots/list" {
					h.mu.Lock()
					uris := append([]string(nil), h.rootsURIs...)
					h.mu.Unlock()
					type rootItem struct {
						URI  string `json:"uri"`
						Name string `json:"name"`
					}
					roots := make([]rootItem, 0, len(uris))
					for _, u := range uris {
						roots = append(roots, rootItem{URI: u, Name: filepath.Base(u)})
					}
					resRaw, _ := json.Marshal(map[string]any{"roots": roots})
					reply, _ := json.Marshal(rpcFrame{
						JSONRPC: "2.0",
						ID:      frame.ID,
						Result:  resRaw,
					})
					_, _ = h.toSrv.Write(append(reply, '\n'))
					continue
				}
				if frame.Method != "" && len(bytes.TrimSpace(frame.ID)) == 0 {
					h.mu.Lock()
					h.notes = append(h.notes, frame)
					h.mu.Unlock()
					continue
				}
				var id int
				if json.Unmarshal(frame.ID, &id) == nil {
					h.mu.Lock()
					ch, ok := h.respCh[id]
					if ok {
						delete(h.respCh, id)
					}
					h.mu.Unlock()
					if ok {
						ch <- frame
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// notesFor returns server-to-client notifications received so far for method.
func (h *mockMCPHost) notesFor(method string) []rpcFrame {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []rpcFrame
	for _, n := range h.notes {
		if n.Method == method {
			out = append(out, n)
		}
	}
	return out
}

func (h *mockMCPHost) waitNote(method string, timeout time.Duration) []rpcFrame {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if got := h.notesFor(method); len(got) > 0 {
			return got
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timeout waiting for %s notification", method)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *mockMCPHost) setRoots(uris []string) {
	h.mu.Lock()
	h.rootsURIs = append([]string(nil), uris...)
	h.mu.Unlock()
	h.notify("notifications/roots/list_changed", nil)
}

func (h *mockMCPHost) notify(method string, params any) {
	var raw json.RawMessage
	if params != nil {
		raw, _ = json.Marshal(params)
	}
	b, _ := json.Marshal(rpcFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  raw,
	})
	_, _ = h.toSrv.Write(append(b, '\n'))
}

func (h *mockMCPHost) call(method string, params any) rpcFrame {
	h.t.Helper()
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	ch := make(chan rpcFrame, 1)
	h.respCh[id] = ch
	h.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		raw, _ = json.Marshal(params)
	}
	idRaw, _ := json.Marshal(id)
	b, _ := json.Marshal(rpcFrame{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  raw,
	})
	if _, err := h.toSrv.Write(append(b, '\n')); err != nil {
		h.t.Fatalf("write request %s: %v", method, err)
	}
	select {
	case resp := <-ch:
		return resp
	case <-time.After(60 * time.Second):
		h.t.Fatalf("timeout waiting for %s response", method)
		return rpcFrame{}
	}
}

func (h *mockMCPHost) callTool(name string, args map[string]any) (string, bool) {
	h.t.Helper()
	resp := h.call("tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp.Error != nil {
		h.t.Fatalf("protocol error on tool %s: %+v", name, resp.Error)
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		h.t.Fatalf("unmarshal tool result %s: %v", name, err)
	}
	if len(out.Content) == 0 {
		return "", out.IsError
	}
	return out.Content[0].Text, out.IsError
}

func pathToFileURI(p string) string {
	slashed := filepath.ToSlash(p)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String()
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/calc\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial")
}

func TestDynamicRootsAndSchemaCompatibility(t *testing.T) {
	repoA := t.TempDir()
	initGitRepo(t, repoA)
	repoB := t.TempDir()
	initGitRepo(t, repoB)

	host := startTestServer(t, mcpserver.Config{Version: "1.2.3"}, []string{pathToFileURI(repoA)})

	// 1. Initialize advertising roots capability (like macOS Gemini App).
	initResp := host.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities": map[string]any{
			"roots": map[string]any{"listChanged": true},
		},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize failed: %+v", initResp.Error)
	}
	host.notify("notifications/initialized", nil)

	// 2. Validate tools/list schemas are strictly Gemini-compatible.
	toolsResp := host.call("tools/list", map[string]any{})
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Type       string         `json:"type"`
				Properties map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(toolsResp.Result, &listed); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(listed.Tools) == 0 {
		t.Fatal("expected non-empty tools list")
	}
	for _, tool := range listed.Tools {
		if tool.InputSchema.Type != "object" {
			t.Fatalf("tool %s schema type = %q, want object", tool.Name, tool.InputSchema.Type)
		}
		if tool.InputSchema.Properties == nil {
			t.Fatalf("tool %s properties map is nil (rejected by Gemini schema validators)", tool.Name)
		}
	}
	if !strings.Contains(string(toolsResp.Result), `"readOnlyHint":true`) || !strings.Contains(string(toolsResp.Result), `"destructiveHint":false`) {
		t.Fatalf("expected explicit MCP ToolAnnotations on read-only tools, got: %s", toolsResp.Result)
	}

	// 3. Single connected folder auto-resolves without passing 'workspace' (including batch paths).
	readTxt, isErr := host.callTool("read_file", map[string]any{"paths": []string{"calc.go", "go.mod"}})
	if isErr || !strings.Contains(readTxt, "func Add") || !strings.Contains(readTxt, "example.com/calc") {
		t.Fatalf("batch read_file from dynamic root failed: isErr=%v out=%s", isErr, readTxt)
	}

	// 4. Live roots/list_changed switches connected folder to repoB.
	if err := os.WriteFile(filepath.Join(repoB, "only_in_b.txt"), []byte("hello from B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host.setRoots([]string{pathToFileURI(repoB)})
	deadline := time.Now().Add(3 * time.Second)
	for {
		txt, errFlag := host.callTool("read_file", map[string]any{"path": "only_in_b.txt"})
		if !errFlag && strings.Contains(txt, "hello from B") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("roots/list_changed did not switch to repoB; last=%s", txt)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestZeroImplicitCwdAndSecurityBoundaries(t *testing.T) {
	// 1. With no --workspace and no client roots, server must NOT expose os.Getwd().
	emptyHost := startTestServer(t, mcpserver.Config{}, nil)
	emptyHost.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	emptyHost.notify("notifications/initialized", nil)
	txt, isErr := emptyHost.callTool("list_dir", map[string]any{})
	if !isErr || !strings.Contains(txt, "no workspace") {
		t.Fatalf("expected refusal when no workspace or connected folder is set, got isErr=%v txt=%s", isErr, txt)
	}

	// 2. Symlink escape, .git blocking, --lock-workspaces, and --no-exec.
	repo := t.TempDir()
	initGitRepo(t, repo)
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(secretFile, filepath.Join(repo, "escape.txt")); err != nil {
			t.Fatal(err)
		}
	}

	lockedHost := startTestServer(t, mcpserver.Config{
		Workspaces:     []string{repo},
		LockWorkspaces: true,
		DisableExec:    true,
	}, []string{pathToFileURI(outside)})
	lockedHost.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{"roots": map[string]any{}},
	})
	lockedHost.notify("notifications/initialized", nil)

	// Verify run_command is omitted and rejected under --no-exec.
	toolsResp := lockedHost.call("tools/list", nil)
	if strings.Contains(string(toolsResp.Result), `"run_command"`) {
		t.Fatalf("run_command should not be advertised under --no-exec: %s", toolsResp.Result)
	}
	callExec := lockedHost.call("tools/call", map[string]any{"name": "run_command", "arguments": map[string]any{"command": "echo hi"}})
	if callExec.Error == nil {
		t.Fatalf("expected protocol error calling disabled run_command, got %s", callExec.Result)
	}

	// Verify --lock-workspaces ignored outside client root.
	wsList, isErr := lockedHost.callTool("workspace_list", nil)
	if isErr || strings.Contains(wsList, outside) {
		t.Fatalf("--lock-workspaces leaked client root: %s", wsList)
	}

	// Verify .git (case-insensitive) and ../ traversal are blocked.
	for _, badPath := range []string{".git/config", ".GIT/HEAD", "../secret.txt"} {
		msg, errFlag := lockedHost.callTool("read_file", map[string]any{"path": badPath})
		if !errFlag {
			t.Fatalf("expected %q to be blocked, got: %s", badPath, msg)
		}
	}
	if runtime.GOOS != "windows" {
		if msg, errFlag := lockedHost.callTool("read_file", map[string]any{"path": "escape.txt"}); !errFlag {
			t.Fatalf("expected symlink escape to be blocked, got: %s", msg)
		}
	}
}

func TestEndToEndCodingFlowInIsolatedWorktree(t *testing.T) {
	repo := t.TempDir()
	wtStore := t.TempDir()
	initGitRepo(t, repo)

	// Local untracked instruction overlay in main repo should copy into worktree without dirtying it.
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.local.md"), []byte("# Local Instructions\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	host := startTestServer(t, mcpserver.Config{
		Workspaces:  []string{repo},
		WorktreeDir: wtStore,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	host.notify("notifications/initialized", nil)

	// 1. Create isolated worktree.
	wtOut, isErr := host.callTool("worktree_create", map[string]any{"name": "fix-add"})
	if isErr {
		t.Fatalf("worktree_create failed: %s", wtOut)
	}

	// 2. Search code inside worktree.
	searchOut, isErr := host.callTool("search_code", map[string]any{
		"worktree": "fix-add",
		"query":    "return a - b",
	})
	if isErr || !strings.Contains(searchOut, "calc.go") {
		t.Fatalf("search_code failed: isErr=%v out=%s", isErr, searchOut)
	}

	// 3. Read calc.go and capture SHA-256 hash.
	readOut, isErr := host.callTool("read_file", map[string]any{
		"worktree": "fix-add",
		"path":     "calc.go",
	})
	if isErr {
		t.Fatalf("read_file failed: %s", readOut)
	}
	var readJSON struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal([]byte(readOut), &readJSON); err != nil || readJSON.Hash == "" {
		t.Fatalf("missing hash in read_file output: %s", readOut)
	}

	// 4. Stale expected_hash must fail safely.
	if staleMsg, errFlag := host.callTool("edit_file", map[string]any{
		"worktree":      "fix-add",
		"path":          "calc.go",
		"old_string":    "return a - b",
		"new_string":    "return a + b",
		"expected_hash": "0000000000000000000000000000000000000000000000000000000000000000",
	}); !errFlag || !strings.Contains(staleMsg, "changed on disk") {
		t.Fatalf("expected stale hash rejection, got isErr=%v msg=%s", errFlag, staleMsg)
	}

	// 5. Valid edit_file + write_file unit test inside worktree.
	if editMsg, errFlag := host.callTool("edit_file", map[string]any{
		"worktree":      "fix-add",
		"path":          "calc.go",
		"old_string":    "return a - b",
		"new_string":    "return a + b",
		"expected_hash": readJSON.Hash,
	}); errFlag {
		t.Fatalf("edit_file failed: %s", editMsg)
	}
	if writeMsg, errFlag := host.callTool("write_file", map[string]any{
		"worktree": "fix-add",
		"path":     "calc_test.go",
		"content":  "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n",
	}); errFlag {
		t.Fatalf("write_file failed: %s", writeMsg)
	}

	// Main workspace calc.go must still be untouched while working in worktree!
	mainCalc, _ := os.ReadFile(filepath.Join(repo, "calc.go"))
	if !strings.Contains(string(mainCalc), "return a - b") {
		t.Fatalf("main workspace was mutated before merge: %s", mainCalc)
	}

	// 6. Run go test inside worktree via run_command.
	execOut, isErr := host.callTool("run_command", map[string]any{
		"worktree": "fix-add",
		"command":  "go test ./...",
	})
	if isErr {
		t.Fatalf("run_command failed: %s", execOut)
	}
	var execJSON struct {
		ExitCode int `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(execOut), &execJSON); err != nil || execJSON.ExitCode != 0 {
		t.Fatalf("go test inside worktree failed: %s", execOut)
	}

	// 7. Commit inside worktree (leaving untracked AGENTS.local.md unstaged), merge into main, and remove worktree.
	if commitOut, errFlag := host.callTool("git_commit", map[string]any{
		"worktree": "fix-add",
		"message":  "Fix Add implementation and add unit test",
		"paths":    []string{"calc.go", "calc_test.go"},
	}); errFlag {
		t.Fatalf("git_commit failed: %s", commitOut)
	}

	if mergeOut, errFlag := host.callTool("worktree_merge", map[string]any{"name": "fix-add"}); errFlag {
		t.Fatalf("worktree_merge failed: %s", mergeOut)
	}

	if rmOut, errFlag := host.callTool("worktree_remove", map[string]any{"name": "fix-add"}); errFlag {
		t.Fatalf("worktree_remove failed: %s", rmOut)
	}

	mergedCalc, _ := os.ReadFile(filepath.Join(repo, "calc.go"))
	if !strings.Contains(string(mergedCalc), "return a + b") {
		t.Fatalf("merged main workspace missing fix: %s", mergedCalc)
	}
}

func TestContentLengthFramingFallback(t *testing.T) {
	srv, err := mcpserver.New(mcpserver.Config{
		Version:    "test",
		ConfigPath: filepath.Join(t.TempDir(), "mcp.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	input := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	if !strings.HasPrefix(out.String(), "Content-Length:") || !strings.Contains(out.String(), `"result":{}`) {
		t.Fatalf("unexpected Content-Length response: %q", out.String())
	}
}

func TestWorkspaceAddPersistsAndExpandsTwoLevelGitRepos(t *testing.T) {
	codeRoot := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")

	// Level 1 Git repo: ~/Space/GitHub/gbx
	repoTop := filepath.Join(codeRoot, "gbx")
	if err := os.MkdirAll(repoTop, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoTop)

	// Level 2 nested Git repos under grouping folder: ~/Space/GitHub/Swifty/{SwiftyKafka,SwiftyRedis}
	swiftyGroup := filepath.Join(codeRoot, "Swifty")
	if err := os.MkdirAll(swiftyGroup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swiftyGroup, "OVERVIEW.md"), []byte("# Swifty Group\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"SwiftyKafka", "SwiftyRedis"} {
		subDir := filepath.Join(swiftyGroup, sub)
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		initGitRepo(t, subDir)
	}

	// 1. Start zero-arg server (simulating Gemini App without roots/list).
	host1 := startTestServer(t, mcpserver.Config{ConfigPath: cfgPath}, nil)
	host1.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	host1.notify("notifications/initialized", nil)

	// Calling workspace_add(as_root=true) discovers gbx, Swifty, SwiftyKafka, SwiftyRedis and persists mcp.json.
	addOut, isErr := host1.callTool("workspace_add", map[string]any{
		"path":    codeRoot,
		"as_root": true,
	})
	if isErr {
		t.Fatalf("workspace_add failed: %s", addOut)
	}
	for _, want := range []string{"gbx", "SwiftyKafka", "SwiftyRedis", "Swifty"} {
		if !strings.Contains(addOut, want) {
			t.Fatalf("workspace_add output missing %q: %s", want, addOut)
		}
	}

	// Both short name ("SwiftyKafka") and group-qualified ("Swifty/SwiftyKafka") resolve directly as Git repos.
	for _, selector := range []string{"SwiftyKafka", "Swifty/SwiftyKafka"} {
		stOut, errFlag := host1.callTool("git_status", map[string]any{"workspace": selector})
		if errFlag || !strings.Contains(stOut, `"repo": true`) {
			t.Fatalf("git_status(%q) failed: isErr=%v out=%s", selector, errFlag, stOut)
		}
	}

	// 2. Restart a brand-new zero-arg server pointing at the same ConfigPath: workspaces load automatically!
	host2 := startTestServer(t, mcpserver.Config{ConfigPath: cfgPath}, nil)
	host2.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	host2.notify("notifications/initialized", nil)

	listOut, isErr := host2.callTool("workspace_list", nil)
	if isErr || !strings.Contains(listOut, "SwiftyKafka") || !strings.Contains(listOut, "gbx") {
		t.Fatalf("persisted mcp.json did not auto-load on restart: isErr=%v out=%s", isErr, listOut)
	}
}

func TestRunBatchExecutesPipelineAndHaltsOnTestFailure(t *testing.T) {
	repo := t.TempDir()
	wtStore := t.TempDir()
	initGitRepo(t, repo)

	host := startTestServer(t, mcpserver.Config{
		Workspaces:  []string{repo},
		WorktreeDir: wtStore,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	host.notify("notifications/initialized", nil)

	// 1. Failing test in step 2 must halt before git_commit in step 3!
	failBatchOut, isErr := host.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{
				"tool": "worktree_create",
				"name": "batch-fix",
			},
			{
				"tool":     "write_file",
				"worktree": "batch-fix",
				"path":     "calc_test.go",
				"content":  "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"broken\")\n\t}\n}\n",
			},
			{
				"tool":     "run_command",
				"worktree": "batch-fix",
				"command":  "go test ./...",
			},
			{
				"tool":     "git_commit",
				"worktree": "batch-fix",
				"message":  "must not commit broken code",
				"paths":    []string{"calc_test.go"},
			},
		},
	})
	if isErr {
		t.Fatalf("run_batch returned unexpected error: %s", failBatchOut)
	}
	if !strings.Contains(failBatchOut, `"stopped_early": true`) || !strings.Contains(failBatchOut, `"completed_steps": 3`) {
		t.Fatalf("expected run_batch to halt after failing go test at step 3, got:\n%s", failBatchOut)
	}

	// 2. Second single batch fixes calc.go, passes go test, commits, and merges!
	passBatchOut, isErr := host.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{
				"tool":       "edit_file",
				"worktree":   "batch-fix",
				"path":       "calc.go",
				"old_string": "return a - b",
				"new_string": "return a + b",
			},
			{
				"tool":     "run_command",
				"worktree": "batch-fix",
				"command":  "go test ./...",
			},
			{
				"tool":     "git_commit",
				"worktree": "batch-fix",
				"message":  "Fix Add and add test",
				"paths":    []string{"calc.go", "calc_test.go"},
			},
			{
				"tool": "worktree_merge",
				"name": "batch-fix",
			},
		},
	})
	if isErr || !strings.Contains(passBatchOut, `"stopped_early": false`) || !strings.Contains(passBatchOut, `"completed_steps": 4`) {
		t.Fatalf("passing run_batch failed: isErr=%v out=\n%s", isErr, passBatchOut)
	}

	// 3. BatchOnly hides individual mutating tools but keeps read-only tools and both batch tools.
	batchOnlyHost := startTestServer(t, mcpserver.Config{
		Workspaces: []string{repo},
		BatchOnly:  true,
	}, nil)
	batchOnlyHost.call("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	assertBatchOnlyTools(t, batchOnlyHost.call("tools/list", nil).Result)
}

func assertBatchOnlyTools(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"run_batch", "read_batch", "read_file", "search_code", "git_status", "git_diff"} {
		if !names[want] {
			t.Fatalf("batch_only must keep %s visible, have %v", want, names)
		}
	}
	for _, hidden := range []string{"edit_file", "write_file", "run_command", "git_commit", "worktree_create", "workspace_add"} {
		if names[hidden] {
			t.Fatalf("batch_only must hide %s, have %v", hidden, names)
		}
	}
}

func TestListChangedAndStructuredOutput(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")

	host := startTestServer(t, mcpserver.Config{
		Workspaces:    []string{repo},
		ConfigPath:    cfgPath,
		WatchInterval: 30 * time.Millisecond,
	}, nil)
	initResp := host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	if !strings.Contains(string(initResp.Result), `"listChanged":true`) {
		t.Fatalf("initialize must declare tools.listChanged: %s", initResp.Result)
	}
	host.notify("notifications/initialized", nil)

	// outputSchema is advertised and structuredContent matches the text result.
	toolsResp := host.call("tools/list", nil)
	var listed struct {
		Tools []struct {
			Name         string          `json:"name"`
			OutputSchema json.RawMessage `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(toolsResp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	withSchema := map[string]bool{}
	for _, tool := range listed.Tools {
		if len(tool.OutputSchema) > 0 {
			var schema struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(tool.OutputSchema, &schema); err != nil || schema.Type != "object" {
				t.Fatalf("tool %s outputSchema must be an object schema: %s", tool.Name, tool.OutputSchema)
			}
			withSchema[tool.Name] = true
		}
	}
	for _, want := range []string{"git_status", "read_file", "run_command", "run_batch"} {
		if !withSchema[want] {
			t.Fatalf("expected outputSchema on %s, have %v", want, withSchema)
		}
	}
	callResp := host.call("tools/call", map[string]any{"name": "git_status", "arguments": map[string]any{}})
	var callRes struct {
		StructuredContent struct {
			Repo   bool   `json:"repo"`
			Files  []any  `json:"files"`
			Branch string `json:"branch"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(callResp.Result, &callRes); err != nil {
		t.Fatal(err)
	}
	if !callRes.StructuredContent.Repo || callRes.StructuredContent.Files == nil || callRes.StructuredContent.Branch != "main" {
		t.Fatalf("unexpected structuredContent: %s", callResp.Result)
	}
	// Empty file search still returns an array, not null.
	searchResp := host.call("tools/call", map[string]any{"name": "search_code", "arguments": map[string]any{"query": "no-such-file-xyz", "mode": "files"}})
	if !strings.Contains(string(searchResp.Result), `"files":[]`) {
		t.Fatalf("empty search must return files:[] in structuredContent: %s", searchResp.Result)
	}

	// Toggling batch_only in mcp.json notifies the client and shrinks tools/list.
	if _, _, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{BatchOnly: true}, true); err != nil {
		t.Fatal(err)
	}
	host.waitNote("notifications/tools/list_changed", 3*time.Second)
	assertBatchOnlyTools(t, host.call("tools/list", nil).Result)
}

func TestOlderProtocolOmitsStructuredOutput(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	host := startTestServer(t, mcpserver.Config{Workspaces: []string{repo}}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}})
	host.notify("notifications/initialized", nil)

	toolsResp := host.call("tools/list", nil)
	if strings.Contains(string(toolsResp.Result), "outputSchema") {
		t.Fatalf("2025-03-26 clients must not receive outputSchema: %s", toolsResp.Result)
	}
	callResp := host.call("tools/call", map[string]any{"name": "git_status", "arguments": map[string]any{}})
	if strings.Contains(string(callResp.Result), "structuredContent") {
		t.Fatalf("2025-03-26 clients must not receive structuredContent: %s", callResp.Result)
	}
}

func TestProgressNotificationsDuringRunBatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh sleep")
	}
	repo := t.TempDir()
	initGitRepo(t, repo)
	host := startTestServer(t, mcpserver.Config{
		Workspaces:       []string{repo},
		ProgressInterval: 40 * time.Millisecond,
	}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	host.notify("notifications/initialized", nil)

	resp := host.call("tools/call", map[string]any{
		"name": "run_batch",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "run_command", "args_json": `{"command":"sleep 0.4"}`},
				{"tool": "git_status", "args_json": "{}"},
			},
		},
		"_meta": map[string]any{"progressToken": "tok-1"},
	})
	if resp.Error != nil || !strings.Contains(string(resp.Result), `"completed_steps":2`) {
		t.Fatalf("run_batch failed: %+v %s", resp.Error, resp.Result)
	}
	notes := host.notesFor("notifications/progress")
	if len(notes) < 4 {
		t.Fatalf("expected step and heartbeat progress notifications, got %d", len(notes))
	}
	last := -1.0
	sawMessage := false
	for _, n := range notes {
		var p struct {
			ProgressToken string  `json:"progressToken"`
			Progress      float64 `json:"progress"`
			Total         float64 `json:"total"`
			Message       string  `json:"message"`
		}
		if err := json.Unmarshal(n.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.ProgressToken != "tok-1" {
			t.Fatalf("progress token = %q", p.ProgressToken)
		}
		if p.Progress <= last {
			t.Fatalf("progress must strictly increase: %v after %v", p.Progress, last)
		}
		if p.Total != 2 {
			t.Fatalf("progress total = %v, want 2", p.Total)
		}
		if strings.Contains(p.Message, "still running") {
			sawMessage = true
		}
		last = p.Progress
	}
	if !sawMessage || last != 2 {
		t.Fatalf("expected heartbeat message and final progress 2, last=%v sawMessage=%v", last, sawMessage)
	}

	// Without a progressToken, no progress notifications are emitted.
	before := len(host.notesFor("notifications/progress"))
	host.callTool("git_status", map[string]any{})
	if after := len(host.notesFor("notifications/progress")); after != before {
		t.Fatalf("progress emitted without token: %d -> %d", before, after)
	}
}

func TestReadBatchIsReadOnlyAndRejectsMutatingSteps(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	host := startTestServer(t, mcpserver.Config{Workspaces: []string{repo}}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	host.notify("notifications/initialized", nil)

	// read_batch is advertised as read-only and its enum lists only read-only tools.
	toolsResp := host.call("tools/list", nil)
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
			InputSchema struct {
				Properties struct {
					Steps struct {
						Items struct {
							Properties struct {
								Tool struct {
									Enum []string `json:"enum"`
								} `json:"tool"`
							} `json:"properties"`
						} `json:"items"`
					} `json:"steps"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(toolsResp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name != "read_batch" {
			continue
		}
		found = true
		if !tool.Annotations.ReadOnlyHint {
			t.Fatal("read_batch must be annotated readOnlyHint=true")
		}
		for _, name := range tool.InputSchema.Properties.Steps.Items.Properties.Tool.Enum {
			switch name {
			case "edit_file", "write_file", "run_command", "git_commit", "run_batch", "read_batch", "worktree_create", "worktree_remove":
				t.Fatalf("read_batch enum must not include %s", name)
			}
		}
	}
	if !found {
		t.Fatal("read_batch not advertised")
	}

	// Read-only steps run in one call.
	okOut, isErr := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "list_dir", "args_json": "{}"},
			{"tool": "read_file", "args_json": `{"paths":["calc.go","go.mod"]}`},
			{"tool": "git_status", "args_json": "{}"},
		},
	})
	if isErr || !strings.Contains(okOut, `"completed_steps": 3`) || !strings.Contains(okOut, "func Add") {
		t.Fatalf("read_batch failed: isErr=%v out=%s", isErr, okOut)
	}

	// A mutating step is rejected and never runs, so the file is untouched.
	before, _ := os.ReadFile(filepath.Join(repo, "calc.go"))
	badOut, isErr := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "git_status", "args_json": "{}"},
			{"tool": "edit_file", "args_json": `{"path":"calc.go","old_string":"return a - b","new_string":"return a + b"}`},
		},
	})
	if !isErr || !strings.Contains(badOut, "read_batch only accepts read-only tools") {
		t.Fatalf("expected read_batch to reject edit_file, got isErr=%v out=%s", isErr, badOut)
	}
	after, _ := os.ReadFile(filepath.Join(repo, "calc.go"))
	if !bytes.Equal(before, after) {
		t.Fatal("read_batch modified calc.go")
	}
	for _, tool := range []string{"run_command", "run_batch"} {
		out, errFlag := host.callTool("read_batch", map[string]any{
			"steps": []map[string]any{{"tool": tool, "args_json": `{"command":"touch pwned"}`}},
		})
		if !errFlag {
			t.Fatalf("read_batch must reject %s, got %s", tool, out)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "pwned")); err == nil {
		t.Fatal("read_batch executed a command")
	}
}

func TestNoFileToolsDisablesFileWritesAndSupportsHotReload(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")

	// 1. Explicit NoFileTools hides edit_file/write_file everywhere, keeps read tools and run_command.
	host := startTestServer(t, mcpserver.Config{
		Workspaces:  []string{repo},
		NoFileTools: true,
		ConfigPath:  cfgPath,
	}, nil)
	initResp := host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	if !strings.Contains(string(initResp.Result), "file write tools disabled") {
		t.Fatalf("expected initialize instructions to note disabled file write tools, got: %s", initResp.Result)
	}
	host.notify("notifications/initialized", nil)

	assertNoFileWriteTools(t, host.call("tools/list", nil).Result)

	// Direct tools/call to edit_file / write_file returns -32602.
	for _, name := range []string{"edit_file", "write_file"} {
		resp := host.call("tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
		if resp.Error == nil || resp.Error.Code != -32602 {
			t.Fatalf("expected -32602 for disabled %s, got %+v", name, resp)
		}
	}

	// run_batch rejects edit_file / write_file steps too.
	badOut, isErr := host.callTool("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "edit_file", "args_json": `{"path":"calc.go","old_string":"return a - b","new_string":"return a + b"}`},
		},
	})
	if !isErr || !strings.Contains(badOut, "--no-file-tools") {
		t.Fatalf("expected run_batch to reject edit_file under --no-file-tools, got isErr=%v out=%s", isErr, badOut)
	}

	// Read tools, read_batch, and run_command still work normally.
	if out, errFlag := host.callTool("read_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "read_file", "args_json": `{"path":"calc.go"}`},
			{"tool": "git_status", "args_json": "{}"},
		},
	}); errFlag || !strings.Contains(out, "func Add") {
		t.Fatalf("read_batch failed under --no-file-tools: isErr=%v out=%s", errFlag, out)
	}

	// 2. Dynamic hot-reload via mcp.json no_file_tools emits notifications/tools/list_changed.
	dynHost := startTestServer(t, mcpserver.Config{
		Workspaces:    []string{repo},
		ConfigPath:    cfgPath,
		WatchInterval: 30 * time.Millisecond,
	}, nil)
	dynHost.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	dynHost.notify("notifications/initialized", nil)

	if !strings.Contains(string(dynHost.call("tools/list", nil).Result), `"edit_file"`) {
		t.Fatal("expected edit_file before enabling no_file_tools")
	}
	if _, _, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{NoFileTools: true}, true); err != nil {
		t.Fatal(err)
	}
	dynHost.waitNote("notifications/tools/list_changed", 3*time.Second)
	assertNoFileWriteTools(t, dynHost.call("tools/list", nil).Result)
}

func assertNoFileWriteTools(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties struct {
					Steps struct {
						Items struct {
							Properties struct {
								Tool struct {
									Enum []string `json:"enum"`
								} `json:"tool"`
							} `json:"properties"`
						} `json:"items"`
					} `json:"steps"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
		if tool.Name == "run_batch" {
			if strings.Contains(tool.Description, "• edit_file:") || strings.Contains(tool.Description, "• write_file:") {
				t.Fatalf("run_batch description should omit edit_file/write_file bullets under --no-file-tools: %s", tool.Description)
			}
			for _, stepTool := range tool.InputSchema.Properties.Steps.Items.Properties.Tool.Enum {
				if stepTool == "edit_file" || stepTool == "write_file" {
					t.Fatalf("run_batch enum must omit %s under --no-file-tools", stepTool)
				}
			}
		}
	}
	for _, hidden := range []string{"edit_file", "write_file"} {
		if names[hidden] {
			t.Fatalf("--no-file-tools must hide %s, have %v", hidden, names)
		}
	}
	for _, kept := range []string{"read_file", "search_code", "git_status", "read_batch", "run_batch", "run_command"} {
		if !names[kept] {
			t.Fatalf("--no-file-tools must keep %s, have %v", kept, names)
		}
	}
}

func TestWorkspaceRemovePreservesPersistedFlagsAndBackgroundOnly(t *testing.T) {
	repoA := t.TempDir()
	repoB := t.TempDir()
	initGitRepo(t, repoA)
	initGitRepo(t, repoB)
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")

	if _, _, err := mcpserver.SavePersistedConfig(cfgPath, mcpserver.PersistedConfig{
		Workspaces:        []string{repoA, repoB},
		BatchOnly:         false,
		NoFileTools:       true,
		ComputerUse:       true,
		BackgroundOnly:    true,
		AllowedApps:       []string{"Simulator", "Calculator"},
		NoFileToolsSet:    true,
		ComputerUseSet:    true,
		BackgroundOnlySet: true,
		AllowedAppsSet:    true,
	}, false); err != nil {
		t.Fatalf("SavePersistedConfig: %v", err)
	}

	host := startTestServer(t, mcpserver.Config{ConfigPath: cfgPath}, nil)
	host.call("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
	host.notify("notifications/initialized", nil)

	rmOut, isErr := host.callTool("workspace_remove", map[string]any{"path": repoA})
	if isErr || !strings.Contains(rmOut, `"removed": true`) {
		t.Fatalf("workspace_remove failed: isErr=%v out=%s", isErr, rmOut)
	}

	reloaded, err := mcpserver.LoadPersistedConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadPersistedConfig after workspace_remove: %v", err)
	}
	if !reloaded.BackgroundOnly {
		t.Fatalf("workspace_remove wiped persisted background_only guardrail: %+v", reloaded)
	}
	if !reloaded.ComputerUse || !reloaded.NoFileTools || len(reloaded.AllowedApps) != 2 {
		t.Fatalf("workspace_remove corrupted persisted flags: %+v", reloaded)
	}
	if len(reloaded.Workspaces) != 1 || filepath.Base(reloaded.Workspaces[0]) != filepath.Base(repoB) {
		t.Fatalf("expected only repoB remaining in persisted workspaces, got %+v", reloaded.Workspaces)
	}
}

type blockingLogWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	blockAt  int
	writes   int
	blocked  chan struct{}
	unblock  chan struct{}
	unblOnce sync.Once
}

func newBlockingLogWriter(blockAfterWrites int) *blockingLogWriter {
	return &blockingLogWriter{
		blockAt: blockAfterWrites,
		blocked: make(chan struct{}),
		unblock: make(chan struct{}),
	}
}

func (w *blockingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	shouldBlock := w.writes > w.blockAt
	if shouldBlock && w.writes == w.blockAt+1 {
		close(w.blocked)
	}
	w.mu.Unlock()

	if shouldBlock {
		<-w.unblock
	}
	w.mu.Lock()
	_, _ = w.buf.Write(p)
	w.mu.Unlock()
	return len(p), nil
}

func (w *blockingLogWriter) Unblock() {
	w.unblOnce.Do(func() {
		close(w.unblock)
	})
}

func (w *blockingLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestAsyncLoggerNeverBlocksOnFullStderrPipeAndTracksDrops(t *testing.T) {
	t.Run("blocked_writer_drops_without_stalling_rpc_or_shutdown", func(t *testing.T) {
		bw := newBlockingLogWriter(1)
		t.Cleanup(bw.Unblock)

		srv, err := mcpserver.New(mcpserver.Config{
			ConfigPath: filepath.Join(t.TempDir(), "mcp.json"),
			LogOut:     bw,
		})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}

		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		serveCtx, serveCancel := context.WithCancel(context.Background())
		serveDone := make(chan error, 1)
		go func() {
			err := srv.Serve(serveCtx, inR, outW)
			_ = outW.Close()
			serveDone <- err
		}()

		br := bufio.NewReader(outR)
		sendAndRead := func(req string) {
			t.Helper()
			if _, err := io.WriteString(inW, req+"\n"); err != nil {
				t.Fatalf("write request: %v", err)
			}
			lineCh := make(chan string, 1)
			errCh := make(chan error, 1)
			go func() {
				line, err := br.ReadString('\n')
				if err != nil {
					errCh <- err
					return
				}
				lineCh <- line
			}()
			select {
			case err := <-errCh:
				t.Fatalf("read response: %v", err)
			case <-lineCh:
			case <-time.After(3 * time.Second):
				t.Fatal("RPC stalled waiting on blocked stderr writer")
			}
		}

		sendAndRead(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
		// Ensure logger goroutine has entered the blocked Write before flooding.
		select {
		case <-bw.blocked:
		case <-time.After(2 * time.Second):
			t.Fatal("blockingLogWriter did not enter blocked state")
		}

		// Issue 400 tools/call requests (~800 log lines > 256 queue capacity).
		for i := 2; i <= 401; i++ {
			sendAndRead(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"workspace_list","arguments":{}}}`, i))
		}
		if srv.DroppedLogs() == 0 {
			t.Fatal("expected DroppedLogs() > 0 while stderr writer is blocked")
		}

		// Shut down while stderr writer is STILL blocked: Serve() must return promptly.
		_ = inW.Close()
		serveCancel()
		select {
		case err := <-serveDone:
			if err != nil {
				t.Fatalf("Serve returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Serve hung on shutdown while stderr writer was blocked")
		}
		_ = outR.Close()

		// Unblock writer and verify the logger emits the dropped-message warning when draining.
		bw.Unblock()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(bw.String(), "warning: dropped") {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("expected drop warning notice after writer unblocked, got:\n%s", bw.String())
	})

	if runtime.GOOS != "windows" {
		t.Run("real_os_pipe_exceeding_64kb_never_deadlocks", func(t *testing.T) {
			pipeR, pipeW, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			t.Cleanup(func() {
				_ = pipeR.Close()
				_ = pipeW.Close()
			})

			srv, err := mcpserver.New(mcpserver.Config{
				ConfigPath: filepath.Join(t.TempDir(), "mcp.json"),
				LogOut:     pipeW,
			})
			if err != nil {
				t.Fatalf("mcpserver.New: %v", err)
			}

			// Build 1200 tools/call requests (~2400 log lines > 140KB, well past macOS
			// 64KB pipe buffer + async queue) while nobody ever reads from pipeR.
			var reqs strings.Builder
			reqs.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n")
			for i := 2; i <= 1201; i++ {
				fmt.Fprintf(&reqs, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"workspace_list","arguments":{}}}`+"\n", i)
			}

			var out bytes.Buffer
			done := make(chan error, 1)
			go func() {
				done <- srv.Serve(context.Background(), strings.NewReader(reqs.String()), &out)
			}()

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Serve failed on saturated stderr pipe: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Serve deadlocked on unread 64KB stderr pipe")
			}
			if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 1201 {
				t.Fatalf("expected 1201 JSON-RPC responses, got %d", len(lines))
			}
			if srv.DroppedLogs() == 0 {
				t.Fatalf("expected DroppedLogs() > 0 after overflowing 64KB pipe + async queue")
			}
		})
	}
}

type closeUnblockedCUABackend struct {
	entered   chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func (b *closeUnblockedCUABackend) Call(_ context.Context, _ string, _ map[string]any) (json.RawMessage, error) {
	select {
	case <-b.entered:
	default:
		close(b.entered)
	}
	// Deliberately ignore ctx.Done() and block until Close() is called, verifying
	// that Serve() runs closeCUA() before waiting on in-flight wg.Wait().
	<-b.closed
	return nil, fmt.Errorf("closed")
}

func (b *closeUnblockedCUABackend) Close() error {
	b.closeOnce.Do(func() {
		close(b.closed)
	})
	return nil
}

func TestServeShutdownClosesCUABeforeWaitingForStuckCall(t *testing.T) {
	cua := &closeUnblockedCUABackend{
		entered: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	srv, err := mcpserver.New(mcpserver.Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		ConfigPath:      filepath.Join(t.TempDir(), "mcp.json"),
		CUABackend:      cua,
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, outR) }()

	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		err := srv.Serve(serveCtx, inR, outW)
		_ = outW.Close()
		serveDone <- err
	}()

	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`+"\n")
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ui_list_windows","arguments":{}}}`+"\n")

	select {
	case <-cua.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("stuck ui_list_windows call did not enter CUABackend.Call")
	}

	serveCancel()
	_ = inW.Close()

	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve deadlocked waiting on wg.Wait() before closeCUA() ran")
	}
	_ = outR.Close()
}

func TestServerQuietAndLogFileConfig(t *testing.T) {
	repo := t.TempDir()
	req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}` + "\n"

	// Quiet=true suppresses both LogOut and LogFile creation.
	var quietErr bytes.Buffer
	quietLogFile := filepath.Join(t.TempDir(), "nested", "quiet.log")
	quietSrv, err := mcpserver.New(mcpserver.Config{
		Workspaces:     []string{repo},
		LockWorkspaces: true,
		ConfigPath:     filepath.Join(t.TempDir(), "mcp.json"),
		LogOut:         &quietErr,
		LogFile:        quietLogFile,
		Quiet:          true,
	})
	if err != nil {
		t.Fatalf("mcpserver.New quiet: %v", err)
	}
	var quietOut bytes.Buffer
	if err := quietSrv.Serve(context.Background(), strings.NewReader(req), &quietOut); err != nil {
		t.Fatalf("quiet Serve failed: %v", err)
	}
	if quietErr.Len() != 0 {
		t.Fatalf("expected empty LogOut in Quiet mode, got %q", quietErr.String())
	}
	if _, err := os.Stat(quietLogFile); !os.IsNotExist(err) {
		t.Fatalf("expected Quiet mode not to create LogFile, stat err=%v", err)
	}

	// LogFile writes async logs to disk and leaves LogOut untouched.
	var fileModeStderr bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "logs", "mcp.log")
	fileSrv, err := mcpserver.New(mcpserver.Config{
		Workspaces:     []string{repo},
		LockWorkspaces: true,
		ConfigPath:     filepath.Join(t.TempDir(), "mcp.json"),
		LogOut:         &fileModeStderr,
		LogFile:        logPath,
	})
	if err != nil {
		t.Fatalf("mcpserver.New log-file: %v", err)
	}
	var fileOut bytes.Buffer
	if err := fileSrv.Serve(context.Background(), strings.NewReader(req), &fileOut); err != nil {
		t.Fatalf("log-file Serve failed: %v", err)
	}
	if fileModeStderr.Len() != 0 {
		t.Fatalf("expected empty LogOut when LogFile is set, got %q", fileModeStderr.String())
	}
	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read LogFile: %v", err)
	}
	if !strings.Contains(string(rawLog), "[gbx-mcp] ready") || !strings.Contains(string(rawLog), "[gbx-mcp] initialize") {
		t.Fatalf("expected ready and initialize entries in LogFile, got:\n%s", string(rawLog))
	}
}
