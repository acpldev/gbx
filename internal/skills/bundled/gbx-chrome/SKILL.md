---
name: gbx-chrome
description: Use when reading open browser tabs or automating Chrome, Safari, Arc, Brave, Edge, Chromium, Electron webviews, or debuggable Android WebViews — combining GBX macOS AppleScript reading & guarded JS eval (browser_read_page, browser_eval), browser-scoped Accessibility trees (ui_inspect web_only=true, role_root="dialog", roles, root_ref), viewport-only screenshots (ui_screenshot web_only=true), and protocol-level CDP/Playwright control. Do NOT trigger for native non-browser macOS/Windows desktop apps (use gbx-macos or gbx-windows), native Android/iOS mobile screens outside a debuggable WebView (use gbx-android or gbx-ios), or local Git repo coding/builds (use gbx-local-coding).
---

# GBX Chrome, Browser & Android WebView Automation

Choose the lightest reliable layer first: **background AppleScript page reading & guarded JS evaluation (`browser_read_page`, `browser_eval`)** on macOS with stable window/tab IDs, **browser-scoped Accessibility (`ui_inspect` with `web_only=true`, `role_root="dialog"`, `roles`, `root_ref`) and viewport screenshots (`ui_screenshot` with `web_only=true`)** without a debug profile, and **CDP / Playwright** for multi-step DOM, Network, Console, or debuggable Android WebView automation.

## Core Principles & Applicability

