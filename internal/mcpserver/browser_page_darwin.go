//go:build darwin

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/process"
)

const (
	browserPageScriptTimeout  = 15 * time.Second
	maxBrowserPageOutputBytes = 4 << 20  // 4 MiB stdout bound
	maxBrowserPageStderrBytes = 16 << 10 // 16 KiB stderr bound
)

type darwinBrowserPageBackend struct{}

func newDefaultBrowserPageBackend() BrowserPageBackend {
	return darwinBrowserPageBackend{}
}

type darwinBrowserPayload struct {
	Mode                  string              `json:"mode"`
	Candidates            []BrowserSpec       `json:"candidates"`
	Explicit              bool                `json:"explicit"`
	WindowID              int                 `json:"window_id"`
	BrowserWindowID       string              `json:"browser_window_id"`
	WindowIndex           int                 `json:"window_index"`
	TabID                 string              `json:"tab_id"`
	TabIndex              int                 `json:"tab_index"`
	URLContains           string              `json:"url_contains"`
	TitleContains         string              `json:"title_contains"`
	ExpectedURLContains   string              `json:"expected_url_contains"`
	ExpectedTitleContains string              `json:"expected_title_contains"`
	WindowHints           []BrowserWindowHint `json:"window_hints,omitempty"`
	Selector              string              `json:"selector"`
	Format                string              `json:"format"`
	IncludeLinks          bool                `json:"include_links"`
	ListTabs              bool                `json:"list_tabs"`
	MaxExtract            int                 `json:"max_extract_chars"`
	Script                string              `json:"script,omitempty"`
	MaxChars              int                 `json:"max_chars,omitempty"`
	TabAction             string              `json:"tab_action,omitempty"`
	URL                   string              `json:"url,omitempty"`
	Active                *bool               `json:"active,omitempty"`
	IgnoreCache           bool                `json:"ignore_cache,omitempty"`
}

type darwinBrowserEnvelope struct {
	OK              bool                `json:"ok"`
	ErrorCode       string              `json:"error_code"`
	Error           string              `json:"error"`
	Action          string              `json:"action"`
	Browser         string              `json:"browser"`
	BundleID        string              `json:"bundle_id"`
	WindowID        int                 `json:"window_id"`
	BrowserWindowID string              `json:"browser_window_id"`
	WindowIndex     int                 `json:"window_index"`
	TabID           string              `json:"tab_id"`
	TabIndex        int                 `json:"tab_index"`
	Active          *bool               `json:"active"`
	Closed          bool                `json:"closed"`
	Title           string              `json:"title"`
	URL             string              `json:"url"`
	Format          string              `json:"format"`
	Selector        string              `json:"selector"`
	MatchedCount    *int                `json:"matched_count"`
	Content         string              `json:"content"`
	SourceTruncated bool                `json:"source_truncated"`
	Links           []BrowserPageLink   `json:"links"`
	Windows         []BrowserWindowInfo `json:"windows"`
	Tabs            []BrowserTabInfo    `json:"tabs"`
	Fallback        string              `json:"fallback"`
	Hint            string              `json:"hint"`
	ResultType      string              `json:"result_type"`
	Value           any                 `json:"value"`
	Raw             string              `json:"raw"`
	TotalChars      int                 `json:"total_chars"`
	Truncated       bool                `json:"truncated"`
	Warning         string              `json:"warning"`
}

func runDarwinBrowserJXA(ctx context.Context, payload darwinBrowserPayload) (darwinBrowserEnvelope, error) {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return darwinBrowserEnvelope{}, err
	}

	execCtx, cancel := context.WithTimeout(ctx, browserPageScriptTimeout)
	defer cancel()

	cmd := exec.CommandContext(execCtx, "/usr/bin/osascript", "-l", "JavaScript", "-", string(payloadBytes))
	cmd.Stdin = strings.NewReader(darwinBrowserReadPageJXA)
	cmd.Env = commandEnv()
	process.ConfigureGroup(cmd)

	stdout := limitedBuffer{limit: maxBrowserPageOutputBytes}
	stderr := limitedBuffer{limit: maxBrowserPageStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return darwinBrowserEnvelope{}, fmt.Errorf("start macOS osascript browser backend: %w", err)
	}
	stopKill := context.AfterFunc(execCtx, func() {
		process.KillTree(cmd)
	})
	waitErr := cmd.Wait()
	stopKill()

	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return darwinBrowserEnvelope{}, fmt.Errorf("timed out after %s communicating with browser via AppleScript (check whether a browser dialog or macOS Automation prompt is waiting)", browserPageScriptTimeout)
	}
	if ctx.Err() != nil {
		return darwinBrowserEnvelope{}, ctx.Err()
	}

	rawOut := strings.TrimSpace(stdout.String())
	rawErr := strings.TrimSpace(stderr.String())
	if waitErr != nil && rawOut == "" {
		return darwinBrowserEnvelope{}, classifyRawOSAScriptError(rawErr, waitErr)
	}

	var env darwinBrowserEnvelope
	if err := json.Unmarshal([]byte(rawOut), &env); err != nil {
		if waitErr != nil {
			return darwinBrowserEnvelope{}, classifyRawOSAScriptError(rawErr, waitErr)
		}
		return darwinBrowserEnvelope{}, fmt.Errorf("decode AppleScript browser response: %w", err)
	}
	if !env.OK {
		return darwinBrowserEnvelope{}, formatBrowserPageBackendError(env.ErrorCode, env.Browser, env.URL, env.Error)
	}
	return env, nil
}

func (darwinBrowserPageBackend) ReadPage(ctx context.Context, req BrowserReadPageRequest) (BrowserReadPageResult, error) {
	payload := darwinBrowserPayload{
		Mode:                  "read",
		Candidates:            req.Candidates,
		Explicit:              req.Explicit,
		WindowID:              req.WindowID,
		BrowserWindowID:       req.BrowserWindowID,
		WindowIndex:           req.WindowIndex,
		TabID:                 req.TabID,
		TabIndex:              req.TabIndex,
		URLContains:           req.URLContains,
		TitleContains:         req.TitleContains,
		ExpectedURLContains:   req.ExpectedURLContains,
		ExpectedTitleContains: req.ExpectedTitleContains,
		WindowHints:           req.WindowHints,
		Selector:              req.Selector,
		Format:                req.Format,
		IncludeLinks:          req.IncludeLinks,
		ListTabs:              req.ListTabs,
		MaxExtract:            1000000,
	}
	env, err := runDarwinBrowserJXA(ctx, payload)
	if err != nil {
		return BrowserReadPageResult{}, err
	}

	res := BrowserReadPageResult{
		Backend:         "applescript",
		Browser:         env.Browser,
		BundleID:        env.BundleID,
		WindowID:        env.WindowID,
		BrowserWindowID: env.BrowserWindowID,
		WindowIndex:     env.WindowIndex,
		TabID:           env.TabID,
		TabIndex:        env.TabIndex,
		Active:          env.Active,
		Title:           env.Title,
		URL:             env.URL,
		Format:          env.Format,
		Selector:        env.Selector,
		MatchedCount:    env.MatchedCount,
		Content:         env.Content,
		SourceTruncated: env.SourceTruncated,
		Links:           env.Links,
		Windows:         env.Windows,
		Tabs:            env.Tabs,
		Fallback:        env.Fallback,
		Hint:            env.Hint,
	}
	if req.ListTabs && res.Tabs == nil {
		res.Tabs = []BrowserTabInfo{}
	}
	return res, nil
}

func (darwinBrowserPageBackend) EvalJS(ctx context.Context, req BrowserEvalRequest) (BrowserEvalResult, error) {
	payload := darwinBrowserPayload{
		Mode:                  "eval",
		Candidates:            req.Candidates,
		Explicit:              req.Explicit,
		WindowID:              req.WindowID,
		BrowserWindowID:       req.BrowserWindowID,
		WindowIndex:           req.WindowIndex,
		TabID:                 req.TabID,
		TabIndex:              req.TabIndex,
		URLContains:           req.URLContains,
		TitleContains:         req.TitleContains,
		ExpectedURLContains:   req.ExpectedURLContains,
		ExpectedTitleContains: req.ExpectedTitleContains,
		WindowHints:           req.WindowHints,
		Script:                req.Script,
		MaxChars:              req.MaxChars,
	}
	env, err := runDarwinBrowserJXA(ctx, payload)
	if err != nil {
		return BrowserEvalResult{}, err
	}

	active := false
	if env.Active != nil {
		active = *env.Active
	}
	return BrowserEvalResult{
		Backend:         "applescript",
		Browser:         env.Browser,
		BundleID:        env.BundleID,
		WindowID:        env.WindowID,
		BrowserWindowID: env.BrowserWindowID,
		WindowIndex:     env.WindowIndex,
		TabID:           env.TabID,
		TabIndex:        env.TabIndex,
		Active:          active,
		Title:           env.Title,
		URL:             env.URL,
		ResultType:      env.ResultType,
		Value:           env.Value,
		Raw:             env.Raw,
		TotalChars:      env.TotalChars,
		Truncated:       env.Truncated,
		Warning:         env.Warning,
		Hint:            env.Hint,
	}, nil
}

