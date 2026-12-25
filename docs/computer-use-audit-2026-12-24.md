# GBX Computer-Use 业务实战审计与优化清单（2026-12-24）

- **审计基线**：`gbx` HEAD `v1.0.0-23` (`9542bf1f`)，参考既有追踪表 [computer-use-optimizations.md](computer-use-optimizations.md)（已区分 `v1.0.0-22` 修复项与当前 HEAD 仍存项）。
- **实战业务场景**：`hz-house-map` 杭城选房地图长时自动化抓取（macOS 微信 4.2.35 小程序「小鸡选房」批量翻页与深访 + Android 15 Samsung SM-G991U `AppBrandUI00` 微信小程序批量深访与微基准实测）。
- **问题总览**：桌面端 **4 P0 / 6 P1 / 4 P2**，移动端 **4 P0 / 4 P1 / 3 P2**（合计 **8 P0 / 10 P1 / 7 P2**）。

---

## 快速执行优先级（建议按批次落地）

| 批次 | 编号 | 痛点摘要 | 影响面 | 核心文件 |
|---|---|---|---|---|
| **Batch 1（必修 P0 稳定性与性能）** | D-P0-1 | `stderr` 64KB 同步写满死锁（~620 次调用假活）+ `b.mu` 不响应取消 | 桌面 + 移动长跑 | `internal/mcpserver/protocol.go`, `cua_darwin.go` |
| **Batch 1** | M-P0-3 | `platform="android"` 100% 穿透设备缓存且误调 macOS Swift `list_windows`；省略 `platform` 每 15s 触发 `xcrun` 尖刺 | 移动全量调用（实测提速 2.2x） | `internal/mcpserver/mobile_backend.go` |
| **Batch 1** | M-P0-2 | `mobile_act` 非 `wait` 动作静默忽略 `wait_ms`（`tap(wait_ms=2200)` 实际 60ms 返回） | 移动自动化正确性 | `internal/mcpserver/mobile_backend.go`, `tools_mobile.go` |
| **Batch 1** | D-P0-2 | 前台 `ui_act` 窗口被遮挡时仍向遮挡窗盲发 HID 并返回 `ok: true`；`activateApp`/`AXRaise` 不可靠 | 桌面自动化正确性 | `internal/mcpserver/cua_helper_darwin.swift`, `tools_batch.go` |
| **Batch 2（核心能力与契约修复）** | D-P0-3 | 子进程 ScreenCaptureKit 返回空白帧零检测、永不回退 `screencapture -l` | 桌面截图/微信多进程窗 | `internal/mcpserver/cua_helper_darwin.swift` |
| **Batch 2** | D-P0-4 | 桌面 `scroll` 未接入 `collectAXCandidatePIDs`，`cg_pid_scroll` 仍静默假成功 | 桌面后台滚动 | `internal/mcpserver/cua_helper_darwin.swift` |
| **Batch 2** | M-P0-1 | 小程序/稀疏 WebView：`mobile_inspect` 漏判稀疏、`detect_visual` 2.9s 且 `box:[0,0,0,0]`、缺宿主原生 OCR | 移动 WebView/小程序定位 | `mobile_android_cli.go`, `mobile_backend.go`, `mobile_vision.go`, `cua_helper_darwin.swift` |
| **Batch 2** | M-P0-4 | `mobile_*` 缺 `DisallowUnknownFields()`、`type` 忽略 `x/y`、`swipe` 缺 `(x,y,dx,dy)`、`percent` 尺度歧义 | 移动工具契约 | `tools_mobile.go`, `mobile_backend.go`, `tools_batch.go` |
| **Batch 3（长跑鲁棒性与体验）** | D-P1-1..6 / M-P1-1..4 | `autoreleasepool` 泄漏、`restore_focus` 抖动、锁屏 `screen_locked` 探活、去冗余 `list_windows`、Android 15 剪贴板双 Toast、`save_temp` + `include_image=false` + `sample_points`、`wait_for="settle"`、`rawScreencapBad` 冷却恢复、`wakeup`/`status`/`keep_awake` | 吞吐、内存与无人值守长跑 | 见下文各节 |

---

## 一、桌面端（macOS `ui_*` & `mcp-server`）审计项

