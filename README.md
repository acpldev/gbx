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

`gbx` 是一个独立的非官方第三方启动器与 provider 代理（与 xAI 无隶属或背书关系），支持为开源 [Grok Build](https://github.com/xai-org/grok-build) 与 Codex 接入 OpenAI / Anthropic 兼容的 API Key 网关并通过本地代理转换协议（另提供非核心试验性的订阅 OAuth 接入）。

### 完全开源：你运行的 agent 就是你能读到的代码

**gbx 本身和它运行的编程 agent 都是开源的，没有任何闭源组件。**

| 组件 | 许可 | 源码 |
|---|---|---|
| gbx（启动器、代理、WebUI） | MIT | [acpldev/gbx](https://github.com/acpldev/gbx) |
| Grok Build agent | Apache-2.0 | [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb)（fork 自 [xai-org/grok-build](https://github.com/xai-org/grok-build)），固定在 [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) 记录的 Release 标签 |

为什么这很重要：Grok Build 的开源仓库自 2026-09-29 起停留在 **1.0.45**，而官方通过 `x.ai/cli` 分发、并会自动更新的二进制已经到了 1.0.116 —— 这些新版本**没有公开源码**，你无法审计一个能读写你代码、执行 shell 命令的 agent 到底做了什么。

gbx 的做法：

- **从源码编译并对齐开源版本**：每个固定版本均在 [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) 的公开 GitHub Actions 中从源码编译（macOS / Linux）并发布为独立 Release（附带 `manifest.json`、`SHA256SUMS`、`LICENSE` 与 `THIRD-PARTY-NOTICES`）。版本标签采用 `<上游开源版本>` / `<上游开源版本>-<迭代>`：`v1.0.45` 为对齐上游开源 `xai-org/grok-build` 的纯净基线版本，`v1.0.45-1` 起加入完整的 `Distribution::GBX` 隔离、xAI/Grok 官方接口限制与 `gbx` 控制面集成，绝不固定闭源上游二进制。
- **钉死并校验**：[`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) 钉死目标运行时 Release 标签；`gbx` 发布构建会拉取该 Release 的 `manifest.json`、校验提交 SHA 与四平台归档 SHA-256 并写入二进制。首次启动时下载到 `~/.gbx/grok/<标签>-<提交>/`，校验不通过就拒绝使用。
- **没变就不更新**：升级 gbx 时，只要固定的运行时版本没变，就不会重新下载或替换；只有版本变化时才下载新版本。
- **裁剪 xAI / Grok 官方专有服务与 API（`v1.0.45-1+`）**：以 `Distribution::GBX` 构建，全面禁用反馈与评分（`/feedback`、`feedback.jsonl`）、xAI 计费与 SuperGrok 推广、自动更新与在线变更日志（`/release-notes`）、云端配置/策略/公告（`/announcements`）、内置遥测/崩溃上报/Mixpanel、xAI 官方账号登录/受管连接器（`/login`、`/logout`）、云端会话同步/分享/远程工作区（`/share`、Remote Control）、xAI 媒体/语音/在线文档（`/imagine`、`/imagine-video`、`/voice`、`/docs`）以及 `/etc/grok` / macOS `ai.x.grok` MDM，并将终端标题与桌面通知统一替换为 `gbx`。完整禁用模块、拦截端点与替代行为清单见 [haiboyuwen/gbx-runtime-gb — Disabled & Restricted Upstream Grok Build Features](https://github.com/haiboyuwen/gbx-runtime-gb#disabled--restricted-upstream-grok-build-features-xai--grok-api-isolation)。
- **与官方 `grok` 完全隔离**：运行时仅读取 `GBX_` 前缀环境变量（`GBX_GROK_*`、`GBX_XAI_API_KEY`、`GBX_CONTROL_BASE_URL`、`GBX_BUILTIN_MCP_URL`、`GBX_BUILTIN_MCP_NAME`、`GBX_RESUME_CMD`、`GBX_EXIT_META_FILE`），启动时自动清除无前缀的 `GROK_*` / `XAI_API_KEY`；运行时主目录隔离在 `~/.gbx/grok`（`gbx` 托管，将 `sessions` 软链至 `~/.gbx/sessions` 并按需映射 `~/.grok` 中的用户配置与 skills；独立运行 `gbx-runtime-gb` 时默认使用 `~/.gbx/runtime`），与同机安装的官方 `grok` 互不干扰。
- **可以随时核对**：`gbx version` 显示 gbx 版本以及固定的 Grok Build 版本与源码提交；`gbx doctor` 显示当前实际运行的是哪个 Grok Build，以及是否已下载。

```text
$ gbx version
gbx version v1.0.0-27
Grok Build 1.0.45 (haiboyuwen/gbx-runtime-gb@7e2688a4ae55)
```

### 安装

一行命令安装或升级（会校验 `SHA256SUMS` 并自动配置 `PATH`；`GBX_VERSION` 可指定版本，`GBX_INSTALL_DIR` 可指定安装目录，`GBX_NO_MODIFY_PATH=1` 可跳过修改 shell 配置）：

```bash
# macOS / Linux
curl -fsSL https://acpldev.github.io/install.sh | bash
```

```powershell
# Windows (PowerShell)
irm https://acpldev.github.io/install.ps1 | iex
```

或从 [Releases](https://github.com/acpldev/gbx/releases) 下载对应平台的 `.gz`（macOS / Linux / Windows，x64 与 arm64），解压后放入 `PATH`（`SHA256SUMS` 校验的是 `.gz`），或使用 Go 安装：

```bash
go install github.com/acpldev/gbx@latest
```

```bash
gbx version
gbx doctor     # 只读体检；加 --probe 才会逐个测模型（计费）
```

macOS / Linux 的 Release 二进制固定了一个开源运行时，无需另装：首次启动时自动下载并校验，之后只有固定提交变化才会再下载。Windows 构建与 `go install` 不固定版本，会依次使用 `GBX_GROK_BIN`、`PATH` 中的 `grok`、`~/.grok/bin/grok`；设置 `GBX_GROK_BIN` 也可以覆盖固定版本。Codex 接入使用你现有的 Codex 客户端。

### 快速开始

```bash
# 推荐：API Key / 第三方网关（单页 TUI，填 Endpoint 与 Key → Auto Configure → Save & Activate）
gbx set deepseek

gbx            # 用当前 provider 启动 Grok Build
gbx --provider deepseek -p "你好"   # 仅本次使用 deepseek，不改变默认选择
```

新安装默认使用 Grok Build 自身的登录。通过 `gbx set` 中的 Save & Activate 或 `gbx use <name>` 选择 provider，运行 `gbx use default` 可切回 Grok Build 自身的登录。

> [!NOTE]
> **OAuth 登录说明：`gbx oauth`**  
> `gbx oauth gpt` 已接入 **OpenAI 官方开源 Sign in with ChatGPT 流程**（需有效的 ChatGPT Plus / Pro 订阅，不支持 Free 账号；动态注册 `client_id` + JWKS 校验，直连 `https://api.openai.com/v1`，可在 ChatGPT 设置 → Usage 中管理用量或断开连接）。其余第三方订阅后端（`grok`/`qoder`/`kimi`/`kiro`/`autoclaw`/`cursor`）仍为非核心试验功能，存在第三方账号风控与服务条款风险，**后续版本可能移除**；建议优先使用 API Key 提供商（`gbx set`）、OpenAI 官方 `gbx oauth gpt` 或 Grok Build 自身登录（`gbx use default`）。

额外参数会透传给 Grok Build，可能启动计费会话。`--provider` 放在 Grok 参数前，亦可写成 `--provider=deepseek`。用 `gbx grok doctor` 调用 Grok 自己的同名子命令。

### 常用命令

| 命令 | 作用 |
|---|---|
| `gbx set [name]` | 新增 / 修改 provider（TUI）；`-m <model>` 直接设置默认模型，`--helper-model <model>` 设置辅助模型 |
| `gbx ls [-a]` / `gbx use <name>` / `gbx preview [name]` | 列出 / 切换 / 预览 Grok 配置；`gbx use default` 使用 Grok Build 自身登录 |
| `gbx --provider <name> [Grok 参数]` | 本次启动指定 provider，不改变默认选择 |
| `gbx provider cp\|mv\|rm\|models\|preview` | provider 管理与模型池探测 |
| `gbx codex run` / `start` / `status` / `stop` | Codex 接入：启动代理并打开 ChatGPT / Codex（关客户端自动停） |
| `gbx acp [--id <name>]` / `ls` / `reload` / `restart` / `logs` | ACP v1 IDE 代理（GoLand/IDEA、Zed 等），支持原生模式/Provider 切换、无重启热刷新与轮转日志 |
| `gbx serve run` / `start` / `status` / `stop` | 在本地浏览器中使用 Grok Build（默认关浏览器自动退出，或 `start` 后台常驻） |
| `gbx mcp-server [-w <dir>]` | 通过 MCP `stdio` 向外部 AI（如 Gemini App）暴露本地编码、桌面/移动自动化与零依赖原生 CDP 浏览器控制工具（`browser_cdp` / `browser_tab`） |
| `gbx cloud login\|push\|pull\|status\|remote\|tag\|logout` | 加密云同步（iCloud / Google Drive） |
| `gbx oauth <name> [alias]` / `gbx oauth prune` | OpenAI 官方 Sign in with ChatGPT（`gpt`）与试验性第三方订阅登录 / 清理未使用凭据 |
| `gbx bypass [on\|off]` | 启动时附加 `--always-approve`，仅在可信环境使用 |
| `gbx log [on\|off] [--level debug]` | 会话日志（默认关闭，写入 `~/.gbx/logs/`） |
| `gbx lang [zh\|zh-TW\|en]` | 界面语言（`GBX_LANG` > 配置 > 系统） |
| `gbx doctor` / `update` / `version` / `completion` | 诊断 / 升级 / 版本 / 补全 |

每个子命令都支持 `--help`。

### 会话内控制与退出摘要

通过已配置的 provider 启动 `gbx-runtime-gb` 时，`gbx` 会在本机 `127.0.0.1` 启动独立的控制面（`GBX_CONTROL_BASE_URL`，使用会话级临时密钥 `GBX_XAI_API_KEY`，不向运行时暴露任何真实上游凭据），提供以下会话内能力：

- **`/provider <provider> [model] [effort] [--save]`**（别名 `/p`；输入 `/provider` 或 `/provider list` 查看列表）：
  - 与 `/model` 一致的 **三段式交互选择器**：依次选择 **Provider** → **模型**（展示人类可读模型名）→ **推理强度（Reasoning Effort）**（模型支持时自动联动，按 `Esc` 可逐级返回）。
  - 若 provider 返回了模型积分消耗倍率（如 Qoder、Kiro 等），模型列表会在对应项旁显示倍率（如 `0.3×`、`2×`、`8×`、`0× (free)`；未提供倍率的模型不显示；`/model` 同样支持）。
  - 支持会话内热切换 provider 运行时而无需重启会话，并保留累计会话 token 统计；附带 `--save`（或 `-s` / `--persist`）会同时更新 `~/.gbx/config.yaml` 中的默认 `active_provider`，不加则仅作用于当前会话。
- **`/usage` 与 `/session-info`**：
  - `/usage` 展示当前 provider 的套餐与实时额度/积分、代理侧权威累计 token 统计（输入、输出、缓存读/写、请求次数及分模型明细）以及当前代理日志路径（开启 `gbx log on` 时）。支持的额度来源包括：
    - **Qoder OAuth**：实时读取 Plan/Team Credits 与 Add-on Credits（已用 / 总额、剩余积分、占比与重置时间，状态栏同步显示剩余积分）。
    - **OpenRouter**：根据 endpoint 域名（`openrouter.ai`）自动探测密钥用量、额度上限与余额。
    - **NewAPI / OneAPI**：在 provider 下设置 `usage.type: newapi` 或 `oneapi`（可通过 `usage.url` 覆盖账单地址）。
    - **自定义额度 URL**：设置 `usage.type: custom` 与 `usage.url`。
    - **手动配置**：在 `~/.gbx/config.yaml` 的 provider 下添加 `usage:` 配置段（见下方「配置」）。
  - `/session-info` 在会话元数据（会话 ID、工作目录、当前模型、上下文用量）基础上补充显示当前 `gbx` 的 `Provider`、`Plan` 与 `GBX Proxy Log` 路径。
- **内置回环 Computer Use MCP（`/gbx/mcp`）**：
  - 托管模式下的 `gbx` CLI、`gbx acp` 与 `gbx serve` 直接在 `ControlGateway` 的本机回环 `/gbx/mcp` 上挂载内置 Computer Use（MCP Streamable HTTP `2025-03-26`，使用会话级 Bearer 鉴权），并通过 `GBX_BUILTIN_MCP_URL` 与 `GBX_BUILTIN_MCP_NAME=gbx-computer-use` 自动注入运行时——不修改 `~/.grok/config.toml`，也不再为每轮对话派生 `gbx mcp-server` stdio 子进程（设 `GBX_NO_COMPUTER_USE=1` 可关闭）。
- **统一的退出摘要**：
  - 启动时不再打印旧版 `Using provider ...` stderr 横幅；退出交互式会话时，`gbx-runtime-gb` 将会话元数据（含当前模型及人类可读模型名）写入 `GBX_EXIT_META_FILE` 并静默自身重复输出，由 `gbx` 统一渲染一段退出摘要（`Provider:`、分模型 `Tokens:`、`/usage` 与 `/provider` 均统一展示包装后的人类可读模型名，而非 `dfmodel` 等内部原始 ID；指定 `--json` / `--output-format json` 时自动静默）：

```text
── gbx ─────────────────────────────────────────────────
  Title:    会话标题
  Provider: qoder (claude-sonnet-4-6)
  Tokens:   12.4K in · 2.5K out · 4.0K cache (3 reqs)
  Resume:   gbx --resume <id>
  Log:      ~/.gbx/logs/gbx-debug-grok_<id>.log
────────────────────────────────────────────────────────
```

> 使用 `gbx --provider <name>` 启动或在会话内通过 `/provider` 未加 `--save` 切换时，`Resume:` 会自动携带对应的 `gbx --provider <name> --resume <id>`。

### IDE 接入（`gbx acp`）与零依赖原生 CDP（`gbx mcp-server`）

```bash
gbx acp --id goland                        # 作为命名 ACP v1 stdio 代理接入 GoLand / Zed 等 IDE（写入轮转诊断日志）
gbx acp --id goland --mode yolo            # 指定初始 Session Mode（default | auto | plan | yolo）
gbx acp ls                                 # 列出运行中的 ACP 实例与当前 Provider（--json 输出 JSON）
gbx acp reload goland -p deepseek          # 原地热刷新 Provider/模型/MCP，不中断会话
gbx acp restart goland [--exit]            # 完整重建底层 worker（加 --exit 让 IDE 拉起升级后的新版 gbx）
gbx acp logs goland -f                     # 查看或持续追踪 ~/.gbx/logs/acp/<id>.log（满 5 MiB 自动轮转）
```

- **原生 ACP 能力与实例控制**：`gbx-runtime-gb` 原生广播 4 种标准 ACP `SessionMode`（`default`、`auto`、`plan`、`bypassPermissions`）以及原生 `provider` `SessionConfigOption`，可在 GoLand / Zed 等 IDE 界面内直接切换权限模式与 `gbx` Provider；同时提供 `_x.ai/gbx/reload_provider_models`、`_x.ai/gbx/reload_mcp` 与 `_x.ai/gbx/usage` 扩展方法。传入 `--id <name>`（或设置 `GBX_ACP_ID`）后，实例在 `127.0.0.1` 随机端口暴露受 Bearer Token 保护的控制端点（元数据写入 `~/.gbx/run/acp/<id>.json`），默认启用 `--no-leader`。
- **无重启原地热刷新**：`gbx acp reload [id] [-p <provider>]` 通过 `ControlGateway` 原地切换运行时并刷新模型目录与 MCP，无需杀死底层 worker 或重放 `session/load`；遇到 `gbx acp restart`、`--force`、切换至原生 `default` 或旧版 `grok` 二进制时自动回退为安全重建 worker。
- **内置 HTTP MCP 与统一会话**：默认通过 `/gbx/mcp`（`GBX_BUILTIN_MCP_URL` / `GBX_BUILTIN_MCP_NAME=gbx-computer-use`）提供 Computer Use（不改动 `~/.grok/config.toml`，`GBX_NO_COMPUTER_USE=1` 可关闭），并与 `gbx` / `gbx serve` 共享 `~/.gbx/sessions` 会话目录（传 `--shared-sessions` 可与 `~/.grok` 共享）。
- **零依赖原生 CDP 浏览器自动化**：`gbx mcp-server` 内置纯 Go WebSocket CDP 客户端（无需安装 Node.js / Playwright / Puppeteer，仅允许本机回环端点），新增 `browser_cdp`（支持 `launch`/`connect`/`targets`/`attach`/`console`/`network`/`eval`/`read_page`/`screenshot`/`click`/`fill`/`type`/`press_key`/`wait_for`/`set_files`/`emulate`/`send`，默认持久化目录 `~/.gbx/cdp-profile`）与 `browser_tab`（`open`/`activate`/`navigate`/`reload`/`back`/`forward`/`close`，带防误关护栏），在 Windows/Linux 或指定 `backend='cdp'` 时自动路由到原生 CDP，macOS 下继续兼容无调试端口 AppleScript 读写。

### 浏览器会话

```bash
gbx serve                        # 等同 gbx serve run：打开浏览器，关页面自动退出
gbx serve run -p deepseek -w .   # 指定 provider 与项目目录，关闭所有页面自动停止
gbx serve start                  # 后台常驻启动（关闭浏览器不退出）
gbx serve status / gbx serve stop
```

在浏览器里新建会话、流式查看回复、停止回合，并允许或拒绝 Grok 发出的工具审批。页面还提供项目文件与 Git 面板、网页终端，以及 Provider、试验性订阅登录和云同步设置。默认模式（`gbx serve` / `gbx serve run`）启动后会立即打开浏览器，并在关闭所有已打开页面后自动退出（带短暂刷新宽限）；`gbx serve start` 在后台常驻运行（加 `-o` 可同时打开浏览器），关闭浏览器不会停止服务，直到执行 `gbx serve stop`。`-p` 指定新会话默认 Provider，`-w`/`--workspace` 可重复指定项目目录（默认当前目录），`--workspace-root` 将其直接子目录都作为项目，`-m`/`--model` 与 `--effort` 设置默认模型与推理强度。服务仅监听本机 `127.0.0.1`，访问需使用终端打印的会话链接。`--no-open` 只打印链接，`--port` 指定端口，`--socket` 改用本机 Unix socket，`--no-shell` 关闭网页终端，`--no-computer-use` 关闭内置桌面/移动端 Computer Use。

- **持久化 ACP Worker 池**：按工作区、沙箱配置与 Computer Use 策略复用常驻 ACP worker——多轮对话免重建、免重放 `session/load`，跨轮保留已连接的 MCP 服务，托管 Provider 间支持原地热切换而不重启 worker，异常退出时自动通过 `session/load` 无感恢复。
- **内置回环 MCP 与统一用量**：托管 worker 直接经 `ControlGateway` 的 `/gbx/mcp`（Streamable HTTP）提供 Computer Use（不再每轮派生 `gbx mcp-server` 子进程）；API 统一暴露包装后的人类可读模型名、可选 `rate_multiplier`/`rate_unit`，以及只读鉴权接口 `GET /api/usage`（支持 `?provider=`、`?session=`、`?refresh=1`）。
- **与 CLI 会话互通**：底层 agent 会话统一保存在 `~/.gbx/sessions`（浏览器时间线元数据存于 `~/.gbx/serve/sessions/`），可直接用 `gbx --resume <id>` 在终端继续同一会话。需要安装支持 ACP v1 会话加载的 Grok Build。

### Codex 模型接入

```bash
gbx codex run              # 接入当前 provider 并打开桌面端（退出应用自动停止并还原）
gbx codex run deepseek -r  # 指定 provider；若应用已运行则直接平滑重启
gbx codex run -i           # 独立模式（不依赖 OpenAI 账号 / 额度）
gbx codex run -a codex     # 指定打开 Codex.app（默认优先 ChatGPT.app）
gbx codex start            # 后台启动代理（适合 Codex CLI / IDE / Linux）
gbx codex stop             # 手动停止代理并还原 ~/.codex/config.toml
```

- **首次使用**：先打开一次 Codex / ChatGPT 生成配置；代理仅管理 `~/.codex/config.toml`（支持 `CODEX_HOME`），`gbx use` 不影响运行中的代理。
- **共享 / 独立模式**：默认共享模式保留原生 OpenAI 登录与模型，仅第三方模型走本地代理；额度耗尽或无 OpenAI 账号时用 `-i`（`--independent`）切独立模式，`-s` 切回共享。历史会话绑定创建时的模式，跨模式继续请新开或分叉会话。
- **多 Provider 与刷新**：用 `-w <name>`（可重复）同时挂载多个 provider（`-w ''` 清空），`-R` 重新拉取模型列表；配置变动会自动刷新代理路由，客户端列表未更新时重启应用即可。
- **上下文与菜单栏**：沿用 provider 的上下文预设（Default 200K / `[1m]` 1M，Balanced 500K / 800K，85% 压缩）；macOS 状态栏提供快捷切换、重启与断开（无桌面环境可设 `GBX_PROXY_NO_MENUBAR=1`）。
- **自动恢复与日志**：退出桌面端或 `gbx codex stop` 仅还原代理写入的字段，保留你后续的手动修改；异常退出后下次运行任意 `gbx` 会自动恢复，排查见 `~/.gbx/proxy/proxy.log`。

### 协议与接入

GBX 在 `127.0.0.1` 提供 Responses 和 Chat Completions。每个代理使用随机会话凭据。Responses 是转换各后端时使用的协议。

| 来源 | 上游协议 |
|---|---|
| OpenAI Chat 网关 / Kimi（试验性 OAuth） | Chat Completions |
| OpenAI Responses 网关 / GPT（Sign in with ChatGPT）/ Grok（试验性 OAuth） | Responses（Sign in with ChatGPT 直连 `https://api.openai.com/v1`，其余后端使用各自请求标识） |
| models.dev 混合网关 | 按模型选择：Responses、Chat Completions 或 Anthropic Messages（`@ai-sdk/anthropic` 模型，按 models.dev 的单模型地址发送） |
| Cursor（试验性 OAuth） | Connect 双向 Agent 流 |
| Kiro / Qoder（试验性 OAuth） | Amazon Q / COSY |
| AutoClaw（试验性 OAuth） | 受管 Chat Completions 代理 |

429 / 5xx 默认最多快速重试两次（500ms、1s），永久配额与 ChatGPT 订阅共享用量上限 429 不重试；上游提供更长的 `Retry-After` 时立即透传等待提示，不提前重试。OAuth 后端的 401 刷新由各后端独立处理，Qoder 刷新失败会保留原来的认证错误，且认证 API、刷新和模型请求拒绝跨来源重定向；账号绑定到指定凭据文件，停用或变更类型后不继续刷新。

### 配置

- `~/.gbx/config.yaml` 保存 provider、当前选择、语言、权限绕过和日志设置。**含明文 API Key，勿提交或外传。**
- `~/.gbx/auth/*.json` 保存 OAuth 凭据，权限为 0600。
- API-key provider 的 `type` 可选 `openai`（Chat Completions）或 `openai_responses`。OAuth provider 由其后端决定。
- 每个 provider 可设置默认模型：`gbx set -m <model>`，或在 TUI 中设置「默认模型」。Grok Build 启动、Codex 与 `gbx serve` 优先使用它；未设置时取模型池中的第一个模型。
- 辅助模型：`gbx set --helper-model <model>` 让 Grok Build 的会话标题、下一句提示等附带请求固定走一个便宜模型，不随 `/model` 切换；传空字符串清除。通过 gbx provider 启动时，默认关闭每轮额外的「下一句提示」和「Dashboard 摘要」请求；如需恢复，可在环境变量或 provider env 中设置 `GBX_GROK_PROMPT_SUGGESTIONS=true` / `GBX_GROK_TURN_SUMMARY=1`。
- `gbx preview`（或 `gbx provider preview`）显示传给 Grok Build 的默认模型、辅助模型和 reasoning effort。
- 运行时环境与目录隔离：`gbx` 启动运行时默认设置 `GBX_GROK_HOME=~/.gbx/grok`（将 `sessions` 软链到 `~/.gbx/sessions` 统一 CLI / ACP / Serve 会话，未通过 `gbx` 启动时 `gbx-runtime-gb` 默认落盘到 `~/.gbx/runtime`），并通过 `GBX_GROK_*`、`GBX_XAI_API_KEY`、`GBX_CONTROL_BASE_URL`、`GBX_BUILTIN_MCP_URL`、`GBX_BUILTIN_MCP_NAME`、`GBX_RESUME_CMD`、`GBX_EXIT_META_FILE` 传递运行时参数，同时剔除无前缀 `GROK_*` / `XAI_API_KEY`。如需自定义主目录，可显式设置 `GBX_GROK_HOME`；如需全局关闭内置 Computer Use，可设置 `GBX_NO_COMPUTER_USE=1`。
- 手动额度与套餐配置（供 `/usage` 与 `/session-info` 使用）：可在 `~/.gbx/config.yaml` 对应 provider 下添加可选 `usage:` 字段：

```yaml
providers:
  my-gateway:
    # ...
    usage:
      plan: "Pro"              # 可选：自定义套餐名
      type: "auto"             # auto | openrouter | newapi | oneapi | custom | none
      url: "https://..."       # 可选：custom / newapi / oneapi 额度接口地址
      monthlyBudgetUsd: 50     # 可选：月度 USD 预算上限
```

- Codex 上下文预设为 Default、Balanced 500K 和 Balanced 800K。


### 云同步

`gbx cloud login`（默认 Google Drive；macOS 也可 `gbx cloud login icloud`）之后 `push` / `pull`。没有浏览器的环境（SSH、Cloud Shell、无图形界面的 Linux）会自动改为打印授权链接：在任意设备的浏览器中打开并授权，随后浏览器跳转到一个打不开的 `127.0.0.1` 地址，把地址栏里的完整地址粘贴回终端即可；`--no-browser` / `--no-browser=false` 可强制选择。同步 `config.yaml` 与 `auth/*.json`，gzip 后用 AES-256-GCM 加密；Google Drive 仅申请 `drive.appdata` 权限。密钥随云端 profile 一起保存，新设备只需用同一账号 `gbx cloud login` 即可 `pull`，无需密码或配对；相应地，能登录该云账号（或持有其 gbx 授权）的人也能解密同步的 provider 凭据。冲突时 push / pull 会停止，不会静默覆盖。

### 开发

```bash
gofmt -l .            # 必须为空
go vet ./... && go test -race ./...
go build -o /tmp/gbx-verify .
```

- 不要把 `gbx` 当测试工具直接跑：未知参数会启动计费的 Grok 会话；用 `go test` 与 `--help`，并设置临时 `HOME` / `USERPROFILE`。
- 架构与约定见 [AGENTS.md](AGENTS.md) 与 [docs/development-architecture.md](docs/development-architecture.md)；桌面/移动端控制优化清单见 [docs/computer-use-optimizations.md](docs/computer-use-optimizations.md)；协议说明见 `internal/oauthproxy/doc.go`；云同步设计见 [docs/cloud-sync-v2-design.md](docs/cloud-sync-v2-design.md)。
- 推送 `v*` tag 触发 CI 构建 6 个平台二进制并发布到 GitHub Releases。

### 许可

gbx 采用 MIT。开源运行时（`haiboyuwen/gbx-runtime-gb`，fork 自 `xai-org/grok-build`）采用 Apache-2.0（[`third_party/grok-build/LICENSE`](third_party/grok-build/LICENSE)），每个运行时 Release 都附带 `LICENSE` 和 `THIRD-PARTY-NOTICES`。其他第三方参考实现见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。gbx 是独立的非官方开源项目，与 xAI 无隶属或背书关系。

---

## English

`gbx` is an independent, unofficial third-party launcher and provider proxy (not affiliated with or endorsed by xAI). It connects open-source [Grok Build](https://github.com/xai-org/grok-build) and Codex to OpenAI / Anthropic-compatible API-key gateways through a local proxy (plus experimental, non-core subscription OAuth backends).

### Fully open source: the agent you run is the code you can read

**gbx and the coding agent it runs are both open source. There is no closed-source component.**

| Component | License | Source |
|---|---|---|
| gbx (launcher, proxy, WebUI) | MIT | [acpldev/gbx](https://github.com/acpldev/gbx) |
| Grok Build agent | Apache-2.0 | [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) (forked from [xai-org/grok-build](https://github.com/xai-org/grok-build)), pinned to the release tag in [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) |

Why it matters: the open-source Grok Build repository has stayed at **1.0.45** since 2026-09-29, while the official binary distributed through `x.ai/cli`, which updates itself, has reached 1.0.116. Those newer versions **have no published source**, so there is no way to audit what an agent that reads and writes your code and runs shell commands actually does.

What gbx does about it:

- **Built from source with upstream-aligned versioning.** Each pinned version is compiled from source in public GitHub Actions on [haiboyuwen/gbx-runtime-gb](https://github.com/haiboyuwen/gbx-runtime-gb) (macOS / Linux) and published with `manifest.json`, `SHA256SUMS`, `LICENSE`, and `THIRD-PARTY-NOTICES`, reproducible by anyone. Tags follow `<upstream>` / `<upstream>-<fork>`: `v1.0.45` is the clean upstream-aligned open-source baseline, while `v1.0.45-1`+ adds full `Distribution::GBX` isolation, xAI/Grok official API restrictions, and `gbx` control-plane integration — never pinning closed-source upstream binaries.
- **Pinned and verified.** [`third_party/grok-build/VERSION`](third_party/grok-build/VERSION) pins the target runtime release tag; gbx release builds fetch its `manifest.json`, verify the commit SHA and per-platform archive SHA-256 checksums, and stamp them into the binary. On first launch gbx downloads the archive to `~/.gbx/grok/<tag>-<commit>/` and refuses it if the checksum does not match.
- **No update when nothing changed.** Upgrading gbx downloads and replaces nothing as long as the pinned runtime release is the same; only a new runtime release triggers a download.
- **xAI / Grok proprietary services & APIs disabled (`v1.0.45-1+`).** Built with `Distribution::GBX`, disabling feedback & ratings (`/feedback`, `feedback.jsonl`), xAI billing & SuperGrok CTAs, self-updater & online changelog (`/release-notes`), remote cloud config/policies/announcements (`/announcements`), built-in xAI telemetry/Sentry/Mixpanel, xAI official login & managed connectors (`/login`, `/logout`), cloud session sync/sharing/remote workspaces (`/share`, Remote Control), xAI media/voice/online docs (`/imagine`, `/imagine-video`, `/voice`, `/docs`), and `/etc/grok` / macOS `ai.x.grok` MDM, while rebranding welcome chrome, terminal titles, and desktop notifications to `gbx`. See the full module, endpoint, and replacement matrix in [haiboyuwen/gbx-runtime-gb — Disabled & Restricted Upstream Grok Build Features](https://github.com/haiboyuwen/gbx-runtime-gb#disabled--restricted-upstream-grok-build-features-xai--grok-api-isolation).
- **Isolated `GBX_` environment & runtime home.** All runtime environment variables are isolated under `GBX_` prefixes (`GBX_GROK_*`, `GBX_XAI_API_KEY`, `GBX_CONTROL_BASE_URL`, `GBX_BUILTIN_MCP_URL`, `GBX_BUILTIN_MCP_NAME`, `GBX_RESUME_CMD`, `GBX_EXIT_META_FILE`), and `gbx` scrubs unprefixed `GROK_*` / `XAI_API_KEY` from child processes. Managed launches isolate runtime home at `~/.gbx/grok` (symlinking `sessions` to `~/.gbx/sessions` while mirroring user config/skills from `~/.grok`; standalone `gbx-runtime-gb` defaults to `~/.gbx/runtime`), so official `grok` installs on the same machine never collide.
- **Checkable at any time.** `gbx version` prints the gbx version and the pinned Grok Build version and source commit; `gbx doctor` shows which Grok Build is actually in use and whether it is downloaded yet.

```text
$ gbx version
gbx version v1.0.0-27
Grok Build 1.0.45 (haiboyuwen/gbx-runtime-gb@7e2688a4ae55)
```

### Install

One-line install or upgrade (verifies `SHA256SUMS` and configures `PATH` automatically; set `GBX_VERSION` to pin a release, `GBX_INSTALL_DIR` to choose the directory, or `GBX_NO_MODIFY_PATH=1` to leave shell profiles untouched):

```bash
# macOS / Linux
curl -fsSL https://acpldev.github.io/install.sh | bash
```

```powershell
# Windows (PowerShell)
irm https://acpldev.github.io/install.ps1 | iex
```

Or download the `.gz` archive for your platform from [Releases](https://github.com/acpldev/gbx/releases) (macOS / Linux / Windows, x64 and arm64), decompress it onto your `PATH` (`SHA256SUMS` covers the `.gz` files), or install with Go:

```bash
go install github.com/acpldev/gbx@latest
```

```bash
gbx version
gbx doctor     # read-only checks; --probe tests each model (billed)
```

On macOS and Linux, the release binaries pin an open-source runtime; nothing else to install. It is downloaded and verified on first launch, and again only when the pinned commit changes. Windows builds and `go install` builds pin none and use, in order, `GBX_GROK_BIN`, `grok` on `PATH`, then `~/.grok/bin/grok`; setting `GBX_GROK_BIN` also overrides the pinned copy. Codex integration uses your existing Codex client.

### Quick start

```bash
# Recommended: API key / third-party gateway (single-page TUI — Endpoint + Key → Auto Configure → Save & Activate)
gbx set deepseek

gbx            # launch Grok Build with the active provider
gbx --provider deepseek -p "hello"  # use deepseek once without changing the selection
```

A fresh install uses Grok Build's own login. Select a provider with Save & Activate in `gbx set` or `gbx use <name>`. Use `gbx use default` to return to Grok Build's own login.

> [!NOTE]
> **OAuth login: `gbx oauth`**  
> `gbx oauth gpt` uses **OpenAI's official open-source Sign in with ChatGPT flow** (requires an active eligible ChatGPT Plus/Pro plan — Free accounts are not supported; dynamic `client_id` registration + JWKS ID-token verification, talking directly to `https://api.openai.com/v1`; manage usage or disconnect anytime in ChatGPT Settings → Usage). Other third-party subscription backends (`grok`, `qoder`, `kimi`, `kiro`, `autoclaw`, `cursor`) remain experimental, non-core features with third-party account/ToS risk and **may be removed in a future release**. Prefer API-key providers (`gbx set`), official `gbx oauth gpt`, or Grok Build's own login (`gbx use default`).

Extra arguments reach Grok Build and can start a billed session. Put `--provider` before Grok's arguments, or use `--provider=deepseek`. Use `gbx grok doctor` to reach Grok's command of the same name.

### Commands

| Command | Purpose |
|---|---|
| `gbx set [name]` | Add / edit a provider (TUI); `-m <model>` sets the default model directly, `--helper-model <model>` the helper model |
| `gbx ls [-a]` / `gbx use <name>` / `gbx preview [name]` | List / switch / preview Grok overlay; `gbx use default` uses Grok Build's own login |
| `gbx --provider <name> [Grok args]` | Use a provider for one launch without changing the selection |
| `gbx provider cp\|mv\|rm\|models\|preview` | Provider management and model pool probing |
| `gbx codex run` / `start` / `status` / `stop` | Connect provider models and open ChatGPT / Codex (auto-stop on quit) |
| `gbx acp [--id <name>]` / `ls` / `reload` / `restart` / `logs` | ACP v1 IDE proxy (GoLand/IDEA, Zed) with native mode/provider switching, in-place hot reload, and rotating logs |
| `gbx serve run` / `start` / `status` / `stop` | Use Grok Build in a local browser (auto-exit on close, or `start` in background) |
| `gbx mcp-server [-w <dir>]` | Expose local coding, desktop/mobile automation, and zero-install native CDP browser tools (`browser_cdp` / `browser_tab`) over MCP `stdio` |
| `gbx cloud login\|push\|pull\|status\|remote\|tag\|logout` | Encrypted sync (iCloud / Google Drive) |
| `gbx oauth <name> [alias]` / `gbx oauth prune` | Official OpenAI Sign in with ChatGPT (`gpt`) & experimental subscription logins / remove unused credentials |
| `gbx bypass [on\|off]` | Add `--always-approve` on launch; trusted environments only |
| `gbx log [on\|off] [--level debug]` | Per-session logs (off by default, in `~/.gbx/logs/`) |
| `gbx lang [zh\|zh-TW\|en]` | UI language (`GBX_LANG` > config > system) |
| `gbx doctor` / `update` / `version` / `completion` | Diagnose / upgrade / version / completions |

Every subcommand supports `--help`.

### In-session controls & exit summary

When launching `gbx-runtime-gb` with a configured provider, `gbx` exposes an authenticated loopback control gateway on `127.0.0.1` (`GBX_CONTROL_BASE_URL`, authenticated with the per-session ephemeral `GBX_XAI_API_KEY` — never real upstream secrets), enabling:

- **`/provider <provider> [model] [effort] [--save]`** (alias `/p`; `/provider` or `/provider list` lists configured providers):
  - **3-stage interactive chained picker** mirroring `/model`: **Pick provider** → **Pick model** (showing human-facing display names) → **Pick reasoning effort** (chained automatically when the chosen model supports effort; press `Esc` to step back).
  - Displays credit usage multipliers (such as `0.3×`, `2×`, `8×`, or `0× (free)`) alongside models when advertised by providers such as Qoder or Kiro, and omits them cleanly when absent (also shown in `/model`).
  - Hot-switches the active provider runtime in-process without restarting the session while preserving cumulative session token usage. Pass `--save` (or `-s` / `--persist`) to also persist `active_provider` in `~/.gbx/config.yaml`; otherwise the switch applies to the current session only.
- **`/usage` and `/session-info`**:
  - `/usage` displays the active provider's plan and live credits/quotas, authoritative cumulative proxy token totals (input, output, cache read/write, request count, and per-model breakdown), and the active proxy log path (when `gbx log on` is enabled). Supported quota sources:
    - **Qoder OAuth**: live Team/Plan credits and Add-on credits (`used / total`, remaining credits, percentage, reset time, plus a compact status-bar indicator).
    - **OpenRouter**: auto-detected by host (`openrouter.ai`), querying key usage, spend cap, and remaining balance.
    - **NewAPI / OneAPI**: configure `usage.type: newapi` or `oneapi` (with optional `usage.url` override).
    - **Custom quota URL**: configure `usage.type: custom` and `usage.url`.
    - **Manual `usage:` YAML config** in `~/.gbx/config.yaml` (see Configuration below).
  - `/session-info` displays session metadata (session ID, cwd, model, context usage) augmented with the active `gbx` `Provider`, `Plan`, and `GBX Proxy Log` path.
- **Built-in loopback Computer Use MCP (`/gbx/mcp`)**:
  - Managed `gbx` CLI, `gbx acp`, and `gbx serve` launches mount built-in Computer Use directly on `ControlGateway`'s loopback `/gbx/mcp` (MCP Streamable HTTP `2025-03-26`, protected by the per-session Bearer key) and inject `GBX_BUILTIN_MCP_URL` + `GBX_BUILTIN_MCP_NAME=gbx-computer-use` — with zero `~/.grok/config.toml` mutation and zero per-turn `gbx mcp-server` stdio subprocesses (set `GBX_NO_COMPUTER_USE=1` to disable).
- **Unified post-exit summary**:
  - The legacy pre-launch `Using provider ...` stderr banner is removed. On quit, `gbx-runtime-gb` writes structured exit metadata (including the active model ID and wrapped display name) to `GBX_EXIT_META_FILE` and suppresses duplicate stderr resume lines so `gbx` renders a single summary footer; `Provider:`, per-model `Tokens:`, `/usage`, and `/provider` uniformly show wrapped human-facing model display names rather than opaque raw wire IDs (automatically omitted under `--json` / `--output-format json`):

```text
── gbx ─────────────────────────────────────────────────
  Title:    Session title
  Provider: qoder (claude-sonnet-4-6)
  Tokens:   12.4K in · 2.5K out · 4.0K cache (3 reqs)
  Resume:   gbx --resume <id>
  Log:      ~/.gbx/logs/gbx-debug-grok_<id>.log
────────────────────────────────────────────────────────
```

> When launched via `gbx --provider <name>` or hot-switched via `/provider` without `--save`, `Resume:` automatically emits `gbx --provider <name> --resume <id>`.

### IDE integration (`gbx acp`) & zero-install native CDP (`gbx mcp-server`)

```bash
gbx acp --id goland                        # Start a named ACP v1 stdio proxy for GoLand / Zed / IDE hosts (rotating logs)
gbx acp --id goland --mode yolo            # Set initial Session Mode (default | auto | plan | yolo)
gbx acp ls                                 # List running ACP instances and active providers (--json for JSON output)
gbx acp reload goland -p deepseek          # Hot-reload provider/models/MCP in-place without restart
gbx acp restart goland [--exit]            # Full worker rebuild (--exit lets the IDE respawn an upgraded gbx)
gbx acp logs goland -f                     # View or follow ~/.gbx/logs/acp/<id>.log (auto-rotates at 5 MiB)
```

- **Native ACP runtime integration & instance control**: `gbx-runtime-gb` natively advertises all 4 standard ACP `SessionMode`s (`default`, `auto`, `plan`, `bypassPermissions`) and a native `provider` `SessionConfigOption` (enabling IDE-native provider switching in GoLand / Zed), plus ACP extension methods (`_x.ai/gbx/reload_provider_models`, `_x.ai/gbx/reload_mcp`, `_x.ai/gbx/usage`). Passing `--id <name>` (or `GBX_ACP_ID`) binds a Bearer-authenticated loopback control endpoint on `127.0.0.1` (metadata in `~/.gbx/run/acp/<id>.json`) and enables `--no-leader` by default.
- **Zero-restart in-place reload**: `gbx acp reload [id] [-p <provider>]` hot-reloads provider, model catalog, and MCP servers in-place through `ControlGateway` without killing the worker or replaying `session/load` (automatically falling back to a full worker rebuild on `gbx acp restart`, `--force`, native `default`, or older `grok` binaries).
- **Built-in HTTP MCP & shared sessions**: mounts built-in Computer Use on loopback `/gbx/mcp` (`GBX_BUILTIN_MCP_URL` / `GBX_BUILTIN_MCP_NAME=gbx-computer-use`, zero `~/.grok/config.toml` mutation; disable with `GBX_NO_COMPUTER_USE=1`) and shares `~/.gbx/sessions` with `gbx` and `gbx serve` (pass `--shared-sessions` to share `~/.grok`).
- **Zero-install native CDP browser automation**: `gbx mcp-server` ships a pure-Go WebSocket CDP client (no Node.js / Playwright / Puppeteer required; loopback endpoints only), adding `browser_cdp` (`launch`, `connect`, `targets`, `attach`, `console`, `network`, `eval`, `read_page`, `screenshot`, `click`, `fill`, `type`, `press_key`, `wait_for`, `set_files`, `emulate`, `send`; persistent `~/.gbx/cdp-profile` by default) and `browser_tab` (`open`, `activate`, `navigate`, `reload`, `back`, `forward`, `close` with active-tab close guards). Windows/Linux and explicit `backend='cdp'` calls route to native CDP automatically while macOS retains zero-debug-port AppleScript support.

### Browser sessions

```bash
gbx serve                        # same as gbx serve run: open browser, exit when tabs close
gbx serve run -p deepseek -w .   # select provider & workspace, auto-exit on browser close
gbx serve start                  # start detached in background (survives closing browser)
gbx serve status / gbx serve stop
```

Start a session, stream replies, stop a turn, and allow or deny the tool approvals that Grok requests. The page also includes a project file and Git panel, a web terminal, and settings for providers, subscription login, and cloud sync. Default mode (`gbx serve` / `gbx serve run`) opens your browser and automatically exits after all open tabs close (with a short reload grace window); `gbx serve start` runs detached in the background (pass `-o` to also open a browser) and stays alive until `gbx serve stop`. `-p` selects the provider for new sessions; omit it to use the active one. Repeat `-w`/`--workspace` to add project directories (default: the current directory). `--workspace-root` treats each direct subdirectory as a project. `-m`/`--model` and `--effort` set the default model and reasoning effort for new sessions. The server listens on `127.0.0.1` and requires the session link printed in the terminal. Use `--no-open` to print the link without opening it, `--port` to select a port, `--socket` to listen on a local Unix socket instead, `--no-shell` to disable the web terminal, or `--no-computer-use` to disable built-in desktop/mobile Computer Use.

- **Persistent ACP worker pool**: pools long-lived ACP workers keyed by workspace, sandbox profile, and Computer Use policy — reusing warm workers across multi-turn conversations without respawning or replaying `session/load`, keeping MCP connections alive across turns, hot-switching managed providers in-place without respawning, and transparently recovering from worker crashes via `session/load`.
- **Built-in HTTP MCP & unified usage**: managed workers expose built-in Computer Use on `ControlGateway`'s loopback `/gbx/mcp` (Streamable HTTP, zero per-turn `gbx mcp-server` stdio subprocesses); Web UI APIs uniformly surface wrapped model display names, optional `rate_multiplier`/`rate_unit`, and the read-only authenticated `GET /api/usage` endpoint (`?provider=`, `?session=`, `?refresh=1`).
- **CLI session interoperability**: agent sessions live under shared `~/.gbx/sessions` (with Web UI timeline metadata in `~/.gbx/serve/sessions/`), so browser conversations can be resumed directly in the terminal via `gbx --resume <id>`. Grok Build must support ACP v1 session loading.

### Codex model integration

```bash
gbx codex run              # connect active provider & open desktop app (auto-stop on quit)
gbx codex run deepseek -r  # select provider and gently restart if already open
gbx codex run -i           # independent mode (--independent / --solo), no OpenAI login
gbx codex run -a codex     # explicitly open Codex.app (default prefers ChatGPT.app)
gbx codex start            # background mode for Codex CLI / IDE / Linux
gbx codex stop             # manual disconnect & restore ~/.codex/config.toml
```

- **First run**: open Codex / ChatGPT once so its profile exists. The proxy manages only `~/.codex/config.toml` (honors `CODEX_HOME`), and `gbx use` does not change a running proxy.
- **Shared vs. independent mode**: shared mode (default) keeps your native OpenAI login and routes only third-party models through the local proxy. Use `-i` (`--independent`) when OpenAI quota is exhausted or without an OpenAI account, and `-s` to switch back. Existing chats stay bound to the mode they were created in; start or fork a new chat to switch modes.
- **Multiple providers & refresh**: attach extra providers with `-w <name>` (repeatable; `-w ''` clears) and run `-R` to rediscover models. Provider edits reload proxy routes automatically; restart the app if its model picker is stale.
- **Context & menu bar**: follows the provider's context preset (Default 200K / `[1m]` 1M, Balanced 500K / 800K, compacting at 85%). On macOS, the menu bar icon lets you switch providers, restart the app, or disconnect (set `GBX_PROXY_NO_MENUBAR=1` in headless setups).
- **Clean restore & logs**: quitting the desktop app or running `gbx codex stop` restores only proxy-managed fields while keeping your own edits. After a crash, the next `gbx` command auto-restores settings; see `~/.gbx/proxy/proxy.log` for diagnostics.

### Protocols

GBX serves Responses and Chat Completions on `127.0.0.1` with a random per-session key. Responses is the common input for provider adapters.

| Source | Upstream protocol |
|---|---|
| OpenAI Chat gateway / Kimi (experimental OAuth) | Chat Completions |
| OpenAI Responses gateway / GPT (Sign in with ChatGPT) / Grok (experimental OAuth) | Responses (`https://api.openai.com/v1` for Sign in with ChatGPT; backend-specific headers for gateways/legacy) |
| models.dev mixed gateway | Per model: Responses, Chat Completions, or Anthropic Messages (`@ai-sdk/anthropic` models, sent to the model's own models.dev base URL) |
| Cursor (experimental OAuth) | Connect bidirectional agent stream |
| Kiro / Qoder (experimental OAuth) | Amazon Q / COSY |
| AutoClaw (experimental OAuth) | Managed Chat Completions proxy |

429 / 5xx normally get at most two quick retries (500 ms, 1 s), skipping permanent quota and ChatGPT subscription-sharing usage-limit 429s. A longer `Retry-After` is relayed immediately instead of retrying early. OAuth backends handle 401 with their own refresh; Qoder preserves the original authentication error if refresh fails and refuses cross-origin redirects for credential API, refresh, and model requests. Accounts stay bound to the selected credential file, and disabled or changed credential types are not refreshed.

### Configuration

- `~/.gbx/config.yaml` stores provider settings, the active selection, language, bypass mode, and log level. **It contains plaintext API keys.**
- `~/.gbx/auth/*.json` stores OAuth credentials with 0600 permissions.
- Use `openai` for Chat Completions or `openai_responses` for a Responses API-key provider. An OAuth backend determines its own protocol.
- Each provider can set a default model with `gbx set -m <model>` or the TUI's Default Model field. Grok Build launches, Codex and `gbx serve` use it first; if unset, the first model in the pool is used.
- Helper model: `gbx set --helper-model <model>` pins Grok Build's side calls (session titles, next-prompt suggestions) to one cheaper model that does not follow `/model`; pass an empty string to clear it. Launches through a gbx provider turn off the per-turn next-prompt suggestion and dashboard summary requests by default; set `GBX_GROK_PROMPT_SUGGESTIONS=true` / `GBX_GROK_TURN_SUMMARY=1` in your environment or the provider env to bring them back.
- `gbx preview` (or `gbx provider preview`) displays the default and helper models and reasoning effort sent to Grok Build.
- Isolated runtime home & env vars: `gbx` defaults `GBX_GROK_HOME` to `~/.gbx/grok` (symlinking `sessions` to `~/.gbx/sessions` across CLI, ACP, and Serve; standalone `gbx-runtime-gb` defaults to `~/.gbx/runtime`), configures the runtime strictly via `GBX_`-prefixed variables (`GBX_GROK_*`, `GBX_XAI_API_KEY`, `GBX_CONTROL_BASE_URL`, `GBX_BUILTIN_MCP_URL`, `GBX_BUILTIN_MCP_NAME`, `GBX_RESUME_CMD`, `GBX_EXIT_META_FILE`), and scrubs unprefixed `GROK_*` / `XAI_API_KEY`. Set `GBX_GROK_HOME` explicitly to override the runtime home, or `GBX_NO_COMPUTER_USE=1` to disable built-in Computer Use globally.
- Optional provider `usage:` config in `~/.gbx/config.yaml` (surfaced in `/usage` and `/session-info`):

```yaml
providers:
  my-gateway:
    # ...
    usage:
      plan: "Pro"              # optional plan label
      type: "auto"             # auto | openrouter | newapi | oneapi | custom | none
      url: "https://..."       # optional endpoint override (custom / newapi / oneapi)
      monthlyBudgetUsd: 50     # optional monthly USD budget cap
```

- Codex context presets are Default, Balanced 500K, and Balanced 800K.


### Cloud sync

`gbx cloud login` (Google Drive by default; `gbx cloud login icloud` on macOS), then `push` / `pull`. Without a browser (SSH, Cloud Shell, Linux without a display) Google Drive login prints the authorization URL instead: approve it in a browser on any device, which then lands on a `127.0.0.1` address that fails to load; paste that whole address back into the terminal. `--no-browser` / `--no-browser=false` forces either way. It syncs `config.yaml` and `auth/*.json`, gzip-compressed and encrypted with AES-256-GCM; Google Drive uses only the `drive.appdata` scope. The key is stored with the cloud profile, so a new device only needs `gbx cloud login` with the same account before `pull`, with no passphrase or pairing; in turn, anyone who can sign in to that cloud account (or holds its gbx authorization) can decrypt the synced provider credentials. On conflicts push / pull stop instead of overwriting.

### Development

```bash
gofmt -l .            # must be empty
go vet ./... && go test -race ./...
go build -o /tmp/gbx-verify .
```

- Do not use `gbx` itself as a test harness: unknown args start a billed Grok session. Use `go test` and `--help` with a throwaway `HOME` / `USERPROFILE`.
- Architecture and conventions: [AGENTS.md](AGENTS.md) and [docs/development-architecture.md](docs/development-architecture.md); Computer Use optimization backlog: [docs/computer-use-optimizations.md](docs/computer-use-optimizations.md); protocol notes: `internal/oauthproxy/doc.go`; cloud sync design: [docs/cloud-sync-v2-design.md](docs/cloud-sync-v2-design.md).
- Pushing a `v*` tag makes CI build six platform binaries and publish to GitHub Releases.

### License

gbx is MIT-licensed. The open-source runtime (`haiboyuwen/gbx-runtime-gb`, forked from `xai-org/grok-build`) is Apache-2.0 ([`third_party/grok-build/LICENSE`](third_party/grok-build/LICENSE)); every runtime release includes `LICENSE` and `THIRD-PARTY-NOTICES`. Other third-party references: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). gbx is an independent, unofficial open-source project and is not affiliated with or endorsed by xAI.