func (darwinBrowserPageBackend) TabAction(ctx context.Context, req BrowserTabRequest) (BrowserTabResult, error) {
	payload := darwinBrowserPayload{
		Mode:                  "tab",
		TabAction:             req.Action,
		URL:                   req.URL,
		Active:                req.Active,
		IgnoreCache:           req.IgnoreCache,
		Candidates:            req.Candidates,
		Explicit:              req.Explicit,
		WindowID:              req.WindowID,
		BrowserWindowID:       req.BrowserWindowID,
		WindowIndex:           req.WindowIndex,
		TabID:                 req.TabID,
		TabIndex:              req.TabIndex,
		URLContains:           req.URLContains,
		TitleContains:         req.TitleContains,
		ExpectedURLContains:   req.ExpectedURLContains,
		ExpectedTitleContains: req.ExpectedTitleContains,
		WindowHints:           req.WindowHints,
	}
	env, err := runDarwinBrowserJXA(ctx, payload)
	if err != nil {
		return BrowserTabResult{}, err
	}
	active := false
	if env.Active != nil {
		active = *env.Active
	}
	return BrowserTabResult{
		Action:          firstNonEmptyCUA(env.Action, req.Action),
		Backend:         "applescript",
		Browser:         env.Browser,
		BundleID:        env.BundleID,
		WindowID:        env.WindowID,
		BrowserWindowID: env.BrowserWindowID,
		WindowIndex:     env.WindowIndex,
		TabID:           env.TabID,
		TabIndex:        env.TabIndex,
		Active:          active,
		Closed:          env.Closed,
		Title:           env.Title,
		URL:             env.URL,
		Warning:         env.Warning,
		Hint:            env.Hint,
	}, nil
}

func classifyRawOSAScriptError(stderr string, runErr error) error {
	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "-1743") || strings.Contains(lower, "not authorized to send apple events") {
		return formatBrowserPageBackendError("automation_denied", "", "", stderr)
	}
	if strings.Contains(lower, "javascript through applescript") || strings.Contains(lower, "allow javascript from apple events") {
		if strings.Contains(lower, "safari") || strings.Contains(lower, "develop") {
			return formatBrowserPageBackendError("js_disabled_safari", "Safari", "", stderr)
		}
		return formatBrowserPageBackendError("js_disabled_chromium", "Chrome", "", stderr)
	}
	if stderr != "" {
		return fmt.Errorf("macOS AppleScript error: %s", stderr)
	}
	return fmt.Errorf("macOS AppleScript failed: %w", runErr)
}

