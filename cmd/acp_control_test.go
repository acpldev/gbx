package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/acpldev/gbx/internal/providersession"
)

func overrideACPTestDirs(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	runDir := filepath.Join(base, "run", "acp")
	logDir := filepath.Join(base, "logs", "acp")
	origRun := acpRunDirFunc
	origLog := acpLogDirFunc
	acpRunDirFunc = func() (string, error) { return runDir, nil }
	acpLogDirFunc = func() (string, error) { return logDir, nil }
	t.Cleanup(func() {
		acpRunDirFunc = origRun
		acpLogDirFunc = origLog
	})
	return runDir, logDir
}

func TestValidateACPInstanceID(t *testing.T) {
	for _, valid := range []string{"", "goland", "zed-1", "ide_work.2", "A1"} {
		if _, err := validateACPInstanceID(valid); err != nil {
			t.Fatalf("expected valid ID %q, got err: %v", valid, err)
		}
	}
	for _, bad := range []string{"../evil", "a/b", "has space", "-dash", "a..b", strings.Repeat("x", 65)} {
		if _, err := validateACPInstanceID(bad); err == nil {
			t.Fatalf("expected invalid ID %q to be rejected", bad)
		}
	}
}

func TestACPLoggerRotationAndWorkerStderrTee(t *testing.T) {
	_, logDir := overrideACPTestDirs(t)
	logPath := filepath.Join(logDir, "demo.log")
	logger, err := openACPLogger(logPath)
	if err != nil {
		t.Fatalf("openACPLogger: %v", err)
	}
	logger.maxBytes = 240 // tiny cap to force rotation cleanly

	var passthrough bytes.Buffer
	tee := newACPWorkerStderrTee(&passthrough, logger)
	_, _ = tee.Write([]byte("worker boot line 1\nworker boot line 2\n"))
	for i := 0; i < 6; i++ {
		logger.Infof("event number %d with some payload text to trigger rotation", i)
	}
	logger.Close()

	if !strings.Contains(passthrough.String(), "worker boot line 1") {
		t.Fatalf("expected passthrough stderr, got %q", passthrough.String())
	}
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup log %s.1: %v", logPath, err)
	}
	curBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active log: %v", err)
	}
	if !strings.Contains(string(curBytes), "[INFO]") {
		t.Fatalf("expected [INFO] entries in active log, got:\n%s", string(curBytes))
	}
}

type fakeScriptedACPWorker struct {
	worker    *acpWorker
	inR       *io.PipeReader
	outW      *io.PipeWriter
	mu        sync.Mutex
	seen      []acpJSONRPCMessage
	stopped   bool
	holdReply chan struct{} // optional gate to hold session/prompt replies
}

func startFakeScriptedACPWorker(t *testing.T, pid int, providerName string, modelOpt string, holdPrompt bool) *fakeScriptedACPWorker {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	fw := &fakeScriptedACPWorker{
		inR:  inR,
		outW: outW,
	}
	if holdPrompt {
		fw.holdReply = make(chan struct{})
	}
	fw.worker = newACPWorker(inW, outR, pid, providerName, true, false, func(_ time.Duration) error {
		fw.mu.Lock()
		fw.stopped = true
		fw.mu.Unlock()
		_ = inW.Close()
		_ = outW.Close()
		return nil
	})

	go func() {
		defer outW.Close()
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		writeMsg := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = outW.Write(append(b, '\n'))
		}
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var msg acpJSONRPCMessage
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			fw.mu.Lock()
			fw.seen = append(fw.seen, msg)
			fw.mu.Unlock()

			switch msg.Method {
			case "initialize":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"protocolVersion": 1,
						"authMethods":     []map[string]any{{"id": "xai.api_key"}},
					},
				})
			case "authenticate":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{},
				})
			case "session/new":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"sessionId": "sess-1",
						"configOptions": []map[string]any{
							{"id": "model", "currentValue": modelOpt, "options": []map[string]any{{"value": modelOpt}}},
						},
					},
				})
			case "session/load":
				sid := acpExtractStringField(msg.Params, "sessionId")
				// Emit a history replay notification before responding; warmup MUST drop it!
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sid,
						"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "text": "DUPLICATE_HISTORY_SHOULD_NOT_LEAK"},
					},
				})
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"sessionId": sid,
						"configOptions": []map[string]any{
							{"id": "model", "currentValue": modelOpt, "options": []map[string]any{{"value": modelOpt}}},
						},
					},
				})
			case "session/set_mode":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{},
				})
			case "session/prompt":
				if fw.holdReply != nil {
					<-fw.holdReply
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"stopReason": "end_turn",
						"servedBy":   providerName,
					},
				})
			}
		}
	}()
	return fw
}

