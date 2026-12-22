---
name: gbx-windows
description: Automate Windows desktop applications, windows, and system workflows in the background using GBX's native Windows UI Automation Computer Use backend (ui_list_windows, ui_inspect, ui_screenshot, ui_act) alongside native PowerShell and winget CLIs.
---

# GBX Windows Background-First Desktop Automation

Automate Windows desktop applications cleanly using **GBX's built-in Windows UI Automation (`ui_*`) backend** (zero-dependency persistent .NET UIA helper compiled once with Windows' built-in `csc.exe`, background-first by default) paired with PowerShell / `winget` for non-GUI system tasks.

## 1. Tool Routing Decision Tree

### A. App UI Inspection & Background Interaction (Use Unified GBX `ui_*` MCP Tools)
1. **Discover windows & apps**: Call `ui_list_windows()` first to get exact `window_id` (HWND), `app` (process name), `bundle_id` (`<app>.exe`), `title`, DPI `display_scale`, and screen bounds.
2. **Inspect UI Automation tree**:
   - Target window: `ui_inspect(app="<AppName>", window_id=<id>)` (traverses Windows `TreeWalker.ControlViewWalker`, redacts `IsPassword` fields, and issues short refs `e1..eN`).
   - Browser / Electron webpage views: pass `web_only=true` (or `role_root="Document"`) and optional `max_text_length=1000` / `max_nodes=500..1000` on `ui_inspect` to skip outer browser chrome, inspect the largest visible `Document` subtree directly, and read `web_url`/`web_title` when exposed.
   - Taskbar / System Tray: `ui_inspect(scope="dock")` (Windows Taskbar `Shell_TrayWnd`) or `ui_inspect(scope="menubar")` (System Tray `TrayNotifyWnd`).
3. **Act in the background (default)**:
   - `ui_act` defaults to `background: true, activate: false`:
     - `press` / `click` invoke Windows UIA `InvokePattern` → `TogglePattern` → `SelectionItemPattern` → `ExpandCollapsePattern` (and `AutomationElement.FromPoint` hit-testing for coordinates) without stealing focus or moving the physical mouse, falling back to client-targeted `PostMessage`.
     - `set_value` / `type` use UIA `ValuePattern.SetValue` (full UTF-8/CJK without touching the clipboard) or window-targeted `WM_CHAR`.
     - `menu` traverses UIA `MenuItem` hierarchies cleanly in the background.
     - `scroll` uses UIA `ScrollPattern` or window-targeted `WM_MOUSEWHEEL` / `WM_MOUSEHWHEEL`.
     - `move_window`, `resize_window`, `minimize_window`, `unminimize_window` (`SW_SHOWNOACTIVATE`), and `close_window` (`WindowPattern.Close` / `WM_CLOSE`) stay in the background.
4. **Silent background screenshots**: Call `ui_screenshot(window_id=<id>, annotate=true)` — captures via `PrintWindow(PW_RENDERFULLCONTENT)` even when the window is occluded behind other windows, with Set-of-Marks numbered `e1..eN` overlays and exact `scale_x`/`scale_y` for `coord_space="image"`.

### B. Foreground Fallback Etiquette
- Pass `activate: true` / `background: false` or use `drag` only when a custom DirectX/OpenGL canvas ignores background UIA and `PostMessage`.
- Keep `restore_focus: true` and `restore_cursor: true` (both default true) so GBX automatically restores the user's previous foreground window and mouse cursor afterward.
- When `--background-only` (`GBX_CUA_BACKGROUND_ONLY=1`) is active, foreground activation, `drag`/`move`, clipboard `paste`, and multi-key foreground hotkeys are strictly blocked.

### C. System, Process & Package Tasks (Native PowerShell / `winget`)
Use PowerShell (`-NoProfile`) directly for non-GUI operations:
```powershell
# Inspect processes, services, or packages
Get-Process | Where-Object { $_.MainWindowHandle -ne 0 } | Select-Object Id, ProcessName, MainWindowTitle
winget list --name "Chrome"
```
- For browser tabs or Electron apps with DevTools enabled, prefer the **`gbx-chrome`** skill (CDP / Playwright) over GUI automation.

## 2. Guardrails
- Sensitive Windows authentication/security prompts (`consent.exe` UAC, `CredentialUIBroker.exe`, `LogonUI.exe`, `LockApp.exe`, `SecHealthUI.exe`, `lsass.exe`, `winlogon.exe`) are permanently blocked in both GBX and the helper.
- Never attempt to bypass UAC, Windows Hello, BitLocker, or password prompts; pause and ask the user.
