package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/mcpserver"
	"github.com/acpldev/gbx/internal/process"
	"github.com/spf13/cobra"
)

type mcpServerOptions struct {
	workspaces        []string
	workspaceRoots    []string
	lockWorkspaces    bool
	noExec            bool
	batchOnly         bool
	noFileTools       bool
	enableComputerUse bool
	computerUseOnly   bool
	backgroundOnly    bool
	allowedApps       []string
	serveURL          string
	serveToken        string
	serveSocket       string
	worktreeDir       string
	configPath        string
	quiet             bool
	logFile           string
	save              bool
}

func newMCPServerCommand() *cobra.Command {
	opts := &mcpServerOptions{}
	cmd := &cobra.Command{
		Use:   "mcp-server [flags]",
		Short: locale.T("通过 MCP stdio 暴露本地编码工具（无需配置大模型）", "Expose local workspace coding tools over MCP stdio (no LLM configuration needed)"),
		Long: locale.T(`启动基于标准输入输出（stdio）的本地 MCP 编码服务器，让外部大模型客户端（如 macOS Gemini App、Claude Desktop、Gemini CLI 等）直接安全地浏览、搜索、修改项目代码、管理隔离 Git Worktree 并执行构建与测试，无需在 gbx 中配置任何大模型或账号。

工作区发现与持久化规则：
  • 自动合并命令行 --workspace / --workspace-root、环境变量 GBX_MCP_WORKSPACES / GBX_MCP_WORKSPACE_ROOTS、持久化配置 ~/.gbx/mcp.json 以及 MCP 客户端的 roots/list。
  • --workspace-root 会自动识别直接子仓库以及二级分组目录（如 ~/Space/GitHub/Swifty/*）下的 Git 子仓库。
  • 未开启 --lock-workspaces 时，宿主模型也可直接调用 workspace_add 工具注册已关联目录并自动保存到 ~/.gbx/mcp.json；或执行一次 gbx mcp-server --workspace-root <dir> --save 预先写入配置。`, `Start a local Model Context Protocol (MCP) coding server over stdio so external AI hosts (such as the macOS Gemini App, Claude Desktop, or Gemini CLI) can safely search, read, edit, manage isolated Git worktrees, and run builds/tests in your repositories without configuring any LLM provider in gbx.

Workspace discovery & persistence:
  • Merges CLI --workspace / --workspace-root flags, GBX_MCP_WORKSPACES / GBX_MCP_WORKSPACE_ROOTS environment variables, ~/.gbx/mcp.json, and MCP client roots/list folders.
  • --workspace-root automatically expands direct repositories as well as 2-level nested Git repositories under grouping directories (such as ~/Space/GitHub/Swifty/*).
  • When --lock-workspaces is not set, the host LLM can also call workspace_add to register a folder and persist it to ~/.gbx/mcp.json, or you can pre-save defaults once with gbx mcp-server --workspace-root <dir> --save.`),
		Example: locale.T(`  gbx mcp-server --workspace-root ~/Space/GitHub --save  # 保存默认代码总目录到 ~/.gbx/mcp.json（之后零参数启动即可）
  gbx mcp-server                                         # 零参数启动（自动加载 ~/.gbx/mcp.json 或由宿主调用 workspace_add）
  gbx mcp-server -w ~/proj --lock-workspaces             # 仅开放指定项目目录并锁定（忽略 ~/.gbx/mcp.json 与动态添加）
  gbx mcp-server -w ~/proj --no-exec                     # 仅开放文件检索、编辑与 Git 工具，禁用命令执行`, `  gbx mcp-server --workspace-root ~/Space/GitHub --save  # Save default workspace root to ~/.gbx/mcp.json
  gbx mcp-server                                         # Start with zero args (reads ~/.gbx/mcp.json or accepts workspace_add)
  gbx mcp-server -w ~/proj --lock-workspaces             # Serve and lock a single repository
  gbx mcp-server -w ~/proj --no-exec                     # Expose file, search, and Git tools without command execution`),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_ = os.Unsetenv("GBX_SERVE_TOKEN")
			_ = os.Unsetenv("GBX_SERVE_INSTANCE_ID")

			serveURL := strings.TrimSpace(opts.serveURL)
			if serveURL == "" {
				serveURL = strings.TrimSpace(os.Getenv(envMCPServeURL))
			}
			serveSocket := strings.TrimSpace(opts.serveSocket)
			if serveSocket == "" {
				serveSocket = strings.TrimSpace(os.Getenv(envMCPServeSocket))
			}
			serveToken := strings.TrimSpace(opts.serveToken)
			if serveToken == "" {
				serveToken = strings.TrimSpace(os.Getenv(envMCPServeToken))
			}
			_ = os.Unsetenv(envMCPServeToken)

			batchChanged := cmd.Flags().Changed("batch-only")
			noFileChanged := cmd.Flags().Changed("no-file-tools")
			cuaChanged := cmd.Flags().Changed("enable-computer-use")
			cuaOnlyChanged := cmd.Flags().Changed("computer-use-only")
			bgOnlyChanged := cmd.Flags().Changed("background-only")
			allowAppsChanged := cmd.Flags().Changed("allow-app")

			if opts.save {
				if len(opts.workspaces) == 0 && len(opts.workspaceRoots) == 0 && !batchChanged && !noFileChanged && !cuaChanged && !cuaOnlyChanged && !bgOnlyChanged && !allowAppsChanged {
					return fmt.Errorf("%s", locale.T(
						"--save 需要配合 --workspace、--workspace-root、--batch-only、--no-file-tools、--enable-computer-use、--computer-use-only、--background-only 或 --allow-app",
						"--save requires --workspace, --workspace-root, --batch-only, --no-file-tools, --enable-computer-use, --computer-use-only, --background-only, or --allow-app",
					))
				}
				if len(opts.workspaces) > 0 || len(opts.workspaceRoots) > 0 {
					if _, err := mcpserver.New(mcpserver.Config{
						Workspaces:     opts.workspaces,
						WorkspaceRoots: opts.workspaceRoots,
						LockWorkspaces: true,
					}); err != nil {
						return err
					}
				}
				existing, err := mcpserver.LoadPersistedConfig(opts.configPath)
				if err != nil {
					return err
				}
				nextCfg := mcpserver.PersistedConfig{
					Workspaces:         append(existing.Workspaces, opts.workspaces...),
					WorkspaceRoots:     append(existing.WorkspaceRoots, opts.workspaceRoots...),
					BatchOnly:          existing.BatchOnly,
					NoFileTools:        existing.NoFileTools,
					ComputerUse:        existing.ComputerUse,
					ComputerUseOnly:    existing.ComputerUseOnly,
					BackgroundOnly:     existing.BackgroundOnly,
					AllowedApps:        existing.AllowedApps,
					BatchOnlySet:       batchChanged,
					NoFileToolsSet:     noFileChanged,
					ComputerUseSet:     cuaChanged,
					ComputerUseOnlySet: cuaOnlyChanged,
					BackgroundOnlySet:  bgOnlyChanged,
					AllowedAppsSet:     allowAppsChanged,
				}
				if batchChanged {
					nextCfg.BatchOnly = opts.batchOnly
				}
				if noFileChanged {
					nextCfg.NoFileTools = opts.noFileTools
				}
				if cuaChanged {
					nextCfg.ComputerUse = opts.enableComputerUse
					if !opts.enableComputerUse && !cuaOnlyChanged {
						nextCfg.ComputerUseOnly = false
					}
				}
				if cuaOnlyChanged {
					nextCfg.ComputerUseOnly = opts.computerUseOnly
					if opts.computerUseOnly {
						nextCfg.ComputerUse = true
					}
				}
				if bgOnlyChanged {
					nextCfg.BackgroundOnly = opts.backgroundOnly
				}
				if allowAppsChanged {
					nextCfg.AllowedApps = opts.allowedApps
				}
				savedPath, savedCfg, err := mcpserver.SavePersistedConfig(opts.configPath, nextCfg, false)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\n", locale.T(
					fmt.Sprintf("已保存 MCP 默认配置至 %s（workspaces: %d, workspace_roots: %d, batch_only: %v, no_file_tools: %v, computer_use: %v, computer_use_only: %v, background_only: %v, allowed_apps: %d）", savedPath, len(savedCfg.Workspaces), len(savedCfg.WorkspaceRoots), savedCfg.BatchOnly, savedCfg.NoFileTools, savedCfg.ComputerUse, savedCfg.ComputerUseOnly, savedCfg.BackgroundOnly, len(savedCfg.AllowedApps)),
					fmt.Sprintf("Saved MCP defaults to %s (workspaces: %d, workspace_roots: %d, batch_only: %v, no_file_tools: %v, computer_use: %v, computer_use_only: %v, background_only: %v, allowed_apps: %d)", savedPath, len(savedCfg.Workspaces), len(savedCfg.WorkspaceRoots), savedCfg.BatchOnly, savedCfg.NoFileTools, savedCfg.ComputerUse, savedCfg.ComputerUseOnly, savedCfg.BackgroundOnly, len(savedCfg.AllowedApps)),
				))
				return nil
			}

			bgOnly := opts.backgroundOnly
			bgOnlySet := bgOnlyChanged
			if !bgOnlyChanged && computerUseBackgroundOnlyByEnv() {
				bgOnly = true
				bgOnlySet = true
			}

			srv, err := mcpserver.New(mcpserver.Config{
				Workspaces:           opts.workspaces,
				WorkspaceRoots:       opts.workspaceRoots,
				LockWorkspaces:       opts.lockWorkspaces,
				DisableExec:          opts.noExec,
				BatchOnly:            opts.batchOnly,
				BatchOnlySet:         batchChanged,
				NoFileTools:          opts.noFileTools,
				NoFileToolsSet:       noFileChanged,
				EnableComputerUse:    opts.enableComputerUse || opts.computerUseOnly,
				EnableComputerUseSet: cuaChanged,
				ComputerUseOnly:      opts.computerUseOnly,
				ComputerUseOnlySet:   cuaOnlyChanged,
				ComputerUseDisabled:  computerUseDisabledByEnv(),
				BackgroundOnly:       bgOnly,
				BackgroundOnlySet:    bgOnlySet,
				AllowedApps:          opts.allowedApps,
				AllowedAppsSet:       allowAppsChanged,
				ServeURL:             serveURL,
				ServeToken:           serveToken,
				ServeSocket:          serveSocket,
				WorktreeDir:          opts.worktreeDir,
				ConfigPath:           opts.configPath,
				Version:              Version,
				LogOut:               cmd.ErrOrStderr(),
				Quiet:                opts.quiet,
				LogFile:              strings.TrimSpace(opts.logFile),
			})
			if err != nil {
				return err
			}
			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, stop := process.SignalContext(baseCtx)
			defer stop()
			return srv.Serve(ctx, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}

	flags := cmd.Flags()
	flags.StringArrayVarP(&opts.workspaces, "workspace", "w", nil, locale.T("允许操作的项目目录（可重复指定）", "Project directory to expose (repeatable)"))
	flags.StringArrayVar(&opts.workspaceRoots, "workspace-root", nil, locale.T("将该目录下的直接子仓库及二级分组 Git 仓库作为项目开放（可重复指定）", "Expose direct repositories and 2-level nested Git repos under this directory (repeatable)"))
	flags.BoolVar(&opts.lockWorkspaces, "lock-workspaces", false, locale.T("锁定工作区列表（仅使用本次命令行目录，忽略 ~/.gbx/mcp.json、roots/list 与 workspace_add）", "Serve only CLI --workspace / --workspace-root folders; ignore ~/.gbx/mcp.json, roots/list, and workspace_add"))
	flags.BoolVar(&opts.noExec, "no-exec", false, locale.T("禁用 run_command 与 worktree 创建/合并工具（仅开放文件读写、搜索与基础 Git）", "Disable run_command and worktree tools (expose file, search, and basic Git tools only)"))
	flags.BoolVar(&opts.batchOnly, "batch-only", false, locale.T("隐藏会修改文件或执行命令的单个工具（只保留只读工具、read_batch 与 run_batch），使每轮修改合并为一次授权", "Hide individual mutating tools (keep read-only tools, read_batch, and run_batch) so each round of edits needs one approval"))
	flags.BoolVar(&opts.noFileTools, "no-file-tools", false, locale.T("禁用 edit_file 与 write_file（保留只读文件/搜索/Git/Worktree 与宿主命令执行），适合 Gemini App 等原生可免弹窗改文件的客户端", "Disable edit_file and write_file (keep read-only file/search/Git/worktree and command tools), ideal for hosts with native file editing such as Gemini App"))
	flags.BoolVar(&opts.enableComputerUse, "enable-computer-use", false, locale.T("启用开源桌面、浏览器（AppleScript + 原生 CDP）与移动端控制工具（macOS/Windows ui_* + browser_read_page/browser_eval/browser_tab/browser_cdp + Android/iOS mobile_*，默认关闭，适合 Grok Build / Gemini CLI / Claude Desktop 等非沙盒 MCP 宿主）", "Enable open-source desktop, browser (AppleScript + native CDP) & mobile computer-use tools (macOS/Windows ui_* + browser_read_page/browser_eval/browser_tab/browser_cdp + Android/iOS mobile_*; off by default; intended for non-sandboxed MCP hosts such as Grok Build, Gemini CLI, or Claude Desktop)"))
	flags.BoolVar(&opts.computerUseOnly, "computer-use-only", false, locale.T("仅暴露桌面、浏览器（AppleScript + 原生 CDP）与移动端控制工具（ui_*、browser_*、mobile_* 与对应批处理，省略文件/Git/命令工具且无需工作区），适合已有原生编码工具的宿主（如 Grok Build / Claude Code / Gemini CLI）", "Expose only desktop, browser (AppleScript + native CDP) & mobile computer-use tools (ui_*, browser_*, mobile_*, and read_batch/run_batch; omits file/Git/exec tools and needs no workspace), ideal for agents with built-in coding tools (Grok Build, Claude Code, Gemini CLI)"))
	flags.BoolVar(&opts.backgroundOnly, "background-only", false, locale.T("严格后台免打扰模式：禁止任何前台激活、物理鼠标拖动/移动与全局剪贴板粘贴（也可设 GBX_CUA_BACKGROUND_ONLY=1）", "Strict background-only mode: forbid foreground app activation, physical cursor drag/move, and global clipboard paste (or set GBX_CUA_BACKGROUND_ONLY=1)"))
	flags.StringArrayVar(&opts.allowedApps, "allow-app", nil, locale.T("限定 Computer Use 允许操作的应用名称或 Bundle ID（可重复指定，留空则允许除系统安全弹窗外的常规应用）", "Restrict Computer Use to specific app names or bundle IDs (repeatable; empty allows non-sensitive apps)"))
	flags.StringVar(&opts.serveURL, "serve-url", "", locale.T("显式将 run_command 与 ui_*/browser_read_page/mobile_*（无模型直执行）转发到指定的本地 gbx serve HTTP 回环地址（如 http://127.0.0.1:8080，需配合 --serve-token 或 GBX_MCP_SERVE_TOKEN；也可设 GBX_MCP_SERVE_URL）", "Explicitly forward run_command and ui_*/browser_read_page/mobile_* (provider-free host execution) to a loopback gbx serve HTTP URL (e.g. http://127.0.0.1:8080, paired with --serve-token or GBX_MCP_SERVE_TOKEN; or set GBX_MCP_SERVE_URL)"))
	flags.StringVar(&opts.serveToken, "serve-token", "", locale.T("转发到 --serve-url 时使用的鉴权 token（推荐通过环境变量 GBX_MCP_SERVE_TOKEN 传入）", "Bearer token for --serve-url forwarding (prefer GBX_MCP_SERVE_TOKEN env var)"))
	flags.StringVar(&opts.serveSocket, "serve-socket", "", locale.T("显式将 run_command 与 ui_*/browser_read_page/mobile_*（无模型直执行）转发到由 gbx serve --socket 启动的本地 Unix Socket（也可设 GBX_MCP_SERVE_SOCKET）", "Explicitly forward run_command and ui_*/browser_read_page/mobile_* (provider-free host execution) to a local Unix socket served via `gbx serve --socket` (or set GBX_MCP_SERVE_SOCKET)"))
	flags.StringVar(&opts.worktreeDir, "worktree-dir", "", locale.T("隔离 Git Worktree 的存放根目录（默认 ~/.gbx/serve）", "Base directory for managed Git worktrees (default: ~/.gbx/serve)"))
	flags.StringVar(&opts.configPath, "config", "", locale.T("MCP 工作区配置文件路径（默认 ~/.gbx/mcp.json）", "Path to MCP workspace config file (default: ~/.gbx/mcp.json)"))
	flags.BoolVar(&opts.quiet, "quiet", false, locale.T("静默模式：关闭 MCP 诊断日志输出（不向 stderr 或日志文件写入）", "Quiet mode: disable MCP diagnostic log output (suppress stderr and log file writes)"))
	flags.StringVar(&opts.logFile, "log-file", "", locale.T("将 MCP 诊断日志异步追加写入指定文件而非 stderr", "Append MCP diagnostic logs asynchronously to this file instead of stderr"))
	flags.BoolVar(&opts.save, "save", false, locale.T("将本次指定的 --workspace / --workspace-root 保存到 ~/.gbx/mcp.json 后退出", "Save --workspace / --workspace-root to ~/.gbx/mcp.json and exit"))
	return cmd
}

func init() {
	rootCmd.AddCommand(newMCPServerCommand())
}
