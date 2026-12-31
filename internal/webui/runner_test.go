package webui

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/config"
	"github.com/acpldev/gbx/internal/modelsdev"
	"github.com/acpldev/gbx/internal/provider"
	acp "github.com/coder/acp-go-sdk"
)

func TestBuildArgs(t *testing.T) {
	args := buildArgs(LaunchSpec{Prompt: "hello world"})
	want := []string{"agent", "--no-leader", "--always-approve", "stdio"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v, want %v", args, want)
	}
	// The prompt never travels in argv: it is sent over ACP session/prompt.
	blocks, err := promptBlocks(LaunchSpec{Prompt: "hello world"})
	if err != nil || len(blocks) != 1 || blocks[0].Text == nil || blocks[0].Text.Text != "hello world" {
		t.Fatalf("blocks = %+v (%v)", blocks, err)
	}
	// A mode that asks omits --always-approve so Grok Build sends RequestPermission over stdio.
	asking := strings.Join(buildArgs(LaunchSpec{Prompt: "p", PermissionMode: "default"}), " ")
	if asking != "agent --no-leader stdio" {
		t.Fatalf("asking args = %q", asking)
	}
}

func TestBuildArgsAddsModelAndEffortStrippingOneM(t *testing.T) {
	args := buildArgs(LaunchSpec{Prompt: "p", Model: "grok-4-heavy[1m]", Effort: "xhigh"})
	joined := strings.Join(args, "\x00")
	for _, fragment := range []string{"\x00-m\x00grok-4-heavy\x00", "\x00--reasoning-effort\x00xhigh\x00"} {
		if !strings.Contains(joined, fragment) {
			t.Fatalf("missing %q in %v", fragment, args)
		}
	}
	// Empty knobs are omitted rather than sent blank.
	plain := strings.Join(buildArgs(LaunchSpec{Prompt: "p"}), "\x00")
	if strings.Contains(plain, "-m\x00") || strings.Contains(plain, "--reasoning-effort") {
		t.Fatalf("empty spec added flags: %v", plain)
	}
	// Codex's "ultra" tier is normalized to Grok Build's "max", and invalid tiers are omitted.
	ultra := strings.Join(buildArgs(LaunchSpec{Prompt: "p", Effort: "ultra"}), "\x00")
	if !strings.Contains(ultra, "\x00--reasoning-effort\x00max\x00") {
		t.Fatalf("ultra effort not normalized to max: %v", ultra)
	}
	invalid := strings.Join(buildArgs(LaunchSpec{Prompt: "p", Effort: "invalid"}), "\x00")
	if strings.Contains(invalid, "--reasoning-effort") {
		t.Fatalf("invalid effort should be omitted: %v", invalid)
	}
}

var (
	initialProcessEnv []string
	fakeACPOnce       sync.Once
	fakeACPDir        string
	fakeACPBin        string
	fakeACPErr        error
)

func TestMain(m *testing.M) {
	initialProcessEnv = os.Environ()
	code := m.Run()
	if fakeACPDir != "" {
		_ = os.RemoveAll(fakeACPDir)
	}
	os.Exit(code)
}

// fakeACPPath compiles a small standalone ACP fake once per test run so runner
// tests exercise real child processes, pipes, and signal handling without
// paying ~1s per spawn to initialize the full -race test binary.
func fakeACPPath(t *testing.T) string {
	t.Helper()
	fakeACPOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gbx-webui-fakeacp-*")
		if err != nil {
			fakeACPErr = err
			return
		}
		fakeACPDir = dir
		bin := filepath.Join(dir, "fakeacp")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		build := exec.Command("go", "build", "-o", bin, "./testdata/fakeacp")
		if len(initialProcessEnv) > 0 {
			build.Env = initialProcessEnv
		}
		if out, err := build.CombinedOutput(); err != nil {
			fakeACPErr = errors.New("build fakeacp: " + err.Error() + ": " + string(out))
			return
		}
		fakeACPBin = bin
	})
	if fakeACPErr != nil {
		t.Fatal(fakeACPErr)
	}
	return fakeACPBin
}

func helperPrepare(t *testing.T, text string, sleep bool) LaunchFunc {
	t.Helper()
	return helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_TEXT":      text,
		"GBX_WEBUI_HELPER_USAGE_IN":  "2",
		"GBX_WEBUI_HELPER_USAGE_OUT": "3",
		"GBX_WEBUI_HELPER_COST":      "0.01",
	}, sleep)
}