func TestACPProxySeamlessHotSwapControlAndLogs(t *testing.T) {
	_, logDir := overrideACPTestDirs(t)
	logPath := filepath.Join(logDir, "goland.log")
	logger, err := openACPLogger(logPath)
	if err != nil {
		t.Fatalf("openACPLogger: %v", err)
	}
	defer logger.Close()

	w1 := startFakeScriptedACPWorker(t, 1001, "old-provider", "model-v1", false)
	var w2 *fakeScriptedACPWorker

	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()

	proxy := newACPProxyWithWorker(clientInR, clientOutW, w1.worker, acpModeDefault)
	proxy.logger = logger

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proxyDone := make(chan error, 1)
	go func() {
		proxyDone <- proxy.run(runCtx)
	}()

	ctrl, err := startACPControlServer("goland", "/proj/demo", logPath, acpControlHandlers{
		status: func() acpInstanceStatus {
			st := proxy.statusSnapshot()
			st.LogFile = logPath
			return st
		},
		reload: func(opCtx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error) {
			nextProv := req.Provider
			if nextProv == "" {
				nextProv = "new-provider"
			}
			logger.Infof("control %s requested provider=%s", action, nextProv)
			return proxy.swapWorker(opCtx, action, req.Force, func(_ context.Context) (*acpWorker, string, error) {
				w2 = startFakeScriptedACPWorker(t, 2002, nextProv, "model-v2", false)
				nextMode := req.Mode
				if nextMode != "" {
					if m, ok := normalizeACPMode(nextMode); ok {
						nextMode = m
					}
				}
				return w2.worker, nextMode, nil
			})
		},
		exit: func(_ context.Context, _ bool, _ time.Duration) (acpReloadResponse, error) {
			go cancel()
			return acpReloadResponse{Action: "restart", Exiting: true}, nil
		},
	}, logger)
	if err != nil {
		t.Fatalf("startACPControlServer: %v", err)
	}
	defer ctrl.Close()

	// Unauthorized request must fail with 401.
	resp401, err := http.Get(ctrl.record.ControlURL + "/health")
	if err != nil {
		t.Fatalf("GET /health unauthenticated: %v", err)
	}
	resp401.Body.Close()
	if resp401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", resp401.StatusCode)
	}

	clientFrames := make(chan acpJSONRPCMessage, 32)
	go func() {
		r := bufio.NewReader(clientOutR)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				var msg acpJSONRPCMessage
				if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil {
					clientFrames <- msg
				}
			}
			if rerr != nil {
				close(clientFrames)
				return
			}
		}
	}()
	sendClient := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = clientInW.Write(append(b, '\n'))
	}
	readClient := func() acpJSONRPCMessage {
		select {
		case msg, ok := <-clientFrames:
			if !ok {
				t.Fatal("client stdout closed unexpectedly")
			}
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for client frame")
			return acpJSONRPCMessage{}
		}
	}

	// 1. IDE initializes and opens a session with custom cwd + JetBrains MCP server, then switches to Plan mode.
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1, "clientInfo": map[string]any{"name": "GoLand"}}})
	initResp := readClient()
	if initResp.idKey() != "1" {
		t.Fatalf("unexpected initResp: %+v", initResp)
	}

	sendClient(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/new",
		"params": map[string]any{
			"cwd":        "/proj/demo",
			"mcpServers": []map[string]any{{"name": "jetbrains_air_ide"}},
		},
	})
	openResp := readClient()
	if openResp.idKey() != "2" || !strings.Contains(string(openResp.Result), `"sess-1"`) {
		t.Fatalf("unexpected session/new response: %+v", openResp)
	}

	sendClient(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/set_mode",
		"params":  map[string]any{"sessionId": "sess-1", "modeId": "plan"},
	})
	modeResp := readClient()
	if modeResp.idKey() != "3" {
		t.Fatalf("unexpected set_mode response: %+v", modeResp)
	}

	// 2. `gbx acp ls --json` lists `goland` with Worker 1 metadata.
	lsCmd := newACPCommand()
	var lsOut bytes.Buffer
	lsCmd.SetOut(&lsOut)
	lsCmd.SetArgs([]string{"ls", "--json"})
	if err := lsCmd.Execute(); err != nil {
		t.Fatalf("gbx acp ls --json failed: %v", err)
	}
	var listed []acpInstanceStatus
	if err := json.Unmarshal(lsOut.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].ID != "goland" || listed[0].WorkerPID != 1001 || listed[0].Sessions != 1 {
		t.Fatalf("unexpected acp ls output: err=%v items=%+v raw=%s", err, listed, lsOut.String())
	}

	// 3. Run `gbx acp reload goland -p new-provider` from CLI!
	reloadCmd := newACPCommand()
	var reloadOut bytes.Buffer
	reloadCmd.SetOut(&reloadOut)
	reloadCmd.SetArgs([]string{"reload", "goland", "-p", "new-provider"})
	if err := reloadCmd.Execute(); err != nil {
		t.Fatalf("gbx acp reload failed: %v (out=%s)", err, reloadOut.String())
	}
	if !strings.Contains(reloadOut.String(), "new-provider") || !strings.Contains(reloadOut.String(), "2002") {
		t.Fatalf("unexpected reload CLI output: %s", reloadOut.String())
	}

	// 4. Verify IDE receives updated config_option_update (model-v2) and NO duplicate history chunk!
	notif := readClient()
	if notif.Method != "session/update" || !strings.Contains(string(notif.Params), "config_option_update") || !strings.Contains(string(notif.Params), "model-v2") {
		t.Fatalf("expected config_option_update with model-v2 after reload, got: %+v (%s)", notif, string(notif.Params))
	}
	if strings.Contains(string(notif.Params), "DUPLICATE_HISTORY_SHOULD_NOT_LEAK") {
		t.Fatalf("warmup history replay leaked to IDE!")
	}

	// 5. Verify Worker 1 was stopped and Worker 2 received initialize + authenticate + session/load(with mcpServers!) + set_mode(plan).
	w1.mu.Lock()
	w1Stopped := w1.stopped
	w1.mu.Unlock()
	if !w1Stopped {
		t.Fatal("expected old worker 1 to be stopped after reload")
	}

	w2.mu.Lock()
	var methods []string
	var sawMCPInLoad bool
	for _, m := range w2.seen {
		methods = append(methods, m.Method)
		if m.Method == "session/load" && strings.Contains(string(m.Params), "jetbrains_air_ide") {
			sawMCPInLoad = true
		}
	}
	w2.mu.Unlock()
	wantOrder := []string{"initialize", "authenticate", "session/load", "session/set_mode"}
	if strings.Join(methods, ",") != strings.Join(wantOrder, ",") || !sawMCPInLoad {
		t.Fatalf("unexpected Worker 2 warmup sequence: methods=%v sawMCPInLoad=%v", methods, sawMCPInLoad)
	}

	// 6. Send a new prompt over the SAME uninterrupted IDE pipe -> served by Worker 2 ("new-provider")!
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "session/prompt", "params": map[string]any{"sessionId": "sess-1", "prompt": "hi"}})
	promptResp := readClient()
	if promptResp.idKey() != "4" || !strings.Contains(string(promptResp.Result), `"new-provider"`) {
		t.Fatalf("expected prompt served by new-provider on Worker 2, got: %+v (%s)", promptResp, string(promptResp.Result))
	}

	// 7. `gbx acp logs goland -n 50` shows structured diagnostic logs.
	logsCmd := newACPCommand()
	var logsOut bytes.Buffer
	logsCmd.SetOut(&logsOut)
	logsCmd.SetArgs([]string{"logs", "goland", "-n", "50"})
	if err := logsCmd.Execute(); err != nil {
		t.Fatalf("gbx acp logs failed: %v", err)
	}
	for _, wantSub := range []string{"client initialize received", "session ready session=sess-1", "control reload requested", "prompt finished session=sess-1"} {
		if !strings.Contains(logsOut.String(), wantSub) {
			t.Fatalf("expected %q in gbx acp logs output:\n%s", wantSub, logsOut.String())
		}
	}

	_ = clientInW.Close()
	select {
	case <-proxyDone:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after client EOF")
	}
}

