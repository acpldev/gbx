package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/acpldev/gbx/internal/config"
	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/process"
	"github.com/acpldev/gbx/internal/protocol"
	"github.com/acpldev/gbx/internal/provider"
	acp "github.com/coder/acp-go-sdk"
)

const (
	defaultWorkerPoolIdleTTL = 15 * time.Minute
	defaultWorkerPoolMaxSize = 8
	workerCancelGrace        = 2500 * time.Millisecond
	workerCloseGrace         = 1500 * time.Millisecond
	workerStderrRingLimit    = 40
	workerSetupTimeout       = 30 * time.Second
	workerHotReloadTimeout   = 15 * time.Second
	defaultBuiltinMCPName    = "gbx-computer-use"
)

type workerPoolKey struct {
	workspace      string
	sandboxProfile string
	cuaPolicy      string
	managed        bool
}

type spawnedWorker struct {
	cmd            *exec.Cmd
	control        *groklaunch.ControlGateway
	provider       provider.Provider
	defaultModel   string
	defaultEffort  string
	builtinMCPURL  string
	catalogModels  []string
	catalogLabels  map[string]string
	catalogDetails map[string]protocol.ModelInfo
	cleanup        func()
}

type workerSpawnFunc func(ctx context.Context, spec LaunchSpec) (*spawnedWorker, error)

type workerHotSwitchResult struct {
	defaultModel   string
	defaultEffort  string
	allowedModels  []string
	catalogModels  []string
	catalogLabels  map[string]string
	catalogDetails map[string]protocol.ModelInfo
}

type workerHotSwitchFunc func(ctx context.Context, w *pooledWorker, spec LaunchSpec) (workerHotSwitchResult, error)

type workerPool struct {
	mu             sync.Mutex
	workers        []*pooledWorker
	maxSize        int
	idleTTL        time.Duration
	providerGen    map[string]uint64
	globalGen      uint64
	closed         bool
	spawn          workerSpawnFunc
	cuaPolicyFor   func(spec LaunchSpec) string
	switchProvider workerHotSwitchFunc
}

func newWorkerPool(maxSize int, idleTTL time.Duration, spawn workerSpawnFunc) *workerPool {
	if maxSize < 1 {
		maxSize = defaultWorkerPoolMaxSize
	}
	if idleTTL <= 0 {
		idleTTL = defaultWorkerPoolIdleTTL
	}
	return &workerPool{
		maxSize:     maxSize,
		idleTTL:     idleTTL,
		providerGen: make(map[string]uint64),
		spawn:       spawn,
	}
}

func isNativeProvider(name string) bool {
	trimmed := strings.TrimSpace(name)
	return trimmed == "" || provider.IsDefaultProvider(trimmed)
}

func (p *workerPool) keyFor(spec LaunchSpec) workerPoolKey {
	ws := strings.TrimSpace(spec.Workspace)
	if ws != "" {
		ws = filepath.Clean(ws)
	}
	sandbox := strings.TrimSpace(spec.sandboxProfile)
	if sandbox == "" {
		mode, err := NormalizeSandbox(spec.Sandbox)
		if err != nil {
			mode = SandboxWorkspace
		}
		sandbox = sandboxProfile(ws, mode)
	}
	cua := "off"
	if !spec.DisableComputerUse {
		if p != nil && p.cuaPolicyFor != nil {
			cua = p.cuaPolicyFor(spec)
		} else {
			cua = "default"
		}
	}
	return workerPoolKey{
		workspace:      ws,
		sandboxProfile: sandbox,
		cuaPolicy:      cua,
		managed:        !isNativeProvider(spec.Provider),
	}
}

// workerACPClient is the persistent acp.Client + acp.ExtensionMethodHandler
// bound to a pooledWorker's long-lived ClientSideConnection. Each leased turn
// attaches its fresh *acpTurnClient while running and clears it on release.
type workerACPClient struct {
	mu     sync.RWMutex
	active *acpTurnClient
}

func (c *workerACPClient) setActive(client *acpTurnClient) {
	c.mu.Lock()
	c.active = client
	c.mu.Unlock()
}

func (c *workerACPClient) current() *acpTurnClient {
	c.mu.RLock()
	active := c.active
	c.mu.RUnlock()
	return active
}

func (c *workerACPClient) SessionUpdate(ctx context.Context, note acp.SessionNotification) error {
	if active := c.current(); active != nil {
		return active.SessionUpdate(ctx, note)
	}
	return nil
}

var _ acp.ExtensionMethodHandler = (*workerACPClient)(nil)

func (c *workerACPClient) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if active := c.current(); active != nil {
		return active.HandleExtensionMethod(ctx, method, params)
	}
	if method == "_x.ai/session_notification" || method == "_x.ai/session/update" {
		return nil, nil
	}
	return nil, acp.NewMethodNotFound(method)
}

func (c *workerACPClient) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if active := c.current(); active != nil {
		return active.RequestPermission(ctx, req)
	}
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
		Cancelled: &acp.RequestPermissionOutcomeCancelled{Outcome: "cancelled"},
	}}, nil
}

func (*workerACPClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound("fs/read_text_file")
}

func (*workerACPClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound("fs/write_text_file")
}

func (*workerACPClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound("terminal/create")
}

func (*workerACPClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound("terminal/kill")
}

func (*workerACPClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound("terminal/output")
}

func (*workerACPClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound("terminal/release")
}

func (*workerACPClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound("terminal/wait_for_exit")
}

type pooledWorker struct {
	key     workerPoolKey
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	conn    *acp.ClientSideConnection
	client  *workerACPClient
	control *groklaunch.ControlGateway
	cleanup func()

	builtinMCPURL string

	stderrMu   sync.Mutex
	stderrRing []string
	stderrDone chan struct{}

	exited   chan struct{}
	waitErr  error
	reapedMu sync.Mutex
	reaped   bool

	stdinMu     sync.Mutex
	stdinClosed bool

	// Protected by workerPool.mu:
	busy        bool
	retired     bool
	lastUsed    time.Time
	idleTimer   *time.Timer
	providerGen uint64
	globalGen   uint64
	mcpDirty    bool

	// Active/warm state (updated by owning turn while busy, read under pool.mu when idle):
	activeProvider      string
	providerFingerprint string
	configuredProvider  provider.Provider
	defaultModel        string
	defaultEffort       string
	initInfo            acp.InitializeResponse
	slashCommands       []string
	mcpServers          []MCPServer
	loadedSessions      map[acp.SessionId]bool
	staleSessions       map[acp.SessionId]bool
	sessionConfigOpts   map[acp.SessionId][]acp.SessionConfigOption
	sessionModes        map[acp.SessionId]string
	sessionWindows      map[acp.SessionId]int64
	sessionModels       map[acp.SessionId]string
	sessionEfforts      map[acp.SessionId]string

	closeOnce sync.Once
}