### P0（直接导致静默失效、误击遮挡窗或长跑死锁）

#### [D-P0-1] 长跑 `gbx mcp-server` 约 600 次调用后自死锁（`MCP errors 8/8` 根因）与取消锁风暴
- **实战现象**：`tools/drv/harvest.py` + `tools/drv/mcpc.py` 滚动抓到 ~75–85 页（约 600–680 次 `ui_act`）后 `gbx mcp-server` 彻底失联，每轮日志写 `MCP errors 8/8`，被迫外挂看门狗强杀重启。
- **源码位置**：
  - `cmd/mcp_server.go:208`（`LogOut: cmd.ErrOrStderr()`）
  - `internal/mcpserver/protocol.go:340-348`（`Server.logf` 持 `s.logMu` 同步 `fmt.Fprintf`）、`882-912`（每次 `tools/call` 写 2 行 `stderr`）、`356-402`（`Serve` 退出时 `defer wg.Wait()` 先于 `defer s.closeCUA()`）
  - `internal/mcpserver/cua_darwin.go:145`（未设进程组）、`190-215`（`stopLocked` 仅 `Process.Kill()` 且 `b.cmd.Wait()` 无超时）、`225-227`（`Call` 用原生 `b.mu.Lock()` 不响应 `ctx.Done()`）
- **根因**：
  1. 调用方以 `stderr=PIPE` 启动且不持续读时，`gbx` 每次 `tools/call` 同步向 `stderr` 写 ~105B，约 620 次填满 macOS 64KB 管道缓冲后 `protocol.go:347` 持 `s.logMu` 永久阻塞在 `write(2)`，全部后续请求卡死在 `started` 日志处且退出卡在 `wg.Wait()`。
  2. `darwinCUABackend.Call` 的 `b.mu.Lock()` 无视 `ctx.Done()`；客户端超时堆积时过期请求抢到锁后可能触发 `stopLocked()` 误杀已恢复的 helper，且未设 `Setpgid: true` 时继承 fd 的子进程会让 `b.cmd.Wait()` 无限占锁。
- **建议修复**：
  1. `protocol.go`：`Server.logf` 改为有界异步通道写 `stderr`（队满丢弃并记计数，绝不阻塞 RPC 路径）；为 `gbx mcp-server` 增加 `--quiet` / `--log-file <path>`。
  2. `cua_darwin.go`：`b.mu` 改为容量 1 的 channel semaphore 以响应 `<-ctx.Done()`；`ensureProcess` 设置 `SysProcAttr{Setpgid: true}`，`stopLocked` 强杀进程组 `-pid` 并给 `cmd.Wait()` 加 1s 超时。

#### [D-P0-2] 窗口被遮挡时前台 `ui_act` 仍向遮挡窗盲发 HID 并返回 `ok: true` + `activateApp`/`is_on_screen` 不可靠
- **实战现象**：Chrome 盖住微信窗口时所有 HID 点击/滚动打到 Chrome 且返回成功，`ui_list_windows` 还把遮挡窗标为 `is_on_screen: false`；业务被迫每轮外部调 `osascript AXRaise + set frontmost to true` + 截图哈希自检。
- **源码位置**：
  - `internal/mcpserver/cua_helper_darwin.swift:3145-3153`（click）、`3186-3204`（drag）、`3258-3267`（scroll）、`3428-3432`（type(x,y)）、`3729-3735`（press fallback_click）：`checkOcclusion` 仅写 `detail["occluded"]=true`，若遮挡者非敏感黑名单应用则**不中止投递**，照常发 `cg_hid` 到遮挡窗并返回成功。
  - `cua_helper_darwin.swift:2265-2274`（`activateApp`）与 `2858-2866`（`actWindow` `activate`/`raise`）：仅调 macOS 14+ 协作式 `app.activate(options: [])`（无 GUI CLI helper 易被 WindowServer 忽略），不校验 `AXRaise` 返回码、未设 `kAXMainAttribute`、无置顶后遮挡复检；`findAXWindow` (`876-910`) 匹配失败时回落 `axWins.first`（微信多窗口易误抬主聊天窗）。
  - `cua_helper_darwin.swift:508-549`（丢弃 `layer != 0` 浮窗）、`2192-2245`（`topWindowAt` 跳过 `kCGWindowIsOnscreen=false` 窗；`checkOcclusion:2236` 仅比对 `top.windowID == targetWindowID`，多进程附着子渲染窗 `WeChatAppEx` 反被误判自遮挡）。
  - `internal/mcpserver/tools_batch.go:385-410`：`run_batch` 未将 `occluded: true` 判为失败。
