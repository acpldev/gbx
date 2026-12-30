---
name: gbx-macos
description: Use when inspecting or automating native macOS desktop applications, windows, menu bars, Dock items, or macOS system workflows in the background without stealing focus using GBX ui_* MCP tools, browser_read_page, and native macOS CLIs. Do NOT trigger for deep browser CDP/Playwright/WebView workflows (use gbx-chrome), Windows apps (use gbx-windows), Android/iOS mobile devices (use gbx-android or gbx-ios), or local Git repo coding/builds (use gbx-local-coding).
---

# GBX macOS Background-First Desktop Automation

Automate macOS desktop apps **without interrupting the user**: prefer background Accessibility actions (`ui_*`), background browser tab reading (`browser_read_page`), and native macOS CLIs before ever touching foreground focus or the physical cursor.

## Core Principles & Applicability

- **Discover first, act by semantic handle:** Start with `ui_list_windows()` to get exact `window_id`, `app`, `bundle_id`, `pid`, `bounds`, and `display_scale`, then call `ui_inspect` to obtain generation-qualified handles (`s1:e1`, `s1:e2`, ...) rather than blind pixel clicking.
- **Background-first by default:** `ui_act` defaults to `background: true, activate: false` — resolving `AXPress`/`AXConfirm`/`AXPick`, `AXValue`/`AXSelectedText`/PID Unicode typing (without touching the global clipboard), `AXMenuBar` shortcut matching, and PID-targeted scrolling without stealing focus or moving the mouse.
- **Batch reads and actions:** Combine `ui_list_windows` + `ui_inspect` + `ui_screenshot` (or `browser_read_page`) into ONE `read_batch` call; combine multi-step `ui_act` sequences into ONE `run_batch` call.
- **Honest error reporting & strict background hygiene:** When `--background-only` (`GBX_CUA_BACKGROUND_ONLY=1`) or per-call `background_only: true` is active, foreground activation, `drag`/`move`, global clipboard `paste`, and untargeted input are strictly blocked. Custom-drawn points with no Accessibility element return an actionable error (with checked PIDs and occlusion info) rather than silently dropping clicks.

## Workflow

1. **Discover target window:** Call `ui_list_windows(app="<AppName>")` to get `window_id` and check `accessibility` / `screen_recording` permissions.
2. **Inspect semantics (or webpage content):**
   - Native apps: `ui_inspect(window_id=<id>)` (or `scope="menubar"` / `scope="dock"`).
   - Browser / Electron windows: pass `web_only=true` (defaults to `max_nodes=500`, skips browser chrome, reads `web_url`/`web_title`), `role_root="dialog"` to jump straight into an open modal/React portal without truncation, `roles=["textarea","textfield","button"]` for unlabeled form controls, or `root_ref="s1:e42"` for a specific subtree. For full webpage text/markdown/HTML, AX `window_id` ↔ `tab_id` mapping, or guarded in-page JS execution, call `browser_read_page` / `browser_eval`.
3. **Act in the background:** Call `ui_act` with `ref="s1:e12"` (prefer generation-qualified refs over bare `e12`; superseded, detached, hidden, or mutated refs fail explicitly with `stale ui ref` errors), `window_id=<id>`, and `action` (`press`, `set_value`, `type`, `hotkey`, `menu`, `scroll`, `move_window`, `resize_window`, `minimize_window`, `unminimize_window`, `close_window`, `open_app`, `quit_app`, `wait`).
4. **Verify visually when needed:** Call `ui_screenshot(window_id=<id>, annotate=true)` (or `web_only=true` on browsers to capture strictly the webpage viewport without tab/address/bookmarks bars).
5. **Prefer native CLIs for non-GUI system tasks:**
   ```bash
   open -g -a "Preview" /path/to/file.pdf
   open -g "https://example.com"
   shortcuts list && shortcuts run "My Shortcut"
   osascript -e 'tell application "Finder" to get POSIX path of (selection as alias)'
   defaults read com.apple.dock autohide
   mdfind "kMDItemDisplayName == '*report*.pdf'"
   ```

## Tool Usage Guide