func helperPrepareEnv(t *testing.T, extra map[string]string, sleep bool) LaunchFunc {
	t.Helper()
	executable := fakeACPPath(t)
	return func(ctx context.Context, spec LaunchSpec) (*exec.Cmd, func(), error) {
		cmd := exec.Command(executable)
		env := append(os.Environ(), "GBX_WEBUI_HELPER=1")
		for k, v := range extra {
			env = append(env, k+"="+v)
		}
		if sleep {
			env = append(env, "GBX_WEBUI_HELPER_SLEEP=1")
		}
		cmd.Env = env
		return cmd, func() {}, nil
	}
}

func newTestRunner(t *testing.T, prepare LaunchFunc) *Runner {
	t.Helper()
	runner := NewRunner(2)
	runner.Prepare = prepare
	return runner
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("turn did not finish")
	}
}

func TestRunnerStoresTurnEvents(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Provider: "default", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepare(t, "hi", false))
	timeline := NewTimeline()

	handle, err := timeline.Start(runner, session, LaunchSpec{Provider: "default", Workspace: session.Meta().Workspace, Prompt: "hello"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)

	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(events))
	for _, event := range events {
		kinds = append(kinds, event.Type)
	}
	joined := strings.Join(kinds, ",")
	for _, kind := range []string{EventUser, EventInit, EventToken, EventResult} {
		if !strings.Contains(joined, kind) {
			t.Fatalf("missing %s in %v", kind, kinds)
		}
	}
	meta := session.Meta()
	if meta.Turns != 1 {
		t.Fatalf("Turns = %d, want 1", meta.Turns)
	}
	if meta.AgentSessionID != "grok-1" {
		t.Fatalf("AgentSessionID = %q, want grok-1", meta.AgentSessionID)
	}
	if meta.Usage.InputTokens != 2 || meta.Usage.OutputTokens != 3 || meta.Usage.CostUSD != 0.01 {
		t.Fatalf("usage = %+v", meta.Usage)
	}
}

func TestRunnerResumesSessionAndSuppressesReplayChunks(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Provider: "default", Workspace: t.TempDir(), AgentSessionID: "grok-existing"})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepare(t, "fresh reply", false))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Provider:  "default",
		Workspace: session.Meta().Workspace,
		Resume:    "grok-existing",
		Prompt:    "next turn",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)

	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	for _, ev := range events {
		if ev.Type == EventToken {
			var tok TokenPayload
			_ = json.Unmarshal(ev.Payload, &tok)
			streamed.WriteString(tok.Text)
		}
	}
	if streamed.String() != "fresh reply" {
		t.Fatalf("streamed text = %q, want %q (replayed history must be suppressed)", streamed.String(), "fresh reply")
	}
}

func TestRunnerTurnCostIsDifferenceOfRunningTotal(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	timeline := NewTimeline()
	for _, cost := range []string{"0.015", "0.04"} {
		prepare := helperPrepareEnv(t, map[string]string{
			"GBX_WEBUI_HELPER_USAGE_IN":  "5",
			"GBX_WEBUI_HELPER_USAGE_OUT": "1",
			"GBX_WEBUI_HELPER_COST":      cost,
		}, false)
		handle, err := timeline.Start(newTestRunner(t, prepare), session, LaunchSpec{Prompt: "p"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitDone(t, handle.Done)
	}
	results := resultPayloads(t, session)
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	second := results[1]
	if second.Usage.CostUSD != 0.04 || second.TurnUsage == nil || !nearly(second.TurnUsage.CostUSD, 0.025) {
		t.Fatalf("second result = %+v turn=%+v", second, second.TurnUsage)
	}
	meta := session.Meta()
	if !nearly(meta.Usage.CostUSD, 0.04) || meta.Usage.InputTokens != 10 {
		t.Fatalf("conversation usage = %+v", meta.Usage)
	}
}

func TestMetaRecordTurnIgnoresZeroedAndRestartedTotals(t *testing.T) {
	meta := Meta{}
	meta.recordTurn(Usage{CostUSD: 0.02})
	if turn := meta.recordTurn(Usage{}); turn.CostUSD != 0 || meta.SessionCostUSD != 0.02 {
		t.Fatalf("zeroed result: turn=%+v meta=%+v", turn, meta)
	}
	if turn := meta.recordTurn(Usage{CostUSD: 0.005}); turn.CostUSD != 0.005 || !nearly(meta.Usage.CostUSD, 0.025) {
		t.Fatalf("restarted total: turn=%+v meta=%+v", turn, meta)
	}
}

func resultPayloads(t *testing.T, session *Session) []ResultPayload {
	t.Helper()
	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var results []ResultPayload
	for _, event := range events {
		if event.Type != EventResult {
			continue
		}
		var result ResultPayload
		if err := json.Unmarshal(event.Payload, &result); err != nil {
			t.Fatal(err)
		}
		results = append(results, result)
	}
	return results
}

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestRunnerRejectsSecondTurn(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepare(t, "", true))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{Prompt: "one"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		handle.Cancel()
		waitDone(t, handle.Done)
	}()
	if _, err := timeline.Start(runner, session, LaunchSpec{Prompt: "two"}); err != ErrBusy {
		t.Fatalf("second Start = %v, want ErrBusy", err)
	}
	if !timeline.Running(session.ID()) {
		t.Fatal("Running() is false during a turn")
	}
}

func TestRunnerCancelClosesDone(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepare(t, "", true))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{Prompt: "long"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if !timeline.RequestCancel(session.ID()) {
		t.Fatal("RequestCancel found no turn")
	}
	waitDone(t, handle.Done)
	if timeline.Running(session.ID()) {
		t.Fatal("turn still marked running after cancel")
	}
	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == EventError {
			t.Fatalf("cancel stored an error event: %s", event.Payload)
		}
	}
	results := resultPayloads(t, session)
	if len(results) != 1 || !results[0].Cancelled || results[0].IsError {
		t.Fatalf("results after cancel = %+v", results)
	}
}