- **建议修复**：
  1. `ui_act` 新增 `on_occluded: "error" | "raise" | "warn"`（前台 HID 建议默认 `"raise"`，置顶复检仍遮挡则报错中止，绝不盲发 HID）。
  2. 强化 `activateApp`/`raise`：组合 `kAXFrontmostAttribute=true` + `kAXMainAttribute=true` + `AXRaise`（校验 `AXError`）+ 必要时 `.activateIgnoringOtherApps` + 置顶后 `checkOcclusion` 复检；`findAXWindow` 用 `_AXUIElementGetWindow` 精确匹配 `CGWindowID`，匹配不到报错而不回落 `axWins.first`。
  3. `checkOcclusion` 将同位子渲染窗（`collectAXCandidatePIDs`）视为同一逻辑目标；`ui_list_windows` 暴露 `z_order`、`occluded_by` 与可选 `include_floating: true`。

#### [D-P0-3] 子进程 ScreenCaptureKit 截图返回空白帧零检测、永不回退 `screencapture`
- **实战现象**：子进程拉起 `gbx mcp-server` 时尽管 `screen_recording: true`，ScreenCaptureKit 仍返回空白帧，被迫绕开 GBX 调系统 `screencapture -x -o -l<wid>`；锁屏时退化为 ~6KB 纯白帧。
- **源码位置**：
  - `internal/mcpserver/cua_darwin.go:68-127`（现场 `swiftc -O` 到 `~/.gbx/cache/cua-helper-<hash>` 无 BundleID ad-hoc 孙进程，每次更新哈希变化）
  - `internal/mcpserver/cua_helper_darwin.swift:1601-1659`（`SCContentFilter(desktopIndependentWindow: scWin)` + 主线程 `sem.wait(4.0s)`）、`1880`、`1929-1944`（仅判 `scImg != nil`）。
- **根因**：无 BundleID 孙进程易触发 TCC 归属断裂且 `desktopIndependentWindow` 仅抓单 `CGWindowID`（微信壳窗 + `WeChatAppEx` 附着子窗抓父窗得非 nil 纯白/透明 `CGImage`）；`opScreenshot:1937-1944` 对空白帧零检测，导致 `screencapture -x -o -l` 回退永远不触发。此外 SCK 超时仅 `task.cancel()`，XPC 卡死时可能泄漏协作线程。
- **建议修复**：
  1. 对 `scImg` 做 16×16 网格像素采样（全透明或 RGB 方差≈0 判空白帧），空白即自动回退 `/usr/sbin/screencapture -x -o -l <wid>`；回退仍纯白且锁屏时标注 `blank_frame: true` / `screen_locked: true` 且不污染 `lastShot`。
  2. 为 `ui_screenshot` 增加 `engine: "auto" | "screencapturekit" | "screencapture"` 及 `save_temp` / `output_path`。
  3. 检测到同位附着子渲染窗时改用 `SCContentFilter(display:including: [parent, ...children])` 或优先 `screencapture -l`。

#### [D-P0-4] 多进程渲染窗口（`WeChatAppEx` / WebView / Electron）`background=true` 滚动仍静默假成功
- **实战现象**：`ui_act(action="scroll", background=true)`（`cg_pid_scroll`）返回成功但推不动 `scroll-view`，被迫全链路切 `background=false`；大 `dy=-400` 单事件滚动被 WebView 截断。
- **源码位置**：`internal/mcpserver/cua_helper_darwin.swift:3208-3252`（`scroll` 未接入 `collectAXCandidatePIDs`，仍 `ev.postToPid(pid)` 并返回 `ok: true`）、`2409, 3220-3224`（子渲染进程单独做 `--allow-app` 检查可能被拒）、`3244, 3262`（整块 `dy` 塞进单次 `.line` 事件）。
- **建议修复**：
  1. `scroll` 接入 `collectAXCandidatePIDs` 先试 AX 滚动（`AXScrollArea`/`AXScrollBar`）；无法 AX 滚动时增加可选 `verify_change: true`（前后轻量像素指纹比对，未动则诚实返回 `scrolled: false`/报错，或在 `!background_only` 下支持 `fallback_foreground: true`）。
  2. 增加 `steps` / `unit: "line" | "pixel"` 拆分多帧连续滚动；`--allow-app` 允许已授权宿主窗口的同位子渲染进程继承许可。

