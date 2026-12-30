package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acpldev/gbx/internal/process"
	"github.com/spf13/cobra"
)

const (
	acpModeDefault = "default"
	acpModeAuto    = "auto"
	acpModePlan    = "plan"
	acpModeYOLO    = "bypassPermissions"

	acpModeConfigID = "mode"
)

type acpOptions struct {
	providerName   string
	mode           string
	model          string
	effort         string
	noLeader       bool
	sharedSessions bool
	debugLog       string
}

func newACPCommand() *cobra.Command {
	opts := &acpOptions{}
	cmd := &cobra.Command{
		Use:   "acp [flags]",
		Short: acpLocaleT("作为 ACP stdio 代理启动 Grok Build（兼容 IDE Session Mode）", "Run Grok Build as an ACP stdio proxy with IDE Session Mode support"),
		Long: acpLocaleT(`通过标准输入输出（stdio）以 ACP 协议代理启动 Grok Build，供 JetBrains GoLand/IDEA、Zed 等支持 ACP 的编辑器接入。

除了注入 gbx 的 Provider、模型与代理环境外，还会自动补齐标准 ACP Session Mode（Default mode / Auto Edit / Plan / YOLO），并在会话内支持实时切换权限模式而无需重启进程。`, `Run Grok Build over ACP stdio for editors such as JetBrains GoLand/IDEA and Zed.

In addition to injecting gbx provider, model, and proxy settings, gbx acp exposes standard ACP Session Modes (Default mode / Auto Edit / Plan / YOLO) and enforces live permission mode switches without restarting the worker.`),
		Example: acpLocaleT(`  gbx acp                         # 使用当前激活 Provider 启动 ACP 代理
  gbx acp --mode yolo             # 默认以 YOLO 模式启动（仍可在 IDE 中切换）
  gbx acp -p my-provider          # 指定 Provider 启动 ACP 代理`, `  gbx acp                         # Start ACP proxy with the active provider
  gbx acp --mode yolo             # Start in YOLO mode by default (switchable in IDE)
  gbx acp -p my-provider          # Start ACP proxy with a specific provider`),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runACPCommand(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVarP(&opts.providerName, "provider", "p", "", acpLocaleT("使用的 Provider 名称（默认跟随当前激活 Provider）", "Provider name to use (defaults to active provider)"))
	cmd.Flags().StringVar(&opts.mode, "mode", "", acpLocaleT("初始 Session Mode：default | auto | plan | yolo", "Initial Session Mode: default | auto | plan | yolo"))
	cmd.Flags().StringVarP(&opts.model, "model", "m", "", acpLocaleT("指定默认模型 ID", "Default model ID to pass to Grok Build"))
	cmd.Flags().StringVar(&opts.effort, "effort", "", acpLocaleT("指定默认推理强度（none|minimal|low|medium|high|xhigh|max）", "Default reasoning effort (none|minimal|low|medium|high|xhigh|max)"))
	cmd.Flags().BoolVar(&opts.noLeader, "no-leader", true, acpLocaleT("向 grok agent 传递 --no-leader，隔离独立进程（默认开启，可设 --no-leader=false 关闭）", "Pass --no-leader to grok agent for an isolated process (default true; pass --no-leader=false to disable)"))
	cmd.Flags().BoolVar(&opts.sharedSessions, "shared-sessions", false, acpLocaleT("与独立 grok / IDE 内置 Grok ACP 共享 ~/.grok 会话历史（默认关闭，使用 ~/.gbx/sessions 统一存放 gbx 会话以避免 GoLand 等 IDE 中出现重复会话）", "Share ~/.grok session history with standalone grok / IDE built-in Grok ACP (default false; stores gbx sessions under ~/.gbx/sessions to avoid duplicate chats in JetBrains/Zed)"))
	cmd.Flags().StringVar(&opts.debugLog, "debug-log", "", acpLocaleT("将 ACP 关键协议帧写入指定日志文件（也可通过 GBX_ACP_DEBUG_LOG 设置）", "Write key ACP JSON-RPC frames to a debug log file (or set GBX_ACP_DEBUG_LOG)"))
	return cmd
}

func init() {
	rootCmd.AddCommand(newACPCommand())
}

// normalizeACPMode maps user- or client-supplied mode names onto canonical ACP mode IDs.
func normalizeACPMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "ask", "normal":
		return acpModeDefault, true
	case "auto", "auto-edit", "auto_edit", "autoedit", "acceptedits", "accept-edits", "accept_edits":
		return acpModeAuto, true
	case "plan":
		return acpModePlan, true
	case "yolo", "always-approve", "always_approve", "alwaysapprove", "bypasspermissions", "bypass-permissions", "bypass_permissions", "bypass":
		return acpModeYOLO, true
	default:
		return "", false
	}
}