func TestRunnerClosesTurnWithoutResult(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	crashPrepare := helperPrepareEnv(t, map[string]string{"GBX_WEBUI_HELPER_CRASH": "1"}, false)
	handle, err := NewTimeline().Start(newTestRunner(t, crashPrepare), session, LaunchSpec{Prompt: "p"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)
	results := resultPayloads(t, session)
	if len(results) != 1 || !results[0].IsError || results[0].Cancelled {
		t.Fatalf("results = %+v", results)
	}
}

func TestRunnerLaunchFailureIsStored(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, func(ctx context.Context, spec LaunchSpec) (*exec.Cmd, func(), error) {
		return nil, nil, context.DeadlineExceeded
	})
	timeline := NewTimeline()
	if _, err := timeline.Start(runner, session, LaunchSpec{Prompt: "p"}); err == nil {
		t.Fatal("Start returned no error from the launcher")
	}
	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var sawError, sawResult bool
	for _, event := range events {
		switch event.Type {
		case EventError:
			sawError = true
		case EventResult:
			sawResult = true
		}
	}
	if !sawError || !sawResult {
		t.Fatalf("events after a launch failure = %+v", events)
	}
	if timeline.Running(session.ID()) {
		t.Fatal("a failed launch left the turn running")
	}
}

func TestRunnerConcurrencyLimit(t *testing.T) {
	store := newTestStore(t)
	first, err := store.Create(Meta{Title: "a", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(Meta{Title: "b", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(1)
	runner.Prepare = helperPrepare(t, "", true)
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, first, LaunchSpec{Prompt: "one"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		handle.Cancel()
		waitDone(t, handle.Done)
	}()

	started := time.Now()
	queued, err := timeline.Start(runner, second, LaunchSpec{Prompt: "two"})
	if err != nil {
		t.Fatalf("Start queued: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Start blocked for %s while queued", elapsed)
	}
	if !timeline.Running(second.ID()) {
		t.Fatal("a queued turn is not reported as running")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		events, _ := second.Events(0)
		seen := false
		for _, event := range events {
			if event.Type == EventStatus && strings.Contains(string(event.Payload), "queued") {
				seen = true
			}
		}
		if seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a turn waiting for a slot did not report queued")
		}
		time.Sleep(20 * time.Millisecond)
	}
	queued.Cancel()
	waitDone(t, queued.Done)
	results := resultPayloads(t, second)
	if len(results) != 1 || !results[0].Cancelled {
		t.Fatalf("results after cancelling a queued turn = %+v", results)
	}
}

func TestDefaultLauncherDefaultProviderUsesGrok(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GBX_GROK_HOME", "")
	t.Setenv("GROK_HOME", "")
	t.Setenv("GBX_GROK_SANDBOX", "off")
	t.Setenv("GROK_SANDBOX", "off")
	bin := t.TempDir()
	// Windows resolves commands only with a PATHEXT extension.
	name := "grok"
	if runtime.GOOS == "windows" {
		name = "grok.exe"
	}
	script := filepath.Join(bin, name)
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Skipf("cannot write a shell script here: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	cmd, cleanup, err := DefaultLauncher(context.Background(), LaunchSpec{Provider: "default", Prompt: "p"})
	if err != nil {
		t.Fatalf("DefaultLauncher: %v", err)
	}
	defer cleanup()
	if cmd == nil {
		t.Fatal("DefaultLauncher returned no command")
	}
	if cmd.Path != script {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, script)
	}
	if got := strings.Join(cmd.Args[1:], " "); got != "agent --no-leader --always-approve stdio" {
		t.Fatalf("args = %v", cmd.Args)
	}
	env := strings.Join(cmd.Env, "\n")
	wantGrokHome := "GBX_GROK_HOME=" + filepath.Join(home, ".gbx", "grok")
	if strings.Contains(env, "GBX_GROK_SANDBOX=off") || !strings.Contains(env, "GBX_GROK_SANDBOX=workspace") || !strings.Contains(env, "GBX_GROK_DISABLE_AUTOUPDATER=1") || !strings.Contains(env, wantGrokHome) || strings.Contains(env, "GBX_GROK_CONFIG=") {
		t.Fatalf("unexpected env = %s", env)
	}
	if target, err := os.Readlink(filepath.Join(home, ".gbx", "grok", "sessions")); err != nil || filepath.Clean(target) != filepath.Clean(filepath.Join(home, ".gbx", "sessions")) {
		t.Fatalf("expected ~/.gbx/grok/sessions -> ~/.gbx/sessions, got (%q, %v)", target, err)
	}

	// Session worktrees with a synthesized .grok/sandbox.toml profile must select GBX_GROK_SANDBOX=gbx_worktree.
	wt := t.TempDir()
	_ = os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /tmp/repo/.git/worktrees/w1\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(wt, ".grok"), 0o755)
	_ = os.WriteFile(filepath.Join(wt, ".grok", "sandbox.toml"), []byte("[profiles.gbx_worktree]\nextends = \"workspace\"\n"), 0o600)
	wtCmd, wtClean, err := DefaultLauncher(context.Background(), LaunchSpec{Provider: "default", Workspace: wt, Prompt: "p"})
	if err != nil {
		t.Fatalf("DefaultLauncher(worktree): %v", err)
	}
	defer wtClean()
	if !strings.Contains(strings.Join(wtCmd.Env, "\n"), "GBX_GROK_SANDBOX=gbx_worktree") {
		t.Fatalf("expected GBX_GROK_SANDBOX=gbx_worktree in %v", wtCmd.Env)
	}

	// LegacyClaudeDefault must refuse launching silently on default until cleared.
	if err := config.Update(func(cfg *provider.Config) error {
		cfg.LegacyClaudeDefault = "old-claude-profile"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DefaultLauncher(context.Background(), LaunchSpec{Provider: "default", Prompt: "p"}); err == nil {
		t.Fatal("DefaultLauncher accepted retired LegacyClaudeDefault")
	}
}

func TestDefaultLauncherUnknownProvider(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bin := t.TempDir()
	script := filepath.Join(bin, "grok")
	_ = os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, _, err := DefaultLauncher(context.Background(), LaunchSpec{Provider: "nope", Prompt: "p"}); err == nil {
		t.Fatal("DefaultLauncher accepted an unknown provider")
	}
}

func TestPermissionRoundTrip(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var seenArgs []string
	basePrepare := helperPrepareEnv(t, map[string]string{"GBX_WEBUI_HELPER_PERMISSION": "1"}, false)
	runner := newTestRunner(t, func(ctx context.Context, spec LaunchSpec) (*exec.Cmd, func(), error) {
		seenArgs = buildArgs(spec)
		return basePrepare(ctx, spec)
	})
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{Prompt: "run migration", PermissionMode: "default"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if strings.Contains(strings.Join(seenArgs, " "), "--always-approve") {
		t.Fatalf("default permission mode passed --always-approve: %v", seenArgs)
	}

	var request PermissionPayload
	deadline := time.Now().Add(10 * time.Second)
	for request.RequestID == "" {
		events, _ := session.Events(0)
		for _, event := range events {
			if event.Type == EventPermission {
				_ = json.Unmarshal(event.Payload, &request)
				if strings.Contains(string(event.Payload), "hush") {
					t.Fatalf("a credential reached the history: %s", event.Payload)
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no permission request was stored")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if request.ToolName != "Bash" || !request.CanRemember || request.BlockedPath != "/w/db.sql" {
		t.Fatalf("request = %+v", request)
	}
	// Unknown request id is refused; real one is answered once.
	if err := timeline.Respond(session, PermissionDecision{RequestID: "nope", Behavior: "allow"}); !errors.Is(err, errUnknownRequest) {
		t.Fatalf("unknown request = %v, want errUnknownRequest", err)
	}
	decision := PermissionDecision{RequestID: request.RequestID, Behavior: "allow", Remember: true, Mode: "acceptEdits"}
	if err := timeline.Respond(session, decision); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if err := timeline.Respond(session, decision); err == nil {
		t.Fatal("answered the same request twice")
	}
	waitDone(t, handle.Done)

	events, _ := session.Events(0)
	var resultText string
	var resolved bool
	for _, event := range events {
		if event.Type == EventToken {
			var tok TokenPayload
			_ = json.Unmarshal(event.Payload, &tok)
			resultText += tok.Text
		}
		if event.Type == EventPermissionResolved && strings.Contains(string(event.Payload), `"behavior":"allow"`) {
			resolved = true
		}
	}
	if resultText != "selected:opt-always" {
		t.Fatalf("agent received %q, want selected:opt-always", resultText)
	}
	if meta := session.Meta(); meta.PermissionMode != "acceptEdits" {
		t.Fatalf("mode after approval = %q", meta.PermissionMode)
	}
	if !resolved {
		t.Fatal("the answer was not recorded")
	}
}

func TestPermissionOptionSelection(t *testing.T) {
	pending := pendingPermission{
		allowOnce:   "once",
		allowAlways: "always",
		rejectOnce:  "reject",
	}
	if opt, ok := pending.optionFor(PermissionDecision{Behavior: "allow"}); !ok || opt != "once" {
		t.Fatalf("allow once = %q, %v", opt, ok)
	}
	if opt, ok := pending.optionFor(PermissionDecision{Behavior: "allow", Remember: true}); !ok || opt != "always" {
		t.Fatalf("allow always = %q, %v", opt, ok)
	}
	if opt, ok := pending.optionFor(PermissionDecision{Behavior: "deny"}); !ok || opt != "reject" {
		t.Fatalf("deny = %q, %v", opt, ok)
	}
	if _, ok := pending.optionFor(PermissionDecision{Behavior: "maybe"}); ok {
		t.Fatal("accepted an unknown behavior")
	}
}

func TestRunnerMarksSubscriptionResults(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handle, err := NewTimeline().Start(newTestRunner(t, helperPrepare(t, "ok", false)), session,
		LaunchSpec{Provider: "sub", Subscription: true, Workspace: session.Meta().Workspace, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, handle.Done)
	events, _ := session.Events(0)
	last := events[len(events)-1]
	if last.Type != EventResult || !strings.Contains(string(last.Payload), `"subscription":true`) {
		t.Fatalf("last event = %s %s", last.Type, last.Payload)
	}
}

func TestAcceptEditsAutoApprovesEditOnlyAndMCPInit(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_ACCEPT_EDITS": "1",
		"GBX_WEBUI_HELPER_MCP":          "1",
		"GBX_WEBUI_HELPER_COMMANDS":     "review,commit",
	}, false))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Workspace:      session.Meta().Workspace,
		Prompt:         "edit and run",
		PermissionMode: "acceptEdits",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Only the Bash execute tool should prompt; the Edit tool must have been auto-approved.
	var request PermissionPayload
	deadline := time.Now().Add(10 * time.Second)
	for request.RequestID == "" {
		events, _ := session.Events(0)
		for _, event := range events {
			if event.Type == EventPermission {
				_ = json.Unmarshal(event.Payload, &request)
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Bash permission request")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if request.ToolName != "Bash" {
		t.Fatalf("expected only Bash permission prompt, got %+v", request)
	}
	if err := timeline.Respond(session, PermissionDecision{RequestID: request.RequestID, Behavior: "allow"}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	waitDone(t, handle.Done)

	events, _ := session.Events(0)
	var out string
	var permCount int
	var lastInit InitPayload
	for _, ev := range events {
		switch ev.Type {
		case EventPermission:
			permCount++
		case EventInit:
			_ = json.Unmarshal(ev.Payload, &lastInit)
		case EventToken:
			var tok TokenPayload
			_ = json.Unmarshal(ev.Payload, &tok)
			out += tok.Text
		}
	}
	if permCount != 1 {
		t.Fatalf("permission prompt count = %d, want 1", permCount)
	}
	if out != "auto=true modes=auto edit=edit-once exec=exec-once" {
		t.Fatalf("unexpected turn summary %q", out)
	}
	if len(lastInit.MCPServers) != 2 || lastInit.MCPServers[0].Name != "github" || lastInit.MCPServers[0].Status != "connected" ||
		lastInit.MCPServers[1].Name != "linear" || lastInit.MCPServers[1].Status != "disabled" {
		t.Fatalf("init MCPServers = %+v", lastInit.MCPServers)
	}
}

func TestAskUserQuestionAndExitPlanModeRoundTrip(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "t", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_ASK_PLAN": "1",
	}, false))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Workspace:      session.Meta().Workspace,
		Prompt:         "plan deployment",
		PermissionMode: "plan",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	waitPerm := func(seenID string) PermissionPayload {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			events, _ := session.Events(0)
			for _, ev := range events {
				if ev.Type != EventPermission {
					continue
				}
				var p PermissionPayload
				_ = json.Unmarshal(ev.Payload, &p)
				if p.RequestID != "" && p.RequestID != seenID {
					return p
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for permission request")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	askReq := waitPerm("")
	if askReq.ToolName != "AskUserQuestion" {
		t.Fatalf("askReq.ToolName = %q, want AskUserQuestion", askReq.ToolName)
	}
	if err := timeline.Respond(session, PermissionDecision{
		RequestID: askReq.RequestID,
		Behavior:  "allow",
		Answers:   map[string]string{"Target env?": "staging"},
	}); err != nil {
		t.Fatalf("Respond(ask): %v", err)
	}

	planReq := waitPerm(askReq.RequestID)
	if planReq.ToolName != "ExitPlanMode" || !strings.Contains(string(planReq.Input), `"plan":"## Step 1\nShip it"`) {
		t.Fatalf("planReq = %+v (%s)", planReq, planReq.Input)
	}
	if err := timeline.Respond(session, PermissionDecision{
		RequestID: planReq.RequestID,
		Behavior:  "allow",
		Message:   "Approved for staging",
		Mode:      "acceptEdits",
	}); err != nil {
		t.Fatalf("Respond(plan): %v", err)
	}

	waitDone(t, handle.Done)

	events, _ := session.Events(0)
	var text string
	for _, ev := range events {
		if ev.Type == EventToken {
			var tok TokenPayload
			_ = json.Unmarshal(ev.Payload, &tok)
			text += tok.Text
		}
	}
	if !strings.Contains(text, `"Target env?":"staging"`) || !strings.Contains(text, `"message":"Approved for staging"`) || !strings.Contains(text, `"modes":"plan,auto"`) {
		t.Fatalf("unexpected ask/plan round-trip output: %s", text)
	}
}

func TestRunnerLoadSessionSyncsModelAndClampsReasoningEffort(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "resume-route", Workspace: t.TempDir(), AgentSessionID: "grok-saved"})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_CONFIG_OPTIONS": "1",
	}, false))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Prompt:    "switch route on resume",
		Workspace: session.Meta().Workspace,
		Resume:    "grok-saved",
		Model:     "gpt-5.4[1m]",
		Effort:    "ultra",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)

	events, _ := session.Events(0)
	var text string
	for _, ev := range events {
		if ev.Type == EventToken {
			var tok TokenPayload
			_ = json.Unmarshal(ev.Payload, &tok)
			text += tok.Text
		}
	}
	// LoadSession started on claude-opus-4-6/low; switching to gpt-5.4 with ultra ("max")
	// updates model=gpt-5.4, reads gpt-5.4's updated effort menu (low..xhigh), and clamps max -> xhigh.
	if !strings.Contains(text, "config_calls:model=gpt-5.4,reasoning_effort=xhigh") {
		t.Fatalf("unexpected config sync calls: %q", text)
	}
}

func TestRunnerLoadSessionResetsEmptyModelAndEffortToRouteDefaults(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "resume-reset-default", Workspace: t.TempDir(), AgentSessionID: "grok-saved"})
	if err != nil {
		t.Fatal(err)
	}
	basePrepare := helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_CONFIG_OPTIONS": "1",
	}, false)
	runner := newTestRunner(t, func(ctx context.Context, spec LaunchSpec) (*exec.Cmd, func(), error) {
		if spec.routeDefaults != nil {
			*spec.routeDefaults = acpRouteDefaults{
				model:  "gpt-5.4",
				effort: "high",
			}
		}
		return basePrepare(ctx, spec)
	})
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Prompt:    "reset to provider defaults on resume",
		Workspace: session.Meta().Workspace,
		Resume:    "grok-saved",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)

	events, _ := session.Events(0)
	var (
		text      string
		initModel string
	)
	for _, ev := range events {
		switch ev.Type {
		case EventToken:
			var tok TokenPayload
			_ = json.Unmarshal(ev.Payload, &tok)
			text += tok.Text
		case EventInit:
			var init InitPayload
			_ = json.Unmarshal(ev.Payload, &init)
			initModel = init.Model
		}
	}
	if initModel != "gpt-5.4" {
		t.Fatalf("EventInit.Model = %q, want %q", initModel, "gpt-5.4")
	}
	if !strings.Contains(text, "config_calls:model=gpt-5.4,reasoning_effort=high") {
		t.Fatalf("unexpected config sync calls: %q", text)
	}
}