func (w *pooledWorker) alive() bool {
	if w == nil || w.conn == nil {
		return false
	}
	select {
	case <-w.exited:
		return false
	case <-w.conn.Done():
		return false
	default:
		return true
	}
}

func (w *pooledWorker) stopIdleTimerLocked() {
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
}

func (w *pooledWorker) closeStdin() {
	w.stdinMu.Lock()
	already := w.stdinClosed
	w.stdinClosed = true
	stdin := w.stdin
	w.stdinMu.Unlock()
	if stdin != nil && !already {
		_ = stdin.Close()
	}
}

func (w *pooledWorker) signalInterrupt() {
	w.reapedMu.Lock()
	defer w.reapedMu.Unlock()
	if w.reaped || w.cmd == nil || w.cmd.Process == nil {
		return
	}
	_ = w.cmd.Process.Signal(os.Interrupt)
}

func (w *pooledWorker) killTree() {
	w.reapedMu.Lock()
	defer w.reapedMu.Unlock()
	if w.reaped || w.cmd == nil || w.cmd.Process == nil {
		return
	}
	process.KillTree(w.cmd)
}

func (w *pooledWorker) appendStderrLine(line string) {
	w.stderrMu.Lock()
	if len(w.stderrRing) >= workerStderrRingLimit {
		copy(w.stderrRing, w.stderrRing[1:])
		w.stderrRing[len(w.stderrRing)-1] = line
	} else {
		w.stderrRing = append(w.stderrRing, line)
	}
	w.stderrMu.Unlock()
}

func (w *pooledWorker) stderrSnapshot() string {
	w.stderrMu.Lock()
	lines := append([]string(nil), w.stderrRing...)
	w.stderrMu.Unlock()
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (w *pooledWorker) clearStderr() {
	w.stderrMu.Lock()
	w.stderrRing = w.stderrRing[:0]
	w.stderrMu.Unlock()
}

func (w *pooledWorker) close() {
	if w == nil {
		return
	}
	w.closeOnce.Do(func() {
		if w.client != nil {
			w.client.setActive(nil)
		}
		w.closeStdin()
		if w.exited != nil {
			timer := time.NewTimer(workerCloseGrace)
			select {
			case <-w.exited:
				timer.Stop()
			case <-timer.C:
				w.signalInterrupt()
				killTimer := time.NewTimer(workerCloseGrace)
				select {
				case <-w.exited:
					killTimer.Stop()
				case <-killTimer.C:
					w.killTree()
					<-w.exited
				}
			}
		}
		if w.stderrDone != nil {
			<-w.stderrDone
		}
		if w.cleanup != nil {
			w.cleanup()
		}
	})
}

func buildWorkerArgs(spec LaunchSpec) []string {
	args := []string{"agent", "--no-leader"}
	if model := stripOneM(spec.Model); model != "" {
		args = append(args, "-m", model)
	}
	if effort := groklaunch.NormalizeReasoningEffort(spec.Effort); effort != "" {
		args = append(args, "--reasoning-effort", effort)
	}
	args = append(args, "stdio")
	return args
}

func (p *workerPool) startWorker(ctx context.Context, key workerPoolKey, spec LaunchSpec) (*pooledWorker, error) {
	if p == nil || p.spawn == nil {
		return nil, errors.New("worker pool spawn function is not configured")
	}
	// Spawn with a server-lifetime context canceled only if ctx cancels during
	// startup so the worker process and its ControlGateway outlive the first turn.
	startCtx, cancelStart := context.WithCancel(context.Background())
	stopWatch := context.AfterFunc(ctx, cancelStart)
	spawned, err := p.spawn(startCtx, spec)
	stopWatch()
	if err != nil {
		cancelStart()
		return nil, err
	}
	if ctx.Err() != nil {
		if spawned.cleanup != nil {
			spawned.cleanup()
		}
		cancelStart()
		return nil, ctx.Err()
	}
	cancelStart()

	if spawned == nil || spawned.cmd == nil {
		if spawned != nil && spawned.cleanup != nil {
			spawned.cleanup()
		}
		return nil, errors.New("worker launcher returned nil command")
	}
	cleanup := spawned.cleanup
	if cleanup == nil {
		cleanup = func() {}
	}
	cmd := spawned.cmd
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("attach Grok stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("attach Grok stderr: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("attach Grok stdin: %w", err)
	}
	cmd.Dir = spec.Workspace
	process.ConfigureGroup(cmd)
	if err := cmd.Start(); err != nil {
		cleanup()
		return nil, fmt.Errorf("start Grok Build: %w", err)
	}

	wClient := &workerACPClient{}
	gatedStdout := &gatedReader{r: stdout, ready: make(chan struct{})}
	conn := acp.NewClientSideConnection(wClient, stdin, gatedStdout)
	conn.SetLogger(slog.New(slog.DiscardHandler))
	close(gatedStdout.ready)

	w := &pooledWorker{
		key:                 key,
		cmd:                 cmd,
		stdin:               stdin,
		conn:                conn,
		client:              wClient,
		control:             spawned.control,
		cleanup:             cleanup,
		builtinMCPURL:       strings.TrimSpace(spawned.builtinMCPURL),
		stderrDone:          make(chan struct{}),
		exited:              make(chan struct{}),
		activeProvider:      strings.TrimSpace(spec.Provider),
		configuredProvider:  spawned.provider,
		providerFingerprint: providerRuntimeFingerprint(spawned.provider),
		defaultModel:        stripOneM(spawned.defaultModel),
		defaultEffort:       spawned.defaultEffort,
		loadedSessions:      make(map[acp.SessionId]bool),
		staleSessions:       make(map[acp.SessionId]bool),
		sessionConfigOpts:   make(map[acp.SessionId][]acp.SessionConfigOption),
		sessionModes:        make(map[acp.SessionId]string),
		sessionWindows:      make(map[acp.SessionId]int64),
		sessionModels:       make(map[acp.SessionId]string),
		sessionEfforts:      make(map[acp.SessionId]string),
	}

	go func() {
		defer close(w.stderrDone)
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 8<<10), 1<<20)
		for scanner.Scan() {
			if line := strings.TrimRight(scanner.Text(), "\r"); line != "" {
				w.appendStderrLine(line)
			}
		}
		_, _ = io.Copy(io.Discard, stderr)
	}()

	go func() {
		waitErr := cmd.Wait()
		w.reapedMu.Lock()
		w.reaped = true
		w.waitErr = waitErr
		w.reapedMu.Unlock()
		close(w.exited)
	}()

	initCtx, cancelInit := context.WithTimeout(ctx, workerSetupTimeout)
	defer cancelInit()

	info, err := conn.Initialize(initCtx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
	if err != nil {
		stderrMsg := w.stderrSnapshot()
		w.close()
		if stderrMsg != "" && !strings.Contains(err.Error(), stderrMsg) {
			return nil, fmt.Errorf("initialize Grok Build ACP: %s: %w", stderrMsg, err)
		}
		return nil, fmt.Errorf("initialize Grok Build ACP: %w", err)
	}
	if info.ProtocolVersion != acp.ProtocolVersionNumber {
		w.close()
		return nil, fmt.Errorf("unsupported Grok Build ACP protocol version %d", info.ProtocolVersion)
	}
	w.initInfo = info
	w.slashCommands = slashCommandsFromInitMeta(info.Meta)

	if (hasNonEmptyEnv(cmd.Env, "GBX_XAI_API_KEY") || hasNonEmptyEnv(cmd.Env, "XAI_API_KEY")) && supportsAPIKeyAuth(info.AuthMethods) {
		if _, err := conn.Authenticate(initCtx, acp.AuthenticateRequest{
			MethodId: "xai.api_key",
			Meta:     map[string]any{"headless": true},
		}); err != nil {
			w.close()
			return nil, fmt.Errorf("authenticate Grok Build runtime: %w", err)
		}
	}
	if spec.onRuntimeCatalog != nil && len(spawned.catalogModels) > 0 && !isNativeProvider(spec.Provider) {
		spec.onRuntimeCatalog(strings.TrimSpace(spec.Provider), spawned.catalogModels, spawned.catalogLabels, spawned.catalogDetails)
	}
	return w, nil
}