func resolveACPInitialMode(raw string, bypassEnabled bool) (string, error) {
	if strings.TrimSpace(raw) == "" {
		if bypassEnabled {
			return acpModeYOLO, nil
		}
		return acpModeDefault, nil
	}
	mode, ok := normalizeACPMode(raw)
	if !ok {
		return "", fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("不支持的 --mode 值 %q（可选：default、auto、plan、yolo）", raw),
			fmt.Sprintf("unsupported --mode %q (valid: default, auto, plan, yolo)", raw),
		))
	}
	return mode, nil
}

func resolveACPEffort(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	effort := normalizeACPEffort(trimmed)
	if effort == "" {
		return "", fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("不支持的 --effort 值 %q（可选：none、minimal、low、medium、high、xhigh、max）", raw),
			fmt.Sprintf("unsupported --effort %q (valid: none, minimal, low, medium, high, xhigh, max)", raw),
		))
	}
	return effort, nil
}

func buildACPGrokArgs(opts *acpOptions) []string {
	args := []string{"agent"}
	if opts != nil {
		if opts.noLeader {
			args = append(args, "--no-leader")
		}
		if model := strings.TrimSpace(opts.model); model != "" {
			args = append(args, "-m", model)
		}
		if effort := normalizeACPEffort(opts.effort); effort != "" {
			args = append(args, "--reasoning-effort", effort)
		}
	}
	args = append(args, "stdio")
	return args
}

func runACPCommand(ctx context.Context, opts *acpOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.mode) != "" {
		if _, err := resolveACPInitialMode(opts.mode, false); err != nil {
			return err
		}
	}
	if _, err := resolveACPEffort(opts.effort); err != nil {
		return err
	}

	grokArgs := buildACPGrokArgs(opts)
	cmd, bypassEnabled, managedProvider, cleanup, err := prepareGrokACPCommand(ctx, opts.providerName, grokArgs, opts.sharedSessions)
	if err != nil {
		return err
	}
	defer cleanup()

	initialMode, err := resolveACPInitialMode(opts.mode, bypassEnabled)
	if err != nil {
		return err
	}

	agentIn, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open agent stdin: %w", err)
	}
	agentOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = agentIn.Close()
		return fmt.Errorf("open agent stdout: %w", err)
	}
	cmd.Stderr = os.Stderr
	process.ConfigureGroup(cmd)

	if err := cmd.Start(); err != nil {
		_ = agentIn.Close()
		return fmt.Errorf("start grok agent stdio: %w", err)
	}

	var (
		reapMu    sync.Mutex
		reaped    bool
		reapedCh  = make(chan struct{})
		stdinOnce sync.Once
	)
	closeAgentStdin := func() {
		stdinOnce.Do(func() {
			_ = agentIn.Close()
		})
	}
	terminateAgent := func() {
		closeAgentStdin()
		reapMu.Lock()
		if !reaped && cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
		}
		reapMu.Unlock()
		go func() {
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			select {
			case <-reapedCh:
			case <-timer.C:
				reapMu.Lock()
				if !reaped {
					process.KillTree(cmd)
				}
				reapMu.Unlock()
			}
		}()
	}

	runCtx, stopSignals := acpSignalContext(ctx)
	defer stopSignals()
	stopCancelHook := context.AfterFunc(runCtx, terminateAgent)
	defer stopCancelHook()

	proxy := newACPProxy(os.Stdin, os.Stdout, agentIn, agentOut, initialMode)
	proxy.autoAuthAPIKey = managedProvider
	debugPath := strings.TrimSpace(opts.debugLog)
	if debugPath == "" {
		debugPath = strings.TrimSpace(os.Getenv("GBX_ACP_DEBUG_LOG"))
	}
	if debugPath != "" {
		f, openErr := os.OpenFile(debugPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if openErr != nil {
			fmt.Fprintf(os.Stderr, "gbx acp: open debug log %s: %v\n", debugPath, openErr)
		} else {
			defer f.Close()
			proxy.debugOut = f
		}
	}
	proxyErr := proxy.run(runCtx)

	closeAgentStdin()
	waitDone := make(chan error, 1)
	go func() {
		wErr := cmd.Wait()
		reapMu.Lock()
		reaped = true
		reapMu.Unlock()
		close(reapedCh)
		waitDone <- wErr
	}()

	var waitErr error
	exitTimer := time.NewTimer(2 * time.Second)
	select {
	case waitErr = <-waitDone:
		exitTimer.Stop()
	case <-exitTimer.C:
		terminateAgent()
		waitErr = <-waitDone
	}
	if proxyErr != nil {
		return proxyErr
	}
	return waitErr
}

type acpJSONRPCMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