func TestResolveManagedDefaultEffort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cachePath, err := modelsdev.CachePath()
	if err != nil {
		t.Fatal(err)
	}
	catalogBytes, err := os.ReadFile(filepath.Join("..", "modelsdev", "modelsdev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, catalogBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	p := provider.Provider{
		EffortLevel: "ultra",
		Model:       "gpt-5.4",
	}
	if got := resolveManagedDefaultEffort(p, "gpt-5.4", nil); got != "xhigh" {
		t.Fatalf("resolveManagedDefaultEffort(ultra on gpt-5.4) = %q, want xhigh", got)
	}
	// Explicit provider EffortLevel must NOT leak onto a model models.dev marks
	// as non-reasoning (even when runtime details are absent).
	if got := resolveManagedDefaultEffort(p, "gpt-4o", nil); got != "" {
		t.Fatalf("resolveManagedDefaultEffort(ultra on gpt-4o) = %q, want empty", got)
	}
	if got := clampManagedRequestEffort(p, "gpt-5.4", "ultra", nil); got != "xhigh" {
		t.Fatalf("clampManagedRequestEffort(ultra on gpt-5.4) = %q, want xhigh", got)
	}
	if got := clampManagedRequestEffort(p, "gpt-4o", "high", nil); got != "" {
		t.Fatalf("clampManagedRequestEffort(high on gpt-4o) = %q, want empty", got)
	}
	p.EffortLevel = ""
	if got := resolveManagedDefaultEffort(p, "claude-opus-4-6-thinking", nil); got != "medium" {
		t.Fatalf("resolveManagedDefaultEffort(claude-opus-4-6-thinking) = %q, want medium", got)
	}
	if got := resolveManagedDefaultEffort(p, "gpt-4o", nil); got != "" {
		t.Fatalf("resolveManagedDefaultEffort(gpt-4o) = %q, want empty", got)
	}
}