---

### P1（显著影响长跑稳定性、吞吐与跨端契约一致性）

- **[D-P1-1] `CUAHelper.run()` 缺少 `autoreleasepool`，长跑持续泄漏 Objective-C 内存**（`cua_helper_darwin.swift:382-406`）：无 `NSApplicationMain` 主循环下每次 `dispatch()` 产生的截图 `NSMutableData` / `NSScreen` / `NSRunningApplication` 永不释放。**建议**：`while let line = readLine(...)` 内加 `autoreleasepool { ... }`。
- **[D-P1-2] `background=false` 默认 `restore_focus=true` 致焦点高频横跳 + `type`/`hotkey`/`focus` 激活漏传 `axWin`**（`cua_helper_darwin.swift:3619-3642, 3775-3779, 3372, 3435, 3441, 3522, 3744`）：每步多耗 ~220ms 且失焦关闭搜索下拉框；`activateIfNeeded(pid, nil, false)` 传 `nil` 导致微信多窗场景下易把文字/热键发到聊天框。**建议**：已知 `window_id` 统一传 `axWin`；`run_batch` 增加 `hold_focus: true` 批次级焦点租约。
- **[D-P1-3] 锁屏 `loginwindow` 缺少只读状态探活**（`cua_helper_darwin.swift:487-506, 597-609`、`tools_cua.go:656-688`）：`ui_list_windows` 过滤 `loginwindow` 抹去锁屏信号，迫使外部靠“6KB 纯白截图”判断解锁。**建议**：用 `CGSessionCopyCurrentDictionary()["CGSSessionScreenIsLocked"]` 在 `ui_list_windows` 直接返回 `screen_locked` 与 `frontmost_app`，前台 `ui_act` 遇锁屏快速失败。
- **[D-P1-4] 每次 `ui_act`/`ui_inspect`/`ui_screenshot` 冗余多打一次全量 `list_windows` IPC + `include_small` 口径冲突**（`tools_cua.go:567-654, 886, 1198, 1211, 1220`）：Helper 已 fail-closed 校验 `allowed_apps`，Go 侧却仍每次先枚举整机 200+ 窗口（双倍 IPC、双倍加锁、最长阻塞 25s+35s=60s）。**建议**：`window_id > 0` 时直接交由 helper O(1) `queryWindowByID` + `ensureAppPermitted` 一步鉴权并共享顶层超时预算。
- **[D-P1-5] 桌面工具契约与易用性缺口**（`tools_cua.go:65-70, 154-229, 427-431`、`cua_helper_darwin.swift:611-647, 2622-2629, 3531-3571`）：
  1. 补 `action="key"`（对齐 `mobile_act`）；
  2. 补 `coord_space="percent"`（并对 `window` 严重越界坐标警告/报错）；
  3. 复用移动端已有的帧差视觉等待 `wait_for: "stable" | "change"` 到 `ui_act(action="wait")`；
  4. 为 `ui_inspect`/`ui_screenshot`/`ui_act` 增加 `title`/`title_contains` 自动重绑（应对导航后 `window_id` 变化，回传 `rebound_window_id`）。
- **[D-P1-6] 首次 `swiftc -O` 编译共用 15–25s 单次 op 超时易被中途强杀**（`cua_proc.go:130-156`、`cua_darwin.go:51-134, 225-232`）：升级后首次编译 4000 行 Swift 易超时，且 `compileCmd` 未传 `commandEnv()`。**建议**：为 `ensureBinary` 设独立 90s 编译预算并传 `commandEnv()`。

### P2（次要缺陷与可观测性）

