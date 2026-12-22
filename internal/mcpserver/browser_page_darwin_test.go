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
	harness := darwinBrowserReadPageJXA + `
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
