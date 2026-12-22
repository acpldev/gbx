---
name: gbx-android
description: Use when automating, inspecting, or testing Android devices, emulators, apksim instances, or local APKs using GBX's unified Android CLI-first mobile_* MCP backend (layout, semantic selectors, CV detect_visual, <5ms GbxTouchAgent gestures, CJK paste) and Android CLI dev workflows. Do NOT trigger for iOS Simulators/iPhones (use gbx-ios), desktop macOS/Windows apps (use gbx-macos or gbx-windows), debuggable WebView DOM/Network debugging (hand off to gbx-chrome), or general local repo coding outside Android dev workflows (use gbx-local-coding).
---

# GBX Android Automation & Testing (Unified Android CLI-First)

Drive Android devices, AVDs, and `apksim` instances through **GBX's unified `mobile_*` MCP tools** (auto-accelerated by Google's official Android CLI `android` when installed, paired with `<5ms` `GbxTouchAgent` gestures and zero-APK CJK/Emoji paste), using the shell `android` CLI only for developer lifecycle tasks.

## Core Principles & Applicability

- **Single rule to prevent conflicts:** Perform **all live screen inspection, screenshots, and UI interactions through GBX `mobile_*`** (one aligned `adb` SDK, shared coordinate/ref space, active-touch conflict guards). Invoke the shell `android` CLI directly only for developer lifecycle workflows (`build`, `run`, `install`, `preview`, `apksim`, `analyze`, `profiler`, `docs`).
- **Prefer semantic refs & selectors over raw coordinates:** Use `mobile_inspect` (`e1..eN`) or Android CLI `selector` (`text=Submit`, `id=search_input`) first. On sparse canvases (WebViews, Flutter, Unity, games), call `mobile_screenshot(detect_visual=true)` to register clickable visual refs (`v1..vN`) that coexist with `e1..eN`.
- **Precision touch & visual waiting:** Use stateful `touch_down` → `touch_move(dx/dy)` → `touch_up` (`<5ms`, preserved `downTime`), `~100Hz` `touch_path`, two-finger `pinch`, and `wait(wait_for="stable"|"change")` instead of blind sleeps.
- **Batch reads and actions:** Combine inspection + screenshots in `read_batch` and multi-step device actions in `run_batch`.

## Workflow

1. **Discover devices & capabilities:** Call `mobile_list_devices(platform="android")`. Check `capabilities.android_cli_path` (enables Android CLI layout, selectors, and CV `detect_visual`) and `kind: "apksim"`.
2. **Inspect UI tree or visual elements:**
   - Standard screens: `mobile_inspect(platform="android", device_id=...)` (routes `android layout --flat` with `--no-idle` fallback → `uiautomator`, returns `current_app` and `e1..eN`).
   - Sparse/game/canvas screens: `mobile_screenshot(platform="android", detect_visual=true)` (registers `v1..vN` via Android CLI CV or pure-Go detector; optionally pass `min_round=0.7`, `find_colors`, `grid=true`, or `save_temp=true` + `python3 scripts/detect_ui_boxes.py`).
3. **Act via ref, selector, or precision gesture:**
   - By ref: `mobile_act(action="tap", ref="e1")` or `mobile_act(action="tap", ref="v3")`.
   - By Android CLI selector: `mobile_act(action="tap", selector="text=Submit")`, `mobile_act(action="type", selector="id=search_input", text="你好", press_enter=true)` (CJK/Emoji focuses via selector then pastes via `GbxTouchAgent` `PASTE_B64`), or `mobile_act(action="swipe", direction="down", until_selector="text=Settings")`.
   - Fine gestures & wait: `touch_down` → `touch_move(dx/dy, screenshot_after=true)` → `touch_up`; `touch_path(points=[...], hold_start_ms=40, hold_end_ms=150)`; `wait(wait_for="stable"|"change", screenshot_after=true)`.
