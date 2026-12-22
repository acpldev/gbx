---
name: gbx-chrome
description: Automate Chrome, Chromium, Electron webviews, and debuggable Android WebViews at the protocol and DOM level using Chrome DevTools Protocol (CDP), Playwright CLI, and adb port forwarding instead of brittle pixel clicking.
---

# GBX Chrome, Web & Android WebView Automation

Always prefer **DOM / ARIA / CDP protocol control** over OS-level screenshots and coordinate clicks when automating web pages, Electron apps, or debuggable Android WebViews.

## 1. Environment Check

```bash
# Check available browser automation CLIs
command -v playwright || npx --no-install playwright --version 2>/dev/null || true
command -v agent-browser || true
# Check if a local Chrome/Chromium/WebView CDP endpoint is already listening
curl -fsS http://127.0.0.1:9222/json/version 2>/dev/null || true
```

## 2. Tool Routing Decision Tree

### A. Quick Background Reading of Open macOS Browser Tabs (GBX `browser_read_page` MCP Tool)
When you only need to inspect open tabs or read rendered page content (`text`, `markdown`, `html`, optional CSS `selector`, `include_links`, pagination via `offset`/`max_chars`) from an existing macOS Chrome, Safari, Arc, Brave, Edge, Chromium, Vivaldi, Opera, or Orion window without launching a debug profile or stealing focus:
- List open tabs first (never requires JavaScript): `browser_read_page(browser="Google Chrome", list_tabs=true)`.
- Read the active or matched tab: `browser_read_page(browser="Google Chrome", format="markdown", selector="main")` or filter with `url_contains` / `title_contains`.
- Chrome/Chromium requires `View > Developer > Allow JavaScript from Apple Events`; Safari uses `Develop > Allow JavaScript from Apple Events` (and falls back to native tab text for plain `format="text"`). Password inputs are automatically redacted, and cookies/storage are never read.
- When AppleScript JavaScript is disabled or you also need clickable background Accessibility handles (`sN:eM`), use `ui_inspect(app="Google Chrome", web_only=true, max_text_length=1000, max_nodes=500)` to jump directly into the largest visible `AXWebArea` (macOS) / `Document` (Windows), skip browser chrome, and inspect `web_url`/`web_title`.

### B. Automated Web Tasks (Playwright / `agent-browser` / CDP)
1. **Use semantic ARIA/role locators** (`getByRole`, `getByLabel`, `getByPlaceholder`, `getByText`) instead of brittle CSS paths or XPath.
2. **Use protocol waits**, never blind `sleep`: wait for `networkidle`, specific response URLs, or target selector visibility/attachment.
3. **Connect to an existing authorized Chromium/Chrome session via CDP** (avoids re-logging in and runs cleanly alongside the user's work):
   - Launch an isolated debug profile when needed (never point `--user-data-dir` at a live profile lock):
     ```bash
     # macOS:
     "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
       --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     # Linux:
     google-chrome --remote-debugging-port=9222 --user-data-dir="$HOME/.cache/gbx-chrome-profile" &
     ```
   - Inspect open targets:
     ```bash
     curl -fsS http://127.0.0.1:9222/json/list
     ```
   - Attach Playwright to that live CDP endpoint:
     ```js
     const browser = await chromium.connectOverCDP('http://127.0.0.1:9222');
     ```

### C. Inspecting & Controlling Debuggable Android WebViews via CDP
When an Android debug APK renders UI inside a WebView (where `uiautomator` trees are sparse or slow), bridge its DevTools socket over `adb` and drive it with full DOM, Console, Network, and synthetic `PointerEvent`/`TouchEvent` precision:
```bash
# 1. Discover the WebView DevTools Unix socket on the connected Android device
adb -s <serial> shell grep -a webview_devtools_remote /proc/net/unix

# 2. Forward it to a local loopback port
adb -s <serial> forward tcp:9222 localabstract:webview_devtools_remote_<pid>

# 3. Inspect active WebView pages
curl -fsS http://127.0.0.1:9222/json/list
```
- Attach Playwright (`connectOverCDP('http://127.0.0.1:9222')`) or a small WebSocket CDP script to `webSocketDebuggerUrl` to inspect DOM, run `Runtime.evaluate`, capture console/network errors, or dispatch `Input.dispatchTouchEvent`.
- Release the forward when done: `adb -s <serial> forward --remove tcp:9222`.

### D. Debugging Console, Network & Screenshots
- Capture console errors (`page.on('console')`), failed requests (`page.on('requestfailed')`), and targeted element screenshots (`locator.screenshot(...)`) rather than guessing from full-screen captures.
- When a page is purely Canvas/WebGL with no DOM elements inside the canvas, combine CDP `Page.captureScreenshot` (lossless PNG) with exact DOM canvas bounding-box math (`canvas.getBoundingClientRect()`).

## 3. Guardrails
- Bind `--remote-debugging-port` strictly to `127.0.0.1` (default); never expose CDP on `0.0.0.0`.
- Never print, log, or commit cookies, `Authorization` headers, `localStorage` auth tokens, or credential form values.
- Never bypass CAPTCHAs, MFA, or payment confirmation screens; pause and let the user complete authentication or payment directly.
