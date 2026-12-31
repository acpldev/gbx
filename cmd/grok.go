package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/mcpserver"
	"github.com/acpldev/gbx/internal/oauthproxy"
	"github.com/acpldev/gbx/internal/process"
	"github.com/acpldev/gbx/internal/provider"
)

const grokAlwaysApproveFlag = "--always-approve"

func lookGrokBinary() (string, error) {
	return groklaunch.LookPath()
}

var grokSubcommands = []string{
	"agent", "clone", "completions", "dashboard", "disk-usage", "doctor", "du",
	"export", "help", "inspect", "leader", "login", "logout", "mcp", "memory",
	"models", "plugin", "sessions", "setup", "ssh", "trace", "update", "usage",
	"v", "version", "worker", "worktree", "wrap",
}

var grokLocalSubcommands = map[string]struct{}{
	"clone": {}, "completions": {}, "disk-usage": {}, "doctor": {}, "du": {},
	"export": {}, "help": {}, "login": {}, "logout": {}, "mcp": {}, "memory": {},
	"plugin": {}, "sessions": {}, "setup": {}, "trace": {}, "update": {}, "usage": {},
	"v": {}, "version": {}, "worktree": {},
}

var grokValueFlags = map[string]struct{}{
	"--add-dir": {}, "--agent": {}, "--agents": {}, "--allow": {}, "--allowed-tools": {}, "--allowedTools": {},
	"--append-system-prompt": {}, "--betas": {}, "--cwd": {}, "--debug-file": {},
	"--deny": {}, "--disallowed-tools": {}, "--disallowedTools": {},
	"--effort": {}, "--reasoning-effort": {}, "--fallback-model": {},
	"--file": {}, "--from-pr": {}, "--input-format": {}, "--json-schema": {},
	"--leader-socket": {}, "--log-level": {}, "--max-budget-usd": {}, "--max-turns": {},
	"--mcp-config": {}, "--model": {}, "--name": {}, "--output-format": {},
	"--permission-mode": {}, "--permission-prompt-tool": {}, "--plugin-dir": {},
	"--prompt": {}, "--prompt-file": {}, "--prompt-json": {}, "--single": {},
	"--ref": {}, "--worktree-ref": {}, "--rules": {},
	"--sandbox": {}, "--session-id": {}, "--setting-sources": {}, "--settings": {},
	"--system-prompt": {}, "--system-prompt-override": {}, "--teleport": {}, "--tools": {},
	"-C": {}, "-m": {}, "-n": {}, "-p": {}, "-s": {},
}

func isGrokSubcommand(arg string) bool {
	for _, name := range grokSubcommands {
		if arg == name {
			return true
		}
	}
	return false
}

func isGrokSessionFlag(flag string) bool {
	switch flag {
	case "-p", "--prompt", "--prompt-file", "--prompt-json", "--single",
		"-c", "--continue", "-r", "--resume", "-s", "--session-id",
		"-w", "--worktree", "--worktree-ref", "--ref",
		"--agent", "--agents", "--from-pr", "--teleport":
		return true
	default:
		return false
	}
}

func inspectGrokInvocation(args []string) (subcmd string, infoOnly bool) {
	sessionMode := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "-h" || arg == "--help" || arg == "-v" || arg == "--version" {
			infoOnly = true
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, _, hasInlineValue := strings.Cut(arg, "=")
			if isGrokSessionFlag(name) {
				sessionMode = true
			}
			if _, needsValue := grokValueFlags[name]; needsValue && !hasInlineValue {
				i++
				continue
			}
			// Handle attached short value flags such as -p"hi" or -mgrok-4.
			if len(arg) > 2 && !strings.HasPrefix(arg, "--") {
				short := arg[:2]
				if isGrokSessionFlag(short) {
					sessionMode = true
				}
			}
			continue
		}
		if !sessionMode && subcmd == "" {
			if isGrokSubcommand(arg) {
				subcmd = arg
			} else {
				sessionMode = true
			}
		}
	}
	return subcmd, infoOnly
}

func isLocalGrokInvocation(args []string) bool {
	subcmd, infoOnly := inspectGrokInvocation(args)
	if infoOnly {
		return true
	}
	if subcmd == "" {
		return false
	}
	_, ok := grokLocalSubcommands[subcmd]
	return ok
}

func applyGrokBypassMode(args []string, enabled bool) []string {
	out := append([]string(nil), args...)
	if !enabled {
		return out
	}
	for _, arg := range out {
		if arg == "--" {
			break
		}
		if arg == grokAlwaysApproveFlag || arg == "--yolo" ||
			arg == "--permission-mode" || strings.HasPrefix(arg, "--permission-mode=") {
			return out
		}
	}
	subcmd, infoOnly := inspectGrokInvocation(out)
	if infoOnly || subcmd != "" {
		return out
	}
	return append([]string{grokAlwaysApproveFlag}, out...)
}