- **[D-P2-1]** `tools_cua.go:504` 写 `wait_ms max 10000`，实际 `cua_helper_darwin.swift:3769` 对非 `wait` 动作静默 clamp 到 `5000ms` 且 `usleep` 持 Go 锁阻塞只读调用；建议对齐文档并回传 `settled_ms`。
- **[D-P2-2]** `postUnicodeText` (`cua_helper_darwin.swift:2694-2720`) `keyUp` 重复附带 unicode 载荷（部分 IME/WebView 易双打），`3466` 行 >40 字符静默切剪贴板；建议 `keyUp` 去重、显式切剪贴板并回传 `clipboard_used: true`。
- **[D-P2-3]** `features.go:380-397` `ui_list_windows` `outputSchema` 漏 `bounds`/`layer`/`bundle_name`；`tools_batch.go:32, 61` 漏 `raise`/`move` 且 ref 示例为旧版 `"e1"`。
- **[D-P2-4]** 在 `ui_list_windows` 或只读 `ui_status` 中暴露 `helper_pid`、`helper_generation`、`screen_locked`、`frontmost_app` 便于长跑监控。

---

## 二、移动端（Android/iOS `mobile_*` / `GbxTouchAgent` / `run_batch`）审计项

### P0（直接导致误动作、高频性能劣化或小程序/WebView 核心定位不可用）

#### [M-P0-1] 微信小程序 / 稀疏 WebView 定位缺口：`mobile_inspect` 漏判稀疏、`detect_visual` 2.9s 且 `box:[0,0,0,0]`、缺轻量 OCR
- **实战现象**：在 `com.tencent.mm/.plugin.appbrand.ui.AppBrandUI00` 实测 `mobile_inspect` 耗时 **2.82s**，返回 5 个无文本空 box（`role:""`）且无稀疏提示；`mobile_screenshot(detect_visual=true)` 耗时 **2.90s**（`android-cli+cv`），返回的所有 `v1..vN` 均为 `"box":[0,0,0,0]` 且无文字，迫使脚本外挂 `sips -> 90x200 BMP` 写像素颜色检测（~35ms）。
- **源码位置**：
  - `internal/mcpserver/mobile_android_cli.go:280, 294`（`parseAndroidCLILayoutJSON`）、`590-690`（`captureAndroidCLIVisualAnnotated` / `resolveAndroidCLIVisualLabels`）
  - `internal/mcpserver/mobile_backend.go:1189-1195`（`inspectWithOptions`）、`1265-1282`（`isSparseCanvasNodes`）、`2152-2166`（CV + `find_colors`）
  - `internal/mcpserver/mobile_vision.go:408-595`（`detectVisualBoxes`）
- **根因**：
  1. `parseAndroidCLILayoutJSON:294` 对空 `role==""` 放行，随后 `isSparseCanvasNodes:1269` 按 `len(nodes) > 2` 误判为非稀疏，吞掉稀疏提示且不回退 `uiautomator`。
  2. `resolveAndroidCLIVisualLabels:642-667` 批量查 `#1..#60` 失败时触发 **6–8 次串行 `android screen resolve` 二分进程**（2.90s 主因），仅得中心点无 `Box`，且图像标号 `#1..#N` 与句柄 `v1..vN` 命名错位。
  3. 纯 Go `detectVisualBoxes`（`step=5` + 2 轮膨胀）易黏连相邻芯片且无文字；GBX 已内嵌编译 `cua_helper_darwin.swift` / `cua_helper_windows.cs`，却未接入零依赖系统 OCR（Apple Vision / Windows `OcrEngine`）。
- **建议修复**：
  1. 修复 `parseAndroidCLILayoutJSON`（丢弃 `role == "" && !isInteractive && !hasContent`）与 `isSparseCanvasNodes`（按含文本/可编辑有效节点数 `<= 2` 判定），稀疏时提供回退 `uiautomator` 选项；
  2. **接入宿主零依赖原生 OCR**：macOS `cua_helper_darwin.swift` 接入 Apple Vision `VNRecognizeTextRequest`（`zh-Hans`/`en-US`，ANE ~50–120ms）、Windows 接入 `Windows.Media.Ocr.OcrEngine`，对外提供 `mobile_screenshot(ocr=true)` / `mobile_inspect(ocr_fallback=true)` 返回带精确 `box` + `text` 的 `t1..tN` 句柄，支持 `mobile_act(action="tap", ocr_text="户型评测")` 与 `wait(wait_for_ocr="...")`；
  3. 对齐 `android-cli` CV 的 `#N` 与 `vN` 句柄，修正 `find_colors` 在带框图上跑导致的色块污染（须用干净原图）。