func (p *workerPool) acquire(ctx context.Context, spec LaunchSpec, desiredSessionID acp.SessionId) (*pooledWorker, bool, error) {
	key := p.keyFor(spec)
	provName := strings.TrimSpace(spec.Provider)
	now := time.Now()

	var toClose []*pooledWorker
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, false, ErrClosing
	}
	// Sweep dead or idle-expired workers first.
	kept := p.workers[:0]
	for _, w := range p.workers {
		if !w.busy && (w.retired || !w.alive() || now.Sub(w.lastUsed) > p.idleTTL) {
			w.retired = true
			w.stopIdleTimerLocked()
			toClose = append(toClose, w)
			continue
		}
		kept = append(kept, w)
	}
	p.workers = kept

	var (
		best         *pooledWorker
		bestPriority int
	)
	for _, w := range p.workers {
		if w.busy || w.retired || w.key != key || !w.alive() {
			continue
		}
		if desiredSessionID != "" && w.staleSessions[desiredSessionID] {
			continue
		}
		if w.globalGen != p.globalGen {
			continue
		}
		if key.managed && w.activeProvider == provName && w.providerGen != p.providerGen[provName] {
			continue
		}
		priority := 1 // Same pool key (managed hot-switch candidate or native reuse)
		if w.activeProvider == provName {
			priority = 2 // Same provider already warm
		}
		if desiredSessionID != "" && w.loadedSessions[desiredSessionID] {
			priority = 3 // Exact ACP session already loaded & warm
		}
		if best == nil || priority > bestPriority || (priority == bestPriority && w.lastUsed.After(best.lastUsed)) {
			best = w
			bestPriority = priority
		}
	}
	if best != nil {
		best.stopIdleTimerLocked()
		best.busy = true
		best.lastUsed = now
		p.mu.Unlock()
		closeWorkers(toClose)
		return best, true, nil
	}
	startGlobalGen := p.globalGen
	startProvGen := p.providerGen[provName]
	p.mu.Unlock()
	closeWorkers(toClose)

	w, err := p.startWorker(ctx, key, spec)
	if err != nil {
		return nil, false, err
	}

	var evicted []*pooledWorker
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		w.close()
		return nil, false, ErrClosing
	}
	w.busy = true
	w.lastUsed = time.Now()
	w.globalGen = startGlobalGen
	w.providerGen = startProvGen
	if p.globalGen != startGlobalGen || p.providerGen[provName] != startProvGen {
		w.retired = true
	}
	p.workers = append(p.workers, w)

	// Enforce bounded pool size by evicting oldest idle workers.
	for len(p.workers) > p.maxSize {
		oldestIdx := -1
		for i, candidate := range p.workers {
			if candidate == w || candidate.busy {
				continue
			}
			if oldestIdx == -1 || candidate.lastUsed.Before(p.workers[oldestIdx].lastUsed) {
				oldestIdx = i
			}
		}
		if oldestIdx == -1 {
			break
		}
		drop := p.workers[oldestIdx]
		drop.retired = true
		drop.stopIdleTimerLocked()
		p.workers = append(p.workers[:oldestIdx], p.workers[oldestIdx+1:]...)
		evicted = append(evicted, drop)
	}
	p.mu.Unlock()
	closeWorkers(evicted)
	return w, false, nil
}

func (p *workerPool) release(w *pooledWorker, discard bool) {
	if w == nil {
		return
	}
	if w.client != nil {
		w.client.setActive(nil)
	}
	if p == nil {
		w.close()
		return
	}
	var shouldClose bool
	p.mu.Lock()
	w.busy = false
	w.lastUsed = time.Now()
	provGenStale := w.key.managed && w.providerGen != p.providerGen[w.activeProvider]
	if discard || w.retired || p.closed || !w.alive() || w.globalGen != p.globalGen || provGenStale {
		w.retired = true
		w.stopIdleTimerLocked()
		p.removeWorkerLocked(w)
		shouldClose = true
	} else {
		w.stopIdleTimerLocked()
		w.idleTimer = time.AfterFunc(p.idleTTL, func() {
			p.evictIfIdle(w)
		})
	}
	p.mu.Unlock()
	if shouldClose {
		w.close()
	}
}