func (m acpJSONRPCMessage) hasID() bool {
	trimmed := bytes.TrimSpace(m.ID)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func (m acpJSONRPCMessage) idKey() string {
	return string(bytes.TrimSpace(m.ID))
}

type acpPendingKind int

const (
	acpPendingInitialize acpPendingKind = iota + 1
	acpPendingSessionNew
	acpPendingSessionLoad
	acpPendingSetMode
	acpPendingSetConfigOption
)

type acpPendingReq struct {
	kind      acpPendingKind
	sessionID string
	mode      string
}

type acpSessionState struct {
	mode          string
	configOptions []map[string]any
	nativeModeIDs map[string]bool
	nativeModeOpt bool
}

type acpProxy struct {
	defaultMode    string
	autoAuthAPIKey bool

	clientIn  io.Reader
	clientOut io.Writer
	agentIn   io.Writer
	agentOut  io.Reader

	clientWriteMu sync.Mutex
	agentWriteMu  sync.Mutex
	debugWriteMu  sync.Mutex
	debugOut      io.Writer

	mu            sync.Mutex
	pendingClient map[string]acpPendingReq
	internalIDs   map[string]struct{}
	sessions      map[string]*acpSessionState
	nextInternal  atomic.Int64
}

func newACPProxy(clientIn io.Reader, clientOut io.Writer, agentIn io.Writer, agentOut io.Reader, defaultMode string) *acpProxy {
	mode, ok := normalizeACPMode(defaultMode)
	if !ok {
		mode = acpModeDefault
	}
	return &acpProxy{
		defaultMode:   mode,
		clientIn:      clientIn,
		clientOut:     clientOut,
		agentIn:       agentIn,
		agentOut:      agentOut,
		pendingClient: make(map[string]acpPendingReq),
		internalIDs:   make(map[string]struct{}),
		sessions:      make(map[string]*acpSessionState),
	}
}

type acpLineResult struct {
	line []byte
	err  error
}

func startACPLineReader(ctx context.Context, r io.Reader) <-chan acpLineResult {
	ch := make(chan acpLineResult, 16)
	go func() {
		reader := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := reader.ReadBytes('\n')
			select {
			case ch <- acpLineResult{line: line, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

func (p *acpProxy) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var agentCloseOnce sync.Once
	closeAgentIn := func() {
		agentCloseOnce.Do(func() {
			if closer, ok := p.agentIn.(io.Closer); ok {
				_ = closer.Close()
			}
		})
	}

	errCh := make(chan error, 2)
	var drainTimerMu sync.Mutex
	var drainTimer *time.Timer
	defer func() {
		drainTimerMu.Lock()
		if drainTimer != nil {
			drainTimer.Stop()
		}
		drainTimerMu.Unlock()
	}()

	go func() {
		err := p.pumpClientToAgent(ctx)
		closeAgentIn()
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
			cancel()
		} else if ctx.Err() == nil {
			// Client closed stdin cleanly; give the agent a bounded window to
			// flush final JSON-RPC responses and close stdout.
			drainTimerMu.Lock()
			if ctx.Err() == nil {
				drainTimer = time.AfterFunc(2*time.Second, cancel)
			}
			drainTimerMu.Unlock()
		}
		errCh <- err
	}()

	go func() {
		err := p.pumpAgentToClient(ctx)
		cancel()
		errCh <- err
	}()

	var firstErr error
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (p *acpProxy) debugf(tag string, payload []byte) {
	if p.debugOut == nil {
		return
	}
	p.debugWriteMu.Lock()
	defer p.debugWriteMu.Unlock()
	_, _ = fmt.Fprintf(p.debugOut, "[%s] %s\n", tag, bytes.TrimSpace(payload))
}

func (p *acpProxy) writeAgent(line []byte) error {
	p.agentWriteMu.Lock()
	defer p.agentWriteMu.Unlock()
	if _, err := p.agentIn.Write(line); err != nil {
		return err
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		_, err := p.agentIn.Write([]byte{'\n'})
		return err
	}
	return nil
}

func (p *acpProxy) writeClient(line []byte) error {
	p.clientWriteMu.Lock()
	defer p.clientWriteMu.Unlock()
	if _, err := p.clientOut.Write(line); err != nil {
		return err
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		_, err := p.clientOut.Write([]byte{'\n'})
		return err
	}
	return nil
}

func (p *acpProxy) pumpClientToAgent(ctx context.Context) error {
	ch := startACPLineReader(ctx, p.clientIn)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res := <-ch:
			if len(res.line) > 0 {
				if handleErr := p.handleClientLine(res.line); handleErr != nil {
					return handleErr
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func (p *acpProxy) pumpAgentToClient(ctx context.Context) error {
	ch := startACPLineReader(ctx, p.agentOut)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res := <-ch:
			if len(res.line) > 0 {
				if handleErr := p.handleAgentLine(res.line); handleErr != nil {
					return handleErr
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func (p *acpProxy) handleClientLine(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	var msg acpJSONRPCMessage
	if err := json.Unmarshal(trimmed, &msg); err != nil || msg.Method == "" {
		return p.writeAgent(trimmed)
	}

	switch msg.Method {
	case "initialize":
		p.debugf("C->A initialize", trimmed)
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{kind: acpPendingInitialize}
			p.mu.Unlock()
		}
		return p.writeAgent(trimmed)

	case "session/new", "session/fork":
		p.debugf("C->A "+msg.Method, trimmed)
		rewritten, initialMode := p.prepareSessionOpenRequest(trimmed, msg, false)
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind: acpPendingSessionNew,
				mode: initialMode,
			}
			p.mu.Unlock()
		}
		return p.writeAgent(rewritten)

	case "session/load", "session/resume":
		p.debugf("C->A "+msg.Method, trimmed)
		rewritten, initialMode := p.prepareSessionOpenRequest(trimmed, msg, true)
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:      acpPendingSessionLoad,
				sessionID: sessionID,
				mode:      initialMode,
			}
			p.mu.Unlock()
		}
		return p.writeAgent(rewritten)

	case "session/set_mode":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		rawMode := acpExtractStringField(msg.Params, "modeId")
		mode, ok := normalizeACPMode(rawMode)
		if !ok {
			mode = rawMode
		}
		if sessionID != "" && mode != "" {
			p.setSessionMode(sessionID, mode)
		}
		rewritten := acpRewriteModeIDInRequest(trimmed, mode)
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:      acpPendingSetMode,
				sessionID: sessionID,
				mode:      mode,
			}
			p.mu.Unlock()
		}
		return p.writeAgent(rewritten)

	case "session/set_config_option":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		configID := acpExtractStringField(msg.Params, "configId")
		if configID == acpModeConfigID && !p.sessionHasNativeModeOpt(sessionID) {
			return p.handleProxyModeConfigOption(msg, sessionID)
		}
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:      acpPendingSetConfigOption,
				sessionID: sessionID,
			}
			p.mu.Unlock()
		}
		return p.writeAgent(trimmed)

	default:
		return p.writeAgent(trimmed)
	}
}

func (p *acpProxy) handleProxyModeConfigOption(msg acpJSONRPCMessage, sessionID string) error {
	rawValue := acpExtractConfigOptionValue(msg.Params)
	mode, ok := normalizeACPMode(rawValue)
	if !ok {
		mode = p.defaultMode
	}
	if sessionID != "" {
		p.setSessionMode(sessionID, mode)
		p.sendInternalSetMode(sessionID, mode)
	}

	if msg.hasID() {
		opts := p.sessionConfigOptionsWithMode(sessionID, mode)
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(bytes.TrimSpace(msg.ID)),
			"result": map[string]any{
				"configOptions": opts,
			},
		}
		encoded, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		if err := p.writeClient(encoded); err != nil {
			return err
		}
	}

	if sessionID != "" {
		_ = p.emitModeUpdateNotification(sessionID, mode)
	}
	return nil
}