#### [M-P0-2] `mobile_act` 在非 `wait` 动作下静默忽略 `wait_ms`
- **实战现象**：实测 `mobile_act(action="tap", ..., wait_ms=2200)` 实际 **0.06s** 返回，导致截到半截滑出动画与后续误点；`run_batch` 不得不在每步后插入显式 `action="wait"`，步骤数翻倍且加速触及 `maxBatchSteps=25`。
- **源码位置**：`internal/mcpserver/tools_mobile.go:275`（schema 明写 `"or post-action settle delay"`）、`internal/mcpserver/mobile_backend.go:2876-2892`（仅在 `InspectAfter || ScreenshotAfter` 为真时消费 `req.WaitMs`，且硬 clamp 到 `3000ms`）。
- **建议修复**：当 `action != "wait"` 且 `req.WaitMs > 0` 时无条件执行后置等待（上限对齐 10000ms，回填 `detail.waited_ms`）；仅在 `req.WaitMs <= 0` 且需后置 inspect/screenshot 时使用默认 80/200ms settle。

#### [M-P0-3] `platform="android"` 100% 穿透设备缓存且误调 macOS Swift `list_windows`；省略 `platform` 又每 15s 触发 `xcrun` 尖刺
- **实战现象**：真机实测微基准（`wait_ms=10`, 5 次）：传 `platform="android"` 为 `[42, 40, 40, 39, 38]ms`，真实跑批 `tap` p50 **70ms**；省略 `platform` 为 `[223, 11, 11, 11, 11]ms`，真实 `tap` p50 提速 **2.2x** 至 **32ms**（`swipe` `344ms -> 259ms`），但每 15s 过期全量刷新产生尖刺（`tap max=480ms`、`screenshot max=1.445s`）。
- **源码位置**：`internal/mcpserver/mobile_backend.go:775-779`（无条件调 `findMacWindow("com.apple.ScreenContinuity")`）、`809-814`（仅 `platformFilter == "all"` 写 `b.cachedList`）、`1132-1155`（15s 固定 TTL）。
- **建议修复**：
  1. 拆分按平台缓存（`androidCache`/`iosCache`）及 `device_id -> MobileDevice` 映射（60s 滑动续期，仅命令报设备离线/不存在时失效重探）；
  2. `ScreenContinuity` / `xcrun` / `idb` 探测严格限定在 `platformFilter == "all" || platformFilter == "ios"`；
  3. 已知 `device_id` 属 `android` 时，刷新仅重探 Android，避免触发 `xcrun devicectl`。

#### [M-P0-4] `mobile_*` 缺少严格参数校验（静默丢弃未知字段）+ `swipe`/`type`/`percent` 契约割裂
- **实战现象**：`swipe(x=50, y=75, end_x=50, end_y=25)` 静默丢弃 `end_x/end_y` 报生硬错误；`type(x=..., y=..., text=...)` 静默忽略 `x/y` 迫使拆为 `tap+wait+type`；`run_batch` 工具说明漏写 `from_x/from_y/to_x/to_y`。
- **源码位置**：`internal/mcpserver/tools_mobile.go:313, 330, 347, 377`（普通 `json.Unmarshal`，未复用 `decodeStrictCUAArgs`）、`mobile_backend.go:3114-3123, 3130-3174, 3207-3216, 3644-3661, 3726, 3784`、`tools_batch.go:37, 66`。
- **根因**：未启用 `DisallowUnknownFields()`；`resolveSwipePoints` 不支持 `(x,y,dx,dy)` 且 `direction` 忽略起点 `(x,y)`；`percent` 逐点判断 `>1.0` 在 `from=(0.5,0.5)` / `to=(50,50)` 组合下发生尺度突变退化为零位移；`type` 忽略 `x/y`。
- **建议修复**：
  1. 四个 `mobile_*` 启用 `DisallowUnknownFields()`，对常见别名给定向提示（`end_x/end_y -> to_x/to_y`、`duration -> duration_ms`、`click -> tap`、`scroll -> swipe`、`hotkey -> key`）；
  2. `swipe` 兼容 `(x, y, dx, dy)` 与 `(x, y, direction, distance)`；`tools_batch.go` 补齐 `from_x/from_y/to_x/to_y`；
  3. `type` 支持 `x/y` 自动 tap 聚焦 + 120ms settle 后清空/输入；
  4. 解决 `percent` 尺度歧义（新增 `coord_space="fraction"` 或对同一次 `swipe`/`touch_path` 全点统一判定尺度）。