func TestACPReloadBusyConflictAndForceAbort(t *testing.T) {
	overrideACPTestDirs(t)

	w1 := startFakeScriptedACPWorker(t, 3001, "busy-provider", "m1", true)
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()

	proxy := newACPProxyWithWorker(clientInR, clientOutW, w1.worker, acpModeDefault)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = proxy.run(runCtx) }()

	ctrl, err := startACPControlServer("busy", "/tmp", "", acpControlHandlers{
		status: proxy.statusSnapshot,
		reload: func(opCtx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error) {
			return proxy.swapWorker(opCtx, action, req.Force, func(_ context.Context) (*acpWorker, string, error) {
				w2 := startFakeScriptedACPWorker(t, 3002, "fresh-provider", "m2", false)
				return w2.worker, "", nil
			})
		},
		exit: func(_ context.Context, _ bool, _ time.Duration) (acpReloadResponse, error) {
			go cancel()
			return acpReloadResponse{Action: "restart", Exiting: true}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("startACPControlServer: %v", err)
	}
	defer ctrl.Close()

	// Send an in-flight prompt that Worker 1 holds open.
	_, _ = clientInW.Write([]byte(`{"jsonrpc":"2.0","id":99,"method":"session/prompt","params":{"sessionId":"s1"}}` + "\n"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if proxy.statusSnapshot().InFlightPrompts == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if proxy.statusSnapshot().InFlightPrompts != 1 {
		t.Fatal("expected 1 in-flight prompt")
	}

	// Non-forced reload times out with conflict error.
	if _, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{TimeoutMS: 120}, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("expected in-progress conflict on non-forced reload, got: %v", err)
	}

	// Forced reload succeeds and sends an error response for aborted id=99 so client unblocks.
	readDone := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(clientOutR).ReadString('\n')
		readDone <- line
	}()
	resp, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{Force: true}, 5*time.Second)
	if err != nil || resp.WorkerPID != 3002 {
		t.Fatalf("expected forced reload to succeed on worker 3002, got resp=%+v err=%v", resp, err)
	}
	close(w1.holdReply)

	select {
	case abortedLine := <-readDone:
		if !strings.Contains(abortedLine, `"id":99`) || !strings.Contains(abortedLine, `"error"`) {
			t.Fatalf("expected JSON-RPC error response for aborted id=99, got: %s", abortedLine)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for aborted request error response")
	}

	_ = clientInW.Close()
}

func TestACPDuplicateIDDisambiguationStalePruningAndRestartExit(t *testing.T) {
	runDir, _ := overrideACPTestDirs(t)

	// Write a stale dead record that must be auto-pruned.
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeACPInstanceRecord(filepath.Join(runDir, "dead.json"), acpInstanceRecord{
		ID: "dead", PID: 999999, ControlURL: "http://127.0.0.1:1", Token: "dead",
	}); err != nil {
		t.Fatal(err)
	}

	noopStatus := func() acpInstanceStatus { return acpInstanceStatus{Provider: "default", Mode: acpModeDefault} }
	exited2 := make(chan struct{}, 1)

	ctrl1, err := startACPControlServer("goland", "/proj/1", "", acpControlHandlers{
		status: noopStatus,
	}, nil)
	if err != nil {
		t.Fatalf("start ctrl1: %v", err)
	}
	defer ctrl1.Close()

	ctrl2, err := startACPControlServer("goland", "/proj/2", "", acpControlHandlers{
		status: noopStatus,
		exit: func(_ context.Context, _ bool, _ time.Duration) (acpReloadResponse, error) {
			select {
			case exited2 <- struct{}{}:
			default:
			}
			return acpReloadResponse{Action: "restart", Exiting: true}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("start ctrl2: %v", err)
	}
	defer ctrl2.Close()

	if ctrl1.record.ID != "goland" || ctrl2.record.ID != "goland-2" || ctrl2.record.BaseID != "goland" {
		t.Fatalf("unexpected disambiguated IDs: ctrl1=%+v ctrl2=%+v", ctrl1.record, ctrl2.record)
	}

	live, err := listLiveACPInstances(context.Background())
	if err != nil || len(live) != 2 {
		t.Fatalf("expected 2 live instances after pruning dead.json, got len=%d err=%v", len(live), err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "dead.json")); !os.IsNotExist(err) {
		t.Fatal("expected dead.json to be pruned automatically")
	}

	// `gbx acp restart goland-2 --exit` triggers exit handler on goland-2 only.
	exitCmd := newACPCommand()
	var out bytes.Buffer
	exitCmd.SetOut(&out)
	exitCmd.SetArgs([]string{"restart", "goland-2", "--exit"})
	if err := exitCmd.Execute(); err != nil {
		t.Fatalf("restart --exit failed: %v", err)
	}
	select {
	case <-exited2:
	case <-time.After(2 * time.Second):
		t.Fatal("expected goland-2 exit handler to fire")
	}
}

type fakeACPProviderSwitcher struct {
	mu       sync.Mutex
	requests []groklaunch.SwitchProviderRequest
	err      error
}

func (f *fakeACPProviderSwitcher) SwitchProvider(_ context.Context, req groklaunch.SwitchProviderRequest) (*groklaunch.SwitchProviderResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defModel := req.Model
	if defModel == "" {
		defModel = "model-" + req.Provider
	}
	return &groklaunch.SwitchProviderResponse{
		Provider: groklaunch.UsageProviderInfo{
			Name:         req.Provider,
			DefaultModel: defModel,
		},
		DefaultModel: defModel,
		Effort:       req.Effort,
		Models:       []string{defModel},
		Persisted:    req.Persist,
	}, nil
}

type fakeNativeACPWorkerOptions struct {
	pid                   int
	providerName          string
	managed               bool
	modelOpt              string
	nativeModes           bool
	supportsInPlaceReload bool
	emitConfigOnReload    bool
	control               acpProviderSwitcher
}

func startFakeConfigurableACPWorker(t *testing.T, opts fakeNativeACPWorkerOptions) *fakeScriptedACPWorker {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	fw := &fakeScriptedACPWorker{
		inR:  inR,
		outW: outW,
	}
	fw.worker = newACPWorker(inW, outR, opts.pid, opts.providerName, opts.managed, false, func(_ time.Duration) error {
		fw.mu.Lock()
		fw.stopped = true
		fw.mu.Unlock()
		_ = inW.Close()
		_ = outW.Close()
		return nil
	})
	if opts.control != nil {
		fw.worker.control = opts.control
	}

	go func() {
		defer outW.Close()
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		curProvider := opts.providerName
		curModel := opts.modelOpt
		writeMsg := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = outW.Write(append(b, '\n'))
		}
		buildConfigOpts := func() []map[string]any {
			return []map[string]any{
				{"id": "provider", "name": "Provider", "type": "select", "currentValue": curProvider},
				{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": curModel},
			}
		}
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var msg acpJSONRPCMessage
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			fw.mu.Lock()
			fw.seen = append(fw.seen, msg)
			fw.mu.Unlock()

			switch msg.Method {
			case "initialize":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"protocolVersion": 1,
						"authMethods":     []map[string]any{{"id": "xai.api_key"}},
					},
				})
			case "authenticate":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{},
				})
			case "session/new":
				res := map[string]any{
					"sessionId":     "sess-1",
					"configOptions": buildConfigOpts(),
				}
				if opts.nativeModes {
					res["modes"] = nativeFourModesPayload(acpModeDefault)
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  res,
				})
			case "session/load":
				sid := acpExtractStringField(msg.Params, "sessionId")
				res := map[string]any{
					"sessionId":     sid,
					"configOptions": buildConfigOpts(),
				}
				if opts.nativeModes {
					res["modes"] = nativeFourModesPayload(acpModeDefault)
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  res,
				})
			case "session/set_mode":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{},
				})
			case "session/set_config_option":
				cfgID := acpExtractStringField(msg.Params, "configId")
				cfgVal := acpExtractConfigOptionValue(msg.Params)
				if cfgID == "provider" {
					if cfgVal == "missing-prov" {
						writeMsg(map[string]any{
							"jsonrpc": "2.0",
							"id":      json.RawMessage(msg.ID),
							"error":   map[string]any{"code": -32602, "message": "provider not found"},
						})
						continue
					}
					curProvider = cfgVal
					curModel = "model-" + cfgVal
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"configOptions": buildConfigOpts(),
					},
				})
			case acpExtReloadProviderModels:
				if !opts.supportsInPlaceReload {
					writeMsg(map[string]any{
						"jsonrpc": "2.0",
						"id":      json.RawMessage(msg.ID),
						"error":   map[string]any{"code": acpRPCMethodNotFound, "message": "method not found"},
					})
					continue
				}
				if m := acpExtractStringField(msg.Params, "model"); m != "" {
					curModel = m
				} else if dm := acpExtractStringField(msg.Params, "default_model"); dm != "" {
					curModel = dm
				}
				if opts.emitConfigOnReload {
					sid := acpExtractStringField(msg.Params, "session_id")
					if sid == "" {
						sid = "sess-1"
					}
					writeMsg(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "config_option_update",
								"configOptions": []map[string]any{
									{"id": "model", "currentValue": curModel},
								},
							},
						},
					})
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{"ok": true, "default_model": curModel},
				})
			case acpExtReloadMCP:
				if !opts.supportsInPlaceReload {
					writeMsg(map[string]any{
						"jsonrpc": "2.0",
						"id":      json.RawMessage(msg.ID),
						"error":   map[string]any{"code": acpRPCMethodNotFound, "message": "method not found"},
					})
					continue
				}
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{"ok": true, "servers": []string{"gbx-computer-use"}},
				})
			case "session/prompt":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result": map[string]any{
						"stopReason": "end_turn",
						"model":      curModel,
						"pid":        opts.pid,
					},
				})
			}
		}
	}()
	return fw
}

