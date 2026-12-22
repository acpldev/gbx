---
name: gbx-macos
description: Automate macOS desktop applications and system workflows in the background without stealing user focus, combining GBX background-first Accessibility Computer Use (ui_*) with native macOS CLIs (open -g, shortcuts, osascript/JXA, defaults, screencapture).
---

# GBX macOS Background-First Desktop Automation

Automate macOS apps **without interrupting the person using the Mac**. Default to background Accessibility actions and native macOS CLIs before ever touching foreground focus or the physical cursor.

## 1. Tool Routing Decision Tree

### A. App UI Inspection & Background Interaction (Use GBX `ui_*` MCP Tools)
1. **Discover windows & apps**: Call `ui_list_windows()` first to get exact `app` names and `window_id` values.
2. **Inspect Accessibility tree**:
   - Main app window: `ui_inspect(app="<AppName>", window_id=<id>)` (automatically unlocks Chromium/Electron `AXManualAccessibility`, redacts `AXSecureTextField`, and returns short refs `e1..eN`).
   - Menu bar extras / Dock icons: `ui_inspect(scope="menubar")` or `ui_inspect(scope="dock")`.
   - Browser / Electron webpage views: pass `web_only=true` (or `role_root="AXWebArea"`) and `max_text_length=1000` / `max_nodes=500..1000` on `ui_inspect` to jump directly into the largest visible `AXWebArea`, skip browser chrome, and get `web_url` / `web_title` alongside clickable `sN:eM` handles. For full page text/markdown/HTML or listing tabs without Accessibility limits, call `browser_read_page` (uses macOS AppleScript in the background and automatically redacts password inputs).
3. **Act in the background (default)**:
   - `ui_act` defaults to `background: true, activate: false`:
     - `click` / `press` resolve `AXPress` / `AXConfirm` / `AXPick` directly without moving the mouse.
     - `type` writes via `AXValue` → `AXSelectedText` → PID Unicode keystrokes without touching `NSPasteboard.general` (global clipboard).
     - `hotkey` triggers matching `AXMenuBar` items directly before falling back to PID-targeted `CGEvent`.
     - `scroll` delivers PID-targeted scroll events at the target point without moving the physical cursor.
     - `open_app` and `unminimize_window` stay in the background by default.
4. **Visual verification**: Call `ui_screenshot(app="<AppName>", window_id=<id>, annotate=true)` — uses silent `ScreenCaptureKit` / `screencapture -x -o -l` without bringing the window forward.

### B. Foreground Fallback Etiquette (Only When Background AX Cannot Do It)
- Only use `activate: true`, `background: false`, or physical `drag` when an app genuinely requires key-window focus (e.g., custom OpenGL/Metal canvas drag).
- Keep `restore_focus: true` (the default) so GBX automatically switches focus back to the user's original app right after the action.
- If the server is configured with `--background-only` (`GBX_CUA_BACKGROUND_ONLY=1`), foreground actions, `drag`, and global clipboard `paste` are strictly blocked — stick to background AX or native CLIs below.

### C. Native macOS CLIs for System & Scriptable Tasks
Prefer lightweight native CLIs when no GUI interaction is needed:
```bash
# Launch an app or URL in the background without stealing focus
open -g -a "Preview" /path/to/file.pdf
open -g "https://example.com"

# Run Apple Shortcuts
shortcuts list
shortcuts run "My Shortcut"

# AppleScript / JXA for scriptable apps (Finder, Mail, Calendar, Notes, Safari, Music)
osascript -e 'tell application "Finder" to get POSIX path of (selection as alias)'
osascript -l JavaScript -e 'Application("Safari").windows[0].currentTab.url()'

# Read app defaults, Spotlight search, or inspect running services
defaults read com.apple.dock autohide
mdfind "kMDItemDisplayName == '*report*.pdf'"
```

## 2. Guardrails
- Never automate `SecurityAgent`, `LocalAuthentication`, `Keychain Access`, Touch ID / sudo dialogs, or password fields.
- Avoid overwriting the user's clipboard (`pbcopy` / `type(method="paste")`) unless the user explicitly asks to copy something.
- For Chrome / Electron web pages with DevTools enabled, prefer the **`gbx-chrome`** skill (CDP / Playwright) over GUI clicks.
