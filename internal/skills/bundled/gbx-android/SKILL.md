---
name: gbx-android
description: Automate, inspect, and test Android devices, emulators, and local APKs by combining Google's official Android CLI (layout, input, computer-vision screen --annotate, apksim/droidsim), adb, and GBX mobile_* MCP tools for <5ms stateful gestures, fast lossless capture, visual wait, and zero-APK CJK typing.
---

# GBX Android Automation & Testing

Pick the best tool for the task rather than forcing one rigid interface. Prefer official **Android CLI** (`android`) for semantic UI selectors, visual CV box annotation, and fast emulator-free APK testing (`apksim`), and use **GBX `mobile_*` MCP tools** when you need low-latency continuous touch, fast raw/gzip frames, frame-diff visual waiting, or zero-APK Unicode/CJK typing.

## 1. Environment Check (Once per Session)

```bash
command -v android && android --version
command -v adb && adb devices -l
```

- If `android` CLI is installed, you have access to `android layout`, `android input`, `android screen capture --annotate`, `android run`, `android preview`, `android device`, and experimental `android apksim`.
- Always target an explicit serial when multiple devices exist (`--device=<serial>` for `android`, `-s <serial>` for `adb`, `device_id` for `mobile_*`).

## 2. Tool Routing Decision Tree

### A. Visual Element Detection on Sparse Trees (WebViews, Flutter, Unity, Canvas, Mini-games)
1. **If `android` CLI is installed (preferred)**:
   Use Google's built-in computer-vision box detector (edge detection + FH/Greedy segmentation, works with zero Accessibility nodes):
   ```bash
   android screen capture --device=<serial> --annotate --output=/tmp/android-ui.png
   # Inspect /tmp/android-ui.png to pick label #N, then resolve exact center coordinates:
   android screen resolve --screenshot=/tmp/android-ui.png --string="input tap #N"
   ```
   Tune `--min-round` (0..1, e.g. `0.7` for circular icons/targets), `--min-area`, `--min-rect`, or `--threshold` when elements are too dense or too coarse.
2. **If `android` CLI is not installed**:
   - Capture a clean lossless full-resolution PNG via GBX: `mobile_screenshot(save_temp=true, grid=true)` (writes `~/.gbx/cache/mobile-frames/<device>-latest.png` and returns `saved_path`), or `adb -s <serial> exec-out screencap -p > /tmp/android-ui.png`.
   - Run this skill's zero-dependency fallback detector:
     ```bash
     python3 scripts/detect_ui_boxes.py <saved_path> --annotate /tmp/android-boxes.png
     ```
     Use `--min-round 0.7` to isolate circular targets.
   - For known RGB colors (badges, dots, sliders, markers), use GBX's built-in pure-Go `mobile_screenshot(find_colors=[{"name":"target","hex":"#FF3B30","tolerance":28}])` directly.

### B. Standard Native UI Inspection & Semantic Actions
- **With `android` CLI**:
  - Layout tree JSON (waits for UI idle): `android layout --device=<serial> --flat` (add `--no-idle` for animated screens, `--full` for non-interactive nodes).
  - Selector-based actions (supports `text=`, `id=`, `class=`, `desc=`, regex `/.../i`, `clickable=true`, `--match=single|first`, `--idle-interval=0`):
    ```bash
    android input --device=<serial> tap 'text=Submit'
    android input --device=<serial> text 'hello' 'id=search_input' --submit
    android input --device=<serial> scroll 'id=recycler_view' --dir=down --until='text=Settings'
    android input --device=<serial> swipe 'id=card' --dir=left
    android input --device=<serial> key back
    ```
- **Without `android` CLI (or inside MCP-only workflows)**:
  - Use `mobile_inspect` (reports `current_app` + short `e1..eN` refs) and `mobile_act(action="tap", ref="e1")`.

### C. Precision Gestures, Visual Waiting & Zero-APK CJK/Emoji Input (Use GBX `mobile_*`)
`android input` only acts on accessibility selectors and has no stateful pointer control. Switch to GBX **`mobile_act` / `mobile_screenshot`** whenever you need:
- **Stateful hold & fine adjustments** (`<5ms` via persistent `GbxTouchAgent`, preserved `downTime`):
  `mobile_act(action="touch_down", coord_space="image", x=..., y=...)` → `mobile_act(action="touch_move", dx=..., dy=..., screenshot_after=true)` → `mobile_act(action="touch_up")`.
- **Smooth ~100Hz curves / zero-fling sliders**: `mobile_act(action="touch_path", points=[...], hold_start_ms=40, hold_end_ms=150)`.
- **Two-finger zoom**: `mobile_act(action="pinch", scale=1.6)`.
- **Universal Android 7–16 CJK / Emoji / multiline typing without ADBKeyboard**: `mobile_act(action="type", text="...", clear=true)` (uses `KEY_COMBO` + `IClipboard` `PASTE_B64`).
- **Wait for animations / transitions on any app or canvas**: `mobile_act(action="wait", wait_for="stable"|"change", region={...}, screenshot_after=true)` (reuses the settled frame with zero extra capture).
- **Fast lossless capture**: USB uses raw `screencap` (`adb+raw`); Wi-Fi uses `screencap | gzip -1` (`adb+raw-gzip`).

### D. Fast Emulator-Free Local APK Testing with `android apksim` (DroidSim)
Available on **Apple Silicon macOS** and **Linux x86_64** (Android CLI 1.1+, ~0.5 GB RAM, ~1s warm start, AOSP Android 17 framework on host ART):
```bash
# Quick window launch or headless CI smoke check (exit code 124 = still running = launch passed):
ANDROID_CLI_APKSIM=1 android --no-metrics apksim -- app-debug.apk
ANDROID_CLI_APKSIM=1 android --no-metrics apksim -- app-debug.apk --headless --timeout 15 --instance a1

# Expose as an ADB device for instrumented tests / journeys:
ADB_MDNS=0 ADB_MDNS_OPENSCREEN=0 ANDROID_CLI_APKSIM=1 \
  android --no-metrics apksim -- adbd --port 5585 --headless --instance dev1 &
adb connect 127.0.0.1:5585
adb -s 127.0.0.1:5585 install -r app-debug.apk
```
**Important `apksim` boundaries & gotchas**:
- **Single app per process, no Google Play Services (GMS)**, no camera, no runtime permission dialogs, no `svc wifi/data` toggles, no `libvulkan`. Use a real phone or full AVD emulator for GMS, deep links, background lifecycle, cross-app flows, or final release smoke checks.
- `droidsim adbd` only implements a minimal shell subset (`pm`, `am`, `settings`, `getprop`, `wm`, `input`, `ls`, `echo`); `sh -c` returns exit 127. Keep multi-step logic on the host, always pass `--instance` for `am instrument`, check `getprop ro.droidsim` (`1`), and stop by killing the full PID tree (`android` → `apksim` → `apksim_engine`).

### E. Debug WebView Handoff to Chrome CDP
When inspecting a debuggable Android WebView (`com.example.app`), forward its DevTools Unix socket and use the **`gbx-chrome`** skill for exact DOM/JS control:
```bash
adb -s <serial> shell grep -a webview_devtools_remote /proc/net/unix
adb -s <serial> forward tcp:9222 localabstract:webview_devtools_remote_<pid>
```
