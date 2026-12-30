---
name: gbx-windows
description: Use when inspecting or automating Windows desktop applications, windows, Taskbar/System Tray, Electron/browser panes, or Windows system workflows in the background using GBX Windows UI Automation ui_* MCP tools alongside PowerShell and winget. Do NOT trigger for macOS apps or macOS AppleScript browser_read_page (use gbx-macos or gbx-chrome), Android/iOS mobile devices (use gbx-android or gbx-ios), or local Git repo coding/builds (use gbx-local-coding).
---

# GBX Windows Background-First Desktop Automation

Automate Windows desktop applications cleanly using **GBX's built-in Windows UI Automation (`ui_*`) backend** (zero-dependency persistent .NET UIA helper compiled once with Windows' built-in `csc.exe`, background-first by default) paired with PowerShell / `winget` for non-GUI system tasks.

## Core Principles & Applicability

- **Discover first, act via UIA handles:** Call `ui_list_windows()` first for exact `window_id` (HWND), `app`, `bundle_id` (`<app>.exe`), `display_scale`, and `bounds`, then `ui_inspect` for generation-qualified handles (`s1:e1`, `s1:e2`, ...).
- **Background-first by default:** `ui_act` defaults to `background: true, activate: false`, preferring UIA `InvokePattern` → `TogglePattern` → `SelectionItemPattern` → `ExpandCollapsePattern`, `ValuePattern.SetValue` / `WM_CHAR` (full UTF-8/CJK without touching the clipboard), `ScrollPattern` / `WM_MOUSEWHEEL`, and `WindowPattern` / `SW_SHOWNOACTIVATE`.
- **Browser & Electron shortcut (`web_only=true`, `role_root="dialog"`):** On Windows Chrome, Edge, Firefox, or Electron windows, pass `web_only=true` (default `max_nodes=500`) to skip outer browser chrome, `role_root="dialog"` to jump straight into open modals/React portals, `roles=["textarea","textfield","button"]` for unlabeled form inputs, `root_ref="s1:e42"` for a specific subtree, and `ui_screenshot(web_only=true)` for viewport-only captures excluding browser chrome.
- **Silent background capture & batching:** `ui_screenshot` uses `PrintWindow(PW_RENDERFULLCONTENT)` so occluded windows capture cleanly without stealing focus. Batch read steps in `read_batch` and action sequences in `run_batch`.

## Workflow

1. **Discover windows:** Call `ui_list_windows(app="<AppName>")` to get `window_id` (HWND) and check `--allow-app` / `--background-only` policy.
2. **Inspect UI Automation tree:**
   - Standard window: `ui_inspect(window_id=<hwnd>)`.
   - Browser / Electron pane: `ui_inspect(window_id=<hwnd>, web_only=true, max_text_length=1000, max_nodes=500)`.
   - Taskbar / System Tray: `ui_inspect(scope="dock")` (`Shell_TrayWnd`) or `ui_inspect(scope="menubar")` (`TrayNotifyWnd`).
3. **Execute background actions:** Call `ui_act` with `ref="s1:e5"` and `window_id=<hwnd>` (`press`, `set_value`, `type`, `menu`, `scroll`, `hotkey`, `move_window`, `resize_window`, `minimize_window`, `unminimize_window`, `close_window`, `open_app`, `quit_app`, `wait`).
4. **Verify visually if needed:** Call `ui_screenshot(window_id=<hwnd>, annotate=true)` for Set-of-Marks overlays and `coord_space="image"` mapping.
5. **Use PowerShell (`-NoProfile`) / `winget` for non-GUI tasks:**
   ```powershell
   Get-Process | Where-Object { $_.MainWindowHandle -ne 0 } | Select-Object Id, ProcessName, MainWindowTitle
   winget list --accept-source-agreements
   Start-Process notepad.exe -WindowStyle Minimized
   ```

## Tool Usage Guide

| Tool | When | Key params / Notes |
| :--- | :--- | :--- |
| `ui_list_windows` | Always first for Windows apps | `app`, `include_offscreen`, `include_small`. Returns HWND `window_id`, `pid`, `bundle_id`, `bounds`, `display_scale`. |
| `ui_inspect` | Inspect UIA tree or browser `Document`/modal | `window_id`, `scope` (`window`\|`dock`\|`menubar`), `web_only=true` (default `max_nodes=500`), `role_root` (`Document`\|`dialog`\|`web`), `root_ref`, `roles` (`["textarea","textfield","button"]`), `query`, `interactive_only`, `max_depth` (1–30), `max_nodes` (1–1000), `max_text_length` (40–4000). |
| `ui_screenshot` | Silent `PrintWindow` capture | `window_id`, `web_only=true` (webpage viewport only), `annotate=true`, `region`, `max_dim`, `format` (`png`\|`jpeg`), `background_only`. |
| `ui_act` | Background UIA / window actions | `action`, `ref` (`s1:e5`), `window_id`, `text`, `keys`, `menu_path`, `background`, `background_only`, `activate`, `restore_focus`, `restore_cursor`, `wait_for_query`, `inspect_after`, `screenshot_after`. |
| `read_batch` / `run_batch` | Group reads or actions in one call | Up to 25 steps; `read_batch` is read-only. |

## Scope Boundaries & Gotchas

- **Native CDP on Windows (zero install):** `browser_cdp`, `browser_tab`, `browser_read_page`, and `browser_eval` work natively on Windows via built-in Chrome DevTools Protocol (`browser_cdp(action="launch")` auto-discovers Chrome/Edge/Brave/Chromium without npm/Playwright). For already-open browser windows without a CDP port, use `ui_inspect(web_only=true, max_text_length=2000, max_nodes=1000)` and `ui_screenshot(web_only=true)`.
- **Foreground fallback & `--background-only`:** Pass `activate: true` / `background: false` or `drag` only when a DirectX/OpenGL canvas ignores UIA and `PostMessage`. Keep `restore_focus: true` and `restore_cursor: true` (defaults). Under `--background-only` (`GBX_CUA_BACKGROUND_ONLY=1`) or per-call `background_only: true`, foreground activation, `drag`/`move`, clipboard `paste`, and multi-key foreground hotkeys are strictly blocked.
- **Blocked sensitive Windows processes:** `consent.exe` (UAC), `CredentialUIBroker.exe`, `LogonUI.exe`, `LockApp.exe`, `SecHealthUI.exe`, `lsass.exe`, `winlogon.exe`, and `IsPassword` fields (`<redacted>`) are strictly blocked/redacted.

## Examples

### Example 1: Inspect a Windows Edge/Chrome Webpage in Background (`ui_inspect`)

```json
{
  "app": "msedge",
  "web_only": true,
  "max_text_length": 1200,
  "max_nodes": 600
}
```

### Example 2: Background Form Fill + Submit (`run_batch`)

```json
{
  "steps": [
    {"tool": "ui_act", "args_json": "{\"action\":\"set_value\",\"ref\":\"s1:e8\",\"text\":\"status check\"}"},
    {"tool": "ui_act", "args_json": "{\"action\":\"press\",\"ref\":\"s1:e9\",\"screenshot_after\":true}"}
  ]
}
```