---

### P1（影响 Android 15 实用性、长跑稳定性与截屏/等待效率）

- **[M-P1-1] Android 15 剪贴板粘贴触发双系统 Toast 遮挡画面 + `clear=true` 在纯 WebView/Android ≤11 脆弱**（`android_agent/GbxTouchAgent.java:382-390, 411-468`、`mobile_backend.go:3662-3705, 3930-3937`、`mobile_android_cli.go:472-502`）：
  - 每次 `PASTE_B64` 触发居中 `"已复制到剪贴板。"` + 底部 `"微信 已从您的剪贴板粘贴。"` 滞留 ~3s 遮挡搜索结果；`PASTE_B64` 用 `INJECT_MODE_ASYNC=0` 与后续 `press_enter` 竞态；`sendKeyCombo` 未发真实 `KEYCODE_CTRL_LEFT` DOWN/UP 且 ADB 兜底吞错。
  - **建议**：API 33+ 附加 `ClipDescription.EXTRA_IS_SENSITIVE=true`；`mobile_act(type)` 新增 `method: "auto" | "paste" | "keystrokes" | "ime"`（支持 `ADBKeyboard` 的 `ADB_INPUT_B64` 零 Toast 输入）；`sendKeyCombo` 补全 `CTRL_LEFT` DOWN/UP；`PASTE_B64` 改 `INJECT_MODE_WAIT_FOR_FINISH (2)` + 30–50ms settle。
- **[M-P1-2] `mobile_screenshot(save_temp=true)` 契约易误解、吞错、双倍编码，缺 `include_image=false` 与轻量像素探针**（`mobile_backend.go:2152-2166, 2251-2260, 2894-2926`、`mobile_vision.go:352-391`）：
  - `format="jpeg"` 时返回 `mime_type:"image/jpeg"` 但实际落盘为无损原图 `*-latest.png`，易误导且固定文件名会覆盖、写盘错被静默吞掉；脚本仅采样 4 个像素点却被迫每次传 10.4MB raw + 全分辨率 PNG + JPEG base64 经 stdio 回传（p50 594ms）。
  - **建议**：返回 `saved_mime_type`/`saved_width`/`saved_height`/`save_error`，支持可选 `output_path`/`save_format` 与 **`include_image: false`**；新增 `sample_points`（支持 `percent` 批量返回 RGB）并让 `find_colors`/`region` 支持 `percent`。
- **[M-P1-3] `wait_for="stable"` 在静止页耗 1.24s，且存在「未变先稳」假阳性、断连吞错空转与局部变化漏检**（`mobile_backend.go:2997-3088`、`mobile_vision.go:80-124`）：
  - 抓帧 (~500ms) + 睡 `pollMs` (200ms) 串行叠加致周期 ~600ms；无「先变后稳」语义，网络慢 >600ms 时误判已稳定；抓帧报错 `continue` 断连空转 30s；全屏均值易漏检局部芯片变化又易受 Toast 干扰。
  - **建议**：按帧起始时间对齐轮询、连续抓帧失败 3 次快失败；新增 `wait_for="settle"`（先变后稳）与 `percent` `region`；结合超阈像素占比判断。
