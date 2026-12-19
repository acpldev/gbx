# Computer Use optimization backlog

Inventory of confirmed defects and improvement candidates in the opt-in desktop/mobile
Computer Use stack (`--enable-computer-use` / `--computer-use-only`): `internal/mcpserver/tools_cua.go`,
`internal/mcpserver/cua_darwin.go`, `internal/mcpserver/cua_helper_darwin.swift`,
`internal/mcpserver/mobile_backend.go`. Subsystem contracts live in
[development-architecture.md](development-architecture.md); this file tracks what to change,
with the evidence that each item is real.

Every item below was read out of the source at the cited line. Items marked
**needs measurement** are inferences the code alone cannot settle. Line numbers refer to the
tree at audit time (2026-12-19) and will drift.

## Priority table

| # | Defect | Evidence | Class | Fix | Size |
|---|---|---|---|---|---|
| 1 | No deadline on any CUA call; one hung target app blocks every `ui_*`/`mobile_*` tool | `protocol.go:556` (`WithCancel` only, no `WithTimeout` on the CUA path); `cua_darwin.go:227-229` (`Call` holds `b.mu` end to end); `cua_helper_darwin.swift:1402-1414` (`waitUntilExit`), `:1080-1099` (messaging timeout set only for the menubar probe) | availability | Per-op `context.WithTimeout` in `callCUA`; `AXUIElementSetMessagingTimeout` after every `AXUIElementCreateApplication` | S/M |
| 2 | Response decode failure returns an error but leaves the helper running with the channel intact, so every later response misaligns | `cua_darwin.go:276-278` (no `stopLocked` on the unmarshal error, unlike the ctx/read/write paths at `:257`, `:262`, `:244`, `:249`) | correctness | `stopLocked()` on any decode error; keep the invariant that suspicious protocol traffic restarts the helper | S |
| 3 | `full_screen` capture bypasses sensitive-app protection: the blocklist guards the AX tree, never the pixels | `tools_cua.go:554-558` (rejected only when `--allow-app` is set); `cua_helper_darwin.swift:1343-1346`, `:1356-1367` | security | Require an explicit opt-in for `full_screen`, or mask blocked-pid window rects after capture | M |
| 4 | Blocklist contains a non-existent bundle id, so `CoreServicesUIAgent` is unprotected by either table | `tools_cua.go:23` (`com.apple.coreservices.coreservicesuiagent`) and `cua_helper_darwin.swift:125` vs the real id `com.apple.coreservices.uiagent` (`/System/Library/CoreServices/CoreServicesUIAgent.app/Contents/Info.plist`); the name list (`tools_cua.go:32-38`, `swift:134-140`) has `coreautha` only | security | Correct the id, add the process name, and add a test that parses the Swift literals and diffs them against the Go maps | S |
| 5 | Mobile-to-desktop bridge skips `--allow-app` entirely | `allowed_apps` is injected only in `callCUA` (`tools_cua.go:325-333`); `mobile_backend.go` calls `b.cua.Call` directly at `:1520`, `:1640`, `:1785`, `:1895`, `:2937-3290`; `allowMacApp` is consulted once, at `mobile_backend.go:1542`; Swift treats a missing key as an empty list and allows everything (`cua_helper_darwin.swift:180-189`, `:208-210`) | security | Wrap the backend in one policy decorator that injects `allowed_apps` on every `Call`; distinguish "absent" from "empty" in Swift | S |
| 6 | `jsonInt` silently coerces unknown types to `0`, and the fallback target is written back into the args | `tools_cua.go:774-785` (handles only `float64`/`int`/`int64`), `:437-444` (falls back to `Frontmost && IsOnScreen`), `:668` (`args["window_id"] = target.WindowID`) | security | Strict typed decoding; reject unknown types and unknown fields instead of defaulting | S |
| 7 | Bare `eN` refs always resolve to the newest snapshot, so a stale handle silently acts on a different element | `cua_helper_darwin.swift:1593-1607` (`latestRefs` checked first), `:696-715` (every snapshot rewrites bare keys, `refCounter` restarts at 0) | correctness | Expose only `sN:eM`; warn when a bare ref resolves across snapshot generations | M |
| 8 | Per-node AX traversal costs 11-14 separate Mach round trips; no batched attribute API | `cua_helper_darwin.swift:774-786` (role, subrole, title, description, placeholder, value, enabled, focused, selected, actions, settable, plus `axFrame` at `:575-582` and `axChildren` at `:598-614`); `focused`/`selected` are read even when the node is dropped, unlike `axFrame` at `:817` | latency | `AXUIElementCopyMultipleAttributeValues` for the common attribute set; read focus/selection only for kept nodes | M |
| 9 | `max_nodes`/`max_depth` truncate output only; filtered nodes do not advance depth, so the whole tree is still walked, and `wait_for_query` repeats it up to 100 times | `cua_helper_darwin.swift:762-772` (`maxVisited = 12000`), `:810-817`, `:864` (`keep ? semanticDepth+1 : semanticDepth`), `:2385-2399` | latency | Let filters prune subtrees; give polling its own small `maxVisited` and an early exit | M |
| 10 | Two to four full window enumerations per tool call, on both sides of the boundary | `tools_cua.go:376-377` (Go pre-check) plus `cua_helper_darwin.swift:441-442` to `:728` (Swift re-resolves inside `opInspect`); `queryWindows` costs `CGWindowListCopyWindowInfo` + one `NSRunningApplication` per pid + a display scan per window (`:355-425`) | latency | Reuse the list within one call; add a `resolve_target` op returning `{window, permitted}` in one pass | M |
| 11 | First `ui_*` call compiles the helper with `swiftc -O` (measured 3.96 s) while holding `b.mu`, with no cross-process lock | `cua_darwin.go:100-103` (cache hit only when the hash-named file exists), `:115`, `:126-142`, `:144-149` | latency | `O_CREATE\|O_EXCL` build lock plus wait-for-target; precompile a universal helper into the release bundle and keep runtime compilation as fallback | M |
| 12 | Helper compile stderr is buffered unbounded and pasted whole into the tool error | `cua_darwin.go:138-142` uses a plain `bytes.Buffer`, while `:26-58` already defines `boundedTailBuffer` for helper stderr | maintainability | Reuse `boundedTailBuffer` (8 KiB) | S |
| 13 | `annotate` failures are swallowed, yet the response still claims `annotated: true` | `cua_helper_darwin.swift:1498` (`try? opInspect`), `:1545-1546` (unconditional flag), `:1481` (`annotate, !fullScreen` skips the overlay entirely) | correctness | Set `annotated` only when an overlay was actually drawn; return `annotate_error` otherwise | S |
| 14 | `background` semantics contradict the tool description: `scroll` posts a physical `mouseMoved`, `drag` hardcodes `background: false` | `cua_helper_darwin.swift:2242`, `:2212-2213`; the description at `tools_cua.go:222-228` promises no physical cursor movement | correctness | Keep background paths off `.cghidEventTap`, or report `foreground_required: true` when the fallback is unavoidable | S |
| 15 | Cancellation kills the helper, so all in-memory snapshot refs die with it | `cua_darwin.go:255-258` to `:201-218`; refs live only in `cua_helper_darwin.swift:116-120` | correctness | Add a request id and detach only the waiter; stamp responses with a helper generation so Go can invalidate its ref bookkeeping. Persisting snapshots is impossible: `RefEntry` holds a live `AXUIElement` (`:64-66`) | L |
| 16 | `latestRefAllowed` prunes bare `eN` only, so `s<id>:eN` entries accumulate forever, and snapshot ids restart at 1 after a helper restart | `tools_cua.go:344-353` vs `cua_helper_darwin.swift:702-712` | correctness | Key the deny set on `(generation, snapshotID)` and keep the last 5 generations, mirroring Swift | S |
| 17 | `stopLocked` waits on `<-b.readerDone` with no bound, while the reader sends into a cap-4 channel with no `select` | `cua_darwin.go:211`, `:180-192` | correctness | `select` with a short timeout in `stopLocked`; add a default branch in the reader before multiplexing is introduced | S |
| 18 | Screen-coordinate occlusion checks are skipped in background mode, so a click can land on a covering window | `cua_helper_darwin.swift:1665`, `:1686`, `:1698-1700`, `:2212-2213`; `topWindowAt` at `:1609-1644` uses `.optionOnScreenOnly`, so cross-Space hits return nil and fall through to `:1710` | security | Re-validate the topmost window for background coordinate input; report occlusion instead of silently proceeding | M |
| 19 | `set_value` secure-field guard reflects the AX state captured at inspect time; coordinate typing has no secure concept at all | `cua_helper_darwin.swift:2145-2149` (flag from `:776`), `:1672-1710` | security | Re-read `AXSecureTextField` at act time; refuse coordinate `type` onto a secure element detected under the point | M |
| 20 | Key codes are hardcoded ANSI positions, so non-US layouts send the wrong characters | `cua_helper_darwin.swift:1822` (Cmd+V = 9), `:2321` (Cmd+A = 0), `:2323`/`:2338` (51/36); `virtualKeyCode` at `:2437-2453` rebuilds a 70-entry table per call, omits `f13`-`f20`/keypad enter/capslock, and maps `delete` to 117 while `backspace` is 51 | correctness | Resolve key codes through the current keyboard layout (`TISCopyCurrentKeyboardLayoutInputSource`); make the table `static let` and fix the `delete` aliasing | M |
| 21 | `lastShot` is never validated for freshness, so `coord_space='image'` mis-maps after a window move/resize yet still reports success | `cua_helper_darwin.swift:1514-1528`, `:1676-1695`, `:1955-1996` | correctness | Record a window frame/sequence stamp with the shot and reject stale mappings | S |
| 22 | `unlockedPIDs` is keyed by pid and never evicted, so pid reuse skips the 90 ms Web-Area wait and yields an empty tree | `cua_helper_darwin.swift:119`, `:490-499` | correctness | Key on `(pid, launch)` and set the unlock attribute once per app rather than once per window lookup | S |
| 23 | `encodeDict` serializes every DTO three times and drops fields silently on failure | `cua_helper_darwin.swift:2477-2484` (`JSONEncoder` then `JSONSerialization` then `writeJSON`), used at `:350`, `:435`, `:884`, `:887`, `:1012`, `:1533`, `:1543`; `return [:]` loses `ref` for `drawAnnotatedOverlay` at `:1253` | latency | Encode the response once with `Codable`; surface the failure instead of returning an empty dict | M |
| 24 | SCK display path multiplies an already-pixel value by `displayScale`, and `region` skips the `maxDim` clamp | `cua_helper_darwin.swift:1177-1178` vs the correct window path at `:1183-1184`; `:1196-1205`; `sem.wait` timeout ignored at `:1210`, then the `screencapture` fallback at `:1398-1419` can run concurrently | latency | Needs measurement on `SCDisplay` units first; clamp `region` through `cfg.sourceRect`; distinguish timeout from failure | M |
| 25 | `opAct` is 523 lines with three near-duplicate snapshot builders, two modifier parsers, and three cursor-restore blocks | `cua_helper_darwin.swift:1916-2438`; snapshots at `:758-878`, `:946-1034`, `:1090-1145`; modifiers at `:1716-1729` vs `:2357-2366`; cursor restore at `:1772-1775`, `:2229-2232`, `:2250-2253` | maintainability | Split into `actWindow`/`actAppLifecycle`/`actPointer`/`actText`/`actKeyboard`/`actWait`; share one `RefCollector` and one `parseModifiers` | M |
| 26 | Go-Swift op contract is undocumented and has drifted in both directions | Swift honors `subrole_root` (`:745`), `record_snapshot` (`:729`), `preserve_latest_refs` (`:730`), `fallback_click` (`:1927`), none of which appear in the published schemas (`tools_cua.go:123-166`, `:222-313`); Swift reads `include_small` (`:429`) that Go sends only from `ui_list_windows` | maintainability | Add a field-level contract block (op, params, defaults, response keys) and a schema-vs-source consistency test | S |
| 27 | Dead code: the `status` op has no Go caller | `cua_helper_darwin.swift:285-286`, `:334-351` (grep confirms `callCUA`/`cua.Call` send only `list_windows`/`inspect`/`screenshot`/`act`) | maintainability | Delete it, or wire it into `cmd/doctor.go` as the permission and warm-up probe | S |
| 28 | Swift logic has zero test coverage: the Darwin test compiles the helper and never runs it | `cua_darwin_test.go:11` (`TestDarwinCUAHelperCompiles`); `cua_test.go:21-118` exercises only `fakeCUABackend` Go guardrails | maintainability | Add an `op="selftest"` asserting pure functions (`virtualKeyCode`, `truncateText`, `isBlockedApp`, `displayScale(for:)`, region-to-pixel mapping, node-keep heuristic) and drive it from the Darwin test | M |
| 29 | `ui_act` presents 22 actions and 31 parameters in one schema | `tools_cua.go:222-313` | ergonomics | Split AX-object actions from coordinate/pointer actions; accept `x/y/dx/dy` as aliases for `drag`, and list valid actions in the "unsupported action" error | M |