func TestRunnerStreamsGrokSubagentLifecycleAndExtensionUsage(t *testing.T) {
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "Subagents", Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_SUBAGENTS": "1",
	}, false))
	timeline := NewTimeline()
	handle, err := timeline.Start(runner, session, LaunchSpec{
		Workspace:      session.Meta().Workspace,
		Prompt:         "run subagent",
		PermissionMode: "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitDone(t, handle.Done)

	events, err := session.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var toolUses []ToolUsePayload
	var completedTasks []TaskPayload
	for _, ev := range events {
		switch ev.Type {
		case EventToolUse:
			var u ToolUsePayload
			_ = json.Unmarshal(ev.Payload, &u)
			toolUses = append(toolUses, u)
		case EventTask:
			var task TaskPayload
			_ = json.Unmarshal(ev.Payload, &task)
			if task.Status == "completed" {
				completedTasks = append(completedTasks, task)
			}
		}
	}
	if len(toolUses) == 0 {
		t.Fatal("expected tool_use events")
	}
	for _, u := range toolUses {
		if u.Name != "Task" {
			t.Fatalf("tool_use.Name = %q, want Task (%+v)", u.Name, u)
		}
	}
	if len(completedTasks) != 1 {
		t.Fatalf("completed tasks = %+v, want 1", completedTasks)
	}
	got := completedTasks[0]
	if got.ID != "call_sub_1" || got.Agent != "general-purpose" || got.Summary != "Sunny tomorrow" {
		t.Fatalf("completed task = %+v", got)
	}
	if got.Usage == nil || got.Usage.Tokens != 900 || got.Usage.ToolUses != 4 || got.Usage.DurationMs != 1500 {
		t.Fatalf("completed task usage = %+v", got.Usage)
	}
}

func TestComputerUseMCPServerInjection(t *testing.T) {
	ws := t.TempDir()
	storeRoot := t.TempDir()

	// Disabled by default: no injected MCP servers.
	disabledSrv, err := New(Config{
		Workspace:  ws,
		StoreRoot:  storeRoot,
		SelfBinary: "/opt/bin/gbx",
	})
	if err != nil {
		t.Fatalf("New(disabled): %v", err)
	}
	t.Cleanup(func() { _ = disabledSrv.Close(context.Background()) })
	if got := disabledSrv.sessionMCPServers(); len(got) != 0 {
		t.Fatalf("expected no injected MCP servers when ComputerUse=false, got %+v", got)
	}

	// Enabled with allow-app: injects gbx mcp-server --computer-use-only --lock-workspaces.
	srv, err := New(Config{
		Workspace:   ws,
		StoreRoot:   t.TempDir(),
		SelfBinary:  "/opt/bin/gbx",
		ComputerUse: true,
		AllowedApps: []string{"Calculator", "  ", "Safari"},
	})
	if err != nil {
		t.Fatalf("New(enabled): %v", err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })

	injected := srv.sessionMCPServers()
	if len(injected) != 1 || injected[0].Stdio == nil {
		t.Fatalf("sessionMCPServers = %+v, want 1 stdio server", injected)
	}
	stdio := injected[0].Stdio
	wantArgs := []string{"mcp-server", "--computer-use-only", "--lock-workspaces", "--allow-app", "Calculator", "--allow-app", "Safari"}
	if stdio.Name != "gbx-computer-use" || stdio.Command != "/opt/bin/gbx" || strings.Join(stdio.Args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("unexpected stdio MCP server spec: %+v", stdio)
	}

	bgSrv, err := New(Config{
		Workspace:                 ws,
		StoreRoot:                 t.TempDir(),
		SelfBinary:                "/opt/bin/gbx",
		ComputerUse:               true,
		ComputerUseBackgroundOnly: true,
		AllowedApps:               []string{"Calculator"},
	})
	if err != nil {
		t.Fatalf("New(background_only): %v", err)
	}
	t.Cleanup(func() { _ = bgSrv.Close(context.Background()) })
	bgInjected := bgSrv.sessionMCPServers()
	wantBGArgs := []string{"mcp-server", "--computer-use-only", "--lock-workspaces", "--background-only", "--allow-app", "Calculator"}
	if len(bgInjected) != 1 || bgInjected[0].Stdio == nil || strings.Join(bgInjected[0].Stdio.Args, "\x00") != strings.Join(wantBGArgs, "\x00") {
		t.Fatalf("unexpected background-only stdio MCP server spec: %+v", bgInjected)
	}

	// Verify ACP wire round-trip on both NewSession and LoadSession, plus nested _x.ai/mcp/list parsing.
	store := newTestStore(t)
	session, err := store.Create(Meta{Title: "cua", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	runner := newTestRunner(t, helperPrepareEnv(t, map[string]string{
		"GBX_WEBUI_HELPER_ECHO_MCP": "1",
		"GBX_WEBUI_HELPER_MCP":      "nested",
	}, false))
	timeline := NewTimeline()

	checkRoundTrip := func(resume string) {
		t.Helper()
		handle, err := timeline.Start(runner, session, LaunchSpec{
			Workspace:  ws,
			Resume:     resume,
			Prompt:     "click 7",
			MCPServers: injected,
		})
		if err != nil {
			t.Fatalf("Start(resume=%q): %v", resume, err)
		}
		waitDone(t, handle.Done)

		events, err := session.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		var lastToken string
		var lastInit InitPayload
		for _, ev := range events {
			switch ev.Type {
			case EventInit:
				_ = json.Unmarshal(ev.Payload, &lastInit)
			case EventToken:
				var tok TokenPayload
				_ = json.Unmarshal(ev.Payload, &tok)
				lastToken = tok.Text
			}
		}
		var wireServers []acp.McpServer
		if err := json.Unmarshal([]byte(lastToken), &wireServers); err != nil {
			t.Fatalf("unmarshal echoed MCP servers (%q): %v", lastToken, err)
		}
		if len(wireServers) != 1 || wireServers[0].Stdio == nil || wireServers[0].Stdio.Name != "gbx-computer-use" ||
			strings.Join(wireServers[0].Stdio.Args, "\x00") != strings.Join(wantArgs, "\x00") {
			t.Fatalf("ACP (resume=%q) delivered MCPServers = %+v", resume, wireServers)
		}
		if len(lastInit.MCPServers) != 1 || lastInit.MCPServers[0].Name != "gbx-computer-use" || lastInit.MCPServers[0].Status != "ready" {
			t.Fatalf("nested _x.ai/mcp/list parsed as %+v, want gbx-computer-use=ready", lastInit.MCPServers)
		}
	}

	checkRoundTrip("")
	checkRoundTrip("grok-1")
}

func TestApplyComputerUseEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "GBX_NO_COMPUTER_USE=0"}
	kept := applyComputerUseEnv(base, false)
	if strings.Join(kept, "\n") != strings.Join(base, "\n") {
		t.Fatalf("expected env unchanged when disable=false, got %v", kept)
	}
	disabled := applyComputerUseEnv(base, true)
	found := 0
	for _, entry := range disabled {
		if strings.HasPrefix(entry, "GBX_NO_COMPUTER_USE=") {
			found++
			if entry != "GBX_NO_COMPUTER_USE=1" {
				t.Fatalf("expected GBX_NO_COMPUTER_USE=1, got %q", entry)
			}
		}
	}
	if found != 1 {
		t.Fatalf("expected exactly 1 GBX_NO_COMPUTER_USE entry, got %d (%v)", found, disabled)
	}
}
