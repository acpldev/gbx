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
| 10 | Multiple full window enumerations per tool call | **Mostly fixed** | Added O(1) `queryWindowByID` (`.optionIncludingWindow`) and reused resolved `WindowDTO` across `annotate`, `drag`, `inspect_after`, and `screenshot_after` (Go pre-check still calls `list_windows` once to enforce `--allow-app`) |
| 11 | Concurrent first-call helper compilation raced without cross-process lock | **Partial** | Added `O_CREATE\|O_EXCL` `acquireCompileLock` with 90s stale-lock recovery in `cua_proc.go` (used on macOS & Windows); optional precompiled universal release helper remains future work |
| 12 | Helper compile stderr buffered unbounded | **Fixed** | Replaced `bytes.Buffer` with `boundedTailBuffer{max: 8 << 10}` in `cua_darwin.go` and `cua_windows.go` |
| 13 | `annotate` failures swallowed while still reporting `annotated: true` | **Fixed** | Both Swift and C# set `annotated: true` only when overlay succeeds, otherwise `annotated: false` with `annotate_error` |
| 14 | `background` semantics contradicted tool description on HID actions | **Fixed** | HID actions (`drag`, `move`, foreground fallback) report `background: false` and `foreground_required: true`; `ui_act` description updated |
| 15 | Cancellation kills the helper, dropping in-memory snapshot refs | **Partial / Open** | Helper `Generation()` tracking added (`cua_darwin.go`, `cua_windows.go`); full async request-ID multiplexing on single-threaded AppKit/AX helper still requires a design pass |
| 16 | `latestRefAllowed` leaked `s<id>:eN` entries and broke across helper restarts | **Fixed** | Replaced with generation-scoped `cuaRefGuard` retaining at most 5 snapshots per helper generation and auto-clearing on generation bump |
| 17 | `stopLocked` waited unbounded on `<-b.readerDone` while reader sent without `select` | **Fixed** | Reader selects on `readerStop`; `stopLocked` bounds `<-b.readerDone` wait to 500ms in `cua_darwin.go` and `cua_windows.go` |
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
| 29 | `ui_act` error messages and `drag` ergonomics | **Fixed (kept 4-tool surface)** | Added `drag` `(x, y, dx, dy)` alias and actionable unsupported-action errors listing valid actions + hints (`key` → `hotkey`); kept unified 4-tool surface to preserve MCP client compatibility |

## Items needing measurement before any change

1. `SCDisplay.width/height` units in `cua_helper_darwin.swift` (`captureWithScreenCaptureKit`); compare against `CGDisplayModeGetPixelWidth` on Retina macOS before removing `* displayScale`.
2. Whether `SCShareableContent` completion can progress while the main thread blocks in `sem.wait`. The observable symptom is `capture_engine` falling back to `screencapture` on slow apps.
3. Real `postToPid` delivery rate for mouse and scroll events across Electron, AppKit, and Metal apps (and parent-vs-child PID cases such as WeChat / `WeChatAppEx`).
4. Whether empirical waits (`usleep(90_000)` on Web-Area unlock and `120_000`/`60_000` on app activation) can be replaced by event-driven readiness.
5. `CGWindowListCopyWindowInfo` cost with `include_offscreen=true` during Go's `--allow-app` pre-check.
6. Whether `kCGWindowName` is already empty without Screen Recording permission (decides whether `ui_list_windows` can leak titles).
7. `opInspectMenubar`'s `concurrentPerform` concurrency upper bound (note: ref numbering determinism was fixed by sorting `foundBars` by original candidate index).
8. `is_on_screen` accuracy for attached/child windows (e.g. WeChat mini-program `com.tencent.flue.WeApp` reporting `is_on_screen: false` while visibly rendered).