func runGrokAgent(cfg *provider.Config, name string, args []string) error {
	return runGrokAgentWithOptions(cfg, name, false, args)
}

func runGrokAgentWithOptions(cfg *provider.Config, name string, explicitProvider bool, args []string) error {
	var p provider.Provider
	native := provider.IsDefaultProvider(name)
	if native && strings.TrimSpace(cfg.LegacyClaudeDefault) != "" {
		return fmt.Errorf("%s", locale.T(
			"旧的默认 Claude 账号已退役。请运行 gbx use default 切换到 Grok Build 自身登录，或选择其他 Provider",
			"the default Claude account has been retired. Run gbx use default to select Grok Build's own login, or choose another provider",
		))
	}
	localOnly := isLocalGrokInvocation(args)
	if !native && (!localOnly || explicitProvider) {
		var err error
		p, err = resolveProviderFromConfig(cfg, name)
		if err != nil {
			return err
		}
		if err := provider.ValidateRuntime(p); err != nil {
			return err
		}
	}
	grokPath, err := lookGrokBinary()
	if err != nil {
		return fmt.Errorf("%s", locale.T(
			"未找到 Grok Build CLI。请先安装 Grok Build（https://x.ai/cli）",
			"Grok Build CLI not found. Install Grok Build first (https://x.ai/cli)",
		))
	}
	subcmd, infoOnly := inspectGrokInvocation(args)
	args = applyGrokBypassMode(args, cfg.BypassMode)
	var gbxGrokHome string
	if !infoOnly {
		shareAuth := native || subcmd == "login" || subcmd == "logout"
		var homeErr error
		gbxGrokHome, homeErr = groklaunch.ResolveGBXGrokHome(shareAuth)
		if homeErr != nil {
			fmt.Fprintf(os.Stderr, "gbx: prepare ~/.gbx/sessions: %v\n", homeErr)
		}
	}
	if native || localOnly {
		if native && !localOnly {
			// Best-effort zero-config registration of built-in desktop/mobile
			// Computer Use only for native Grok Build launches without ControlGateway.
			_ = ensureGrokComputerUseConfig()
		}
		cmd := process.Command(grokPath, args...)
		cmd.Env = groklaunch.WithNoUpdateEnv(os.Environ())
		if gbxGrokHome != "" {
			cmd.Env = groklaunch.WithGrokHome(cmd.Env, gbxGrokHome)
		}
		cmd.Env = withEnvOverride(cmd.Env, "GBX_RESUME_CMD", "gbx")
		var exitMetaPath string
		if !localOnly && !infoOnly {
			if path, merr := groklaunch.CreateExitMetaFile("native"); merr == nil {
				exitMetaPath = path
				defer os.Remove(exitMetaPath)
				cmd.Env = groklaunch.WithExitMetaFile(cmd.Env, exitMetaPath)
			}
		}
		if computerUseDisabledByEnv() {
			cmd.Env = withEnvOverride(cmd.Env, envNoComputerUse, "1")
		}
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		runErr := groklaunch.RunCommand(cmd)
		if exitMetaPath != "" && !groklaunch.ShouldSilenceBanner(args) {
			if summary := groklaunch.FormatExitSummary(groklaunch.ExitSummaryInput{
				Meta:      groklaunch.ReadExitMetaFile(exitMetaPath),
				ResumeCmd: "gbx",
			}); summary != "" {
				fmt.Fprint(os.Stderr, summary)
			}
		}
		return runErr
	}
	oauthproxy.ConfigureLogLevel(configuredLogLevel(cfg.LogLevel))
	defer oauthproxy.CloseLog()
	resumeCmd := "gbx"
	if explicitProvider && strings.TrimSpace(p.Name) != "" {
		resumeCmd = "gbx --provider " + p.Name
	}
	var mcpSrv *mcpserver.Server
	var mcpHandler http.Handler
	if !computerUseDisabledByEnv() {
		var mcpErr error
		mcpSrv, mcpErr = newBuiltinComputerUseMCPServer()
		if mcpErr != nil {
			fmt.Fprintf(os.Stderr, "gbx: start builtin computer-use MCP: %v\n", mcpErr)
		} else if mcpSrv != nil {
			defer mcpSrv.Close()
			mcpHandler = mcpSrv.HTTPHandler()
		}
	}
	return groklaunch.RunWithOptions(grokPath, p, groklaunch.PrepareOptions{
		Profile:        gbxGrokHome,
		ResumeCmd:      resumeCmd,
		EnableControl:  true,
		MCPHandler:     mcpHandler,
		BuiltinMCPName: grokComputerUseServerName,
	}, args)
}

func withEnvOverride(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if k, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

func normalizeACPEffort(level string) string {
	return groklaunch.NormalizeReasoningEffort(level)
}

func acpSignalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return process.SignalContext(ctx)
}