- **[M-P1-4] 长跑鲁棒性与设备状态缺口**（`mobile_backend.go:385-394, 2312-2332, 3252-3274, 3796-3825`、`mobile_android_agent.go:244-272`、`GbxTouchAgent.java:35, 131`）：
  - 单次瞬时失败即**永久**置 `rawScreencapBad`/`gzipScreencapBad=true` 退化到慢速 `screencap -p`；`runAgent` 断连不重试直接降级 `adb shell input` 且 30s 禁用；`Command` 的 `c.mu.Lock()` 不响应 `ctx.Done()`；缺 `key="wakeup"`（`KEYCODE_WAKEUP=224`）及 `screen_on`/`keyguard_locked`/`keep_awake` 轻量状态接口（检查前台只能调 2.82s `mobile_inspect`）。
  - **建议**：`raw/gzip` 改为连续失败 3 次 + 60s 冷却恢复（`ctx.Err()!=nil` 不拉黑）；`runAgent` 断连自动重连重试 1 次 + 指数退避；`Command` 改可取消锁；`GbxTouchAgent` 对 `UP`/`KEY`/`PASTE_B64` 改 `INJECT_MODE_WAIT_FOR_FINISH`；补 `wakeup` 与 ~50ms 轻量 `action="status"` / `keep_awake`（`svc power stayon usb`）。

### P2（批处理人体工学、句柄一致性与 Schema 补全）

- **[M-P2-1] `run_batch` 编排繁琐**（`tools_batch.go:12, 85-103, 243, 336-352`）：建议新增顶层 `defaults`（共享 `device_id`/`coord_space`）与 `step_delay_ms`，在 Schema 公开已支持的 `arguments` 对象写法（免双层 `args_json` 转义），并对超出 `maxBatchImages` 的截断显式提示。
- **[M-P2-2] `mobile_inspect` 清空 `v1..vN` 句柄 + 非限定 ref 随机命中 + 横竖屏尺寸缓存过期**（`mobile_backend.go:3097, 3176-3194, 4864-4918`）：`storeMobileSnapshot` 覆盖 `latestRefs` 清掉 `v*`（与 `gbx-android/SKILL.md` 矛盾）；`lookupMobileRef` 遍历 Go map 顺序随机；`ensureDeviceSize` 旋转后不刷新。建议保留 `v*`、按 `snapID` 倒序查找、旋转敏感场景优先走 `<2ms` `GbxTouchAgent DISPLAY`。
- **[M-P2-3] `mobile_act` 缺失 `outputSchema` 且跨平台动作矩阵不透明**（`features.go:525-579`、`mobile_backend.go:4450-4860`）：补齐 `mobile_act` `outputSchema` 并在 Schema 标注 `touch_down`/`touch_move`/`touch_up`/`touch_path`/`pinch` 的平台支持情况。

---

## 三、Android 30 盘高压长跑实测遥测基线（2026-12-24）

30 盘连续 8m31s 真机深访（Samsung SM-G991U，Android 15，省略 `platform` 缓存模式，共 **893 次设备动作 + 183 次截图 + 89 次 `run_batch`**）：

- **稳定性亮点**：**0 报错、0 断连、0 次退化**（`android_agent_tap: 410, android_agent_swipe: 107, android_agent_paste: 30, android_agent_key: 56, sleep: 290`，100% 走常驻 `GbxTouchAgent`）。
- **分项延迟实测**：
  - `act:tap` (n=174)：avg `38ms`, p50 `32ms`, p95 `47ms`, max `242ms`（清晰可见 15s 缓存过期刷新尖刺 → 佐证 **[M-P0-3]**）
  - `act:key` (n=56)：avg `25ms`, p50 `21ms`, p95 `25ms`, max `128ms`
  - `act:swipe` (n=36)：avg `268ms`, p50 `259ms`, p95 `372ms`, max `384ms`
  - `run_batch` (n=89)：avg `1.237s`, p50 `0.993s`, p95 `1.853s`, max `2.308s`
  - `screenshot` (n=183)：avg `578ms`, p50 `559ms`, p95 `761ms`, max `1.299s`（累计 **105.8s，占总耗时 20.7%**，仅为了做 4 像素判定 → 强佐证 **[M-P1-2]**）
- **定量佐证 [M-P0-2]**：全部 893 次 `mobile_act` 中有 **290 次（32.5%）** 是被迫拆出来的纯 `action="wait"` 占位步。
- **定量佐证 [M-P0-1]（原生 OCR 缺口）**：本批约一半楼盘因首屏头图/活动卡片偏长，2 次上滑后盲点吸顶栏 `(24.0, 11.6)` 误点入图片触发全屏看图（`act:key back` 被迫兜底退出 **56 次**，导致这些楼盘只拿到首屏 1 张图）。若 GBX 接入宿主零依赖 OCR 直接定位 `"户型"` 锚点，深访满覆率可大幅跃升。