4. **Developer lifecycle workflows (shell `android` CLI):**
   ```bash
   android build
   android run --device=<serial> --apks=app/build/outputs/apk/debug/app-debug.apk
   android preview list && android preview render --fqn com.example.MyScreenPreview
   # Headless apksim over ADB for GBX mobile_*:
   ADB_MDNS=0 ADB_MDNS_OPENSCREEN=0 ANDROID_CLI_APKSIM=1 \
     android --no-metrics apksim -- adbd --port 5585 --headless --instance dev1 &
   adb connect 127.0.0.1:5585
   ```

## Tool Usage Guide

| Tool | When | Key params / Notes |
| :--- | :--- | :--- |
| `mobile_list_devices` | Always first on Android | `platform="android"`, `include_offline`. Shows `android_cli_path`, `android_touch_agent`, `apksim` devices. |
| `mobile_inspect` | Read Accessibility tree & `current_app` | `device_id`, `platform="android"`, `query`, `interactive_only`, `max_nodes` (default 150, max 400). |
| `mobile_screenshot` | Visual inspect, CV `v1..vN`, color blobs, grid | `annotate=true`, `detect_visual=true`, `min_round`, `find_colors`, `grid=true`, `save_temp=true`, `region`, `format` (`png`\|`jpeg`). |
| `mobile_act` | Tap, type, swipe, touch gestures, app lifecycle, visual wait | `action`, `ref` (`e1`\|`v1`), `selector`, `until_selector`, `coord_space` (`device`\|`image`\|`percent`), `dx`/`dy`, `points`, `wait_for` (`stable`\|`change`), `inspect_after`, `screenshot_after`. |
| Shell `android` CLI | Build, run, Compose `@Preview`, `apksim` | Never use shell `android input` / `adb shell input` for live UI control while driving via `mobile_*`. |

## Scope Boundaries & Gotchas

- **Release held pointers first:** Always finish `touch_up` or `touch_cancel` before calling selector-based `mobile_act` or shell `android input`.
- **`apksim` (`droidsim`) boundaries:** Single app per process; no GMS, camera, runtime permission dialogs, `svc wifi/data`, or `libvulkan`. Use a real phone or full AVD for GMS, cross-app flows, deep links, or release smoke tests. Stop `apksim` by killing the full PID tree (`android` → `apksim` → `apksim_engine`).
- **Debug WebView handoff:** For debuggable Android WebView DOM/Console/Network inspection, forward `webview_devtools_remote_<pid>` to `127.0.0.1:9222` and switch to **`gbx-chrome`**.
- **OEM input security:** Some OEM physical phones require enabling "USB debugging (Security settings)" for `INJECT_EVENTS`; `mobile_act` reports the exact setting hint if blocked.

## Examples

### Example 1: Discover + Inspect + Visual Fallback (`read_batch`)

```json
{
  "steps": [
    {"tool": "mobile_list_devices", "args_json": "{\"platform\":\"android\"}"},
    {"tool": "mobile_inspect", "args_json": "{\"platform\":\"android\",\"interactive_only\":true}"},
    {"tool": "mobile_screenshot", "args_json": "{\"platform\":\"android\",\"detect_visual\":true,\"format\":\"jpeg\"}"}
  ]
}
```

### Example 2: Scroll Until Target + Tap + Wait Until Settled (`run_batch`)

```json
{
  "steps": [
    {"tool": "mobile_act", "args_json": "{\"platform\":\"android\",\"action\":\"swipe\",\"direction\":\"down\",\"until_selector\":\"text=Settings\"}"},
    {"tool": "mobile_act", "args_json": "{\"platform\":\"android\",\"action\":\"tap\",\"selector\":\"text=Settings\"}"},
    {"tool": "mobile_act", "args_json": "{\"platform\":\"android\",\"action\":\"wait\",\"wait_for\":\"stable\",\"screenshot_after\":true}"}
  ]
}
```