## Items needing measurement before any change

1. `SCDisplay.width/height` units at `cua_helper_darwin.swift:1177-1178`; compare against
   `CGDisplayModeGetPixelWidth` before removing the scale multiplication.
2. Whether `SCShareableContent` completion can progress while the main thread blocks in
   `sem.wait` (`:1165-1209`). The observable symptom is `capture_engine` falling back to
   `screencapture` on slow apps.
3. Real `postToPid` delivery rate for mouse and scroll events across Electron, AppKit and
   Metal apps (`:1751`, `:2246`); `scroll` sets no explicit `ev.location` at `:2245`.
4. Whether the empirical waits at `:497` (90 ms) and `:1650`/`:1654` (120 ms/60 ms) can be
   replaced by event-driven readiness.
5. `CGWindowListCopyWindowInfo` cost with `include_offscreen=true` (`:355-360`), called from
   both `resolveTargetWindow` and the Go pre-check.
6. Whether `kCGWindowName` is already empty without Screen Recording permission (`:396`),
   which decides whether `ui_list_windows` leaks titles.
7. `opInspectMenubar`'s `concurrentPerform` upper bound (`:1076-1087`) and whether
   `foundBarsBox.withLock { $0.append }` at `:1085` makes `e1..eN` numbering non-deterministic
   across identical calls.
