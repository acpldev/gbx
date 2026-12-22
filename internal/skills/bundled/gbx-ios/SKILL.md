---
name: gbx-ios
description: Use when automating, inspecting, or testing iOS Simulators or connected physical iPhones/iPads by combining Xcode native CLIs (xcrun simctl, xcrun devicectl) with GBX mobile_* MCP tools (WDA/idb/DeviceHub Accessibility, CJK paste, pure-Go detect_visual, visual frame-diff wait). Do NOT trigger for Android devices/emulators (use gbx-android), non-iOS macOS/Windows desktop apps (use gbx-macos or gbx-windows), browser CDP automation (use gbx-chrome), or general local Git coding workflows (use gbx-local-coding).
---

# GBX iOS Simulator & Device Automation

Combine headless **Xcode native CLIs** (`xcrun simctl`, `xcrun devicectl`) for lifecycle, deep links, permissions, and logs with **GBX `mobile_*` MCP tools** for UI tree inspection, background screenshots, CJK typing, pure-Go visual box detection, and frame-diff waiting.

## Core Principles & Applicability

- **Headless CLI for lifecycle, `mobile_*` for live UI:** Use `xcrun simctl` / `xcrun devicectl` for app install, launch, terminate, deep links, privacy grants, location spoofing, and log streaming without touching UI focus. Use `mobile_*` for Accessibility inspection (`e1..eN`), screenshots, visual detection (`v1..vN`), CJK/Emoji input, and visual settle waits.
- **Automatic backend routing:** `mobile_inspect` and `mobile_act` automatically route across `WebDriverAgent (WDA)` → `idb` → macOS Xcode `Simulator` / `DeviceHub` (`iOSContentGroup` Accessibility) / `iPhone Mirroring`.
- **Sparse canvas detection without external CV deps:** On Metal, Unity, SwiftUI graphics, or games where Accessibility trees are empty, call `mobile_screenshot(platform="ios", detect_visual=true)` to register clickable `v1..vN` refs automatically.
- **Batch reads and actions:** Combine device discovery + inspection + screenshots in `read_batch`, and multi-step `mobile_act` sequences in `run_batch`.

## Workflow

1. **Discover devices & capabilities:** Call `mobile_list_devices(platform="ios")` to list booted Simulators, physical devices, `idb`, `WDAURL`, `Simulator`/`DeviceHub`, and `iPhone Mirroring` status.
2. **Handle lifecycle/setup via Xcode CLIs (headless):**
   ```bash
   # Simulator lifecycle, deep link, permissions, logs
   xcrun simctl install <udid> /path/to/MyApp.app
   xcrun simctl launch <udid> com.example.myapp
   xcrun simctl openurl <udid> "myapp://settings/profile"
   xcrun simctl privacy <udid> grant photos com.example.myapp
   xcrun simctl spawn <udid> log stream --predicate 'subsystem == "com.example.myapp"' --style compact

   # Physical iOS 17+ devices
   xcrun devicectl list devices
   xcrun devicectl device install app --device <udid> /path/to/MyApp.app
   xcrun devicectl device process launch --device <udid> com.example.myapp
   ```
3. **Inspect UI or visual elements:**
   - Accessibility tree: `mobile_inspect(platform="ios", device_id=<udid>)` (`e1..eN`).
   - Sparse/Canvas UI: `mobile_screenshot(platform="ios", device_id=<udid>, detect_visual=true)` (`v1..vN`; optional `min_round=0.7`, `find_colors`, `grid=true`, or `save_temp=true` + `python3 scripts/detect_ui_boxes.py`).
4. **Act and wait for UI settle:**
   - Call `mobile_act(platform="ios", device_id=<udid>, action="tap"|"type"|"swipe"|"key"|"open_url"|"launch_app"|"terminate_app"|"wait", ...)`.
   - Use `wait(wait_for="stable"|"change", screenshot_after=true)` to wait for animations/transitions cleanly.

## Tool Usage Guide

| Tool | When | Key params / Notes |
| :--- | :--- | :--- |
| `mobile_list_devices` | Always first on iOS | `platform="ios"`, `include_offline`, `wda_url`. Reports `simctl`/`devicectl`/`idb`/`wda_url`/`iphone_mirroring_active`. |
| `mobile_inspect` | Read iOS UI hierarchy (`e1..eN`) | `device_id`, `platform="ios"`, `query`, `interactive_only`, `max_nodes`, `wda_url`. |
| `mobile_screenshot` | Background capture, CV `v1..vN`, color blobs, grid | `annotate=true`, `detect_visual=true`, `min_round`, `find_colors`, `grid=true`, `save_temp=true`, `region`, `format`. |
| `mobile_act` | Tap, swipe, CJK type (`simctl pbcopy`), key, visual wait | `action`, `ref` (`e1`\|`v1`), `coord_space` (`device`\|`image`\|`percent`), `text`, `wait_for` (`stable`\|`change`), `inspect_after`, `screenshot_after`. |
| `xcrun simctl` / `devicectl` | Install, deep links, privacy grants, appearance, logs | Zero focus stealing; preferred over tapping system permission alerts. |

## Scope Boundaries & Gotchas

- **`--background-only` hygiene:** When `gbx mcp-server` runs with `--background-only` (`GBX_CUA_BACKGROUND_ONLY=1`), macOS Simulator/DeviceHub host-window foreground fallbacks are blocked. Keep `idb` or a local `WebDriverAgent` (`GBX_WDA_URL=http://127.0.0.1:8100`) running for pure background touch on iOS.
- **`wda_url` restriction:** `wda_url` is restricted to loopback or the configured `GBX_WDA_URL` origin with cross-host redirects disabled.
- **App Sandbox Xcode builds:** Inside sandboxed MCP hosts (e.g., macOS App Sandbox), always pass `-derivedDataPath "${TMPDIR:-/tmp}/xcode-dd"` so builds avoid protected `~/Library/Developer/Xcode/DerivedData`.
- **Sensitive prompts:** Never automate Apple ID passwords, device passcodes, Face ID/Touch ID, or Apple Pay confirmations; pause and let the user complete them directly.

## Examples

### Example 1: Inspect Booted Simulator + Detect Visual Targets (`read_batch`)

```json
{
  "steps": [
    {"tool": "mobile_list_devices", "args_json": "{\"platform\":\"ios\"}"},
    {"tool": "mobile_inspect", "args_json": "{\"platform\":\"ios\",\"interactive_only\":true}"},
    {"tool": "mobile_screenshot", "args_json": "{\"platform\":\"ios\",\"detect_visual\":true,\"format\":\"jpeg\"}"}
  ]
}
```

### Example 2: Type CJK Text + Tap Submit + Wait for Transition (`run_batch`)

```json
{
  "steps": [
    {"tool": "mobile_act", "args_json": "{\"platform\":\"ios\",\"action\":\"type\",\"ref\":\"e2\",\"text\":\"测试消息\",\"clear\":true}"},
    {"tool": "mobile_act", "args_json": "{\"platform\":\"ios\",\"action\":\"tap\",\"ref\":\"e5\"}"},
    {"tool": "mobile_act", "args_json": "{\"platform\":\"ios\",\"action\":\"wait\",\"wait_for\":\"stable\",\"screenshot_after\":true}"}
  ]
}
```
