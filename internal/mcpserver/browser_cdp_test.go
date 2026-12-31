package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCDPServer struct {
	srv *httptest.Server

	mu             sync.Mutex
	targets        []cdpTargetInfo
	sessions       map[string]string // sessionID -> targetID
	activeTarget   string
	navHistory     []map[string]any
	navIdx         int
	inputEvents    []map[string]any
	insertedText   []string
	uploadedFiles  []string
	emulateParams  map[string]any
	waitPolls      int
	pngBase64      string
	shotBase64     string
	lastShotParams map[string]any
	evalDelay      time.Duration
	sendDelay      time.Duration
}

func newFakeCDPServer(t *testing.T) *fakeCDPServer {
	t.Helper()

	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	f := &fakeCDPServer{
		targets: []cdpTargetInfo{
			{ID: "T1", Type: "page", Title: "Dashboard", URL: "http://localhost:3000/dashboard"},
			{ID: "T2", Type: "page", Title: "Docs", URL: "http://localhost:3000/docs"},
			{ID: "W1", Type: "service_worker", Title: "sw.js", URL: "http://localhost:3000/sw.js"},
		},
		sessions:     make(map[string]string),
		activeTarget: "T1",
		navHistory: []map[string]any{
			{"id": 10, "url": "http://localhost:3000/home", "title": "Home"},
			{"id": 11, "url": "http://localhost:3000/dashboard", "title": "Dashboard"},
			{"id": 12, "url": "http://localhost:3000/settings", "title": "Settings"},
		},
		navIdx:    1,
		pngBase64: base64.StdEncoding.EncodeToString(buf.Bytes()),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		wsBase := "ws://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Browser":              "Chrome/136.0.0.0",
			"Protocol-Version":     "1.3",
			"webSocketDebuggerUrl": wsBase + "/devtools/browser/main",
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		wsBase := "ws://" + r.Host
		f.mu.Lock()
		list := make([]cdpTargetInfo, len(f.targets))
		for i, tgt := range f.targets {
			tgt.WebSocketDebuggerURL = wsBase + "/devtools/page/" + tgt.ID
			list[i] = tgt
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("/devtools/browser/main", f.handleBrowserWS)

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCDPServer) handleBrowserWS(w http.ResponseWriter, r *http.Request) {
	ws, err := upgradeTestWS(w, r)
	if err != nil {
		return
	}
	defer ws.Close()

	var writeMu sync.Mutex
	sendJSON := func(v any) {
		b, _ := json.Marshal(v)
		writeMu.Lock()
		_ = ws.WriteText(b)
		writeMu.Unlock()
	}

	for {
		op, payload, err := ws.ReadFrame()
		if err != nil || op == 0x8 {
			return
		}
		if op != 0x1 {
			continue
		}
		var req struct {
			ID        int64          `json:"id"`
			SessionID string         `json:"sessionId"`
			Method    string         `json:"method"`
			Params    map[string]any `json:"params"`
		}
		if json.Unmarshal(payload, &req) != nil {
			continue
		}

		reply := func(result any) {
			resp := map[string]any{"id": req.ID, "result": result}
			if req.SessionID != "" {
				resp["sessionId"] = req.SessionID
			}
			sendJSON(resp)
		}
		replyErr := func(code int, msg string) {
			resp := map[string]any{"id": req.ID, "error": map[string]any{"code": code, "message": msg}}
			if req.SessionID != "" {
				resp["sessionId"] = req.SessionID
			}
			sendJSON(resp)
		}

		switch req.Method {
		case "Browser.getVersion":
			reply(map[string]any{"product": "Chrome/136.0.0.0", "protocolVersion": "1.3"})

		case "Target.getTargets":
			f.mu.Lock()
			infos := make([]map[string]any, 0, len(f.targets))
			for _, tgt := range f.targets {
				infos = append(infos, map[string]any{
					"targetId": tgt.ID,
					"type":     tgt.Type,
					"title":    tgt.Title,
					"url":      tgt.URL,
				})
			}
			f.mu.Unlock()
			reply(map[string]any{"targetInfos": infos})

		case "Target.attachToTarget":
			tid, _ := req.Params["targetId"].(string)
			sid := "sess-" + tid
			f.mu.Lock()
			f.sessions[sid] = tid
			f.mu.Unlock()
			reply(map[string]any{"sessionId": sid})

		case "Target.createTarget":
			newURL, _ := req.Params["url"].(string)
			f.mu.Lock()
			newID := fmt.Sprintf("T%d", len(f.targets)+1)
			f.targets = append(f.targets, cdpTargetInfo{
				ID:    newID,
				Type:  "page",
				Title: "Opened Page",
				URL:   newURL,
			})
			f.mu.Unlock()
			reply(map[string]any{"targetId": newID})

		case "Target.activateTarget":
			tid, _ := req.Params["targetId"].(string)
			f.mu.Lock()
			f.activeTarget = tid
			f.mu.Unlock()
			reply(map[string]any{})

		case "Target.closeTarget":
			tid, _ := req.Params["targetId"].(string)
			f.mu.Lock()
			next := make([]cdpTargetInfo, 0, len(f.targets))
			for _, tgt := range f.targets {
				if tgt.ID != tid {
					next = append(next, tgt)
				}
			}
			f.targets = next
			f.mu.Unlock()
			reply(map[string]any{"success": true})

		case "Runtime.enable":
			reply(map[string]any{})
			// Emit synthetic console + exception events immediately after attach!
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Runtime.consoleAPICalled",
				"params": map[string]any{
					"type": "error",
					"args": []map[string]any{{"type": "string", "value": "API 500 boom"}},
					"stackTrace": map[string]any{
						"callFrames": []map[string]any{{"url": "http://localhost:3000/app.js", "lineNumber": 41, "columnNumber": 7}},
					},
				},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Runtime.exceptionThrown",
				"params": map[string]any{
					"exceptionDetails": map[string]any{
						"text":       "Uncaught",
						"url":        "http://localhost:3000/app.js",
						"lineNumber": 99,
						"exception":  map[string]any{"description": "TypeError: Cannot read properties of null"},
					},
				},
			})

		case "Network.enable":
			reply(map[string]any{})
			// Emit one healthy request + one failing 500 API request with sensitive headers to verify redaction.
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.requestWillBeSent",
				"params": map[string]any{
					"requestId": "req-ok",
					"type":      "Fetch",
					"request": map[string]any{
						"url":    "http://localhost:3000/api/health",
						"method": "GET",
						"headers": map[string]any{
							"Authorization": "Bearer super-secret-token",
							"Accept":        "application/json",
						},
					},
				},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.responseReceived",
				"params": map[string]any{
					"requestId": "req-ok",
					"type":      "Fetch",
					"response": map[string]any{
						"url":        "http://localhost:3000/api/health",
						"status":     200,
						"statusText": "OK",
						"mimeType":   "application/json",
						"headers": map[string]any{
							"Set-Cookie":   "sid=secret-cookie",
							"Content-Type": "application/json",
						},
					},
				},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.loadingFinished",
				"params":    map[string]any{"requestId": "req-ok", "encodedDataLength": 42},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.requestWillBeSent",
				"params": map[string]any{
					"requestId": "req-fail",
					"type":      "XHR",
					"request": map[string]any{
						"url":    "http://localhost:3000/api/orders",
						"method": "POST",
						"headers": map[string]any{
							"Cookie":   "session=raw-cookie",
							"X-Custom": "visible",
						},
					},
				},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.responseReceived",
				"params": map[string]any{
					"requestId": "req-fail",
					"type":      "XHR",
					"response": map[string]any{
						"url":        "http://localhost:3000/api/orders",
						"status":     500,
						"statusText": "Internal Server Error",
						"mimeType":   "application/json",
						"headers":    map[string]any{"X-Request-Id": "r-500"},
					},
				},
			})
			sendJSON(map[string]any{
				"sessionId": req.SessionID,
				"method":    "Network.loadingFinished",
				"params":    map[string]any{"requestId": "req-fail", "encodedDataLength": 64},
			})

		case "Network.getResponseBody":
			rid, _ := req.Params["requestId"].(string)
			if rid == "req-fail" {
				reply(map[string]any{"body": `{"error":"db timeout"}`, "base64Encoded": false})
			} else {
				reply(map[string]any{"body": `{"ok":true}`, "base64Encoded": false})
			}

		case "Page.enable", "Log.enable", "DOM.enable":
			reply(map[string]any{})

		case "Page.navigate":
			destURL, _ := req.Params["url"].(string)
			f.mu.Lock()
			tid := f.sessions[req.SessionID]
			for i := range f.targets {
				if f.targets[i].ID == tid {
					f.targets[i].URL = destURL
					f.targets[i].Title = "Navigated"
				}
			}
			f.mu.Unlock()
			reply(map[string]any{"frameId": "F1"})
			sendJSON(map[string]any{"sessionId": req.SessionID, "method": "Page.frameNavigated", "params": map[string]any{"frame": map[string]any{"url": destURL}}})
			sendJSON(map[string]any{"sessionId": req.SessionID, "method": "Page.loadEventFired", "params": map[string]any{}})

		case "Page.reload":
			reply(map[string]any{})
			sendJSON(map[string]any{"sessionId": req.SessionID, "method": "Page.loadEventFired", "params": map[string]any{}})

		case "Page.getNavigationHistory":
			f.mu.Lock()
			idx := f.navIdx
			hist := f.navHistory
			f.mu.Unlock()
			reply(map[string]any{"currentIndex": idx, "entries": hist})

		case "Page.navigateToHistoryEntry":
			entryID := int(req.Params["entryId"].(float64))
			f.mu.Lock()
			for i, h := range f.navHistory {
				if h["id"].(int) == entryID {
					f.navIdx = i
					tid := f.sessions[req.SessionID]
					for ti := range f.targets {
						if f.targets[ti].ID == tid {
							f.targets[ti].URL = h["url"].(string)
							f.targets[ti].Title = h["title"].(string)
						}
					}
				}
			}
			f.mu.Unlock()
			reply(map[string]any{})

		case "Page.captureScreenshot":
			f.mu.Lock()
			cp := make(map[string]any, len(req.Params))
			for k, v := range req.Params {
				cp[k] = v
			}
			f.lastShotParams = cp
			data := f.shotBase64
			if data == "" {
				data = f.pngBase64
			}
			f.mu.Unlock()
			reply(map[string]any{"data": data})

		case "Input.dispatchMouseEvent", "Input.dispatchKeyEvent":
			f.mu.Lock()
			f.inputEvents = append(f.inputEvents, map[string]any{"method": req.Method, "params": req.Params})
			f.mu.Unlock()
			reply(map[string]any{})

		case "Input.insertText":
			txt, _ := req.Params["text"].(string)
			f.mu.Lock()
			f.insertedText = append(f.insertedText, txt)
			f.mu.Unlock()
			reply(map[string]any{})

		case "DOM.getDocument":
			reply(map[string]any{"root": map[string]any{"nodeId": 1}})

		case "DOM.querySelector":
			reply(map[string]any{"nodeId": 42})

		case "DOM.setFileInputFiles":
			if rawFiles, ok := req.Params["files"].([]any); ok {
				f.mu.Lock()
				for _, rf := range rawFiles {
					f.uploadedFiles = append(f.uploadedFiles, fmt.Sprint(rf))
				}
				f.mu.Unlock()
			}
			reply(map[string]any{})

		case "Emulation.setDeviceMetricsOverride", "Emulation.setUserAgentOverride", "Emulation.clearDeviceMetricsOverride":
			f.mu.Lock()
			f.emulateParams = map[string]any{"method": req.Method, "params": req.Params}
			f.mu.Unlock()
			reply(map[string]any{})

		case "Performance.getMetrics":
			f.mu.Lock()
			delay := f.sendDelay
			f.mu.Unlock()
			if delay > 0 {
				go func(d time.Duration) {
					time.Sleep(d)
					reply(map[string]any{"metrics": []map[string]any{{"name": "Nodes", "value": 128}}})
				}(delay)
			} else {
				reply(map[string]any{"metrics": []map[string]any{{"name": "Nodes", "value": 128}}})
			}

		case "Runtime.evaluate":
			expr, _ := req.Params["expression"].(string)
			f.mu.Lock()
			delay := f.evalDelay
			f.mu.Unlock()
			respondEval := func(res map[string]any) {
				if delay > 0 {
					go func(d time.Duration) {
						time.Sleep(d)
						reply(res)
					}(delay)
				} else {
					reply(res)
				}
			}
			switch {
			case strings.Contains(expr, "document.readyState"):
				respondEval(map[string]any{"result": map[string]any{"type": "string", "value": "complete"}})
			case strings.Contains(expr, "location.href || ''"):
				f.mu.Lock()
				tid := f.sessions[req.SessionID]
				curTitle, curURL := "Dashboard", "http://localhost:3000/dashboard"
				for _, tgt := range f.targets {
					if tgt.ID == tid {
						curTitle, curURL = tgt.Title, tgt.URL
					}
				}
				f.mu.Unlock()
				reply(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"title": curTitle, "url": curURL}}})
			case strings.Contains(expr, "const __opts ="):
				respondEval(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{
					"title":            "Dashboard",
					"url":              "http://localhost:3000/dashboard",
					"content":          "Welcome to CDP Dashboard",
					"source_truncated": false,
					"matched_count":    1,
					"links":            []map[string]any{{"text": "Docs", "href": "http://localhost:3000/docs"}},
				}}})
			case strings.Contains(expr, "getBoundingClientRect"):
				if strings.Contains(expr, "window.getComputedStyle") {
					// wait_for poll: match on 2nd poll.
					f.mu.Lock()
					f.waitPolls++
					matched := f.waitPolls >= 2
					f.mu.Unlock()
					respondEval(map[string]any{"result": map[string]any{"type": "boolean", "value": matched}})
				} else {
					respondEval(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"x": 120.5, "y": 240.0, "width": 80.0, "height": 32.0}}})
				}
			case strings.Contains(expr, "isContentEditable") || strings.Contains(expr, `dispatchEvent(new Event("change"`):
				respondEval(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"ok": true}}})
			case strings.Contains(expr, "await fetch"):
				respondEval(map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"status": 200, "async": true}}})
			default:
				respondEval(map[string]any{"result": map[string]any{"type": "string", "value": "eval-ok"}})
			}

		default:
			replyErr(-32601, "method not found: "+req.Method)
		}
	}
}

