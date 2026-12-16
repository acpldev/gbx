---
name: gbx-android
description: Automate, inspect, and test Android devices, emulators, and local APKs using GBX's unified Android CLI-first mobile_* MCP backend (auto-accelerated by Google Android CLI layout, input selectors, and CV screen --annotate, paired with <5ms GbxTouchAgent gestures, fast lossless capture, visual wait, and zero-APK CJK paste) plus Android CLI dev workflows (build, run, preview, apksim).
---

# GBX Android Automation & Testing (Unified Android CLI-First)

GBX's `mobile_*` MCP tools **automatically integrate Google's official Android CLI (`android`) inside one unified backend** (aligning `adb` to Android CLI's SDK to prevent `adb server` version restarts, preserving one shared coordinate/ref space, and guarding against concurrent `UiAutomation` or active-touch conflicts).

**Single rule to prevent conflicts**: perform **all live screen inspection, screenshots, and UI interactions through GBX `mobile_*`**, and call the `android` shell CLI directly only for **developer lifecycle workflows** (`build`, `run`, `install`, `preview`, `apksim`, `analyze`, `profiler`, `docs`).

## 1. Live Device Control (Use Unified GBX `mobile_*` Tools)

1. **Discover devices & capabilities**:
   Call `mobile_list_devices(platform="android")`.
   - Check `capabilities.android_cli_path`: when present, `mobile_inspect`, `mobile_screenshot(detect_visual=true)`, and `mobile_act(selector=...)` automatically use Google's Android CLI under the hood.
   - `apksim` (`droidsim`) instances are detected automatically (`kind: "apksim"`, `backend: "adb+apksim"`).

2. **Inspect UI & interact by Accessibility ref or Android CLI selector**:
   - `mobile_inspect(platform="android")` uses `android layout --flat` (with UI idle wait and automatic `--no-idle` fallback) when Android CLI is installed, otherwise falls back cleanly to `uiautomator`. Returns `current_app` and short refs `e1..eN`.
   - Tap/type by ref: `mobile_act(action="tap", ref="e1")`, `mobile_act(action="type", ref="e2", text="你好", clear=true)`.
   - Or act directly by **Android CLI semantic selector** (when `android_cli_path` is present):
     - `mobile_act(action="tap", selector="text=Submit")`
     - `mobile_act(action="type", selector="id=search_input", text="query", press_enter=true)` (CJK/Emoji automatically focuses via selector then pastes via `GbxTouchAgent` `PASTE_B64`)
     - `mobile_act(action="swipe", direction="down", until_selector="text=Settings")` (delegates to `android input scroll --until=...`)

3. **Visual Element Detection on Sparse Trees (WebViews, Flutter, Unity, Canvas, Mini-games)**:
   - Call **`mobile_screenshot(detect_visual=true)`** (optional `min_round=0.7` for circular icons/targets):
     - On Android with Android CLI installed, runs Google's official `android screen capture --annotate` + `resolve` CV engine (`backend: "android-cli+cv"`).
     - Without Android CLI (or on cropped `region` / `apksim`), runs GBX's built-in pure-Go edge/shape detector automatically.
     - Both register clickable visual refs **`v1, v2, ...`** (coexisting with `e1..eN`) so you can immediately call **`mobile_act(action="tap", ref="v3")`** without manual coordinate math!
   - For known RGB colors (badges, dots, sliders), use `mobile_screenshot(find_colors=[{"name":"target","hex":"#FF3B30"}])`.
   - For custom local CV scripts, use `mobile_screenshot(save_temp=true)` (`saved_path` = clean full-res lossless PNG) and optionally run `python3 scripts/detect_ui_boxes.py <saved_path> --annotate /tmp/boxes.png`.

4. **Precision Gestures, Visual Waiting & Fast Capture**:
   - **Stateful hold & fine adjustments** (`<5ms` via persistent `GbxTouchAgent`, preserved `downTime`):
     `mobile_act(action="touch_down", coord_space="image", x=..., y=...)` → `mobile_act(action="touch_move", dx=..., dy=..., screenshot_after=true)` → `mobile_act(action="touch_up")`.
   - **Smooth ~100Hz curves / zero-fling sliders**: `mobile_act(action="touch_path", points=[...], hold_start_ms=40, hold_end_ms=150)`.
   - **Two-finger zoom**: `mobile_act(action="pinch", scale=1.6)`.
   - **Wait for animations / transitions**: `mobile_act(action="wait", wait_for="stable"|"change", region={...}, screenshot_after=true)`.
   - **Guardrail**: finish `touch_up` / `touch_cancel` before calling selector-based `mobile_act` or shell `android input`.

## 2. Developer Lifecycle Workflows (Use Shell `android` CLI Directly)

```bash
# Build, delta-install, launch, or render Jetpack Compose @Preview without Android Studio
android build
android run --device=<serial> --apks=app/build/outputs/apk/debug/app-debug.apk
android preview list
android preview render --fqn com.example.MyScreenPreview

# Fast emulator-free APK launch / CI tests on Apple Silicon macOS & Linux x86_64 (~0.5 GB RAM, ~1s warm start)
ANDROID_CLI_APKSIM=1 android --no-metrics apksim -- app-debug.apk --headless --timeout 15 --instance a1

# Expose apksim over ADB so GBX mobile_* can inspect, screenshot, and act on it directly:
ADB_MDNS=0 ADB_MDNS_OPENSCREEN=0 ANDROID_CLI_APKSIM=1 \
  android --no-metrics apksim -- adbd --port 5585 --headless --instance dev1 &
adb connect 127.0.0.1:5585
```

**`apksim` (`droidsim`) boundaries**:
- Single app per process, no Google Play Services (GMS), no camera, no runtime permission dialogs, no `svc wifi/data`, no `libvulkan`. Use a real phone or full AVD for GMS, cross-app flows, deep links, or final release smoke checks.
- Always pass `--instance` for `am instrument`, avoid `sh -c` on `droidsim adbd` (GBX handles this automatically), and stop by killing the full PID tree (`android` → `apksim` → `apksim_engine`).

## 3. Debug WebView Handoff to Chrome CDP
When inspecting a debuggable Android WebView, forward its DevTools socket and switch to the **`gbx-chrome`** skill for exact DOM/JS/Network control:
```bash
adb -s <serial> shell grep -a webview_devtools_remote /proc/net/unix
adb -s <serial> forward tcp:9222 localabstract:webview_devtools_remote_<pid>
```