| Tool | When | Key params / Notes |
| :--- | :--- | :--- |
| `ui_list_windows` | Always first for desktop apps | `app`, `include_offscreen`, `include_small`. Returns `window_id`, `pid`, `bundle_id`, `bounds`, `background_only`, `allowed_apps`. |
| `ui_inspect` | Read window/menubar/Dock AX tree | `window_id`, `scope` (`window`\|`menubar`\|`dock`), `web_only=true` (default `max_nodes=500`), `role_root` (`AXWebArea`\|`dialog`), `root_ref`, `roles` (`["textarea","textfield","button"]`), `subrole_root`, `query`, `interactive_only`, `max_depth` (1–30), `max_nodes` (1–1000), `max_text_length` (40–4000). |
| `browser_read_page` | Read browser page or list windows/tabs (AppleScript + CDP) | `browser`, `backend`, `cdp_url`, `target_id`, `list_tabs`, `window_id`, `browser_window_id`, `tab_id`, `url_contains`, `expected_url_contains`, `selector`, `format` (`text`\|`markdown`\|`html`), `max_chars`, `offset`, `include_links`. |
| `browser_tab` | Open, switch, navigate, reload, back/forward, or close tabs | `action` (`open`\|`activate`\|`navigate`\|`reload`\|`back`\|`forward`\|`close`), `url`, `tab_id`/`target_id`, `window_id`, `url_contains`, `expected_url_contains`, `active`, `allow_active_tab`. |
| `browser_eval` | Run guarded JS in a pinned tab (sync AppleScript / async CDP) | `script`, `tab_id`/`target_id`, `window_id`, `url_contains`, `expected_url_contains`, `allow_active_tab`, `cdp_url`, `max_chars`. |
| `browser_cdp` | Built-in zero-install CDP DevTools (Console, Network, async eval, DOM, screenshots) | `action` (`status`\|`connect`\|`launch`\|`close_browser`\|`targets`\|`attach`\|`console`\|`network`\|`eval`\|`read_page`\|`screenshot`\|`click`\|`fill`\|`type`\|`press_key`\|`wait_for`\|`set_files`\|`emulate`\|`send`). |
| `ui_screenshot` | Visual verification or custom-drawn UI | `window_id`, `web_only=true` (viewport-only crop), `annotate=true`, `region`, `max_dim`, `format` (`png`\|`jpeg`), `background_only`. |
| `ui_act` | Perform UI actions (background-first) | `action`, `ref` (`s1:e5`), `window_id`, `text`, `keys`, `menu_path`, `background`, `background_only`, `activate`, `restore_focus`, `wait_for_query`, `inspect_after`, `screenshot_after`. |
| `read_batch` / `run_batch` | Group multiple reads or actions | Up to 25 steps per call; `read_batch` accepts only read-only tools. |

## Scope Boundaries & Gotchas

- **Hand off specialized targets:** Use `gbx-chrome` for CDP/Playwright/Android WebViews, `gbx-windows` on Windows, `gbx-android`/`gbx-ios` for mobile devices, and `gbx-local-coding` for repo coding/builds.
- **Foreground fallback etiquette:** Only pass `activate: true` / `background: false` or `drag` when an app genuinely ignores background AX (e.g., OpenGL/Metal canvas). Keep `restore_focus: true` and `restore_cursor: true` (both default `true`).
- **Stale refs & window geometry:** Prefer generation-qualified refs (`s1:e12`); if the UI changes or helper restarts, re-run `ui_inspect`. For `resize_window`, pass both `x` and `y` together if repositioning the origin.
- **Sensitive system agents & credentials:** `SecurityAgent`, `LocalAuthentication`, `Keychain Access`, `CoreServicesUIAgent`, `loginwindow`, and password fields (`AXSecureTextField`) are strictly blocked/redacted. Avoid overwriting the user's global clipboard (`pbcopy` / `method="paste"`) unless asked.

## Examples

### Example 1: Background Window Inspection + Screenshot (`read_batch`)

```json
{
  "steps": [
    {"tool": "ui_list_windows", "args_json": "{\"app\":\"Notes\"}"},
    {"tool": "ui_inspect", "args_json": "{\"app\":\"Notes\",\"interactive_only\":true}"},
    {"tool": "ui_screenshot", "args_json": "{\"app\":\"Notes\",\"annotate\":true}"}
  ]
}
```

### Example 2: Background Action + Wait + Re-Inspect (`run_batch`)

```json
{
  "steps": [
    {"tool": "ui_act", "args_json": "{\"action\":\"set_value\",\"ref\":\"s1:e4\",\"text\":\"Release Checklist\",\"press_enter\":true}"},
    {"tool": "ui_act", "args_json": "{\"action\":\"wait\",\"app\":\"Notes\",\"wait_for_query\":\"Release Checklist\",\"timeout_ms\":3000,\"inspect_after\":true}"}
  ]
}
```
