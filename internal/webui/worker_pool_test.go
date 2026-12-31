package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/provider"
	acp "github.com/coder/acp-go-sdk"
)

type fakeWorkerStats struct {
	PID            int              `json:"pid"`
	InitCount      int              `json:"init_count"`
	NewCount       int              `json:"new_count"`
	LoadCount      int              `json:"load_count"`
	PromptCount    int              `json:"prompt_count"`
	SessionID      string           `json:"session_id"`
	ReloadCalls    []map[string]any `json:"reload_calls"`
	ReloadMCPCalls int              `json:"reload_mcp_calls"`
	ConfigCalls    []string         `json:"config_calls"`
	Modes          []string         `json:"modes"`
	MCPServers     []acp.McpServer  `json:"mcp_servers"`
	BuiltinMCPURL  string           `json:"builtin_mcp_url"`
	BuiltinMCPName string           `json:"builtin_mcp_name"`
	NoComputerUse  string           `json:"no_computer_use"`
	GrokHome       string           `json:"grok_home"`
	Sandbox        string           `json:"sandbox"`
	MCPProbe       *struct {
		UnauthStatus int      `json:"unauth_status"`
		InitStatus   int      `json:"init_status"`
		SessionID    string   `json:"session_id"`
		ListStatus   int      `json:"list_status"`
		Tools        []string `json:"tools"`
		Error        string   `json:"error"`
	} `json:"mcp_probe,omitempty"`
}

func decodeTurnStats(t *testing.T, session *Session) []fakeWorkerStats {
	t.Helper()
	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var out []fakeWorkerStats
	for _, ev := range events {
		if ev.Type != EventToken {
			continue
		}
		var tok TokenPayload
		if err := json.Unmarshal(ev.Payload, &tok); err != nil {
			t.Fatal(err)
		}
		var st fakeWorkerStats
		if err := json.Unmarshal([]byte(tok.Text), &st); err != nil {
			t.Fatalf("unmarshal worker stats (%q): %v", tok.Text, err)
		}
		out = append(out, st)
	}
	return out
}

