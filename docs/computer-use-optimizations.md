# Computer Use optimization backlog

Inventory of confirmed defects and improvement candidates in the opt-in desktop/mobile
Computer Use stack (`--enable-computer-use` / `--computer-use-only`): `internal/mcpserver/tools_cua.go`,
`internal/mcpserver/cua_proc.go`, `internal/mcpserver/cua_darwin.go`,
`internal/mcpserver/cua_helper_darwin.swift`, `internal/mcpserver/cua_windows.go`,
`internal/mcpserver/cua_helper_windows.cs`, `internal/mcpserver/mobile_backend.go`.
Subsystem contracts live in [development-architecture.md](development-architecture.md);
this file tracks status and evidence for each item.

Items marked **needs measurement** are inferences the code alone cannot settle on a Linux host
and require profiling/observation on live macOS hardware.

## Priority table

| # | Defect | Status | Notes / Implementation |
|---|---|---|---|
| 1 | No deadline on any CUA call; one hung target app blocks every `ui_*`/`mobile_*` tool | **Fixed** | Per-op `context.WithTimeout` in `policyCUABackend` (`cua_proc.go`); `makeAppAXElement` sets `AXUIElementSetMessagingTimeout` on every app/window in `cua_helper_darwin.swift`; `screencapture` fallback bounded to 8s with terminate-on-timeout |
| 2 | Response decode failure leaves helper running and misaligns subsequent responses | **Fixed** | `stopLocked()` called on decode error in both `cua_darwin.go` and `cua_windows.go` |
| 3 | `full_screen` capture bypasses sensitive-app protection | **Fixed** | `maskBlockedWindows` (`cua_helper_darwin.swift`) and `MaskBlockedWindowsOnBitmap` (`cua_helper_windows.cs`) black-mask all visible blocked-app window rects on `full_screen` captures and report `redacted_blocked_windows`; `--allow-app` continues to disable `full_screen` |
| 4 | Blocklist contained bogus `com.apple.coreservices.coreservicesuiagent` instead of `com.apple.coreservices.uiagent` | **Fixed** | Corrected bundle ID and added process names across Go/Swift/C#; `TestCUABlocklistParityAcrossGoSwiftAndCSharp` enforces parity |
| 5 | Mobile-to-desktop bridge skipped `--allow-app` entirely | **Fixed** | `New()` in `protocol.go` wraps `s.cua` in `policyCUABackend` before passing it to `newDefaultMobileBackend`, injecting `allowed_apps`, `background_only`, and deadlines on every `Call`; Swift & C# fail closed if `allowed_apps` is absent on guarded ops |
| 6 | `jsonInt` silently coerced unknown types to `0` and wrote fallback targets back | **Fixed** | Replaced untyped map decoding with strict typed structs + `DisallowUnknownFields()` (`decodeStrictCUAArgs` in `tools_cua.go`) |
| 7 | Bare `eN` refs always resolved to newest snapshot | **Fixed** | Helpers emit generation-qualified `sN:eM` refs by default (`mobile_backend.go` uses `qualifySnapshotRef`); bare `eM` remains accepted with `ref_warning` across snapshots and rejects explicit `window_id` mismatches |
| 8 | Per-node AX traversal cost 11–14 Mach IPCs; read `focused`/`selected` on dropped nodes | **Fixed** | Batched 7 common attrs and `axFrame` via `AXUIElementCopyMultipleAttributeValues`; deferred `focused`/`selected`/`axFrame` strictly to kept nodes |
| 9 | Unbounded traversal & slow `wait_for_query` polling | **Fixed** | Leaf-role child/settable skipping, `AXMenuBar` skipping, proportional `maxRawDepth`, default `maxVisited=6000`, and `wait_for_query` early exit (`max_nodes=1`, `max_visited=1500`) |
| 10 | Multiple full window enumerations per tool call | **Fixed** (2026-12-24, D-P1-4) | Added O(1) `queryWindowByID` (`.optionIncludingWindow`) and reused resolved `WindowDTO` across `annotate`, `drag`, `inspect_after`, and `screenshot_after`; a generation-scoped Go window cache means repeated calls targeting a known `window_id` no longer pre-call `list_windows` (see audit table below) |
| 11 | Concurrent first-call helper compilation raced without cross-process lock | **Partial** | Added `O_CREATE\|O_EXCL` `acquireCompileLock` with 90s stale-lock recovery in `cua_proc.go` (used on macOS & Windows); optional precompiled universal release helper remains future work |
| 12 | Helper compile stderr buffered unbounded | **Fixed** | Replaced `bytes.Buffer` with `boundedTailBuffer{max: 8 << 10}` in `cua_darwin.go` and `cua_windows.go` |
| 13 | `annotate` failures swallowed while still reporting `annotated: true` | **Fixed** | Both Swift and C# set `annotated: true` only when overlay succeeds, otherwise `annotated: false` with `annotate_error` |
| 14 | `background` semantics contradicted tool description on HID actions | **Fixed** | HID actions (`drag`, `move`, foreground fallback) report `background: false` and `foreground_required: true`; `ui_act` description updated |
| 15 | Cancellation kills the helper, dropping in-memory snapshot refs | **Partial / Open** | Helper `Generation()` tracking added (`cua_darwin.go`, `cua_windows.go`); since 2026-12-24 (D-P0-1) an expired caller waiting for the macOS helper no longer acquires the call semaphore or kills a freshly recovered helper, but an in-flight cancelled call still restarts the helper; full async request-ID multiplexing on the single-threaded AppKit/AX helper still requires a design pass |
| 16 | `latestRefAllowed` leaked `s<id>:eN` entries and broke across helper restarts | **Fixed** | Replaced with generation-scoped `cuaRefGuard` retaining at most 5 snapshots per helper generation and auto-clearing on generation bump |
| 17 | `stopLocked` waited unbounded on `<-b.readerDone` while reader sent without `select` | **Fixed** | Reader selects on `readerStop`; `stopLocked` bounds `<-b.readerDone` wait to 500ms in `cua_darwin.go` and `cua_windows.go`; macOS additionally kills the helper's process group and bounds `cmd.Wait()` to 1s (2026-12-24, D-P0-1) |
| 18 | Coordinate occlusion checks skipped in background mode; covered foreground clicks dropped silently | **Fixed** | `checkOcclusion` guards against blocked sensitive apps even in background mode, checks window IDs as well as PIDs, and reports `occluded: true` + `occluded_by` |
| 19 | Secure-field guard relied on stale inspect flag; coordinate typing lacked secure checks | **Fixed** | Live act-time `isSecureAXElement` / `IsPassword` checks on `set_value`, `type(ref)`, `type(x, y)` hit-test, and focused element in both Swift and C# |
| 20 | Hardcoded ANSI keycodes broke non-US layouts; table rebuilt per call | **Fixed** | Layout-aware `TISCopyCurrentKeyboardLayoutInputSource` (with ASCII-capable fallback) + `UCKeyTranslate` cached by layout ID, `static let ansiKeyCodeMap` with `f13`–`f20`/`capslock`/`kp_enter`, macOS `delete`/`backspace`=51 & `forwarddelete`=117 |
| 21 | `lastShot` never validated for freshness on `coord_space='image'` | **Fixed** | Both Swift and C# validate target window existence and frame (±2pt/px) before mapping `coord_space='image'` |
| 22 | `unlockedPIDs` keyed by pid only and never evicted | **Fixed** | Keyed by `AppInstanceKey(pid, launchTime)` with dead-PID eviction in `cua_helper_darwin.swift` |
| 23 | `encodeDict` triple-serialized DTOs and returned `[:]` silently on error | **Fixed** | Replaced with direct `.toDict()` methods on `RectDTO`, `DisplayDTO`, `WindowDTO`, `UINodeDTO` |
| 24 | SCK display scale, region cap, and timeout concurrency | **Partial** | Cancelled SCK `Task` on 4s timeout and capped SCK capture dimensions with `region`; `SCDisplay.width/height * displayScale` left intact pending live macOS measurement (#1 below) |
| 25 | Monolithic 523-line `opAct` with duplicated modifier/cursor logic | **Fixed** | Split into `actWindow`, `actAppLifecycle`, `actPointer`, `actText`, `actKeyboard`, `actWait` with shared `parseModifierFlag`/`parseModifiers` and `restoreCursorIfNeeded` |
| 26 | Go-Swift op contract undocumented and drifted from schemas | **Fixed** | Documented full wire contract in `cua_proc.go`, aligned schemas, and added `TestCUASchemaMatchesStrictDecodersAndHelperActions` |
| 27 | `status` op believed dead code | **Verified active** | Confirmed live caller at `mobile_backend.go:4235` (captures `frontmost_app.pid` before iOS Simulator foreground typing); kept, documented in wire contract, and added to `cua_helper_windows.cs` |
| 28 | Swift helper had compile-only test coverage | **Fixed** | Added `op="selftest"` in both Swift and C# helpers, executed by `cua_darwin_test.go` (macOS CI) and `cua_windows_test.go` (Windows CI) |
| 29 | `ui_act` error messages and `drag` ergonomics | **Fixed (kept 4-tool surface)** | Added `drag` `(x, y, dx, dy)` alias and actionable unsupported-action errors listing valid actions + hints; kept unified 4-tool surface to preserve MCP client compatibility. Since 2026-12-24 (D-P1-5) `action="key"` is a first-class single-key action |

## Audit 2026-12-24 (v1.0.0-23) resolution

Source: [computer-use-audit-2026-12-24.md](computer-use-audit-2026-12-24.md) (hz-house-map long-run
WeChat desktop + Android 15 field findings). All items below were fixed in three batches; the
unit/selftest evidence named in each row runs in CI (`go test -race ./internal/mcpserver ./cmd`,
including `TestDarwinCUAHelperCompilesAndSelfTests` and `op="selftest"` on the macOS helper).

### Desktop (`ui_*`, `gbx mcp-server`)

| ID | Item | Status | Resolution |
|---|---|---|---|
| D-P0-1 | Long-run stderr 64KB pipe deadlock, `b.mu` ignoring `ctx.Done()`, cancel lock storm | **Fixed** (Batch 1) | `Server.logf` writes to a bounded async logger (`asyncLogger`, 256-line queue; a full queue drops lines and counts them via `Server.DroppedLogs()`, emitting a drop notice once output drains) so RPC paths never block on stderr; new `--quiet` and `--log-file <path>` (`Config.Quiet` / `Config.LogFile`). `Serve()` now cancels in-flight calls, then closes CUA/mobile/serve-bridge backends, then does a bounded `wg.Wait()` (3s), then drains the logger (500ms). `darwinCUABackend` replaces `sync.Mutex` with a 1-cap channel semaphore that honors `ctx.Done()` and `Close()`, starts the helper with `process.ConfigureGroup` (`Setpgid`), and `stopLocked` kills the process group and bounds `cmd.Wait()` to 1s. Tests: `TestAsyncLoggerNeverBlocksOnFullStderrPipeAndTracksDrops`, `TestServeShutdownClosesCUABeforeWaitingForStuckCall`, `TestDarwinCUACallSemaphoreRespectsContextCancelAndPreventsLockStorm`, `TestDarwinCUAStopKillsProcessGroupAndBoundsWaitWithLeakedFDs`, `TestMCPServerQuietAndLogFileFlags` |
| D-P0-2 | Occluded foreground `ui_act` blindly delivered HID and returned `ok: true` | **Fixed** (Batch 1) | `ui_act on_occluded: "raise" (default) \| "error" \| "warn"`: foreground HID raises the target, re-checks occlusion, and aborts with an error instead of clicking the occluder; `activateApp`/`raise` combine `AXFrontmost`+`AXMain`+checked `AXRaise`+`activateIgnoringOtherApps` with a post-raise occlusion re-check; `findAXWindow` matches `CGWindowID` through `_AXUIElementGetWindow` and never falls back to `axWins.first`; co-located child renderers (`WeChatAppEx`) are the same logical target; `ui_list_windows` exposes `z_order`, `occluded_by`, `include_floating`; `run_batch` halts on failed/occluded foreground `ui_act` steps |
| D-P0-3 | Blank ScreenCaptureKit frames never detected | **Fixed** (Batch 2) | 16x16 grid blank-frame analysis falls back to `screencapture -x -o -l <wid>` (and co-located child windows); still-blank frames report `blank_frame: true` / `screen_locked: true` and never overwrite `lastShot`; `ui_screenshot engine: "auto" \| "screencapturekit" \| "screencapture"`, `save_temp`, validated `output_path` |
| D-P0-4 | Background `scroll` on multi-process renderers silently succeeded | **Fixed** (Batch 2) | `scroll` goes through `collectAXCandidatePIDs` and tries AX scrolling first; new `steps`, `unit: "line" \| "pixel"`, `verify_change` (32x32 luma fingerprint, reports `scrolled`/`change_mad`/`change_ratio`), `fallback_foreground`; co-located renderer PIDs inherit the parent's `--allow-app` permission |
| D-P1-1 | `CUAHelper.run()` leaked Objective-C memory | **Fixed** (Batch 1) | Every command iteration runs inside `autoreleasepool` |
| D-P1-2 | `restore_focus` thrash and `activateIfNeeded(nil)` in multi-window apps | **Fixed** (Batch 3) | `type`/`hotkey`/`key`/`focus` pass the resolved `axWin`; `run_batch hold_focus: true` suppresses intermediate `restore_focus` and restores once on the last `ui_act` |
| D-P1-3 | No read-only lock-screen signal | **Fixed** (Batch 2) | `ui_list_windows` returns `screen_locked` and `frontmost_app`; foreground `ui_act` fails fast while locked |
| D-P1-4 | Redundant full-machine `list_windows` before every call | **Fixed** (Batch 3) | `ensureTargetWindowAllowed` consults a bounded, helper-generation-scoped window cache: a hit needs no `list_windows`, a miss does one lookup (`include_small`/`include_floating` for `window_id` targets); blocklist, `--allow-app`, and title policy checks still run on every path, and a stale `window_id` is evicted and retried once |
| D-P1-5 | Desktop contract gaps | **Fixed** (Batch 3) | `action="key"`, `coord_space="percent"`/`"fraction"`, `wait_for: "stable" \| "change" \| "settle"` (frame-diff, `timeout_ms`, `poll_ms`), `title`/`title_contains` window rebinding with `rebound_window_id` |
| D-P1-6 | First `swiftc -O` compile shared the 15–25s op timeout | **Fixed** (Batch 1) | Optional `cuaPreparer.Prepare` runs before the per-op deadline starts; compile gets an independent 90s budget (still cancelled by explicit cancel/`Close()`), `commandEnv()`, and process-group cleanup. Test: `TestDarwinCUACompileIndependentBudgetAndCommandEnv`, `TestPolicyCUABackendRunsPreparerBeforeOpTimeout` |
| D-P2-1 | `wait_ms` documented 10000 but silently clamped to 5000 inside the helper | **Fixed** (Batch 3) | Max 10000 everywhere; post-action `wait_ms` runs on the Go side (never holding the helper lock) and is reported as `settled_ms` |
| D-P2-2 | `keyUp` re-attached unicode payload; silent >40-char clipboard switch | **Fixed** (Batch 3) | `keyUp` carries no unicode payload; clipboard fallback is explicit and reported as `clipboard_used` |
| D-P2-3 | Stale `outputSchema`/batch docs | **Fixed** (Batch 2/3) | `ui_list_windows` (bounds/layer/bundle_name/z_order/occluded_by/screen_locked/frontmost_app/helper_pid/helper_generation), new `ui_act` and `mobile_act` schemas, `run_batch`/`read_batch` docs use `s1:e1` refs and list the new arguments |
| D-P2-4 | No helper monitoring fields | **Fixed** (Batch 3) | `ui_list_windows` reports `helper_pid`, `helper_generation`, `screen_locked`, `frontmost_app` |

### Mobile (`mobile_*`, `run_batch`)

| ID | Item | Status | Resolution |
|---|---|---|---|
| M-P0-1 | Sparse WebView/mini-program detection, slow `detect_visual`, no OCR | **Fixed** (Batch 2) | Filler nodes are dropped and sparse trees fall back to `uiautomator`; CV label resolution is bounded and aligned `#N`↔`vN` with real boxes; `find_colors`/OCR/`save_temp` run on the clean unannotated frame; host-native OCR via helper `op="ocr_image"` (Apple Vision, `policyCUABackend` allows it without a target app, 20s deadline) powers `mobile_screenshot ocr`, `mobile_inspect ocr_fallback`, `mobile_act ocr_text` / `wait_for_ocr`, with `t1..tN` refs |
| M-P0-2 | `mobile_act` ignored `wait_ms` on non-`wait` actions | **Fixed** (Batch 1) | Unconditional post-action wait (max 10000ms, `ctx`-aware), reported as `waited_ms` |
| M-P0-3 | `platform="android"` bypassed the device cache and probed macOS/`xcrun` | **Fixed** (Batch 1) | Per-platform caches plus a `device_id -> device` cache with 60s sliding TTL invalidated only on offline/not-found errors; `ScreenContinuity`/`xcrun`/`idb` probing only for `platform=all\|ios` |
| M-P0-4 | Loose `mobile_*` argument decoding, `swipe`/`type`/`percent` contract gaps | **Fixed** (Batch 2) | Strict `DisallowUnknownFields` with alias hints, `swipe (x,y,dx,dy)` / `(x,y,direction,distance)`, `type(x,y)` tap-to-focus, uniform `percent` scale plus new `coord_space="fraction"`; `run_batch defaults` is filtered per target tool schema so shared keys never trip strict decoders |
| M-P1-1 | Android 15 clipboard double-Toast, `PASTE_B64`/key combo races | **Fixed** (Batch 3) | `type method: "auto" \| "paste" \| "keystrokes" \| "ime"`; sensitive clipboard flag on API 33+, `INJECT_MODE_WAIT_FOR_FINISH`, real `CTRL_LEFT` down/up in `GbxTouchAgent` |
| M-P1-2 | `save_temp` contract and heavy pixel probes | **Fixed** (Batch 3) | `saved_mime_type`/`saved_width`/`saved_height`/`save_error`, `output_path`/`save_format`, `include_image=false`, `sample_points` (`sampled_points` with RGB/hex), `percent`/`fraction` `region`/`find_colors` |
| M-P1-3 | `wait_for="stable"` timing/false positives | **Fixed** (Batch 3) | Start-aligned polling, 3-error fast-fail, new `wait_for="settle"` (change then stable), `percent`/`fraction` `region`, changed-pixel-ratio detection |
| M-P1-4 | Permanent `rawScreencapBad`, non-cancellable agent lock, no device status | **Fixed** (Batch 3) | 3 consecutive failures + 60s cooldown recovery (never on cancelled contexts), cancellable agent semaphore with one reconnect retry, `key="wakeup"`, `action="status"` (`screen_on`, `keyguard_locked`, `current_app`, `orientation`, `width`, `height`), `action="keep_awake"` |
| M-P2-1 | `run_batch` ergonomics | **Fixed** (Batch 2) | `defaults`, `step_delay_ms` (0–5000), `hold_focus`, `arguments` object shorthand in the schema, `images_truncated`/`omitted_images` in results |
| M-P2-2 | `v*` handles wiped by `mobile_inspect`, random ref lookup, stale rotation size | **Fixed** (Batch 3) | `v*`/`t*` refs survive `mobile_inspect`, ref lookup is newest-snapshot-first and deterministic, size cache refreshed on rotation |
| M-P2-3 | `mobile_act` missing `outputSchema`, opaque platform matrix | **Fixed** (Batch 2/3) | `mobile_act` `outputSchema` plus per-action platform notes in the tool schema |

## Feedback 2026-12-30 (v1.0.0-25) browser automation resolution

Source: [gbx-computer-use-feedback.md](gbx-computer-use-feedback.md) (real Chrome multi-window, modal/portal, iframe, and in-page JS layout audit).

| # | Item | Status | Resolution |
|---|---|---|---|
| 1 | AX `window_id` vs Chrome AppleScript window ID mismatch & `window 1`/`tab N` index drift | **Fixed** | `browser_page_darwin.go` queries `CGWindowListCopyWindowInfo` directly in JXA and correlates every AppleScript browser window (`browser_window_id`) to its macOS AX/`CGWindowID` (`window_id`) via exact ID (Safari) or bounds + title + z-order bijection (Chromium), plus exposes stable `tab_id` and `windows[]` on `list_tabs=true`. Both `browser_read_page` and `browser_eval` accept `window_id`, `browser_window_id`, and `tab_id` directly and fail closed when unmatched. |
| 2 | In-page JS execution silently hit wrong active tab with no guard | **Fixed** | Added guarded mutating `browser_eval` tool (forwarded by `IsComputerUseTool` / `gbx serve`, background-safe): refuses unverified active-tab execution unless pinned by `tab_id`/`url_contains`/`title_contains`/`window_id+tab_index` or guarded by `expected_url_contains`/`expected_title_contains` (or explicit `allow_active_tab=true` with a response warning). Both `browser_read_page` and `browser_eval` verify `expected_url_contains`/`expected_title_contains` *before* running JS, wrap scripts in a CSP-safe IIFE validated in host JXA, detect Promises, and echo full tab provenance. |
| 3 | Ambiguous behavior when pressing expired / generation-mismatched AX handles | **Fixed** | Both `cua_helper_darwin.swift` and `cua_helper_windows.cs` track per-window/per-scope latest snapshot IDs (respecting `preserve_latest_refs`) and store element identity (`role`, normalized `label`, `frame`) in `RefEntry`. `lookupRef` rejects evicted/future/superseded snapshots, `window_id` mismatches (qualified or bare), closed windows, detached/invalid elements, zero-size hidden frames, and role/non-editable-label drift; `press`/`set_value` never fall back to stale cached coordinate clicks on invalid elements. |
| 4 | `ui_inspect` truncated React portals at end of DOM and `query` missed unlabeled `textarea` | **Fixed** | Raised default `max_nodes` from 200 to 500 (`maxVisited=16000`) for `web_only`/web/dialog roots; added `role_root="dialog"` (`modal`/`alertdialog`/`portal`, reverse-order child scan inside `AXWebArea`/`Document` to hit trailing portals immediately), `root_ref` subtree inspection, `roles` portable role filtering (`textarea`, `textfield`, `input`, `button`, etc.), linked `<label>` (`AXTitleUIElement`) + `AXHelp`/`AXRoleDescription`/`AXIdentifier` + portable role aliases in `query` matching, and actionable truncation hints. |
| 5 | Design note: `ui_screenshot` captured full browser chrome instead of webpage viewport | **Added** | Added `ui_screenshot(web_only=true)` on macOS (`AXWebArea`) and Windows (`Document`) to crop cleanly to the webpage viewport excluding tab/address/bookmarks bars while keeping `bounds`, `scale_x`/`scale_y`, `lastShot`, `region`, `annotate`, `web_url`, and `web_title` aligned. |

## Items needing measurement before any change

1. `SCDisplay.width/height` units in `cua_helper_darwin.swift` (`captureWithScreenCaptureKit`); compare against `CGDisplayModeGetPixelWidth` on Retina macOS before removing `* displayScale`.
2. Whether `SCShareableContent` completion can progress while the main thread blocks in `sem.wait`. The observable symptom is `capture_engine` falling back to `screencapture` on slow apps.
3. ~~Real `postToPid` delivery rate for mouse and scroll events across Electron, AppKit, and Metal apps (and parent-vs-child PID cases such as WeChat / `WeChatAppEx`)~~ **answered 2026-12-20, see "Retest on v1.0.0-21"**: mouse delivery is ~0 on the AppKit and WeChat targets tested, keyboard delivery is reliable.
4. Whether empirical waits (`usleep(90_000)` on Web-Area unlock and `120_000`/`60_000` on app activation) can be replaced by event-driven readiness.
5. `CGWindowListCopyWindowInfo` cost with `include_offscreen=true` during Go's `--allow-app` pre-check.
6. Whether `kCGWindowName` is already empty without Screen Recording permission (decides whether `ui_list_windows` can leak titles).
7. `opInspectMenubar`'s `concurrentPerform` concurrency upper bound (note: ref numbering determinism was fixed by sorting `foundBars` by original candidate index).
8. `is_on_screen` accuracy for attached/child windows (e.g. WeChat mini-program `com.tencent.flue.WeApp` reporting `is_on_screen: false` while visibly rendered).

## Retest on v1.0.0-21 (2026-12-20)

Helper binary `~/.local/bin/gbx` 1.0.0-21, server flags
`gbx mcp-server --computer-use-only --lock-workspaces` (no `--background-only`). Targets:
WeChat main window `76371` (pid 50006), 小鸡选房 mini-program window `77983` (owner pid 50006,
renderer pid 50018, own window `77982` reported `is_on_screen: false`), and a scratch TextEdit
document opened with `open -g`.

Shipped and confirmed working:

- Item 18 (occlusion reporting): a background click on a point under the terminal returned
  `{"occluded": true, "occluded_by": {"app": "iTerm2", "pid": 72527, "window_id": 77909}}`.
  The earlier "silent no-op" reading of the crawl was this occlusion; covered-window calls
  return `occluded` rather than failing silently.
- Item 14 (`foreground_required` / `method` reporting): present on the act results.
- Background `ui_screenshot` via ScreenCaptureKit, `move_window` (`ax_set_position`) and
  `resize_window` (`ax_set_size`) never changed the frontmost app (iTerm2 throughout).
- Background `type` reaches an unfocused window: `method: unicode_keystrokes` inserted text into
  the TextEdit document while iTerm2 stayed frontmost.

New findings (all resolved after v1.0.0-21):

- **Resolved — `cg_pid` mouse events are silently dropped.** Three independent targets: the WeChat sidebar
  and chat-list rows (identical `screenshot_after` bytes 111223 → 111223 across two clicks), and
  TextEdit, where a click below the first line left the insertion point at document start, so
  typing produced `Xseed line`. This closed measurement item 3 for AppKit and WeChat custom-drawn
  content: keyboard posting works, mouse posting does not.
  - *Fix:* macOS `cua_helper_darwin.swift` no longer silently posts dropped `CGEvent.postToPid`
    mouse clicks in `actPointer` (`click`/`right_click`/`double_click`), `actText` (`type` with
    `x`/`y`), or `press` `fallback_click`. Background coordinate clicks succeed only via real
    Accessibility actions (`ax_hit_press` / `ax_show_menu`); otherwise they return an actionable
    error (including occlusion context and checked PIDs) directing callers to `background=false`
    (which uses `cg_hid` with automatic `restore_focus`/`restore_cursor`) or `ui_inspect` refs.
    Background `cg_pid_scroll` emits a `delivery_note` reminding callers to verify with
    `screenshot_after` or retry with `background=false`.
- **Resolved — `ax_hit_press` is the one background path that does drive a mini-program.** Passing the
  renderer pid (`pid: 50018`) made `ui_act click` resolve an Accessibility element at the screen
  point and `AXPress` it, switching the native tabBar from 首页 to 我的 and back.
  - *Fix:* `collectAXCandidatePIDs` in `cua_helper_darwin.swift` now automatically discovers
    explicit `pid`, window owner `pid`, and permitted co-located/overlapping layer-0 renderer
    PIDs (such as `WeChatAppEx`, even when its attached window reports `is_on_screen: false`)
    sharing the target window's bounds, and tries AX hit-testing across them (for both `click`
    `AXPress`/`AXConfirm`/`AXPick` and `right_click` `AXShowMenu`), reporting `ax_pid`.