func (p *acpProxy) sendInternalSetMode(sessionID, mode string) {
	id := fmt.Sprintf("gbx-acp-mode-%d", p.nextInternal.Add(1))
	idRaw, _ := json.Marshal(id)
	idKey := string(idRaw)

	p.mu.Lock()
	p.internalIDs[idKey] = struct{}{}
	p.mu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/set_mode",
		"params": map[string]any{
			"sessionId": sessionID,
			"modeId":    mode,
		},
	}
	if encoded, err := json.Marshal(req); err == nil {
		_ = p.writeAgent(encoded)
	}
}

func (p *acpProxy) sendInternalAuthenticateXAI() {
	id := fmt.Sprintf("gbx-acp-auth-%d", p.nextInternal.Add(1))
	idRaw, _ := json.Marshal(id)
	idKey := string(idRaw)

	p.mu.Lock()
	p.internalIDs[idKey] = struct{}{}
	p.mu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "authenticate",
		"params": map[string]any{
			"methodId": "xai.api_key",
			"_meta":    map[string]any{"headless": true},
		},
	}
	if encoded, err := json.Marshal(req); err == nil {
		p.debugf("P->A authenticate", encoded)
		_ = p.writeAgent(encoded)
	}
}

func acpSupportsXaiAPIKeyAuth(resultRaw json.RawMessage) bool {
	var result map[string]any
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		return false
	}
	methods, ok := result["authMethods"].([]any)
	if !ok {
		return false
	}
	for _, item := range methods {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := m["id"].(string); strings.TrimSpace(id) == "xai.api_key" {
			return true
		}
		for _, subKey := range []string{"agent", "envVar"} {
			if sub, ok := m[subKey].(map[string]any); ok {
				if id, _ := sub["id"].(string); strings.TrimSpace(id) == "xai.api_key" {
					return true
				}
			}
		}
	}
	return false
}

func (p *acpProxy) emitModeUpdateNotification(sessionID, mode string) error {
	notif := map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": sessionID,
			"update": map[string]any{
				"sessionUpdate": "current_mode_update",
				"currentModeId": mode,
			},
		},
	}
	encoded, err := json.Marshal(notif)
	if err != nil {
		return err
	}
	return p.writeClient(encoded)
}