func fakeWorkerSpawner(t *testing.T, extra map[string]string, spawnCount *atomic.Int32) workerSpawnFunc {
	t.Helper()
	bin := fakeACPPath(t)
	return func(ctx context.Context, spec LaunchSpec) (*spawnedWorker, error) {
		if spawnCount != nil {
			spawnCount.Add(1)
		}
		cmd := exec.Command(bin)
		env := append(os.Environ(), "GBX_WEBUI_HELPER=1", "GBX_WEBUI_HELPER_STATS=1")
		for k, v := range extra {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
		return &spawnedWorker{
			cmd:          cmd,
			defaultModel: "default-model-a",
			cleanup:      func() {},
		}, nil
	}
}

func TestWorkerPoolReusesSingleWorkerAcrossMultiTurnSession(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "multi-turn", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	pool := newWorkerPool(4, 15*time.Minute, fakeWorkerSpawner(t, nil, &spawns))
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	for turnIdx := 1; turnIdx <= 3; turnIdx++ {
		handle, err := timeline.Start(runner, session, LaunchSpec{
			Provider:  "prov-a",
			Workspace: ws,
			Resume:    session.Meta().AgentSessionID,
			Prompt:    "turn message",
		})
		if err != nil {
			t.Fatalf("turn %d Start: %v", turnIdx, err)
		}
		waitDone(t, handle.Done)
	}

	if got := spawns.Load(); got != 1 {
		t.Fatalf("worker spawn count = %d, want 1 across 3 turns", got)
	}
	stats := decodeTurnStats(t, session)
	if len(stats) != 3 {
		t.Fatalf("got %d turn stats, want 3", len(stats))
	}
	pid := stats[0].PID
	for i, st := range stats {
		if st.PID != pid {
			t.Fatalf("turn %d PID = %d, want %d (same warm process)", i+1, st.PID, pid)
		}
		if st.InitCount != 1 || st.NewCount != 1 || st.LoadCount != 0 {
			t.Fatalf("turn %d unexpectedly re-initialized or reloaded: %+v", i+1, st)
		}
		if st.PromptCount != i+1 {
			t.Fatalf("turn %d prompt_count = %d, want %d", i+1, st.PromptCount, i+1)
		}
		if st.SessionID != "grok-1" {
			t.Fatalf("turn %d session_id = %q, want grok-1", i+1, st.SessionID)
		}
	}
}

func TestWorkerPoolHotSwitchProviderCallsReloadWithoutRespawn(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "hot-switch", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	var switchCalls atomic.Int32
	pool := newWorkerPool(4, 15*time.Minute, fakeWorkerSpawner(t, nil, &spawns))
	pool.switchProvider = func(_ context.Context, _ *pooledWorker, spec LaunchSpec) (workerHotSwitchResult, error) {
		switchCalls.Add(1)
		return workerHotSwitchResult{
			defaultModel:  "model-b-default",
			defaultEffort: "high",
			allowedModels: []string{"model-b-default", "model-b-fast"},
		}, nil
	}
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	// Turn 1 on prov-a.
	h1, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "prov-a",
		Workspace: ws,
		Prompt:    "first",
	})
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	waitDone(t, h1.Done)

	// Turn 2 switches managed provider to prov-b -> hot-switch in place.
	h2, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "prov-b",
		Workspace: ws,
		Resume:    session.Meta().AgentSessionID,
		Prompt:    "second",
	})
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	waitDone(t, h2.Done)

	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d, want 1 (hot-switch must not respawn worker)", spawns.Load())
	}
	if switchCalls.Load() != 1 {
		t.Fatalf("switchProvider calls = %d, want 1", switchCalls.Load())
	}
	stats := decodeTurnStats(t, session)
	if len(stats) != 2 {
		t.Fatalf("stats len = %d, want 2", len(stats))
	}
	if stats[0].PID != stats[1].PID {
		t.Fatalf("worker PID changed across hot-switch: %d -> %d", stats[0].PID, stats[1].PID)
	}
	if stats[1].LoadCount != 0 {
		t.Fatalf("hot-switch replayed LoadSession (%d times)", stats[1].LoadCount)
	}
	if len(stats[1].ReloadCalls) != 1 {
		t.Fatalf("reload_provider_models calls = %+v, want 1", stats[1].ReloadCalls)
	}
	reload := stats[1].ReloadCalls[0]
	if reload["session_id"] != "grok-1" || reload["default_model"] != "model-b-default" || reload["model"] != "model-b-default" || reload["effort"] != "high" {
		t.Fatalf("unexpected reload_provider_models params: %+v", reload)
	}
}

func TestWorkerPoolHotSwitchLegacyMethodNotFoundFallsBackToRespawnAndLoad(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "legacy-switch", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	pool := newWorkerPool(4, 15*time.Minute, fakeWorkerSpawner(t, map[string]string{
		"GBX_WEBUI_HELPER_NO_HOT_RELOAD": "1",
	}, &spawns))
	pool.switchProvider = func(_ context.Context, _ *pooledWorker, _ LaunchSpec) (workerHotSwitchResult, error) {
		return workerHotSwitchResult{defaultModel: "model-b"}, nil
	}
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	h1, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-a", Workspace: ws, Prompt: "one"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h1.Done)

	h2, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-b", Workspace: ws, Resume: session.Meta().AgentSessionID, Prompt: "two"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h2.Done)

	if spawns.Load() != 2 {
		t.Fatalf("spawns = %d, want 2 (fallback respawn when worker lacks reload_provider_models)", spawns.Load())
	}
	results := resultPayloads(t, session)
	if len(results) != 2 || results[1].IsError {
		t.Fatalf("results = %+v, want clean turn 2 recovery", results)
	}
	stats := decodeTurnStats(t, session)
	if len(stats) != 2 || stats[1].PID == stats[0].PID || stats[1].LoadCount != 1 {
		t.Fatalf("expected respawn + LoadSession on turn 2, got %+v", stats)
	}
}

