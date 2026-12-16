---
name: gbx-ios
description: Automate, inspect, and test iOS Simulators and physical iPhones/iPads by combining Xcode native CLIs (xcrun simctl, xcrun devicectl), optional idb / WebDriverAgent (WDA), GBX mobile_* MCP tools, and zero-dependency visual box detection.
---

# GBX iOS Simulator & Device Automation

Combine Xcode's native CLIs for lifecycle, permissions, and diagnostics with **GBX `mobile_*` MCP tools** for UI inspection, screenshots, CJK typing, and visual frame-diff waiting.

## 1. Environment & Device Discovery

```bash
xcrun simctl list devices booted
xcrun devicectl list devices 2>/dev/null || true
command -v idb && idb list-targets || true
```

Or call GBX `mobile_list_devices(platform="ios")` to inspect connected simulators, physical devices, `idb`, and `WDAURL` capabilities in one call.

## 2. Tool Routing Decision Tree

### A. Simulator Lifecycle, Deep Links, Permissions & Diagnostics (`xcrun simctl`)
Always use `xcrun simctl` directly for headless, zero-focus-stealing simulator operations:
```bash
# Install, launch, terminate, open deep link
xcrun simctl install <udid> /path/to/MyApp.app
xcrun simctl launch <udid> com.example.myapp
xcrun simctl terminate <udid> com.example.myapp
xcrun simctl openurl <udid> "myapp://settings/profile"

# Grant/reset privacy permissions without tapping alerts
xcrun simctl privacy <udid> grant photos com.example.myapp
xcrun simctl privacy <udid> grant location com.example.myapp

# Simulate location, clean status bar, capture screenshot or video
xcrun simctl location <udid> set 35.6812,139.7671
xcrun simctl io <udid> screenshot /tmp/ios-sim.png
xcrun simctl ui <udid> appearance dark

# Stream app logs without opening Console.app
xcrun simctl spawn <udid> log stream --predicate 'subsystem == "com.example.myapp"' --style compact
```

### B. Physical iOS Devices (iOS 17+ / Xcode 15+ via `xcrun devicectl`)
```bash
xcrun devicectl list devices
xcrun devicectl device install app --device <udid> /path/to/MyApp.app
xcrun devicectl device process launch --device <udid> com.example.myapp
xcrun devicectl device info apps --device <udid>
xcrun devicectl device capture screenshot --device <udid> --output /tmp/ios-device.png
```

### C. UI Inspection, Actions, CJK Input & Visual Waiting (GBX `mobile_*`)
- **Inspect hierarchy**: `mobile_inspect(platform="ios", device_id=<udid>)` automatically routes across `WDA /source` → `idb` → Xcode `Simulator`/`DeviceHub` Accessibility tree (`iOSContentGroup`) and issues short refs (`e1..eN`).
- **Act by ref or coordinate**: `mobile_act(platform="ios", device_id=<udid>, action="tap"|"type"|"swipe"|"key"|"open_url"|"launch_app"|"terminate_app", ...)`.
  - For Simulators, GBX `type` supports full UTF-8 / CJK / Emoji via `simctl pbcopy`.
  - For animations or screen transitions, use `mobile_act(action="wait", wait_for="stable"|"change", screenshot_after=true)`.
- **Background-only hygiene**: If `gbx mcp-server` runs with `--background-only` (or `GBX_CUA_BACKGROUND_ONLY=1`), macOS Simulator/DeviceHub host-window foreground fallbacks are blocked. Keep `idb` or a local `WebDriverAgent` (`GBX_WDA_URL=http://127.0.0.1:8100`) running for pure background touch on iOS.

### D. Sparse Canvas / Metal / Unity / SwiftUI Graphics Detection
When `mobile_inspect` returns few or no actionable nodes:
1. Call **`mobile_screenshot(platform="ios", device_id=<udid>, detect_visual=true)`** (optional `min_round=0.7` for circular icons/targets): GBX runs its built-in pure-Go visual box detector and registers clickable visual refs **`v1, v2, ...`** (coexisting with `e1..eN`), so you can immediately call **`mobile_act(platform="ios", action="tap", ref="v1")`**!
2. For known RGB colors (badges, dots, sliders), use `mobile_screenshot(find_colors=[{"name":"target","hex":"#FF3B30"}])`.
3. For custom local CV pipelines, capture an unannotated full-res lossless PNG via `mobile_screenshot(save_temp=true, grid=true)` and optionally run `python3 scripts/detect_ui_boxes.py <saved_path> --annotate /tmp/ios-boxes.png`.

## 3. Guardrails
- Never enter Apple ID passwords, passcodes, or payment confirmations automatically; pause and ask the user.
- For Xcode builds inside sandboxed hosts (e.g. macOS App Sandbox), pass `-derivedDataPath "${TMPDIR:-/tmp}/xcode-dd"` so builds avoid protected `~/Library/Developer/Xcode/DerivedData`.