func (p *acpProxy) handleAgentLine(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	var msg acpJSONRPCMessage
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return p.writeClient(trimmed)
	}

	if msg.Method != "" && msg.hasID() {
		if msg.Method == "session/request_permission" {
			handled, err := p.maybeAutoApprovePermission(msg)
			if err != nil || handled {
				return err
			}
		}
		return p.writeClient(trimmed)
	}

	if msg.Method != "" && !msg.hasID() {
		if msg.Method == "session/update" {
			rewritten, drop := p.handleSessionUpdateNotification(trimmed, msg.Params)
			if drop {
				return nil
			}
			return p.writeClient(rewritten)
		}
		return p.writeClient(trimmed)
	}

	if msg.hasID() {
		key := msg.idKey()
		p.mu.Lock()
		if _, internal := p.internalIDs[key]; internal {
			delete(p.internalIDs, key)
			p.mu.Unlock()
			return nil
		}
		pending, hasPending := p.pendingClient[key]
		if hasPending {
			delete(p.pendingClient, key)
		}
		p.mu.Unlock()

		if hasPending {
			rewritten, emitModeNotif := p.handlePendingResponse(trimmed, msg, pending)
			if err := p.writeClient(rewritten); err != nil {
				return err
			}
			if emitModeNotif && pending.sessionID != "" && pending.mode != "" {
				_ = p.emitModeUpdateNotification(pending.sessionID, pending.mode)
			}
			return nil
		}
	}

	return p.writeClient(trimmed)
}

func (p *acpProxy) handlePendingResponse(raw []byte, msg acpJSONRPCMessage, pending acpPendingReq) ([]byte, bool) {
	switch pending.kind {
	case acpPendingInitialize:
		if len(bytes.TrimSpace(msg.Error)) == 0 && p.autoAuthAPIKey && acpSupportsXaiAPIKeyAuth(msg.Result) {
			p.sendInternalAuthenticateXAI()
		}
		return raw, false

	case acpPendingSessionNew, acpPendingSessionLoad:
		if len(bytes.TrimSpace(msg.Error)) > 0 {
			return raw, false
		}
		return p.enrichSessionOpenResponse(raw, pending), false

	case acpPendingSetMode:
		if len(bytes.TrimSpace(msg.Error)) > 0 {
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(bytes.TrimSpace(msg.ID)),
				"result":  map[string]any{},
			}
			if encoded, err := json.Marshal(resp); err == nil {
				return encoded, true
			}
		}
		return raw, false

	case acpPendingSetConfigOption:
		if len(bytes.TrimSpace(msg.Error)) > 0 {
			return raw, false
		}
		return p.enrichConfigOptionsResponse(raw, pending.sessionID), false

	default:
		return raw, false
	}
}

func (p *acpProxy) prepareSessionOpenRequest(raw []byte, msg acpJSONRPCMessage, isLoad bool) ([]byte, string) {
	initialMode := p.defaultMode
	if isLoad {
		if sid := acpExtractStringField(msg.Params, "sessionId"); sid != "" {
			if existing := p.getSessionMode(sid); existing != "" {
				initialMode = existing
			}
		}
	}

	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return raw, initialMode
	}
	params, ok := envelope["params"].(map[string]any)
	if !ok {
		return raw, initialMode
	}

	meta, _ := params["_meta"].(map[string]any)
	if meta != nil {
		if yolo, ok := meta["yoloMode"].(bool); ok {
			if yolo {
				initialMode = acpModeYOLO
			} else if auto, ok := meta["autoMode"].(bool); ok && auto {
				initialMode = acpModeAuto
			} else {
				initialMode = acpModeDefault
			}
		} else if auto, ok := meta["autoMode"].(bool); ok && auto {
			initialMode = acpModeAuto
		}
	}

	// Keep downstream worker yoloMode=false and autoMode=false across all
	// proxy-managed modes so maybeAutoApprovePermission enforces YOLO/Auto
	// dynamically and downgrading to Default/Plan mid-session takes effect
	// immediately.
	if meta == nil {
		meta = map[string]any{}
	}
	meta["yoloMode"] = false
	if _, hasAuto := meta["autoMode"]; hasAuto {
		meta["autoMode"] = false
	}
	params["_meta"] = meta

	encoded, err := json.Marshal(envelope)
	if err != nil {
		return raw, initialMode
	}
	return encoded, initialMode
}