func TestWorkerPoolCrashOnReuseTransparentlyRespawnsWithLoadSession(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "crash-recovery", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	bin := fakeACPPath(t)
	pool := newWorkerPool(4, 15*time.Minute, func(_ context.Context, _ LaunchSpec) (*spawnedWorker, error) {
		n := spawns.Add(1)
		cmd := exec.Command(bin)
		env := append(os.Environ(), "GBX_WEBUI_HELPER=1", "GBX_WEBUI_HELPER_STATS=1")
		if n == 1 {
			// First worker succeeds on turn 1, then crashes abruptly on turn 2.
			env = append(env, "GBX_WEBUI_HELPER_CRASH_ON_TURN=2")
		}
		cmd.Env = env
		return &spawnedWorker{cmd: cmd, cleanup: func() {}}, nil
	})
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	h1, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-a", Workspace: ws, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h1.Done)

	// Turn 2 hits warm worker #1, which exits unexpectedly before emitting output.
	// Pool must transparently respawn worker #2 and resume via session/load.
	h2, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "prov-a",
		Workspace: ws,
		Resume:    session.Meta().AgentSessionID,
		Prompt:    "second",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h2.Done)

	if spawns.Load() != 2 {
		t.Fatalf("spawns = %d, want 2 after crash recovery", spawns.Load())
	}
	results := resultPayloads(t, session)
	if len(results) != 2 || results[0].IsError || results[1].IsError {
		t.Fatalf("results = %+v, want both turns successful", results)
	}
	stats := decodeTurnStats(t, session)
	if len(stats) != 2 {
		t.Fatalf("stats = %+v, want 2", stats)
	}
	if stats[1].PID == stats[0].PID {
		t.Fatalf("expected new PID after crash recovery, both were %d", stats[0].PID)
	}
	if stats[1].LoadCount != 1 || stats[1].SessionID != "grok-1" {
		t.Fatalf("expected session/load of grok-1 on respawned worker, got %+v", stats[1])
	}

	// Turn 3 reuses recovered worker #2 without another spawn.
	h3, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "prov-a",
		Workspace: ws,
		Resume:    session.Meta().AgentSessionID,
		Prompt:    "third",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h3.Done)
	if spawns.Load() != 2 {
		t.Fatalf("spawns after turn 3 = %d, want 2", spawns.Load())
	}
	stats = decodeTurnStats(t, session)
	if len(stats) != 3 || stats[2].PID != stats[1].PID || stats[2].LoadCount != 1 {
		t.Fatalf("turn 3 did not reuse recovered worker #2: %+v", stats)
	}
}

func TestWorkerPoolCancelKeepsHealthyWorkerWarm(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "cancel-reuse", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	pool := newWorkerPool(4, 15*time.Minute, fakeWorkerSpawner(t, map[string]string{
		"GBX_WEBUI_HELPER_SLEEP_ON_TURN": "1",
	}, &spawns))
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	h1, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-a", Workspace: ws, Prompt: "slow"})
	if err != nil {
		t.Fatal(err)
	}
	waitAgentSession(t, session)
	if !timeline.RequestCancel(session.ID()) {
		t.Fatal("RequestCancel returned false")
	}
	waitDone(t, h1.Done)

	results := resultPayloads(t, session)
	if len(results) != 1 || !results[0].Cancelled || results[0].IsError {
		t.Fatalf("turn 1 result = %+v, want cancelled without error", results)
	}

	// Turn 2 runs on the SAME warm worker without respawning.
	h2, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "prov-a",
		Workspace: ws,
		Resume:    session.Meta().AgentSessionID,
		Prompt:    "fast follow-up",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h2.Done)

	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d, want 1 (graceful session/cancel must keep worker warm)", spawns.Load())
	}
	stats := decodeTurnStats(t, session)
	if len(stats) != 1 || stats[0].InitCount != 1 || stats[0].LoadCount != 0 || stats[0].PromptCount != 2 {
		t.Fatalf("unexpected turn 2 stats after cancel: %+v", stats)
	}
}