func TestNativeCDPEndToEndToolsAndBrowserTab(t *testing.T) {
	fake := newFakeCDPServer(t)

	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      noopCUABackend{},
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	defer srv.Close()

	call := func(name string, args map[string]any) (toolOutput, error) {
		raw, _ := json.Marshal(args)
		return srv.invokeLocalTool(context.Background(), name, raw)
	}

	// 1. Non-loopback cdp_url rejected.
	if _, err := call("browser_cdp", map[string]any{"action": "connect", "cdp_url": "http://example.com:9222"}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback rejection, got: %v", err)
	}

	// 2. Connect to fake loopback CDP server & list targets.
	connOut, err := call("browser_cdp", map[string]any{"action": "connect", "cdp_url": fake.srv.URL})
	if err != nil {
		t.Fatalf("browser_cdp connect failed: %v", err)
	}
	var connRes BrowserCDPResult
	if err := json.Unmarshal([]byte(connOut.Text), &connRes); err != nil || !connRes.Connected || len(connRes.Targets) != 2 {
		t.Fatalf("unexpected connect result: %+v err=%v", connRes, err)
	}

	// 3. Targets with include_all_targets=true includes service_worker.
	tgtOut, err := call("browser_cdp", map[string]any{"action": "targets", "include_all_targets": true})
	if err != nil {
		t.Fatalf("targets failed: %v", err)
	}
	var tgtRes BrowserCDPResult
	_ = json.Unmarshal([]byte(tgtOut.Text), &tgtRes)
	if len(tgtRes.Targets) != 3 {
		t.Fatalf("expected 3 total targets (incl. service_worker), got %+v", tgtRes.Targets)
	}

	// 4. Attach to T1 so Console & Network events stream into ring buffers.
	if _, err := call("browser_cdp", map[string]any{"action": "attach", "target_id": "T1"}); err != nil {
		t.Fatalf("attach failed: %v", err)
	}
	// Give async reader goroutine a moment to ingest the pushed Console/Network frames.
	deadline := time.Now().Add(2 * time.Second)
	var consRes BrowserCDPResult
	for time.Now().Before(deadline) {
		out, err := call("browser_cdp", map[string]any{"action": "console", "target_id": "T1"})
		if err != nil {
			t.Fatalf("console failed: %v", err)
		}
		_ = json.Unmarshal([]byte(out.Text), &consRes)
		if consRes.ConsoleCount >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if consRes.ConsoleCount < 2 {
		t.Fatalf("expected >=2 console/exception entries, got %+v", consRes)
	}

	// Filter console by level=exception.
	excOut, err := call("browser_cdp", map[string]any{"action": "console", "target_id": "T1", "level": "exception"})
	if err != nil {
		t.Fatalf("console exception filter failed: %v", err)
	}
	var excRes BrowserCDPResult
	_ = json.Unmarshal([]byte(excOut.Text), &excRes)
	if len(excRes.Console) != 1 || !strings.Contains(excRes.Console[0].Text, "Cannot read properties of null") {
		t.Fatalf("unexpected exception console filter result: %+v", excRes)
	}

	// 5. Network capture: verify failed_only=true, header redaction, and response body fetch.
	netOut, err := call("browser_cdp", map[string]any{"action": "network", "target_id": "T1", "failed_only": true, "include_headers": true})
	if err != nil {
		t.Fatalf("network failed_only failed: %v", err)
	}
	var netRes BrowserCDPResult
	_ = json.Unmarshal([]byte(netOut.Text), &netRes)
	if len(netRes.Network) != 1 || netRes.Network[0].RequestID != "req-fail" || netRes.Network[0].Status != 500 {
		t.Fatalf("unexpected failed network entries: %+v", netRes)
	}
	if netRes.Network[0].RequestHeaders["Cookie"] != "[REDACTED]" || netRes.Network[0].RequestHeaders["X-Custom"] != "visible" {
		t.Fatalf("expected Cookie redacted and X-Custom visible, got: %+v", netRes.Network[0].RequestHeaders)
	}

	// Also verify Authorization and Set-Cookie redacted on req-ok, and fetch response body on req-fail.
	okReqOut, err := call("browser_cdp", map[string]any{"action": "network", "target_id": "T1", "request_id": "req-ok"})
	if err != nil {
		t.Fatalf("network request_id req-ok failed: %v", err)
	}
	var okReqRes BrowserCDPResult
	_ = json.Unmarshal([]byte(okReqOut.Text), &okReqRes)
	if okReqRes.Request == nil || okReqRes.Request.RequestHeaders["Authorization"] != "[REDACTED]" || okReqRes.Request.ResponseHeaders["Set-Cookie"] != "[REDACTED]" {
		t.Fatalf("expected Authorization & Set-Cookie redacted, got: %+v", okReqRes.Request)
	}

	bodyOut, err := call("browser_cdp", map[string]any{"action": "network", "target_id": "T1", "request_id": "req-fail", "include_body": true})
	if err != nil {
		t.Fatalf("network include_body failed: %v", err)
	}
	var bodyRes BrowserCDPResult
	_ = json.Unmarshal([]byte(bodyOut.Text), &bodyRes)
	if !strings.Contains(bodyRes.ResponseBody, "db timeout") {
		t.Fatalf("expected response body with 'db timeout', got: %+v", bodyRes)
	}

	// 6. Async Promise JS eval via browser_cdp AND via browser_eval(target_id=...).
	evalOut, err := call("browser_cdp", map[string]any{
		"action":                "eval",
		"target_id":             "T1",
		"expected_url_contains": "localhost:3000/dashboard",
		"script":                "const r = await fetch('/api/health'); return r;",
	})
	if err != nil {
		t.Fatalf("browser_cdp eval failed: %v", err)
	}
	if !strings.Contains(evalOut.Text, `"async": true`) {
		t.Fatalf("unexpected async eval output: %s", evalOut.Text)
	}

	beOut, err := call("browser_eval", map[string]any{
		"target_id":             "T1",
		"expected_url_contains": "localhost:3000",
		"script":                "await fetch('/api/health')",
	})
	if err != nil || !strings.Contains(beOut.Text, `"backend": "cdp"`) {
		t.Fatalf("browser_eval CDP route failed: err=%v out=%s", err, beOut.Text)
	}

	// 7. browser_read_page routes via CDP when target_id or cdp_url is passed.
	rpOut, err := call("browser_read_page", map[string]any{
		"target_id":     "T1",
		"format":        "markdown",
		"selector":      "main",
		"include_links": true,
	})
	if err != nil || !strings.Contains(rpOut.Text, "Welcome to CDP Dashboard") || !strings.Contains(rpOut.Text, `"backend": "cdp"`) {
		t.Fatalf("browser_read_page CDP route failed: err=%v out=%s", err, rpOut.Text)
	}

	// 8. Screenshot returns imageContent block + dimensions + optional save_temp.
	shotOut, err := call("browser_cdp", map[string]any{
		"action":    "screenshot",
		"target_id": "T1",
		"full_page": true,
		"save_temp": true,
	})
	if err != nil {
		t.Fatalf("screenshot failed: %v", err)
	}
	if len(shotOut.Images) != 1 || shotOut.Images[0].MimeType != "image/png" {
		t.Fatalf("expected 1 PNG image block, got %+v", shotOut.Images)
	}
	var shotRes BrowserCDPResult
	_ = json.Unmarshal([]byte(shotOut.Text), &shotRes)
	if shotRes.ImageWidth != 4 || shotRes.ImageHeight != 3 || shotRes.SavedPath == "" {
		t.Fatalf("unexpected screenshot metadata: %+v", shotRes)
	}
	_ = os.Remove(shotRes.SavedPath)

	// 9. Click, fill, type, press_key, wait_for, set_files, emulate, send (and cookie-method blocklist).
	if _, err := call("browser_cdp", map[string]any{"action": "click", "target_id": "T1", "selector": "button.save"}); err != nil {
		t.Fatalf("click failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "fill", "target_id": "T1", "selector": "textarea", "text": "中文测试", "press_enter": true}); err != nil {
		t.Fatalf("fill failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "press_key", "target_id": "T1", "key": "Escape", "modifiers": []string{"shift"}}); err != nil {
		t.Fatalf("press_key failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "wait_for", "target_id": "T1", "selector": ".toast", "timeout_ms": 3000}); err != nil {
		t.Fatalf("wait_for failed: %v", err)
	}
	tmpUpload := filepath.Join(t.TempDir(), "upload.txt")
	if err := os.WriteFile(tmpUpload, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "set_files", "target_id": "T1", "selector": "input[type=file]", "files": []string{tmpUpload}}); err != nil {
		t.Fatalf("set_files failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "set_files", "target_id": "T1", "selector": "input[type=file]", "files": []string{"/tmp/../etc/passwd"}}); err == nil {
		t.Fatal("expected path traversal rejection in set_files")
	}
	if _, err := call("browser_cdp", map[string]any{"action": "emulate", "target_id": "T1", "width": 390, "height": 844, "device_scale_factor": 3, "mobile": true}); err != nil {
		t.Fatalf("emulate failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "send", "target_id": "T1", "cdp_method": "Network.getAllCookies"}); err == nil || !strings.Contains(err.Error(), "privacy policy") {
		t.Fatalf("expected cookie dump block on raw send, got: %v", err)
	}
	sendOut, err := call("browser_cdp", map[string]any{"action": "send", "target_id": "T1", "cdp_method": "Performance.getMetrics"})
	if err != nil || !strings.Contains(sendOut.Text, "Nodes") {
		t.Fatalf("raw send Performance.getMetrics failed: err=%v out=%s", err, sendOut.Text)
	}

	// 10. browser_tab full lifecycle over CDP: open, activate, navigate, reload, back, forward, close!
	if _, err := call("browser_tab", map[string]any{"action": "open", "backend": "cdp", "url": "javascript:alert(1)"}); err == nil {
		t.Fatal("expected javascript: URL rejection in browser_tab open")
	}
	openOut, err := call("browser_tab", map[string]any{"action": "open", "backend": "cdp", "url": "http://localhost:3000/new", "wait_until": "none"})
	if err != nil {
		t.Fatalf("browser_tab open failed: %v", err)
	}
	var openRes BrowserTabResult
	_ = json.Unmarshal([]byte(openOut.Text), &openRes)
	if openRes.Backend != "cdp" || openRes.TargetID == "" || openRes.URL != "http://localhost:3000/new" {
		t.Fatalf("unexpected browser_tab open result: %+v", openRes)
	}

	if _, err := call("browser_tab", map[string]any{"action": "activate", "target_id": openRes.TargetID}); err != nil {
		t.Fatalf("browser_tab activate failed: %v", err)
	}
	navOut, err := call("browser_tab", map[string]any{"action": "navigate", "target_id": openRes.TargetID, "url": "http://localhost:3000/after", "wait_until": "load"})
	if err != nil || !strings.Contains(navOut.Text, "http://localhost:3000/after") {
		t.Fatalf("browser_tab navigate failed: err=%v out=%s", err, navOut.Text)
	}
	if _, err := call("browser_tab", map[string]any{"action": "reload", "target_id": openRes.TargetID, "ignore_cache": true}); err != nil {
		t.Fatalf("browser_tab reload failed: %v", err)
	}
	backOut, err := call("browser_tab", map[string]any{"action": "back", "target_id": openRes.TargetID})
	if err != nil || !strings.Contains(backOut.Text, "/home") {
		t.Fatalf("browser_tab back failed: err=%v out=%s", err, backOut.Text)
	}
	fwdOut, err := call("browser_tab", map[string]any{"action": "forward", "target_id": openRes.TargetID})
	if err != nil || !strings.Contains(fwdOut.Text, "/dashboard") {
		t.Fatalf("browser_tab forward failed: err=%v out=%s", err, fwdOut.Text)
	}

	// Blind active-tab close must be refused!
	if _, err := call("browser_tab", map[string]any{"action": "close", "backend": "cdp"}); err == nil || !strings.Contains(err.Error(), "unverified active tab") {
		t.Fatalf("expected blind close refusal, got: %v", err)
	}
	closeOut, err := call("browser_tab", map[string]any{"action": "close", "target_id": openRes.TargetID})
	if err != nil || !strings.Contains(closeOut.Text, `"closed": true`) {
		t.Fatalf("browser_tab close failed: err=%v out=%s", err, closeOut.Text)
	}

	// 11. read_batch rejects mutating browser_tab & browser_cdp; run_batch accepts both!
	if _, err := call("read_batch", map[string]any{
		"steps": []map[string]any{{"tool": "browser_tab", "arguments": map[string]any{"action": "reload", "target_id": "T1"}}},
	}); err == nil {
		t.Fatal("read_batch must reject mutating browser_tab")
	}
	if _, err := call("read_batch", map[string]any{
		"steps": []map[string]any{{"tool": "browser_cdp", "arguments": map[string]any{"action": "status"}}},
	}); err == nil {
		t.Fatal("read_batch must reject browser_cdp")
	}
	rbOut, err := call("run_batch", map[string]any{
		"steps": []map[string]any{
			{"tool": "browser_cdp", "arguments": map[string]any{"action": "status"}},
			{"tool": "browser_tab", "arguments": map[string]any{"action": "activate", "target_id": "T1"}},
		},
	})
	if err != nil || !strings.Contains(rbOut.Text, `"completed_steps": 2`) {
		t.Fatalf("run_batch browser_cdp+browser_tab failed: err=%v out=%s", err, rbOut.Text)
	}

	// 12. Background-only mode rejects visible launch (headless=false).
	if _, err := call("browser_cdp", map[string]any{"action": "launch", "headless": false}); err == nil || !strings.Contains(err.Error(), "--background-only") {
		t.Fatalf("expected --background-only rejection for headless=false launch, got: %v", err)
	}

	// 13. close_browser disconnects cleanly.
	if _, err := call("browser_cdp", map[string]any{"action": "close_browser"}); err != nil {
		t.Fatalf("close_browser failed: %v", err)
	}
}

func TestReadDevToolsActivePortFile(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	p := filepath.Join(t.TempDir(), "DevToolsActivePort")
	if err := os.WriteFile(p, []byte(port+"\n/devtools/browser/test-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	httpURL, wsURL, ok := readDevToolsActivePortFile(p)
	if !ok || httpURL != "http://127.0.0.1:"+port || wsURL != "ws://127.0.0.1:"+port+"/devtools/browser/test-id" {
		t.Fatalf("unexpected DevToolsActivePort parse: ok=%v http=%q ws=%q", ok, httpURL, wsURL)
	}
}

func TestLooksLikeStatementBodyHandlesIIFE(t *testing.T) {
	if looksLikeStatementBody("(() => {\n  const x = 1;\n  return x;\n})()") {
		t.Fatal("multi-line IIFE must be treated as an expression, not a statement body")
	}
	if looksLikeStatementBody("({a: 1,\nb: 2})") {
		t.Fatal("parenthesized object literal must be treated as an expression")
	}
	if !looksLikeStatementBody("const x = 1;\nreturn x;") {
		t.Fatal("const + return script must be treated as a statement body")
	}
	if !looksLikeStatementBody("return document.title;") {
		t.Fatal("return statement must be treated as a statement body")
	}
}

// TestNativeCDPLiveHeadlessChromeSmoke runs an opt-in live test against a real
// locally installed Chromium/Chrome binary when GBX_TEST_LIVE_CDP=1 is set.
func TestNativeCDPLiveHeadlessChromeSmoke(t *testing.T) {
	if os.Getenv("GBX_TEST_LIVE_CDP") != "1" {
		t.Skip("set GBX_TEST_LIVE_CDP=1 to run live headless Chrome CDP smoke test")
	}

	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fail":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"missing item"}`))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html>
<html><head><title>GBX Live CDP</title></head>
<body>
  <main><h1>Live CDP Page</h1><input id="note" /><button id="go" onclick="document.getElementById('out').textContent=document.getElementById('note').value">Go</button><div id="out"></div></main>
  <script>
    console.error("live-console-err");
    fetch("/api/fail");
  </script>
</body></html>`))
		}
	}))
	defer pageSrv.Close()

	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      noopCUABackend{},
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	defer srv.Close()

	call := func(name string, args map[string]any) (toolOutput, error) {
		raw, _ := json.Marshal(args)
		return srv.invokeLocalTool(context.Background(), name, raw)
	}

	launchOut, err := call("browser_cdp", map[string]any{
		"action":    "launch",
		"headless":  true,
		"ephemeral": true,
		"url":       "about:blank",
	})
	if err != nil {
		t.Fatalf("live launch failed: %v", err)
	}
	var launchRes BrowserCDPResult
	if err := json.Unmarshal([]byte(launchOut.Text), &launchRes); err != nil || !launchRes.Connected || len(launchRes.Targets) == 0 {
		t.Fatalf("unexpected live launch result: %+v err=%v", launchRes, err)
	}
	tid := launchRes.Targets[0].TargetID

	if _, err := call("browser_tab", map[string]any{
		"action":     "navigate",
		"target_id":  tid,
		"url":        pageSrv.URL + "/",
		"wait_until": "load",
	}); err != nil {
		t.Fatalf("live navigate failed: %v", err)
	}

	// Wait briefly for page inline script console.error + fetch("/api/fail") to settle.
	deadline := time.Now().Add(4 * time.Second)
	var gotConsole, gotNetwork bool
	var failReqID string
	for time.Now().Before(deadline) && (!gotConsole || !gotNetwork) {
		if !gotConsole {
			if out, err := call("browser_cdp", map[string]any{"action": "console", "target_id": tid, "level": "error"}); err == nil && strings.Contains(out.Text, "live-console-err") {
				gotConsole = true
			}
		}
		if !gotNetwork {
			if out, err := call("browser_cdp", map[string]any{"action": "network", "target_id": tid, "failed_only": true}); err == nil {
				var nr BrowserCDPResult
				if json.Unmarshal([]byte(out.Text), &nr) == nil {
					for _, req := range nr.Network {
						if strings.Contains(req.URL, "/api/fail") && req.Status == 404 {
							gotNetwork = true
							failReqID = req.RequestID
						}
					}
				}
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !gotConsole || !gotNetwork {
		t.Fatalf("expected live console & network 404 capture: gotConsole=%v gotNetwork=%v", gotConsole, gotNetwork)
	}

	// Fetch 404 response body.
	bodyOut, err := call("browser_cdp", map[string]any{"action": "network", "target_id": tid, "request_id": failReqID, "include_body": true})
	if err != nil || !strings.Contains(bodyOut.Text, "missing item") {
		t.Fatalf("expected live response body, got err=%v out=%s", err, bodyOut.Text)
	}

	// Fill input + click button + async eval + screenshot.
	if _, err := call("browser_cdp", map[string]any{"action": "fill", "target_id": tid, "selector": "#note", "text": "你好CDP"}); err != nil {
		t.Fatalf("live fill failed: %v", err)
	}
	if _, err := call("browser_cdp", map[string]any{"action": "click", "target_id": tid, "selector": "#go"}); err != nil {
		t.Fatalf("live click failed: %v", err)
	}
	evalOut, err := call("browser_cdp", map[string]any{"action": "eval", "target_id": tid, "script": "await Promise.resolve(document.getElementById('out').textContent)"})
	if err != nil || !strings.Contains(evalOut.Text, "你好CDP") {
		t.Fatalf("expected live CJK fill+click+async eval result, got err=%v out=%s", err, evalOut.Text)
	}
	shotOut, err := call("browser_cdp", map[string]any{"action": "screenshot", "target_id": tid})
	if err != nil || len(shotOut.Images) != 1 {
		t.Fatalf("live screenshot failed: err=%v images=%d", err, len(shotOut.Images))
	}

	// Open second tab and close it cleanly via browser_tab.
	openOut, err := call("browser_tab", map[string]any{"action": "open", "backend": "cdp", "url": pageSrv.URL + "/tab2"})
	if err != nil {
		t.Fatalf("live browser_tab open failed: %v", err)
	}
	var openRes BrowserTabResult
	_ = json.Unmarshal([]byte(openOut.Text), &openRes)
	if _, err := call("browser_tab", map[string]any{"action": "close", "target_id": openRes.TargetID}); err != nil {
		t.Fatalf("live browser_tab close failed: %v", err)
	}

	if _, err := call("browser_cdp", map[string]any{"action": "close_browser"}); err != nil {
		t.Fatalf("live close_browser failed: %v", err)
	}
}

type noopCUABackend struct{}

func (noopCUABackend) Call(context.Context, string, map[string]any) (json.RawMessage, error) {
	return json.RawMessage(`{"windows":[]}`), nil
}
func (noopCUABackend) Close() error { return nil }

func makePatternTestImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// High-frequency textured gradient so JPEG/PNG bytes vary realistically with dimensions & quality.
			v := uint8((x*7 + y*13 + ((x/16)^(y/16))*31) & 0xff)
			r := uint8((x*255)/w) ^ (v & 0x3f)
			g := uint8((y*255)/h) ^ ((v >> 2) & 0x3f)
			b := v
			i := y*img.Stride + x*4
			img.Pix[i+0] = r
			img.Pix[i+1] = g
			img.Pix[i+2] = b
			img.Pix[i+3] = 255
		}
	}
	return img
}

func TestNormalizeJPEGQualityFloatAndInt(t *testing.T) {
	floatPtr := func(v float64) *float64 { return &v }
	intCases := []struct {
		in   *float64
		defQ int
		want int
	}{
		{nil, 85, 85},
		{nil, 0, 0},
		{floatPtr(0), 85, 85},
		{floatPtr(-5), 85, 85},
		{floatPtr(math.NaN()), 85, 85},
		{floatPtr(math.Inf(1)), 85, 85},
		{floatPtr(0.001), 85, 1},
		{floatPtr(0.7), 85, 70},
		{floatPtr(0.85), 85, 85},
		{floatPtr(1.0), 85, 100},
		{floatPtr(2), 85, 2},
		{floatPtr(70), 85, 70},
		{floatPtr(75.6), 85, 76},
		{floatPtr(100), 85, 100},
		{floatPtr(150), 85, 100},
	}
	for _, tc := range intCases {
		if got := normalizeJPEGQualityInt(tc.in, tc.defQ); got != tc.want {
			t.Errorf("normalizeJPEGQualityInt(%v, %d) = %d, want %d", tc.in, tc.defQ, got, tc.want)
		}
	}

	floatCases := []struct {
		in   float64
		want float64
	}{
		{0, 0.85},
		{-1, 0.85},
		{math.NaN(), 0.85},
		{0.001, 0.01},
		{0.7, 0.7},
		{0.85, 0.85},
		{1.0, 1.0},
		{70, 0.7},
		{75.6, 0.76},
		{100, 1.0},
		{150, 1.0},
	}
	for _, tc := range floatCases {
		got := normalizeJPEGQualityFloat(tc.in)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("normalizeJPEGQualityFloat(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}

	// Verify ui_screenshot normalizes integer 1..100 and float 0..1 qualities before forwarding.
	rec := &recordingCUABackend{}
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      rec,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	defer srv.Close()

	for _, tc := range []struct {
		raw  string
		want float64
	}{
		{`{"window_id":101,"format":"jpeg","quality":70}`, 0.7},
		{`{"window_id":101,"format":"jpeg","quality":0.7}`, 0.7},
		{`{"window_id":101,"format":"jpeg","quality":100}`, 1.0},
		{`{"window_id":101,"format":"jpeg","quality":150}`, 1.0},
	} {
		if _, err := srv.toolUIScreenshot(context.Background(), json.RawMessage(tc.raw)); err != nil {
			t.Fatalf("toolUIScreenshot(%s) failed: %v", tc.raw, err)
		}
		last := rec.params[len(rec.params)-1]
		gotQ, ok := last["quality"].(float64)
		if !ok || math.Abs(gotQ-tc.want) > 1e-9 {
			t.Fatalf("toolUIScreenshot(%s) forwarded quality=%#v, want %v", tc.raw, last["quality"], tc.want)
		}
	}
}

func TestBrowserCDPScreenshotQualityAndDownscaling(t *testing.T) {
	fake := newFakeCDPServer(t)

	// Encode a realistic 2000x1129 JPEG (matching the real session log).
	src2000 := makePatternTestImage(2000, 1129)
	var jpg2000 bytes.Buffer
	if err := jpeg.Encode(&jpg2000, src2000, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw2000Bytes := jpg2000.Bytes()
	fake.mu.Lock()
	fake.shotBase64 = base64.StdEncoding.EncodeToString(raw2000Bytes)
	fake.mu.Unlock()

	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		BackgroundOnly:  true,
		CUABackend:      noopCUABackend{},
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	defer srv.Close()

	call := func(args map[string]any) (toolOutput, error) {
		raw, _ := json.Marshal(args)
		return srv.invokeLocalTool(context.Background(), "browser_cdp", raw)
	}
	if _, err := call(map[string]any{"action": "connect", "cdp_url": fake.srv.URL}); err != nil {
		t.Fatalf("connect: %v", err)
	}

	// 1. Float quality=0.7 (real session failure case) + default max_dim=1280 downscale.
	out, err := call(map[string]any{
		"action":    "screenshot",
		"target_id": "T1",
		"format":    "jpeg",
		"quality":   0.7,
	})
	if err != nil {
		t.Fatalf("screenshot with quality=0.7 failed: %v", err)
	}
	fake.mu.Lock()
	sentQ := fake.lastShotParams["quality"]
	fake.mu.Unlock()
	if sentQ != float64(70) {
		t.Fatalf("CDP Page.captureScreenshot quality = %#v, want 70", sentQ)
	}
	var res BrowserCDPResult
	if err := json.Unmarshal([]byte(out.Text), &res); err != nil {
		t.Fatal(err)
	}
	if res.ImageWidth != 1280 || res.ImageHeight != 723 || res.MimeType != "image/jpeg" {
		t.Fatalf("expected 1280x723 image/jpeg, got %+v", res)
	}
	if len(out.Images) != 1 || out.Images[0].MimeType != "image/jpeg" {
		t.Fatalf("unexpected image blocks: %+v", out.Images)
	}
	decodedInline, err := base64.StdEncoding.DecodeString(out.Images[0].Data)
	if err != nil {
		t.Fatalf("decode inline base64: %v", err)
	}
	cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(decodedInline))
	if err != nil || fmtName != "jpeg" || cfg.Width != 1280 || cfg.Height != 723 {
		t.Fatalf("inline decoded image = %dx%d %s (err=%v), want 1280x723 jpeg", cfg.Width, cfg.Height, fmtName, err)
	}
	if len(decodedInline) != res.Bytes || len(decodedInline) >= len(raw2000Bytes) {
		t.Fatalf("expected downscaled bytes (%d) == res.Bytes (%d) and < raw (%d)", len(decodedInline), res.Bytes, len(raw2000Bytes))
	}

	// 2. Re-encoding respects normalized JPEG quality (quality=0.3 < quality=0.95).
	lowOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "quality": 0.3})
	if err != nil {
		t.Fatalf("quality=0.3 failed: %v", err)
	}
	highOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "quality": 0.95})
	if err != nil {
		t.Fatalf("quality=0.95 failed: %v", err)
	}
	var lowRes, highRes BrowserCDPResult
	_ = json.Unmarshal([]byte(lowOut.Text), &lowRes)
	_ = json.Unmarshal([]byte(highOut.Text), &highRes)
	if lowRes.Bytes >= highRes.Bytes {
		t.Fatalf("expected quality=0.3 bytes (%d) < quality=0.95 bytes (%d)", lowRes.Bytes, highRes.Bytes)
	}

	// 3. Integer and float edge cases: 85, 1.0 -> 100, 75.6 -> 76, 150 -> 100; string rejected.
	for _, tc := range []struct {
		q    any
		want float64
	}{
		{85, 85},
		{1.0, 100},
		{75.6, 76},
		{150, 100},
	} {
		if _, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "quality": tc.q, "max_dim": 0}); err != nil {
			t.Fatalf("quality=%v failed: %v", tc.q, err)
		}
		fake.mu.Lock()
		gotQ := fake.lastShotParams["quality"]
		fake.mu.Unlock()
		if gotQ != tc.want {
			t.Fatalf("quality=%v forwarded %#v, want %v", tc.q, gotQ, tc.want)
		}
	}
	if _, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "quality": "0.7"}); err == nil {
		t.Fatal("expected string quality to be rejected")
	}

	// 4. Retina 2880x1626 with output_path: disk preserves full 2880x1626, inline downscales to 1280x723.
	srcRetina := makePatternTestImage(2880, 1626)
	var jpgRetina bytes.Buffer
	if err := jpeg.Encode(&jpgRetina, srcRetina, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.shotBase64 = base64.StdEncoding.EncodeToString(jpgRetina.Bytes())
	fake.mu.Unlock()

	diskPath := filepath.Join(t.TempDir(), "retina.jpg")
	retOut, err := call(map[string]any{
		"action":      "screenshot",
		"target_id":   "T1",
		"format":      "jpeg",
		"quality":     85,
		"output_path": diskPath,
	})
	if err != nil {
		t.Fatalf("retina screenshot with output_path failed: %v", err)
	}
	var retRes BrowserCDPResult
	_ = json.Unmarshal([]byte(retOut.Text), &retRes)
	if retRes.ImageWidth != 1280 || retRes.ImageHeight != 723 || retRes.SavedPath != diskPath {
		t.Fatalf("expected inline 1280x723 + saved_path=%q, got %+v", diskPath, retRes)
	}
	diskBytes, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read saved retina file: %v", err)
	}
	diskCfg, _, err := image.DecodeConfig(bytes.NewReader(diskBytes))
	if err != nil || diskCfg.Width != 2880 || diskCfg.Height != 1626 {
		t.Fatalf("expected full-res 2880x1626 on disk, got %dx%d err=%v", diskCfg.Width, diskCfg.Height, err)
	}
	if retRes.Bytes >= len(diskBytes) {
		t.Fatalf("expected inline bytes (%d) < full-res disk bytes (%d)", retRes.Bytes, len(diskBytes))
	}

	// 5. max_dim=0 disables downscaling; explicit larger max_dim scales to requested size; no upscaling; negative rejected.
	fake.mu.Lock()
	fake.shotBase64 = base64.StdEncoding.EncodeToString(raw2000Bytes)
	fake.mu.Unlock()

	fullOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "max_dim": 0})
	if err != nil {
		t.Fatalf("max_dim=0 failed: %v", err)
	}
	var fullRes BrowserCDPResult
	_ = json.Unmarshal([]byte(fullOut.Text), &fullRes)
	if fullRes.ImageWidth != 2000 || fullRes.ImageHeight != 1129 || fullRes.Bytes != len(raw2000Bytes) {
		t.Fatalf("expected full 2000x1129 (%d bytes) for max_dim=0, got %+v", len(raw2000Bytes), fullRes)
	}

	midOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "max_dim": 1600})
	if err != nil {
		t.Fatalf("max_dim=1600 failed: %v", err)
	}
	var midRes BrowserCDPResult
	_ = json.Unmarshal([]byte(midOut.Text), &midRes)
	if midRes.ImageWidth != 1600 || midRes.ImageHeight != 903 {
		t.Fatalf("expected 1600x903 for max_dim=1600, got %+v", midRes)
	}

	noUpOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "jpeg", "max_dim": 2560})
	if err != nil {
		t.Fatalf("max_dim=2560 failed: %v", err)
	}
	var noUpRes BrowserCDPResult
	_ = json.Unmarshal([]byte(noUpOut.Text), &noUpRes)
	if noUpRes.ImageWidth != 2000 || noUpRes.ImageHeight != 1129 {
		t.Fatalf("expected no upscale for max_dim=2560, got %+v", noUpRes)
	}

	// 6. PNG format downscaling also works cleanly.
	var png2000 bytes.Buffer
	if err := png.Encode(&png2000, src2000); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.shotBase64 = base64.StdEncoding.EncodeToString(png2000.Bytes())
	fake.mu.Unlock()
	pngOut, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "format": "png"})
	if err != nil {
		t.Fatalf("PNG downscale failed: %v", err)
	}
	var pngRes BrowserCDPResult
	_ = json.Unmarshal([]byte(pngOut.Text), &pngRes)
	if pngRes.ImageWidth != 1280 || pngRes.ImageHeight != 723 || pngRes.MimeType != "image/png" || pngRes.Bytes >= png2000.Len() {
		t.Fatalf("unexpected PNG downscale result: %+v (raw=%d)", pngRes, png2000.Len())
	}

	if _, err := call(map[string]any{"action": "screenshot", "target_id": "T1", "max_dim": -1}); err == nil {
		t.Fatal("expected negative max_dim to fail")
	}
}

func TestBrowserCDPTimeoutMSHonoredInEvalAndSiblingActions(t *testing.T) {
	fake := newFakeCDPServer(t)

	cdpBackend := newDefaultBrowserCDPBackend(func(string, string, string) bool { return true }, true)
	cdpBackend.defaultCallTimeout = 150 * time.Millisecond

	srv, err := New(Config{
		ComputerUseOnly:   true,
		LockWorkspaces:    true,
		BackgroundOnly:    true,
		CUABackend:        noopCUABackend{},
		BrowserCDPBackend: cdpBackend,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	defer srv.Close()

	call := func(args map[string]any) (toolOutput, error) {
		raw, _ := json.Marshal(args)
		return srv.invokeLocalTool(context.Background(), "browser_cdp", raw)
	}

	if _, err := call(map[string]any{"action": "connect", "cdp_url": fake.srv.URL}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := call(map[string]any{"action": "attach", "target_id": "T1"}); err != nil {
		t.Fatalf("attach: %v", err)
	}

	// Non-positive timeout_ms must be rejected.
	if _, err := call(map[string]any{"action": "eval", "target_id": "T1", "script": "1+1", "timeout_ms": 0}); err == nil {
		t.Fatal("expected timeout_ms=0 to be rejected")
	}
	if _, err := call(map[string]any{"action": "eval", "target_id": "T1", "script": "1+1", "timeout_ms": -5}); err == nil {
		t.Fatal("expected negative timeout_ms to be rejected")
	}

	// 1. eval exceeding defaultCallTimeout (150ms) fails without timeout_ms, succeeds with timeout_ms=1500.
	fake.mu.Lock()
	fake.evalDelay = 300 * time.Millisecond
	fake.mu.Unlock()

	if _, err := call(map[string]any{"action": "eval", "target_id": "T1", "script": "1+1"}); err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("expected default timeout failure without timeout_ms, got: %v", err)
	}
	evalOut, err := call(map[string]any{"action": "eval", "target_id": "T1", "script": "1+1", "timeout_ms": 1500})
	if err != nil || !strings.Contains(evalOut.Text, "eval-ok") {
		t.Fatalf("expected eval with timeout_ms=1500 to succeed, got err=%v out=%s", err, evalOut.Text)
	}

	// 2. timeout_ms also tightens below a longer defaultCallTimeout.
	if _, err := call(map[string]any{"action": "eval", "target_id": "T1", "script": "1+1", "timeout_ms": 100}); err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("expected tight timeout_ms=100 to fail, got: %v", err)
	}

	// 3. Sibling action='send' honors timeout_ms too.
	fake.mu.Lock()
	fake.evalDelay = 0
	fake.sendDelay = 300 * time.Millisecond
	fake.mu.Unlock()

	if _, err := call(map[string]any{"action": "send", "target_id": "T1", "cdp_method": "Performance.getMetrics"}); err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("expected send without timeout_ms to hit default timeout, got: %v", err)
	}
	sendOut, err := call(map[string]any{"action": "send", "target_id": "T1", "cdp_method": "Performance.getMetrics", "timeout_ms": 1500})
	if err != nil || !strings.Contains(sendOut.Text, "Nodes") {
		t.Fatalf("expected send with timeout_ms=1500 to succeed, got err=%v out=%s", err, sendOut.Text)
	}

	// 4. wait_for bounds slow inner eval polls to timeout_ms instead of hanging.
	fake.mu.Lock()
	fake.sendDelay = 0
	fake.evalDelay = 600 * time.Millisecond
	fake.waitPolls = 0
	fake.mu.Unlock()

	started := time.Now()
	_, err = call(map[string]any{"action": "wait_for", "target_id": "T1", "selector": ".slow", "timeout_ms": 150})
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected wait_for timeout error, got: %v", err)
	}
	if elapsed > 450*time.Millisecond {
		t.Fatalf("wait_for overran timeout_ms=150: elapsed=%v", elapsed)
	}
}