func TestACPInPlaceZeroRestartReloadViaControlGateway(t *testing.T) {
	_, logDir := overrideACPTestDirs(t)
	logPath := filepath.Join(logDir, "in-place.log")
	logger, err := openACPLogger(logPath)
	if err != nil {
		t.Fatalf("openACPLogger: %v", err)
	}
	defer logger.Close()

	// Spin up two isolated fake upstreams and a real ControlGateway so SwitchProvider
	// genuinely hot-swaps upstream runtimes behind the same loopback URL.
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-a","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstreamA.Close()

	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-b","object":"model"},{"id":"model-b-fast","object":"model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstreamB.Close()

	provA := provider.Provider{
		Name:     "prov-a",
		Type:     "openai",
		Endpoint: upstreamA.URL + "/v1",
		APIKey:   "fake-key-a",
		Model:    "model-a",
	}
	provB := provider.Provider{
		Name:     "prov-b",
		Type:     "openai",
		Endpoint: upstreamB.URL + "/v1",
		APIKey:   "fake-key-b",
		Model:    "model-b,model-b-fast",
	}
	cfg := &provider.Config{
		ActiveProvider: "prov-a",
		Providers: map[string]provider.Provider{
			"prov-a": provA,
			"prov-b": provB,
		},
	}

	sessA, err := providersession.Prepare(t.Context(), provA)
	if err != nil {
		t.Fatalf("prepare provA: %v", err)
	}
	gw, err := groklaunch.StartControlGateway(provA, sessA, "model-a", groklaunch.ControlOptions{
		LoadConfig:     func() (*provider.Config, error) { return cfg, nil },
		PrepareSession: providersession.Prepare,
	})
	if err != nil {
		sessA.Close()
		t.Fatalf("StartControlGateway: %v", err)
	}
	defer gw.Close()

	w1 := startFakeConfigurableACPWorker(t, fakeNativeACPWorkerOptions{
		pid:                   5001,
		providerName:          "prov-a",
		managed:               true,
		modelOpt:              "model-a",
		nativeModes:           true,
		supportsInPlaceReload: true,
		emitConfigOnReload:    true,
		control:               gw,
	})

	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()

	proxy := newACPProxyWithWorker(clientInR, clientOutW, w1.worker, acpModeDefault)
	proxy.logger = logger

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxyDone := make(chan error, 1)
	go func() {
		proxyDone <- proxy.run(runCtx)
	}()

	var spawnCalls atomic.Int32
	ctrl, err := startACPControlServer("goland", "/proj/demo", logPath, acpControlHandlers{
		status: proxy.statusSnapshot,
		reload: func(opCtx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error) {
			targetProv := strings.TrimSpace(req.Provider)
			if targetProv == "" {
				targetProv = "prov-a"
			}
			var inPlace *acpInPlaceReloadParams
			if action == "reload" && !req.Force && !provider.IsDefaultProvider(targetProv) {
				inPlace = &acpInPlaceReloadParams{
					provider: targetProv,
					model:    strings.TrimSpace(req.Model),
					effort:   normalizeACPEffort(req.Effort),
				}
			}
			return proxy.reloadOrSwap(opCtx, action, req, inPlace, func(_ context.Context) (*acpWorker, string, error) {
				spawnCalls.Add(1)
				w2 := startFakeConfigurableACPWorker(t, fakeNativeACPWorkerOptions{
					pid: 5999, providerName: targetProv, managed: true, modelOpt: "rebuilt",
				})
				return w2.worker, acpModeDefault, nil
			})
		},
	}, logger)
	if err != nil {
		t.Fatalf("startACPControlServer: %v", err)
	}
	defer ctrl.Close()

	clientFrames := make(chan acpJSONRPCMessage, 32)
	go func() {
		r := bufio.NewReader(clientOutR)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				var msg acpJSONRPCMessage
				if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil {
					clientFrames <- msg
				}
			}
			if rerr != nil {
				close(clientFrames)
				return
			}
		}
	}()
	sendClient := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = clientInW.Write(append(b, '\n'))
	}
	readClient := func() acpJSONRPCMessage {
		select {
		case msg, ok := <-clientFrames:
			if !ok {
				t.Fatal("client stdout closed unexpectedly")
			}
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for client frame")
			return acpJSONRPCMessage{}
		}
	}

	// Open session on Worker 1.
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	_ = readClient()
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": "/proj/demo"}})
	_ = readClient()

	// Perform zero-restart reload via control API (switch prov-a -> prov-b, model-b-fast, effort high).
	resp, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{
		Provider: "prov-b",
		Model:    "model-b-fast",
		Effort:   "high",
	}, 5*time.Second)
	if err != nil {
		t.Fatalf("in-place reload failed: %v", err)
	}
	if !resp.InPlace {
		t.Fatalf("expected resp.InPlace=true, got %+v", resp)
	}
	if resp.PreviousWorkerPID != 5001 || resp.WorkerPID != 5001 {
		t.Fatalf("expected unchanged worker PID 5001, got %+v", resp)
	}
	if resp.PreviousProvider != "prov-a" || resp.Provider != "prov-b" {
		t.Fatalf("expected prov-a->prov-b, got %+v", resp)
	}
	if spawnCalls.Load() != 0 {
		t.Fatalf("expected 0 worker respawns during in-place reload, got %d", spawnCalls.Load())
	}

	// Verify ControlGateway actually hot-swapped active provider in-process (unpersisted).
	activeProv, activeModel, unpersisted := gw.ActiveState()
	if activeProv != "prov-b" || activeModel != "model-b-fast" || !unpersisted {
		t.Fatalf("ControlGateway.ActiveState() = (%q, %q, %v), want (prov-b, model-b-fast, true)", activeProv, activeModel, unpersisted)
	}

	// Verify /v1/models on the SAME ControlGateway endpoint now serves prov-b models.
	modelsReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, gw.Endpoint()+"/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	modelsReq.Header.Set("Authorization", "Bearer "+gw.APIKey())
	modelsHTTPResp, err := http.DefaultClient.Do(modelsReq)
	if err != nil {
		t.Fatalf("GET /v1/models after hot-switch: %v", err)
	}
	modelsBody, _ := io.ReadAll(modelsHTTPResp.Body)
	modelsHTTPResp.Body.Close()
	if modelsHTTPResp.StatusCode != http.StatusOK || !strings.Contains(string(modelsBody), "model-b-fast") {
		t.Fatalf("expected /v1/models to include model-b-fast, got %d: %s", modelsHTTPResp.StatusCode, string(modelsBody))
	}

	// Verify worker 1 was NOT stopped, received reload_provider_models + reload_mcp, and did NOT replay session/load!
	w1.mu.Lock()
	w1Stopped := w1.stopped
	var sawReloadModels, sawReloadMCP, sawSessionLoad bool
	var reloadModelsParams json.RawMessage
	for _, m := range w1.seen {
		switch m.Method {
		case "_x.ai/gbx/reload_provider_models":
			sawReloadModels = true
			reloadModelsParams = m.Params
		case "_x.ai/gbx/reload_mcp":
			sawReloadMCP = true
		case "session/load", "session/resume":
			sawSessionLoad = true
		}
	}
	w1.mu.Unlock()

	if w1Stopped {
		t.Fatal("worker 1 must stay alive during in-place reload")
	}
	if !sawReloadModels || !sawReloadMCP {
		t.Fatalf("expected both %s and %s on live worker, got models=%v mcp=%v",
			acpExtReloadProviderModels, acpExtReloadMCP, sawReloadModels, sawReloadMCP)
	}
	if sawSessionLoad {
		t.Fatal("session/load must NOT be replayed during in-place reload")
	}
	if !strings.Contains(string(reloadModelsParams), `"model-b-fast"`) || !strings.Contains(string(reloadModelsParams), `"high"`) || !strings.Contains(string(reloadModelsParams), `"sess-1"`) {
		t.Fatalf("unexpected reload_provider_models params: %s", string(reloadModelsParams))
	}

	// IDE receives the config_option_update notification emitted during reload (and no internal ext reply).
	notif := readClient()
	if notif.Method != "session/update" || !strings.Contains(string(notif.Params), "model-b-fast") {
		t.Fatalf("expected config_option_update with model-b-fast, got %+v (%s)", notif, string(notif.Params))
	}

	// Subsequent prompt runs on the SAME worker PID 5001 with updated model-b-fast!
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{"sessionId": "sess-1"}})
	promptResp := readClient()
	if promptResp.idKey() != "3" || !strings.Contains(string(promptResp.Result), `"model-b-fast"`) || !strings.Contains(string(promptResp.Result), `5001`) {
		t.Fatalf("expected prompt served by live worker 5001 with model-b-fast, got %+v (%s)", promptResp, string(promptResp.Result))
	}

	// Verify `gbx acp ls --json` reflects the updated provider on the same worker PID.
	lsCmd := newACPCommand()
	var lsOut bytes.Buffer
	lsCmd.SetOut(&lsOut)
	lsCmd.SetArgs([]string{"ls", "--json"})
	if err := lsCmd.Execute(); err != nil {
		t.Fatalf("gbx acp ls --json failed: %v", err)
	}
	var listed []acpInstanceStatus
	if err := json.Unmarshal(lsOut.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].WorkerPID != 5001 || listed[0].Provider != "prov-b" || listed[0].ReloadCount != 1 {
		t.Fatalf("unexpected acp ls output after in-place reload: err=%v items=%+v", err, listed)
	}

	// Also verify CLI `gbx acp reload goland` output formats in-place cleanly.
	reloadCmd := newACPCommand()
	var cliOut bytes.Buffer
	reloadCmd.SetOut(&cliOut)
	reloadCmd.SetArgs([]string{"reload", "goland", "-p", "prov-a"})
	if err := reloadCmd.Execute(); err != nil {
		t.Fatalf("gbx acp reload CLI failed: %v", err)
	}
	if !strings.Contains(cliOut.String(), "5001") || !strings.Contains(cliOut.String(), "prov-b") || !strings.Contains(cliOut.String(), "prov-a") {
		t.Fatalf("unexpected in-place CLI output: %s", cliOut.String())
	}

	_ = clientInW.Close()
	select {
	case <-proxyDone:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after client EOF")
	}
}

