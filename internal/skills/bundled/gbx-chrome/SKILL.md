---
name: gbx-chrome
description: Use when reading open browser tabs or automating Chrome, Safari, Arc, Brave, Edge, Chromium, Electron webviews, or debuggable Android WebViews — combining GBX macOS AppleScript reading (browser_read_page), browser-scoped Accessibility trees (ui_inspect web_only=true), and protocol-level CDP/Playwright control. Do NOT trigger for native non-browser macOS/Windows desktop apps (use gbx-macos or gbx-windows), native Android/iOS mobile screens outside a debuggable WebView (use gbx-android or gbx-ios), or local Git repo coding/builds (use gbx-local-coding).
---

# GBX Chrome, Browser & Android WebView Automation

Choose the lightest reliable layer first: **background AppleScript page reading (`browser_read_page`)** on macOS for full text/markdown/HTML or tab discovery, **browser-scoped Accessibility (`ui_inspect` with `web_only=true`)** for clickable `sN:eM` handles without a debug profile, and **CDP / Playwright** for multi-step DOM, Network, Console, or debuggable Android WebView automation.

## Core Principles & Applicability

- **Pick the lightest layer on Turn 1:**
  - Need to list open tabs or read full rendered webpage content (`text`, `markdown`, `html`, CSS `selector`, `include_links`) from a running macOS browser? Call **`browser_read_page`** immediately — zero debug profile, zero focus stealing, works under `--background-only`.
  - Need clickable webpage handles without CDP (or working on Windows, or when macOS Chrome AppleScript JS is disabled)? Call **`ui_inspect(app=..., web_only=true, max_text_length=1000, max_nodes=500)`** to jump directly into the largest visible `AXWebArea` (macOS) / `Document` (Windows), skip browser chrome, and get `web_url` / `web_title` plus `sN:eM` refs for `ui_act`.
  - Need deep DOM mutation, network/console capture, file uploads, or debuggable Android WebView inspection? Use **CDP / Playwright** over `127.0.0.1:9222`.
- **Background-first & zero-popup batching:** Both `browser_read_page` and `ui_inspect` are `readOnlyHint: true` and can be grouped in `read_batch`. Group multi-step `ui_act` interactions in `run_batch`.
- **Credential, privacy, and protocol safety:** `browser_read_page` never reads cookies or storage and automatically redacts password/OTP inputs. Never log cookies, `Authorization` headers, `localStorage` tokens, or credential form values in CDP scripts, and bind `--remote-debugging-port` strictly to `127.0.0.1`.

## Workflow

1. **Read open macOS browser tabs (fastest path):**
   - Call `browser_read_page(list_tabs=true)` (never needs JavaScript) to discover open windows/tabs, or call `browser_read_page(format="markdown", selector="main")` directly.
   - Omit `browser` with `url_contains` or `title_contains` to automatically search across running permitted macOS browsers (frontmost first) without launching closed apps.
   - Paginate long pages via `offset` and `max_chars` (default `32000`, range `200..200000`) using returned `next_offset`.
2. **Inspect & act in the background via Accessibility (macOS & Windows, no CDP needed):**
   - Call `ui_inspect(app="Google Chrome", web_only=true, max_text_length=1000, max_nodes=500)` (or `role_root="AXWebArea"` / `"Document"` / `"web"`).
   - Interact using returned `sN:eM` refs via `ui_act(action="press"|"set_value"|"type"|"scroll", ref="s1:e12")`.
   - Use `ui_screenshot(window_id=..., annotate=true)` only when visual layout or custom Canvas elements need inspection.
3. **Full protocol control via CDP / Playwright:**
   - Check for an existing local CDP endpoint (`curl -fsS http://127.0.0.1:9222/json/version`), or launch an isolated debug profile (never point `--user-data-dir` at a live profile lock):
     ```bash
     # macOS:
     "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
       --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     # Linux:
     google-chrome --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     ```
   - Connect Playwright (`chromium.connectOverCDP('http://127.0.0.1:9222')`), prefer ARIA/role locators (`getByRole`, `getByLabel`, `getByPlaceholder`, `getByText`), and use protocol waits (`networkidle`, response URLs, locator visibility) rather than blind `sleep`.
4. **Debuggable Android WebViews via `adb` + CDP:**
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
| `browser_read_page` | Read full webpage text/markdown/HTML or list tabs on macOS | `browser` (optional), `list_tabs`, `window_index`, `tab_index`, `url_contains`, `title_contains`, `selector`, `format` (`text`\|`markdown`\|`html`), `max_chars`, `offset`, `include_links`. |
| `ui_inspect` (`web_only=true`) | Clickable webpage handles on macOS/Windows or when AppleScript JS is off | `app`/`window_id`, `web_only=true` (or `role_root="AXWebArea"`\|`"Document"`\|`"web"`), `max_text_length` (40–4000), `max_nodes` (up to 1000), `interactive_only`, `query`. Returns `web_url`, `web_title`, `root_bounds`, and `sN:eM` refs. |
| `ui_act` / `ui_screenshot` | Background webpage interaction or visual check without CDP | `action="press"\|"set_value"\|"type"\|"scroll"`, `ref="s1:e5"`, `annotate=true`. |
| `read_batch` / `run_batch` | Multi-step browser reads or interactions in one call | Combine `browser_read_page` + `ui_inspect` in `read_batch`; chain `ui_act` steps in `run_batch`. |
| CDP / Playwright (`127.0.0.1:9222`) | Complex SPAs, network/console logs, WebGL/Canvas, Android WebViews | `connectOverCDP`, `page.on('console')`, `page.on('requestfailed')`, `locator.screenshot(...)`, `Page.captureScreenshot`. |

## Scope Boundaries & Gotchas

- **macOS-only for `browser_read_page`:** Supported browsers are Google Chrome, Chrome Canary, Chromium, Safari, Safari Technology Preview, Arc, Brave Browser, Microsoft Edge, Vivaldi, Opera, and Orion. On Windows/Linux, use `ui_inspect(web_only=true)` or CDP instead.
- **Chrome/Safari AppleScript JS setting:** Chrome/Chromium requires `View > Developer > Allow JavaScript from Apple Events`; Safari uses `Develop > Allow JavaScript from Apple Events` (Safari plain `format="text"` falls back to native `tab.text()` if JS is off). `list_tabs=true` never executes JavaScript.
- **Internal browser URLs (`chrome://`, `about:`, `edge://`, `devtools://`):** AppleScript JavaScript cannot inspect internal pages; fall back to `ui_inspect` or `ui_screenshot`.
- **`--allow-app` & `--background-only`:** `browser_read_page` enforces `--allow-app`, never launches closed browsers, and is 100% background-only (works under `--background-only`).
- **Human-only gates:** Never bypass CAPTCHAs, MFA, or payment confirmation screens; pause and let the user complete authentication or payment directly.

## Examples

### Example 1: List Tabs & Read a Matching Tab in Background (`read_batch`)

```json
{
  "steps": [
    {"tool": "browser_read_page", "args_json": "{\"browser\":\"Google Chrome\",\"list_tabs\":true}"},
    {"tool": "browser_read_page", "args_json": "{\"url_contains\":\"github.com\",\"format\":\"markdown\",\"selector\":\"main\",\"include_links\":true,\"max_chars\":32000}"}
  ]
}
```

### Example 2: Inspect Interactive Webpage Controls Without CDP (`ui_inspect`)

```json
{
  "app": "Google Chrome",
  "web_only": true,
  "interactive_only": true,
  "max_text_length": 1000,
  "max_nodes": 500
}
```
