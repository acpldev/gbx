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
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/process"
	"github.com/acpldev/gbx/internal/provider"
	"github.com/spf13/cobra"
)

const (
	acpModeDefault = "default"
	acpModeAuto    = "auto"
	acpModePlan    = "plan"
	acpModeYOLO    = "bypassPermissions"

	acpModeConfigID     = "mode"
	acpProviderConfigID = "provider"

	// ACP extension methods carry a leading "_" on the JSON-RPC wire (which
	// agent-client-protocol strips before routing to Agent::ext_method).
	acpExtReloadProviderModels = "_x.ai/gbx/reload_provider_models"
	acpExtReloadMCP            = "_x.ai/gbx/reload_mcp"
	acpExtUsage                = "_x.ai/gbx/usage"

	acpRPCMethodNotFound = -32601
)

// acpProviderSwitcher abstracts ControlGateway.SwitchProvider for zero-restart
// live provider hot-switching and isolated tests.
type acpProviderSwitcher interface {
	SwitchProvider(ctx context.Context, req groklaunch.SwitchProviderRequest) (*groklaunch.SwitchProviderResponse, error)
}

type acpOptions struct {
	id             string
	providerName   string
	mode           string
	model          string
	effort         string
	noLeader       bool
	sharedSessions bool
	logFile        string
	debugLog       string
}