func TestACPReloadFallbackOnMethodNotFoundAndRestart(t *testing.T) {
	overrideACPTestDirs(t)

	switcher := &fakeACPProviderSwitcher{}
	// Worker 1 is a legacy worker returning -32601 to x.ai/gbx/reload_provider_models.
	w1 := startFakeConfigurableACPWorker(t, fakeNativeACPWorkerOptions{
		pid:                   6001,
		providerName:          "prov-a",
		managed:               true,
		modelOpt:              "m1",
		nativeModes:           false,
		supportsInPlaceReload: false,
		control:               switcher,
	})

	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()

	proxy := newACPProxyWithWorker(clientInR, clientOutW, w1.worker, acpModeDefault)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxyDone := make(chan error, 1)
	go func() { proxyDone <- proxy.run(runCtx) }()

	var (
		mu      sync.Mutex
		workers []*fakeScriptedACPWorker
		nextPID = 6001
	)
	workers = append(workers, w1)

	ctrl, err := startACPControlServer("fallback", "/proj", "", acpControlHandlers{
		status: proxy.statusSnapshot,
		reload: func(opCtx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error) {
			targetProv := strings.TrimSpace(req.Provider)
			if targetProv == "" {
				targetProv = "prov-b"
			}
			var inPlace *acpInPlaceReloadParams
			if action == "reload" && !req.Force && !provider.IsDefaultProvider(targetProv) {
				inPlace = &acpInPlaceReloadParams{
					provider: targetProv,
					model:    strings.TrimSpace(req.Model),
					effort:   normalizeACPEffort(req.Effort),
				}
			}
			return proxy.reloadOrSwap(opCtx, action, req, inPlace, func(_ context.Context) (*acpWorker, string, error) {
				mu.Lock()
				nextPID++
				pid := nextPID
				mu.Unlock()
				managed := !provider.IsDefaultProvider(targetProv)
				var ctrlRef acpProviderSwitcher
				if managed {
					ctrlRef = switcher
				}
				nw := startFakeConfigurableACPWorker(t, fakeNativeACPWorkerOptions{
					pid:                   pid,
					providerName:          targetProv,
					managed:               managed,
					modelOpt:              "model-" + targetProv,
					nativeModes:           true,
					supportsInPlaceReload: true,
					control:               ctrlRef,
				})
				mu.Lock()
				workers = append(workers, nw)
				mu.Unlock()
				return nw.worker, acpModeDefault, nil
			})
		},
	}, nil)
	if err != nil {
		t.Fatalf("startACPControlServer: %v", err)
	}
	defer ctrl.Close()

	// Drain client stdout in background so writes never block.
	clientFrames := make(chan acpJSONRPCMessage, 32)
	go func() {
		r := bufio.NewReader(clientOutR)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				var msg acpJSONRPCMessage
				if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil {
					clientFrames <- msg
				}
			}
			if rerr != nil {
				close(clientFrames)
				return
			}
		}
	}()
	sendClient := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = clientInW.Write(append(b, '\n'))
	}
	readClient := func() acpJSONRPCMessage {
		select {
		case msg := <-clientFrames:
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for client frame")
			return acpJSONRPCMessage{}
		}
	}

	sendClient(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	_ = readClient()
	sendClient(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": "/proj"}})
	_ = readClient()

	// 1. Legacy worker returns -32601 -> graceful fallback to full worker rebuild (6001 -> 6002).
	resp1, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{Provider: "prov-b"}, 5*time.Second)
	if err != nil {
		t.Fatalf("fallback reload failed: %v", err)
	}
	if resp1.InPlace || resp1.PreviousWorkerPID != 6001 || resp1.WorkerPID != 6002 || resp1.RestoredSessions != 1 {
		t.Fatalf("expected full rebuild fallback 6001->6002, got %+v", resp1)
	}
	w1.mu.Lock()
	w1Stopped := w1.stopped
	var w1SawExt bool
	for _, m := range w1.seen {
		if m.Method == acpExtReloadProviderModels {
			w1SawExt = true
		}
	}
	w1.mu.Unlock()
	if !w1SawExt || !w1Stopped {
		t.Fatalf("expected legacy w1 to receive ext call and be stopped on fallback: sawExt=%v stopped=%v", w1SawExt, w1Stopped)
	}
	_ = readClient() // config_option_update from swapWorker

	// 2. `restart` ALWAYS rebuilds worker even when w2 supports in-place reload (6002 -> 6003).
	resp2, err := postACPControlAction(context.Background(), ctrl.record, "/restart", acpReloadRequest{Provider: "prov-c"}, 5*time.Second)
	if err != nil {
		t.Fatalf("restart failed: %v", err)
	}
	if resp2.InPlace || resp2.PreviousWorkerPID != 6002 || resp2.WorkerPID != 6003 {
		t.Fatalf("expected restart to rebuild 6002->6003, got %+v", resp2)
	}
	mu.Lock()
	w2 := workers[1]
	mu.Unlock()
	w2.mu.Lock()
	w2Stopped := w2.stopped
	var w2SawExt bool
	for _, m := range w2.seen {
		if m.Method == acpExtReloadProviderModels {
			w2SawExt = true
		}
	}
	w2.mu.Unlock()
	if w2SawExt || !w2Stopped {
		t.Fatalf("expected restart to skip in-place ext and stop w2: sawExt=%v stopped=%v", w2SawExt, w2Stopped)
	}
	_ = readClient()

	// 3. `reload --force` ALWAYS rebuilds worker (6003 -> 6004).
	resp3, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{Provider: "prov-d", Force: true}, 5*time.Second)
	if err != nil {
		t.Fatalf("forced reload failed: %v", err)
	}
	if resp3.InPlace || resp3.PreviousWorkerPID != 6003 || resp3.WorkerPID != 6004 {
		t.Fatalf("expected forced reload to rebuild 6003->6004, got %+v", resp3)
	}
	_ = readClient()

	// 4. Transition to native `default` provider ALWAYS rebuilds worker (6004 -> 6005).
	resp4, err := postACPControlAction(context.Background(), ctrl.record, "/reload", acpReloadRequest{Provider: provider.DefaultProvider}, 5*time.Second)
	if err != nil {
		t.Fatalf("reload to default failed: %v", err)
	}
	if resp4.InPlace || resp4.PreviousWorkerPID != 6004 || resp4.WorkerPID != 6005 || resp4.Provider != provider.DefaultProvider {
		t.Fatalf("expected transition to default to rebuild 6004->6005, got %+v", resp4)
	}

	_ = clientInW.Close()
	select {
	case <-proxyDone:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after client EOF")
	}
}

