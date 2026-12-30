//go:build darwin

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDarwinBrowserReadPageNotRunningNeverLaunches(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	backend := newDefaultBrowserPageBackend()
	_, err := backend.ReadPage(ctx, BrowserReadPageRequest{
		Candidates: []BrowserSpec{{
			AppName:  "Nonexistent Test Browser",
			BundleID: "com.gbx.test.nonexistent.browser",
			Family:   BrowserFamilyChromium,
		}},
		Explicit: true,
		Format:   "text",
		MaxChars: 4000,
	})
	if err == nil || !strings.Contains(err.Error(), "is not running") {
		t.Fatalf("expected 'is not running' error without launching browser, got: %v", err)
	}
}

func TestDarwinBrowserPageInPageExtractorScript(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Harness runs buildInPageExtractJS from darwinBrowserReadPageJXA inside macOS
	// JavaScriptCore against a lightweight synthetic DOM (no browser required).
	harness := strings.Replace(darwinBrowserReadPageJXA, "function run(argv)", "function browserMain(argv)", 1) + `
function makeEl(tag, attrs, children, extra) {
  const attrMap = Object.assign({}, attrs || {});
  const el = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    attrs: attrMap,
    children: children || [],
    hidden: !!(extra && extra.hidden),
    value: extra && extra.value !== undefined ? extra.value : (attrMap.value || ""),
    href: extra && extra.href !== undefined ? extra.href : (attrMap.href || ""),
    get firstChild() { return this.children[0] || null; },
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null; },
    hasAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name); },
    setAttribute(name, val) { this.attrs[name] = String(val); },
    removeAttribute(name) { delete this.attrs[name]; },
    cloneNode(deep) {
      const clonedChildren = deep ? this.children.map(c => c.cloneNode ? c.cloneNode(true) : Object.assign({}, c)) : [];
      return makeEl(this.tagName, this.attrs, clonedChildren, { hidden: this.hidden, value: this.value, href: this.href });
    },
    querySelectorAll(sel) {
      const out = [];
      const want = sel.split(",").map(s => s.trim().toLowerCase());
      function walk(n) {
        for (const c of (n.children || [])) {
          if (c.nodeType === 1) {
            const t = c.tagName.toLowerCase();
            if (want.includes(t) || (want.includes("a[href]") && t === "a" && c.hasAttribute("href"))) {
              out.push(c);
            }
            walk(c);
          }
        }
      }
      walk(this);
      return out;
    },
    get textContent() {
      return this.children.map(c => c.nodeType === 3 ? c.nodeValue : (c.textContent || "")).join("");
    },
    get innerText() {
      if (this.hidden) return "";
      return this.children.map(c => c.nodeType === 3 ? c.nodeValue : (c.innerText || "")).join("");
    },
    get outerHTML() {
      const tagLower = this.tagName.toLowerCase();
      const attrStr = Object.keys(this.attrs).map(k => " " + k + '="' + this.attrs[k] + '"').join("");
      const inner = this.children.map(c => c.nodeType === 3 ? c.nodeValue : c.outerHTML).join("");
      return "<" + tagLower + attrStr + ">" + inner + "</" + tagLower + ">";
    }
  };
  for (let i = 0; i < el.children.length; i++) {
    el.children[i].nextSibling = el.children[i + 1] || null;
  }
  return el;
}
function makeText(s) { return { nodeType: 3, nodeValue: s, nextSibling: null }; }

function runHarness() {
  const pwdInput = makeEl("input", { type: "password", value: "top-secret-123" }, [], { value: "top-secret-123" });
  const otpInput = makeEl("input", { type: "text", autocomplete: "one-time-code", value: "998877" }, [], { value: "998877" });
  const heading = makeEl("h1", {}, [makeText("Hello World")]);
  const codeBlock = makeEl("pre", {}, [makeText("fmt.Println(42)")]);
  const goodLink = makeEl("a", { href: "https://example.com/guide" }, [makeText("Guide")], { href: "https://example.com/guide" });
  const jsLink = makeEl("a", { href: "javascript:alert(1)" }, [makeText("Unsafe")], { href: "javascript:alert(1)" });
  const hiddenDiv = makeEl("div", { "aria-hidden": "true" }, [makeText("Hidden Noise")]);
  const mainEl = makeEl("main", {}, [heading, goodLink, jsLink, codeBlock, pwdInput, otpInput, hiddenDiv]);
  const body = makeEl("body", {}, [mainEl]);
  const docEl = makeEl("html", {}, [body]);

  globalThis.window = { getComputedStyle: function() { return { display: "block", visibility: "visible" }; } };
  globalThis.document = {
    body: body,
    documentElement: docEl,
    querySelectorAll: function(sel) {
      if (sel === "[invalid") throw new Error("not a valid selector");
      if (sel === "main") return [mainEl];
      if (sel === ".missing") return [];
      return body.querySelectorAll(sel);
    }
  };

  const mdOut = JSON.parse(eval(buildInPageExtractJS({ selector: "main", format: "markdown", include_links: true, max_extract_chars: 10000 })));
  const htmlOut = JSON.parse(eval(buildInPageExtractJS({ selector: "main", format: "html", include_links: false, max_extract_chars: 10000 })));
  const missOut = JSON.parse(eval(buildInPageExtractJS({ selector: ".missing", format: "text", include_links: false, max_extract_chars: 10000 })));
  const badSelOut = JSON.parse(eval(buildInPageExtractJS({ selector: "[invalid", format: "text", include_links: false, max_extract_chars: 10000 })));

  return JSON.stringify({
    md: mdOut,
    html: htmlOut,
    miss: missOut,
    badSel: badSelOut,
    livePwdStillIntact: pwdInput.getAttribute("value")
  });
}
function run() { return runHarness(); }
`

	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-")
	cmd.Stdin = strings.NewReader(harness)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("osascript harness failed: %v\nstderr=%s", err, stderr.String())
	}

	var parsed struct {
		MD struct {
			Content      string            `json:"content"`
			MatchedCount int               `json:"matched_count"`
			Links        []BrowserPageLink `json:"links"`
		} `json:"md"`
		HTML struct {
			Content string `json:"content"`
		} `json:"html"`
		Miss struct {
			Content      string `json:"content"`
			MatchedCount int    `json:"matched_count"`
		} `json:"miss"`
		BadSel struct {
			SelectorError string `json:"selector_error"`
		} `json:"badSel"`
		LivePwdStillIntact string `json:"livePwdStillIntact"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &parsed); err != nil {
		t.Fatalf("unmarshal harness output: %v (%s)", err, stdout.String())
	}

	if parsed.MD.MatchedCount != 1 {
		t.Fatalf("expected matched_count=1, got %d", parsed.MD.MatchedCount)
	}
	for _, want := range []string{"# Hello World", "[Guide](https://example.com/guide)", "fmt.Println(42)", "[REDACTED]"} {
		if !strings.Contains(parsed.MD.Content, want) {
			t.Fatalf("markdown missing %q: %s", want, parsed.MD.Content)
		}
	}
	for _, forbidden := range []string{"top-secret-123", "998877", "javascript:", "Hidden Noise"} {
		if strings.Contains(parsed.MD.Content, forbidden) {
			t.Fatalf("markdown leaked forbidden string %q: %s", forbidden, parsed.MD.Content)
		}
	}
	if len(parsed.MD.Links) != 1 || parsed.MD.Links[0].Href != "https://example.com/guide" {
		t.Fatalf("expected only safe http link, got %+v", parsed.MD.Links)
	}

	if strings.Contains(parsed.HTML.Content, "top-secret-123") || strings.Contains(parsed.HTML.Content, "998877") {
		t.Fatalf("sanitized HTML leaked password/OTP value: %s", parsed.HTML.Content)
	}
	if !strings.Contains(parsed.HTML.Content, `value="[REDACTED]"`) {
		t.Fatalf("sanitized HTML should redact sensitive input value: %s", parsed.HTML.Content)
	}
	if parsed.LivePwdStillIntact != "top-secret-123" {
		t.Fatalf("HTML extraction mutated live DOM password value to %q", parsed.LivePwdStillIntact)
	}
	if parsed.Miss.MatchedCount != 0 || parsed.Miss.Content != "" {
		t.Fatalf("expected empty result on 0-match selector, got %+v", parsed.Miss)
	}
	if !strings.Contains(parsed.BadSel.SelectorError, "valid selector") {
		t.Fatalf("expected selector_error on invalid CSS selector, got %+v", parsed.BadSel)
	}
}

func TestDarwinBrowserWindowCorrelationEvalWrapperAndURLGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	harness := strings.Replace(darwinBrowserReadPageJXA, "function run(argv)", "function browserMain(argv)", 1) + `
function runHarness() {
  // 1. Multi-window Chrome correlation:
  //    - Window A and Window B have IDENTICAL maximized bounds -> disambiguated by active tab title!
  //    - Window C has distinct bounds -> matched by bounds even without title!
  const chromeAS = [
    { windowIndex: 1, windowID: 0, browserWindowID: "93001299", title: "GitLab - 404", activeTabTitle: "GitLab - 404", bounds: { x: 0, y: 25, width: 1440, height: 875 } },
    { windowIndex: 2, windowID: 0, browserWindowID: "93001297", title: "Local Web App", activeTabTitle: "Local Web App", bounds: { x: 0, y: 25, width: 1440, height: 875 } },
    { windowIndex: 3, windowID: 0, browserWindowID: "93001310", title: "", activeTabTitle: "", bounds: { x: 800, y: 120, width: 600, height: 500 } }
  ];
  const chromeCG = [
    { window_id: 122408, title: "Local Web App - Google Chrome", bounds: { x: 0, y: 25, width: 1440, height: 875 }, z_order: 1 },
    { window_id: 122555, title: "GitLab - 404 - Google Chrome - Work", bounds: { x: 0, y: 25, width: 1440, height: 875 }, z_order: 0 },
    { window_id: 122777, title: "", bounds: { x: 801, y: 120, width: 600, height: 500 }, z_order: 2 }
  ];
  chromeCG.sort((a, b) => a.z_order - b.z_order);
  correlateBrowserWindows(chromeAS, "chromium", "Google Chrome", chromeCG);

  // Safari exact window_id === browserWindowID matching.
  const safariAS = [
    { windowIndex: 1, windowID: 0, browserWindowID: "44556", title: "Docs", activeTabTitle: "Docs", bounds: { x: 10, y: 40, width: 1000, height: 700 } }
  ];
  const safariCG = [
    { window_id: 44556, title: "Docs", bounds: { x: 10, y: 40, width: 1000, height: 700 }, z_order: 0 }
  ];
  correlateBrowserWindows(safariAS, "safari", "Safari", safariCG);

  // 2. prepareEvalScript tests (expression, function body, trailing comment, syntax error, runtime error, promise, circular, truncation).
  globalThis.document = { title: "Demo Title" };
  const exprPrep = prepareEvalScript("({title: document.title, sum: 2 + 3}) // trailing comment", 1000);
  const exprRes = JSON.parse(eval(exprPrep.code));

  const bodyPrep = prepareEvalScript("const a = 6; const b = 7; return a * b;", 1000);
  const bodyRes = JSON.parse(eval(bodyPrep.code));

  const syntaxPrep = prepareEvalScript("function (broken", 1000);

  const errPrep = prepareEvalScript("throw new TypeError('boom');", 1000);
  const errRes = JSON.parse(eval(errPrep.code));

  const promPrep = prepareEvalScript("Promise.resolve(123)", 1000);
  const promRes = JSON.parse(eval(promPrep.code));

  const circPrep = prepareEvalScript("const o = {a: 1}; o.self = o; return o;", 1000);
  const circRes = JSON.parse(eval(circPrep.code));

  const truncPrep = prepareEvalScript("'x'.repeat(500)", 50);
  const truncRes = JSON.parse(eval(truncPrep.code));

  // 3. End-to-end JXA run() targeting & pre-exec expected_url_contains guard with mocked Application + NSWorkspace/CG.
  let executeCalls = 0;
  const tabGitlab = { id: () => "tab-gl", title: () => "404 Not Found", url: () => "https://gitlab.example.com/404" };
  const tabApp = { id: () => "tab-app", title: () => "Local App", url: () => "http://localhost:3000/items" };
  const win1 = {
    id: () => "win-new",
    name: () => "404 Not Found",
    bounds: () => ({ x: 50, y: 50, width: 900, height: 700 }),
    activeTabIndex: () => 1,
    tabs: () => [tabGitlab]
  };
  const win2 = {
    id: () => "win-app",
    name: () => "Local App",
    bounds: () => ({ x: 100, y: 60, width: 1280, height: 800 }),
    activeTabIndex: () => 1,
    tabs: () => [tabGitlab, tabApp]
  };
  openBrowserApplication = function(_bid) {
    return {
      windows: () => [win1, win2],
      execute: function(tab, opts) {
        executeCalls++;
        globalThis.location = { href: tab.url() };
        return eval(opts.javascript);
      }
    };
  };
  getRunningBrowserInfo = function() {
    return {
      frontBID: "com.google.chrome",
      runningSet: { "com.google.chrome": true },
      pidToApp: {}
    };
  };
  collectCGWindowMap = function(_pidToApp, hints) {
    const byWindowID = {};
    const byBundleID = { "com.google.chrome": [] };
    for (const h of (hints || [])) {
      byWindowID[h.window_id] = h;
      byBundleID["com.google.chrome"].push(h);
    }
    return { byWindowID, byBundleID };
  };

  const hints = [
    { window_id: 20001, bundle_id: "com.google.Chrome", app: "Google Chrome", title: "404 Not Found - Google Chrome", bounds: { x: 50, y: 50, width: 900, height: 700 }, z_order: 0 },
    { window_id: 122408, bundle_id: "com.google.Chrome", app: "Google Chrome", title: "Local App - Google Chrome", bounds: { x: 100, y: 60, width: 1280, height: 800 }, z_order: 1 }
  ];
  const baseCand = [{ app_name: "Google Chrome", bundle_id: "com.google.Chrome", family: "chromium" }];

  // 3a. Active tab in window 122408 is GitLab 404, expected_url_contains is localhost:3000 -> MUST ABORT BEFORE JS EXEC!
  const mismatchOut = JSON.parse(browserMain([JSON.stringify({
    mode: "eval",
    candidates: baseCand,
    explicit: true,
    window_id: 122408,
    expected_url_contains: "localhost:3000",
    window_hints: hints,
    script: "location.href",
    max_chars: 1000
  })]));
  const callsAfterMismatch = executeCalls;

  // 3b. Pinning by tab_id="tab-app" hits the background tab in window 122408 even though win1 is window 1 and tabGitlab is active!
  const tabIdOut = JSON.parse(browserMain([JSON.stringify({
    mode: "eval",
    candidates: baseCand,
    explicit: true,
    tab_id: "tab-app",
    expected_url_contains: "localhost:3000",
    window_hints: hints,
    script: "location.href",
    max_chars: 1000
  })]));

  // 3c. list_tabs returns windows[] mapping window_id <-> browser_window_id AND tabs[] with tab_id.
  const listOut = JSON.parse(browserMain([JSON.stringify({
    mode: "read",
    candidates: baseCand,
    explicit: true,
    list_tabs: true,
    window_hints: hints
  })]));

  return JSON.stringify({
    chromeMapped: chromeAS.map(w => ({ bw: w.browserWindowID, wid: w.windowID })),
    safariMapped: safariAS.map(w => ({ bw: w.browserWindowID, wid: w.windowID })),
    exprRes,
    bodyRes,
    syntaxPrep,
    errRes,
    promRes,
    circRes,
    truncRes,
    mismatchOut,
    callsAfterMismatch,
    tabIdOut,
    listOut
  });
}
function run() { return runHarness(); }
`

	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-")
	cmd.Stdin = strings.NewReader(harness)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("osascript harness failed: %v\nstderr=%s", err, stderr.String())
	}

	var out struct {
		ChromeMapped []struct {
			BW  string `json:"bw"`
			WID int    `json:"wid"`
		} `json:"chromeMapped"`
		SafariMapped []struct {
			BW  string `json:"bw"`
			WID int    `json:"wid"`
		} `json:"safariMapped"`
		ExprRes struct {
			ResultType string         `json:"result_type"`
			Value      map[string]any `json:"value"`
		} `json:"exprRes"`
		BodyRes struct {
			ResultType string  `json:"result_type"`
			Value      float64 `json:"value"`
		} `json:"bodyRes"`
		SyntaxPrep struct {
			Error string `json:"error"`
		} `json:"syntaxPrep"`
		ErrRes struct {
			EvalError string `json:"eval_error"`
		} `json:"errRes"`
		PromRes struct {
			ResultType string `json:"result_type"`
			Hint       string `json:"hint"`
		} `json:"promRes"`
		CircRes struct {
			Value map[string]any `json:"value"`
		} `json:"circRes"`
		TruncRes struct {
			Truncated  bool   `json:"truncated"`
			TotalChars int    `json:"total_chars"`
			Raw        string `json:"raw"`
		} `json:"truncRes"`
		MismatchOut struct {
			OK        bool   `json:"ok"`
			ErrorCode string `json:"error_code"`
			Error     string `json:"error"`
		} `json:"mismatchOut"`
		CallsAfterMismatch int `json:"callsAfterMismatch"`
		TabIDOut           struct {
			OK              bool   `json:"ok"`
			WindowID        int    `json:"window_id"`
			BrowserWindowID string `json:"browser_window_id"`
			TabID           string `json:"tab_id"`
			Active          bool   `json:"active"`
			Value           string `json:"value"`
		} `json:"tabIdOut"`
		ListOut struct {
			OK      bool                `json:"ok"`
			Windows []BrowserWindowInfo `json:"windows"`
			Tabs    []BrowserTabInfo    `json:"tabs"`
		} `json:"listOut"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out); err != nil {
		t.Fatalf("unmarshal harness output: %v (%s)", err, stdout.String())
	}

	if len(out.ChromeMapped) != 3 || out.ChromeMapped[0].WID != 122555 || out.ChromeMapped[1].WID != 122408 || out.ChromeMapped[2].WID != 122777 {
		t.Fatalf("unexpected Chrome window correlation: %+v", out.ChromeMapped)
	}
	if len(out.SafariMapped) != 1 || out.SafariMapped[0].WID != 44556 {
		t.Fatalf("unexpected Safari window correlation: %+v", out.SafariMapped)
	}
	if out.ExprRes.ResultType != "object" || out.ExprRes.Value["title"] != "Demo Title" || out.ExprRes.Value["sum"] != float64(5) {
		t.Fatalf("unexpected exprRes: %+v", out.ExprRes)
	}
	if out.BodyRes.ResultType != "number" || out.BodyRes.Value != 42 {
		t.Fatalf("unexpected bodyRes: %+v", out.BodyRes)
	}
	if out.SyntaxPrep.Error != "syntax_error" {
		t.Fatalf("expected syntax_error for invalid JS, got %+v", out.SyntaxPrep)
	}
	if !strings.Contains(out.ErrRes.EvalError, "TypeError: boom") {
		t.Fatalf("expected TypeError eval_error, got %+v", out.ErrRes)
	}
	if out.PromRes.ResultType != "promise" || !strings.Contains(out.PromRes.Hint, "synchronous") {
		t.Fatalf("expected promise detection with synchronous hint, got %+v", out.PromRes)
	}
	if out.CircRes.Value["self"] != "[Circular]" {
		t.Fatalf("expected [Circular] marker, got %+v", out.CircRes)
	}
	if !out.TruncRes.Truncated || out.TruncRes.TotalChars < 500 || len(out.TruncRes.Raw) != 50 {
		t.Fatalf("unexpected truncation result: %+v", out.TruncRes)
	}
	if out.MismatchOut.OK || out.MismatchOut.ErrorCode != "url_mismatch" || out.CallsAfterMismatch != 0 {
		t.Fatalf("expected pre-exec url_mismatch with 0 JS executions, got mismatch=%+v calls=%d", out.MismatchOut, out.CallsAfterMismatch)
	}
	for _, wantSub := range []string{"gitlab.example.com/404", "window_id=122408", `browser_window_id="win-app"`, `tab_id="tab-gl"`, "JavaScript was not executed"} {
		if !strings.Contains(out.MismatchOut.Error, wantSub) {
			t.Fatalf("url_mismatch error missing %q: %s", wantSub, out.MismatchOut.Error)
		}
	}
	if !out.TabIDOut.OK || out.TabIDOut.WindowID != 122408 || out.TabIDOut.BrowserWindowID != "win-app" || out.TabIDOut.TabID != "tab-app" || out.TabIDOut.Active || out.TabIDOut.Value != "http://localhost:3000/items" {
		t.Fatalf("unexpected tab_id background eval result: %+v", out.TabIDOut)
	}
	if !out.ListOut.OK || len(out.ListOut.Windows) != 2 || out.ListOut.Windows[1].WindowID != 122408 || out.ListOut.Windows[1].BrowserWindowID != "win-app" || len(out.ListOut.Tabs) != 3 {
		t.Fatalf("unexpected list_tabs windows/tabs output: %+v", out.ListOut)
	}
}