8. `is_on_screen` accuracy for attached/child windows: `ui_list_windows` reported
   `is_on_screen: false` for a WeChat mini-program window (`com.tencent.flue.WeApp`) whose
   bounds matched the visibly rendered window at the same moment. This affects the
   `Frontmost && IsOnScreen` fallback at `tools_cua.go:437-444` and the mobile `findMacWindow`
   path.

## Observed in production use

These came from a long unattended mini-program crawl driven through `ui_act`/`ui_screenshot`,
and each maps to an item above.

- Synthesized input is dropped silently when the target window is covered: the call returned
  `{"action":"click","background":false,"method":"cg_hid","focus_restored":true}` while three
  consecutive screenshots were byte-identical. Items 13 and 18 cover the reporting gap; the
  driver had to raise the window before every estate.
- `ui_act` with `background: true` reached no mini-program events because the window belongs to
  the parent WeChat pid while rendering happens in a `WeChatAppEx` child pid, which is item 3's
  `postToPid` reachability question.
- `unsupported action key` for `action: "key"` listed no valid actions (item 29).
- `drag` rejected the intuitive `x/y/dx/dy` shape in favor of `from_x/from_y/to_x/to_y`, and the
  error did not say so (item 29).
- Stale handles surfaced as `could not access window 76375 for close_window` and
  `could not access window 76394 for move_window` after the app rebuilt the window. Window ids
  need the same generation discipline as refs (item 7).
- `could not access Accessibility tree for 微信 (window_id=67734)` and
  `screencapture failed (exit 1): could not create image from window` show the Web-Area unlock
  and the SCK fallback both failing without a shared, actionable error shape (items 13, 22, 24).

## Suggested order of work

Start with the items that remove a silent failure and touch no architecture: 2, 4, 5, 6, 12,
13, 14, 16, 27. Then item 1 (deadlines plus the AX messaging timeout), which converts the worst
availability failure into a bounded error. Then 8 and 9 for latency, and 3 plus 18/19 for the
security boundary. Items 15, 24 and 28 need a design pass or measurement first.