func (p *workerPool) removeWorkerLocked(target *pooledWorker) {
	for i, w := range p.workers {
		if w == target {
			p.workers = append(p.workers[:i], p.workers[i+1:]...)
			return
		}
	}
}

func (p *workerPool) evictIfIdle(w *pooledWorker) {
	if p == nil || w == nil {
		return
	}
	var shouldClose bool
	p.mu.Lock()
	if !w.busy && !w.retired && (!w.alive() || time.Since(w.lastUsed) >= p.idleTTL) {
		for _, candidate := range p.workers {
			if candidate == w {
				w.retired = true
				w.idleTimer = nil
				p.removeWorkerLocked(w)
				shouldClose = true
				break
			}
		}
	}
	p.mu.Unlock()
	if shouldClose {
		w.close()
	}
}

func (p *workerPool) markSessionLoaded(w *pooledWorker, sessionID acp.SessionId) {
	if p == nil || w == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	w.loadedSessions[sessionID] = true
	delete(w.staleSessions, sessionID)
	for _, other := range p.workers {
		if other == w {
			continue
		}
		if other.loadedSessions[sessionID] {
			delete(other.loadedSessions, sessionID)
			other.staleSessions[sessionID] = true
		}
	}
	p.mu.Unlock()
}

func (p *workerPool) hasLoadedSession(w *pooledWorker, sessionID acp.SessionId) bool {
	if p == nil || w == nil || sessionID == "" {
		return false
	}
	p.mu.Lock()
	loaded := w.loadedSessions[sessionID]
	p.mu.Unlock()
	return loaded
}

func (p *workerPool) workerActiveProvider(w *pooledWorker) string {
	if p == nil || w == nil {
		return ""
	}
	p.mu.Lock()
	prov := w.activeProvider
	p.mu.Unlock()
	return prov
}

func (p *workerPool) setWorkerActiveProvider(w *pooledWorker, provName string) {
	if p == nil || w == nil {
		return
	}
	p.mu.Lock()
	w.activeProvider = provName
	w.providerGen = p.providerGen[provName]
	p.mu.Unlock()
}

func (p *workerPool) InvalidateProvider(name string) {
	if p == nil || strings.TrimSpace(name) == "" {
		return
	}
	name = strings.TrimSpace(name)
	var toClose []*pooledWorker
	p.mu.Lock()
	if p.providerGen == nil {
		p.providerGen = make(map[string]uint64)
	}
	p.providerGen[name]++
	kept := p.workers[:0]
	for _, w := range p.workers {
		if w.key.managed && w.activeProvider == name {
			w.retired = true
			if !w.busy {
				w.stopIdleTimerLocked()
				toClose = append(toClose, w)
				continue
			}
		}
		kept = append(kept, w)
	}
	p.workers = kept
	p.mu.Unlock()
	closeWorkers(toClose)
}

func (p *workerPool) InvalidateAll() {
	if p == nil {
		return
	}
	var toClose []*pooledWorker
	p.mu.Lock()
	p.globalGen++
	kept := p.workers[:0]
	for _, w := range p.workers {
		w.retired = true
		if !w.busy {
			w.stopIdleTimerLocked()
			toClose = append(toClose, w)
			continue
		}
		kept = append(kept, w)
	}
	p.workers = kept
	p.mu.Unlock()
	closeWorkers(toClose)
}

func (p *workerPool) MarkMCPDirty(workspace string) {
	if p == nil {
		return
	}
	cleanWS := strings.TrimSpace(workspace)
	if cleanWS != "" {
		cleanWS = filepath.Clean(cleanWS)
	}
	p.mu.Lock()
	for _, w := range p.workers {
		if cleanWS == "" || w.key.workspace == cleanWS {
			w.mcpDirty = true
		}
	}
	p.mu.Unlock()
}

// ActiveControlGateway returns a live ControlGateway currently serving
// providerName (or the most recently active managed gateway when providerName
// is empty).
func (p *workerPool) ActiveControlGateway(providerName string) *groklaunch.ControlGateway {
	if p == nil {
		return nil
	}
	target := strings.TrimSpace(providerName)
	p.mu.Lock()
	defer p.mu.Unlock()
	var best *pooledWorker
	for _, w := range p.workers {
		if w.retired || w.control == nil || !w.alive() {
			continue
		}
		activeProv, _, _ := w.control.ActiveState()
		if activeProv == "" {
			activeProv = w.activeProvider
		}
		if target != "" && activeProv != target {
			continue
		}
		if best == nil || w.lastUsed.After(best.lastUsed) {
			best = w
		}
	}
	if best == nil {
		return nil
	}
	return best.control
}

// Close shuts down all idle pooled workers immediately and marks active ones to
// close on release.
func (p *workerPool) Close() {
	if p == nil {
		return
	}
	var toClose []*pooledWorker
	p.mu.Lock()
	p.closed = true
	p.globalGen++
	kept := p.workers[:0]
	for _, w := range p.workers {
		w.retired = true
		if !w.busy {
			w.stopIdleTimerLocked()
			toClose = append(toClose, w)
			continue
		}
		kept = append(kept, w)
	}
	p.workers = kept
	p.mu.Unlock()
	closeWorkers(toClose)
}

func (p *workerPool) Size() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.workers)
}

func closeWorkers(workers []*pooledWorker) {
	if len(workers) == 0 {
		return
	}
	if len(workers) == 1 {
		workers[0].close()
		return
	}
	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func(worker *pooledWorker) {
			defer wg.Done()
			worker.close()
		}(w)
	}
	wg.Wait()
}