- **Resolved — Mini-program page content has no Accessibility presence at all.** `AXManualAccessibility` on
  pid 50018 returns -25205 (`kAXErrorAttributeUnsupported`) and `AXEnhancedUserInterface`
  returns -25208 (`kAXErrorNotImplemented`), so the Chromium unlock in item 22 had nothing to
  switch on; `AXUIElementCopyElementAtPosition` returned `AXMenuBar` for arbitrary in-window points.
  - *Fix:* `unlockWebAccessibility` now inspects `AXError` return codes, caches support per
    `AppInstanceKey` (`[AppInstanceKey: Bool]`), and skips the 90ms sleep when neither attribute
    is supported; `shouldSkipAXHitRole` rejects bogus `AXMenuBar`/`AXMenuBarItem` hits when
    `pt.y > 40`; `inspectWindow` includes an actionable custom-drawn `hint` when `nodes` is empty.
- **Resolved — `ax_hit_press` misses on the first attempt after a navigation.** The same point missed
  once while the AX tree was rebuilding and succeeded on immediate retry.
  - *Fix:* `tryBackgroundAXActionAcrossPIDs` automatically performs one 120ms-delayed retry
    across candidate PIDs before declaring no AX element found, and reports `ax_retried: true`
    when the retry succeeds.
- **Resolved — Occlusion check missed Activity Monitor on `coord_space: "screen"` clicks.**
  - *Fix:* `resolveScreenPoint` no longer ignores explicit `window_id`/`pid`/`app` under
    `coord_space: "screen"` (which previously fell back to `topWindowAt(pt)` and treated the
    occluding window as the target with `occluded=nil`). Explicit window targets always run live
    `checkOcclusion` (with explicit `kCGWindowIsOnscreen == false` skipping in `topWindowAt`) and
    foreground pointer actions re-run fresh `checkOcclusion` right before posting HID events.
