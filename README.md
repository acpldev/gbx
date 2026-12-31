# gbx

**[中文](#中文) · [English](#english)**

> [!IMPORTANT]
> **Unofficial Third-Party Launcher / 非官方第三方启动器**
>
> `gbx` is an independent, unofficial open-source launcher and local provider proxy. It is **not** affiliated with, endorsed by, sponsored by, or an official distribution channel of X.AI LLC (xAI), OpenAI, or any other third-party provider. "Grok" and "Grok Build" are trademarks or product names of X.AI LLC, and all other third-party names belong to their respective owners; they are mentioned solely to describe compatibility.
>
> `gbx` 是独立的非官方开源启动器与本地协议代理，与 X.AI LLC（xAI）、OpenAI 或其他任何第三方服务商均**无隶属、授权或背书关系**，亦**非**任何官方分发渠道。文中提及的 “Grok”、“Grok Build”、“Codex” 等均为各自权利人的商标或产品名称，仅用于说明兼容性。

---

## 中文

`gbx` 是一个独立的非官方第三方启动器与本地协议代理，为深度定制的开源运行时 [gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb)（fork 自开源 [xai-org/grok-build](https://github.com/xai-org/grok-build)）与 Codex 接入 OpenAI / Anthropic 兼容的 API Key 网关并通过本地代理转换协议（另支持 OpenAI 官方 Sign in with ChatGPT 与非核心试验性订阅 OAuth）。

### 开源运行时（`haiboyuwen/gbx-runtime-gb`）

**gbx 与它运行的编程 agent 全部开源，不包含任何闭源组件。**

| 组件 | 许可 | 源码 |
|---|---|---|
| `gbx`（启动器、协议代理、WebUI、MCP） | MIT | [acpldev/gbx](https://github.com/acpldev/gbx) |
| `gbx-runtime-gb`（开源 Grok Build 运行时） | Apache-2.0 | [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb)（fork 自 [xai-org/grok-build](https://github.com/xai-org/grok-build)），固定在 [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) |

上游开源仓库自 2026-09-29 起停留在 **1.0.45**，而 `x.ai/cli` 分发并自动更新的闭源二进制已无法审计源码。`gbx` 的应对方式：

- **从源码编译并对齐开源基线**：每个运行时版本都在 [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) 的公开 GitHub Actions 中编译并附带 `manifest.json`、`SHA256SUMS`、`LICENSE` 与 `THIRD-PARTY-NOTICES`。标签采用 `<上游开源版本>` / `<上游开源版本>-<迭代>`：`v1.0.45` 为对齐上游开源 `xai-org/grok-build` 的纯净基线，**`v1.0.45-1`+** 加入完整的 `Distribution::GBX` 隔离与控制面定制，绝不固定闭源上游二进制。
- **钉死、校验与实时下载进度**：[`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) 钉死目标运行时标签；发布构建校验 `manifest.json` 中提交与四平台归档 SHA-256 并写入二进制。首次启动时打印直连 GitHub Release URL 与实时进度条，下载校验到 `~/.gbx/grok/<标签>-<提交>/`（校验失败拒绝运行；支持 `GBX_GROK_DOWNLOAD_URL` 镜像或手动下载后通过 `GBX_GROK_BIN` 指定）。运行时版本未变时升级 `gbx` 无需重复下载。
- **全面隔离 xAI / Grok 官方专有服务（`v1.0.45-1+`）**：以 `Distribution::GBX` 构建，禁用反馈评分（`/feedback`、`feedback.jsonl`）、xAI 计费与 SuperGrok 推广、自动更新与在线变更日志（`/release-notes`）、云端配置/策略/公告（`/announcements`）、内置遥测/崩溃上报/Mixpanel、xAI 官方登录/受管连接器（`/login`、`/logout`）、云端会话同步/分享/远程工作区（`/share`、Remote Control）、xAI 媒体/语音/在线文档（`/imagine`、`/imagine-video`、`/voice`、`/docs`）以及 `/etc/grok` / macOS `ai.x.grok` MDM；统一替换欢迎界面、终端标题、桌面通知与 OTel tracer（`gbx-runtime`）。完整禁用模块、拦截端点与替代行为清单见 [haiboyuwen/gbx-runtime-gb — Disabled & Restricted Upstream Grok Build Features](https://github.com/haiboyuwen/gbx-runtime-gb#disabled--restricted-upstream-grok-build-features-xai--grok-api-isolation)。
- **与官方 `grok` 零冲突**：运行时仅读取 `GBX_` 前缀变量并自动清除无前缀 `GROK_*` / `XAI_API_KEY`；托管主目录隔离在 `~/.gbx/grok`（`sessions` 软链至 `~/.gbx/sessions` 统一 CLI / ACP / Serve 会话；独立运行 `gbx-runtime-gb` 默认落盘至 `~/.gbx/runtime`）。随时可用 `gbx version` / `gbx doctor` 核对当前版本与来源：

```text
$ gbx version
gbx version v1.0.1-1
Grok Build 1.0.45-1 (haiboyuwen/gbx-runtime-gb@<commit>)
```

### 安装与快速开始

一行命令安装或升级（自动校验 `SHA256SUMS` 并配置 `PATH`；可选 `GBX_VERSION`、`GBX_INSTALL_DIR`、`GBX_NO_MODIFY_PATH=1`）：

```bash
# macOS / Linux
curl -fsSL https://acpldev.github.io/install.sh | bash
```

```powershell
# Windows (PowerShell)
irm https://acpldev.github.io/install.ps1 | iex
```

也可从 [Releases](https://github.com/acpldev/gbx/releases) 下载对应平台 `.gz` 解压至 `PATH`，或通过 Go 安装（`go install github.com/acpldev/gbx@latest`）。macOS / Linux Release 二进制已钉死开源运行时，无需另装；Windows 与 `go install` 构建依次查找 `GBX_GROK_BIN`、`PATH` 中的 `grok` 与 `~/.grok/bin/grok`（设置 `GBX_GROK_BIN` 亦可覆盖固定版本）。

```bash
# 1. 配置 API Key / 第三方网关（单页 TUI：填 Endpoint 与 Key → Auto Configure → Save & Activate）
gbx set deepseek

# 2. 启动会话
gbx                                # 用当前激活的 provider 启动
gbx --provider deepseek -p "你好"  # 仅本次指定 provider，不改默认选择
gbx doctor                         # 只读体检；加 --probe 才会逐个测模型（计费）
```

> [!NOTE]
> **OAuth 登录说明（`gbx oauth`）**  
> `gbx oauth gpt` 使用 **OpenAI 官方开源 Sign in with ChatGPT 流程**（需有效 ChatGPT Plus / Pro 订阅，不支持 Free 账号；动态 `client_id` + JWKS 校验，直连 `https://api.openai.com/v1`）。其余第三方订阅后端（`grok`/`qoder`/`kimi`/`kiro`/`autoclaw`/`cursor`）为非核心试验功能，存在第三方账号风控与条款风险，**后续版本可能移除**；建议优先使用 API Key 提供商（`gbx set`）或官方 `gbx oauth gpt`。

未知参数会直接透传给运行时并可能启动计费会话；`--provider` 需放在运行时参数之前（亦可写成 `--provider=deepseek`）；使用 `gbx grok <subcmd>` 可调用运行时同名子命令（如 `gbx grok doctor`）。运行 `gbx use default` 可切回未托管的原生模式。

### 常用命令

| 命令 | 作用 |
|---|---|
| `gbx set [name]` | 新增 / 修改 provider（TUI）；`-m <model>` 设默认模型，`--helper-model <model>` 设辅助模型 |
| `gbx ls [-a]` / `gbx use <name>` / `gbx preview [name]` | 列出 / 切换 / 预览 provider 配置；`gbx use default` 切回原生模式 |
| `gbx --provider <name> [参数]` | 本次启动临时指定 provider，不改变默认选择 |
| `gbx provider cp\|mv\|rm\|models\|preview` | provider 管理与模型池探测 |
| `gbx acp [ls\|reload\|restart\|logs]` | ACP v1 IDE 代理（GoLand / Zed 等），原生 4 模式与无重启原地热刷新 |
| `gbx serve [run\|start\|status\|stop]` | 本地浏览器 WebUI（默认关页面自动退出，`start` 后台常驻） |
| `gbx mcp-server [-w <dir>]` | 独立 MCP `stdio` 本地编码、桌面/移动 Computer Use 与原生 CDP 服务 |
| `gbx codex [run\|start\|status\|stop]` | Codex / ChatGPT 桌面端与 CLI 代理接入 |
| `gbx cloud login\|push\|pull\|status\|remote\|tag\|logout` | 加密云同步（Google Drive / iCloud） |
| `gbx oauth <name> [alias]` / `gbx oauth prune` | OpenAI Sign in with ChatGPT（`gpt`）与试验性订阅登录 / 清理未使用凭据 |
| `gbx skills [list\|install\|remove\|show\|path]` | 管理内置平台 Agent Skills（Android / iOS / macOS / Windows / Chrome / Local Coding） |
| `gbx bypass [on\|off]` | 启动时附加 `--always-approve`（仅限可信环境） |
| `gbx log [on\|off] [--level debug]` | 会话代理日志默认级别（默认关闭，写入 `~/.gbx/logs/`） |
| `gbx lang [zh\|zh-TW\|en]` | 界面与运行时 TUI 语言（`GBX_LANG` > 配置 > 系统） |
| `gbx doctor` / `update` / `version` / `completion` | 诊断 / 升级 / 版本 / Shell 补全 |

所有子命令均支持 `--help`。

### Provider、模型与会话内控制

#### 协议与重试保障

`gbx` 在 `127.0.0.1` 上以每次会话随机生成的凭据提供 Responses 与 Chat Completions 接口，并统一通过 Responses 协议转换各上游后端：

| 来源 | 上游协议 |
|---|---|
| OpenAI Chat 网关 / Kimi（试验性 OAuth） | Chat Completions |
| OpenAI Responses 网关 / GPT（Sign in with ChatGPT）/ Grok（试验性 OAuth） | Responses（Sign in with ChatGPT 直连 `https://api.openai.com/v1`） |
| models.dev 混合网关 | 按模型自动选择：Responses、Chat Completions 或 Anthropic Messages |
| Cursor（试验性 OAuth） | Connect 双向 Agent 流 |
| Kiro / Qoder（试验性 OAuth） | Amazon Q / COSY |
| AutoClaw（试验性 OAuth） | 受管 Chat Completions 代理 |

429 / 5xx 默认最多快速重试两次（500ms、1s），永久配额与 ChatGPT 共享用量上限 429 不重试，上游提供更长 `Retry-After` 时立即透传；各 OAuth 后端独立处理 401 刷新并拒绝认证/刷新/模型请求跨来源重定向。

#### 会话内斜杠命令与控制面

托管启动 `gbx-runtime-gb` 时，`gbx` 通过本机 `127.0.0.1` 的 `ControlGateway`（`GBX_CONTROL_BASE_URL`，会话级临时密钥 `GBX_XAI_API_KEY`，零真实上游凭据暴露）提供：

- **`/provider <provider> [model] [effort] [--save]`**（别名 `/p`；`/provider` 或 `/provider list` 查看列表）：
  - 与 `/model` 一致的 **三段式交互选择器**：**选择 Provider** → **选择模型**（展示包装后的人类可读模型名）→ **选择推理强度**（按 `Esc` 逐级返回）。
  - Provider 声明模型积分倍率时（如 Qoder、Kiro），自动显示倍率标记（`0.3×`、`2×`、`8×`、`0× (free)`；未声明时不显示；`/model` 与 `/helper-model` 同样支持）。
  - 会话内热切换 provider 运行时而无需重启会话，运行时按 `<provider> / <模型名>` 维度独立归因并保留累计 token 统计；加 `--save`（或 `-s` / `--persist`）同步写入 `~/.gbx/config.yaml`。
- **`/usage` 与 `/session-info`**：
  - `/usage` 组合展示两类数据：① 由 `gbx` `GET /gbx/v1/usage` 提供的 provider 套餐、实时额度/积分、传输状态与代理日志路径，支持 **Qoder OAuth**（实时 Plan/Team Credits 与 Add-on Credits 及状态栏剩余积分）、**OpenRouter**（按域名自动探测）、**NewAPI / OneAPI**（`usage.type: newapi|oneapi`）、**自定义额度 URL**（`usage.type: custom`）以及手动 `usage:` YAML 配置；② 由 `gbx-runtime-gb` 自身统计的会话累计 token 用量、Prompt Cache 命中率及按 `<provider> / <人类可读模型名>` 分组的明细（`gbx` 代理不再对 Grok Build 会话做 token / 缓存命中率拦截）。
  - `/session-info` 在基础会话信息外补充当前 `gbx` `Provider`、`Plan`、运行时计算的 `Cache Hit` 与 `GBX Proxy Log` 路径。
- **`/helper-model [show|clear|<role> <model|clear>|<model>] [--save]`**（按角色辅助模型路由）：
  - 运行时为每次推理请求自动附带 `x-gbx-role` 头（`main` / `summary` / `compact` / `classifier` / `subagent`）。代理将 `summary`、`compact`、`classifier` 路由至对应 `helperModels.<role>`（未设时回退全局 `helperModel`），`subagent` 仅在显式绑定 `helperModels.subagent` 时覆盖，`main` 永不改写。
- **`/log [on|off|info|debug|path]`**：动态查看或切换当前会话的代理日志级别（`on` 为 `debug` 别名）与路径，无需重启会话（原 `/transcript` 保持不变）；以 `logLevel: debug` 启动时，`gbx` 还会自动配对运行时调试日志（`GBX_GROK_DEBUG_LOG=~/.gbx/logs/gbx-debug-runtime-grok_<id>.log`，保留用户显式覆盖并随 `PruneSessionLogs` 自动清理）。
- **上下文窗口与多模态切换护栏**：在活跃会话执行 `/model` 或 `/provider` 切换前，自动校验当前上下文是否达到目标模型窗口阈值（默认 `85%`）以及目标模型是否支持当前会话中的图片；触发时弹出护栏提供 **先压缩再切换**（自动 `/compact` 后接续切换）、**直接切换** 或 **取消**。
- **实时重试进度、缓存命中率与限流恢复**：
  - 回合运行期间按 1 秒轮询 `GET /gbx/v1/status`（空闲时零轮询），在加载动画中实时显示代理重试或切号状态（代理响应附带 `X-GBX-Retry-Count`）；命中 Prompt Cache 时由运行时直接计算命中率并在状态栏（`缓存 N%` / `cache N%`）、`/usage` 与 `/session-info` 中展示。
  - 遇到 `429` 限流、配额耗尽或 `401` 凭据过期时，自动渲染可操作的恢复横幅，列出可用备选 Provider 并给出 `/provider <name>` 切换指引而不丢失当前会话。
- **双语 TUI 与多目录 Skills**：自动注入 `GBX_LANG`（`zh` / `en`）与 `GBX_SKILLS_DIRS`（默认 `~/.gbx/skills`、`~/.agents/skills`、`~/.grok/skills`），按项目目录 > `GBX_SKILLS_DIRS` 优先级去重发现本地 Skills。

#### 统一退出摘要

启动时不再打印旧版 `Using provider ...` stderr 横幅。退出交互式会话时，`gbx-runtime-gb` 将会话元数据（含当前模型、人类可读模型名及运行时统计的累计 token 与按 `<provider> / <模型名>` 分组明细）写入 `GBX_EXIT_META_FILE` 并静默重复提示，由 `gbx` 直接渲染统一摘要（零代理侧 token 拦截；指定 `--json` / `--output-format json` 时自动静默）：

```text
── gbx ─────────────────────────────────────────────────
  Title:    会话标题
  Provider: qoder (Sonus)
  Tokens:   12.4K in (4.0K cached) · 2.5K out (3 reqs)
  Resume:   gbx --resume <id>
  Log:      ~/.gbx/logs/gbx-debug-grok_<id>.log
  Runtime:  ~/.gbx/logs/gbx-debug-runtime-grok_<id>.log   # 仅 debug 调试会话且运行时写入后显示
────────────────────────────────────────────────────────
```

> 多模型或跨 `/provider` 热切换会话还会自动列出 `<provider> / <人类可读模型名>` 分项明细；使用 `gbx --provider <name>` 启动或会话内 `/provider` 未加 `--save` 切换时，`Resume:` 会自动携带 `gbx --provider <name> --resume <id>`。

### IDE 接入（`gbx acp`）

```bash
gbx acp --id goland                        # 作为命名 ACP v1 stdio 代理接入 GoLand / Zed 等 IDE
gbx acp --id goland --mode yolo            # 指定初始 Session Mode（default | auto | plan | yolo）
gbx acp ls [--json]                        # 查看在线 ACP 实例与当前 Provider
gbx acp reload goland -p deepseek          # 原地热刷新 Provider/模型/MCP，不中断会话
gbx acp restart goland [--exit]            # 重建底层 worker（--exit 优雅退出以升级二进制）
gbx acp logs goland -f                     # 查看或追踪 ~/.gbx/logs/acp/<id>.log（满 5 MiB 自动轮转）
```

- **原生 ACP 4 模式与 Provider 切换**：`gbx-runtime-gb` 原生广播 `default`、`auto`、`plan`、`bypassPermissions` 4 种标准 `SessionMode` 与 `provider` `SessionConfigOption`，可在 GoLand / Zed 界面内直接切换权限模式与 `gbx` Provider，并支持 `_x.ai/gbx/reload_provider_models`、`_x.ai/gbx/reload_mcp` 与 `_x.ai/gbx/usage` 扩展方法。
- **无重启原地热刷新**：`gbx acp reload [id] [-p <provider>]` 直接经 `ControlGateway` 原地热切换运行时并刷新模型与 MCP，无需杀死 worker 或重放 `session/load`；在 `restart`、`--force`、切换原生 `default` 或旧版 `grok` 二进制时自动回退为安全重建 worker。
- **实例控制与统一会话**：传入 `--id`（或 `GBX_ACP_ID`）时注册 `127.0.0.1` 受鉴权控制端点（`~/.gbx/run/acp/<id>.json`），默认启用 `--no-leader`，通过 `/gbx/mcp` 提供内置 Computer Use，并与 `gbx` / `gbx serve` 共享 `~/.gbx/sessions`（`--shared-sessions` 可退出隔离）。

### 浏览器会话（`gbx serve`）

```bash
gbx serve                        # 等同 gbx serve run：打开浏览器，关闭所有标签页自动退出
gbx serve run -p deepseek -w .   # 指定 provider 与项目目录
gbx serve start [-o]             # 后台常驻运行（关闭浏览器不退出）
gbx serve status / gbx serve stop
```

提供对话流式输出、工具审批、项目文件与 Git 面板、独立会话 Git worktree、网页终端（`--no-shell` 可关闭）、沙箱策略（`--sandbox workspace|off`）、Provider / OAuth / 云同步设置。服务仅监听 `127.0.0.1`（或 `--socket` 权限 `0600` Unix socket），常用选项：`-p`、`--workspace` / `-w`、`--workspace-root`、`-m`/`--model`、`--effort`、`--port`、`--no-open`、`--no-computer-use`。

- **持久化 ACP Worker 池**：按工作区、沙箱配置与 Computer Use 策略复用常驻 ACP worker——多轮对话免重建、免重放 `session/load`，跨轮保持 MCP 连接，托管 Provider 间支持原地热切换，worker 异常崩溃时自动通过 `session/load` 恢复。
- **内置 `/gbx/mcp` 与统一用量接口**：托管 worker 经 `ControlGateway` 的 Streamable HTTP `/gbx/mcp` 提供 Computer Use；回合 token 消耗直接读取 ACP 运行时返回的 `PromptResponse.Usage`（不再在代理层做 token 拦截）；API 统一返回包装后的人类可读模型名、可选 `rate_multiplier`/`rate_unit`，以及只读鉴权接口 `GET /api/usage`（支持 `?provider=`、`?session=`、`?refresh=1`，返回套餐、实时额度/积分、传输状态与日志路径）。
- **与 CLI 会话互通**：底层会话统一保存在 `~/.gbx/sessions`（浏览器时间线元数据保存在 `~/.gbx/serve/sessions/`），可直接用 `gbx --resume <id>` 在终端继续同一对话。

### 内置与独立 MCP（`gbx mcp-server`）

- **内置回环 Computer Use MCP（`/gbx/mcp`）**：托管模式下的 `gbx` CLI、`gbx acp` 与 `gbx serve` 直接在 `ControlGateway` 的本机回环 `/gbx/mcp` 上提供 MCP Streamable HTTP（`2025-03-26`，Bearer 鉴权）并通过 `GBX_BUILTIN_MCP_URL` + `GBX_BUILTIN_MCP_NAME=gbx-computer-use` 注入运行时——零 `~/.grok/config.toml` 修改、零每轮 `gbx mcp-server` stdio 子进程（设 `GBX_NO_COMPUTER_USE=1` 全局关闭）。
- **独立 `gbx mcp-server`**：无需配置模型即可通过 MCP `stdio` 向外部 AI 宿主（如 Gemini App）暴露本地工作区编码工具（文件读写/搜索、Git、worktree、命令执行、`read_batch`/`run_batch`），并可通过 `--enable-computer-use` / `--computer-use-only` 开启 macOS / Windows 后台桌面控制（`ui_*`）、Android / iOS 移动设备控制（`mobile_*`）以及**零依赖纯 Go 原生 CDP 浏览器自动化**（`browser_cdp`、`browser_tab`、`browser_read_page`、`browser_eval`，无需 Node.js / Playwright / Puppeteer，默认持久化 `~/.gbx/cdp-profile`）。

### Codex 模型接入

```bash
gbx codex run              # 接入当前 provider 并打开桌面端（退出应用自动停止并还原）
gbx codex run deepseek -r  # 指定 provider；若应用已运行则平滑重启
gbx codex run -i           # 独立模式（--independent / --solo，不依赖 OpenAI 账号 / 额度）
gbx codex run -a codex     # 指定打开 Codex.app（默认优先 ChatGPT.app）
gbx codex start            # 后台模式（适合 Codex CLI / IDE / Linux）
gbx codex stop             # 停止代理并还原 ~/.codex/config.toml
```

- **首次使用**：先打开一次 Codex / ChatGPT 生成配置；代理仅管理 `~/.codex/config.toml`（支持 `CODEX_HOME`），`gbx use` 不影响运行中的代理。
- **共享 / 独立模式**：共享模式（默认）保留原生 OpenAI 登录与模型，仅第三方模型走本地代理；额度耗尽或无 OpenAI 账号时用 `-i` 切独立模式，`-s` 切回共享。历史会话绑定创建时的模式，跨模式继续请新开或分叉会话。
- **多 Provider、上下文与菜单栏**：用 `-w <name>`（可重复，`-w ''` 清空）挂载多个 provider，`-R` 重新探测模型；沿用 provider 上下文预设（Default 200K / `[1m]` 1M，Balanced 500K / 800K，85% 压缩）；macOS 状态栏提供快捷切换与断开（无桌面环境设 `GBX_PROXY_NO_MENUBAR=1`）；排查日志见 `~/.gbx/proxy/proxy.log`。

### 云同步

`gbx cloud login`（默认 Google Drive；macOS 也可 `gbx cloud login icloud`）之后使用 `gbx cloud push` / `pull`。无浏览器环境（SSH、Cloud Shell、无图形界面的 Linux）自动改为打印授权链接并在终端粘贴回 `127.0.0.1` 跳转地址（`--no-browser` / `--no-browser=false` 可强制指定）。同步 `config.yaml` 与 `auth/*.json`，gzip 压缩后以 AES-256-GCM 加密（Google Drive 仅申请 `drive.appdata` 权限）；密钥随云端 profile 保存，新设备登录同一账号即可 `pull`，冲突时停止而不静默覆盖。

### 配置参考

- **核心文件与目录**：
  - `~/.gbx/config.yaml`：保存 provider、当前选择、语言、权限绕过与日志级别（**含明文 API Key，勿提交或外传**）。
  - `~/.gbx/auth/*.json`：保存 OAuth 凭据（权限 `0600`）。
  - `~/.gbx/grok` / `~/.gbx/sessions`：托管运行时主目录与 CLI / ACP / Serve 共享会话目录（独立运行 `gbx-runtime-gb` 默认主目录为 `~/.gbx/runtime`）。
- **Provider 协议与模型配置**：
  - API Key provider 的 `type` 可选 `openai`（Chat Completions）或 `openai_responses`（OAuth provider 由其后端决定）。
  - 默认模型通过 `gbx set -m <model>` 或 TUI 设置；辅助模型通过 `gbx set --helper-model <model>` 或会话内 `/helper-model` 设置，亦可在 YAML 中通过 `helperModels:` 按角色覆写（配置 `helperModel` 或 `helperModels.summary` 后自动开启 `GBX_GROK_PROMPT_SUGGESTIONS=true` 与 `GBX_GROK_TURN_SUMMARY=1`，未配置时默认关闭，均可由环境变量显式覆盖）。
  - Codex 上下文预设支持 `Default`、`Balanced 500K` 与 `Balanced 800K`；可用 `gbx preview` 查看实际传给运行时的模型与推理强度。

```yaml
providers:
  my-gateway:
    # ...
    helperModel: "fast-mini"   # 可选：全局辅助模型（summary / compact / classifier 回退）
    helperModels:              # 可选：按角色覆盖（subagent 仅显式指定时生效）
      summary: "fast-mini"
      compact: "fast-mini"
      classifier: "fast-mini"
      subagent: "mid-tier"
    usage:
      plan: "Pro"              # 可选：自定义套餐名
      type: "auto"             # auto | openrouter | newapi | oneapi | custom | none
      url: "https://..."       # 可选：custom / newapi / oneapi 额度接口地址
      monthlyBudgetUsd: 50     # 可选：月度 USD 预算上限
```

- **主要隔离环境变量（`GBX_*`）**：

| 环境变量 | 说明 |
|---|---|
| `GBX_GROK_HOME` | 覆盖运行时主目录（托管默认 `~/.gbx/grok`，独立运行时默认 `~/.gbx/runtime`） |
| `GBX_GROK_BIN` / `GBX_GROK_DOWNLOAD_URL` | 指定本地运行时二进制路径 / 自定义下载镜像基址 |
| `GBX_GROK_*` / `GBX_XAI_API_KEY` | 隔离后的运行时配置与会话临时回环鉴权密钥（自动清除无前缀 `GROK_*` / `XAI_API_KEY`） |
| `GBX_CONTROL_BASE_URL` | 回环控制面地址（`http://127.0.0.1:<port>/gbx/v1`） |
| `GBX_PROVIDER_NAME` | 启动时传给运行时的当前激活 Provider 名称（用于首轮即精确归因 `<provider> / <模型名>`） |
| `GBX_BUILTIN_MCP_URL` / `GBX_BUILTIN_MCP_NAME` | 内置回环 Streamable HTTP MCP 地址与服务名（默认 `gbx-computer-use`） |
| `GBX_NO_COMPUTER_USE=1` | 全局关闭内置桌面/移动端 Computer Use |
| `GBX_LANG` | 覆盖 CLI 与运行时 TUI 语言（`zh` / `zh-TW` / `en`） |
| `GBX_SKILLS_DIRS` | 自定义多目录本地 Skills 扫描列表（默认 `~/.gbx/skills`、`~/.agents/skills`、`~/.grok/skills`） |
| `GBX_RESUME_CMD` / `GBX_EXIT_META_FILE` | 退出摘要恢复命令前缀与结构化退出元数据文件路径 |

### 开发与许可

```bash
gofmt -l .            # 必须为空
go vet ./... && go test -race ./...
go build -o /tmp/gbx-verify .
```

- 勿把 `gbx` 当测试工具直接运行（未知参数会启动计费会话）；使用 `go test` 与 `--help`，并隔离 `HOME` / `USERPROFILE`。
- 开发文档：[AGENTS.md](AGENTS.md)、[docs/development-architecture.md](docs/development-architecture.md)、[docs/computer-use-optimizations.md](docs/computer-use-optimizations.md)、`internal/oauthproxy/doc.go`、[docs/cloud-sync-v2-design.md](docs/cloud-sync-v2-design.md)。
- 许可：`gbx` 采用 MIT；开源运行时（`haiboyuwen/gbx-runtime-gb`，fork 自 `xai-org/grok-build`）采用 Apache-2.0（[`third_party/grok-build/LICENSE`](third_party/grok-build/LICENSE)）；其他第三方声明见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。

---

## English

`gbx` is an independent, unofficial third-party launcher and local provider proxy connecting our customized open-source runtime [gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) (forked from open-source [xai-org/grok-build](https://github.com/xai-org/grok-build)) and Codex to OpenAI / Anthropic-compatible API-key gateways (plus official OpenAI Sign in with ChatGPT and experimental, non-core subscription OAuth backends).

### Open-source runtime (`haiboyuwen/gbx-runtime-gb`)

**Both `gbx` and the coding agent it runs are fully open source, with zero closed-source components.**

| Component | License | Source |
|---|---|---|
| `gbx` (launcher, proxy, WebUI, MCP) | MIT | [acpldev/gbx](https://github.com/acpldev/gbx) |
| `gbx-runtime-gb` (open-source Grok Build runtime) | Apache-2.0 | [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) (forked from [xai-org/grok-build](https://github.com/xai-org/grok-build)), pinned in [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) |

Because upstream open-source Grok Build has remained at **1.0.45** since 2026-09-29 while the self-updating `x.ai/cli` binary has no published source, `gbx` takes a strict open-source approach:

- **Built from source with upstream-aligned versioning**: every runtime release is built in public GitHub Actions on [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) with `manifest.json`, `SHA256SUMS`, `LICENSE`, and `THIRD-PARTY-NOTICES`. Tags follow `<upstream>` / `<upstream>-<fork>`: `v1.0.45` is the clean upstream-aligned open-source baseline, while **`v1.0.45-1`+** adds full `Distribution::GBX` isolation and control-plane customizations — never pinning closed-source upstream binaries.
- **Pinned, verified & live download progress**: [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) pins the runtime release tag; release builds verify `manifest.json` commit SHAs and 4-platform archive SHA-256 digests and stamp them into `gbx`. First launch prints the direct GitHub Release URL with a live download progress bar, verifies SHA-256 into `~/.gbx/grok/<tag>-<commit>/`, and refuses mismatched binaries (supports `GBX_GROK_DOWNLOAD_URL` mirrors or manual download via `GBX_GROK_BIN`). Subsequent `gbx` upgrades skip re-downloading when the pinned runtime release is unchanged.
- **xAI / Grok proprietary services disabled (`v1.0.45-1+`)**: built with `Distribution::GBX`, disabling feedback & ratings (`/feedback`, `feedback.jsonl`), xAI billing & SuperGrok CTAs, self-updater & online changelog (`/release-notes`), remote cloud config/policies/announcements (`/announcements`), built-in xAI telemetry/Sentry/Mixpanel, xAI official login & managed connectors (`/login`, `/logout`), cloud session sync/sharing/remote workspaces (`/share`, Remote Control), xAI media/voice/online docs (`/imagine`, `/imagine-video`, `/voice`, `/docs`), and `/etc/grok` / macOS `ai.x.grok` MDM, while rebranding welcome chrome, terminal titles, desktop notifications, and the OTel tracer (`gbx-runtime`) to `gbx`. See the full restriction matrix in [haiboyuwen/gbx-runtime-gb — Disabled & Restricted Upstream Grok Build Features](https://github.com/haiboyuwen/gbx-runtime-gb#disabled--restricted-upstream-grok-build-features-xai--grok-api-isolation).
- **Zero collision with official `grok`**: runtime processes read only `GBX_`-prefixed env vars while `gbx` scrubs unprefixed `GROK_*` / `XAI_API_KEY`; managed launches isolate runtime home at `~/.gbx/grok` (symlinking `sessions` to `~/.gbx/sessions` across CLI, ACP, and Serve; standalone `gbx-runtime-gb` defaults to `~/.gbx/runtime`). Inspect active versions anytime with `gbx version` / `gbx doctor`:

```text
$ gbx version
gbx version v1.0.1-1
Grok Build 1.0.45-1 (haiboyuwen/gbx-runtime-gb@<commit>)
```

### Install & quick start

One-line install or upgrade (verifies `SHA256SUMS` and updates `PATH`; optional `GBX_VERSION`, `GBX_INSTALL_DIR`, `GBX_NO_MODIFY_PATH=1`):

```bash
# macOS / Linux
curl -fsSL https://acpldev.github.io/install.sh | bash
```

```powershell
# Windows (PowerShell)
irm https://acpldev.github.io/install.ps1 | iex
```

Alternatively download the platform `.gz` archive from [Releases](https://github.com/acpldev/gbx/releases) onto your `PATH`, or install with Go (`go install github.com/acpldev/gbx@latest`). macOS and Linux release binaries pin the open-source runtime automatically; Windows and `go install` builds look up `GBX_GROK_BIN`, `grok` on `PATH`, then `~/.grok/bin/grok` (`GBX_GROK_BIN` also overrides the pinned copy).

```bash
# 1. Configure an API-key gateway (single-page TUI: Endpoint + Key → Auto Configure → Save & Activate)
gbx set deepseek

# 2. Launch a session
gbx                                 # launch with active provider
gbx --provider deepseek -p "hello"  # use deepseek once without changing default
gbx doctor                          # read-only checks; --probe tests models (billed)
```

> [!NOTE]
> **OAuth login (`gbx oauth`)**  
> `gbx oauth gpt` uses **OpenAI's official open-source Sign in with ChatGPT flow** (requires an eligible ChatGPT Plus/Pro plan — Free accounts are not supported; dynamic `client_id` + JWKS verification talking directly to `https://api.openai.com/v1`). Other third-party subscription backends (`grok`, `qoder`, `kimi`, `kiro`, `autoclaw`, `cursor`) remain experimental, non-core features with account/ToS risk and **may be removed in a future release**; prefer API-key providers (`gbx set`) or official `gbx oauth gpt`.

Extra arguments pass through to the runtime and can start a billed session. Put `--provider` before runtime args (or use `--provider=deepseek`). Use `gbx grok <subcmd>` to invoke runtime subcommands of the same name (e.g. `gbx grok doctor`), and `gbx use default` to switch back to unmanaged native mode.

### Commands

| Command | Purpose |
|---|---|
| `gbx set [name]` | Add / edit a provider (TUI); `-m <model>` sets default model, `--helper-model <model>` helper model |
| `gbx ls [-a]` / `gbx use <name>` / `gbx preview [name]` | List / switch / preview provider overlay; `gbx use default` for native mode |
| `gbx --provider <name> [args]` | Use a provider for one launch without changing the active selection |
| `gbx provider cp\|mv\|rm\|models\|preview` | Provider management and model pool probing |
| `gbx acp [ls\|reload\|restart\|logs]` | ACP v1 IDE proxy (GoLand / Zed, etc.) with native 4-mode & in-place hot reload |
| `gbx serve [run\|start\|status\|stop]` | Local browser WebUI (auto-exit on tab close, or `start` detached in background) |
| `gbx mcp-server [-w <dir>]` | Standalone MCP `stdio` server for coding tools, desktop/mobile Computer Use & native CDP |
| `gbx codex [run\|start\|status\|stop]` | Connect providers to ChatGPT / Codex desktop apps and CLI |
| `gbx cloud login\|push\|pull\|status\|remote\|tag\|logout` | Encrypted sync (Google Drive / iCloud) |
| `gbx oauth <name> [alias]` / `gbx oauth prune` | Official OpenAI Sign in with ChatGPT (`gpt`) & experimental logins / prune unused credentials |
| `gbx skills [list\|install\|remove\|show\|path]` | Manage bundled platform Agent Skills (Android, iOS, macOS, Windows, Chrome, Local Coding) |
| `gbx bypass [on\|off]` | Append `--always-approve` on launch (trusted environments only) |
| `gbx log [on\|off] [--level debug]` | Default per-session proxy log level (off by default, in `~/.gbx/logs/`) |
| `gbx lang [zh\|zh-TW\|en]` | CLI & runtime TUI language (`GBX_LANG` > config > system) |
| `gbx doctor` / `update` / `version` / `completion` | Diagnose / upgrade / version / shell completions |

Every subcommand supports `--help`.

### Providers, models & in-session controls

#### Protocols & reliability

`gbx` serves Responses and Chat Completions on `127.0.0.1` with a random per-session key, converting upstream backends through Responses:

| Source | Upstream protocol |
|---|---|
| OpenAI Chat gateway / Kimi (experimental OAuth) | Chat Completions |
| OpenAI Responses gateway / GPT (Sign in with ChatGPT) / Grok (experimental OAuth) | Responses (`https://api.openai.com/v1` for Sign in with ChatGPT) |
| models.dev mixed gateway | Per model: Responses, Chat Completions, or Anthropic Messages |
| Cursor (experimental OAuth) | Connect bidirectional agent stream |
| Kiro / Qoder (experimental OAuth) | Amazon Q / COSY |
| AutoClaw (experimental OAuth) | Managed Chat Completions proxy |

429 / 5xx normally get at most two quick retries (500 ms, 1 s), skipping permanent quota and ChatGPT shared usage-limit 429s and relaying longer `Retry-After` headers immediately. OAuth backends handle 401 refresh independently and refuse cross-origin redirects on auth, refresh, and model requests.

#### In-session slash commands & loopback control plane

Managed `gbx-runtime-gb` launches connect to `gbx`'s `127.0.0.1` `ControlGateway` (`GBX_CONTROL_BASE_URL`, ephemeral bearer key `GBX_XAI_API_KEY`, zero upstream secrets exposed):

- **`/provider <provider> [model] [effort] [--save]`** (alias `/p`; `/provider` or `/provider list` to list):
  - **3-stage interactive chained picker** mirroring `/model`: **Pick provider** → **Pick model** (wrapped human-facing display names) → **Pick reasoning effort** (`Esc` steps back).
  - Displays provider-advertised credit usage multipliers (`0.3×`, `2×`, `8×`, `0× (free)` for Qoder/Kiro; omitted cleanly when absent; also in `/model` and `/helper-model`).
  - Hot-switches the active provider runtime in-process without restarting the session while the runtime preserves cumulative token accounting attributed per `<provider> / <model>`; `--save` (or `-s` / `--persist`) persists `active_provider` to `~/.gbx/config.yaml`.
- **`/usage` & `/session-info`**:
  - `/usage` combines: (1) provider metadata, live quotas/credits, transport status, and proxy log path from `gbx`'s `GET /gbx/v1/usage` — supporting **Qoder OAuth** (live Plan/Team & Add-on credits + status-bar indicator), **OpenRouter** (auto-detected by host), **NewAPI / OneAPI** (`usage.type: newapi|oneapi`), **custom quota URLs** (`usage.type: custom`), and manual `usage:` YAML config; and (2) runtime-tracked session token totals, prompt cache hit %, and per-`<provider> / <display model>` breakdown directly from `gbx-runtime-gb` (`gbx`'s `ControlGateway` no longer intercepts or aggregates Grok Build token/cache-hit counts).
  - `/session-info` augments session metadata with active `gbx` `Provider`, `Plan`, runtime-computed `Cache Hit`, and `GBX Proxy Log`.
- **`/helper-model [show|clear|<role> <model|clear>|<model>] [--save]`** (per-role helper routing):
  - The runtime tags outgoing requests with `x-gbx-role` (`main`, `summary`, `compact`, `classifier`, `subagent`). `ControlGateway` routes `summary`, `compact`, and `classifier` to `helperModels.<role>` (falling back to global `helperModel`), routes `subagent` only when `helperModels.subagent` is explicitly set, and never rewrites `main`.
- **`/log [on|off|info|debug|path]`**: inspects or dynamically toggles live proxy session logging (`on` aliases `debug`) without restarting (`/transcript` remains canonical); when launched with `logLevel: debug`, `gbx` automatically pairs a runtime debug log (`GBX_GROK_DEBUG_LOG=~/.gbx/logs/gbx-debug-runtime-grok_<id>.log`, respecting explicit user overrides and pruned alongside proxy logs).
- **Context-window & modality switch guard**: before `/model` or `/provider` switches in an active session, checks current context usage against the target model's threshold (default `85%`) and image-modality compatibility; when triggered, prompts with **Compact then switch** (auto-resuming after `/compact`), **Switch anyway**, or **Cancel**.
- **Live retry spinner, prompt cache hit pill & 429/quota/401 recovery**:
  - Polls `GET /gbx/v1/status` every 1s only while a turn is running (zero idle polling) to surface proxy `retrying` / `switching_account` progress in the turn spinner (proxied responses also attach `X-GBX-Retry-Count`); prompt cache hit rates (>0%) are computed directly by the runtime and shown in the status bar (`cache N%` / `缓存 N%`), `/usage`, and `/session-info`.
  - On `rate_limit` (`429`), `quota_exceeded`, or `auth_expired` (`401`) turn errors, shows an actionable recovery banner listing ready alternative providers and `/provider <name>` hints without losing the session.
- **Bilingual TUI & multi-directory skills**: automatically injects `GBX_LANG` (`zh` / `en`) and `GBX_SKILLS_DIRS` (default `~/.gbx/skills`, `~/.agents/skills`, `~/.grok/skills`) with deduplicated project-first discovery.

#### Unified post-exit summary

The legacy pre-launch `Using provider ...` stderr banner is removed. On quit, `gbx-runtime-gb` writes exit metadata (including active model ID, wrapped display name, and runtime-tracked `usage` totals with per-`<provider> / <model>` wrapped display names) to `GBX_EXIT_META_FILE` and suppresses duplicate stderr lines so `gbx` renders one unified footer directly from the runtime payload (zero proxy token interception; silenced under `--json` / `--output-format json`):

```text
── gbx ─────────────────────────────────────────────────
  Title:    Session title
  Provider: qoder (Sonus)
  Tokens:   12.4K in (4.0K cached) · 2.5K out (3 reqs)
  Resume:   gbx --resume <id>
  Log:      ~/.gbx/logs/gbx-debug-grok_<id>.log
  Runtime:  ~/.gbx/logs/gbx-debug-runtime-grok_<id>.log   # shown on debug sessions when written by runtime
────────────────────────────────────────────────────────
```

> Multi-model sessions and sessions hot-switched across `/provider` also display per-`<provider> / <display model>` breakdown rows; when launched via `gbx --provider <name>` or switched via `/provider` without `--save`, `Resume:` automatically emits `gbx --provider <name> --resume <id>`.

### IDE integration (`gbx acp`)

```bash
gbx acp --id goland                        # Named ACP v1 stdio proxy for GoLand / Zed / IDE hosts
gbx acp --id goland --mode yolo            # Set initial Session Mode (default | auto | plan | yolo)
gbx acp ls [--json]                        # List running ACP instances and active providers
gbx acp reload goland -p deepseek          # Hot-reload provider/models/MCP in-place without restart
gbx acp restart goland [--exit]            # Rebuild worker (--exit self-terminates for upgrades)
gbx acp logs goland -f                     # View or follow ~/.gbx/logs/acp/<id>.log (5 MiB rotation)
```

- **Native ACP 4-mode & provider switching**: `gbx-runtime-gb` natively advertises `default`, `auto`, `plan`, and `bypassPermissions` `SessionMode`s plus a native `provider` `SessionConfigOption` for IDE-native switching in GoLand / Zed, alongside `_x.ai/gbx/reload_provider_models`, `_x.ai/gbx/reload_mcp`, and `_x.ai/gbx/usage` extension methods.
- **Zero-restart in-place reload**: `gbx acp reload [id] [-p <provider>]` hot-switches providers and reloads models/MCP in-place through `ControlGateway` without killing the worker or replaying `session/load` (automatically falling back to worker rebuild on `restart`, `--force`, native `default`, or older `grok` binaries).
- **Instance control & shared sessions**: `--id` (or `GBX_ACP_ID`) binds a Bearer-authenticated `127.0.0.1` control server (`~/.gbx/run/acp/<id>.json`), defaults to `--no-leader`, serves built-in Computer Use over `/gbx/mcp`, and shares `~/.gbx/sessions` with `gbx` and `gbx serve` (`--shared-sessions` opts out).

### Browser sessions (`gbx serve`)

```bash
gbx serve                        # same as gbx serve run: open browser, exit when tabs close
gbx serve run -p deepseek -w .   # select provider & workspace
gbx serve start [-o]             # run detached in background (survives closing browser)
gbx serve status / gbx serve stop
```

Provides streaming chat, tool approvals, project file & Git panels, isolated session Git worktrees, web terminal (`--no-shell` to disable), sandbox control (`--sandbox workspace|off`), and provider / OAuth / cloud sync settings. Listens strictly on `127.0.0.1` (or a `0600` Unix `--socket`); common flags: `-p`, `-w`/`--workspace`, `--workspace-root`, `-m`/`--model`, `--effort`, `--port`, `--no-open`, `--no-computer-use`.

- **Persistent ACP worker pool**: pools long-lived ACP workers keyed by workspace, sandbox profile, and Computer Use policy — reusing warm workers across multi-turn conversations without respawning or replaying `session/load`, keeping MCP servers connected across turns, hot-switching managed providers in-place, and recovering transparently from crashes via `session/load`.
- **Built-in `/gbx/mcp` & unified usage**: managed workers expose built-in Computer Use over `ControlGateway`'s Streamable HTTP `/gbx/mcp`; per-turn token usage is read directly from ACP runtime `PromptResponse.Usage` (zero proxy token interception); WebUI APIs surface wrapped model display names, optional `rate_multiplier`/`rate_unit`, and the read-only authenticated `GET /api/usage` endpoint (`?provider=`, `?session=`, `?refresh=1`, returning provider plan, live quotas/credits, transport status, and proxy log path).
- **CLI session interoperability**: agent sessions live in shared `~/.gbx/sessions` (WebUI timeline metadata in `~/.gbx/serve/sessions/`), so browser conversations resume seamlessly in the terminal via `gbx --resume <id>`.

### Built-in & standalone MCP (`gbx mcp-server`)

- **Built-in loopback Computer Use MCP (`/gbx/mcp`)**: managed `gbx` CLI, `gbx acp`, and `gbx serve` launches mount Computer Use directly on `ControlGateway`'s loopback `/gbx/mcp` (MCP Streamable HTTP `2025-03-26`, Bearer auth) via `GBX_BUILTIN_MCP_URL` + `GBX_BUILTIN_MCP_NAME=gbx-computer-use` — zero `~/.grok/config.toml` mutation and zero per-turn `gbx mcp-server` stdio subprocesses (`GBX_NO_COMPUTER_USE=1` disables globally).
- **Standalone `gbx mcp-server`**: exposes provider-free workspace coding tools over MCP `stdio` to external AI hosts (files, search, Git, worktrees, commands, `read_batch`/`run_batch`), with opt-in `--enable-computer-use` / `--computer-use-only` for macOS/Windows background desktop automation (`ui_*`), Android/iOS mobile automation (`mobile_*`), and **zero-install pure-Go native CDP browser automation** (`browser_cdp`, `browser_tab`, `browser_read_page`, `browser_eval` — no Node.js/Playwright/Puppeteer required; persistent `~/.gbx/cdp-profile` by default).

### Codex model integration

```bash
gbx codex run              # connect active provider & open desktop app (auto-stop on quit)
gbx codex run deepseek -r  # select provider and gently restart if already open
gbx codex run -i           # independent mode (--independent / --solo), no OpenAI login
gbx codex run -a codex     # explicitly open Codex.app (default prefers ChatGPT.app)
gbx codex start            # background mode for Codex CLI / IDE / Linux
gbx codex stop             # manual disconnect & restore ~/.codex/config.toml
```

- **First run**: open Codex / ChatGPT once so its profile exists; the proxy manages only `~/.codex/config.toml` (honors `CODEX_HOME`), and `gbx use` does not mutate a running proxy.
- **Shared vs. independent mode**: shared mode (default) preserves native OpenAI login and routes only third-party models through the proxy; `-i` switches to independent mode and `-s` restores shared mode. Existing chats stay bound to the mode they were created in.
- **Multi-provider, context & menu bar**: attach extra providers with `-w <name>` (repeatable; `-w ''` clears), `-R` rediscovers models; inherits provider context presets (Default 200K / `[1m]` 1M, Balanced 500K / 800K, compacting at 85%); macOS menu bar offers quick switching and disconnect (`GBX_PROXY_NO_MENUBAR=1` in headless setups); diagnostics in `~/.gbx/proxy/proxy.log`.

### Cloud sync

`gbx cloud login` (Google Drive by default; `gbx cloud login icloud` on macOS), then `gbx cloud push` / `pull`. Headless hosts (SSH, Cloud Shell, Linux without a display) print the authorization URL and accept the pasted `127.0.0.1` redirect URL (`--no-browser` / `--no-browser=false`). Syncs `config.yaml` and `auth/*.json`, gzip-compressed and AES-256-GCM encrypted (`drive.appdata` scope only); the profile key is stored with the cloud profile so a new device only needs `gbx cloud login` before `pull`, and conflicts stop rather than overwrite.

### Configuration reference

- **Core files & directories**:
  - `~/.gbx/config.yaml`: provider definitions, active selection, language, bypass mode, and log level (**contains plaintext API keys — never commit or share**).
  - `~/.gbx/auth/*.json`: OAuth credentials (`0600`).
  - `~/.gbx/grok` & `~/.gbx/sessions`: managed runtime home and unified CLI / ACP / Serve session store (standalone `gbx-runtime-gb` defaults to `~/.gbx/runtime`).
- **Protocols, models & presets**:
  - API-key provider `type`: `openai` (Chat Completions) or `openai_responses` (OAuth backends choose their own protocol).
  - Pin default model with `gbx set -m <model>` and helper model with `gbx set --helper-model <model>` or in-session `/helper-model`; optional `helperModels:` overrides individual roles (`summary`, `compact`, `classifier`, `subagent`). Configuring `helperModel` or `helperModels.summary` auto-enables `GBX_GROK_PROMPT_SUGGESTIONS=true` and `GBX_GROK_TURN_SUMMARY=1` (off by default when unset; always overridable via env).
  - Codex context presets: `Default`, `Balanced 500K`, and `Balanced 800K`. Use `gbx preview` to inspect effective model and effort overlays.

```yaml
providers:
  my-gateway:
    # ...
    helperModel: "fast-mini"   # optional global helper fallback (summary / compact / classifier)
    helperModels:              # optional per-role overrides (subagent only when explicitly set)
      summary: "fast-mini"
      compact: "fast-mini"
      classifier: "fast-mini"
      subagent: "mid-tier"
    usage:
      plan: "Pro"              # optional plan label
      type: "auto"             # auto | openrouter | newapi | oneapi | custom | none
      url: "https://..."       # optional endpoint override (custom / newapi / oneapi)
      monthlyBudgetUsd: 50     # optional monthly USD budget cap
```

- **Key isolated environment variables (`GBX_*`)**:

| Variable | Purpose |
|---|---|
| `GBX_GROK_HOME` | Override runtime home (managed default `~/.gbx/grok`; standalone runtime default `~/.gbx/runtime`) |
| `GBX_GROK_BIN` / `GBX_GROK_DOWNLOAD_URL` | Override runtime executable path / pinned release download mirror base URL |
| `GBX_GROK_*` / `GBX_XAI_API_KEY` | Isolated runtime config & ephemeral per-session loopback bearer key (unprefixed `GROK_*` / `XAI_API_KEY` are scrubbed) |
| `GBX_CONTROL_BASE_URL` | Loopback control gateway base URL (`http://127.0.0.1:<port>/gbx/v1`) |
| `GBX_PROVIDER_NAME` | Initial active provider name passed at launch so the runtime attributes `<provider> / <model>` from turn 1 |
| `GBX_BUILTIN_MCP_URL` / `GBX_BUILTIN_MCP_NAME` | Built-in loopback Streamable HTTP MCP endpoint & name (default `gbx-computer-use`) |
| `GBX_NO_COMPUTER_USE=1` | Disable built-in desktop/mobile Computer Use globally |
| `GBX_LANG` | Override CLI & runtime TUI language (`zh` / `zh-TW` / `en`) |
| `GBX_SKILLS_DIRS` | Custom multi-directory local skills search list (default `~/.gbx/skills`, `~/.agents/skills`, `~/.grok/skills`) |
| `GBX_RESUME_CMD` / `GBX_EXIT_META_FILE` | Resume command prefix & structured exit metadata JSON path for unified exit footer |

### Development & license

```bash
gofmt -l .            # must be empty
go vet ./... && go test -race ./...
go build -o /tmp/gbx-verify .
```

- Do not use `gbx` itself as a test harness (unknown args start a billed session); use `go test` and `--help` with a throwaway `HOME` / `USERPROFILE`.
- References: [AGENTS.md](AGENTS.md), [docs/development-architecture.md](docs/development-architecture.md), [docs/computer-use-optimizations.md](docs/computer-use-optimizations.md), `internal/oauthproxy/doc.go`, [docs/cloud-sync-v2-design.md](docs/cloud-sync-v2-design.md).
- License: `gbx` is MIT-licensed; the open-source runtime (`haiboyuwen/gbx-runtime-gb`, forked from `xai-org/grok-build`) is Apache-2.0 ([`third_party/grok-build/LICENSE`](third_party/grok-build/LICENSE)); third-party notices in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
