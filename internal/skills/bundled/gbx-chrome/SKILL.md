---
name: gbx-chrome
description: Use when reading open browser tabs or automating Chrome, Safari, Arc, Brave, Edge, Chromium, Electron webviews, or debuggable Android WebViews — combining GBX built-in native Chrome DevTools Protocol (browser_cdp, zero external install), tab lifecycle control (browser_tab), macOS AppleScript reading & guarded JS eval (browser_read_page, browser_eval), browser-scoped Accessibility trees (ui_inspect web_only=true, role_root="dialog", roles, root_ref), and viewport-only screenshots (ui_screenshot web_only=true). Do NOT trigger for native non-browser macOS/Windows desktop apps (use gbx-macos or gbx-windows), native Android/iOS mobile screens outside a debuggable WebView (use gbx-android or gbx-ios), or local Git repo coding/builds (use gbx-local-coding).
---

# GBX Chrome, Browser & Android WebView Automation

GBX ships a **zero-install native Chrome DevTools Protocol (CDP) engine (`browser_cdp`)** plus **tab lifecycle control (`browser_tab`)**, **background AppleScript page reading & guarded JS eval (`browser_read_page`, `browser_eval`)**, and **browser-scoped Accessibility (`ui_inspect` / `ui_screenshot` with `web_only=true`)** — no Node.js, npm, Playwright, or external MCP servers needed.

## Core Principles & Applicability

- **Pick the lightest reliable layer on Turn 1:**
  - **Already-open macOS browser (no debug port needed):**
    - Read rendered text/markdown/HTML or list windows/tabs (`window_id` ↔ `browser_window_id` ↔ `tab_id`): **`browser_read_page`**.
    - Open, switch, navigate, reload, go back/forward, or close tabs in background: **`browser_tab`**.
    - Run guarded synchronous in-page JS: **`browser_eval`** (pinned by `tab_id`, `window_id`, `url_contains`, or `expected_url_contains`).
  - **Console logs, Network requests/headers/bodies, async JS Promises, CSS selector click/fill/upload/wait, full-page screenshots, viewport emulation, Windows/Linux browsers, or Android WebViews (zero install!):**
    - Call **`browser_cdp`** directly! Auto-discovers `GBX_CDP_URL`, `127.0.0.1:9222`, and Chrome 136+ `DevToolsActivePort` (`chrome://inspect/#remote-debugging`), or launches an isolated local Chrome/Edge/Brave/Chromium instance in one call with **`browser_cdp(action="launch")`** (no npm/Playwright install).
    - Once connected (or when passing `cdp_url`/`target_id`/`backend="cdp"`), **`browser_read_page`**, **`browser_eval`** (with async `await`!), and **`browser_tab`** all work seamlessly over CDP across macOS, Windows, and Linux.
  - **Non-CDP clickable handles & modals (macOS & Windows):**
    - **`ui_inspect(app=..., web_only=true)`** (default `max_nodes=500`), **`role_root="dialog"`** for React portals/modals, **`roles=["textarea","textfield","button"]`** for unlabeled inputs, **`root_ref="s1:e42"`** for subtrees, and **`ui_screenshot(web_only=true)`** for viewport-only captures without browser chrome.
- **Two Window ID Systems on macOS:**
  - `ui_list_windows` returns macOS AX/CG **`window_id`** (e.g. `122408`).
  - Chrome AppleScript uses internal **`browser_window_id`** (e.g. `"93001297"`) and stable **`tab_id`** (e.g. `"93001301"`).
  - Never rely on drifting `window 1` / `tab 4` indices in multi-window sessions: `browser_read_page`, `browser_eval`, and `browser_tab` all accept macOS AX `window_id`, `browser_window_id`, `tab_id`, or CDP `target_id`.
- **Anti-footgun guards & privacy invariants:**
  - `browser_eval` and `browser_tab(action="close")` refuse to act blindly on an unverified active tab unless targeted or guarded (`tab_id`/`target_id`/`url_contains`/`expected_url_contains` or explicit `allow_active_tab=true`).
  - `browser_cdp` enforces **loopback-only** endpoints (`127.0.0.1`, `localhost`, `::1`), **redacts sensitive headers** (`Authorization`, `Cookie`, `Set-Cookie`, `X-API-Key`, etc.) in `network` output, and blocks raw cookie-dump CDP methods (`Network.getCookies`, `Network.getAllCookies`, `Storage.getCookies`).
  - `ui_act` strictly rejects superseded/detached/mutated accessibility handles with `stale ui ref` errors.
- **Background-first & batching:** `browser_read_page`, `ui_list_windows`, `ui_inspect`, and `ui_screenshot` are `readOnlyHint: true` (group in `read_batch`). Group `browser_tab`, `browser_cdp`, `browser_eval`, and `ui_act` in `run_batch`.

## Workflow

1. **Everyday macOS browser tabs (zero setup, already logged in):**
   - List tabs & ID mappings: `browser_read_page(list_tabs=true)`.
   - Open / switch / navigate / reload / back / forward / close:
     - `browser_tab(action="open", url="http://localhost:3000", window_id=122408)`
     - `browser_tab(action="navigate", tab_id="93001301", expected_url_contains="localhost:3000", url="http://localhost:3000/settings")`
     - `browser_tab(action="activate", url_contains="localhost:3000")`
     - `browser_tab(action="close", tab_id="93001301", expected_url_contains="localhost:3000")`
   - Read / evaluate: `browser_read_page(tab_id="93001301", format="markdown", selector="main")` and `browser_eval(tab_id="93001301", expected_url_contains="localhost:3000", script="return document.title;")`.
