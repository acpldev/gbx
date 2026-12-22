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
	Candidates    []BrowserSpec `json:"candidates"`
	Explicit      bool          `json:"explicit"`
	WindowIndex   int           `json:"window_index"`
	TabIndex      int           `json:"tab_index"`
	URLContains   string        `json:"url_contains"`
	TitleContains string        `json:"title_contains"`
	Selector      string        `json:"selector"`
	Format        string        `json:"format"`
	IncludeLinks  bool          `json:"include_links"`
	ListTabs      bool          `json:"list_tabs"`
	MaxExtract    int           `json:"max_extract_chars"`
}

type darwinBrowserEnvelope struct {
	OK              bool              `json:"ok"`
	ErrorCode       string            `json:"error_code"`
	Error           string            `json:"error"`
	Browser         string            `json:"browser"`
	BundleID        string            `json:"bundle_id"`
	WindowIndex     int               `json:"window_index"`
	TabIndex        int               `json:"tab_index"`
	Title           string            `json:"title"`
	URL             string            `json:"url"`
	Format          string            `json:"format"`
	Selector        string            `json:"selector"`
	MatchedCount    *int              `json:"matched_count"`
	Content         string            `json:"content"`
	SourceTruncated bool              `json:"source_truncated"`
	Links           []BrowserPageLink `json:"links"`
	Tabs            []BrowserTabInfo  `json:"tabs"`
	Fallback        string            `json:"fallback"`
	Hint            string            `json:"hint"`
}

func (darwinBrowserPageBackend) ReadPage(ctx context.Context, req BrowserReadPageRequest) (BrowserReadPageResult, error) {
	payload := darwinBrowserPayload{
		Candidates:    req.Candidates,
		Explicit:      req.Explicit,
		WindowIndex:   req.WindowIndex,
		TabIndex:      req.TabIndex,
		URLContains:   req.URLContains,
		TitleContains: req.TitleContains,
		Selector:      req.Selector,
		Format:        req.Format,
		IncludeLinks:  req.IncludeLinks,
		ListTabs:      req.ListTabs,
		MaxExtract:    1000000,
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return BrowserReadPageResult{}, err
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
		return BrowserReadPageResult{}, fmt.Errorf("start macOS osascript browser reader: %w", err)
	}
	stopKill := context.AfterFunc(execCtx, func() {
		process.KillTree(cmd)
	})
	waitErr := cmd.Wait()
	stopKill()

	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return BrowserReadPageResult{}, fmt.Errorf("timed out after %s reading browser page via AppleScript (check whether a browser dialog or macOS Automation prompt is waiting)", browserPageScriptTimeout)
	}
	if ctx.Err() != nil {
		return BrowserReadPageResult{}, ctx.Err()
	}

	rawOut := strings.TrimSpace(stdout.String())
	rawErr := strings.TrimSpace(stderr.String())
	if waitErr != nil && rawOut == "" {
		return BrowserReadPageResult{}, classifyRawOSAScriptError(rawErr, waitErr)
	}

	var env darwinBrowserEnvelope
	if err := json.Unmarshal([]byte(rawOut), &env); err != nil {
		if waitErr != nil {
			return BrowserReadPageResult{}, classifyRawOSAScriptError(rawErr, waitErr)
		}
		return BrowserReadPageResult{}, fmt.Errorf("decode AppleScript browser response: %w", err)
	}
	if !env.OK {
		return BrowserReadPageResult{}, formatBrowserPageBackendError(env.ErrorCode, env.Browser, env.URL, env.Error)
	}

	res := BrowserReadPageResult{
		Browser:         env.Browser,
		BundleID:        env.BundleID,
		WindowIndex:     env.WindowIndex,
		TabIndex:        env.TabIndex,
		Title:           env.Title,
		URL:             env.URL,
		Format:          env.Format,
		Selector:        env.Selector,
		MatchedCount:    env.MatchedCount,
		Content:         env.Content,
		SourceTruncated: env.SourceTruncated,
		Links:           env.Links,
		Tabs:            env.Tabs,
		Fallback:        env.Fallback,
		Hint:            env.Hint,
	}
	if req.ListTabs && res.Tabs == nil {
		res.Tabs = []BrowserTabInfo{}
	}
	return res, nil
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
  for (let i = 0; i < running.count; i++) {
    const app = running.objectAtIndex(i);
    const bid = ObjC.unwrap(app.bundleIdentifier);
    if (typeof bid === "string" && bid) {
      runningSet[bid.toLowerCase()] = true;
    }
  }
  return { frontBID, runningSet };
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

function collectWindowsWithTabs(app, family) {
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
      out.push({
        windowIndex: i + 1,
        win: wins[i],
        tabs: tabs
      });
    }
  }
  return { totalWindows: wins.length, list: out };
}