func (p *workerPool) hotSwitchProvider(ctx context.Context, w *pooledWorker, spec LaunchSpec) (workerHotSwitchResult, error) {
	if p != nil && p.switchProvider != nil {
		return p.switchProvider(ctx, w, spec)
	}
	if w == nil || w.control == nil {
		return workerHotSwitchResult{}, errors.New("worker has no control gateway for provider switch")
	}
	targetProv := strings.TrimSpace(spec.Provider)
	req := groklaunch.SwitchProviderRequest{
		Provider: targetProv,
		Model:    stripOneM(spec.Model),
		Effort:   groklaunch.NormalizeReasoningEffort(spec.Effort),
		Persist:  false,
	}
	swResp, err := w.control.SwitchProvider(ctx, req)
	if err != nil {
		return workerHotSwitchResult{}, err
	}
	models := append([]string(nil), swResp.Models...)
	labels := make(map[string]string, len(swResp.ModelOptions))
	details := make(map[string]protocol.ModelInfo, len(swResp.ModelOptions))
	for _, opt := range swResp.ModelOptions {
		id := strings.TrimSpace(opt.ID)
		if id == "" {
			continue
		}
		if len(models) == 0 {
			models = append(models, id)
		}
		if name := strings.TrimSpace(opt.Name); name != "" && name != id {
			labels[id] = name
		}
		var levels []protocol.ReasoningLevel
		for _, lvl := range opt.EffortLevels {
			if trimmed := strings.TrimSpace(lvl); trimmed != "" {
				levels = append(levels, protocol.ReasoningLevel{
					Effort:      trimmed,
					Description: protocol.EffortDescription(trimmed),
				})
			}
		}
		info := protocol.ModelInfo{
			ID:                    id,
			DisplayName:           strings.TrimSpace(opt.Name),
			ReasoningLevels:       levels,
			DefaultReasoningLevel: strings.TrimSpace(opt.DefaultEffort),
			ReasoningKnown:        true,
			RateUnit:              strings.TrimSpace(opt.RateUnit),
		}
		if opt.RateMultiplier != nil {
			rate := *opt.RateMultiplier
			info.RateMultiplier = &rate
		}
		details[strings.ToLower(id)] = info
	}
	return workerHotSwitchResult{
		defaultModel:   stripOneM(swResp.DefaultModel),
		defaultEffort:  strings.TrimSpace(swResp.Effort),
		allowedModels:  models,
		catalogModels:  models,
		catalogLabels:  labels,
		catalogDetails: details,
	}, nil
}

// spawnPooledWorker prepares a persistent Grok Build ACP worker for Server.
// Managed providers mount a long-lived ControlGateway with /gbx/mcp when
// Computer Use is enabled (zero stdio mcp-server subprocess); native default
// launches keep the stdio fallback.
func (s *Server) spawnPooledWorker(ctx context.Context, spec LaunchSpec) (*spawnedWorker, error) {
	sandbox, err := NormalizeSandbox(spec.Sandbox)
	if err != nil {
		return nil, err
	}
	if spec.sandboxProfile != "" && spec.sandboxProfile != sandboxProfile(spec.Workspace, sandbox) {
		return nil, fmt.Errorf("the conversation's sandbox profile changed; restore its workspace sandbox configuration before continuing")
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("load gbx config: %w", err)
	}
	grokPath, err := groklaunch.LookPathContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("grok CLI not found in PATH: %w", err)
	}
	mode := effectivePermissionMode(spec.PermissionMode)
	name := strings.TrimSpace(spec.Provider)
	isNative := isNativeProvider(name)
	gbxGrokHome, _ := groklaunch.ResolveGBXGrokHome(isNative)

	if isNative {
		if strings.TrimSpace(cfg.LegacyClaudeDefault) != "" {
			return nil, errors.New("the default Claude account has been retired; run gbx use default to select Grok Build's own login, or choose another provider")
		}
		cmd := process.Command(grokPath, buildWorkerArgs(spec)...)
		cmd.Env = groklaunch.WithGrokHome(
			scrubMCPServeEnv(applyComputerUseEnv(applyWorkspaceSandboxEnv(groklaunch.ScrubServeEnv(groklaunch.NativeBrowserEnv(os.Environ(), mode)), spec.Workspace, sandbox), spec.DisableComputerUse)),
			gbxGrokHome,
		)
		return &spawnedWorker{
			cmd:     cmd,
			cleanup: func() {},
		}, nil
	}

	p, ok := cfg.Providers[name]
	if !ok || name == "" {
		return nil, fmt.Errorf("provider %q not found; use gbx ls or gbx set", name)
	}
	p.Name = name
	if err := provider.ValidateRuntime(p); err != nil {
		return nil, err
	}

	var mcpHandler http.Handler
	if s != nil && s.computerUse && !spec.DisableComputerUse {
		cuaSrv, cuaErr := s.getOrCreateMCPCUAServer(s.computerUseBackgroundOnly, s.allowedApps)
		if cuaErr != nil {
			return nil, fmt.Errorf("prepare built-in computer-use MCP server: %w", cuaErr)
		}
		mcpHandler = cuaSrv.HTTPHandler()
	}

	launch, err := groklaunch.PrepareWithOptions(ctx, grokPath, p, groklaunch.PrepareOptions{
		Profile:        gbxGrokHome,
		ResumeCmd:      "gbx",
		EnableControl:  true,
		MCPHandler:     mcpHandler,
		BuiltinMCPName: defaultBuiltinMCPName,
		Browser:        true,
	})
	if err != nil {
		return nil, err
	}

	var (
		catalogModels  []string
		catalogLabels  map[string]string
		catalogDetails map[string]protocol.ModelInfo
	)
	if launch.Session != nil && launch.Session.Runtime != nil {
		rt := launch.Session.Runtime
		catalogModels = rt.Models()
		catalogLabels = rt.ModelDisplayNames()
		catalogDetails = rt.ModelDetails()
	}

	defaultModel := stripOneM(launch.DefaultModel)
	targetModel := stripOneM(spec.Model)
	if targetModel == "" {
		targetModel = defaultModel
	}
	defaultEffort := resolveManagedDefaultEffort(p, targetModel, launch.Session)
	if spec.Effort != "" {
		spec.Effort = clampManagedRequestEffort(p, targetModel, spec.Effort, launch.Session)
	}

	cmd := launch.Command(buildWorkerArgs(spec)...)
	cmd.Env = scrubMCPServeEnv(applyComputerUseEnv(applyWorkspaceSandboxEnv(groklaunch.ScrubServeEnv(cmd.Env), spec.Workspace, sandbox), spec.DisableComputerUse))

	builtinURL := ""
	if launch.Control != nil {
		builtinURL = launch.Control.BuiltinMCPURL()
	}
	return &spawnedWorker{
		cmd:            cmd,
		control:        launch.Control,
		provider:       p,
		defaultModel:   defaultModel,
		defaultEffort:  defaultEffort,
		builtinMCPURL:  builtinURL,
		catalogModels:  catalogModels,
		catalogLabels:  catalogLabels,
		catalogDetails: catalogDetails,
		cleanup:        launch.Close,
	}, nil
}