func (p *acpProxy) enrichSessionOpenResponse(raw []byte, pending acpPendingReq) []byte {
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return raw
	}
	result, ok := envelope["result"].(map[string]any)
	if !ok {
		return raw
	}

	sessionID := pending.sessionID
	if sid, ok := result["sessionId"].(string); ok && strings.TrimSpace(sid) != "" {
		sessionID = strings.TrimSpace(sid)
	}
	mode := pending.mode
	if mode == "" {
		mode = p.defaultMode
	}

	p.debugf("A->C session_open raw", raw)
	hasNativeModes := acpHasAvailableModes(result)
	nativeIDs := acpExtractNativeModeIDs(result)
	downstreamMode := acpExtractCurrentModeID(result)
	if hasNativeModes {
		if downstreamMode != "" && pending.mode == "" {
			if normalized, ok := normalizeACPMode(downstreamMode); ok {
				mode = normalized
			} else {
				mode = downstreamMode
			}
		}
		result["modes"] = acpMergeModesPayload(result["modes"], mode)
	} else {
		result["modes"] = acpBuildModesPayload(mode)
	}

	rawOpts := acpExtractConfigOptionsList(result["configOptions"])
	hasNativeModeOpt := acpContainsModeConfigOption(rawOpts)
	if !hasNativeModeOpt {
		rawOpts = append([]map[string]any{acpBuildModeConfigOption(mode)}, acpCloneConfigOptions(rawOpts)...)
		result["configOptions"] = rawOpts
	}

	if sessionID != "" {
		p.mu.Lock()
		p.sessions[sessionID] = &acpSessionState{
			mode:          mode,
			configOptions: acpCloneConfigOptions(rawOpts),
			nativeModeIDs: nativeIDs,
			nativeModeOpt: hasNativeModeOpt,
		}
		p.mu.Unlock()

		// Activate Plan (or non-default native modes) on the worker immediately.
		if mode == acpModePlan && !strings.EqualFold(downstreamMode, acpModePlan) {
			p.sendInternalSetMode(sessionID, acpModePlan)
		}
	}

	encoded, err := json.Marshal(envelope)
	if err != nil {
		return raw
	}
	p.debugf("A->C session_open out", encoded)
	return encoded
}

func (p *acpProxy) enrichConfigOptionsResponse(raw []byte, sessionID string) []byte {
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return raw
	}
	result, ok := envelope["result"].(map[string]any)
	if !ok {
		return raw
	}
	if _, exists := result["configOptions"]; !exists {
		return raw
	}

	rawOpts := acpExtractConfigOptionsList(result["configOptions"])
	mode := p.getSessionMode(sessionID)
	if mode == "" {
		mode = p.defaultMode
	}
	if !acpContainsModeConfigOption(rawOpts) {
		rawOpts = append([]map[string]any{acpBuildModeConfigOption(mode)}, acpCloneConfigOptions(rawOpts)...)
		result["configOptions"] = rawOpts
	}
	p.updateSessionConfigOptions(sessionID, rawOpts)

	encoded, err := json.Marshal(envelope)
	if err != nil {
		return raw
	}
	return encoded
}

func (p *acpProxy) handleSessionUpdateNotification(raw []byte, paramsRaw json.RawMessage) ([]byte, bool) {
	var params map[string]any
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		return raw, false
	}
	sessionID, _ := params["sessionId"].(string)
	update, ok := params["update"].(map[string]any)
	if !ok {
		return raw, false
	}
	kind, _ := update["sessionUpdate"].(string)

	switch kind {
	case "current_mode_update":
		if current, ok := update["currentModeId"].(string); ok && current != "" && sessionID != "" {
			next := current
			if normalized, ok := normalizeACPMode(current); ok {
				next = normalized
			}
			// Ignore stale "default" echoes while the proxy is emulating Auto Edit
			// or YOLO on a worker that does not natively advertise that mode.
			if next == acpModeDefault {
				cur := p.getSessionMode(sessionID)
				if (cur == acpModeAuto || cur == acpModeYOLO) && !p.sessionSupportsNativeMode(sessionID, cur) {
					return nil, true
				}
			}
			p.setSessionMode(sessionID, next)
		}
		return raw, false

	case "config_option_update":
		if _, exists := update["configOptions"]; !exists {
			return raw, false
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return raw, false
		}
		envParams, _ := envelope["params"].(map[string]any)
		envUpdate, _ := envParams["update"].(map[string]any)
		rawOpts := acpExtractConfigOptionsList(envUpdate["configOptions"])
		mode := p.getSessionMode(sessionID)
		if mode == "" {
			mode = p.defaultMode
		}
		p.debugf("A->C config_option_update raw", raw)
		if !acpContainsModeConfigOption(rawOpts) {
			rawOpts = append([]map[string]any{acpBuildModeConfigOption(mode)}, acpCloneConfigOptions(rawOpts)...)
			envUpdate["configOptions"] = rawOpts
		}
		p.updateSessionConfigOptions(sessionID, rawOpts)
		encoded, err := json.Marshal(envelope)
		if err != nil {
			return raw, false
		}
		return encoded, false

	default:
		return raw, false
	}
}

type acpPermissionRequestParams struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		Kind     string         `json:"kind"`
		Title    string         `json:"title"`
		RawInput map[string]any `json:"rawInput"`
		Meta     map[string]any `json:"_meta"`
	} `json:"toolCall"`
	Options []struct {
		OptionID string `json:"optionId"`
		Kind     string `json:"kind"`
	} `json:"options"`
}

func (p *acpProxy) maybeAutoApprovePermission(msg acpJSONRPCMessage) (bool, error) {
	var params acpPermissionRequestParams
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return false, nil
	}

	mode := p.getSessionMode(params.SessionID)
	if mode == "" {
		mode = p.defaultMode
	}
	if mode != acpModeYOLO && mode != acpModeAuto {
		return false, nil
	}

	if acpIsInteractiveToolPrompt(params) {
		return false, nil
	}

	if mode == acpModeAuto && !strings.EqualFold(strings.TrimSpace(params.ToolCall.Kind), "edit") {
		return false, nil
	}

	optionID := acpPickAllowOptionID(params.Options)
	if optionID == "" {
		return false, nil
	}

	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(bytes.TrimSpace(msg.ID)),
		"result": map[string]any{
			"outcome": map[string]any{
				"outcome":  "selected",
				"optionId": optionID,
			},
		},
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return false, err
	}
	return true, p.writeAgent(encoded)
}