func newACPCommand() *cobra.Command {
	opts := &acpOptions{}
	cmd := &cobra.Command{
		Use:   "acp [flags]",
		Short: acpLocaleT("作为 ACP stdio 代理启动 Grok Build（支持 --id 实例控制、热刷新与日志）", "Run Grok Build as an ACP stdio proxy with instance control, live reload, and diagnostics"),
		Long: acpLocaleT(`通过标准输入输出（stdio）以 ACP 协议代理启动 Grok Build，供 JetBrains GoLand/IDEA、Zed 等支持 ACP 的编辑器接入。

除了注入 gbx 的 Provider、模型与代理环境外，还会自动补齐标准 ACP Session Mode（Default mode / Auto Edit / Plan / YOLO），并在会话内支持实时切换权限模式而无需重启进程。

通过 --id 为实例命名后，可在后台终端随时查询状态、热刷新配置、重启进程或查看日志：
  • 控制端点：仅监听 127.0.0.1 随机端口（Bearer Token 鉴权），元数据写入 ~/.gbx/run/acp/<id>.json
  • 诊断日志：默认写入 ~/.gbx/logs/acp/<id>.log（满 5 MiB 自动轮转为 .log.1，不记录密钥与提示词）
  • 热刷新（reload）：不断开 IDE 连接，重建底层 grok worker 与代理运行时，自动恢复活跃会话与 MCP`, `Run Grok Build over ACP stdio for editors such as JetBrains GoLand/IDEA and Zed.

In addition to injecting gbx provider, model, and proxy settings, gbx acp exposes standard ACP Session Modes (Default mode / Auto Edit / Plan / YOLO) and enforces live permission mode switches without restarting the worker.

Pass --id to name an instance for background control and diagnostics from any terminal:
  • Control endpoint: loopback 127.0.0.1 with per-instance Bearer token (~/.gbx/run/acp/<id>.json)
  • Diagnostic logs:  ~/.gbx/logs/acp/<id>.log (auto-rotates at 5 MiB; never logs secrets or prompts)
  • Live reload:      rebuilds grok worker & proxy without dropping IDE stdio, restoring active sessions & MCP`),
		Example: acpLocaleT(`  gbx acp --id goland                    # 以 ID "goland" 启动 ACP 代理（自动写诊断日志）
  gbx acp --id goland --mode yolo        # 默认以 YOLO 模式启动（仍可在 IDE 中实时切换）
  gbx acp --id goland -p my-provider     # 指定 Provider 启动 ACP 代理
  gbx acp ls                             # 列出所有运行中的 ACP 实例及日志路径
  gbx acp reload goland                  # 不断连热刷新配置、Provider、MCP、skills 与后端进程
  gbx acp reload goland -p other         # 不断连原地切换到另一个 Provider
  gbx acp restart goland                 # 强制重建底层 grok worker（不断开 IDE）
  gbx acp restart goland --exit          # 优雅退出代理进程，让 IDE 自动拉起升级后的新版 gbx
  gbx acp logs goland -f                 # 实时追踪诊断日志`, `  gbx acp --id goland                    # Start ACP proxy named "goland" (writes diagnostic logs)
  gbx acp --id goland --mode yolo        # Start in YOLO mode by default (switchable live in IDE)
  gbx acp --id goland -p my-provider     # Start ACP proxy with a specific provider
  gbx acp ls                             # List all running ACP instances and log paths
  gbx acp reload goland                  # Hot-reload config, provider, MCP, skills, and worker without dropping IDE stdio
  gbx acp reload goland -p other         # Switch a running instance to another provider in place
  gbx acp restart goland                 # Rebuild the underlying grok worker without disconnecting the IDE
  gbx acp restart goland --exit          # Gracefully exit so the IDE respawns an upgraded gbx binary
  gbx acp logs goland -f                 # Follow instance diagnostic logs`),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runACPCommand(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVar(&opts.id, "id", "", acpLocaleT("为当前 ACP 实例指定名称（也可通过 GBX_ACP_ID 设置，便于 gbx acp reload/restart/logs 管理）", "Instance ID for this ACP proxy (or set GBX_ACP_ID; used by gbx acp ls/reload/restart/logs)"))
	cmd.Flags().StringVarP(&opts.providerName, "provider", "p", "", acpLocaleT("使用的 Provider 名称（默认跟随当前激活 Provider）", "Provider name to use (defaults to active provider)"))
	cmd.Flags().StringVar(&opts.mode, "mode", "", acpLocaleT("初始 Session Mode：default | auto | plan | yolo", "Initial Session Mode: default | auto | plan | yolo"))
	cmd.Flags().StringVarP(&opts.model, "model", "m", "", acpLocaleT("指定默认模型 ID", "Default model ID to pass to Grok Build"))
	cmd.Flags().StringVar(&opts.effort, "effort", "", acpLocaleT("指定默认推理强度（none|minimal|low|medium|high|xhigh|max）", "Default reasoning effort (none|minimal|low|medium|high|xhigh|max)"))
	cmd.Flags().BoolVar(&opts.noLeader, "no-leader", true, acpLocaleT("向 grok agent 传递 --no-leader，隔离独立进程（默认开启，可设 --no-leader=false 关闭）", "Pass --no-leader to grok agent for an isolated process (default true; pass --no-leader=false to disable)"))
	cmd.Flags().BoolVar(&opts.sharedSessions, "shared-sessions", false, acpLocaleT("与独立 grok / IDE 内置 Grok ACP 共享 ~/.grok 会话历史（默认关闭，使用 ~/.gbx/sessions 统一存放 gbx 会话以避免 GoLand 等 IDE 中出现重复会话）", "Share ~/.grok session history with standalone grok / IDE built-in Grok ACP (default false; stores gbx sessions under ~/.gbx/sessions to avoid duplicate chats in JetBrains/Zed)"))
	cmd.Flags().StringVar(&opts.logFile, "log-file", "", acpLocaleT("诊断日志文件路径（也可设 GBX_ACP_LOG_FILE；默认写入 ~/.gbx/logs/acp/<id>.log）", "Diagnostic log file path (or set GBX_ACP_LOG_FILE; defaults to ~/.gbx/logs/acp/<id>.log)"))
	cmd.Flags().StringVar(&opts.debugLog, "debug-log", "", acpLocaleT("将 ACP 关键协议帧写入指定日志文件（也可通过 GBX_ACP_DEBUG_LOG 设置）", "Write key ACP JSON-RPC frames to a debug log file (or set GBX_ACP_DEBUG_LOG)"))

	cmd.AddCommand(
		newACPLSCommand(),
		newACPReloadCommand(false),
		newACPReloadCommand(true),
		newACPLogsCommand(),
	)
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

func startGrokACPWorker(ctx context.Context, opts *acpOptions, logger *acpLogger) (*acpWorker, error) {
	grokArgs := buildACPGrokArgs(opts)
	prep, err := prepareGrokACP(ctx, opts.providerName, grokArgs, opts.sharedSessions)
	if err != nil {
		return nil, err
	}

	cmd := prep.cmd
	agentIn, err := cmd.StdinPipe()
	if err != nil {
		prep.cleanup()
		return nil, fmt.Errorf("open agent stdin: %w", err)
	}
	agentOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = agentIn.Close()
		prep.cleanup()
		return nil, fmt.Errorf("open agent stdout: %w", err)
	}
	cmd.Stderr = newACPWorkerStderrTee(os.Stderr, logger)
	process.ConfigureGroup(cmd)

	if err := cmd.Start(); err != nil {
		_ = agentIn.Close()
		_ = agentOut.Close()
		prep.cleanup()
		return nil, fmt.Errorf("start grok agent stdio: %w", err)
	}

	workerPID := 0
	if cmd.Process != nil {
		workerPID = cmd.Process.Pid
	}
	logger.Infof("started grok worker pid=%d provider=%s managed=%v bypass=%v grok_home=%q args=%v",
		workerPID, prep.providerName, prep.managedProvider, prep.bypassEnabled, prep.grokHome, grokArgs)

	var (
		reapMu   sync.Mutex
		reaped   bool
		waitDone = make(chan error, 1)
		stopOnce sync.Once
	)
	go func() {
		wErr := cmd.Wait()
		reapMu.Lock()
		reaped = true
		reapMu.Unlock()
		waitDone <- wErr
		close(waitDone)
	}()

	w := newACPWorker(agentIn, agentOut, workerPID, prep.providerName, prep.managedProvider, prep.bypassEnabled, func(timeout time.Duration) error {
		var waitErr error
		stopOnce.Do(func() {
			_ = agentIn.Close()
			reapMu.Lock()
			alreadyReaped := reaped
			reapMu.Unlock()
			if !alreadyReaped && cmd.Process != nil {
				_ = cmd.Process.Signal(os.Interrupt)
			}
			if timeout <= 0 {
				timeout = 2 * time.Second
			}
			timer := time.NewTimer(timeout)
			select {
			case waitErr = <-waitDone:
				timer.Stop()
			case <-timer.C:
				reapMu.Lock()
				stillRunning := !reaped
				reapMu.Unlock()
				if stillRunning {
					process.KillTree(cmd)
				}
				waitErr = <-waitDone
			}
			_ = agentOut.Close()
			prep.cleanup()
			logger.Infof("stopped grok worker pid=%d provider=%s wait_err=%v", workerPID, prep.providerName, waitErr)
		})
		return waitErr
	})
	if prep.control != nil {
		w.control = prep.control
	}
	w.waitDone = waitDone
	return w, nil
}

func runACPCommand(ctx context.Context, opts *acpOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	requestedID := strings.TrimSpace(opts.id)
	if requestedID == "" {
		requestedID = strings.TrimSpace(os.Getenv("GBX_ACP_ID"))
	}
	if _, err := validateACPInstanceID(requestedID); err != nil {
		return err
	}
	if strings.TrimSpace(opts.mode) != "" {
		if _, err := resolveACPInitialMode(opts.mode, false); err != nil {
			return err
		}
	}
	if _, err := resolveACPEffort(opts.effort); err != nil {
		return err
	}

	cwd, _ := os.Getwd()
	explicitLogPath := strings.TrimSpace(opts.logFile)
	if explicitLogPath == "" {
		explicitLogPath = strings.TrimSpace(os.Getenv("GBX_ACP_LOG_FILE"))
	}

	runCtx, stopSignals := acpSignalContext(ctx)
	defer stopSignals()
	proxyCtx, cancelProxy := context.WithCancel(runCtx)
	defer cancelProxy()

	// Track live launch options so reload/restart can re-read config or apply overrides.
	var (
		stateMu   sync.Mutex
		curOpts   = *opts
		proxyRef  *acpProxy
		loggerRef *acpLogger
	)

	// Open an early logger if explicit log path was provided; otherwise open
	// ~/.gbx/logs/acp/<resolved-id>.log right after control registration claims the ID.
	var logger *acpLogger
	if explicitLogPath != "" {
		var lerr error
		logger, lerr = openACPLogger(explicitLogPath)
		if lerr != nil {
			fmt.Fprintf(os.Stderr, "gbx acp: open log file %s: %v\n", explicitLogPath, lerr)
		}
	}

	ctrl, ctrlErr := startACPControlServer(requestedID, cwd, explicitLogPath, acpControlHandlers{
		status: func() acpInstanceStatus {
			stateMu.Lock()
			o := curOpts
			p := proxyRef
			l := loggerRef
			stateMu.Unlock()
			var st acpInstanceStatus
			if p != nil {
				st = p.statusSnapshot()
			}
			st.Model = strings.TrimSpace(o.model)
			st.Effort = strings.TrimSpace(o.effort)
			st.SharedSessions = o.sharedSessions
			if l != nil {
				st.LogFile = l.Path()
			}
			return st
		},
		reload: func(opCtx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error) {
			stateMu.Lock()
			nextOpts := curOpts
			p := proxyRef
			l := loggerRef
			stateMu.Unlock()

			if p == nil {
				return acpReloadResponse{}, errors.New("ACP proxy is still starting")
			}
			if req.Provider != "" {
				nextOpts.providerName = req.Provider
			}
			if req.Model != "" {
				nextOpts.model = req.Model
			}
			if req.Effort != "" {
				if _, err := resolveACPEffort(req.Effort); err != nil {
					return acpReloadResponse{}, err
				}
				nextOpts.effort = req.Effort
			}
			if req.Mode != "" {
				if _, err := resolveACPInitialMode(req.Mode, false); err != nil {
					return acpReloadResponse{}, err
				}
				nextOpts.mode = req.Mode
			}

			l.Infof("control %s requested (provider_override=%q model_override=%q effort_override=%q mode_override=%q force=%v)",
				action, req.Provider, req.Model, req.Effort, req.Mode, req.Force)

			var inPlace *acpInPlaceReloadParams
			if action == "reload" && !req.Force {
				if targetProv, bypassMode, cfgErr := resolveACPTargetProvider(nextOpts.providerName); cfgErr == nil && targetProv != "" && !provider.IsDefaultProvider(targetProv) {
					nextMode, _ := resolveACPInitialMode(nextOpts.mode, bypassMode)
					inPlace = &acpInPlaceReloadParams{
						provider:     targetProv,
						model:        strings.TrimSpace(req.Model),
						effort:       normalizeACPEffort(req.Effort),
						mode:         nextMode,
						explicitMode: strings.TrimSpace(req.Mode) != "",
					}
				}
			}

			resp, err := p.reloadOrSwap(opCtx, action, req, inPlace, func(spawnCtx context.Context) (*acpWorker, string, error) {
				w, serr := startGrokACPWorker(spawnCtx, &nextOpts, l)
				if serr != nil {
					return nil, "", serr
				}
				mode, merr := resolveACPInitialMode(nextOpts.mode, w.bypassMode)
				if merr != nil {
					_ = w.stop(2 * time.Second)
					return nil, "", merr
				}
				return w, mode, nil
			})
			if err != nil {
				l.Errorf("control %s failed: %v", action, err)
				return acpReloadResponse{}, err
			}

			stateMu.Lock()
			curOpts = nextOpts
			stateMu.Unlock()
			l.Infof("control %s succeeded: in_place=%v provider=%s->%s worker_pid=%d->%d mode=%s restored_sessions=%d failed_sessions=%d duration=%dms",
				action, resp.InPlace, resp.PreviousProvider, resp.Provider, resp.PreviousWorkerPID, resp.WorkerPID,
				resp.Mode, resp.RestoredSessions, len(resp.FailedSessions), resp.DurationMS)
			return resp, nil
		},
		exit: func(opCtx context.Context, force bool, _ time.Duration) (acpReloadResponse, error) {
			stateMu.Lock()
			p := proxyRef
			l := loggerRef
			stateMu.Unlock()
			if p != nil && !force {
				if err := p.waitIdle(opCtx); err != nil {
					return acpReloadResponse{}, err
				}
			}
			l.Infof("control restart --exit accepted (force=%v); shutting down gbx acp so IDE can respawn", force)
			go func() {
				time.Sleep(100 * time.Millisecond)
				cancelProxy()
			}()
			return acpReloadResponse{Action: "restart", Exiting: true}, nil
		},
	}, logger)
	if ctrlErr != nil {
		fmt.Fprintf(os.Stderr, "gbx acp: start control endpoint: %v\n", ctrlErr)
	} else {
		defer ctrl.Close()
		if logger == nil {
			if logDir, lerr := acpLogDirFunc(); lerr == nil {
				autoLogPath := filepath.Join(logDir, ctrl.record.ID+".log")
				if opened, oerr := openACPLogger(autoLogPath); oerr == nil {
					logger = opened
					ctrl.UpdateLogFile(autoLogPath)
				}
			}
		}
		ctrl.logger = logger
	}
	if logger != nil {
		defer logger.Close()
	}

	stateMu.Lock()
	loggerRef = logger
	stateMu.Unlock()

	instanceID := requestedID
	controlURL := ""
	if ctrl != nil {
		instanceID = ctrl.record.ID
		controlURL = ctrl.record.ControlURL
	}
	logger.Infof("gbx acp starting id=%q pid=%d cwd=%q control=%s provider_flag=%q model=%q effort=%q mode_flag=%q shared_sessions=%v",
		instanceID, os.Getpid(), cwd, controlURL, opts.providerName, opts.model, opts.effort, opts.mode, opts.sharedSessions)

	initialWorker, err := startGrokACPWorker(proxyCtx, opts, logger)
	if err != nil {
		logger.Errorf("initial worker startup failed: %v", err)
		return err
	}

	initialMode, err := resolveACPInitialMode(opts.mode, initialWorker.bypassMode)
	if err != nil {
		_ = initialWorker.stop(2 * time.Second)
		return err
	}

	proxy := newACPProxyWithWorker(os.Stdin, os.Stdout, initialWorker, initialMode)
	proxy.logger = logger
	proxy.onProviderChange = func(nextProv string) {
		stateMu.Lock()
		if curOpts.providerName != "" {
			curOpts.providerName = nextProv
		}
		stateMu.Unlock()
	}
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

	stateMu.Lock()
	proxyRef = proxy
	stateMu.Unlock()

	proxyErr := proxy.run(proxyCtx)

	finalWorker := proxy.currentWorker()
	var waitErr error
	if finalWorker != nil {
		waitErr = finalWorker.stop(2 * time.Second)
	}
	logger.Infof("gbx acp exiting id=%q proxy_err=%v worker_err=%v", instanceID, proxyErr, waitErr)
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
	acpPendingPrompt
)

type acpPendingReq struct {
	kind         acpPendingKind
	sessionID    string
	mode         string
	explicitMode bool
	configID     string
	configValue  string
	cwd          string
	mcpServers   any
	startedAt    time.Time
}

type acpSessionState struct {
	cwd           string
	mcpServers    any
	mode          string
	configOptions []map[string]any
	nativeModeIDs map[string]bool
	nativeModes   bool // true when worker natively advertises all 4 standard ACP modes
	nativeModeOpt bool
}

type acpWorker struct {
	pid        int
	metaMu     sync.RWMutex
	provider   string
	managed    bool
	bypassMode bool
	control    acpProviderSwitcher

	writeMu     sync.Mutex
	in          io.Writer
	inCloser    io.Closer
	closeInOnce sync.Once
	reader      *bufio.Reader

	stopFn       func(timeout time.Duration) error
	waitDone     <-chan error
	pumpDone     chan struct{}
	pumpDoneOnce sync.Once

	replaced atomic.Bool
	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

func newACPWorker(in io.Writer, out io.Reader, pid int, providerName string, managed, bypassMode bool, stopFn func(timeout time.Duration) error) *acpWorker {
	var closer io.Closer
	if c, ok := in.(io.Closer); ok {
		closer = c
	}
	return &acpWorker{
		pid:        pid,
		provider:   providerName,
		managed:    managed,
		bypassMode: bypassMode,
		in:         in,
		inCloser:   closer,
		reader:     bufio.NewReaderSize(out, 64*1024),
		stopFn:     stopFn,
		pumpDone:   make(chan struct{}),
	}
}

func (w *acpWorker) providerName() string {
	if w == nil {
		return ""
	}
	w.metaMu.RLock()
	defer w.metaMu.RUnlock()
	return w.provider
}

func (w *acpWorker) setProviderName(name string) {
	if w == nil {
		return
	}
	w.metaMu.Lock()
	w.provider = name
	w.metaMu.Unlock()
}

func (w *acpWorker) markPumpDone() {
	if w == nil {
		return
	}
	w.pumpDoneOnce.Do(func() {
		if w.pumpDone != nil {
			close(w.pumpDone)
		}
	})
}

func (w *acpWorker) writeLine(line []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if _, err := w.in.Write(line); err != nil {
		return err
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		_, err := w.in.Write([]byte{'\n'})
		return err
	}
	return nil
}

func (w *acpWorker) closeIn() {
	if w == nil {
		return
	}
	w.closeInOnce.Do(func() {
		if w.inCloser != nil {
			_ = w.inCloser.Close()
		}
	})
}

func (w *acpWorker) stop(timeout time.Duration) error {
	if w == nil {
		return nil
	}
	w.cancelMu.Lock()
	cancel := w.cancel
	w.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.closeIn()
	if w.stopFn != nil {
		return w.stopFn(timeout)
	}
	return nil
}

type acpProxy struct {
	defaultMode    string
	autoAuthAPIKey bool

	clientIn  io.Reader
	clientOut io.Writer

	clientWriteMu sync.Mutex
	debugWriteMu  sync.Mutex
	debugOut      io.Writer
	logger        *acpLogger

	swapMu   sync.Mutex
	workerMu sync.RWMutex
	worker   *acpWorker

	runMu       sync.Mutex
	runCtx      context.Context
	runCancel   context.CancelFunc
	workerErrCh chan error
	workerWG    sync.WaitGroup

	mu               sync.Mutex
	initParams       json.RawMessage
	pendingClient    map[string]acpPendingReq
	inFlightPrompts  map[string]string
	idleCh           chan struct{}
	internalIDs      map[string]struct{}
	internalWaiters  map[string]chan acpJSONRPCMessage
	sessions         map[string]*acpSessionState
	reloadCount      int
	lastReloadAt     time.Time
	nextInternal     atomic.Int64
	onProviderChange func(providerName string)
}

func newACPProxy(clientIn io.Reader, clientOut io.Writer, agentIn io.Writer, agentOut io.Reader, defaultMode string) *acpProxy {
	w := newACPWorker(agentIn, agentOut, 0, "", false, false, nil)
	return newACPProxyWithWorker(clientIn, clientOut, w, defaultMode)
}

func newACPProxyWithWorker(clientIn io.Reader, clientOut io.Writer, worker *acpWorker, defaultMode string) *acpProxy {
	mode, ok := normalizeACPMode(defaultMode)
	if !ok {
		mode = acpModeDefault
	}
	idleCh := make(chan struct{})
	close(idleCh)
	p := &acpProxy{
		defaultMode:     mode,
		autoAuthAPIKey:  worker != nil && worker.managed,
		clientIn:        clientIn,
		clientOut:       clientOut,
		worker:          worker,
		workerErrCh:     make(chan error, 4),
		pendingClient:   make(map[string]acpPendingReq),
		inFlightPrompts: make(map[string]string),
		idleCh:          idleCh,
		internalIDs:     make(map[string]struct{}),
		internalWaiters: make(map[string]chan acpJSONRPCMessage),
		sessions:        make(map[string]*acpSessionState),
	}
	return p
}

func (p *acpProxy) currentWorker() *acpWorker {
	p.workerMu.RLock()
	defer p.workerMu.RUnlock()
	return p.worker
}

func (p *acpProxy) statusSnapshot() acpInstanceStatus {
	w := p.currentWorker()
	p.mu.Lock()
	sessionIDs := make([]string, 0, len(p.sessions))
	for sid := range p.sessions {
		sessionIDs = append(sessionIDs, sid)
	}
	st := acpInstanceStatus{
		Mode:            p.defaultMode,
		Sessions:        len(p.sessions),
		SessionIDs:      sessionIDs,
		InFlightPrompts: len(p.inFlightPrompts),
		ReloadCount:     p.reloadCount,
		LastReloadAt:    p.lastReloadAt,
	}
	p.mu.Unlock()
	if w != nil {
		st.WorkerPID = w.pid
		st.Provider = w.providerName()
	}
	return st
}

func (p *acpProxy) markPromptStart(idKey, sessionID string) {
	p.mu.Lock()
	if len(p.inFlightPrompts) == 0 {
		p.idleCh = make(chan struct{})
	}
	p.inFlightPrompts[idKey] = sessionID
	p.mu.Unlock()
}

func (p *acpProxy) markPromptDone(idKey string) {
	p.mu.Lock()
	if _, ok := p.inFlightPrompts[idKey]; ok {
		delete(p.inFlightPrompts, idKey)
		if len(p.inFlightPrompts) == 0 {
			close(p.idleCh)
		}
	}
	p.mu.Unlock()
}

func (p *acpProxy) waitIdle(ctx context.Context) error {
	for {
		p.mu.Lock()
		if len(p.inFlightPrompts) == 0 {
			p.mu.Unlock()
			return nil
		}
		ch := p.idleCh
		p.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return errACPBusyPrompt
		}
	}
}

type acpLineResult struct {
	line []byte
	err  error
}

func startACPLineReaderFromBuf(ctx context.Context, reader *bufio.Reader) <-chan acpLineResult {
	ch := make(chan acpLineResult, 16)
	go func() {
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

func startACPLineReader(ctx context.Context, r io.Reader) <-chan acpLineResult {
	return startACPLineReaderFromBuf(ctx, bufio.NewReaderSize(r, 64*1024))
}

func (p *acpProxy) startWorkerPump(parentCtx context.Context, w *acpWorker) {
	wCtx, wCancel := context.WithCancel(parentCtx)
	w.cancelMu.Lock()
	w.cancel = wCancel
	w.cancelMu.Unlock()

	p.workerWG.Add(1)
	go func() {
		defer p.workerWG.Done()
		defer w.markPumpDone()
		defer wCancel()
		err := p.pumpWorkerToClient(wCtx, w)
		if w.replaced.Load() {
			return
		}
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
			p.logger.Warnf("active worker pid=%d exited with read error: %v", w.pid, err)
		} else if parentCtx.Err() == nil {
			p.logger.Infof("active worker pid=%d closed stdout", w.pid)
		}
		select {
		case p.workerErrCh <- err:
		default:
		}
		p.runMu.Lock()
		cancel := p.runCancel
		p.runMu.Unlock()
		if cancel != nil {
			cancel()
		}
	}()
}

func (p *acpProxy) run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	p.runMu.Lock()
	p.runCtx = runCtx
	p.runCancel = cancel
	p.runMu.Unlock()

	clientErrCh := make(chan error, 1)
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
		err := p.pumpClientToAgent(runCtx)
		if w := p.currentWorker(); w != nil {
			w.closeIn()
		}
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
			cancel()
		} else if runCtx.Err() == nil {
			// Client closed stdin cleanly; give the active worker a bounded
			// window to flush final JSON-RPC responses and close stdout.
			drainTimerMu.Lock()
			if runCtx.Err() == nil {
				drainTimer = time.AfterFunc(2*time.Second, cancel)
			}
			drainTimerMu.Unlock()
		}
		clientErrCh <- err
	}()

	if initial := p.currentWorker(); initial != nil {
		p.startWorkerPump(runCtx, initial)
	}

	var firstErr error
	clientDone := false
	workerDone := false
	for !clientDone || !workerDone {
		select {
		case err := <-clientErrCh:
			clientDone = true
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && firstErr == nil {
				firstErr = err
			}
		case err := <-p.workerErrCh:
			workerDone = true
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && firstErr == nil {
				firstErr = err
			}
		case <-runCtx.Done():
			if !workerDone {
				workerDone = true
			}
		}
	}

	cancel()
	// Wait briefly for replaced/active worker pumps to wind down cleanly.
	doneWG := make(chan struct{})
	go func() {
		p.workerWG.Wait()
		close(doneWG)
	}()
	select {
	case <-doneWG:
	case <-time.After(1 * time.Second):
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
	p.workerMu.RLock()
	w := p.worker
	p.workerMu.RUnlock()
	if w == nil {
		return errors.New("no active ACP worker")
	}
	return w.writeLine(line)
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

func (p *acpProxy) pumpWorkerToClient(ctx context.Context, w *acpWorker) error {
	ch := startACPLineReaderFromBuf(ctx, w.reader)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res := <-ch:
			if w.replaced.Load() {
				return nil
			}
			if len(res.line) > 0 {
				if handleErr := p.handleAgentLine(w, res.line); handleErr != nil {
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

type acpWarmupSessionResult struct {
	configOptions []map[string]any
	nativeModeIDs map[string]bool
	nativeModes   bool
	nativeModeOpt bool
	mode          string
	restored      bool
}

type acpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func parseACPRPCError(raw json.RawMessage) (acpRPCError, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return acpRPCError{}, false
	}
	var rpcErr acpRPCError
	if err := json.Unmarshal(trimmed, &rpcErr); err != nil {
		return acpRPCError{Message: string(trimmed)}, true
	}
	return rpcErr, true
}

func resolveACPTargetProvider(override string) (providerName string, bypassMode bool, err error) {
	cfg, err := loadGBXConfig()
	if err != nil {
		return "", false, err
	}
	name := strings.TrimSpace(override)
	if name == "" {
		name = strings.TrimSpace(cfg.ActiveProvider)
	}
	return name, cfg.BypassMode, nil
}

type acpInPlaceReloadParams struct {
	provider     string
	model        string
	effort       string
	mode         string
	explicitMode bool
}

func (p *acpProxy) callActiveWorker(ctx context.Context, w *acpWorker, method string, params any) (acpJSONRPCMessage, error) {
	if w == nil {
		return acpJSONRPCMessage{}, errors.New("no active ACP worker")
	}
	id := fmt.Sprintf("gbx-acp-ext-%d", p.nextInternal.Add(1))
	idRaw, _ := json.Marshal(id)
	idKey := string(idRaw)

	respCh := make(chan acpJSONRPCMessage, 1)
	p.mu.Lock()
	p.internalWaiters[idKey] = respCh
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.internalWaiters, idKey)
		p.mu.Unlock()
	}()

	if params == nil {
		params = map[string]any{}
	}
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return acpJSONRPCMessage{}, err
	}
	p.debugf("P->A ext "+method, encoded)
	if err := w.writeLine(encoded); err != nil {
		return acpJSONRPCMessage{}, fmt.Errorf("ext write %s: %w", method, err)
	}

	select {
	case resp := <-respCh:
		return resp, nil
	case <-w.pumpDone:
		select {
		case resp := <-respCh:
			return resp, nil
		default:
			return acpJSONRPCMessage{}, fmt.Errorf("worker exited before responding to %s", method)
		}
	case <-ctx.Done():
		return acpJSONRPCMessage{}, fmt.Errorf("ext %s timed out: %w", method, ctx.Err())
	}
}

func (p *acpProxy) reloadOrSwap(
	ctx context.Context,
	action string,
	req acpReloadRequest,
	inPlace *acpInPlaceReloadParams,
	spawn func(context.Context) (*acpWorker, string, error),
) (acpReloadResponse, error) {
	if action == "reload" && !req.Force && inPlace != nil {
		resp, fallback, err := p.reloadInPlace(ctx, action, *inPlace)
		if err == nil && !fallback {
			return resp, nil
		}
		if !fallback && err != nil {
			return acpReloadResponse{}, err
		}
		if err != nil {
			p.logger.Warnf("in-place %s fell back to worker rebuild: %v", action, err)
		}
	}
	return p.swapWorker(ctx, action, req.Force, spawn)
}

func (p *acpProxy) reloadInPlace(ctx context.Context, action string, params acpInPlaceReloadParams) (acpReloadResponse, bool, error) {
	start := time.Now()
	p.swapMu.Lock()
	defer p.swapMu.Unlock()

	if err := p.waitIdle(ctx); err != nil {
		return acpReloadResponse{}, false, err
	}

	w := p.currentWorker()
	if w == nil || !w.managed || w.control == nil {
		return acpReloadResponse{}, true, nil
	}
	targetProv := strings.TrimSpace(params.provider)
	if targetProv == "" || provider.IsDefaultProvider(targetProv) {
		return acpReloadResponse{}, true, nil
	}

	prevProvider := w.providerName()
	p.mu.Lock()
	sessionIDs := make([]string, 0, len(p.sessions))
	for sid := range p.sessions {
		sessionIDs = append(sessionIDs, sid)
	}
	p.mu.Unlock()
	sort.Strings(sessionIDs)

	targetModel := strings.TrimSpace(params.model)
	targetEffort := normalizeACPEffort(params.effort)

	switchResp, err := w.control.SwitchProvider(ctx, groklaunch.SwitchProviderRequest{
		Provider: targetProv,
		Model:    targetModel,
		Effort:   targetEffort,
		Persist:  false,
	})
	if err != nil {
		if ctx.Err() != nil {
			return acpReloadResponse{}, false, err
		}
		return acpReloadResponse{}, true, fmt.Errorf("control SwitchProvider(%s): %w", targetProv, err)
	}

	reloadModelsParams := map[string]any{}
	if len(sessionIDs) == 1 {
		reloadModelsParams["session_id"] = sessionIDs[0]
	}
	if targetModel != "" {
		reloadModelsParams["model"] = targetModel
	}
	if targetEffort != "" {
		reloadModelsParams["effort"] = targetEffort
	}
	if switchResp != nil {
		if dm := strings.TrimSpace(switchResp.DefaultModel); dm != "" {
			reloadModelsParams["default_model"] = dm
		}
		if len(switchResp.Models) > 0 {
			reloadModelsParams["allowed_models"] = switchResp.Models
		}
	}

	modelsResp, err := p.callActiveWorker(ctx, w, acpExtReloadProviderModels, reloadModelsParams)
	if err != nil {
		if ctx.Err() != nil {
			return acpReloadResponse{}, false, err
		}
		return acpReloadResponse{}, true, err
	}
	if rpcErr, hasErr := parseACPRPCError(modelsResp.Error); hasErr {
		if rpcErr.Code == acpRPCMethodNotFound {
			p.logger.Infof("worker does not support %s (-32601); falling back to worker rebuild", acpExtReloadProviderModels)
		} else {
			p.logger.Warnf("worker %s returned RPC error (code=%d msg=%q); falling back to worker rebuild", acpExtReloadProviderModels, rpcErr.Code, rpcErr.Message)
		}
		return acpReloadResponse{}, true, fmt.Errorf("%s failed (code=%d): %s", acpExtReloadProviderModels, rpcErr.Code, rpcErr.Message)
	}

	reloadMCPParams := map[string]any{}
	if len(sessionIDs) == 1 {
		reloadMCPParams["session_id"] = sessionIDs[0]
	}
	mcpResp, mcpErr := p.callActiveWorker(ctx, w, acpExtReloadMCP, reloadMCPParams)
	if mcpErr != nil {
		if ctx.Err() != nil {
			return acpReloadResponse{}, false, mcpErr
		}
		p.logger.Warnf("worker %s transport failed (%v); falling back to worker rebuild", acpExtReloadMCP, mcpErr)
		return acpReloadResponse{}, true, mcpErr
	}
	if rpcErr, hasErr := parseACPRPCError(mcpResp.Error); hasErr {
		p.logger.Warnf("worker %s returned RPC error (code=%d msg=%q); continuing in-place reload", acpExtReloadMCP, rpcErr.Code, rpcErr.Message)
	}

	if params.explicitMode && params.mode != "" {
		for _, sid := range sessionIDs {
			p.setSessionMode(sid, params.mode)
			if p.sessionHasNativeModes(sid) || params.mode == acpModePlan || p.sessionSupportsNativeMode(sid, params.mode) {
				p.sendInternalSetMode(sid, params.mode)
			} else {
				_ = p.emitModeUpdateNotification(sid, params.mode)
			}
		}
	}

	newProvider := targetProv
	if switchResp != nil && strings.TrimSpace(switchResp.Provider.Name) != "" {
		newProvider = strings.TrimSpace(switchResp.Provider.Name)
	}
	w.setProviderName(newProvider)

	p.mu.Lock()
	if params.mode != "" {
		p.defaultMode = params.mode
	}
	p.reloadCount++
	p.lastReloadAt = time.Now()
	reloadCount := p.reloadCount
	curMode := p.defaultMode
	p.mu.Unlock()

	return acpReloadResponse{
		Action:            action,
		PreviousProvider:  prevProvider,
		Provider:          newProvider,
		PreviousWorkerPID: w.pid,
		WorkerPID:         w.pid,
		Mode:              curMode,
		InPlace:           true,
		RestoredSessions:  0,
		ReloadCount:       reloadCount,
		DurationMS:        time.Since(start).Milliseconds(),
	}, false, nil
}

func (p *acpProxy) warmupCall(ctx context.Context, w *acpWorker, method string, params any) (acpJSONRPCMessage, error) {
	id := fmt.Sprintf("gbx-acp-warmup-%d", p.nextInternal.Add(1))
	idRaw, _ := json.Marshal(id)
	wantKey := string(idRaw)

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return acpJSONRPCMessage{}, err
	}
	p.debugf("P->A warmup "+method, encoded)
	if err := w.writeLine(encoded); err != nil {
		return acpJSONRPCMessage{}, fmt.Errorf("warmup write %s: %w", method, err)
	}

	lineCh := make(chan acpLineResult, 1)
	for {
		go func() {
			line, rerr := w.reader.ReadBytes('\n')
			lineCh <- acpLineResult{line: line, err: rerr}
		}()
		select {
		case <-ctx.Done():
			return acpJSONRPCMessage{}, fmt.Errorf("warmup %s timed out: %w", method, ctx.Err())
		case res := <-lineCh:
			if len(res.line) > 0 {
				trimmed := bytes.TrimSpace(res.line)
				var msg acpJSONRPCMessage
				if json.Unmarshal(trimmed, &msg) == nil && msg.hasID() && msg.idKey() == wantKey {
					p.debugf("A->P warmup "+method, trimmed)
					return msg, nil
				}
				// Notifications (such as session/load history replays) are
				// intentionally absorbed during warmup so the IDE does not
				// render duplicate chat messages.
			}
			if res.err != nil {
				return acpJSONRPCMessage{}, fmt.Errorf("warmup %s failed before response: %w", method, res.err)
			}
		}
	}
}