func TestWorkerPoolManagedToNativeSwitchAndStaleSessionReload(t *testing.T) {
	store := newTestStore(t)
	ws := t.TempDir()
	session, err := store.Create(Meta{Title: "managed-native", Provider: "prov-a", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}

	var spawns atomic.Int32
	pool := newWorkerPool(4, 15*time.Minute, fakeWorkerSpawner(t, nil, &spawns))
	defer pool.Close()

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	// Turn 1: managed prov-a (spawns worker #1).
	h1, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-a", Workspace: ws, Prompt: "managed 1"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h1.Done)

	// Turn 2: switch to native default (must spawn separate native worker #2 and LoadSession).
	h2, err := timeline.Start(runner, session, LaunchSpec{Provider: "default", Workspace: ws, Resume: session.Meta().AgentSessionID, Prompt: "native 2"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h2.Done)

	// Turn 3: switch back to managed prov-a (worker #1 is marked stale for grok-1,
	// so pool must NOT reuse stale in-memory state — spawns fresh managed worker #3 + LoadSession).
	h3, err := timeline.Start(runner, session, LaunchSpec{Provider: "prov-a", Workspace: ws, Resume: session.Meta().AgentSessionID, Prompt: "managed 3"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, h3.Done)

	stats := decodeTurnStats(t, session)
	if len(stats) != 3 {
		t.Fatalf("stats len = %d, want 3", len(stats))
	}
	if stats[1].PID == stats[0].PID || stats[1].LoadCount != 1 {
		t.Fatalf("managed -> native did not isolate worker + LoadSession: %+v", stats)
	}
	if stats[2].PID == stats[0].PID || stats[2].PID == stats[1].PID || stats[2].LoadCount != 1 {
		t.Fatalf("native -> managed reused stale worker instead of fresh LoadSession: %+v", stats)
	}
}

func TestWorkerPoolIdleEvictionMaxSizeAndCleanCloseNoGoroutineLeak(t *testing.T) {
	store := newTestStore(t)
	ws1, ws2, ws3 := t.TempDir(), t.TempDir(), t.TempDir()

	var spawns atomic.Int32
	var mu sync.Mutex
	var cleanups int
	baseSpawn := fakeWorkerSpawner(t, nil, &spawns)
	pool := newWorkerPool(2, 120*time.Millisecond, func(ctx context.Context, spec LaunchSpec) (*spawnedWorker, error) {
		sw, err := baseSpawn(ctx, spec)
		if err != nil {
			return nil, err
		}
		orig := sw.cleanup
		sw.cleanup = func() {
			orig()
			mu.Lock()
			cleanups++
			mu.Unlock()
		}
		return sw, nil
	})

	runner := NewRunner(2)
	runner.workerPool = pool
	timeline := NewTimeline()

	baselineGoroutines := runtime.NumGoroutine()

	runOne := func(ws string) {
		t.Helper()
		sess, err := store.Create(Meta{Title: "evict", Provider: "prov-a", Workspace: ws})
		if err != nil {
			t.Fatal(err)
		}
		h, err := timeline.Start(runner, sess, LaunchSpec{Provider: "prov-a", Workspace: ws, Prompt: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, h.Done)
	}

	// Fill pool to maxSize=2, then add 3rd workspace -> oldest idle evicted.
	runOne(ws1)
	runOne(ws2)
	runOne(ws3)
	if pool.Size() > 2 {
		t.Fatalf("pool size = %d, exceeds maxSize=2", pool.Size())
	}

	// Wait for idle TTL eviction to close remaining idle workers cleanly.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pool.Size() == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pool.Size() != 0 {
		t.Fatalf("idle workers were not evicted after TTL, size=%d", pool.Size())
	}

	// Spawn one more and verify explicit Close() terminates immediately & rejects future acquires.
	runOne(ws1)
	if pool.Size() != 1 {
		t.Fatalf("pool size = %d, want 1", pool.Size())
	}
	pool.Close()
	if pool.Size() != 0 {
		t.Fatalf("pool size after Close = %d, want 0", pool.Size())
	}
	if _, _, err := pool.acquire(context.Background(), LaunchSpec{Provider: "prov-a", Workspace: ws1}, ""); err != ErrClosing {
		t.Fatalf("acquire after Close = %v, want ErrClosing", err)
	}

	mu.Lock()
	gotCleanups := cleanups
	mu.Unlock()
	if gotCleanups != int(spawns.Load()) {
		t.Fatalf("cleanups = %d, spawns = %d (leaked worker cleanup)", gotCleanups, spawns.Load())
	}

	// Allow runtime timers/goroutines to settle and verify no sustained goroutine leak.
	settleDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(settleDeadline) {
		if runtime.NumGoroutine() <= baselineGoroutines+6 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baselineGoroutines+6 {
		t.Fatalf("possible goroutine leak after pool.Close(): before=%d after=%d", baselineGoroutines, after)
	}
}

func TestWorkerPoolBuiltinComputerUseRoutesOverHTTPAndInteropsWithGBXSessions(t *testing.T) {
	home := isolateConfig(t)
	fakeBin := fakeACPPath(t)
	t.Setenv(groklaunch.BinaryEnv, fakeBin)
	t.Setenv("GBX_WEBUI_HELPER", "1")
	t.Setenv("GBX_WEBUI_HELPER_STATS", "1")
	t.Setenv("GBX_WEBUI_HELPER_PROBE_MCP", "1")
	t.Setenv("GBX_GROK_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Setenv("GBX_NO_COMPUTER_USE", "")

	// Fake upstream OpenAI gateways for prov-a and prov-b so ControlGateway + SwitchProvider run end-to-end.
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"dfmodel","name":"DeepSeek-V4-Flash","rate_multiplier":0.5,"rate_unit":"credits"}]}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"cmodel","name":"Sonus","rate_multiplier":2.0,"rate_unit":"credits"}]}`))
	}))
	defer upstreamB.Close()

	seedConfig(t, func(cfg *provider.Config) {
		cfg.ActiveProvider = "prov-a"
		cfg.Providers["prov-a"] = provider.Provider{
			Name:         "prov-a",
			Type:         "openai",
			Endpoint:     upstreamA.URL + "/v1",
			APIKey:       "sk-secret-prov-a-1234",
			Model:        "dfmodel",
			DefaultModel: "dfmodel",
		}
		cfg.Providers["prov-b"] = provider.Provider{
			Name:         "prov-b",
			Type:         "openai",
			Endpoint:     upstreamB.URL + "/v1",
			APIKey:       "sk-secret-prov-b-5678",
			Model:        "cmodel",
			DefaultModel: "cmodel",
		}
	})

	ws := t.TempDir()
	fakeCUA := &fakeWebUICUABackend{}
	fakeBrowser := &fakeWebUIBrowserBackend{}
	srv, err := New(Config{
		Workspace:             ws,
		StoreRoot:             t.TempDir(),
		Token:                 "secret",
		SelfBinary:            "/opt/bin/gbx",
		ComputerUse:           true,
		AllowedApps:           []string{"Google Chrome"},
		MCPCUABackend:         fakeCUA,
		MCPBrowserPageBackend: fakeBrowser,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	// 1. Managed turn 1 on prov-a -> mounts /gbx/mcp on ControlGateway, zero stdio subprocess!
	sess, err := srv.store.Create(Meta{Title: "cua-http", Provider: "prov-a", Workspace: ws, Sandbox: SandboxWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	h1, err := srv.startTurn(sess, "inspect window", nil)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	waitDone(t, h1.Done)

	stats := decodeTurnStats(t, sess)
	if len(stats) != 1 {
		t.Fatalf("expected 1 turn stat, got %+v", stats)
	}
	st1 := stats[0]
	if !strings.HasPrefix(st1.BuiltinMCPURL, "http://127.0.0.1:") || !strings.HasSuffix(st1.BuiltinMCPURL, "/gbx/mcp") {
		t.Fatalf("expected http://127.0.0.1:<port>/gbx/mcp, got %q", st1.BuiltinMCPURL)
	}
	if st1.BuiltinMCPName != "gbx-computer-use" {
		t.Fatalf("GBX_BUILTIN_MCP_NAME = %q, want gbx-computer-use", st1.BuiltinMCPName)
	}
	if len(st1.MCPServers) != 0 {
		t.Fatalf("managed worker must NOT pass stdio gbx-computer-use via ACP McpServers, got %+v", st1.MCPServers)
	}
	if st1.MCPProbe == nil || st1.MCPProbe.UnauthStatus != http.StatusUnauthorized || st1.MCPProbe.InitStatus != http.StatusOK || st1.MCPProbe.ListStatus != http.StatusOK || st1.MCPProbe.SessionID == "" {
		t.Fatalf("in-process /gbx/mcp HTTP probe failed: %+v", st1.MCPProbe)
	}
	if !slices.Contains(st1.MCPProbe.Tools, "ui_list_windows") || !slices.Contains(st1.MCPProbe.Tools, "browser_read_page") {
		t.Fatalf("expected Computer Use tools from /gbx/mcp, got %v", st1.MCPProbe.Tools)
	}

	// Verify CLI session interoperability (~/.gbx/grok/sessions -> ~/.gbx/sessions).
	wantGrokHome := filepath.Join(home, ".gbx", "grok")
	if filepath.Clean(st1.GrokHome) != filepath.Clean(wantGrokHome) {
		t.Fatalf("GBX_GROK_HOME = %q, want %q", st1.GrokHome, wantGrokHome)
	}
	if target, err := os.Readlink(filepath.Join(wantGrokHome, "sessions")); err != nil || filepath.Clean(target) != filepath.Clean(filepath.Join(home, ".gbx", "sessions")) {
		t.Fatalf("expected ~/.gbx/grok/sessions -> ~/.gbx/sessions, got (%q, %v)", target, err)
	}

	// 2. Real end-to-end hot-switch prov-a -> prov-b via live ControlGateway.SwitchProvider + _x.ai/gbx/reload_provider_models!
	if _, err := sess.UpdateMeta(func(m *Meta) { m.Provider = "prov-b" }); err != nil {
		t.Fatal(err)
	}
	h2, err := srv.startTurn(sess, "continue on prov-b", nil)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	waitDone(t, h2.Done)

	stats = decodeTurnStats(t, sess)
	if len(stats) != 2 {
		t.Fatalf("expected 2 turn stats, got %+v", stats)
	}
	st2 := stats[1]
	if st2.PID != st1.PID {
		t.Fatalf("expected same worker PID across live ControlGateway hot-switch: %d -> %d", st1.PID, st2.PID)
	}
	if st2.LoadCount != 0 || len(st2.ReloadCalls) != 1 {
		t.Fatalf("expected 0 LoadSession and 1 reload_provider_models call, got %+v", st2)
	}
	if st2.ReloadCalls[0]["default_model"] != "cmodel" {
		t.Fatalf("reload_provider_models default_model = %v, want cmodel", st2.ReloadCalls[0]["default_model"])
	}

	// 3. Verify live ControlGateway backs /api/usage directly (without spinning up a separate usage gateway).
	if gw := srv.workerPool.ActiveControlGateway("prov-b"); gw == nil {
		t.Fatal("expected live ControlGateway on worker pool for prov-b after hot-switch")
	}
	ts := registerHTTPTestServer(t, srv.Handler())
	usageStatus, usageBody := doJSON(t, "GET", ts.URL+"/api/usage?session="+sess.ID(), "secret", "")
	if usageStatus != http.StatusOK || !strings.Contains(string(usageBody), `"name":"prov-b"`) {
		t.Fatalf("GET /api/usage?session=%s = %d: %s", sess.ID(), usageStatus, usageBody)
	}
	if strings.Contains(string(usageBody), "sk-secret-prov-b-5678") || strings.Contains(string(usageBody), "sk-secret-prov-a-1234") {
		t.Fatalf("API key leaked in /api/usage: %s", usageBody)
	}
	srv.usageGatewaysMu.Lock()
	fallbackCount := len(srv.usageGateways)
	srv.usageGatewaysMu.Unlock()
	if fallbackCount != 0 {
		t.Fatalf("expected /api/usage to reuse live pooled worker ControlGateway, got %d fallback usage gateways", fallbackCount)
	}

	// 4. MarkMCPDirty triggers _x.ai/gbx/reload_mcp on next turn.
	srv.workerPool.MarkMCPDirty(ws)
	h3, err := srv.startTurn(sess, "after mcp change", nil)
	if err != nil {
		t.Fatalf("turn 3: %v", err)
	}
	waitDone(t, h3.Done)
	stats = decodeTurnStats(t, sess)
	if len(stats) != 3 || stats[2].PID != st1.PID || stats[2].ReloadMCPCalls != 1 {
		t.Fatalf("expected reload_mcp on warm worker, got %+v", stats[len(stats)-1])
	}

	// 4. Native default provider keeps stdio fallback (no ControlGateway -> no GBX_BUILTIN_MCP_URL).
	nativeSess, err := srv.store.Create(Meta{Title: "native-cua", Provider: provider.DefaultProvider, Workspace: ws, Sandbox: SandboxWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	hn, err := srv.startTurn(nativeSess, "native cua", nil)
	if err != nil {
		t.Fatalf("native turn: %v", err)
	}
	waitDone(t, hn.Done)
	nStats := decodeTurnStats(t, nativeSess)
	if len(nStats) != 1 {
		t.Fatalf("native stats = %+v", nStats)
	}
	if nStats[0].BuiltinMCPURL != "" {
		t.Fatalf("native worker unexpectedly received GBX_BUILTIN_MCP_URL=%q", nStats[0].BuiltinMCPURL)
	}
	if len(nStats[0].MCPServers) != 1 || nStats[0].MCPServers[0].Stdio == nil || nStats[0].MCPServers[0].Stdio.Name != "gbx-computer-use" {
		t.Fatalf("native worker missing stdio gbx-computer-use fallback: %+v", nStats[0].MCPServers)
	}

	// 5. --no-computer-use (ComputerUse=false) sets GBX_NO_COMPUTER_USE=1 and mounts neither HTTP nor stdio.
	disabledSrv, err := New(Config{
		Workspace:   ws,
		StoreRoot:   t.TempDir(),
		Token:       "secret",
		SelfBinary:  "/opt/bin/gbx",
		ComputerUse: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = disabledSrv.Close(ctx)
	})
	disSess, err := disabledSrv.store.Create(Meta{Title: "no-cua", Provider: "prov-a", Workspace: ws, Sandbox: SandboxWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	hd, err := disabledSrv.startTurn(disSess, "no cua", nil)
	if err != nil {
		t.Fatalf("disabled cua turn: %v", err)
	}
	waitDone(t, hd.Done)
	dStats := decodeTurnStats(t, disSess)
	if len(dStats) != 1 || dStats[0].BuiltinMCPURL != "" || dStats[0].NoComputerUse != "1" || len(dStats[0].MCPServers) != 0 {
		t.Fatalf("expected ComputerUse=false to suppress HTTP & stdio CUA, got %+v", dStats)
	}
}