func acpIsInteractiveToolPrompt(params acpPermissionRequestParams) bool {
	kindLower := strings.ToLower(strings.TrimSpace(params.ToolCall.Kind))
	if kindLower == "switch_mode" {
		return true
	}
	if params.ToolCall.Meta != nil {
		for _, key := range []string{"toolName", "tool_name", "name"} {
			if name, ok := params.ToolCall.Meta[key].(string); ok && acpIsInteractiveToolName(name) {
				return true
			}
		}
		if xaiTool, ok := params.ToolCall.Meta["x.ai/tool"].(map[string]any); ok {
			for _, key := range []string{"name", "label"} {
				if name, ok := xaiTool[key].(string); ok && acpIsInteractiveToolName(name) {
					return true
				}
			}
		}
	}
	if params.ToolCall.RawInput != nil {
		if variant, ok := params.ToolCall.RawInput["variant"].(string); ok && acpIsInteractiveToolName(variant) {
			return true
		}
		if _, hasQuestions := params.ToolCall.RawInput["questions"]; hasQuestions {
			return true
		}
		if _, hasPlanContent := params.ToolCall.RawInput["planContent"]; hasPlanContent {
			return true
		}
		if _, hasPlanSnake := params.ToolCall.RawInput["plan_content"]; hasPlanSnake {
			return true
		}
	}
	title := strings.TrimSpace(params.ToolCall.Title)
	if acpIsInteractiveToolName(title) {
		return true
	}
	if head, _, ok := strings.Cut(title, ":"); ok && acpIsInteractiveToolName(head) {
		return true
	}
	return false
}

func acpIsInteractiveToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "askuserquestion", "ask_user_question", "askquestion", "ask_question",
		"exitplanmode", "exit_plan_mode", "enterplanmode", "enter_plan_mode":
		return true
	default:
		return false
	}
}

func acpPickAllowOptionID(options []struct {
	OptionID string `json:"optionId"`
	Kind     string `json:"kind"`
}) string {
	var allowAlways string
	for _, opt := range options {
		if opt.OptionID == "" {
			continue
		}
		switch opt.Kind {
		case "allow_once":
			return opt.OptionID
		case "allow_always":
			if allowAlways == "" {
				allowAlways = opt.OptionID
			}
		}
	}
	return allowAlways
}

func (p *acpProxy) getSessionMode(sessionID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.sessions[sessionID]; ok {
		return st.mode
	}
	return ""
}

func (p *acpProxy) setSessionMode(sessionID, mode string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.sessions[sessionID]
	if !ok {
		st = &acpSessionState{}
		p.sessions[sessionID] = st
	}
	st.mode = mode
	for i := range st.configOptions {
		if acpIsModeConfigOption(st.configOptions[i]) {
			st.configOptions[i]["currentValue"] = mode
		}
	}
}

func (p *acpProxy) sessionSupportsNativeMode(sessionID, mode string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.sessions[sessionID]; ok && st.nativeModeIDs != nil {
		return st.nativeModeIDs[mode]
	}
	return false
}

func (p *acpProxy) sessionHasNativeModeOpt(sessionID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.sessions[sessionID]; ok {
		return st.nativeModeOpt
	}
	return false
}

func (p *acpProxy) updateSessionConfigOptions(sessionID string, opts []map[string]any) {
	if sessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.sessions[sessionID]
	if !ok {
		st = &acpSessionState{mode: p.defaultMode}
		p.sessions[sessionID] = st
	}
	st.configOptions = acpCloneConfigOptions(opts)
}

func (p *acpProxy) sessionConfigOptionsWithMode(sessionID, mode string) []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var opts []map[string]any
	if st, ok := p.sessions[sessionID]; ok && len(st.configOptions) > 0 {
		opts = acpCloneConfigOptions(st.configOptions)
	}
	updated := false
	for i := range opts {
		if acpIsModeConfigOption(opts[i]) {
			opts[i]["currentValue"] = mode
			updated = true
		}
	}
	if !updated {
		opts = append(opts, acpBuildModeConfigOption(mode))
	}
	return opts
}

func acpBuildModesPayload(currentMode string) map[string]any {
	return map[string]any{
		"currentModeId": currentMode,
		"availableModes": []map[string]any{
			{
				"id":          acpModeDefault,
				"name":        "Default mode",
				"description": "Ask before edits and shell commands",
			},
			{
				"id":          acpModeAuto,
				"name":        "Auto Edit",
				"description": "Automatically approve file edits while asking for shell commands",
			},
			{
				"id":          acpModePlan,
				"name":        "Plan",
				"description": "Read-only planning mode until you approve",
			},
			{
				"id":          acpModeYOLO,
				"name":        "YOLO",
				"description": "Automatically approve all tool calls",
			},
		},
	}
}