- **Pick the lightest layer on Turn 1:**
  - Need to list open windows/tabs (mapping AX `window_id` ↔ AppleScript `browser_window_id` ↔ `tab_id`) or read full rendered webpage content (`text`, `markdown`, `html`, CSS `selector`, `include_links`) from a running macOS browser? Call **`browser_read_page`** immediately — zero debug profile, zero focus stealing, works under `--background-only`.
  - Need to run synchronous in-page JavaScript (e.g., inspect computed styles, iframe state, modal form values, or trigger JS helpers) in a running macOS browser tab? Call **`browser_eval`** pinned by `tab_id`, `window_id`, `url_contains`, or `expected_url_contains` — never drop down to raw `osascript` `execute active tab javascript`!
  - Need clickable webpage handles without CDP (or working on Windows, or when macOS Chrome AppleScript JS is disabled)? Call **`ui_inspect(app=..., web_only=true)`** (defaults to `max_nodes=500`), **`ui_inspect(..., role_root="dialog")`** for open modals/React portals (walks from the end of `<body>` first so portals aren't truncated), **`ui_inspect(..., roles=["textarea","textfield","button"])`** for unlabeled form inputs, or **`ui_inspect(..., root_ref="s1:e42")`** for a specific subtree.
  - Need layout-clean webpage screenshots without tab bar / address bar / bookmarks bar? Call **`ui_screenshot(window_id=..., web_only=true)`** (keeps `bounds`, `scale_x`/`scale_y`, `coord_space="image"`, and `annotate=true` aligned strictly to the webpage viewport).
  - Need deep async DOM mutation, network/console capture, file uploads, or debuggable Android WebView inspection? Use **CDP / Playwright** over `127.0.0.1:9222`.
- **Two Window ID Systems on macOS (Important!):**
  - `ui_list_windows` returns macOS **WindowServer / AX `window_id`** (`CGWindowID`, e.g. `122408`).
  - Chrome AppleScript `id of window` is Chromium's internal **`browser_window_id`** (SessionID, e.g. `"93001297"`), and `id of tab` is Chromium's stable **`tab_id`** (e.g. `"93001301"`). (In Safari, `browser_window_id` equals `window_id`.)
  - **Never rely on drifting `window 1` / `tab 4` indices in multi-window sessions:** opening a new window shifts `window_index`. Both `browser_read_page` and `browser_eval` accept macOS AX `window_id` directly (correlating via `CGWindowList` bounds, title, and z-order), as well as `browser_window_id` and `tab_id` returned by `browser_read_page(list_tabs=true)`.
- **Anti-footgun JS targeting & stale handle safety:**
  - `browser_eval` **refuses to run blindly against an unverified active tab**: always pass `tab_id`, `url_contains`, `title_contains`, `expected_url_contains`, or `window_id + tab_index` (or explicit `allow_active_tab=true`). Pass `expected_url_contains` to abort *before* executing JS if the active tab changed.
  - `ui_act` (`press`, `set_value`, `focus`, `type`, `click`, `scroll`) validates generation freshness and live element identity — superseded snapshot refs, detached elements, hidden portals, and role/label-mutated handles fail explicitly with stale-ref errors instead of silently clicking old coordinates.
- **Background-first & zero-popup batching:** `browser_read_page`, `ui_list_windows`, `ui_inspect`, and `ui_screenshot` are `readOnlyHint: true` and group in `read_batch`. Group `ui_act` and `browser_eval` steps in `run_batch`.
- **Credential, privacy, and protocol safety:** `browser_read_page` never reads cookies or storage and automatically redacts password/OTP inputs. Never log cookies, `Authorization` headers, `localStorage` tokens, or credential form values in `browser_eval` or CDP scripts, and bind `--remote-debugging-port` strictly to `127.0.0.1`.

## Workflow

1. **Discover stable window & tab IDs on macOS (fastest path):**
   - Call `browser_read_page(list_tabs=true)` (never needs JavaScript) to get both `windows[]` (mapping AX `window_id` ↔ `browser_window_id` ↔ `bounds`) and `tabs[]` (`window_id`, `browser_window_id`, `tab_id`, `window_index`, `tab_index`, `active`, `title`, `url`).
   - Read a specific tab safely by `tab_id`, `window_id`, or `url_contains` (plus optional `expected_url_contains`): `browser_read_page(tab_id="93001301", format="markdown", selector="main")`.
   - Paginate long pages via `offset` and `max_chars` (default `32000`, range `200..200000`) using returned `next_offset`.
2. **Run guarded in-page JavaScript on macOS (`browser_eval`):**
   - Pin by `tab_id` (preferred) or `window_id` + `expected_url_contains`, or `url_contains` (works on background tabs without activating them!):
     `browser_eval(tab_id="93001301", expected_url_contains="localhost:3000", script="return document.querySelectorAll('iframe').length;")`.
   - Both single expressions (`document.title`, `({w: innerWidth, h: innerHeight})`) and multi-statement bodies with `return` run inside a CSP-safe IIFE (no `eval`/`new Function` in the page).
3. **Inspect & act in the background via Accessibility (macOS & Windows, no CDP needed):**
   - Webpage subtree: `ui_inspect(window_id=122408, web_only=true)` (default `max_nodes=500`, max `1000`).
   - Open modal / React portal: `ui_inspect(window_id=122408, role_root="dialog")` (jumps straight to the portal appended at the end of `<body>`, avoiding background-page truncation).
   - Unlabeled form inputs (`<textarea>`, `<input>`): `ui_inspect(window_id=122408, role_root="dialog", roles=["textarea", "textfield", "button"])` or `query="textarea"` / `query="input"`.
   - Drill into any subtree: `ui_inspect(root_ref="s1:e42")`.
   - Interact using returned `sN:eM` refs via `ui_act(action="press"|"set_value"|"type"|"scroll", ref="s1:e12")`. If DOM mutates and `ui_act` returns a `stale ui ref` error, re-run `ui_inspect`.
   - Layout verification without browser chrome: `ui_screenshot(window_id=122408, web_only=true)` (optionally with `annotate=true`).
4. **Full protocol control via CDP / Playwright:**
   - Check for an existing local CDP endpoint (`curl -fsS http://127.0.0.1:9222/json/version`), or launch an isolated debug profile (never point `--user-data-dir` at a live profile lock):
     ```bash
     # macOS:
     "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
       --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     # Linux:
     google-chrome --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     ```
   - Connect Playwright (`chromium.connectOverCDP('http://127.0.0.1:9222')`), prefer ARIA/role locators (`getByRole`, `getByLabel`, `getByPlaceholder`, `getByText`), and use protocol waits (`networkidle`, response URLs, locator visibility) rather than blind `sleep`.
5. **Debuggable Android WebViews via `adb` + CDP:**
   ```bash
   adb -s <serial> shell grep -a webview_devtools_remote /proc/net/unix
   adb -s <serial> forward tcp:9222 localabstract:webview_devtools_remote_<pid>
   curl -fsS http://127.0.0.1:9222/json/list
   # Release when done:
   adb -s <serial> forward --remove tcp:9222
   ```

## Tool Usage Guide

| Tool | When | Key params / What to extract |
| :--- | :--- | :--- |
| `browser_read_page` | Read full webpage text/markdown/HTML or list windows/tabs on macOS | `browser`, `list_tabs`, `window_id` (AX/CGWindowID), `browser_window_id`, `tab_id`, `window_index`, `tab_index`, `url_contains`, `title_contains`, `expected_url_contains`, `expected_title_contains`, `selector`, `format` (`text`\|`markdown`\|`html`), `max_chars`, `offset`, `include_links`. |
| `browser_eval` | Run guarded synchronous JS in a pinned macOS browser tab (background-safe) | `script` (required), `tab_id`, `window_id`, `browser_window_id`, `url_contains`, `title_contains`, `expected_url_contains`, `expected_title_contains`, `allow_active_tab`, `max_chars`. Returns `value`/`raw`, `result_type`, and full tab provenance. |
| `ui_inspect` | Clickable webpage/modal/form handles on macOS/Windows or when AppleScript JS is off | `app`/`window_id`, `web_only=true` (default `max_nodes=500`), `role_root="dialog"\|"AXWebArea"\|"Document"`, `root_ref="s1:e42"`, `roles=["textarea","textfield","button"]`, `max_text_length` (40–4000), `max_nodes` (up to 1000), `interactive_only`, `query`. |
| `ui_screenshot` | Background webpage or full-window visual check | `window_id`, `web_only=true` (crops strictly to webpage viewport, excluding tab/address/bookmarks bars), `annotate=true`, `region`, `output_path`. |
| `ui_act` | Background webpage interaction without CDP | `action="press"\|"set_value"\|"type"\|"scroll"`, `ref="s1:e5"` (strictly rejects stale/superseded/detached refs). |
| `read_batch` / `run_batch` | Multi-step browser reads or interactions in one call | Combine `browser_read_page` + `ui_inspect` + `ui_screenshot` in `read_batch`; chain `ui_act` + `browser_eval` in `run_batch`. |
| CDP / Playwright (`127.0.0.1:9222`) | Complex async SPAs, network/console logs, WebGL/Canvas, Android WebViews | `connectOverCDP`, `page.on('console')`, `page.on('requestfailed')`, `locator.screenshot(...)`, `Page.captureScreenshot`. |

## Scope Boundaries & Gotchas

- **macOS-only for `browser_read_page` & `browser_eval`:** Supported browsers are Google Chrome, Chrome Canary, Chromium, Safari, Safari Technology Preview, Arc, Brave Browser, Microsoft Edge, Vivaldi, Opera, and Orion. On Windows/Linux, use `ui_inspect(web_only=true)` / `ui_screenshot(web_only=true)` or CDP instead.
- **Chrome/Safari AppleScript JS setting:** Chrome/Chromium requires `View > Developer > Allow JavaScript from Apple Events`; Safari uses `Develop > Allow JavaScript from Apple Events` (Safari plain `format="text"` falls back to native `tab.text()` if JS is off). `list_tabs=true` never executes JavaScript.
- **Synchronous JS only in `browser_eval`:** AppleScript cannot await Promises (`browser_eval` reports `result_type="promise"` with a hint). For async network/console tracing or cross-origin iframes, use CDP / Playwright.
- **Internal browser URLs (`chrome://`, `about:`, `edge://`, `devtools://`):** AppleScript JavaScript cannot inspect internal pages; fall back to `ui_inspect` or `ui_screenshot`.
- **`--allow-app` & `--background-only`:** Both `browser_read_page` and `browser_eval` enforce `--allow-app`, never launch closed browsers, and are 100% background-only (work under `--background-only`).
- **Human-only gates:** Never bypass CAPTCHAs, MFA, or payment confirmation screens; pause and let the user complete authentication or payment directly.

## Examples

### Example 1: Discover AX `window_id` ↔ `tab_id` Mapping & Read Tab (`read_batch`)

```json
{
  "steps": [
    {"tool": "browser_read_page", "arguments": {"browser": "Google Chrome", "list_tabs": true}},
    {"tool": "browser_read_page", "arguments": {"url_contains": "localhost:3000", "expected_url_contains": "localhost:3000", "format": "markdown", "selector": "main", "include_links": true}}
  ]
}
```

### Example 2: Guarded In-Page JS + Modal Form Inspection & Viewport Screenshot

```json
{
  "steps": [
    {"tool": "browser_eval", "arguments": {"window_id": 122408, "expected_url_contains": "localhost:3000", "script": "return {title: document.title, modals: document.querySelectorAll('[role=dialog]').length};"}},
    {"tool": "ui_inspect", "arguments": {"window_id": 122408, "role_root": "dialog", "roles": ["textarea", "textfield", "button"]}},
    {"tool": "ui_screenshot", "arguments": {"window_id": 122408, "web_only": true}}
  ]
}
```