func acpLocaleT(zh, en string) string {
	return locale.T(zh, en)
}

func resolveACPGrokHome(sharedSessions, shareAuth bool) (string, error) {
	if sharedSessions {
		return "", nil
	}
	return groklaunch.ResolveGBXGrokHome(shareAuth)
}

type preparedGrokACP struct {
	cmd             *exec.Cmd
	providerName    string
	grokHome        string
	bypassEnabled   bool
	managedProvider bool
	control         *groklaunch.ControlGateway
	cleanup         func()
}

func prepareGrokACP(ctx context.Context, name string, grokArgs []string, sharedSessions bool) (*preparedGrokACP, error) {
	cfg, err := loadGBXConfig()
	if err != nil {
		return nil, fmt.Errorf("load gbx config: %w", err)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = cfg.ActiveProvider
	}
	native := provider.IsDefaultProvider(name)
	if native && strings.TrimSpace(cfg.LegacyClaudeDefault) != "" {
		return nil, fmt.Errorf("%s", locale.T(
			"旧的默认 Claude 账号已退役。请运行 gbx use default 切换到 Grok Build 自身登录，或选择其他 Provider",
			"the default Claude account has been retired. Run gbx use default to select Grok Build's own login, or choose another provider",
		))
	}
	grokPath, err := groklaunch.LookPathContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s", locale.T(
			"未找到 Grok Build CLI。请先安装 Grok Build（https://x.ai/cli）",
			"Grok Build CLI not found. Install Grok Build first (https://x.ai/cli)",
		))
	}
	acpGrokHome, homeErr := resolveACPGrokHome(sharedSessions, native)
	if homeErr != nil {
		fmt.Fprintf(os.Stderr, "gbx acp: prepare ~/.gbx/sessions: %v\n", homeErr)
	}
	if native {
		_ = ensureGrokComputerUseConfig()
		cmd := process.Command(grokPath, grokArgs...)
		cmd.Env = groklaunch.WithNoUpdateEnv(os.Environ())
		if acpGrokHome != "" {
			cmd.Env = groklaunch.WithGrokHome(cmd.Env, acpGrokHome)
		}
		if computerUseDisabledByEnv() {
			cmd.Env = withEnvOverride(cmd.Env, envNoComputerUse, "1")
		}
		return &preparedGrokACP{
			cmd:             cmd,
			providerName:    provider.DefaultProvider,
			grokHome:        acpGrokHome,
			bypassEnabled:   cfg.BypassMode,
			managedProvider: false,
			cleanup:         func() {},
		}, nil
	}
	p, err := resolveProviderFromConfig(cfg, name)
	if err != nil {
		return nil, err
	}
	if err := provider.ValidateRuntime(p); err != nil {
		return nil, err
	}
	oauthproxy.ConfigureLogLevel(configuredLogLevel(cfg.LogLevel))
	var mcpSrv *mcpserver.Server
	var mcpHandler http.Handler
	if !computerUseDisabledByEnv() {
		var mcpErr error
		mcpSrv, mcpErr = newBuiltinComputerUseMCPServer()
		if mcpErr != nil {
			fmt.Fprintf(os.Stderr, "gbx acp: start builtin computer-use MCP: %v\n", mcpErr)
		} else if mcpSrv != nil {
			mcpHandler = mcpSrv.HTTPHandler()
		}
	}
	launch, err := groklaunch.PrepareWithOptions(ctx, grokPath, p, groklaunch.PrepareOptions{
		Profile:        acpGrokHome,
		EnableControl:  true,
		MCPHandler:     mcpHandler,
		BuiltinMCPName: grokComputerUseServerName,
	})
	if err != nil {
		if mcpSrv != nil {
			mcpSrv.Close()
		}
		oauthproxy.CloseLog()
		return nil, err
	}
	cleanup := func() {
		launch.Close()
		if mcpSrv != nil {
			mcpSrv.Close()
		}
		oauthproxy.CloseLog()
	}
	cmd := launch.Command(grokArgs...)
	if computerUseDisabledByEnv() {
		cmd.Env = withEnvOverride(cmd.Env, envNoComputerUse, "1")
	}
	return &preparedGrokACP{
		cmd:             cmd,
		providerName:    p.Name,
		grokHome:        acpGrokHome,
		bypassEnabled:   cfg.BypassMode,
		managedProvider: true,
		control:         launch.Control,
		cleanup:         cleanup,
	}, nil
}

func prepareGrokACPCommand(ctx context.Context, name string, grokArgs []string, sharedSessions bool) (*exec.Cmd, bool, bool, func(), error) {
	prep, err := prepareGrokACP(ctx, name, grokArgs, sharedSessions)
	if err != nil {
		return nil, false, false, nil, err
	}
	return prep.cmd, prep.bypassEnabled, prep.managedProvider, prep.cleanup, nil
}