func acpMergeModesPayload(existingRaw any, currentMode string) map[string]any {
	base := acpBuildModesPayload(currentMode)
	existing, ok := existingRaw.(map[string]any)
	if !ok {
		return base
	}
	availRaw, ok := existing["availableModes"].([]any)
	if !ok || len(availRaw) == 0 {
		return base
	}
	seen := map[string]bool{}
	merged := make([]map[string]any, 0, len(availRaw)+4)
	for _, item := range availRaw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		norm := strings.TrimSpace(id)
		if canonical, ok := normalizeACPMode(norm); ok {
			norm = canonical
		}
		if norm != "" {
			seen[norm] = true
		}
		merged = append(merged, m)
	}
	for _, std := range base["availableModes"].([]map[string]any) {
		id := std["id"].(string)
		if !seen[id] {
			merged = append(merged, std)
		}
	}
	out := make(map[string]any, len(existing)+2)
	for k, v := range existing {
		out[k] = v
	}
	out["currentModeId"] = currentMode
	out["availableModes"] = merged
	return out
}

func acpExtractNativeModeIDs(result map[string]any) map[string]bool {
	modes, ok := result["modes"].(map[string]any)
	if !ok {
		return nil
	}
	avail, ok := modes["availableModes"].([]any)
	if !ok || len(avail) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(avail))
	for _, item := range avail {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		if normalized, ok := normalizeACPMode(id); ok {
			ids[normalized] = true
		} else if trimmed := strings.TrimSpace(id); trimmed != "" {
			ids[trimmed] = true
		}
	}
	return ids
}

func acpBuildModeConfigOption(currentMode string) map[string]any {
	return map[string]any{
		"id":           acpModeConfigID,
		"name":         "Session Mode",
		"description":  "Controls how the agent requests permission before edits and tool execution",
		"category":     "mode",
		"type":         "select",
		"currentValue": currentMode,
		"options": []map[string]any{
			{
				"value":       acpModeDefault,
				"name":        "Default mode",
				"description": "Ask before edits and shell commands",
			},
			{
				"value":       acpModeAuto,
				"name":        "Auto Edit",
				"description": "Automatically approve file edits while asking for shell commands",
			},
			{
				"value":       acpModePlan,
				"name":        "Plan",
				"description": "Read-only planning mode until you approve",
			},
			{
				"value":       acpModeYOLO,
				"name":        "YOLO",
				"description": "Automatically approve all tool calls",
			},
		},
	}
}

func acpHasAvailableModes(result map[string]any) bool {
	modes, ok := result["modes"].(map[string]any)
	if !ok {
		return false
	}
	avail, ok := modes["availableModes"].([]any)
	if !ok || len(avail) < 2 {
		return false
	}
	for _, item := range avail {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		if normalized, ok := normalizeACPMode(id); ok && normalized != acpModeDefault {
			return true
		}
	}
	return false
}

func acpExtractCurrentModeID(result map[string]any) string {
	modes, ok := result["modes"].(map[string]any)
	if !ok {
		return ""
	}
	current, _ := modes["currentModeId"].(string)
	return strings.TrimSpace(current)
}

func acpExtractConfigOptionsList(raw any) []map[string]any {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func acpContainsModeConfigOption(opts []map[string]any) bool {
	for _, opt := range opts {
		if !acpIsModeConfigOption(opt) {
			continue
		}
		if items, ok := opt["options"].([]any); ok && len(items) >= 2 {
			return true
		}
		if items, ok := opt["options"].([]map[string]any); ok && len(items) >= 2 {
			return true
		}
	}
	return false
}

// acpIsModeConfigOption matches only the dedicated permission mode selector
// (id == "mode") so non-permission options such as reasoning_effort that may
// carry category "mode" in some Grok Build builds do not suppress injection.
func acpIsModeConfigOption(opt map[string]any) bool {
	if opt == nil {
		return false
	}
	id, ok := opt["id"].(string)
	return ok && strings.EqualFold(strings.TrimSpace(id), acpModeConfigID)
}

func acpCloneConfigOptions(opts []map[string]any) []map[string]any {
	if len(opts) == 0 {
		return nil
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return nil
	}
	var cloned []map[string]any
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil
	}
	return cloned
}

func acpExtractStringField(raw json.RawMessage, key string) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func acpExtractConfigOptionValue(raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	switch v := m["value"].(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if inner, ok := v["value"].(string); ok {
			return strings.TrimSpace(inner)
		}
	}
	return ""
}

func acpRewriteModeIDInRequest(raw []byte, mode string) []byte {
	if mode == "" {
		return raw
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return raw
	}
	params, ok := envelope["params"].(map[string]any)
	if !ok {
		return raw
	}
	params["modeId"] = mode
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return raw
	}
	return encoded
}