function run(argv) {
  let req;
  try {
    req = JSON.parse(argv[0]);
  } catch (e) {
    return fail("invalid_request", "", "", "invalid JSON payload: " + e.message);
  }

  const candidates = Array.isArray(req.candidates) ? req.candidates : [];
  if (candidates.length === 0) {
    return fail("no_browser_running", "", "", "no browser candidates provided");
  }

  const { frontBID, runningSet } = getRunningBrowserInfo();
  const runningCandidates = [];
  for (let i = 0; i < candidates.length; i++) {
    const c = candidates[i];
    if (runningSet[String(c.bundle_id || "").toLowerCase()]) {
      runningCandidates.push(c);
    }
  }
  if (runningCandidates.length === 0) {
    if (req.explicit) {
      return fail("not_running", candidates[0].app_name, "", candidates[0].app_name + " is not running");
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
  const hasTabFilter = !!(urlNeedle || titleNeedle);
  const scanAllRunning = !req.explicit && hasTabFilter && (req.list_tabs || req.tab_index === 0);

  function collectMatchingTabs(winsObj, family) {
    const out = [];
    for (let wi = 0; wi < winsObj.list.length; wi++) {
      const wObj = winsObj.list[wi];
      if (req.window_index > 0 && wObj.windowIndex !== req.window_index) {
        continue;
      }
      const activeIdx = getActiveTabIndex(wObj.win, wObj.tabs, family);
      for (let ti = 0; ti < wObj.tabs.length; ti++) {
        const t = wObj.tabs[ti];
        const u = getTabURL(t);
        const ttl = getTabTitle(t, family);
        if (urlNeedle && u.toLowerCase().indexOf(urlNeedle) === -1) continue;
        if (titleNeedle && ttl.toLowerCase().indexOf(titleNeedle) === -1) continue;
        out.push({
          window_index: wObj.windowIndex,
          tab_index: ti + 1,
          active: (ti + 1) === activeIdx,
          title: ttl,
          url: u
        });
      }
    }
    return out;
  }

  function findFirstMatchingTab(winsObj, family) {
    for (let wi = 0; wi < winsObj.list.length; wi++) {
      const wObj = winsObj.list[wi];
      if (req.window_index > 0 && wObj.windowIndex !== req.window_index) {
        continue;
      }
      const activeIdx = getActiveTabIndex(wObj.win, wObj.tabs, family);
      const order = [];
      if (activeIdx >= 1 && activeIdx <= wObj.tabs.length) {
        order.push(activeIdx - 1);
      }
      for (let ti = 0; ti < wObj.tabs.length; ti++) {
        if (ti !== activeIdx - 1) order.push(ti);
      }
      for (let oi = 0; oi < order.length; oi++) {
        const ti = order[oi];
        const t = wObj.tabs[ti];
        const u = getTabURL(t);
        const ttl = getTabTitle(t, family);
        if (urlNeedle && u.toLowerCase().indexOf(urlNeedle) === -1) continue;
        if (titleNeedle && ttl.toLowerCase().indexOf(titleNeedle) === -1) continue;
        return { winObj: wObj, tab: t, tabIdx: ti + 1 };
      }
    }
    return null;
  }

  let selected = null;
  let selectedWins = null;
  let matchedListTabs = null;
  let matchedTabHit = null;
  let firstOpen = null;
  const checkedBrowsers = [];
  let lastAutoErr = null;
  for (let i = 0; i < runningCandidates.length; i++) {
    const cand = runningCandidates[i];
    try {
      const app = Application(cand.bundle_id);
      const collected = collectWindowsWithTabs(app, cand.family);
      if (collected.list.length > 0) {
        checkedBrowsers.push(cand.app_name);
        if (!firstOpen) {
          firstOpen = { spec: cand, app: app, wins: collected };
        }
        if (scanAllRunning) {
          if (req.list_tabs) {
            const list = collectMatchingTabs(collected, cand.family);
            if (list.length > 0) {
              selected = { spec: cand, app: app };
              selectedWins = collected;
              matchedListTabs = list;
              break;
            }
          } else {
            const hit = findFirstMatchingTab(collected, cand.family);
            if (hit) {
              selected = { spec: cand, app: app };
              selectedWins = collected;
              matchedTabHit = hit;
              break;
            }
          }
          continue;
        }
        selected = { spec: cand, app: app };
        selectedWins = collected;
        break;
      }
      if (req.explicit) {
        return fail("no_windows", cand.app_name, "", cand.app_name + " has no open windows with tabs");
      }
    } catch (e) {
      const msg = String(e && e.message || e);
      if (isAutomationDenied(msg)) {
        if (req.explicit) {
          return fail("automation_denied", cand.app_name, "", msg);
        }
        lastAutoErr = { browser: cand.app_name, msg: msg };
        continue;
      }
      if (req.explicit) {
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

  if (req.list_tabs) {
    const tabList = matchedListTabs !== null ? matchedListTabs : collectMatchingTabs(selectedWins, family);
    if (req.window_index > 0 && tabList.length === 0) {
      let foundWin = false;
      for (let wi = 0; wi < selectedWins.list.length; wi++) {
        if (selectedWins.list[wi].windowIndex === req.window_index) foundWin = true;
      }
      if (!foundWin) {
        return fail("tab_not_found", spec.app_name, "", "window_index " + req.window_index + " not found in " + spec.app_name + " (open windows with tabs: " + selectedWins.list.length + ")");
      }
    }
    return JSON.stringify({
      ok: true,
      browser: spec.app_name,
      bundle_id: spec.bundle_id,
      tabs: tabList
    });
  }

  let targetWinObj = null;
  let targetTab = null;
  let targetTabIdx = 0;

  if (hasTabFilter && req.tab_index === 0) {
    const hit = matchedTabHit || findFirstMatchingTab(selectedWins, family);
    if (!hit) {
      const scopeDesc = checkedBrowsers.length > 1 ? checkedBrowsers.join(", ") : spec.app_name;
      return fail("tab_not_found", spec.app_name, "", "no tab in " + scopeDesc + " matched the requested url_contains/title_contains filter");
    }
    targetWinObj = hit.winObj;
    targetTab = hit.tab;
    targetTabIdx = hit.tabIdx;
  } else {
    if (req.window_index > 0) {
      for (let wi = 0; wi < selectedWins.list.length; wi++) {
        if (selectedWins.list[wi].windowIndex === req.window_index) {
          targetWinObj = selectedWins.list[wi];
          break;
        }
      }
      if (!targetWinObj) {
        return fail("tab_not_found", spec.app_name, "", "window_index " + req.window_index + " not found in " + spec.app_name + " (open windows with tabs: " + selectedWins.list.length + ")");
      }
    } else {
      targetWinObj = selectedWins.list[0];
    }

    if (req.tab_index > 0) {
      if (req.tab_index > targetWinObj.tabs.length) {
        return fail("tab_not_found", spec.app_name, "", "tab_index " + req.tab_index + " out of range (1.." + targetWinObj.tabs.length + ") in " + spec.app_name + " window " + targetWinObj.windowIndex);
      }
      targetTabIdx = req.tab_index;
      targetTab = targetWinObj.tabs[req.tab_index - 1];
    } else {
      targetTabIdx = getActiveTabIndex(targetWinObj.win, targetWinObj.tabs, family);
      if (targetTabIdx >= 1 && targetTabIdx <= targetWinObj.tabs.length) {
        targetTab = targetWinObj.tabs[targetTabIdx - 1];
      } else {
        targetTabIdx = 1;
        targetTab = targetWinObj.tabs[0];
      }
    }
  }

  const tabURL = getTabURL(targetTab);
  const tabTitle = getTabTitle(targetTab, family);

  if (isInternalURL(tabURL)) {
    return fail("internal_page", spec.app_name, tabURL, "internal browser page cannot be scripted");
  }

  const jsCode = buildInPageExtractJS({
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
      if (family === "safari" && (req.format || "text") === "text" && !req.selector && !req.include_links) {
        try {
          const fallbackText = safeStr(() => targetTab.text());
          return JSON.stringify({
            ok: true,
            browser: spec.app_name,
            bundle_id: spec.bundle_id,
            window_index: targetWinObj.windowIndex,
            tab_index: targetTabIdx,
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

  let extracted;
  try {
    extracted = JSON.parse(rawResult);
  } catch (e) {
    return fail("error", spec.app_name, tabURL, "failed to parse extracted page JSON: " + e.message);
  }
  if (extracted.selector_error) {
    return fail("selector_error", spec.app_name, tabURL, extracted.selector_error);
  }
  if (extracted.extract_error) {
    return fail("error", spec.app_name, tabURL, extracted.extract_error);
  }

  let hint = "";
  if (req.selector && extracted.matched_count === 0) {
    hint = "CSS selector matched 0 elements on this page";
  }

  return JSON.stringify({
    ok: true,
    browser: spec.app_name,
    bundle_id: spec.bundle_id,
    window_index: targetWinObj.windowIndex,
    tab_index: targetTabIdx,
    title: tabTitle,
    url: tabURL,
    format: req.format || "text",
    selector: req.selector || "",
    matched_count: extracted.matched_count,
    content: extracted.content || "",
    source_truncated: !!extracted.source_truncated,
    links: req.include_links ? (extracted.links || []) : undefined,
    hint: hint
  });
}
`