- **Resolved — `resize_window` ignored `x`/`y`.**
  - *Fix:* Go (`tools_cua.go`) and Swift (`actWindow`) reject partial origin (`x` without `y` or
    vice versa). On macOS, `resize_window` now applies macOS's `Size -> Position (AXError checked)
    -> Size` sequence, reports `method: "ax_set_frame"` when repositioning, and re-reads
    `axFrame(axWin)` to return the actual resulting `x`/`y`/`width`/`height`.
- **Resolved — `screenshot_after` captured the wrong window when `window_id` and `pid` were paired.**
  - *Fix:* `actPointer` and `actText` never overwrite an explicit `window_id` with a hit-test
    window ID, and `opAct` pins `postParams["window_id"] = actedWindowID` while removing `pid`
    and `app` (and clearing stale `resolvedWindow` if its ID differs) before `inspect_after` /
    `screenshot_after`.
- **Resolved — `background_only` was server-flag only.**
  - *Fix:* Added optional per-call `background_only` boolean to `ui_act` and `ui_screenshot`
    schemas and strict decoders in `tools_cua.go` (`effectiveBackgroundOnly := s.backgroundOnly ||
    *args.BackgroundOnly`). Per-call `background_only=true` enforces strict background rules on
    non-strict servers, while per-call `background_only=false` is rejected when server
    `--background-only` is active.