2. **Native CDP DevTools diagnostics & full automation (`browser_cdp`, macOS / Windows / Linux):**
   - Check existing endpoints or installed browsers: `browser_cdp(action="status")`.
   - Connect to an existing browser (`127.0.0.1:9222` or Chrome 136+ `chrome://inspect/#remote-debugging`): `browser_cdp(action="connect")` — or launch a zero-install managed Chrome/Edge/Brave/Chromium instance: `browser_cdp(action="launch", url="http://localhost:3000", headless=false)` (uses isolated `~/.gbx/cdp-profile`, or `ephemeral=true` for a clean temp profile; automatically defaults to `headless=true` under `--background-only`).
   - Attach to a tab early so Console & Network events buffer continuously: `browser_cdp(action="attach", url_contains="localhost:3000")`.
   - Inspect **Console logs & uncaught JS exceptions**: `browser_cdp(action="console", level="error")`.
   - Inspect **Network requests, status codes, failures & response bodies**:
     - List failures: `browser_cdp(action="network", failed_only=true, include_headers=true)`
     - Fetch a specific response body: `browser_cdp(action="network", request_id="<id>", include_body=true)`
   - Interact via CSS selectors + async JS + screenshots:
     - `browser_cdp(action="fill", selector="textarea[name=note]", text="Hello", press_enter=false)`
     - `browser_cdp(action="click", selector="button[type=submit]")`
     - `browser_cdp(action="wait_for", selector=".toast-success", state="visible", timeout_ms=5000)`
     - `browser_cdp(action="eval", script="const r = await fetch('/api/health'); return {status: r.status, body: await r.text()};")`
     - `browser_cdp(action="screenshot", full_page=true)` or `browser_cdp(action="screenshot", selector=".modal")`
     - `browser_cdp(action="set_files", selector="input[type=file]", files=["/abs/path/file.png"])`
     - `browser_cdp(action="emulate", width=390, height=844, device_scale_factor=3, mobile=true)`
     - `browser_cdp(action="send", cdp_method="Performance.getMetrics")` (raw CDP escape hatch)
   - Clean up managed browser when done: `browser_cdp(action="close_browser")`.
3. **Debuggable Android WebViews via `adb` + native `browser_cdp` (no Playwright needed):**
   ```bash
   adb -s <serial> shell grep -a webview_devtools_remote /proc/net/unix
   adb -s <serial> forward tcp:9222 localabstract:webview_devtools_remote_<pid>
   ```
   Then call `browser_cdp(action="connect", cdp_url="http://127.0.0.1:9222")` → `targets` / `console` / `network` / `eval` / `screenshot`, and release with `adb -s <serial> forward --remove tcp:9222`.

## Tool Usage Guide

| Tool | When | Key params / Capabilities |
| :--- | :--- | :--- |
| `browser_read_page` | Read webpage text/markdown/HTML or list tabs (AppleScript on macOS; CDP cross-platform) | `browser`, `backend` (`auto`\|`applescript`\|`cdp`), `cdp_url`, `target_id`, `list_tabs`, `window_id`, `browser_window_id`, `tab_id`, `url_contains`, `expected_url_contains`, `selector`, `format`, `offset`, `max_chars`, `include_links`. |
| `browser_tab` | Open, activate, navigate, reload, go back/forward, or close tabs | `action` (`open`\|`activate`\|`navigate`\|`reload`\|`back`\|`forward`\|`close`), `url`, `tab_id`/`target_id`, `window_id`, `url_contains`, `expected_url_contains`, `active`, `ignore_cache`, `wait_until`, `allow_active_tab`. |
| `browser_eval` | Guarded in-page JS (sync on AppleScript; async `await`/Promises on CDP) | `script`, `tab_id`/`target_id`, `window_id`, `url_contains`, `expected_url_contains`, `allow_active_tab`, `cdp_url`, `max_chars`. |
| `browser_cdp` | Built-in zero-install CDP DevTools & automation (macOS / Windows / Linux) | `action`: `status`, `connect`, `launch`, `close_browser`, `targets`, `attach`, `console`, `network`, `eval`, `read_page`, `screenshot`, `click`, `fill`, `type`, `press_key`, `wait_for`, `set_files`, `emulate`, `send`. |
| `ui_inspect` / `ui_act` / `ui_screenshot` | Non-CDP Accessibility handles, modals (`role_root="dialog"`), unlabeled inputs (`roles`), viewport screenshots (`web_only=true`) | Works on any running browser without debug flags. |
| `read_batch` / `run_batch` | Multi-step browser reads or actions in one call | Combine `browser_read_page` + `ui_inspect` + `ui_screenshot` in `read_batch`; chain `browser_tab` + `browser_cdp` + `browser_eval` + `ui_act` in `run_batch`. |

## Examples

### Example 1: Zero-Install CDP Launch + Navigate + Inspect Console & Failed Network (`run_batch`)

```json
{
  "steps": [
    {"tool": "browser_cdp", "arguments": {"action": "launch", "url": "http://localhost:3000", "headless": true}},
    {"tool": "browser_cdp", "arguments": {"action": "wait_for", "selector": "main", "timeout_ms": 8000}},
    {"tool": "browser_cdp", "arguments": {"action": "console", "level": "error"}},
    {"tool": "browser_cdp", "arguments": {"action": "network", "failed_only": true, "include_headers": true}},
    {"tool": "browser_cdp", "arguments": {"action": "screenshot", "full_page": false}}
  ]
}
```

### Example 2: Background Tab Lifecycle on Already-Open macOS Chrome (`run_batch`)

```json
{
  "steps": [
    {"tool": "browser_tab", "arguments": {"action": "open", "browser": "Google Chrome", "url": "http://localhost:3000/dashboard"}},
    {"tool": "browser_eval", "arguments": {"url_contains": "localhost:3000/dashboard", "expected_url_contains": "/dashboard", "script": "return document.title;"}}
  ]
}
```