func TestDarwinBrowserTabJXAActionsAndGuards(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	harness := strings.Replace(darwinBrowserReadPageJXA, "function run(argv)", "function browserMain(argv)", 1) + `
function runHarness() {
  let activeIdx = 1;
  let closedIDs = [];
  let reloadedIDs = [];
  let histOps = [];
  const tabs = [
    {
      _id: "t1", _url: "http://localhost:3000/home", _title: "Home",
      id: function() { return this._id; },
      url: function() { return this._url; },
      title: function() { return this._title; },
      reload: function() { reloadedIDs.push(this._id); },
      goBack: function() { histOps.push("back:" + this._id); this._url = "http://localhost:3000/prev"; },
      goForward: function() { histOps.push("forward:" + this._id); this._url = "http://localhost:3000/next"; },
      close: function() { closedIDs.push(this._id); }
    },
    {
      _id: "t2", _url: "http://localhost:3000/docs", _title: "Docs",
      id: function() { return this._id; },
      url: function() { return this._url; },
      title: function() { return this._title; },
      reload: function() { reloadedIDs.push(this._id); },
      goBack: function() { histOps.push("back:" + this._id); },
      goForward: function() { histOps.push("forward:" + this._id); },
      close: function() { closedIDs.push(this._id); }
    }
  ];
  for (const tb of tabs) {
    Object.defineProperty(tb, "url", {
      get: function() { return function() { return tb._url; }; },
      set: function(v) { tb._url = v; },
      configurable: true
    });
  }
  const win = {
    id: function() { return "win-1"; },
    name: function() { return "Home - Google Chrome"; },
    bounds: function() { return { x: 10, y: 20, width: 1200, height: 800 }; },
    tabs: Object.assign(function() { return tabs; }, {
      push: function(item) {
        tabs.push(item);
      }
    }),
    get activeTabIndex() { return function() { return activeIdx; }; },
    set activeTabIndex(v) { activeIdx = v; }
  };
  const fakeChrome = {
    windows: function() { return [win]; },
    Tab: function(props) {
      const nt = {
        _id: "t" + (tabs.length + 1),
        _url: props.url || "about:blank",
        _title: "New Tab",
        id: function() { return this._id; },
        title: function() { return this._title; },
        close: function() { closedIDs.push(this._id); }
      };
      Object.defineProperty(nt, "url", {
        get: function() { return function() { return nt._url; }; },
        set: function(v) { nt._url = v; },
        configurable: true
      });
      return nt;
    }
  };
  getRunningBrowserInfo = function() {
    return { frontBID: "com.google.chrome", runningSet: { "com.google.chrome": true }, pidToApp: {} };
  };
  collectCGWindowMap = function() {
    return {
      byWindowID: { 555: { window_id: 555, bundle_id: "com.google.Chrome", app: "Google Chrome", title: "Home - Google Chrome", bounds: { x: 10, y: 20, width: 1200, height: 800 }, z_order: 0 } },
      byBundleID: { "com.google.chrome": [{ window_id: 555, bundle_id: "com.google.Chrome", app: "Google Chrome", title: "Home - Google Chrome", bounds: { x: 10, y: 20, width: 1200, height: 800 }, z_order: 0 }] }
    };
  };
  openBrowserApplication = function() { return fakeChrome; };

  const cand = [{ app_name: "Google Chrome", bundle_id: "com.google.Chrome", family: "chromium" }];
  const openRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "open", candidates: cand, explicit: true, window_id: 555, url: "http://localhost:3000/new", active: true })]));
  const actRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "activate", candidates: cand, explicit: true, tab_id: "t2" })]));
  const navGuardErr = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "navigate", candidates: cand, explicit: true, tab_id: "t2", expected_url_contains: "/wrong", url: "http://localhost:3000/x" })]));
  const navRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "navigate", candidates: cand, explicit: true, tab_id: "t2", expected_url_contains: "/docs", url: "http://localhost:3000/updated" })]));
  const reloadRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "reload", candidates: cand, explicit: true, tab_id: "t1" })]));
  const backRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "back", candidates: cand, explicit: true, tab_id: "t1" })]));
  const fwdRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "forward", candidates: cand, explicit: true, tab_id: "t1" })]));
  const closeRes = JSON.parse(browserMain([JSON.stringify({ mode: "tab", tab_action: "close", candidates: cand, explicit: true, tab_id: "t3" })]));

  return JSON.stringify({ openRes, actRes, navGuardErr, navRes, reloadRes, backRes, fwdRes, closeRes, activeIdx, closedIDs, reloadedIDs, histOps });
}
function run() { return runHarness(); }
`

	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-")
	cmd.Stdin = strings.NewReader(harness)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("osascript tab harness failed: %v\nstderr=%s", err, stderr.String())
	}

	var out struct {
		OpenRes struct {
			OK       bool   `json:"ok"`
			TabID    string `json:"tab_id"`
			URL      string `json:"url"`
			WindowID int    `json:"window_id"`
		} `json:"openRes"`
		ActRes struct {
			OK     bool   `json:"ok"`
			Active bool   `json:"active"`
			TabID  string `json:"tab_id"`
		} `json:"actRes"`
		NavGuardErr struct {
			OK        bool   `json:"ok"`
			ErrorCode string `json:"error_code"`
		} `json:"navGuardErr"`
		NavRes struct {
			OK  bool   `json:"ok"`
			URL string `json:"url"`
		} `json:"navRes"`
		ReloadRes struct {
			OK     bool   `json:"ok"`
			Action string `json:"action"`
		} `json:"reloadRes"`
		BackRes struct {
			OK  bool   `json:"ok"`
			URL string `json:"url"`
		} `json:"backRes"`
		FwdRes struct {
			OK  bool   `json:"ok"`
			URL string `json:"url"`
		} `json:"fwdRes"`
		CloseRes struct {
			OK     bool   `json:"ok"`
			Closed bool   `json:"closed"`
			TabID  string `json:"tab_id"`
		} `json:"closeRes"`
		ActiveIdx   int      `json:"activeIdx"`
		ClosedIDs   []string `json:"closedIDs"`
		ReloadedIDs []string `json:"reloadedIDs"`
		HistOps     []string `json:"histOps"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out); err != nil {
		t.Fatalf("unmarshal tab harness output: %v (%s)", err, stdout.String())
	}
	if !out.OpenRes.OK || out.OpenRes.TabID != "t3" || out.OpenRes.URL != "http://localhost:3000/new" || out.OpenRes.WindowID != 555 {
		t.Fatalf("unexpected openRes: %+v", out.OpenRes)
	}
	if !out.ActRes.OK || !out.ActRes.Active || out.ActRes.TabID != "t2" || out.ActiveIdx != 2 {
		t.Fatalf("unexpected actRes=%+v activeIdx=%d", out.ActRes, out.ActiveIdx)
	}
	if out.NavGuardErr.OK || out.NavGuardErr.ErrorCode != "url_mismatch" {
		t.Fatalf("expected url_mismatch guard on navigate, got %+v", out.NavGuardErr)
	}
	if !out.NavRes.OK || out.NavRes.URL != "http://localhost:3000/updated" {
		t.Fatalf("unexpected navRes: %+v", out.NavRes)
	}
	if !out.ReloadRes.OK || len(out.ReloadedIDs) != 1 || out.ReloadedIDs[0] != "t1" {
		t.Fatalf("unexpected reloadRes=%+v reloaded=%+v", out.ReloadRes, out.ReloadedIDs)
	}
	if !out.BackRes.OK || out.BackRes.URL != "http://localhost:3000/prev" || !out.FwdRes.OK || out.FwdRes.URL != "http://localhost:3000/next" {
		t.Fatalf("unexpected back/forward: back=%+v fwd=%+v hist=%+v", out.BackRes, out.FwdRes, out.HistOps)
	}
	if !out.CloseRes.OK || !out.CloseRes.Closed || out.CloseRes.TabID != "t3" || len(out.ClosedIDs) != 1 || out.ClosedIDs[0] != "t3" {
		t.Fatalf("unexpected closeRes=%+v closed=%+v", out.CloseRes, out.ClosedIDs)
	}
}