const darwinBrowserReadPageJXA = `
ObjC.import("AppKit");
ObjC.import("CoreGraphics");

function fail(code, browser, url, msg) {
  return JSON.stringify({
    ok: false,
    error_code: code || "error",
    browser: browser || "",
    url: url || "",
    error: String(msg || "unknown error")
  });
}

function isAutomationDenied(msg) {
  const s = String(msg || "").toLowerCase();
  return s.indexOf("-1743") !== -1 || s.indexOf("not authorized") !== -1;
}

function isJSDisabled(msg, family) {
  const s = String(msg || "").toLowerCase();
  if (family === "safari") {
    return s.indexOf("allow javascript from apple events") !== -1 || s.indexOf("develop") !== -1;
  }
  return s.indexOf("javascript through applescript") !== -1 ||
    s.indexOf("allow javascript from apple events") !== -1 ||
    (s.indexOf("turned off") !== -1 && s.indexOf("javascript") !== -1);
}

function isInternalURL(url) {
  const u = String(url || "").trim().toLowerCase();
  return u.startsWith("chrome://") ||
    u.startsWith("chrome-extension://") ||
    u.startsWith("devtools://") ||
    u.startsWith("edge://") ||
    u.startsWith("brave://") ||
    u.startsWith("vivaldi://") ||
    u.startsWith("arc://") ||
    u.startsWith("opera://") ||
    u.startsWith("about:") ||
    u.startsWith("safari-resource:") ||
    u.startsWith("favorites://") ||
    u.startsWith("bookmarks://");
}

function safeStr(fn) {
  try {
    const v = fn();
    return v == null ? "" : String(v);
  } catch (e) {
    return "";
  }
}

function getTabTitle(tab, family) {
  if (family === "safari") {
    return safeStr(() => tab.name());
  }
  return safeStr(() => tab.title());
}

function getTabURL(tab) {
  return safeStr(() => tab.url());
}

function getTabID(tab, family) {
  if (family === "safari") {
    return "";
  }
  return safeStr(() => tab.id()).trim();
}

function getWindowIDStr(win) {
  return safeStr(() => win.id()).trim();
}

function normalizeASBounds(raw) {
  if (!raw) return null;
  if (Array.isArray(raw) && raw.length === 4) {
    const left = Number(raw[0]);
    const top = Number(raw[1]);
    const right = Number(raw[2]);
    const bottom = Number(raw[3]);
    if (isFinite(left) && isFinite(top) && isFinite(right) && isFinite(bottom) && right > left && bottom > top) {
      return { x: left, y: top, width: right - left, height: bottom - top };
    }
    return null;
  }
  if (typeof raw === "object") {
    if (raw.origin && raw.size) {
      const x = Number(raw.origin.x);
      const y = Number(raw.origin.y);
      const w = Number(raw.size.width);
      const h = Number(raw.size.height);
      if (isFinite(x) && isFinite(y) && isFinite(w) && isFinite(h) && w > 0 && h > 0) {
        return { x: x, y: y, width: w, height: h };
      }
    }
    const x = Number(raw.x !== undefined ? raw.x : raw.X);
    const y = Number(raw.y !== undefined ? raw.y : raw.Y);
    const w = Number(raw.width !== undefined ? raw.width : raw.Width);
    const h = Number(raw.height !== undefined ? raw.height : raw.Height);
    if (isFinite(x) && isFinite(y) && isFinite(w) && isFinite(h) && w > 0 && h > 0) {
      return { x: x, y: y, width: w, height: h };
    }
  }
  return null;
}

function getWindowBounds(win) {
  try {
    return normalizeASBounds(win.bounds());
  } catch (e) {
    return null;
  }
}

function getActiveTabIndex(win, tabs, family) {
  if (family === "safari") {
    try {
      const cur = win.currentTab();
      if (cur) {
        const idx = cur.index();
        if (typeof idx === "number" && idx >= 1 && idx <= tabs.length) {
          return idx;
        }
      }
    } catch (e) {}
    return tabs.length > 0 ? 1 : 0;
  }
  try {
    const idx = win.activeTabIndex();
    if (typeof idx === "number" && idx >= 1 && idx <= tabs.length) {
      return idx;
    }
  } catch (e) {}
  try {
    const active = win.activeTab();
    if (active) {
      const activeID = safeStr(() => active.id());
      if (activeID) {
        for (let i = 0; i < tabs.length; i++) {
          if (safeStr(() => tabs[i].id()) === activeID) {
            return i + 1;
          }
        }
      }
      const activeURL = getTabURL(active);
      const activeTitle = getTabTitle(active, family);
      for (let i = 0; i < tabs.length; i++) {
        if (getTabURL(tabs[i]) === activeURL && getTabTitle(tabs[i], family) === activeTitle) {
          return i + 1;
        }
      }
    }
  } catch (e) {}
  return tabs.length > 0 ? 1 : 0;
}

function getRunningBrowserInfo() {
  const ws = $.NSWorkspace.sharedWorkspace;
  const front = ws.frontmostApplication;
  const frontRaw = front ? ObjC.unwrap(front.bundleIdentifier) : "";
  const frontBID = typeof frontRaw === "string" ? frontRaw.toLowerCase() : "";
  const running = ws.runningApplications;
  const runningSet = {};
  const pidToApp = {};
  for (let i = 0; i < running.count; i++) {
    const app = running.objectAtIndex(i);
    const bid = ObjC.unwrap(app.bundleIdentifier);
    const name = ObjC.unwrap(app.localizedName);
    const pid = Number(app.processIdentifier);
    const bidStr = typeof bid === "string" ? bid : "";
    const nameStr = typeof name === "string" ? name : "";
    if (bidStr) {
      runningSet[bidStr.toLowerCase()] = true;
    }
    if (pid > 0) {
      pidToApp[pid] = {
        bundle_id: bidStr,
        app_name: nameStr
      };
    }
  }
  return { frontBID, runningSet, pidToApp };
}

function collectCGWindowMap(pidToApp, fallbackHints) {
  const byWindowID = {};
  const byBundleID = {};
  let zOrder = 0;

  try {
    const raw = $.CGWindowListCopyWindowInfo($.kCGWindowListOptionAll | $.kCGWindowListExcludeDesktopElements, $.kCGNullWindowID);
    if (raw) {
      const arr = ObjC.castRefToObject(raw);
      const list = ObjC.deepUnwrap(arr);
      if (Array.isArray(list)) {
        for (let i = 0; i < list.length; i++) {
          const item = list[i];
          if (!item) continue;
          const layer = Number(item.kCGWindowLayer || 0);
          if (layer !== 0) continue;
          const alpha = item.kCGWindowAlpha !== undefined ? Number(item.kCGWindowAlpha) : 1;
          if (alpha <= 0) continue;
          const wid = Number(item.kCGWindowNumber || 0);
          if (!(wid > 0)) continue;
          const bounds = normalizeASBounds(item.kCGWindowBounds);
          if (!bounds || bounds.width < 50 || bounds.height < 50) continue;
          const pid = Number(item.kCGWindowOwnerPID || 0);
          const appMeta = (pidToApp && pidToApp[pid]) || {};
          const bundleID = String(appMeta.bundle_id || "");
          const appName = String(appMeta.app_name || item.kCGWindowOwnerName || "");
          const title = String(item.kCGWindowName || "");
          const entry = {
            window_id: wid,
            pid: pid,
            bundle_id: bundleID,
            app: appName,
            title: title,
            bounds: bounds,
            z_order: zOrder++,
            is_on_screen: !!item.kCGWindowIsOnscreen
          };
          byWindowID[wid] = entry;
          if (bundleID) {
            const key = bundleID.toLowerCase();
            if (!byBundleID[key]) byBundleID[key] = [];
            byBundleID[key].push(entry);
          }
        }
      }
    }
  } catch (e) {}

  if (Array.isArray(fallbackHints)) {
    for (let i = 0; i < fallbackHints.length; i++) {
      const h = fallbackHints[i];
      if (!h || !(Number(h.window_id) > 0)) continue;
      const wid = Number(h.window_id);
      if (byWindowID[wid]) continue;
      const bundleID = String(h.bundle_id || "");
      const entry = {
        window_id: wid,
        pid: 0,
        bundle_id: bundleID,
        app: String(h.app || ""),
        title: String(h.title || ""),
        bounds: normalizeASBounds(h.bounds),
        z_order: typeof h.z_order === "number" ? h.z_order : (10000 + i),
        is_on_screen: true
      };
      byWindowID[wid] = entry;
      if (bundleID) {
        const key = bundleID.toLowerCase();
        if (!byBundleID[key]) byBundleID[key] = [];
        byBundleID[key].push(entry);
      }
    }
  }

  for (const key in byBundleID) {
    if (Object.prototype.hasOwnProperty.call(byBundleID, key)) {
      byBundleID[key].sort(function(a, b) {
        return (a.z_order || 0) - (b.z_order || 0);
      });
    }
  }

  return { byWindowID: byWindowID, byBundleID: byBundleID };
}

function normalizeBrowserTitleForMatch(raw, browserName) {
  let s = String(raw || "").trim().toLowerCase();
  if (!s) return "";
  const bn = String(browserName || "").trim().toLowerCase();
  if (bn) {
    const marker = " - " + bn;
    const idx = s.lastIndexOf(marker);
    if (idx > 0) {
      s = s.slice(0, idx).trim();
    }
  }
  return s;
}

function correlateBrowserWindows(asWindows, family, browserName, cgWindows) {
  if (!Array.isArray(asWindows) || asWindows.length === 0) return;
  if (!Array.isArray(cgWindows) || cgWindows.length === 0) return;

  const matchedAS = {};
  const matchedCG = {};

  // Pass 1: exact window_id match (Safari & AppKit windows expose NSWindow.windowNumber === CGWindowID).
  if (family === "safari") {
    for (let i = 0; i < asWindows.length; i++) {
      const asID = Number(asWindows[i].browserWindowID);
      if (!(asID > 0)) continue;
      for (let j = 0; j < cgWindows.length; j++) {
        if (matchedCG[j]) continue;
        if (Number(cgWindows[j].window_id) === asID) {
          asWindows[i].windowID = Number(cgWindows[j].window_id);
          matchedAS[i] = true;
          matchedCG[j] = true;
          break;
        }
      }
    }
  }

  // Pass 2: scored 1-to-1 bijection over bounds, normalized title/active-tab title, and relative z-order.
  const pairs = [];
  for (let i = 0; i < asWindows.length; i++) {
    if (matchedAS[i]) continue;
    const aw = asWindows[i];
    const asTitle = normalizeBrowserTitleForMatch(aw.title || aw.activeTabTitle || "", browserName);
    const asTabTitle = normalizeBrowserTitleForMatch(aw.activeTabTitle || "", browserName);
    for (let j = 0; j < cgWindows.length; j++) {
      if (matchedCG[j]) continue;
      const cw = cgWindows[j];
      let score = 0;
      let hasBoundsSignal = false;
      let hasTitleSignal = false;

      if (aw.bounds && cw.bounds) {
        const dx = Math.abs(aw.bounds.x - cw.bounds.x);
        const dy = Math.abs(aw.bounds.y - cw.bounds.y);
        const dw = Math.abs(aw.bounds.width - cw.bounds.width);
        const dh = Math.abs(aw.bounds.height - cw.bounds.height);
        const maxDiff = Math.max(dx, dy, dw, dh);
        if (maxDiff <= 2) {
          score += 1000 - maxDiff * 5;
          hasBoundsSignal = true;
        } else if (maxDiff <= 12) {
          score += 700 - maxDiff * 10;
          hasBoundsSignal = true;
        } else if (maxDiff <= 35) {
          score += 320 - maxDiff * 5;
          hasBoundsSignal = true;
        } else {
          score -= 250;
        }
      }

      const cgTitle = normalizeBrowserTitleForMatch(cw.title || "", browserName);
      if (cgTitle) {
        if ((asTitle && cgTitle === asTitle) || (asTabTitle && cgTitle === asTabTitle)) {
          score += 500;
          hasTitleSignal = true;
        } else if (
          (asTitle && (cgTitle.indexOf(asTitle) === 0 || asTitle.indexOf(cgTitle) === 0)) ||
          (asTabTitle && (cgTitle.indexOf(asTabTitle) === 0 || asTabTitle.indexOf(cgTitle) === 0))
        ) {
          score += 380;
          hasTitleSignal = true;
        } else if (
          (asTitle && asTitle.length >= 4 && cgTitle.indexOf(asTitle) !== -1) ||
          (asTabTitle && asTabTitle.length >= 4 && cgTitle.indexOf(asTabTitle) !== -1)
        ) {
          score += 180;
          hasTitleSignal = true;
        }
      }

      const rankDiff = Math.abs(i - j);
      score += Math.max(0, 40 - rankDiff * 10);

      if ((hasBoundsSignal || hasTitleSignal) && score >= 260) {
        pairs.push({ i: i, j: j, score: score });
      }
    }
  }

  pairs.sort(function(a, b) {
    if (b.score !== a.score) return b.score - a.score;
    if (a.i !== b.i) return a.i - b.i;
    return a.j - b.j;
  });

  for (let k = 0; k < pairs.length; k++) {
    const p = pairs[k];
    if (matchedAS[p.i] || matchedCG[p.j]) continue;
    asWindows[p.i].windowID = Number(cgWindows[p.j].window_id);
    matchedAS[p.i] = true;
    matchedCG[p.j] = true;
  }

  // Pass 3: if exactly one browser window and one CGWindow remain unmatched and
  // bounds are absent or compatible, pair them directly.
  const remAS = [];
  const remCG = [];
  for (let i = 0; i < asWindows.length; i++) {
    if (!matchedAS[i]) remAS.push(i);
  }
  for (let j = 0; j < cgWindows.length; j++) {
    if (!matchedCG[j]) remCG.push(j);
  }
  if (remAS.length === 1 && remCG.length === 1 && asWindows.length === 1 && cgWindows.length === 1) {
    const aw = asWindows[remAS[0]];
    const cw = cgWindows[remCG[0]];
    let ok = true;
    if (aw.bounds && cw.bounds) {
      const maxDiff = Math.max(
        Math.abs(aw.bounds.x - cw.bounds.x),
        Math.abs(aw.bounds.y - cw.bounds.y),
        Math.abs(aw.bounds.width - cw.bounds.width),
        Math.abs(aw.bounds.height - cw.bounds.height)
      );
      if (maxDiff > 120) ok = false;
    }
    if (ok) {
      aw.windowID = Number(cw.window_id);
    }
  }
}

function buildInPageExtractJS(opts) {
  const optsJSON = JSON.stringify(opts);
  return "(function(opts){" +
    "try{" +
      "function isSensitive(el){" +
        "if(!el||el.nodeType!==1)return false;" +
        "var tag=(el.tagName||'').toUpperCase();" +
        "if(tag!=='INPUT')return false;" +
        "var t=String(el.getAttribute('type')||el.type||'').toLowerCase();" +
        "if(t==='password')return true;" +
        "var ac=String(el.getAttribute('autocomplete')||'').toLowerCase();" +
        "return /(password|one-time-code|cc-number|cc-csc)/.test(ac);" +
      "}" +
      "function isHidden(el){" +
        "if(!el||el.nodeType!==1)return false;" +
        "if(el.hidden||el.getAttribute('aria-hidden')==='true')return true;" +
        "try{" +
          "var cs=window.getComputedStyle(el);" +
          "if(cs&&(cs.display==='none'||cs.visibility==='hidden'))return true;" +
        "}catch(e){}" +
        "return false;" +
      "}" +
      "var roots=[];" +
      "var matchedCount=null;" +
      "if(opts.selector){" +
        "try{roots=Array.prototype.slice.call(document.querySelectorAll(opts.selector));}" +
        "catch(selErr){return JSON.stringify({selector_error:String(selErr&&selErr.message||selErr)});}" +
        "matchedCount=roots.length;" +
        "if(roots.length===0){return JSON.stringify({content:'',matched_count:0,links:[],source_truncated:false});}" +
      "}else{" +
        "if(opts.format==='html'&&document.documentElement){roots=[document.documentElement];}" +
        "else if(document.body){roots=[document.body];}" +
        "else if(document.documentElement){roots=[document.documentElement];}" +
      "}" +
      "function cleanText(s){" +
        "return String(s||'').replace(/\\r\\n?/g,'\\n').replace(/[ \\t]+\\n/g,'\\n').replace(/\\n{3,}/g,'\\n\\n').trim();" +
      "}" +
      "function toMarkdown(root){" +
        "var skipTags={SCRIPT:1,STYLE:1,NOSCRIPT:1,TEMPLATE:1,SVG:1,IFRAME:1,OBJECT:1,EMBED:1};" +
        "var blockTags={P:1,DIV:1,SECTION:1,ARTICLE:1,MAIN:1,HEADER:1,FOOTER:1,ASIDE:1,NAV:1,FIGURE:1,FIGCAPTION:1,ADDRESS:1,DL:1,DT:1,DD:1};" +
        "var parts=[];" +
        "function walk(node,listDepth){" +
          "if(!node)return;" +
          "if(node.nodeType===3){" +
            "var txt=String(node.nodeValue||'').replace(/\\s+/g,' ');" +
            "if(txt)parts.push(txt);" +
            "return;" +
          "}" +
          "if(node.nodeType!==1)return;" +
          "var tag=(node.tagName||'').toUpperCase();" +
          "if(skipTags[tag]||isHidden(node))return;" +
          "if(isSensitive(node)){parts.push('[REDACTED]');return;}" +
          "if(tag==='BR'){parts.push('\\n');return;}" +
          "if(tag==='HR'){parts.push('\\n\\n---\\n\\n');return;}" +
          "if(/^H[1-6]$/.test(tag)){" +
            "var lvl=parseInt(tag.charAt(1),10);" +
            "var hTxt=cleanText(node.innerText||node.textContent||'').replace(/\\n+/g,' ');" +
            "if(hTxt){parts.push('\\n\\n'+'#'.repeat(lvl)+' '+hTxt+'\\n\\n');}" +
            "return;" +
          "}" +
          "if(tag==='PRE'){" +
            "var codeTxt=String(node.innerText||node.textContent||'').replace(/\\r\\n?/g,'\\n').replace(/^\\n+|\\n+$/g,'');" +
            "var fence=String.fromCharCode(96,96,96);" +
            "if(codeTxt){parts.push('\\n\\n'+fence+'\\n'+codeTxt+'\\n'+fence+'\\n\\n');}" +
            "return;" +
          "}" +
          "if(tag==='CODE'){" +
            "var inlineTxt=String(node.textContent||'').trim();" +
            "var tick=String.fromCharCode(96);" +
            "if(inlineTxt){parts.push(tick+inlineTxt+tick);}" +
            "return;" +
          "}" +
          "if(tag==='A'){" +
            "var label=cleanText(node.innerText||node.textContent||'').replace(/\\n+/g,' ');" +
            "var href=String(node.href||node.getAttribute('href')||'').trim();" +
            "var lowerHref=href.toLowerCase();" +
            "if(href&&!lowerHref.startsWith('javascript:')&&!lowerHref.startsWith('data:')){" +
              "parts.push(label?('['+label+']('+href+')'):href);" +
            "}else if(label){parts.push(label);}" +
            "return;" +
          "}" +
          "if(tag==='IMG'){" +
            "var alt=String(node.getAttribute('alt')||'').trim();" +
            "if(alt){parts.push('['+alt+']');}" +
            "return;" +
          "}" +
          "if(tag==='BLOCKQUOTE'){" +
            "var bq=cleanText(node.innerText||node.textContent||'');" +
            "if(bq){parts.push('\\n\\n'+bq.split('\\n').map(function(l){return '> '+l;}).join('\\n')+'\\n\\n');}" +
            "return;" +
          "}" +
          "if(tag==='TABLE'){" +
            "var rows=node.querySelectorAll('tr');" +
            "if(rows&&rows.length>0){" +
              "var lines=[];" +
              "for(var r=0;r<rows.length;r++){" +
                "var cells=rows[r].querySelectorAll('th,td');" +
                "if(!cells||cells.length===0)continue;" +
                "var vals=[];" +
                "for(var c=0;c<cells.length;c++){" +
                  "vals.push(cleanText(cells[c].innerText||cells[c].textContent||'').replace(/\\n+/g,' ').replace(/\\|/g,'\\\\|'));" +
                "}" +
                "lines.push('| '+vals.join(' | ')+' |');" +
                "if(lines.length===1){lines.push('| '+vals.map(function(){return '---';}).join(' | ')+' |');}" +
              "}" +
              "if(lines.length>0){parts.push('\\n\\n'+lines.join('\\n')+'\\n\\n');return;}" +
            "}" +
          "}" +
          "if(tag==='UL'||tag==='OL'){" +
            "parts.push('\\n');" +
            "var idx=0;" +
            "for(var ch=node.firstChild;ch;ch=ch.nextSibling){" +
              "if(ch.nodeType===1&&(ch.tagName||'').toUpperCase()==='LI'&&!isHidden(ch)){" +
                "idx++;" +
                "var prefix='  '.repeat(listDepth)+(tag==='OL'?(idx+'. '):'- ');" +
                "parts.push('\\n'+prefix);" +
                "for(var gc=ch.firstChild;gc;gc=gc.nextSibling){walk(gc,listDepth+1);}" +
              "}" +
            "}" +
            "parts.push('\\n\\n');" +
            "return;" +
          "}" +
          "if(blockTags[tag])parts.push('\\n\\n');" +
          "for(var child=node.firstChild;child;child=child.nextSibling){walk(child,listDepth);}" +
          "if(blockTags[tag])parts.push('\\n\\n');" +
        "}" +
        "walk(root,0);" +
        "return cleanText(parts.join(''));" +
      "}" +
      "function extractTextNode(el){" +
        "if(isSensitive(el))return '[REDACTED]';" +
        "var tag=(el.tagName||'').toUpperCase();" +
        "if(tag==='INPUT'||tag==='TEXTAREA'){return String(el.value||'');}" +
        "return cleanText(el.innerText||el.textContent||'');" +
      "}" +
      "function extractSanitizedHTML(el){" +
        "var clone=el.cloneNode(true);" +
        "if(isSensitive(clone)){" +
          "if(clone.hasAttribute('value')||el.value){clone.setAttribute('value','[REDACTED]');}" +
          "else{clone.removeAttribute('value');}" +
        "}" +
        "if(clone.querySelectorAll){" +
          "var inputs=clone.querySelectorAll('input');" +
          "for(var i=0;i<inputs.length;i++){" +
            "if(isSensitive(inputs[i])){" +
              "if(inputs[i].hasAttribute('value')||inputs[i].value){inputs[i].setAttribute('value','[REDACTED]');}" +
              "else{inputs[i].removeAttribute('value');}" +
            "}" +
          "}" +
        "}" +
        "return String(clone.outerHTML||'');" +
      "}" +
      "var chunks=[];" +
      "for(var r=0;r<roots.length;r++){" +
        "var piece='';" +
        "if(opts.format==='html'){piece=extractSanitizedHTML(roots[r]);}" +
        "else if(opts.format==='markdown'){piece=toMarkdown(roots[r]);}" +
        "else{piece=extractTextNode(roots[r]);}" +
        "if(piece)chunks.push(piece);" +
      "}" +
      "var content=chunks.join(opts.format==='html'?'\\n':'\\n\\n');" +
      "var sourceTruncated=false;" +
      "var limit=opts.max_extract_chars||1000000;" +
      "if(content.length>limit){content=content.slice(0,limit);sourceTruncated=true;}" +
      "var links=[];" +
      "if(opts.include_links){" +
        "var seen={};" +
        "for(var k=0;k<roots.length&&links.length<100;k++){" +
          "var anchors=roots[k].querySelectorAll?roots[k].querySelectorAll('a[href]'):[];" +
          "for(var a=0;a<anchors.length&&links.length<100;a++){" +
            "var anchor=anchors[a];" +
            "var href=String(anchor.href||anchor.getAttribute('href')||'').trim();" +
            "var lh=href.toLowerCase();" +
            "if(!href||lh.startsWith('javascript:')||lh.startsWith('data:')||seen[href])continue;" +
            "seen[href]=true;" +
            "var txt=cleanText(anchor.innerText||anchor.textContent||'').replace(/\\n+/g,' ').slice(0,200);" +
            "links.push({text:txt,href:href});" +
          "}" +
        "}" +
      "}" +
      "return JSON.stringify({content:content,matched_count:matchedCount,links:links,source_truncated:sourceTruncated});" +
    "}catch(e){" +
      "return JSON.stringify({extract_error:String(e&&e.message||e)});" +
    "}" +
  "})(" + optsJSON + ")";
}

function prepareEvalScript(userScript, maxChars) {
  const src = String(userScript || "").trim();
  if (!src) {
    return { error: "syntax_error", detail: "script is empty" };
  }
  let innerFn = "";
  try {
    new Function("return (\n" + src + "\n)");
    innerFn = "function(){return (\n" + src + "\n);}";
  } catch (exprErr) {
    try {
      new Function(src);
      innerFn = "function(){\n" + src + "\n}";
    } catch (bodyErr) {
      return { error: "syntax_error", detail: String(bodyErr && bodyErr.message || bodyErr) };
    }
  }

  const limit = (typeof maxChars === "number" && maxChars > 0) ? maxChars : 32000;
  const code =
    "(function(__limit){" +
      "function __cloneSafe(v,depth,seen){" +
        "if(v===undefined)return undefined;" +
        "if(v===null||typeof v==='boolean'||typeof v==='string')return v;" +
        "if(typeof v==='number'){return isFinite(v)?v:String(v);}" +
        "if(typeof v==='bigint'){return String(v);}" +
        "if(typeof v==='symbol'||typeof v==='function'){return String(v);}" +
        "if(depth>8)return '[MaxDepth]';" +
        "if(seen.indexOf(v)!==-1)return '[Circular]';" +
        "if(v instanceof Error){return {name:String(v.name||'Error'),message:String(v.message||''),stack:String(v.stack||'').slice(0,1000)};}" +
        "if(typeof v.nodeType==='number'&&v.nodeType===1){" +
          "var txt=String(v.innerText||v.textContent||'').trim().slice(0,200);" +
          "return {nodeType:1,tagName:String(v.tagName||''),id:String(v.id||''),className:typeof v.className==='string'?v.className:'',text:txt};" +
        "}" +
        "seen.push(v);" +
        "if(Array.isArray(v)){" +
          "var arr=[];" +
          "var cap=Math.min(v.length,500);" +
          "for(var i=0;i<cap;i++){arr.push(__cloneSafe(v[i],depth+1,seen));}" +
          "if(v.length>cap)arr.push('...('+(v.length-cap)+' more items)');" +
          "seen.pop();" +
          "return arr;" +
        "}" +
        "var out={};" +
        "var keys=Object.keys(v);" +
        "var kcap=Math.min(keys.length,200);" +
        "for(var j=0;j<kcap;j++){var k=keys[j];try{out[k]=__cloneSafe(v[k],depth+1,seen);}catch(ke){out[k]='[Unreadable]';}}" +
        "if(keys.length>kcap)out.__truncated_keys=keys.length-kcap;" +
        "seen.pop();" +
        "return out;" +
      "}" +
      "try{" +
        "var __res=(" + innerFn + ")();" +
        "if(__res===undefined){return JSON.stringify({result_type:'undefined',total_chars:0,truncated:false});}" +
        "if(__res&&(typeof __res==='object'||typeof __res==='function')&&typeof __res.then==='function'){" +
          "return JSON.stringify({result_type:'promise',total_chars:0,truncated:false,hint:'AppleScript JavaScript execution is synchronous and cannot await Promises; return synchronous DOM/state values instead'});" +
        "}" +
        "var __rt=__res===null?'null':(Array.isArray(__res)?'array':typeof __res);" +
        "var __safe=__cloneSafe(__res,0,[]);" +
        "var __ser=JSON.stringify(__safe);" +
        "if(__ser===undefined){return JSON.stringify({result_type:'undefined',total_chars:0,truncated:false});}" +
        "if(__ser.length>__limit){" +
          "return JSON.stringify({result_type:__rt,raw:__ser.slice(0,__limit),total_chars:__ser.length,truncated:true});" +
        "}" +
        "return JSON.stringify({result_type:__rt,value:__safe,total_chars:__ser.length,truncated:false});" +
      "}catch(e){" +
        "var __name=String(e&&e.name||'Error');" +
        "var __msg=String(e&&e.message||e);" +
        "return JSON.stringify({eval_error:__name+': '+__msg});" +
      "}" +
    "})(" + JSON.stringify(limit) + ")";
  return { code: code };
}

function collectWindowsWithTabs(app, family, browserName, cgWindows) {
  const wins = app.windows();
  const out = [];
  for (let i = 0; i < wins.length; i++) {
    let tabs = [];
    try {
      tabs = wins[i].tabs();
    } catch (e) {
      tabs = [];
    }
    if (tabs && tabs.length > 0) {
      const activeIdx = getActiveTabIndex(wins[i], tabs, family);
      const tabEntries = [];
      let activeTabTitle = "";
      let activeTabID = "";
      for (let ti = 0; ti < tabs.length; ti++) {
        const t = tabs[ti];
        const tURL = getTabURL(t);
        const tTitle = getTabTitle(t, family);
        const tID = getTabID(t, family);
        const isAct = (ti + 1) === activeIdx;
        if (isAct) {
          activeTabTitle = tTitle;
          activeTabID = tID;
        }
        tabEntries.push({
          tab: t,
          tabIndex: ti + 1,
          tabID: tID,
          active: isAct,
          title: tTitle,
          url: tURL
        });
      }
      const winTitle = safeStr(() => wins[i].name()) || activeTabTitle;
      out.push({
        windowIndex: i + 1,
        windowID: 0,
        browserWindowID: getWindowIDStr(wins[i]),
        title: winTitle,
        activeTabTitle: activeTabTitle,
        activeTabIndex: activeIdx,
        activeTabID: activeTabID,
        bounds: getWindowBounds(wins[i]),
        win: wins[i],
        tabs: tabEntries
      });
    }
  }
  correlateBrowserWindows(out, family, browserName, cgWindows || []);
  return { totalWindows: wins.length, list: out };
}

function formatTabProvenance(wObj, tObj) {
  const parts = [];
  if (wObj.windowID > 0) parts.push("window_id=" + wObj.windowID);
  if (wObj.browserWindowID) parts.push('browser_window_id="' + wObj.browserWindowID + '"');
  if (tObj.tabID) parts.push('tab_id="' + tObj.tabID + '"');
  parts.push("window_index=" + wObj.windowIndex);
  parts.push("tab_index=" + tObj.tabIndex);
  return parts.join(", ");
}

function openBrowserApplication(bundleID) {
  return Application(bundleID);
}

function run(argv) {
  let req;
  try {
    req = JSON.parse(argv[0]);
  } catch (e) {
    return fail("invalid_request", "", "", "invalid JSON payload: " + e.message);
  }

  const mode = req.mode === "eval" ? "eval" : (req.mode === "tab" ? "tab" : "read");
  const tabAction = String(req.tab_action || "").toLowerCase();
  let preparedEval = null;
  if (mode === "eval") {
    preparedEval = prepareEvalScript(req.script, req.max_chars);
    if (preparedEval.error) {
      return fail(preparedEval.error, "", "", preparedEval.detail);
    }
  }

  const candidates = Array.isArray(req.candidates) ? req.candidates : [];
  if (candidates.length === 0) {
    return fail("no_browser_running", "", "", "no browser candidates provided");
  }

  const { frontBID, runningSet, pidToApp } = getRunningBrowserInfo();
  const cgInfo = collectCGWindowMap(pidToApp, req.window_hints);

  let effectiveCandidates = candidates.slice();
  let explicit = !!req.explicit;

  if (req.window_id > 0) {
    const cgWin = cgInfo.byWindowID[req.window_id];
    if (!cgWin) {
      return fail("window_not_found", "", "", "window_id " + req.window_id + " not found among open macOS windows; call ui_list_windows or browser_read_page(list_tabs=true) to refresh");
    }
    const ownerBID = String(cgWin.bundle_id || "").toLowerCase();
    let matchedSpec = null;
    for (let i = 0; i < effectiveCandidates.length; i++) {
      if (String(effectiveCandidates[i].bundle_id || "").toLowerCase() === ownerBID) {
        matchedSpec = effectiveCandidates[i];
        break;
      }
    }
    if (!matchedSpec) {
      const ownerDesc = (cgWin.app || "unknown app") + (cgWin.bundle_id ? " (" + cgWin.bundle_id + ")" : "");
      return fail("window_not_permitted", "", "", "window_id " + req.window_id + " belongs to " + ownerDesc + ", which is not a permitted supported browser");
    }
    effectiveCandidates = [matchedSpec];
    explicit = true;
  }

  const runningCandidates = [];
  for (let i = 0; i < effectiveCandidates.length; i++) {
    const c = effectiveCandidates[i];
    if (runningSet[String(c.bundle_id || "").toLowerCase()]) {
      runningCandidates.push(c);
    }
  }
  if (runningCandidates.length === 0) {
    if (explicit) {
      return fail("not_running", effectiveCandidates[0].app_name, "", effectiveCandidates[0].app_name + " is not running");
    }
    return fail("no_browser_running", "", "", "no running supported macOS browser found");
  }

  runningCandidates.sort(function(a, b) {
    const aFront = String(a.bundle_id || "").toLowerCase() === frontBID ? 0 : 1;
    const bFront = String(b.bundle_id || "").toLowerCase() === frontBID ? 0 : 1;
    return aFront - bFront;
  });

  const urlNeedle = String(req.url_contains || "").toLowerCase();
  const titleNeedle = String(req.title_contains || "").toLowerCase();
  const expectedURLNeedle = String(req.expected_url_contains || "").toLowerCase();
  const expectedTitleNeedle = String(req.expected_title_contains || "").toLowerCase();
  const wantWinID = Number(req.window_id || 0);
  const wantBrowserWinID = String(req.browser_window_id || "").trim();
  const wantWinIdx = Number(req.window_index || 0);
  const wantTabID = String(req.tab_id || "").trim();
  const wantTabIdx = Number(req.tab_index || 0);
  const hasTabFilter = !!(urlNeedle || titleNeedle);
  const hasWindowFilter = wantWinID > 0 || !!wantBrowserWinID || wantWinIdx > 0;
  const scanAllRunning = !explicit && (
    !!wantTabID ||
    !!wantBrowserWinID ||
    (hasTabFilter && (req.list_tabs || wantTabIdx === 0))
  );
  const scanNeedsTabHit = !(mode === "tab" && tabAction === "open");

  function filterEligibleWindows(winsObj) {
    const eligible = [];
    for (let wi = 0; wi < winsObj.list.length; wi++) {
      const wObj = winsObj.list[wi];
      if (wantWinID > 0 && wObj.windowID !== wantWinID) continue;
      if (wantBrowserWinID && wObj.browserWindowID !== wantBrowserWinID) continue;
      if (wantWinIdx > 0 && wObj.windowIndex !== wantWinIdx) continue;
      eligible.push(wObj);
    }
    return eligible;
  }

  function buildWindowSummaries(eligible) {
    const out = [];
    for (let wi = 0; wi < eligible.length; wi++) {
      const wObj = eligible[wi];
      const item = {
        window_index: wObj.windowIndex,
        tab_count: wObj.tabs.length
      };
      if (wObj.windowID > 0) item.window_id = wObj.windowID;
      if (wObj.browserWindowID) item.browser_window_id = wObj.browserWindowID;
      if (wObj.title) item.title = wObj.title;
      if (wObj.bounds) item.bounds = wObj.bounds;
      if (wObj.activeTabIndex > 0) item.active_tab_index = wObj.activeTabIndex;
      if (wObj.activeTabID) item.active_tab_id = wObj.activeTabID;
      out.push(item);
    }
    return out;
  }

  function collectMatchingTabs(winsObj) {
    const eligible = filterEligibleWindows(winsObj);
    const out = [];
    for (let wi = 0; wi < eligible.length; wi++) {
      const wObj = eligible[wi];
      for (let ti = 0; ti < wObj.tabs.length; ti++) {
        const t = wObj.tabs[ti];
        if (wantTabID && t.tabID !== wantTabID) continue;
        if (wantTabIdx > 0 && t.tabIndex !== wantTabIdx) continue;
        if (urlNeedle && t.url.toLowerCase().indexOf(urlNeedle) === -1) continue;
        if (titleNeedle && t.title.toLowerCase().indexOf(titleNeedle) === -1) continue;
        const item = {
          window_index: wObj.windowIndex,
          tab_index: t.tabIndex,
          active: t.active,
          title: t.title,
          url: t.url
        };
        if (wObj.windowID > 0) item.window_id = wObj.windowID;
        if (wObj.browserWindowID) item.browser_window_id = wObj.browserWindowID;
        if (t.tabID) item.tab_id = t.tabID;
        out.push(item);
      }
    }
    return { windows: buildWindowSummaries(eligible), tabs: out, eligibleCount: eligible.length };
  }

  function findTargetTab(winsObj) {
    const eligible = filterEligibleWindows(winsObj);
    if (eligible.length === 0) {
      return { winNotFound: true };
    }
    if (wantTabID) {
      for (let wi = 0; wi < eligible.length; wi++) {
        const wObj = eligible[wi];
        for (let ti = 0; ti < wObj.tabs.length; ti++) {
          if (wObj.tabs[ti].tabID === wantTabID) {
            return { winObj: wObj, tabObj: wObj.tabs[ti] };
          }
        }
      }
      return { tabNotFound: true };
    }
    if (wantTabIdx > 0) {
      const wObj = eligible[0];
      if (wantTabIdx > wObj.tabs.length) {
        return { tabOutOfRange: true, winObj: wObj };
      }
      return { winObj: wObj, tabObj: wObj.tabs[wantTabIdx - 1] };
    }
    if (hasTabFilter) {
      for (let wi = 0; wi < eligible.length; wi++) {
        const wObj = eligible[wi];
        const order = [];
        if (wObj.activeTabIndex >= 1 && wObj.activeTabIndex <= wObj.tabs.length) {
          order.push(wObj.activeTabIndex - 1);
        }
        for (let ti = 0; ti < wObj.tabs.length; ti++) {
          if (ti !== wObj.activeTabIndex - 1) order.push(ti);
        }
        for (let oi = 0; oi < order.length; oi++) {
          const t = wObj.tabs[order[oi]];
          if (urlNeedle && t.url.toLowerCase().indexOf(urlNeedle) === -1) continue;
          if (titleNeedle && t.title.toLowerCase().indexOf(titleNeedle) === -1) continue;
          return { winObj: wObj, tabObj: t };
        }
      }
      return { tabNotFound: true };
    }
    const wObj = eligible[0];
    const idx = (wObj.activeTabIndex >= 1 && wObj.activeTabIndex <= wObj.tabs.length) ? (wObj.activeTabIndex - 1) : 0;
    return { winObj: wObj, tabObj: wObj.tabs[idx] };
  }

  let selected = null;
  let selectedWins = null;
  let matchedListResult = null;
  let matchedTabHit = null;
  let firstOpen = null;
  const checkedBrowsers = [];
  let lastAutoErr = null;

  for (let i = 0; i < runningCandidates.length; i++) {
    const cand = runningCandidates[i];
    try {
      const app = openBrowserApplication(cand.bundle_id);
      const cgForBrowser = cgInfo.byBundleID[String(cand.bundle_id || "").toLowerCase()] || [];
      const collected = collectWindowsWithTabs(app, cand.family, cand.app_name, cgForBrowser);
      if (collected.list.length > 0) {
        checkedBrowsers.push(cand.app_name);
        if (!firstOpen) {
          firstOpen = { spec: cand, app: app, wins: collected };
        }
        if (scanAllRunning) {
          if (mode === "read" && req.list_tabs) {
            const listed = collectMatchingTabs(collected);
            if (listed.tabs.length > 0 || (hasWindowFilter && listed.eligibleCount > 0)) {
              selected = { spec: cand, app: app };
              selectedWins = collected;
              matchedListResult = listed;
              break;
            }
          } else if (scanNeedsTabHit) {
            const hit = findTargetTab(collected);
            if (hit && hit.tabObj) {
              selected = { spec: cand, app: app };
              selectedWins = collected;
              matchedTabHit = hit;
              break;
            }
          } else {
            const eligible = filterEligibleWindows(collected);
            if (eligible.length > 0) {
              selected = { spec: cand, app: app };
              selectedWins = collected;
              break;
            }
          }
          continue;
        }
        selected = { spec: cand, app: app };
        selectedWins = collected;
        break;
      }
      if (explicit) {
        return fail("no_windows", cand.app_name, "", cand.app_name + " has no open windows with tabs");
      }
    } catch (e) {
      const msg = String(e && e.message || e);
      if (isAutomationDenied(msg)) {
        if (explicit) {
          return fail("automation_denied", cand.app_name, "", msg);
        }
        lastAutoErr = { browser: cand.app_name, msg: msg };
        continue;
      }
      if (explicit) {
        return fail("error", cand.app_name, "", msg);
      }
    }
  }

  if (!selected && firstOpen) {
    selected = { spec: firstOpen.spec, app: firstOpen.app };
    selectedWins = firstOpen.wins;
  }

  if (!selected) {
    if (lastAutoErr) {
      return fail("automation_denied", lastAutoErr.browser, "", lastAutoErr.msg);
    }
    return fail("no_browser_running", "", "", "no running supported macOS browser with an open window found");
  }

  const spec = selected.spec;
  const app = selected.app;
  const family = spec.family;

  function windowNotFoundError() {
    if (wantWinID > 0) {
      return fail("window_not_found", spec.app_name, "", "could not match macOS AX window_id " + wantWinID + " to an open tabbed window in " + spec.app_name + " (open tabbed windows: " + selectedWins.list.length + "; call browser_read_page(list_tabs=true) to inspect window_id <-> browser_window_id mapping)");
    }
    if (wantBrowserWinID) {
      return fail("window_not_found", spec.app_name, "", 'browser_window_id "' + wantBrowserWinID + '" not found in ' + spec.app_name + " (open tabbed windows: " + selectedWins.list.length + ")");
    }
    return fail("tab_not_found", spec.app_name, "", "window_index " + wantWinIdx + " not found in " + spec.app_name + " (open windows with tabs: " + selectedWins.list.length + ")");
  }

  if (mode === "read" && req.list_tabs) {
    const listed = matchedListResult !== null ? matchedListResult : collectMatchingTabs(selectedWins);
    if (hasWindowFilter && listed.eligibleCount === 0) {
      return windowNotFoundError();
    }
    return JSON.stringify({
      ok: true,
      browser: spec.app_name,
      bundle_id: spec.bundle_id,
      windows: listed.windows,
      tabs: listed.tabs
    });
  }

  if (mode === "tab" && tabAction === "open") {
    const eligible = filterEligibleWindows(selectedWins);
    if (eligible.length === 0) {
      return windowNotFoundError();
    }
    const targetWinObj = eligible[0];
    const targetWin = targetWinObj.win;
    const prevActiveIdx = targetWinObj.activeTabIndex;
    const wantActive = req.active !== false;
    const openURL = String(req.url || "about:blank");
    try {
      const tabProps = { url: openURL };
      const created = app.Tab(tabProps);
      targetWin.tabs.push(created);
      const refreshedTabs = targetWin.tabs();
      const newTabIndex = refreshedTabs.length;
      const newTab = refreshedTabs[newTabIndex - 1] || created;
      if (family === "safari") {
        if (wantActive) {
          try { targetWin.currentTab = newTab; } catch (e) {}
        }
      } else {
        if (wantActive) {
          try { targetWin.activeTabIndex = newTabIndex; } catch (e) {}
        } else if (prevActiveIdx >= 1 && prevActiveIdx <= refreshedTabs.length) {
          try { targetWin.activeTabIndex = prevActiveIdx; } catch (e) {}
        }
      }
      const newTabID = getTabID(newTab, family);
      const newTabURL = getTabURL(newTab) || openURL;
      const newTabTitle = getTabTitle(newTab, family);
      return JSON.stringify({
        ok: true,
        action: "open",
        browser: spec.app_name,
        bundle_id: spec.bundle_id,
        window_id: targetWinObj.windowID || 0,
        browser_window_id: targetWinObj.browserWindowID || "",
        window_index: targetWinObj.windowIndex,
        tab_id: newTabID || "",
        tab_index: newTabIndex,
        active: wantActive,
        title: newTabTitle,
        url: newTabURL
      });
    } catch (e) {
      const msg = String(e && e.message || e);
      if (isAutomationDenied(msg)) {
        return fail("automation_denied", spec.app_name, openURL, msg);
      }
      return fail("error", spec.app_name, openURL, "failed to open tab in " + spec.app_name + ": " + msg);
    }
  }

  const hit = matchedTabHit || findTargetTab(selectedWins);
  if (!hit || hit.winNotFound) {
    return windowNotFoundError();
  }
  if (hit.tabOutOfRange) {
    return fail("tab_not_found", spec.app_name, "", "tab_index " + wantTabIdx + " out of range (1.." + hit.winObj.tabs.length + ") in " + spec.app_name + " window " + hit.winObj.windowIndex);
  }
  if (hit.tabNotFound || !hit.tabObj) {
    const scopeDesc = checkedBrowsers.length > 1 ? checkedBrowsers.join(", ") : spec.app_name;
    if (wantTabID) {
      return fail("tab_not_found", spec.app_name, "", 'tab_id "' + wantTabID + '" not found in ' + scopeDesc + "; tab may have closed -- call browser_read_page(list_tabs=true) to refresh");
    }
    return fail("tab_not_found", spec.app_name, "", "no tab in " + scopeDesc + " matched the requested url_contains/title_contains filter");
  }

  const targetWinObj = hit.winObj;
  const targetTabObj = hit.tabObj;
  const targetTab = targetTabObj.tab;
  const tabURL = targetTabObj.url;
  const tabTitle = targetTabObj.title;
  const prov = formatTabProvenance(targetWinObj, targetTabObj);

  if (expectedURLNeedle && tabURL.toLowerCase().indexOf(expectedURLNeedle) === -1) {
    return fail(
      "url_mismatch",
      spec.app_name,
      tabURL,
      'target tab URL "' + tabURL + '" (title "' + tabTitle + '", ' + prov + ') does not match expected_url_contains "' + req.expected_url_contains + '"; JavaScript was not executed'
    );
  }
  if (expectedTitleNeedle && tabTitle.toLowerCase().indexOf(expectedTitleNeedle) === -1) {
    return fail(
      "title_mismatch",
      spec.app_name,
      tabURL,
      'target tab title "' + tabTitle + '" (URL "' + tabURL + '", ' + prov + ') does not match expected_title_contains "' + req.expected_title_contains + '"; JavaScript was not executed'
    );
  }

  if (mode === "tab") {
    try {
      if (tabAction === "activate") {
        if (family === "safari") {
          targetWinObj.win.currentTab = targetTab;
        } else {
          targetWinObj.win.activeTabIndex = targetTabObj.tabIndex;
        }
        return JSON.stringify({
          ok: true,
          action: "activate",
          browser: spec.app_name,
          bundle_id: spec.bundle_id,
          window_id: targetWinObj.windowID || 0,
          browser_window_id: targetWinObj.browserWindowID || "",
          window_index: targetWinObj.windowIndex,
          tab_id: targetTabObj.tabID || "",
          tab_index: targetTabObj.tabIndex,
          active: true,
          title: tabTitle,
          url: tabURL
        });
      }
      if (tabAction === "navigate") {
        const navURL = String(req.url || "");
        targetTab.url = navURL;
        const afterURL = getTabURL(targetTab) || navURL;
        const afterTitle = getTabTitle(targetTab, family) || tabTitle;
        return JSON.stringify({
          ok: true,
          action: "navigate",
          browser: spec.app_name,
          bundle_id: spec.bundle_id,
          window_id: targetWinObj.windowID || 0,
          browser_window_id: targetWinObj.browserWindowID || "",
          window_index: targetWinObj.windowIndex,
          tab_id: targetTabObj.tabID || "",
          tab_index: targetTabObj.tabIndex,
          active: targetTabObj.active,
          title: afterTitle,
          url: afterURL
        });
      }
      if (tabAction === "reload") {
        let reloaded = false;
        if (family !== "safari") {
          try { targetTab.reload(); reloaded = true; } catch (e) {}
          if (!reloaded) {
            try { app.reload(targetTab); reloaded = true; } catch (e) {}
          }
        }
        if (!reloaded) {
          try {
            if (family === "safari") {
              app.doJavaScript("location.reload()", { in: targetTab });
              reloaded = true;
            }
          } catch (e) {}
        }
        if (!reloaded) {
          targetTab.url = tabURL;
        }
        return JSON.stringify({
          ok: true,
          action: "reload",
          browser: spec.app_name,
          bundle_id: spec.bundle_id,
          window_id: targetWinObj.windowID || 0,
          browser_window_id: targetWinObj.browserWindowID || "",
          window_index: targetWinObj.windowIndex,
          tab_id: targetTabObj.tabID || "",
          tab_index: targetTabObj.tabIndex,
          active: targetTabObj.active,
          title: tabTitle,
          url: tabURL
        });
      }
      if (tabAction === "back" || tabAction === "forward") {
        let done = false;
        if (family !== "safari") {
          try {
            if (tabAction === "back" && typeof targetTab.goBack === "function") {
              targetTab.goBack();
              done = true;
            } else if (tabAction === "forward" && typeof targetTab.goForward === "function") {
              targetTab.goForward();
              done = true;
            }
          } catch (e) {}
        }
        if (!done) {
          const histJS = tabAction === "back" ? "history.back()" : "history.forward()";
          if (family === "safari") {
            app.doJavaScript(histJS, { in: targetTab });
          } else {
            app.execute(targetTab, { javascript: histJS });
          }
        }
        const afterURL = getTabURL(targetTab) || tabURL;
        const afterTitle = getTabTitle(targetTab, family) || tabTitle;
        return JSON.stringify({
          ok: true,
          action: tabAction,
          browser: spec.app_name,
          bundle_id: spec.bundle_id,
          window_id: targetWinObj.windowID || 0,
          browser_window_id: targetWinObj.browserWindowID || "",
          window_index: targetWinObj.windowIndex,
          tab_id: targetTabObj.tabID || "",
          tab_index: targetTabObj.tabIndex,
          active: targetTabObj.active,
          title: afterTitle,
          url: afterURL
        });
      }
      if (tabAction === "close") {
        try {
          targetTab.close();
        } catch (e) {
          app.close(targetTab);
        }
        return JSON.stringify({
          ok: true,
          action: "close",
          browser: spec.app_name,
          bundle_id: spec.bundle_id,
          window_id: targetWinObj.windowID || 0,
          browser_window_id: targetWinObj.browserWindowID || "",
          window_index: targetWinObj.windowIndex,
          tab_id: targetTabObj.tabID || "",
          tab_index: targetTabObj.tabIndex,
          active: false,
          closed: true,
          title: tabTitle,
          url: tabURL
        });
      }
      return fail("error", spec.app_name, tabURL, "unsupported tab_action: " + tabAction);
    } catch (e) {
      const msg = String(e && e.message || e);
      if (isAutomationDenied(msg)) {
        return fail("automation_denied", spec.app_name, tabURL, msg);
      }
      if (isJSDisabled(msg, family)) {
        return fail(family === "safari" ? "js_disabled_safari" : "js_disabled_chromium", spec.app_name, tabURL, msg);
      }
      return fail("error", spec.app_name, tabURL, "browser_tab " + tabAction + " failed in " + spec.app_name + ": " + msg);
    }
  }

  if (isInternalURL(tabURL)) {
    return fail("internal_page", spec.app_name, tabURL, "internal browser page cannot be scripted");
  }

  const jsCode = mode === "eval"
    ? preparedEval.code
    : buildInPageExtractJS({
        selector: req.selector || "",
        format: req.format || "text",
        include_links: !!req.include_links,
        max_extract_chars: req.max_extract_chars || 1000000
      });

  let rawResult = null;
  try {
    if (family === "safari") {
      rawResult = app.doJavaScript(jsCode, { in: targetTab });
    } else {
      rawResult = app.execute(targetTab, { javascript: jsCode });
    }
  } catch (e) {
    const msg = String(e && e.message || e);
    if (isAutomationDenied(msg)) {
      return fail("automation_denied", spec.app_name, tabURL, msg);
    }
    if (isJSDisabled(msg, family)) {
      if (mode === "read" && family === "safari" && (req.format || "text") === "text" && !req.selector && !req.include_links) {
        try {
          const fallbackText = safeStr(() => targetTab.text());
          return JSON.stringify({
            ok: true,
            browser: spec.app_name,
            bundle_id: spec.bundle_id,
            window_id: targetWinObj.windowID || 0,
            browser_window_id: targetWinObj.browserWindowID || "",
            window_index: targetWinObj.windowIndex,
            tab_id: targetTabObj.tabID || "",
            tab_index: targetTabObj.tabIndex,
            active: targetTabObj.active,
            title: tabTitle,
            url: tabURL,
            format: "text",
            content: fallbackText,
            source_truncated: false,
            fallback: "safari_tab_text",
            hint: "Safari 'Allow JavaScript from Apple Events' is disabled; fell back to native Safari tab text. Enable Develop > Allow JavaScript from Apple Events for CSS selectors, markdown, HTML, or links."
          });
        } catch (fallbackErr) {}
      }
      return fail(family === "safari" ? "js_disabled_safari" : "js_disabled_chromium", spec.app_name, tabURL, msg);
    }
    return fail("error", spec.app_name, tabURL, msg);
  }

  if (typeof rawResult !== "string" || !rawResult) {
    return fail("error", spec.app_name, tabURL, "browser returned empty JavaScript result (tab may still be loading, discarded, or restricted)");
  }

  let parsed;
  try {
    parsed = JSON.parse(rawResult);
  } catch (e) {
    return fail("error", spec.app_name, tabURL, "failed to parse browser JavaScript JSON result: " + e.message);
  }

  if (mode === "eval") {
    if (parsed.eval_error) {
      return fail("eval_error", spec.app_name, tabURL, parsed.eval_error + " (" + prov + ")");
    }
    return JSON.stringify({
      ok: true,
      browser: spec.app_name,
      bundle_id: spec.bundle_id,
      window_id: targetWinObj.windowID || 0,
      browser_window_id: targetWinObj.browserWindowID || "",
      window_index: targetWinObj.windowIndex,
      tab_id: targetTabObj.tabID || "",
      tab_index: targetTabObj.tabIndex,
      active: targetTabObj.active,
      title: tabTitle,
      url: tabURL,
      result_type: parsed.result_type || "undefined",
      value: parsed.value,
      raw: parsed.raw || "",
      total_chars: parsed.total_chars || 0,
      truncated: !!parsed.truncated,
      hint: parsed.hint || ""
    });
  }

  if (parsed.selector_error) {
    return fail("selector_error", spec.app_name, tabURL, parsed.selector_error);
  }
  if (parsed.extract_error) {
    return fail("error", spec.app_name, tabURL, parsed.extract_error);
  }

  let hint = "";
  if (req.selector && parsed.matched_count === 0) {
    hint = "CSS selector matched 0 elements on this page";
  }

  return JSON.stringify({
    ok: true,
    browser: spec.app_name,
    bundle_id: spec.bundle_id,
    window_id: targetWinObj.windowID || 0,
    browser_window_id: targetWinObj.browserWindowID || "",
    window_index: targetWinObj.windowIndex,
    tab_id: targetTabObj.tabID || "",
    tab_index: targetTabObj.tabIndex,
    active: targetTabObj.active,
    title: tabTitle,
    url: tabURL,
    format: req.format || "text",
    selector: req.selector || "",
    matched_count: parsed.matched_count,
    content: parsed.content || "",
    source_truncated: !!parsed.source_truncated,
    links: req.include_links ? (parsed.links || []) : undefined,
    hint: hint
  });
}
`