func (p *acpProxy) swapWorker(ctx context.Context, action string, force bool, spawn func(context.Context) (*acpWorker, string, error)) (acpReloadResponse, error) {
	start := time.Now()
	p.swapMu.Lock()
	defer p.swapMu.Unlock()

	if !force {
		if err := p.waitIdle(ctx); err != nil {
			return acpReloadResponse{}, err
		}
	}

	newWorker, nextMode, err := spawn(ctx)
	if err != nil {
		return acpReloadResponse{}, err
	}

	// Snapshot protocol state needed to warm up the new worker seamlessly.
	p.mu.Lock()
	initParamsCopy := append(json.RawMessage(nil), p.initParams...)
	type sessionSnap struct {
		id         string
		cwd        string
		mcpServers any
		mode       string
	}
	snaps := make([]sessionSnap, 0, len(p.sessions))
	for sid, st := range p.sessions {
		snaps = append(snaps, sessionSnap{
			id:         sid,
			cwd:        st.cwd,
			mcpServers: st.mcpServers,
			mode:       st.mode,
		})
	}
	p.mu.Unlock()

	restoredMap := make(map[string]acpWarmupSessionResult, len(snaps))
	var failedSessions []string

	if len(bytes.TrimSpace(initParamsCopy)) > 0 {
		var initParamsObj any
		_ = json.Unmarshal(initParamsCopy, &initParamsObj)
		initResp, ierr := p.warmupCall(ctx, newWorker, "initialize", initParamsObj)
		if ierr != nil {
			_ = newWorker.stop(2 * time.Second)
			return acpReloadResponse{}, fmt.Errorf("initialize new worker: %w", ierr)
		}
		if len(bytes.TrimSpace(initResp.Error)) > 0 {
			_ = newWorker.stop(2 * time.Second)
			return acpReloadResponse{}, fmt.Errorf("new worker rejected initialize: %s", strings.TrimSpace(string(initResp.Error)))
		}
		if newWorker.managed && acpSupportsXaiAPIKeyAuth(initResp.Result) {
			authResp, aerr := p.warmupCall(ctx, newWorker, "authenticate", map[string]any{
				"methodId": "xai.api_key",
				"_meta":    map[string]any{"headless": true},
			})
			if aerr != nil {
				_ = newWorker.stop(2 * time.Second)
				return acpReloadResponse{}, fmt.Errorf("authenticate new worker: %w", aerr)
			}
			if len(bytes.TrimSpace(authResp.Error)) > 0 {
				p.logger.Warnf("new worker authenticate returned error: %s", strings.TrimSpace(string(authResp.Error)))
			}
		}

		for _, s := range snaps {
			cwd := s.cwd
			if cwd == "" {
				cwd, _ = os.Getwd()
			}
			mcpServers := s.mcpServers
			if mcpServers == nil {
				mcpServers = []any{}
			}
			loadParams := map[string]any{
				"sessionId":  s.id,
				"cwd":        cwd,
				"mcpServers": mcpServers,
				"_meta":      map[string]any{"yoloMode": false},
			}
			loadResp, lerr := p.warmupCall(ctx, newWorker, "session/load", loadParams)
			if lerr != nil || len(bytes.TrimSpace(loadResp.Error)) > 0 {
				// Fallback to session/resume for workers/sessions that prefer resume.
				resumeResp, rerr := p.warmupCall(ctx, newWorker, "session/resume", loadParams)
				if rerr == nil && len(bytes.TrimSpace(resumeResp.Error)) == 0 {
					loadResp = resumeResp
					lerr = nil
				}
			}
			if lerr != nil || len(bytes.TrimSpace(loadResp.Error)) > 0 {
				p.logger.Warnf("failed to restore session %s on new worker: err=%v rpc_err=%s", s.id, lerr, strings.TrimSpace(string(loadResp.Error)))
				failedSessions = append(failedSessions, s.id)
				continue
			}

			var resultMap map[string]any
			_ = json.Unmarshal(loadResp.Result, &resultMap)
			nativeIDs := acpExtractNativeModeIDs(resultMap)
			hasAllNativeModes := acpHasAllStandardModes(nativeIDs)
			rawOpts := acpExtractConfigOptionsList(resultMap["configOptions"])
			hasNativeModeOpt := acpContainsModeConfigOption(rawOpts)
			effMode := s.mode
			if effMode == "" {
				effMode = nextMode
			}
			if !hasAllNativeModes && !hasNativeModeOpt {
				rawOpts = append([]map[string]any{acpBuildModeConfigOption(effMode)}, acpCloneConfigOptions(rawOpts)...)
			}
			if effMode == acpModePlan || (effMode != "" && nativeIDs[effMode]) {
				_, _ = p.warmupCall(ctx, newWorker, "session/set_mode", map[string]any{
					"sessionId": s.id,
					"modeId":    effMode,
				})
			}
			restoredMap[s.id] = acpWarmupSessionResult{
				configOptions: rawOpts,
				nativeModeIDs: nativeIDs,
				nativeModes:   hasAllNativeModes,
				nativeModeOpt: hasNativeModeOpt,
				mode:          effMode,
				restored:      true,
			}
		}
	}

	// Atomically swap active worker while blocking concurrent client writes.
	p.workerMu.Lock()
	if !force {
		p.mu.Lock()
		busy := len(p.inFlightPrompts) > 0
		p.mu.Unlock()
		if busy {
			p.workerMu.Unlock()
			_ = newWorker.stop(2 * time.Second)
			return acpReloadResponse{}, errACPBusyPrompt
		}
	}

	oldWorker := p.worker
	if oldWorker != nil {
		oldWorker.replaced.Store(true)
	}
	p.worker = newWorker

	var abortedIDs []string
	var updatedConfigNotifs []struct {
		sessionID string
		opts      []map[string]any
	}

	p.mu.Lock()
	p.autoAuthAPIKey = newWorker.managed
	if nextMode != "" {
		p.defaultMode = nextMode
	}
	if force {
		for idKey := range p.pendingClient {
			abortedIDs = append(abortedIDs, idKey)
			delete(p.pendingClient, idKey)
		}
		if len(p.inFlightPrompts) > 0 {
			for idKey := range p.inFlightPrompts {
				delete(p.inFlightPrompts, idKey)
			}
			close(p.idleCh)
		}
	}
	for sid, res := range restoredMap {
		if st, ok := p.sessions[sid]; ok {
			st.configOptions = acpCloneConfigOptions(res.configOptions)
			st.nativeModeIDs = res.nativeModeIDs
			st.nativeModes = res.nativeModes
			st.nativeModeOpt = res.nativeModeOpt
			updatedConfigNotifs = append(updatedConfigNotifs, struct {
				sessionID string
				opts      []map[string]any
			}{sessionID: sid, opts: acpCloneConfigOptions(res.configOptions)})
		}
	}
	p.reloadCount++
	p.lastReloadAt = time.Now()
	reloadCount := p.reloadCount
	curMode := p.defaultMode
	p.mu.Unlock()

	p.runMu.Lock()
	runCtx := p.runCtx
	p.runMu.Unlock()
	if runCtx != nil {
		p.startWorkerPump(runCtx, newWorker)
	}
	p.workerMu.Unlock()

	// Unblock any force-aborted client requests cleanly.
	for _, idKey := range abortedIDs {
		errResp := map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(idKey),
			"error": map[string]any{
				"code":    -32000,
				"message": "gbx acp restarted backend worker (--force); please retry",
			},
		}
		if encoded, merr := json.Marshal(errResp); merr == nil {
			_ = p.writeClient(encoded)
		}
	}
	// Refresh IDE model/config dropdowns for restored sessions.
	for _, item := range updatedConfigNotifs {
		if len(item.opts) == 0 {
			continue
		}
		notif := map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": item.sessionID,
				"update": map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": item.opts,
				},
			},
		}
		if encoded, merr := json.Marshal(notif); merr == nil {
			_ = p.writeClient(encoded)
		}
	}

	prevProvider := ""
	prevPID := 0
	if oldWorker != nil {
		prevProvider = oldWorker.providerName()
		prevPID = oldWorker.pid
		_ = oldWorker.stop(2 * time.Second)
	}

	return acpReloadResponse{
		Action:            action,
		PreviousProvider:  prevProvider,
		Provider:          newWorker.providerName(),
		PreviousWorkerPID: prevPID,
		WorkerPID:         newWorker.pid,
		Mode:              curMode,
		RestoredSessions:  len(restoredMap),
		FailedSessions:    failedSessions,
		ReloadCount:       reloadCount,
		DurationMS:        time.Since(start).Milliseconds(),
	}, nil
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
		p.mu.Lock()
		p.initParams = append(json.RawMessage(nil), bytes.TrimSpace(msg.Params)...)
		if msg.hasID() {
			p.pendingClient[msg.idKey()] = acpPendingReq{kind: acpPendingInitialize}
		}
		p.mu.Unlock()
		p.logger.Infof("client initialize received")
		return p.writeAgent(trimmed)

	case "session/new", "session/fork":
		p.debugf("C->A "+msg.Method, trimmed)
		rewritten, initialMode, explicitMode := p.prepareSessionOpenRequest(trimmed, msg, false)
		cwd := acpExtractStringField(msg.Params, "cwd")
		mcpServers := acpExtractField(msg.Params, "mcpServers")
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:         acpPendingSessionNew,
				mode:         initialMode,
				explicitMode: explicitMode,
				cwd:          cwd,
				mcpServers:   mcpServers,
			}
			p.mu.Unlock()
		}
		p.logger.Infof("client %s cwd=%q mode=%s", msg.Method, cwd, initialMode)
		return p.writeAgent(rewritten)

	case "session/load", "session/resume":
		p.debugf("C->A "+msg.Method, trimmed)
		rewritten, initialMode, explicitMode := p.prepareSessionOpenRequest(trimmed, msg, true)
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		cwd := acpExtractStringField(msg.Params, "cwd")
		mcpServers := acpExtractField(msg.Params, "mcpServers")
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:         acpPendingSessionLoad,
				sessionID:    sessionID,
				mode:         initialMode,
				explicitMode: explicitMode,
				cwd:          cwd,
				mcpServers:   mcpServers,
			}
			p.mu.Unlock()
		}
		p.logger.Infof("client %s session=%s cwd=%q mode=%s", msg.Method, sessionID, cwd, initialMode)
		return p.writeAgent(rewritten)

	case "session/prompt":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		if msg.hasID() {
			idKey := msg.idKey()
			p.mu.Lock()
			p.pendingClient[idKey] = acpPendingReq{
				kind:      acpPendingPrompt,
				sessionID: sessionID,
				startedAt: time.Now(),
			}
			p.mu.Unlock()
			p.markPromptStart(idKey, sessionID)
		}
		p.logger.Infof("prompt started session=%s", sessionID)
		return p.writeAgent(trimmed)

	case "session/cancel":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		p.logger.Infof("prompt cancel requested session=%s", sessionID)
		return p.writeAgent(trimmed)

	case "session/set_mode":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		rawMode := acpExtractStringField(msg.Params, "modeId")
		mode, ok := normalizeACPMode(rawMode)
		if !ok {
			mode = rawMode
		}
		if p.sessionHasNativeModes(sessionID) {
			if msg.hasID() {
				p.mu.Lock()
				p.pendingClient[msg.idKey()] = acpPendingReq{
					kind:      acpPendingSetMode,
					sessionID: sessionID,
					mode:      mode,
				}
				p.mu.Unlock()
			} else if sessionID != "" && mode != "" {
				p.setSessionMode(sessionID, mode)
			}
			p.logger.Infof("session mode set (native passthrough) session=%s mode=%s", sessionID, mode)
			return p.writeAgent(trimmed)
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
		p.logger.Infof("session mode set session=%s mode=%s", sessionID, mode)
		return p.writeAgent(rewritten)

	case "session/set_config_option":
		sessionID := acpExtractStringField(msg.Params, "sessionId")
		configID := acpExtractStringField(msg.Params, "configId")
		if configID == acpModeConfigID && !p.sessionHasNativeModeOpt(sessionID) && !p.sessionHasNativeModes(sessionID) {
			return p.handleProxyModeConfigOption(msg, sessionID)
		}
		configValue := acpExtractConfigOptionValue(msg.Params)
		if msg.hasID() {
			p.mu.Lock()
			p.pendingClient[msg.idKey()] = acpPendingReq{
				kind:        acpPendingSetConfigOption,
				sessionID:   sessionID,
				configID:    configID,
				configValue: configValue,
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

func (p *acpProxy) handleAgentLine(w *acpWorker, raw []byte) error {
	if w != nil && w.replaced.Load() {
		return nil
	}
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
		if ch, waiting := p.internalWaiters[key]; waiting {
			delete(p.internalWaiters, key)
			p.mu.Unlock()
			p.debugf("A->P ext response", trimmed)
			ch <- msg
			return nil
		}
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
			if pending.kind == acpPendingPrompt {
				p.markPromptDone(key)
				dur := time.Since(pending.startedAt).Round(time.Millisecond)
				if len(bytes.TrimSpace(msg.Error)) > 0 {
					p.logger.Warnf("prompt failed session=%s duration=%s err=%s", pending.sessionID, dur, strings.TrimSpace(string(msg.Error)))
				} else {
					p.logger.Infof("prompt finished session=%s duration=%s", pending.sessionID, dur)
				}
			}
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
		if p.sessionHasNativeModes(pending.sessionID) {
			if len(bytes.TrimSpace(msg.Error)) == 0 && pending.sessionID != "" && pending.mode != "" {
				p.setSessionMode(pending.sessionID, pending.mode)
			}
			return raw, false
		}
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
		out := p.enrichConfigOptionsResponse(raw, pending.sessionID)
		if strings.EqualFold(pending.configID, acpProviderConfigID) {
			var result map[string]any
			_ = json.Unmarshal(msg.Result, &result)
			rawOpts := acpExtractConfigOptionsList(result["configOptions"])
			nextProv := acpExtractConfigOptionCurrentValue(rawOpts, acpProviderConfigID)
			if nextProv == "" {
				nextProv = pending.configValue
			}
			if nextProv != "" {
				p.setActiveProvider(nextProv, pending.sessionID)
			}
		}
		return out, false

	default:
		return raw, false
	}
}

func (p *acpProxy) prepareSessionOpenRequest(raw []byte, msg acpJSONRPCMessage, isLoad bool) ([]byte, string, bool) {
	initialMode := p.defaultMode
	explicitMode := p.defaultMode != acpModeDefault
	if isLoad {
		if sid := acpExtractStringField(msg.Params, "sessionId"); sid != "" {
			if existing := p.getSessionMode(sid); existing != "" {
				initialMode = existing
				explicitMode = true
			}
		}
	}

	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return raw, initialMode, explicitMode
	}
	params, ok := envelope["params"].(map[string]any)
	if !ok {
		return raw, initialMode, explicitMode
	}

	meta, _ := params["_meta"].(map[string]any)
	if meta != nil {
		if yolo, ok := meta["yoloMode"].(bool); ok {
			explicitMode = true
			if yolo {
				initialMode = acpModeYOLO
			} else if auto, ok := meta["autoMode"].(bool); ok && auto {
				initialMode = acpModeAuto
			} else {
				initialMode = acpModeDefault
			}
		} else if auto, ok := meta["autoMode"].(bool); ok && auto {
			explicitMode = true
			initialMode = acpModeAuto
		}
	}

	// Keep downstream worker yoloMode=false and autoMode=false across all
	// proxy-managed modes so maybeAutoApprovePermission enforces YOLO/Auto
	// dynamically on legacy workers and downgrading mid-session takes effect
	// immediately. Native 4-mode workers receive an immediate session/set_mode
	// if an explicit non-default initial mode was requested.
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
		return raw, initialMode, explicitMode
	}
	return encoded, initialMode, explicitMode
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
	nativeIDs := acpExtractNativeModeIDs(result)
	nativeModes := acpHasAllStandardModes(nativeIDs)
	downstreamMode := acpExtractCurrentModeID(result)
	rawOpts := acpExtractConfigOptionsList(result["configOptions"])
	hasNativeModeOpt := acpContainsModeConfigOption(rawOpts)

	if prov := acpExtractConfigOptionCurrentValue(rawOpts, acpProviderConfigID); prov != "" {
		p.setActiveProvider(prov, sessionID)
	}

	if nativeModes {
		if !pending.explicitMode && downstreamMode != "" {
			if normalized, ok := normalizeACPMode(downstreamMode); ok {
				mode = normalized
			} else {
				mode = downstreamMode
			}
		}
		if mode == "" {
			mode = acpModeDefault
		}

		needRewrite := false
		if mode != "" && !strings.EqualFold(downstreamMode, mode) {
			if modesMap, ok := result["modes"].(map[string]any); ok {
				modesMap["currentModeId"] = mode
				needRewrite = true
			}
		}

		if sessionID != "" {
			p.mu.Lock()
			prev := p.sessions[sessionID]
			cwd := pending.cwd
			if cwd == "" && prev != nil {
				cwd = prev.cwd
			}
			mcpServers := pending.mcpServers
			if mcpServers == nil && prev != nil {
				mcpServers = prev.mcpServers
			}
			p.sessions[sessionID] = &acpSessionState{
				cwd:           cwd,
				mcpServers:    mcpServers,
				mode:          mode,
				configOptions: acpCloneConfigOptions(rawOpts),
				nativeModeIDs: nativeIDs,
				nativeModes:   true,
				nativeModeOpt: hasNativeModeOpt,
			}
			p.mu.Unlock()
			p.logger.Infof("session ready (native modes) session=%s cwd=%q mode=%s", sessionID, cwd, mode)

			if mode != "" && !strings.EqualFold(downstreamMode, mode) {
				p.sendInternalSetMode(sessionID, mode)
			}
		}

		if !needRewrite {
			p.debugf("A->C session_open out (native passthrough)", raw)
			return raw
		}
		encoded, err := json.Marshal(envelope)
		if err != nil {
			return raw
		}
		p.debugf("A->C session_open out (native mode activated)", encoded)
		return encoded
	}

	hasNativeModes := acpHasAvailableModes(result)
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

	if !hasNativeModeOpt {
		rawOpts = append([]map[string]any{acpBuildModeConfigOption(mode)}, acpCloneConfigOptions(rawOpts)...)
		result["configOptions"] = rawOpts
	}

	if sessionID != "" {
		p.mu.Lock()
		prev := p.sessions[sessionID]
		cwd := pending.cwd
		if cwd == "" && prev != nil {
			cwd = prev.cwd
		}
		mcpServers := pending.mcpServers
		if mcpServers == nil && prev != nil {
			mcpServers = prev.mcpServers
		}
		p.sessions[sessionID] = &acpSessionState{
			cwd:           cwd,
			mcpServers:    mcpServers,
			mode:          mode,
			configOptions: acpCloneConfigOptions(rawOpts),
			nativeModeIDs: nativeIDs,
			nativeModes:   false,
			nativeModeOpt: hasNativeModeOpt,
		}
		p.mu.Unlock()
		p.logger.Infof("session ready session=%s cwd=%q mode=%s", sessionID, cwd, mode)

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
	if prov := acpExtractConfigOptionCurrentValue(rawOpts, acpProviderConfigID); prov != "" {
		p.setActiveProvider(prov, sessionID)
	}
	if p.sessionHasNativeModes(sessionID) {
		p.updateSessionConfigOptions(sessionID, rawOpts)
		return raw
	}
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
		if prov := acpExtractConfigOptionCurrentValue(rawOpts, acpProviderConfigID); prov != "" {
			p.setActiveProvider(prov, sessionID)
		}
		if p.sessionHasNativeModes(sessionID) {
			p.updateSessionConfigOptions(sessionID, rawOpts)
			return raw, false
		}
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
	if p.sessionHasNativeModes(params.SessionID) {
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

func (p *acpProxy) sessionHasNativeModes(sessionID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.sessions[sessionID]; ok {
		return st.nativeModes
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

func (p *acpProxy) setActiveProvider(providerName, sessionID string) {
	name := strings.TrimSpace(providerName)
	if name == "" {
		return
	}
	w := p.currentWorker()
	if w == nil {
		return
	}
	prev := w.providerName()
	if prev == name {
		return
	}
	w.setProviderName(name)
	p.logger.Infof("active provider updated session=%s provider=%s->%s", sessionID, prev, name)
	if p.onProviderChange != nil {
		p.onProviderChange(name)
	}
}

func acpHasAllStandardModes(nativeIDs map[string]bool) bool {
	return nativeIDs[acpModeDefault] &&
		nativeIDs[acpModeAuto] &&
		nativeIDs[acpModePlan] &&
		nativeIDs[acpModeYOLO]
}

func acpExtractConfigOptionCurrentValue(opts []map[string]any, configID string) string {
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		id, _ := opt["id"].(string)
		if !strings.EqualFold(strings.TrimSpace(id), configID) {
			continue
		}
		if cur, ok := opt["currentValue"].(string); ok && strings.TrimSpace(cur) != "" {
			return strings.TrimSpace(cur)
		}
	}
	return ""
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

func acpExtractField(raw json.RawMessage, key string) any {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m[key]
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