func (s *Server) workerCUAPolicyKey(spec LaunchSpec) string {
	if s == nil || !s.computerUse || spec.DisableComputerUse {
		return "off"
	}
	return cuaPolicyCacheKey(s.computerUseBackgroundOnly, s.allowedApps)
}

func isWorkerTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{"eof", "broken pipe", "closed pipe", "connection closed", "peer closed", "file already closed"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// launchPooled executes one turn through Runner.workerPool, reusing warm ACP
// workers & sessions, hot-switching managed providers in place via
// ControlGateway.SwitchProvider + _x.ai/gbx/reload_provider_models, and
// transparently respawning with session/load on unexpected worker crash/EOF.
func (t *Timeline) launchPooled(
	r *Runner,
	session *Session,
	entry *turn,
	spec LaunchSpec,
	blocks []acp.ContentBlock,
	ctx context.Context,
	cancel context.CancelFunc,
	relinquish func(),
) error {
	entry.mu.Lock()
	entry.pooled = true
	entry.promptDone = make(chan struct{})
	stopped := entry.cancelRequested
	entry.mu.Unlock()

	if stopped {
		cancel()
		<-r.sem
		_, _ = session.Append(EventResult, ResultPayload{Cancelled: true, Message: "cancelled before it started"})
		_ = session.Touch()
		session.closeAppendFile()
		relinquish()
		return nil
	}

	spec.onRuntimeCatalog = r.OnRuntimeCatalog

	go t.pumpPooled(r, session, entry, spec, blocks, ctx, cancel, relinquish)
	return nil
}

func (t *Timeline) pumpPooled(
	r *Runner,
	session *Session,
	entry *turn,
	spec LaunchSpec,
	blocks []acp.ContentBlock,
	turnCtx context.Context,
	cancel context.CancelFunc,
	relinquish func(),
) {
	defer relinquish()
	defer session.closeAppendFile()
	defer cancel()
	defer func() { <-r.sem }()
	defer entry.markPromptDone()

	turnStart := time.Now()
	cancelled := func() bool {
		entry.mu.Lock()
		defer entry.mu.Unlock()
		return entry.cancelRequested
	}

	var (
		promptResp    acp.PromptResponse
		fallbackUsage func() Usage
		sessionCost   float64
		stderrMsg     string
		runErr        error
	)

	for attempt := 0; attempt < 2; attempt++ {
		if cancelled() {
			runErr = nil
			break
		}
		if attempt > 0 && strings.TrimSpace(spec.Resume) == "" {
			if saved := strings.TrimSpace(session.Meta().AgentSessionID); saved != "" {
				spec.Resume = saved
			}
		}
		desiredSessionID := acp.SessionId(strings.TrimSpace(spec.Resume))

		w, reused, acqErr := r.workerPool.acquire(turnCtx, spec, desiredSessionID)
		if acqErr != nil {
			if cancelled() {
				runErr = nil
				break
			}
			runErr = acqErr
			break
		}

		if cancelled() {
			r.workerPool.release(w, false)
			runErr = nil
			break
		}

		w.clearStderr()
		mode := effectivePermissionMode(spec.PermissionMode)
		client := newACPTurnClient(r, session, entry, spec.Workspace, spec.Model, mode)
		w.client.setActive(client)

		entry.mu.Lock()
		entry.conn = w.conn
		entry.cmd = w.cmd
		entry.sessionID = ""
		entry.forceKill = func() {
			w.closeStdin()
			w.signalInterrupt()
			go func() {
				timer := time.NewTimer(workerCloseGrace)
				defer timer.Stop()
				select {
				case <-w.exited:
				case <-timer.C:
					w.killTree()
				}
			}()
		}
		stoppedNow := entry.cancelRequested
		entry.mu.Unlock()

		if stoppedNow {
			r.workerPool.release(w, false)
			runErr = nil
			break
		}

		if w.control != nil {
			before := usageFromTotals(w.control.UsageSnapshot())
			gw := w.control
			fallbackUsage = func() Usage {
				return subtractUsage(usageFromTotals(gw.UsageSnapshot()), before)
			}
		} else {
			fallbackUsage = nil
		}

		needRespawn, turnPromptResp, turnErr := t.runTurnOnWorker(r, session, entry, w, reused, spec, blocks, client, desiredSessionID)
		sessionCost = client.sessionCostUSD()
		promptResp = turnPromptResp
		runErr = turnErr

		entry.mu.Lock()
		wasKilled := entry.workerKilled
		entry.forceKill = nil
		entry.mu.Unlock()

		if !w.alive() || isWorkerTransportError(turnErr) {
			// Give the reaper a tiny window so stderr finishes flushing for diagnostics.
			select {
			case <-w.exited:
				select {
				case <-w.stderrDone:
				case <-time.After(100 * time.Millisecond):
				}
			case <-time.After(30 * time.Millisecond):
			}
			stderrMsg = w.stderrSnapshot()
			needRespawn = true
		}

		discard := needRespawn || wasKilled || !w.alive()
		if !discard && len(client.slashCommands()) > 0 {
			w.slashCommands = client.slashCommands()
		}
		r.workerPool.release(w, discard)

		if needRespawn && attempt == 0 && reused && !client.hasEmittedContent() && !cancelled() {
			stderrMsg = ""
			runErr = nil
			continue
		}
		break
	}
	entry.markPromptDone()

	durationMs := time.Since(turnStart).Milliseconds()
	usage := acpTurnUsage(promptResp.Usage, fallbackUsage, sessionCost, durationMs)
	stopped := cancelled() || promptResp.StopReason == acp.StopReasonCancelled

	result := ResultPayload{
		Usage:        usage,
		Cancelled:    stopped,
		Subscription: entry.subscription,
	}
	switch {
	case stopped:
		// User-cancelled turn is not an error.
	case runErr != nil:
		result.IsError = true
		errText := strings.TrimSpace(runErr.Error())
		if stderrMsg != "" && !strings.Contains(errText, stderrMsg) {
			errText = stderrMsg + "\n" + errText
		} else if stderrMsg != "" {
			errText = stderrMsg
		}
		errText = truncateRunes(redactSecrets(errText), 4000)
		_, _ = session.Append(EventError, ErrorPayload{Message: errText})
		result.Message = truncateRunes(errText, SummaryLimit)
	case promptResp.StopReason == acp.StopReasonRefusal:
		result.IsError = true
		result.Message = "refusal"
	default:
		if promptResp.StopReason != "" && promptResp.StopReason != acp.StopReasonEndTurn {
			result.Message = string(promptResp.StopReason)
		}
	}

	_, _ = session.UpdateMeta(func(meta *Meta) {
		turn := meta.recordTurn(result.Usage)
		result.TurnUsage = &turn
	})
	_, _ = session.Append(EventResult, result)
	entry.endOnce.Do(func() { close(entry.ended) })
	_ = session.Touch()
}

func (t *Timeline) runTurnOnWorker(
	r *Runner,
	session *Session,
	entry *turn,
	w *pooledWorker,
	reused bool,
	spec LaunchSpec,
	blocks []acp.ContentBlock,
	client *acpTurnClient,
	desiredSessionID acp.SessionId,
) (needRespawn bool, resp acp.PromptResponse, err error) {
	setupCtx, stopSetup := context.WithTimeout(context.Background(), workerSetupTimeout)
	defer stopSetup()
	go func() {
		select {
		case <-entry.abort:
			stopSetup()
		case <-setupCtx.Done():
		}
	}()

	mode := effectivePermissionMode(spec.PermissionMode)
	targetProv := strings.TrimSpace(spec.Provider)
	activeProv := r.workerPool.workerActiveProvider(w)
	providerSwitched := false

	// Managed -> managed provider hot-switch in place without respawning worker.
	// Also detects out-of-band ~/.gbx/config.yaml edits for the same provider.
	configChanged := false
	if reused && w.key.managed && targetProv != "" && targetProv == activeProv && w.control != nil {
		if cfg, cfgErr := config.Load(); cfgErr == nil {
			if cp, ok := cfg.Providers[targetProv]; ok {
				cp.Name = targetProv
				if providerRuntimeFingerprint(cp) != w.providerFingerprint {
					configChanged = true
				}
			}
		}
	}
	if reused && w.key.managed && targetProv != "" && (targetProv != activeProv || configChanged) {
		swRes, swErr := r.workerPool.hotSwitchProvider(setupCtx, w, spec)
		if swErr != nil {
			return false, acp.PromptResponse{}, fmt.Errorf("switch provider to %q: %w", targetProv, swErr)
		}
		reloadParams := map[string]any{}
		if desiredSessionID != "" && r.workerPool.hasLoadedSession(w, desiredSessionID) {
			reloadParams["session_id"] = string(desiredSessionID)
		}
		if swRes.defaultModel != "" {
			reloadParams["default_model"] = swRes.defaultModel
		}
		if len(swRes.allowedModels) > 0 {
			reloadParams["allowed_models"] = swRes.allowedModels
		}
		reqModel := stripOneM(spec.Model)
		if reqModel == "" {
			reqModel = swRes.defaultModel
		}
		if reqModel != "" {
			reloadParams["model"] = reqModel
		}
		reqEffort := groklaunch.NormalizeReasoningEffort(spec.Effort)
		if reqEffort == "" {
			reqEffort = swRes.defaultEffort
		}
		if reqEffort != "" {
			reloadParams["effort"] = reqEffort
		}

		reloadCtx, cancelReload := context.WithTimeout(setupCtx, workerHotReloadTimeout)
		_, reloadErr := w.conn.CallExtension(reloadCtx, "_x.ai/gbx/reload_provider_models", reloadParams)
		cancelReload()
		if reloadErr != nil {
			// Worker either does not implement x.ai/gbx/reload_provider_models
			// (e.g. legacy stock grok) or dropped its connection: discard and
			// respawn cleanly with transparent session/load recovery.
			return true, acp.PromptResponse{}, fmt.Errorf("reload provider models on warm worker: %w", reloadErr)
		}
		r.workerPool.setWorkerActiveProvider(w, targetProv)
		w.defaultModel = swRes.defaultModel
		w.defaultEffort = swRes.defaultEffort
		if cfg, cfgErr := config.Load(); cfgErr == nil {
			if cp, ok := cfg.Providers[targetProv]; ok {
				cp.Name = targetProv
				w.configuredProvider = cp
				w.providerFingerprint = providerRuntimeFingerprint(cp)
			}
		}
		clear(w.sessionConfigOpts)
		clear(w.sessionModels)
		clear(w.sessionEfforts)
		if spec.onRuntimeCatalog != nil && len(swRes.catalogModels) > 0 {
			spec.onRuntimeCatalog(targetProv, swRes.catalogModels, swRes.catalogLabels, swRes.catalogDetails)
		}
		providerSwitched = true
	}

	// Best-effort in-place MCP reload when /api/mcp mutated workspace connectors.
	r.workerPool.mu.Lock()
	mcpDirty := w.mcpDirty
	w.mcpDirty = false
	r.workerPool.mu.Unlock()
	if reused && mcpDirty {
		mcpParams := map[string]any{}
		if desiredSessionID != "" {
			mcpParams["session_id"] = string(desiredSessionID)
		}
		reloadCtx, cancelReload := context.WithTimeout(setupCtx, 5*time.Second)
		_, _ = w.conn.CallExtension(reloadCtx, "_x.ai/gbx/reload_mcp", mcpParams)
		cancelReload()
	}

	// Built-in Computer Use rides on ControlGateway (/gbx/mcp) for managed
	// workers; pass ACP McpServers only when no HTTP built-in MCP URL is mounted
	// (native/stock grok fallback or non-CUA custom servers).
	mcpServers := spec.MCPServers
	if w.builtinMCPURL != "" {
		mcpServers = []acp.McpServer{}
	} else if mcpServers == nil {
		mcpServers = []acp.McpServer{}
	}

	var (
		sessionID     acp.SessionId
		configOptions []acp.SessionConfigOption
		warmHit       bool
		resumed       = desiredSessionID != ""
	)

	switch {
	case resumed && r.workerPool.hasLoadedSession(w, desiredSessionID):
		warmHit = true
		sessionID = desiredSessionID
		configOptions = w.sessionConfigOpts[sessionID]
		client.setSession(sessionID, false)
		client.seedSlashCommands(w.slashCommands)
		client.setMCPServers(w.mcpServers)
		if win := w.sessionWindows[sessionID]; win > 0 {
			client.setContextWindow(win)
		}

	case resumed:
		if !w.initInfo.AgentCapabilities.LoadSession {
			return false, acp.PromptResponse{}, errors.New("installed Grok Build does not support ACP session loading")
		}
		sessionID = desiredSessionID
		client.setSession(sessionID, true)
		client.seedSlashCommands(w.slashCommands)
		loaded, loadErr := w.conn.LoadSession(setupCtx, acp.LoadSessionRequest{
			SessionId:  sessionID,
			Cwd:        spec.Workspace,
			McpServers: mcpServers,
			Meta:       sessionMetaForMode(mode),
		})
		client.setLoading(false)
		if loadErr != nil {
			return isWorkerTransportError(loadErr) || !w.alive(), acp.PromptResponse{}, fmt.Errorf("load Grok Build session: %w", loadErr)
		}
		configOptions = loaded.ConfigOptions
		r.workerPool.markSessionLoaded(w, sessionID)

	default:
		client.seedSlashCommands(w.slashCommands)
		created, createErr := w.conn.NewSession(setupCtx, acp.NewSessionRequest{
			Cwd:        spec.Workspace,
			McpServers: mcpServers,
			Meta:       sessionMetaForMode(mode),
		})
		if createErr != nil {
			return isWorkerTransportError(createErr) || !w.alive(), acp.PromptResponse{}, fmt.Errorf("open Grok Build session: %w", createErr)
		}
		if created.SessionId == "" {
			return false, acp.PromptResponse{}, errors.New("Grok Build returned an empty session ID")
		}
		sessionID = created.SessionId
		configOptions = created.ConfigOptions
		client.setSession(sessionID, false)
		r.workerPool.markSessionLoaded(w, sessionID)
	}

	targetModel := stripOneM(spec.Model)
	targetEffort := groklaunch.NormalizeReasoningEffort(spec.Effort)
	if w.key.managed {
		if targetModel == "" {
			targetModel = w.defaultModel
		}
		if targetEffort != "" {
			targetEffort = clampManagedRequestEffort(w.configuredProvider, targetModel, targetEffort, nil)
		} else if resumed || providerSwitched {
			targetEffort = w.defaultEffort
		}
	}

	routeChanged := !warmHit || providerSwitched ||
		w.sessionModels[sessionID] != targetModel ||
		w.sessionEfforts[sessionID] != targetEffort
	if routeChanged {
		configOptions = applyACPSessionRoute(setupCtx, w.conn, sessionID, configOptions, targetModel, targetEffort, resumed || warmHit)
		w.sessionConfigOpts[sessionID] = configOptions
		w.sessionModels[sessionID] = targetModel
		w.sessionEfforts[sessionID] = targetEffort
	}

	modeChanged := !warmHit || w.sessionModes[sessionID] != mode
	needWindow := !warmHit || providerSwitched || routeChanged || w.sessionWindows[sessionID] == 0
	needMCPList := !warmHit || mcpDirty || len(w.mcpServers) == 0

	var (
		sessionWindow = w.sessionWindows[sessionID]
		mcpList       = w.mcpServers
		setupWG       sync.WaitGroup
	)
	if needWindow {
		setupWG.Add(1)
		go func() {
			defer setupWG.Done()
			if win := fetchACPSessionWindow(setupCtx, w.conn, sessionID); win > 0 {
				sessionWindow = win
			}
		}()
	}
	if modeChanged {
		setupWG.Add(1)
		go func() {
			defer setupWG.Done()
			applyACPSessionMode(setupCtx, w.conn, sessionID, mode)
		}()
	}
	if needMCPList {
		setupWG.Add(1)
		go func() {
			defer setupWG.Done()
			mcpList = fetchSessionMCPServers(setupCtx, w.conn, sessionID, spec.Workspace, w.initInfo.Meta)
		}()
	}
	setupWG.Wait()

	if modeChanged {
		w.sessionModes[sessionID] = mode
	}
	if sessionWindow > 0 {
		w.sessionWindows[sessionID] = sessionWindow
		client.setContextWindow(sessionWindow)
	}
	if needMCPList {
		w.mcpServers = mcpList
		client.setMCPServers(mcpList)
	}

	entry.mu.Lock()
	entry.sessionID = sessionID
	stoppedNow := entry.cancelRequested
	entry.mu.Unlock()

	initModel := stripOneM(spec.Model)
	if initModel == "" {
		initModel = targetModel
	}
	initPayload := InitPayload{
		SessionID:     string(sessionID),
		Model:         initModel,
		Cwd:           spec.Workspace,
		SlashCommands: client.slashCommands(),
		MCPServers:    mcpList,
	}
	r.remember(initPayload)
	_, _ = session.UpdateMeta(func(meta *Meta) {
		if meta.AgentSessionID == "" {
			meta.AgentSessionID = string(sessionID)
		}
	})
	_, _ = session.Append(EventInit, initPayload)

	if stoppedNow {
		return false, acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}

	promptCtx, stopPrompt := context.WithCancel(context.Background())
	defer stopPrompt()
	go func() {
		select {
		case <-entry.abort:
			timer := time.NewTimer(workerCancelGrace + 500*time.Millisecond)
			defer timer.Stop()
			select {
			case <-promptCtx.Done():
			case <-timer.C:
				stopPrompt()
			}
		case <-promptCtx.Done():
		}
	}()

	promptResp, promptErr := w.conn.Prompt(promptCtx, acp.PromptRequest{
		SessionId: sessionID,
		Prompt:    blocks,
	})
	if promptErr != nil {
		return isWorkerTransportError(promptErr) || !w.alive(), acp.PromptResponse{}, promptErr
	}
	return false, promptResp, nil
}