func TestACPProviderConfigOptionTrackedInInstanceStatus(t *testing.T) {
	overrideACPTestDirs(t)

	w1 := startFakeConfigurableACPWorker(t, fakeNativeACPWorkerOptions{
		pid:                   7001,
		providerName:          "prov-a",
		managed:               true,
		modelOpt:              "model-a",
		nativeModes:           true,
		supportsInPlaceReload: true,
	})

	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()

	proxy := newACPProxyWithWorker(clientInR, clientOutW, w1.worker, acpModeDefault)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxyDone := make(chan error, 1)
	go func() { proxyDone <- proxy.run(runCtx) }()

	ctrl, err := startACPControlServer("provider-track", "/proj", "", acpControlHandlers{
		status: proxy.statusSnapshot,
	}, nil)
	if err != nil {
		t.Fatalf("startACPControlServer: %v", err)
	}
	defer ctrl.Close()

	clientFrames := make(chan acpJSONRPCMessage, 16)
	go func() {
		r := bufio.NewReader(clientOutR)
		for {
			line, rerr := r.ReadBytes('\n')
			if len(line) > 0 {
				var msg acpJSONRPCMessage
				if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil {
					clientFrames <- msg
				}
			}
			if rerr != nil {
				close(clientFrames)
				return
			}
		}
	}()
	sendClient := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = clientInW.Write(append(b, '\n'))
	}
	readClient := func() acpJSONRPCMessage {
		select {
		case msg := <-clientFrames:
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for client frame")
			return acpJSONRPCMessage{}
		}
	}

	sendClient(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": "/proj"}})
	_ = readClient()

	queryStatus := func() acpInstanceStatus {
		t.Helper()
		lsCmd := newACPCommand()
		var out bytes.Buffer
		lsCmd.SetOut(&out)
		lsCmd.SetArgs([]string{"ls", "--json"})
		if err := lsCmd.Execute(); err != nil {
			t.Fatalf("gbx acp ls --json failed: %v", err)
		}
		var items []acpInstanceStatus
		if err := json.Unmarshal(out.Bytes(), &items); err != nil || len(items) != 1 {
			t.Fatalf("unexpected ls output: err=%v raw=%s", err, out.String())
		}
		return items[0]
	}

	if st := queryStatus(); st.Provider != "prov-a" || st.WorkerPID != 7001 {
		t.Fatalf("initial status = %+v, want Provider=prov-a WorkerPID=7001", st)
	}

	// Switch provider via native ACP session/set_config_option(configId: "provider").
	sendClient(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/set_config_option",
		"params":  map[string]any{"sessionId": "sess-1", "configId": "provider", "value": "prov-b"},
	})
	resp := readClient()
	if resp.idKey() != "2" || len(bytes.TrimSpace(resp.Error)) > 0 {
		t.Fatalf("unexpected set_config_option response: %+v", resp)
	}

	if st := queryStatus(); st.Provider != "prov-b" || st.WorkerPID != 7001 {
		t.Fatalf("after native provider switch status = %+v, want Provider=prov-b WorkerPID=7001", st)
	}

	// Failed switch must leave instance status untouched.
	sendClient(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/set_config_option",
		"params":  map[string]any{"sessionId": "sess-1", "configId": "provider", "value": "missing-prov"},
	})
	errResp := readClient()
	if errResp.idKey() != "3" || len(bytes.TrimSpace(errResp.Error)) == 0 {
		t.Fatalf("expected error response for missing-prov, got %+v", errResp)
	}
	if st := queryStatus(); st.Provider != "prov-b" {
		t.Fatalf("failed switch altered Provider to %q, want prov-b", st.Provider)
	}

	_ = clientInW.Close()
	select {
	case <-proxyDone:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after client EOF")
	}
}
