package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultCDPCallTimeout      = 15 * time.Second
	maxCDPConsoleBuffer        = 500
	maxCDPNetworkBuffer        = 500
	defaultCDPLogLimit         = 100
	maxCDPLogLimit             = 500
	defaultCDPWaitTimeout      = 5000
	maxCDPWaitTimeout          = 30000
	defaultCDPNavTimeoutMs     = 15000
	maxCDPNavTimeoutMs         = 45000
	maxCDPEvalTimeoutMs        = 120000
	defaultCDPScreenshotMaxDim = 1280
)

var sensitiveCDPHeaderNames = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"set-cookie":          true,
	"x-api-key":           true,
	"x-auth-token":        true,
	"x-csrf-token":        true,
	"x-xsrf-token":        true,
}

var blockedRawCDPMethods = map[string]bool{
	"network.getcookies":    true,
	"network.getallcookies": true,
	"network.setcookie":     true,
	"network.setcookies":    true,
	"storage.getcookies":    true,
	"storage.setcookies":    true,
}

func urlParseStrict(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url %q: %w", raw, err)
	}
	if u.Scheme == "" {
		return nil, fmt.Errorf("invalid url %q: missing scheme (expected http:// or https://)", raw)
	}
	return u, nil
}

func redactCDPHeaders(raw map[string]any) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if sensitiveCDPHeaderNames[strings.ToLower(strings.TrimSpace(k))] {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = fmt.Sprint(v)
	}
	return out
}

// BrowserCDPBackend abstracts the native Chrome DevTools Protocol client for
// testing and cross-platform browser automation.
type BrowserCDPBackend interface {
	HandleAction(ctx context.Context, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error)
	ReadPage(ctx context.Context, req BrowserReadPageRequest) (BrowserReadPageResult, error)
	EvalJS(ctx context.Context, req BrowserEvalRequest) (BrowserEvalResult, error)
	TabAction(ctx context.Context, req BrowserTabRequest) (BrowserTabResult, error)
	HasTarget(targetID string) bool
	IsConnected() bool
	Close() error
}

// cdpVersionInfo matches Chromium's GET /json/version payload.
type cdpVersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	V8Version            string `json:"V8-Version"`
	WebKitVersion        string `json:"WebKit-Version"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// cdpTargetInfo describes one debuggable target from /json/list or Target.getTargets.
type cdpTargetInfo struct {
	ID                   string `json:"id"`
	TargetID             string `json:"targetId,omitempty"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	Description          string `json:"description,omitempty"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl,omitempty"`
	Attached             bool   `json:"attached,omitempty"`
}

func (t cdpTargetInfo) canonicalID() string {
	if strings.TrimSpace(t.ID) != "" {
		return strings.TrimSpace(t.ID)
	}
	return strings.TrimSpace(t.TargetID)
}

// cdpConsoleEntry captures one Runtime.consoleAPICalled, Runtime.exceptionThrown,
// or Log.entryAdded event.
type cdpConsoleEntry struct {
	Seq       int64  `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Source    string `json:"source"`
	Text      string `json:"text"`
	URL       string `json:"url,omitempty"`
	Line      int    `json:"line,omitempty"`
	Column    int    `json:"column,omitempty"`
}

// cdpNetworkEntry tracks one Network request lifecycle observed via CDP.
type cdpNetworkEntry struct {
	Seq               int64             `json:"seq"`
	RequestID         string            `json:"request_id"`
	URL               string            `json:"url"`
	Method            string            `json:"method"`
	ResourceType      string            `json:"resource_type,omitempty"`
	InitiatorURL      string            `json:"initiator_url,omitempty"`
	RequestHeaders    map[string]string `json:"request_headers,omitempty"`
	Status            int               `json:"status,omitempty"`
	StatusText        string            `json:"status_text,omitempty"`
	MimeType          string            `json:"mime_type,omitempty"`
	Protocol          string            `json:"protocol,omitempty"`
	FromCache         bool              `json:"from_cache,omitempty"`
	ResponseHeaders   map[string]string `json:"response_headers,omitempty"`
	EncodedDataLength float64           `json:"encoded_data_length,omitempty"`
	DurationMS        int64             `json:"duration_ms,omitempty"`
	Completed         bool              `json:"completed"`
	Failed            bool              `json:"failed,omitempty"`
	ErrorText         string            `json:"error_text,omitempty"`
	Canceled          bool              `json:"canceled,omitempty"`
	BlockedReason     string            `json:"blocked_reason,omitempty"`
	StartedAt         string            `json:"started_at"`

	startedTime time.Time
}

type cdpEnvelope struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    string `json:"data,omitempty"`
	} `json:"error,omitempty"`
}

// cdpRPCConn multiplexes JSON-RPC calls and async events over one RFC 6455 WebSocket.
type cdpRPCConn struct {
	ws             *cdpWSConn
	defaultTimeout time.Duration
	nextID         atomic.Int64
	mu             sync.Mutex
	pending        map[int64]chan cdpEnvelope
	closed         bool
	done           chan struct{}

	onEvent func(sessionID, method string, params json.RawMessage)
	onClose func()
}

func dialCDPRPCConn(ctx context.Context, wsURL string, onEvent func(sessionID, method string, params json.RawMessage), onClose func()) (*cdpRPCConn, error) {
	ws, err := dialCDPWebSocket(ctx, wsURL)
	if err != nil {
		return nil, err
	}
	c := &cdpRPCConn{
		ws:      ws,
		pending: make(map[int64]chan cdpEnvelope),
		done:    make(chan struct{}),
		onEvent: onEvent,
		onClose: onClose,
	}
	go c.readLoop()
	return c, nil
}

func (c *cdpRPCConn) readLoop() {
	defer close(c.done)
	for {
		data, err := c.ws.ReadText()
		if err != nil {
			break
		}
		var env cdpEnvelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		if env.ID != 0 {
			c.mu.Lock()
			ch := c.pending[env.ID]
			delete(c.pending, env.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- env
			}
			continue
		}
		if env.Method != "" && c.onEvent != nil {
			c.onEvent(env.SessionID, env.Method, env.Params)
		}
	}

	c.mu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if c.onClose != nil {
		c.onClose()
	}
}

func (c *cdpRPCConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *cdpRPCConn) Call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := c.defaultTimeout
		if timeout <= 0 {
			timeout = defaultCDPCallTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	id := c.nextID.Add(1)
	req := map[string]any{
		"id":     id,
		"method": method,
	}
	if params != nil {
		req["params"] = params
	}
	if sessionID != "" {
		req["sessionId"] = sessionID
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	respCh := make(chan cdpEnvelope, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("CDP WebSocket connection is closed")
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	if err := c.ws.WriteText(payload); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP write %s: %w", method, err)
	}

	select {
	case env, ok := <-respCh:
		if !ok {
			return nil, fmt.Errorf("CDP connection closed while waiting for %s", method)
		}
		if env.Error != nil {
			if env.Error.Data != "" {
				return nil, fmt.Errorf("CDP %s error (%d): %s (%s)", method, env.Error.Code, env.Error.Message, env.Error.Data)
			}
			return nil, fmt.Errorf("CDP %s error (%d): %s", method, env.Error.Code, env.Error.Message)
		}
		return env.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP %s timed out or cancelled: %w", method, ctx.Err())
	}
}

func (c *cdpRPCConn) Close() error {
	err := c.ws.Close()
	select {
	case <-c.done:
	case <-time.After(1 * time.Second):
	}
	return err
}

// cdpTargetSession tracks one attached page target and its real-time Console & Network buffers.
type cdpTargetSession struct {
	targetID  string
	sessionID string      // non-empty when flattened over browser WS
	conn      *cdpRPCConn // shared browser WS or direct page WS
	ownsConn  bool

	mu             sync.Mutex
	url            string
	title          string
	consoleSeq     int64
	consoleEntries []cdpConsoleEntry
	networkSeq     int64
	networkEntries []*cdpNetworkEntry
	networkByID    map[string]*cdpNetworkEntry
	loadWaiters    []chan struct{}
	domWaiters     []chan struct{}
}

func newCDPTargetSession(targetID, sessionID string, conn *cdpRPCConn, ownsConn bool, title, pageURL string) *cdpTargetSession {
	return &cdpTargetSession{
		targetID:    targetID,
		sessionID:   sessionID,
		conn:        conn,
		ownsConn:    ownsConn,
		title:       title,
		url:         pageURL,
		networkByID: make(map[string]*cdpNetworkEntry),
	}
}

func (ts *cdpTargetSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return ts.conn.Call(ctx, ts.sessionID, method, params)
}

func (ts *cdpTargetSession) enableDomains(ctx context.Context) {
	// Enable domains best-effort; minimal WebViews may omit Log.
	_, _ = ts.call(ctx, "Runtime.enable", nil)
	_, _ = ts.call(ctx, "Network.enable", map[string]any{})
	_, _ = ts.call(ctx, "Page.enable", nil)
	_, _ = ts.call(ctx, "Log.enable", nil)
}

func (ts *cdpTargetSession) registerLoadWaiter(domOnly bool) chan struct{} {
	ch := make(chan struct{}, 1)
	ts.mu.Lock()
	if domOnly {
		ts.domWaiters = append(ts.domWaiters, ch)
	} else {
		ts.loadWaiters = append(ts.loadWaiters, ch)
	}
	ts.mu.Unlock()
	return ch
}

func (ts *cdpTargetSession) handleEvent(method string, params json.RawMessage) {
	now := time.Now()
	tsStr := now.Format(time.RFC3339Nano)

	switch method {
	case "Page.loadEventFired":
		ts.mu.Lock()
		waiters := ts.loadWaiters
		ts.loadWaiters = nil
		ts.mu.Unlock()
		for _, ch := range waiters {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	case "Page.domContentEventFired":
		ts.mu.Lock()
		waiters := ts.domWaiters
		ts.domWaiters = nil
		ts.mu.Unlock()
		for _, ch := range waiters {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	case "Page.frameNavigated":
		var ev struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.Frame.ParentID == "" && ev.Frame.URL != "" {
			ts.mu.Lock()
			ts.url = ev.Frame.URL
			ts.mu.Unlock()
		}
	case "Runtime.consoleAPICalled":
		var ev struct {
			Type string `json:"type"`
			Args []struct {
				Type                string `json:"type"`
				Subtype             string `json:"subtype"`
				Value               any    `json:"value"`
				Description         string `json:"description"`
				UnserializableValue string `json:"unserializableValue"`
				Preview             *struct {
					Properties []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"properties"`
				} `json:"preview"`
			} `json:"args"`
			StackTrace *struct {
				CallFrames []struct {
					URL          string `json:"url"`
					LineNumber   int    `json:"lineNumber"`
					ColumnNumber int    `json:"columnNumber"`
				} `json:"callFrames"`
			} `json:"stackTrace"`
		}
		if json.Unmarshal(params, &ev) != nil {
			return
		}
		parts := make([]string, 0, len(ev.Args))
		for _, arg := range ev.Args {
			switch {
			case arg.UnserializableValue != "":
				parts = append(parts, arg.UnserializableValue)
			case arg.Value != nil:
				if s, ok := arg.Value.(string); ok {
					parts = append(parts, s)
				} else if b, err := json.Marshal(arg.Value); err == nil {
					parts = append(parts, string(b))
				}
			case arg.Description != "":
				if arg.Preview != nil && len(arg.Preview.Properties) > 0 {
					kv := make([]string, 0, len(arg.Preview.Properties))
					for _, p := range arg.Preview.Properties {
						kv = append(kv, fmt.Sprintf("%s: %s", p.Name, p.Value))
					}
					parts = append(parts, fmt.Sprintf("%s {%s}", arg.Description, strings.Join(kv, ", ")))
				} else {
					parts = append(parts, arg.Description)
				}
			default:
				parts = append(parts, arg.Type)
			}
		}
		entry := cdpConsoleEntry{
			Timestamp: tsStr,
			Level:     strings.ToLower(strings.TrimSpace(ev.Type)),
			Source:    "console",
			Text:      strings.Join(parts, " "),
		}
		if entry.Level == "" {
			entry.Level = "log"
		}
		if ev.StackTrace != nil && len(ev.StackTrace.CallFrames) > 0 {
			f := ev.StackTrace.CallFrames[0]
			entry.URL = f.URL
			entry.Line = f.LineNumber + 1
			entry.Column = f.ColumnNumber + 1
		}
		ts.appendConsole(entry)

	case "Runtime.exceptionThrown":
		var ev struct {
			ExceptionDetails struct {
				Text         string `json:"text"`
				URL          string `json:"url"`
				LineNumber   int    `json:"lineNumber"`
				ColumnNumber int    `json:"columnNumber"`
				Exception    *struct {
					Description string `json:"description"`
					Value       any    `json:"value"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &ev) != nil {
			return
		}
		msg := strings.TrimSpace(ev.ExceptionDetails.Text)
		if ev.ExceptionDetails.Exception != nil {
			if d := strings.TrimSpace(ev.ExceptionDetails.Exception.Description); d != "" {
				msg = d
			} else if ev.ExceptionDetails.Exception.Value != nil {
				msg = fmt.Sprint(ev.ExceptionDetails.Exception.Value)
			}
		}
		ts.appendConsole(cdpConsoleEntry{
			Timestamp: tsStr,
			Level:     "exception",
			Source:    "exception",
			Text:      msg,
			URL:       ev.ExceptionDetails.URL,
			Line:      ev.ExceptionDetails.LineNumber + 1,
			Column:    ev.ExceptionDetails.ColumnNumber + 1,
		})

	case "Log.entryAdded":
		var ev struct {
			Entry struct {
				Source     string `json:"source"`
				Level      string `json:"level"`
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
			} `json:"entry"`
		}
		if json.Unmarshal(params, &ev) != nil {
			return
		}
		level := strings.ToLower(strings.TrimSpace(ev.Entry.Level))
		if level == "warning" {
			level = "warn"
		}
		ts.appendConsole(cdpConsoleEntry{
			Timestamp: tsStr,
			Level:     level,
			Source:    firstNonEmptyCUA(ev.Entry.Source, "browser"),
			Text:      ev.Entry.Text,
			URL:       ev.Entry.URL,
			Line:      ev.Entry.LineNumber,
		})

	case "Network.requestWillBeSent":
		var ev struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Request   struct {
				URL     string         `json:"url"`
				Method  string         `json:"method"`
				Headers map[string]any `json:"headers"`
			} `json:"request"`
			Initiator *struct {
				URL string `json:"url"`
			} `json:"initiator"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
			return
		}
		initURL := ""
		if ev.Initiator != nil {
			initURL = ev.Initiator.URL
		}
		ts.mu.Lock()
		ts.networkSeq++
		entry := &cdpNetworkEntry{
			Seq:            ts.networkSeq,
			RequestID:      ev.RequestID,
			URL:            ev.Request.URL,
			Method:         strings.ToUpper(ev.Request.Method),
			ResourceType:   ev.Type,
			InitiatorURL:   initURL,
			RequestHeaders: redactCDPHeaders(ev.Request.Headers),
			StartedAt:      tsStr,
			startedTime:    now,
		}
		ts.networkEntries = append(ts.networkEntries, entry)
		ts.networkByID[ev.RequestID] = entry
		if len(ts.networkEntries) > maxCDPNetworkBuffer {
			evicted := ts.networkEntries[0]
			ts.networkEntries = ts.networkEntries[1:]
			if cur, ok := ts.networkByID[evicted.RequestID]; ok && cur == evicted {
				delete(ts.networkByID, evicted.RequestID)
			}
		}
		ts.mu.Unlock()

	case "Network.responseReceived":
		var ev struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Response  struct {
				URL            string         `json:"url"`
				Status         int            `json:"status"`
				StatusText     string         `json:"statusText"`
				MimeType       string         `json:"mimeType"`
				Protocol       string         `json:"protocol"`
				FromDiskCache  bool           `json:"fromDiskCache"`
				FromPrefetch   bool           `json:"fromPrefetchCache"`
				FromServiceWkr bool           `json:"fromServiceWorker"`
				Headers        map[string]any `json:"headers"`
			} `json:"response"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
			return
		}
		ts.mu.Lock()
		entry := ts.networkByID[ev.RequestID]
		if entry == nil {
			ts.networkSeq++
			entry = &cdpNetworkEntry{
				Seq:          ts.networkSeq,
				RequestID:    ev.RequestID,
				URL:          ev.Response.URL,
				ResourceType: ev.Type,
				StartedAt:    tsStr,
				startedTime:  now,
			}
			ts.networkEntries = append(ts.networkEntries, entry)
			ts.networkByID[ev.RequestID] = entry
		}
		entry.Status = ev.Response.Status
		entry.StatusText = ev.Response.StatusText
		entry.MimeType = ev.Response.MimeType
		entry.Protocol = ev.Response.Protocol
		entry.FromCache = ev.Response.FromDiskCache || ev.Response.FromPrefetch || ev.Response.FromServiceWkr
		if ev.Type != "" && entry.ResourceType == "" {
			entry.ResourceType = ev.Type
		}
		entry.ResponseHeaders = redactCDPHeaders(ev.Response.Headers)
		ts.mu.Unlock()

	case "Network.loadingFinished":
		var ev struct {
			RequestID         string  `json:"requestId"`
			EncodedDataLength float64 `json:"encodedDataLength"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
			return
		}
		ts.mu.Lock()
		if entry := ts.networkByID[ev.RequestID]; entry != nil {
			entry.EncodedDataLength = ev.EncodedDataLength
			entry.Completed = true
			if !entry.startedTime.IsZero() {
				entry.DurationMS = now.Sub(entry.startedTime).Milliseconds()
			}
		}
		ts.mu.Unlock()

	case "Network.loadingFailed":
		var ev struct {
			RequestID     string `json:"requestId"`
			ErrorText     string `json:"errorText"`
			Canceled      bool   `json:"canceled"`
			BlockedReason string `json:"blockedReason"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
			return
		}
		ts.mu.Lock()
		if entry := ts.networkByID[ev.RequestID]; entry != nil {
			entry.Failed = true
			entry.Completed = true
			entry.ErrorText = ev.ErrorText
			entry.Canceled = ev.Canceled
			entry.BlockedReason = ev.BlockedReason
			if !entry.startedTime.IsZero() {
				entry.DurationMS = now.Sub(entry.startedTime).Milliseconds()
			}
		}
		ts.mu.Unlock()
	}
}

func (ts *cdpTargetSession) appendConsole(entry cdpConsoleEntry) {
	ts.mu.Lock()
	ts.consoleSeq++
	entry.Seq = ts.consoleSeq
	ts.consoleEntries = append(ts.consoleEntries, entry)
	if len(ts.consoleEntries) > maxCDPConsoleBuffer {
		ts.consoleEntries = ts.consoleEntries[len(ts.consoleEntries)-maxCDPConsoleBuffer:]
	}
	ts.mu.Unlock()
}

func (ts *cdpTargetSession) counts() (int, int) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.consoleEntries), len(ts.networkEntries)
}

func (ts *cdpTargetSession) close() {
	if ts.ownsConn && ts.conn != nil {
		_ = ts.conn.Close()
	}
}

// nativeCDPBackend implements BrowserCDPBackend using pure-Go HTTP + RFC 6455 WebSocket.
type nativeCDPBackend struct {
	isAppAllowed       func(appName, bundleName, bundleID string) bool
	backgroundOnly     bool
	defaultCallTimeout time.Duration

	mu           sync.Mutex
	httpURL      string
	browserWSURL string
	browserName  string
	protocolVer  string
	browserConn  *cdpRPCConn
	managed      *managedCDPBrowser
	sessions     map[string]*cdpTargetSession // targetID -> session
	bySessionID  map[string]*cdpTargetSession // flattened sessionID -> session
	lastTargetID string
}

func newDefaultBrowserCDPBackend(isAppAllowed func(appName, bundleName, bundleID string) bool, backgroundOnly bool) *nativeCDPBackend {
	return &nativeCDPBackend{
		isAppAllowed:   isAppAllowed,
		backgroundOnly: backgroundOnly,
		sessions:       make(map[string]*cdpTargetSession),
		bySessionID:    make(map[string]*cdpTargetSession),
	}
}

func (b *nativeCDPBackend) IsConnected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.httpURL != "" || b.browserWSURL != ""
}

func (b *nativeCDPBackend) HasTarget(targetID string) bool {
	id := strings.TrimSpace(targetID)
	if id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.sessions[id]; ok {
		return true
	}
	return false
}

func (b *nativeCDPBackend) Close() error {
	b.mu.Lock()
	sessions := b.sessions
	b.sessions = make(map[string]*cdpTargetSession)
	b.bySessionID = make(map[string]*cdpTargetSession)
	browserConn := b.browserConn
	b.browserConn = nil
	managed := b.managed
	b.managed = nil
	b.httpURL = ""
	b.browserWSURL = ""
	b.browserName = ""
	b.protocolVer = ""
	b.lastTargetID = ""
	b.mu.Unlock()

	for _, ts := range sessions {
		ts.close()
	}
	if browserConn != nil {
		_ = browserConn.Close()
	}
	if managed != nil {
		managed.close()
	}
	return nil
}

func (b *nativeCDPBackend) disconnectLocked() (oldSessions map[string]*cdpTargetSession, oldConn *cdpRPCConn) {
	oldSessions = b.sessions
	b.sessions = make(map[string]*cdpTargetSession)
	b.bySessionID = make(map[string]*cdpTargetSession)
	oldConn = b.browserConn
	b.browserConn = nil
	b.httpURL = ""
	b.browserWSURL = ""
	b.browserName = ""
	b.protocolVer = ""
	b.lastTargetID = ""
	return oldSessions, oldConn
}

func fetchCDPVersion(ctx context.Context, httpBase string) (cdpVersionInfo, error) {
	u, err := validateLoopbackCDPURL(httpBase)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	endpoint := "http://" + u.Host + "/json/version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return cdpVersionInfo{}, fmt.Errorf("CDP /json/version returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var info cdpVersionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return cdpVersionInfo{}, err
	}
	return info, nil
}

func fetchCDPTargetsHTTP(ctx context.Context, httpBase string) ([]cdpTargetInfo, error) {
	u, err := validateLoopbackCDPURL(httpBase)
	if err != nil {
		return nil, err
	}
	endpoint := "http://" + u.Host + "/json/list"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("CDP /json/list returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var targets []cdpTargetInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&targets); err != nil {
		return nil, err
	}
	return targets, nil
}

func (b *nativeCDPBackend) connectEndpoint(ctx context.Context, rawURL string) error {
	u, err := validateLoopbackCDPURL(rawURL)
	if err != nil {
		return err
	}

	var httpURL, wsURL, browserName, protoVer string
	if strings.ToLower(u.Scheme) == "ws" {
		wsURL = u.String()
		httpURL = "http://" + u.Host
		if ver, verr := fetchCDPVersion(ctx, httpURL); verr == nil {
			browserName = ver.Browser
			protoVer = ver.ProtocolVersion
		}
	} else {
		httpURL = "http://" + u.Host
		if ver, verr := fetchCDPVersion(ctx, httpURL); verr == nil {
			browserName = ver.Browser
			protoVer = ver.ProtocolVersion
			wsURL = ver.WebSocketDebuggerURL
		} else {
			// Some minimal CDP targets (e.g. Android WebViews) only expose /json/list.
			if _, lerr := fetchCDPTargetsHTTP(ctx, httpURL); lerr != nil {
				return fmt.Errorf("could not reach CDP endpoint %s (%v)", httpURL, verr)
			}
		}
	}

	var browserConn *cdpRPCConn
	if wsURL != "" && strings.Contains(wsURL, "/devtools/browser/") {
		if _, verr := validateLoopbackCDPURL(wsURL); verr == nil {
			conn, derr := dialCDPRPCConn(ctx, wsURL, b.dispatchBrowserEvent, func() {
				b.handleBrowserConnClosed(wsURL)
			})
			if derr == nil {
				conn.defaultTimeout = b.defaultCallTimeout
				browserConn = conn
				if browserName == "" {
					if rawVer, cerr := browserConn.Call(ctx, "", "Browser.getVersion", nil); cerr == nil {
						var bv struct {
							Product         string `json:"product"`
							ProtocolVersion string `json:"protocolVersion"`
						}
						if json.Unmarshal(rawVer, &bv) == nil {
							browserName = bv.Product
							protoVer = bv.ProtocolVersion
						}
					}
				}
			} else if strings.ToLower(u.Scheme) == "ws" {
				return derr
			}
		}
	}

	b.mu.Lock()
	oldSessions, oldConn := b.disconnectLocked()
	b.httpURL = httpURL
	b.browserWSURL = wsURL
	b.browserName = firstNonEmptyCUA(browserName, "Chromium (CDP)")
	b.protocolVer = protoVer
	b.browserConn = browserConn
	b.mu.Unlock()

	for _, ts := range oldSessions {
		ts.close()
	}
	if oldConn != nil {
		_ = oldConn.Close()
	}
	return nil
}

func (b *nativeCDPBackend) dispatchBrowserEvent(sessionID, method string, params json.RawMessage) {
	if sessionID == "" {
		return
	}
	b.mu.Lock()
	ts := b.bySessionID[sessionID]
	b.mu.Unlock()
	if ts != nil {
		ts.handleEvent(method, params)
	}
}

func (b *nativeCDPBackend) handleBrowserConnClosed(wsURL string) {
	b.mu.Lock()
	if b.browserWSURL != wsURL {
		b.mu.Unlock()
		return
	}
	b.browserConn = nil
	for tid, ts := range b.sessions {
		if !ts.ownsConn {
			delete(b.sessions, tid)
			if ts.sessionID != "" {
				delete(b.bySessionID, ts.sessionID)
			}
		}
	}
	b.mu.Unlock()
}

func (b *nativeCDPBackend) ensureConnected(ctx context.Context, explicitCDPURL string, autoLaunch bool, launchOpts cdpLaunchOptions) error {
	explicitCDPURL = strings.TrimSpace(explicitCDPURL)
	if explicitCDPURL != "" {
		u, err := validateLoopbackCDPURL(explicitCDPURL)
		if err != nil {
			return err
		}
		targetHost := "http://" + u.Host
		b.mu.Lock()
		alreadySame := (b.httpURL == targetHost || b.browserWSURL == u.String()) &&
			(b.browserConn == nil || !b.browserConn.isClosed())
		b.mu.Unlock()
		if alreadySame {
			return nil
		}
		return b.connectEndpoint(ctx, explicitCDPURL)
	}

	b.mu.Lock()
	hasActive := (b.httpURL != "" || b.browserWSURL != "")
	managedDead := b.managed != nil && b.managed.exitDone != nil && isClosedChan(b.managed.exitDone)
	connDead := b.browserConn != nil && b.browserConn.isClosed()
	activeURL := firstNonEmptyCUA(b.browserWSURL, b.httpURL)
	b.mu.Unlock()

	if hasActive && !managedDead {
		if !connDead {
			return nil
		}
		if activeURL != "" && b.connectEndpoint(ctx, activeURL) == nil {
			return nil
		}
	}

	// Auto-discover running local CDP endpoints.
	for _, ep := range discoverLocalCDPEndpoints(ctx) {
		tryURL := firstNonEmptyCUA(ep.WSURL, ep.HTTPURL)
		if tryURL != "" && b.connectEndpoint(ctx, tryURL) == nil {
			return nil
		}
	}

	if autoLaunch {
		return b.launchAndConnect(ctx, launchOpts)
	}

	return errors.New("no active local CDP endpoint found (checked GBX_CDP_URL, 127.0.0.1:9222, and Chromium DevToolsActivePort); call browser_cdp(action='launch') to start a zero-install managed Chrome/Edge/Chromium instance, or pass cdp_url='http://127.0.0.1:9222'")
}

func isClosedChan(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (b *nativeCDPBackend) launchAndConnect(ctx context.Context, opts cdpLaunchOptions) error {
	b.mu.Lock()
	prevManaged := b.managed
	b.managed = nil
	oldSessions, oldConn := b.disconnectLocked()
	b.mu.Unlock()

	for _, ts := range oldSessions {
		ts.close()
	}
	if oldConn != nil {
		_ = oldConn.Close()
	}
	if prevManaged != nil {
		prevManaged.close()
	}

	managed, err := launchManagedCDPBrowser(ctx, opts, b.isAppAllowed)
	if err != nil {
		return err
	}
	connectURL := firstNonEmptyCUA(managed.wsURL, managed.httpURL)
	if err := b.connectEndpoint(ctx, connectURL); err != nil {
		managed.close()
		return err
	}

	b.mu.Lock()
	b.managed = managed
	if b.browserName == "" || b.browserName == "Chromium (CDP)" {
		b.browserName = managed.browserName
	}
	b.mu.Unlock()
	return nil
}

func (b *nativeCDPBackend) listTargets(ctx context.Context, includeAll bool) ([]cdpTargetInfo, error) {
	b.mu.Lock()
	httpURL := b.httpURL
	bConn := b.browserConn
	b.mu.Unlock()

	var rawTargets []cdpTargetInfo
	var err error
	if bConn != nil && !bConn.isClosed() {
		raw, cerr := bConn.Call(ctx, "", "Target.getTargets", nil)
		if cerr == nil {
			var resp struct {
				TargetInfos []cdpTargetInfo `json:"targetInfos"`
			}
			if json.Unmarshal(raw, &resp) == nil {
				for i := range resp.TargetInfos {
					if resp.TargetInfos[i].ID == "" {
						resp.TargetInfos[i].ID = resp.TargetInfos[i].TargetID
					}
				}
				rawTargets = resp.TargetInfos
			}
		} else {
			err = cerr
		}
	}
	if len(rawTargets) == 0 && httpURL != "" {
		httpTargets, herr := fetchCDPTargetsHTTP(ctx, httpURL)
		if herr == nil {
			rawTargets = httpTargets
			err = nil
		} else if err == nil {
			err = herr
		}
	}
	if err != nil && len(rawTargets) == 0 {
		return nil, err
	}

	out := make([]cdpTargetInfo, 0, len(rawTargets))
	for _, t := range rawTargets {
		if !includeAll && t.Type != "page" {
			continue
		}
		if t.ID == "" {
			t.ID = t.TargetID
		}
		out = append(out, t)
	}
	return out, nil
}

func (b *nativeCDPBackend) resolveTarget(ctx context.Context, targetID, tabID, urlContains, titleContains string, tabIndex int) (cdpTargetInfo, []cdpTargetInfo, error) {
	targets, err := b.listTargets(ctx, false)
	if err != nil {
		return cdpTargetInfo{}, nil, err
	}
	if len(targets) == 0 {
		return cdpTargetInfo{}, nil, errors.New("no open page targets in CDP browser; call browser_tab(action='open', url='...') first")
	}

	wantID := strings.TrimSpace(firstNonEmptyCUA(targetID, tabID))
	if wantID != "" {
		for _, t := range targets {
			if t.canonicalID() == wantID {
				return t, targets, nil
			}
		}
		return cdpTargetInfo{}, targets, fmt.Errorf("CDP target_id %q not found (open pages: %d; call browser_cdp(action='targets') to refresh)", wantID, len(targets))
	}

	urlNeedle := strings.ToLower(strings.TrimSpace(urlContains))
	titleNeedle := strings.ToLower(strings.TrimSpace(titleContains))
	if urlNeedle != "" || titleNeedle != "" {
		for _, t := range targets {
			if urlNeedle != "" && !strings.Contains(strings.ToLower(t.URL), urlNeedle) {
				continue
			}
			if titleNeedle != "" && !strings.Contains(strings.ToLower(t.Title), titleNeedle) {
				continue
			}
			return t, targets, nil
		}
		return cdpTargetInfo{}, targets, errors.New("no CDP page target matched the requested url_contains/title_contains filter")
	}

	if tabIndex > 0 {
		if tabIndex > len(targets) {
			return cdpTargetInfo{}, targets, fmt.Errorf("tab_index %d out of range (1..%d) in CDP browser", tabIndex, len(targets))
		}
		return targets[tabIndex-1], targets, nil
	}

	b.mu.Lock()
	lastID := b.lastTargetID
	b.mu.Unlock()
	if lastID != "" {
		for _, t := range targets {
			if t.canonicalID() == lastID {
				return t, targets, nil
			}
		}
	}
	return targets[0], targets, nil
}

func (b *nativeCDPBackend) ensureAttached(ctx context.Context, target cdpTargetInfo) (*cdpTargetSession, bool, error) {
	tid := target.canonicalID()
	b.mu.Lock()
	if existing, ok := b.sessions[tid]; ok && existing.conn != nil && !existing.conn.isClosed() {
		if target.URL != "" {
			existing.mu.Lock()
			existing.url = target.URL
			if target.Title != "" {
				existing.title = target.Title
			}
			existing.mu.Unlock()
		}
		b.lastTargetID = tid
		b.mu.Unlock()
		return existing, false, nil
	}
	bConn := b.browserConn
	httpURL := b.httpURL
	b.mu.Unlock()

	var ts *cdpTargetSession

	// Strategy 1: Flatten attach over browser WebSocket (single socket, supports Chrome 136+ DevToolsActivePort).
	if bConn != nil && !bConn.isClosed() {
		raw, err := bConn.Call(ctx, "", "Target.attachToTarget", map[string]any{
			"targetId": tid,
			"flatten":  true,
		})
		if err == nil {
			var resp struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(raw, &resp) == nil && resp.SessionID != "" {
				ts = newCDPTargetSession(tid, resp.SessionID, bConn, false, target.Title, target.URL)
				b.mu.Lock()
				b.sessions[tid] = ts
				b.bySessionID[resp.SessionID] = ts
				b.lastTargetID = tid
				b.mu.Unlock()
				ts.enableDomains(ctx)
				return ts, true, nil
			}
		}
	}

	// Strategy 2: Direct page WebSocket (universal fallback for Android WebViews & minimal CDP servers).
	pageWS := strings.TrimSpace(target.WebSocketDebuggerURL)
	if pageWS == "" && httpURL != "" {
		if list, err := fetchCDPTargetsHTTP(ctx, httpURL); err == nil {
			for _, t := range list {
				if t.canonicalID() == tid && strings.TrimSpace(t.WebSocketDebuggerURL) != "" {
					pageWS = strings.TrimSpace(t.WebSocketDebuggerURL)
					break
				}
			}
		}
	}
	if pageWS == "" && httpURL != "" {
		if u, err := validateLoopbackCDPURL(httpURL); err == nil {
			pageWS = "ws://" + u.Host + "/devtools/page/" + tid
		}
	}
	if pageWS == "" {
		return nil, false, fmt.Errorf("cannot attach to CDP target %q: no browser WebSocket or target webSocketDebuggerUrl available", tid)
	}

	var directTS *cdpTargetSession
	conn, err := dialCDPRPCConn(ctx, pageWS, func(_ string, method string, params json.RawMessage) {
		if directTS != nil {
			directTS.handleEvent(method, params)
		}
	}, func() {
		b.mu.Lock()
		if cur, ok := b.sessions[tid]; ok && cur == directTS {
			delete(b.sessions, tid)
		}
		b.mu.Unlock()
	})
	if err != nil {
		return nil, false, fmt.Errorf("attach to CDP target %q: %w", tid, err)
	}
	conn.defaultTimeout = b.defaultCallTimeout
	directTS = newCDPTargetSession(tid, "", conn, true, target.Title, target.URL)
	b.mu.Lock()
	b.sessions[tid] = directTS
	b.lastTargetID = tid
	b.mu.Unlock()
	directTS.enableDomains(ctx)
	return directTS, true, nil
}

func checkCDPPreExecGuards(target cdpTargetInfo, expectedURL, expectedTitle string) error {
	if exp := strings.TrimSpace(expectedURL); exp != "" {
		if !strings.Contains(strings.ToLower(target.URL), strings.ToLower(exp)) {
			return fmt.Errorf("target tab URL %q (title %q, target_id %q) does not match expected_url_contains %q; action aborted", target.URL, target.Title, target.canonicalID(), exp)
		}
	}
	if exp := strings.TrimSpace(expectedTitle); exp != "" {
		if !strings.Contains(strings.ToLower(target.Title), strings.ToLower(exp)) {
			return fmt.Errorf("target tab title %q (URL %q, target_id %q) does not match expected_title_contains %q; action aborted", target.Title, target.URL, target.canonicalID(), exp)
		}
	}
	return nil
}

// evalInCDPSession runs JS via Runtime.evaluate(awaitPromise=true, returnByValue=true).
// Expressions (including top-level await) and statement bodies with `return` are both supported without eval().
func (b *nativeCDPBackend) evalInCDPSession(ctx context.Context, ts *cdpTargetSession, script string, maxChars int) (resultType string, val any, rawStr string, totalChars int, truncated bool, err error) {
	runExpr := func(expr string) (json.RawMessage, error) {
		return ts.call(ctx, "Runtime.evaluate", map[string]any{
			"expression":    expr,
			"awaitPromise":  true,
			"returnByValue": true,
			"userGesture":   true,
		})
	}

	exprWrapped := "(async () => (\n" + script + "\n))()"
	bodyWrapped := "(async () => {\n" + script + "\n})()"

	tryBodyFirst := looksLikeStatementBody(script)
	var firstRaw json.RawMessage
	if tryBodyFirst {
		firstRaw, err = runExpr(bodyWrapped)
	} else {
		firstRaw, err = runExpr(exprWrapped)
	}
	if err != nil {
		return "", nil, "", 0, false, err
	}

	var parsed struct {
		Result struct {
			Type                string `json:"type"`
			Subtype             string `json:"subtype"`
			Value               any    `json:"value"`
			Description         string `json:"description"`
			UnserializableValue string `json:"unserializableValue"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				ClassName   string `json:"className"`
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(firstRaw, &parsed); err != nil {
		return "", nil, "", 0, false, fmt.Errorf("decode CDP Runtime.evaluate response: %w", err)
	}

	// If expression wrapping hit a SyntaxError, retry once as an async function body.
	if !tryBodyFirst && parsed.ExceptionDetails != nil && isCDPSyntaxException(parsed.ExceptionDetails.Text, parsed.ExceptionDetails.Exception) {
		secondRaw, err2 := runExpr(bodyWrapped)
		if err2 != nil {
			return "", nil, "", 0, false, err2
		}
		parsed = struct {
			Result struct {
				Type                string `json:"type"`
				Subtype             string `json:"subtype"`
				Value               any    `json:"value"`
				Description         string `json:"description"`
				UnserializableValue string `json:"unserializableValue"`
			} `json:"result"`
			ExceptionDetails *struct {
				Text      string `json:"text"`
				Exception *struct {
					ClassName   string `json:"className"`
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}{}
		if err := json.Unmarshal(secondRaw, &parsed); err != nil {
			return "", nil, "", 0, false, fmt.Errorf("decode CDP Runtime.evaluate response: %w", err)
		}
	}

	if parsed.ExceptionDetails != nil {
		msg := parsed.ExceptionDetails.Text
		if parsed.ExceptionDetails.Exception != nil && strings.TrimSpace(parsed.ExceptionDetails.Exception.Description) != "" {
			msg = parsed.ExceptionDetails.Exception.Description
		}
		return "", nil, "", 0, false, fmt.Errorf("JavaScript error in CDP tab: %s", strings.TrimSpace(msg))
	}

	if parsed.Result.Type == "undefined" {
		return "undefined", nil, "", 0, false, nil
	}
	if parsed.Result.Subtype == "null" {
		return "null", nil, "null", 4, false, nil
	}
	if parsed.Result.UnserializableValue != "" {
		s := parsed.Result.UnserializableValue
		return parsed.Result.Type, s, s, len([]rune(s)), false, nil
	}

	val = parsed.Result.Value
	resultType = parsed.Result.Type
	if resultType == "object" {
		if _, isSlice := val.([]any); isSlice {
			resultType = "array"
		}
	}

	if s, ok := val.(string); ok {
		runes := []rune(s)
		totalChars = len(runes)
		if maxChars > 0 && totalChars > maxChars {
			truncated = true
			s = string(runes[:maxChars])
			val = s
		}
		return "string", val, s, totalChars, truncated, nil
	}

	encoded, merr := json.Marshal(val)
	if merr != nil {
		desc := firstNonEmptyCUA(parsed.Result.Description, fmt.Sprint(val))
		return resultType, desc, desc, len([]rune(desc)), false, nil
	}
	rawStr = string(encoded)
	runes := []rune(rawStr)
	totalChars = len(runes)
	if maxChars > 0 && totalChars > maxChars {
		truncated = true
		rawStr = string(runes[:maxChars])
		val = nil
	}
	return resultType, val, rawStr, totalChars, truncated, nil
}

func looksLikeStatementBody(script string) bool {
	trimmed := strings.TrimSpace(script)
	if trimmed == "" {
		return false
	}
	// Parenthesized expressions and IIFEs like `(() => { ... })()` or `({a: 1})`
	// must be evaluated as expressions so their value is returned.
	if strings.HasPrefix(trimmed, "(") {
		return false
	}
	for _, prefix := range []string{"return ", "return;", "const ", "let ", "var ", "if ", "if(", "for ", "for(", "while ", "while(", "try ", "try{", "switch ", "throw "} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return strings.Contains(trimmed, ";\n") || strings.Contains(trimmed, "\nreturn ")
}

func isCDPSyntaxException(text string, ex *struct {
	ClassName   string `json:"className"`
	Description string `json:"description"`
}) bool {
	if strings.Contains(strings.ToLower(text), "syntaxerror") {
		return true
	}
	if ex != nil {
		if strings.EqualFold(ex.ClassName, "SyntaxError") || strings.Contains(strings.ToLower(ex.Description), "syntaxerror") {
			return true
		}
	}
	return false
}

// ReadPage implements BrowserPageBackend over native CDP.
func (b *nativeCDPBackend) ReadPage(ctx context.Context, req BrowserReadPageRequest) (BrowserReadPageResult, error) {
	if err := b.ensureConnected(ctx, req.CDPURL, false, cdpLaunchOptions{}); err != nil {
		return BrowserReadPageResult{}, err
	}

	b.mu.Lock()
	browserName := firstNonEmptyCUA(b.browserName, "Chromium (CDP)")
	b.mu.Unlock()

	if req.ListTabs {
		targets, err := b.listTargets(ctx, false)
		if err != nil {
			return BrowserReadPageResult{}, err
		}
		urlNeedle := strings.ToLower(strings.TrimSpace(req.URLContains))
		titleNeedle := strings.ToLower(strings.TrimSpace(req.TitleContains))
		tabs := make([]BrowserTabInfo, 0, len(targets))
		for idx, t := range targets {
			if urlNeedle != "" && !strings.Contains(strings.ToLower(t.URL), urlNeedle) {
				continue
			}
			if titleNeedle != "" && !strings.Contains(strings.ToLower(t.Title), titleNeedle) {
				continue
			}
			tabs = append(tabs, BrowserTabInfo{
				WindowIndex: 1,
				TabID:       t.canonicalID(),
				TabIndex:    idx + 1,
				Active:      idx == 0,
				Title:       t.Title,
				URL:         t.URL,
			})
		}
		return BrowserReadPageResult{
			Backend:  "cdp",
			Browser:  browserName,
			BundleID: "cdp",
			Tabs:     tabs,
			TabCount: len(tabs),
		}, nil
	}

	target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
	if err != nil {
		return BrowserReadPageResult{}, err
	}
	if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
		return BrowserReadPageResult{}, err
	}

	ts, _, err := b.ensureAttached(ctx, target)
	if err != nil {
		return BrowserReadPageResult{}, err
	}

	optsJSON, err := json.Marshal(map[string]any{
		"selector":          req.Selector,
		"format":            firstNonEmptyCUA(req.Format, "text"),
		"include_links":     req.IncludeLinks,
		"max_extract_chars": 1000000,
	})
	if err != nil {
		return BrowserReadPageResult{}, err
	}
	script := fmt.Sprintf("const __opts = %s;\n%s", string(optsJSON), cdpExtractPageBodyJS)
	_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, script, 0)
	if err != nil {
		return BrowserReadPageResult{}, err
	}
	rawVal, err := json.Marshal(val)
	if err != nil {
		return BrowserReadPageResult{}, err
	}
	var extracted struct {
		Title           string            `json:"title"`
		URL             string            `json:"url"`
		Content         string            `json:"content"`
		SourceTruncated bool              `json:"source_truncated"`
		MatchedCount    *int              `json:"matched_count"`
		Links           []BrowserPageLink `json:"links"`
		SelectorError   string            `json:"selector_error"`
		ExtractError    string            `json:"extract_error"`
	}
	if err := json.Unmarshal(rawVal, &extracted); err != nil {
		return BrowserReadPageResult{}, fmt.Errorf("decode CDP page extract: %w", err)
	}
	if extracted.SelectorError != "" {
		return BrowserReadPageResult{}, fmt.Errorf("invalid CSS selector: %s", extracted.SelectorError)
	}
	if extracted.ExtractError != "" {
		return BrowserReadPageResult{}, errors.New(extracted.ExtractError)
	}

	tabIdx := 1
	for i, t := range targets {
		if t.canonicalID() == target.canonicalID() {
			tabIdx = i + 1
			break
		}
	}
	active := tabIdx == 1
	hint := ""
	if req.Selector != "" && extracted.MatchedCount != nil && *extracted.MatchedCount == 0 {
		hint = "CSS selector matched 0 elements on this page"
	}
	return BrowserReadPageResult{
		Backend:         "cdp",
		Browser:         browserName,
		BundleID:        "cdp",
		WindowIndex:     1,
		TabID:           target.canonicalID(),
		TabIndex:        tabIdx,
		Active:          &active,
		Title:           firstNonEmptyCUA(extracted.Title, target.Title),
		URL:             firstNonEmptyCUA(extracted.URL, target.URL),
		Format:          firstNonEmptyCUA(req.Format, "text"),
		Selector:        req.Selector,
		MatchedCount:    extracted.MatchedCount,
		Content:         extracted.Content,
		SourceTruncated: extracted.SourceTruncated,
		Links:           extracted.Links,
		Hint:            hint,
	}, nil
}

// EvalJS implements BrowserEvalBackend over native CDP (supporting async Promises).
func (b *nativeCDPBackend) EvalJS(ctx context.Context, req BrowserEvalRequest) (BrowserEvalResult, error) {
	if err := b.ensureConnected(ctx, req.CDPURL, false, cdpLaunchOptions{}); err != nil {
		return BrowserEvalResult{}, err
	}

	target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
	if err != nil {
		return BrowserEvalResult{}, err
	}
	if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
		return BrowserEvalResult{}, err
	}

	ts, _, err := b.ensureAttached(ctx, target)
	if err != nil {
		return BrowserEvalResult{}, err
	}

	resType, val, rawStr, totalChars, truncated, err := b.evalInCDPSession(ctx, ts, req.Script, req.MaxChars)
	if err != nil {
		return BrowserEvalResult{}, err
	}

	b.mu.Lock()
	browserName := firstNonEmptyCUA(b.browserName, "Chromium (CDP)")
	b.mu.Unlock()

	tabIdx := 1
	for i, t := range targets {
		if t.canonicalID() == target.canonicalID() {
			tabIdx = i + 1
			break
		}
	}

	return BrowserEvalResult{
		Backend:     "cdp",
		Browser:     browserName,
		BundleID:    "cdp",
		WindowIndex: 1,
		TabID:       target.canonicalID(),
		TabIndex:    tabIdx,
		Active:      tabIdx == 1,
		Title:       target.Title,
		URL:         target.URL,
		ResultType:  resType,
		Value:       val,
		Raw:         rawStr,
		TotalChars:  totalChars,
		Truncated:   truncated,
	}, nil
}

// TabAction implements BrowserTabBackend over native CDP.
func (b *nativeCDPBackend) TabAction(ctx context.Context, req BrowserTabRequest) (BrowserTabResult, error) {
	autoLaunch := req.Action == "open" && req.AutoLaunch
	if err := b.ensureConnected(ctx, req.CDPURL, autoLaunch, cdpLaunchOptions{
		Browser:  req.Browser,
		Headless: b.backgroundOnly,
	}); err != nil {
		return BrowserTabResult{}, err
	}

	b.mu.Lock()
	browserName := firstNonEmptyCUA(b.browserName, "Chromium (CDP)")
	bConn := b.browserConn
	httpURL := b.httpURL
	b.mu.Unlock()

	switch req.Action {
	case "open":
		if err := validateBrowserNavigationURL(req.URL); err != nil {
			return BrowserTabResult{}, err
		}
		var newTargetID string
		if bConn != nil && !bConn.isClosed() {
			raw, err := bConn.Call(ctx, "", "Target.createTarget", map[string]any{
				"url":        req.URL,
				"background": req.Active != nil && !*req.Active,
			})
			if err == nil {
				var resp struct {
					TargetID string `json:"targetId"`
				}
				if json.Unmarshal(raw, &resp) == nil && resp.TargetID != "" {
					newTargetID = resp.TargetID
				}
			}
		}
		if newTargetID == "" && httpURL != "" {
			t, err := cdpCreateTargetHTTP(ctx, httpURL, req.URL)
			if err != nil {
				return BrowserTabResult{}, err
			}
			newTargetID = t.canonicalID()
		}
		if newTargetID == "" {
			return BrowserTabResult{}, errors.New("failed to create new CDP tab")
		}

		// Attach immediately so Console & Network capture starts right away.
		targets, _ := b.listTargets(ctx, false)
		target := cdpTargetInfo{ID: newTargetID, Type: "page", URL: req.URL}
		tabIdx := len(targets)
		for i, t := range targets {
			if t.canonicalID() == newTargetID {
				target = t
				tabIdx = i + 1
				break
			}
		}
		if ts, _, err := b.ensureAttached(ctx, target); err == nil {
			if req.WaitUntil != "" && req.WaitUntil != "none" && req.URL != "about:blank" {
				b.waitForReadyState(ctx, ts, req.WaitUntil, req.TimeoutMS)
			}
			if title, curURL := b.queryTabLocation(ctx, ts); curURL != "" {
				target.Title = firstNonEmptyCUA(title, target.Title)
				target.URL = curURL
			}
		}
		active := req.Active == nil || *req.Active
		return BrowserTabResult{
			Action:      "open",
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       newTargetID,
			TargetID:    newTargetID,
			TabIndex:    tabIdx,
			Active:      active,
			Title:       target.Title,
			URL:         target.URL,
		}, nil

	case "activate":
		target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
		if err != nil {
			return BrowserTabResult{}, err
		}
		if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
			return BrowserTabResult{}, err
		}
		tid := target.canonicalID()
		activated := false
		if bConn != nil && !bConn.isClosed() {
			if _, err := bConn.Call(ctx, "", "Target.activateTarget", map[string]any{"targetId": tid}); err == nil {
				activated = true
			}
		}
		if !activated && httpURL != "" {
			if err := cdpSimpleHTTPAction(ctx, httpURL+"/json/activate/"+url.PathEscape(tid)); err != nil {
				return BrowserTabResult{}, err
			}
		}
		b.mu.Lock()
		b.lastTargetID = tid
		b.mu.Unlock()
		tabIdx := findTargetIndex(targets, tid)
		return BrowserTabResult{
			Action:      "activate",
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       tid,
			TargetID:    tid,
			TabIndex:    tabIdx,
			Active:      true,
			Title:       target.Title,
			URL:         target.URL,
		}, nil

	case "navigate":
		if err := validateBrowserNavigationURL(req.URL); err != nil {
			return BrowserTabResult{}, err
		}
		target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
		if err != nil {
			return BrowserTabResult{}, err
		}
		if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
			return BrowserTabResult{}, err
		}
		ts, _, err := b.ensureAttached(ctx, target)
		if err != nil {
			return BrowserTabResult{}, err
		}
		waitMode := strings.ToLower(strings.TrimSpace(req.WaitUntil))
		if waitMode == "" {
			waitMode = "load"
		}
		var waiter chan struct{}
		if waitMode == "load" {
			waiter = ts.registerLoadWaiter(false)
		} else if waitMode == "domcontentloaded" {
			waiter = ts.registerLoadWaiter(true)
		}

		navCtx, navCancel := withCDPActionTimeout(ctx, req.TimeoutMS, 1000, maxCDPNavTimeoutMs)
		navRaw, err := ts.call(navCtx, "Page.navigate", map[string]any{"url": req.URL})
		navCancel()
		if err != nil {
			return BrowserTabResult{}, err
		}
		var navResp struct {
			ErrorText string `json:"errorText"`
		}
		if json.Unmarshal(navRaw, &navResp) == nil && navResp.ErrorText != "" {
			return BrowserTabResult{}, fmt.Errorf("CDP Page.navigate failed: %s", navResp.ErrorText)
		}

		timedOut := false
		if waiter != nil {
			timeout := time.Duration(clampCDPInt(req.TimeoutMS, 1000, maxCDPNavTimeoutMs, defaultCDPNavTimeoutMs)) * time.Millisecond
			timer := time.NewTimer(timeout)
			select {
			case <-waiter:
			case <-timer.C:
				timedOut = true
			case <-ctx.Done():
				timer.Stop()
				return BrowserTabResult{}, ctx.Err()
			}
			timer.Stop()
		}
		title, curURL := b.queryTabLocation(ctx, ts)
		tid := target.canonicalID()
		hint := ""
		if timedOut {
			hint = fmt.Sprintf("navigation triggered but %s event did not fire within timeout; page may still be loading", waitMode)
		}
		return BrowserTabResult{
			Action:      "navigate",
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       tid,
			TargetID:    tid,
			TabIndex:    findTargetIndex(targets, tid),
			Active:      true,
			Title:       firstNonEmptyCUA(title, target.Title),
			URL:         firstNonEmptyCUA(curURL, req.URL),
			Hint:        hint,
		}, nil

	case "reload":
		target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
		if err != nil {
			return BrowserTabResult{}, err
		}
		if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
			return BrowserTabResult{}, err
		}
		ts, _, err := b.ensureAttached(ctx, target)
		if err != nil {
			return BrowserTabResult{}, err
		}
		waitMode := strings.ToLower(strings.TrimSpace(req.WaitUntil))
		if waitMode == "" {
			waitMode = "load"
		}
		var waiter chan struct{}
		if waitMode == "load" {
			waiter = ts.registerLoadWaiter(false)
		} else if waitMode == "domcontentloaded" {
			waiter = ts.registerLoadWaiter(true)
		}
		relCtx, relCancel := withCDPActionTimeout(ctx, req.TimeoutMS, 1000, maxCDPNavTimeoutMs)
		_, err = ts.call(relCtx, "Page.reload", map[string]any{"ignoreCache": req.IgnoreCache})
		relCancel()
		if err != nil {
			return BrowserTabResult{}, err
		}
		if waiter != nil {
			timeout := time.Duration(clampCDPInt(req.TimeoutMS, 1000, maxCDPNavTimeoutMs, defaultCDPNavTimeoutMs)) * time.Millisecond
			timer := time.NewTimer(timeout)
			select {
			case <-waiter:
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return BrowserTabResult{}, ctx.Err()
			}
			timer.Stop()
		}
		title, curURL := b.queryTabLocation(ctx, ts)
		tid := target.canonicalID()
		return BrowserTabResult{
			Action:      "reload",
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       tid,
			TargetID:    tid,
			TabIndex:    findTargetIndex(targets, tid),
			Active:      true,
			Title:       firstNonEmptyCUA(title, target.Title),
			URL:         firstNonEmptyCUA(curURL, target.URL),
		}, nil

	case "back", "forward":
		target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
		if err != nil {
			return BrowserTabResult{}, err
		}
		if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
			return BrowserTabResult{}, err
		}
		ts, _, err := b.ensureAttached(ctx, target)
		if err != nil {
			return BrowserTabResult{}, err
		}
		histRaw, err := ts.call(ctx, "Page.getNavigationHistory", nil)
		if err != nil {
			return BrowserTabResult{}, err
		}
		var hist struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID    int    `json:"id"`
				URL   string `json:"url"`
				Title string `json:"title"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(histRaw, &hist); err != nil {
			return BrowserTabResult{}, fmt.Errorf("decode navigation history: %w", err)
		}
		nextIdx := hist.CurrentIndex - 1
		if req.Action == "forward" {
			nextIdx = hist.CurrentIndex + 1
		}
		if nextIdx < 0 || nextIdx >= len(hist.Entries) {
			return BrowserTabResult{}, fmt.Errorf("cannot go %s: already at boundary of navigation history (%d/%d)", req.Action, hist.CurrentIndex+1, len(hist.Entries))
		}
		dest := hist.Entries[nextIdx]
		if _, err := ts.call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": dest.ID}); err != nil {
			return BrowserTabResult{}, err
		}
		title, curURL := b.queryTabLocation(ctx, ts)
		tid := target.canonicalID()
		return BrowserTabResult{
			Action:      req.Action,
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       tid,
			TargetID:    tid,
			TabIndex:    findTargetIndex(targets, tid),
			Active:      true,
			Title:       firstNonEmptyCUA(title, dest.Title),
			URL:         firstNonEmptyCUA(curURL, dest.URL),
		}, nil

	case "close":
		target, targets, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
		if err != nil {
			return BrowserTabResult{}, err
		}
		if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
			return BrowserTabResult{}, err
		}
		tid := target.canonicalID()
		closed := false
		if bConn != nil && !bConn.isClosed() {
			if _, err := bConn.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": tid}); err == nil {
				closed = true
			}
		}
		if !closed && httpURL != "" {
			if err := cdpSimpleHTTPAction(ctx, httpURL+"/json/close/"+url.PathEscape(tid)); err != nil {
				return BrowserTabResult{}, err
			}
		}
		b.mu.Lock()
		if ts, ok := b.sessions[tid]; ok {
			delete(b.sessions, tid)
			if ts.sessionID != "" {
				delete(b.bySessionID, ts.sessionID)
			}
			ts.close()
		}
		if b.lastTargetID == tid {
			b.lastTargetID = ""
		}
		b.mu.Unlock()
		return BrowserTabResult{
			Action:      "close",
			Backend:     "cdp",
			Browser:     browserName,
			BundleID:    "cdp",
			WindowIndex: 1,
			TabID:       tid,
			TargetID:    tid,
			TabIndex:    findTargetIndex(targets, tid),
			Closed:      true,
			Title:       target.Title,
			URL:         target.URL,
		}, nil

	default:
		return BrowserTabResult{}, fmt.Errorf("unsupported browser_tab action %q", req.Action)
	}
}

func cdpCreateTargetHTTP(ctx context.Context, httpURL, targetURL string) (cdpTargetInfo, error) {
	endpoint := httpURL + "/json/new?" + url.QueryEscape(targetURL)
	client := &http.Client{Timeout: 5 * time.Second}
	// Chromium 111+ requires PUT for /json/new; fall back to GET for older endpoints.
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if err != nil {
			return cdpTargetInfo{}, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return cdpTargetInfo{}, err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusMethodNotAllowed && method == http.MethodPut {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return cdpTargetInfo{}, fmt.Errorf("CDP /json/new returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var info cdpTargetInfo
		if err := json.Unmarshal(body, &info); err != nil {
			return cdpTargetInfo{}, fmt.Errorf("decode CDP /json/new response: %w", err)
		}
		return info, nil
	}
	return cdpTargetInfo{}, errors.New("CDP /json/new failed")
}

func cdpSimpleHTTPAction(ctx context.Context, endpoint string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("CDP endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func findTargetIndex(targets []cdpTargetInfo, targetID string) int {
	for i, t := range targets {
		if t.canonicalID() == targetID {
			return i + 1
		}
	}
	return 1
}

func (b *nativeCDPBackend) waitForReadyState(ctx context.Context, ts *cdpTargetSession, waitUntil string, timeoutMS int) {
	timeout := time.Duration(clampCDPInt(timeoutMS, 500, maxCDPNavTimeoutMs, 8000)) * time.Millisecond
	deadline := time.Now().Add(timeout)
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for time.Now().Before(deadline) {
		_, val, _, _, _, err := b.evalInCDPSession(waitCtx, ts, "document.readyState", 64)
		if err == nil {
			state := strings.ToLower(fmt.Sprint(val))
			if state == "complete" || (waitUntil == "domcontentloaded" && state == "interactive") {
				return
			}
		}
		select {
		case <-waitCtx.Done():
			return
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func (b *nativeCDPBackend) queryTabLocation(ctx context.Context, ts *cdpTargetSession) (title, curURL string) {
	_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, "({title: document.title || '', url: location.href || ''})", 2048)
	if err != nil {
		return "", ""
	}
	if m, ok := val.(map[string]any); ok {
		if t, ok := m["title"].(string); ok {
			title = t
		}
		if u, ok := m["url"].(string); ok {
			curURL = u
		}
	}
	return title, curURL
}

func clampCDPInt(val, minV, maxV, defV int) int {
	if val <= 0 {
		return defV
	}
	if val < minV {
		return minV
	}
	if val > maxV {
		return maxV
	}
	return val
}

func withCDPActionTimeout(ctx context.Context, timeoutMS, minMS, maxMS int) (context.Context, context.CancelFunc) {
	if timeoutMS <= 0 {
		return ctx, func() {}
	}
	ms := clampCDPInt(timeoutMS, minMS, maxMS, timeoutMS)
	return context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
}

// HandleAction executes all browser_cdp actions.
func (b *nativeCDPBackend) HandleAction(ctx context.Context, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	switch req.Action {
	case "status":
		discovered := discoverLocalCDPEndpoints(ctx)
		installs := discoverInstalledChromiumBrowsers(b.isAppAllowed)
		installedNames := make([]string, 0, len(installs))
		for _, in := range installs {
			installedNames = append(installedNames, in.Name)
		}

		b.mu.Lock()
		res := BrowserCDPResult{
			Action:            "status",
			Connected:         b.httpURL != "" || b.browserWSURL != "",
			Browser:           b.browserName,
			ProtocolVersion:   b.protocolVer,
			HTTPURL:           b.httpURL,
			WSURL:             b.browserWSURL,
			Discovered:        discovered,
			InstalledBrowsers: installedNames,
		}
		if b.managed != nil {
			res.Managed = true
			res.ManagedPID = b.managed.pid
			res.Headless = b.managed.headless
			res.UserDataDir = b.managed.userDataDir
		}
		for tid, ts := range b.sessions {
			cc, nc := ts.counts()
			ts.mu.Lock()
			tTitle, tURL := ts.title, ts.url
			ts.mu.Unlock()
			res.Targets = append(res.Targets, BrowserCDPTargetSummary{
				TargetID:     tid,
				Type:         "page",
				Title:        tTitle,
				URL:          tURL,
				Attached:     true,
				ConsoleCount: cc,
				NetworkCount: nc,
			})
		}
		b.mu.Unlock()
		sort.Slice(res.Targets, func(i, j int) bool { return res.Targets[i].TargetID < res.Targets[j].TargetID })
		return res, nil, nil

	case "connect":
		if strings.TrimSpace(req.CDPURL) != "" {
			if err := b.connectEndpoint(ctx, req.CDPURL); err != nil {
				return BrowserCDPResult{}, nil, err
			}
		} else {
			if err := b.ensureConnected(ctx, "", false, cdpLaunchOptions{}); err != nil {
				return BrowserCDPResult{}, nil, err
			}
		}
		targets, _ := b.listTargets(ctx, false)
		b.mu.Lock()
		res := BrowserCDPResult{
			Action:          "connect",
			Connected:       true,
			Browser:         b.browserName,
			ProtocolVersion: b.protocolVer,
			HTTPURL:         b.httpURL,
			WSURL:           b.browserWSURL,
			Targets:         b.summarizeTargetsLocked(targets),
		}
		b.mu.Unlock()
		return res, nil, nil

	case "launch":
		headless := b.backgroundOnly
		if req.Headless != nil {
			if b.backgroundOnly && !*req.Headless {
				return BrowserCDPResult{}, nil, errors.New("cannot launch a visible browser window in --background-only mode; pass headless=true or omit headless")
			}
			headless = *req.Headless
		}
		opts := cdpLaunchOptions{
			Browser:     req.Browser,
			Headless:    headless,
			Ephemeral:   req.Ephemeral,
			UserDataDir: req.UserDataDir,
			URL:         req.URL,
			Width:       req.Width,
			Height:      req.Height,
		}
		if err := b.launchAndConnect(ctx, opts); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		targets, _ := b.listTargets(ctx, false)
		// Auto-attach the initial page target so console/network events capture immediately.
		if len(targets) > 0 {
			_, _, _ = b.ensureAttached(ctx, targets[0])
		}
		b.mu.Lock()
		res := BrowserCDPResult{
			Action:          "launch",
			Connected:       true,
			Managed:         true,
			Browser:         b.browserName,
			ProtocolVersion: b.protocolVer,
			HTTPURL:         b.httpURL,
			WSURL:           b.browserWSURL,
			Headless:        headless,
			Targets:         b.summarizeTargetsLocked(targets),
		}
		if b.managed != nil {
			res.ManagedPID = b.managed.pid
			res.UserDataDir = b.managed.userDataDir
		}
		b.mu.Unlock()
		return res, nil, nil

	case "close_browser":
		b.mu.Lock()
		wasManaged := b.managed != nil
		prevPID := 0
		if b.managed != nil {
			prevPID = b.managed.pid
		}
		b.mu.Unlock()
		_ = b.Close()
		return BrowserCDPResult{
			Action:     "close_browser",
			Connected:  false,
			Managed:    wasManaged,
			ManagedPID: prevPID,
		}, nil, nil
	}

	// All remaining actions require an active CDP connection.
	if err := b.ensureConnected(ctx, req.CDPURL, req.AutoLaunch, cdpLaunchOptions{
		Browser:  req.Browser,
		Headless: b.backgroundOnly || (req.Headless != nil && *req.Headless),
	}); err != nil {
		return BrowserCDPResult{}, nil, err
	}

	if req.Action == "targets" {
		targets, err := b.listTargets(ctx, req.IncludeAllTargets)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		b.mu.Lock()
		res := BrowserCDPResult{
			Action:    "targets",
			Connected: true,
			Browser:   b.browserName,
			HTTPURL:   b.httpURL,
			Targets:   b.summarizeTargetsLocked(targets),
		}
		b.mu.Unlock()
		return res, nil, nil
	}

	target, _, err := b.resolveTarget(ctx, req.TargetID, req.TabID, req.URLContains, req.TitleContains, req.TabIndex)
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}
	if err := checkCDPPreExecGuards(target, req.ExpectedURLContains, req.ExpectedTitleContains); err != nil {
		return BrowserCDPResult{}, nil, err
	}
	ts, newlyAttached, err := b.ensureAttached(ctx, target)
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}

	b.mu.Lock()
	browserName := firstNonEmptyCUA(b.browserName, "Chromium (CDP)")
	b.mu.Unlock()
	tid := target.canonicalID()

	switch req.Action {
	case "attach":
		cc, nc := ts.counts()
		return BrowserCDPResult{
			Action:       "attach",
			Connected:    true,
			Browser:      browserName,
			TargetID:     tid,
			Title:        target.Title,
			URL:          target.URL,
			ConsoleCount: cc,
			NetworkCount: nc,
			Hint:         "attached to target; console messages, uncaught JS exceptions, and network requests are now being buffered in real time",
		}, nil, nil

	case "console":
		limit := clampCDPInt(req.Limit, 1, maxCDPLogLimit, defaultCDPLogLimit)
		levelFilter := strings.ToLower(strings.TrimSpace(req.Level))
		contains := strings.ToLower(strings.TrimSpace(req.Contains))

		ts.mu.Lock()
		var matched []cdpConsoleEntry
		for _, e := range ts.consoleEntries {
			if levelFilter != "" && !strings.EqualFold(e.Level, levelFilter) {
				continue
			}
			if contains != "" && !strings.Contains(strings.ToLower(e.Text), contains) && !strings.Contains(strings.ToLower(e.URL), contains) {
				continue
			}
			matched = append(matched, e)
		}
		total := len(matched)
		if len(matched) > limit {
			matched = matched[len(matched)-limit:]
		}
		if req.ClearLogs {
			ts.consoleEntries = nil
		}
		ts.mu.Unlock()

		hint := ""
		if newlyAttached && total == 0 {
			hint = "just attached to this target; only console events emitted after attach are captured (reload or trigger the action to capture new logs)"
		}
		return BrowserCDPResult{
			Action:       "console",
			Connected:    true,
			Browser:      browserName,
			TargetID:     tid,
			Title:        target.Title,
			URL:          target.URL,
			ConsoleCount: total,
			Console:      matched,
			Truncated:    total > len(matched),
			Hint:         hint,
		}, nil, nil

	case "network":
		if strings.TrimSpace(req.RequestID) != "" {
			rid := strings.TrimSpace(req.RequestID)
			ts.mu.Lock()
			var found *cdpNetworkEntry
			if entry := ts.networkByID[rid]; entry != nil {
				cp := *entry
				found = &cp
			}
			ts.mu.Unlock()
			if found == nil {
				return BrowserCDPResult{}, nil, fmt.Errorf("network request_id %q not found in buffer for target %q", rid, tid)
			}
			res := BrowserCDPResult{
				Action:    "network",
				Connected: true,
				Browser:   browserName,
				TargetID:  tid,
				Title:     target.Title,
				URL:       target.URL,
				Request:   found,
			}
			if req.IncludeBody {
				raw, err := ts.call(ctx, "Network.getResponseBody", map[string]any{"requestId": rid})
				if err != nil {
					res.Hint = fmt.Sprintf("response body unavailable: %v", err)
				} else {
					var bodyResp struct {
						Body          string `json:"body"`
						Base64Encoded bool   `json:"base64Encoded"`
					}
					if json.Unmarshal(raw, &bodyResp) == nil {
						bodyStr := bodyResp.Body
						res.BodyBase64 = bodyResp.Base64Encoded
						maxC := clampCDPInt(req.MaxChars, minBrowserMaxChars, maxBrowserMaxChars, defaultBrowserMaxChars)
						runes := []rune(bodyStr)
						if len(runes) > maxC {
							bodyStr = string(runes[:maxC])
							res.Truncated = true
						}
						res.ResponseBody = bodyStr
					}
				}
			}
			return res, nil, nil
		}

		limit := clampCDPInt(req.Limit, 1, maxCDPLogLimit, defaultCDPLogLimit)
		urlFilter := strings.ToLower(strings.TrimSpace(req.NetworkURLContains))
		methodFilter := strings.ToUpper(strings.TrimSpace(req.MethodFilter))
		typeFilter := strings.ToLower(strings.TrimSpace(req.ResourceType))

		ts.mu.Lock()
		var matched []cdpNetworkEntry
		for _, e := range ts.networkEntries {
			if urlFilter != "" && !strings.Contains(strings.ToLower(e.URL), urlFilter) {
				continue
			}
			if methodFilter != "" && e.Method != methodFilter {
				continue
			}
			if typeFilter != "" && strings.ToLower(e.ResourceType) != typeFilter {
				continue
			}
			if req.FailedOnly && !e.Failed && e.Status < 400 {
				continue
			}
			if req.StatusMin > 0 && e.Status < req.StatusMin {
				continue
			}
			if req.StatusMax > 0 && (e.Status == 0 || e.Status > req.StatusMax) {
				continue
			}
			cp := *e
			if !req.IncludeHeaders {
				cp.RequestHeaders = nil
				cp.ResponseHeaders = nil
			}
			matched = append(matched, cp)
		}
		total := len(matched)
		if len(matched) > limit {
			matched = matched[len(matched)-limit:]
		}
		if req.ClearLogs {
			ts.networkEntries = nil
			ts.networkByID = make(map[string]*cdpNetworkEntry)
		}
		ts.mu.Unlock()

		hint := ""
		if newlyAttached && total == 0 {
			hint = "just attached to this target; only network requests initiated after attach are captured (reload or interact with the page to observe requests)"
		}
		return BrowserCDPResult{
			Action:       "network",
			Connected:    true,
			Browser:      browserName,
			TargetID:     tid,
			Title:        target.Title,
			URL:          target.URL,
			NetworkCount: total,
			Network:      matched,
			Truncated:    total > len(matched),
			Hint:         hint,
		}, nil, nil

	case "eval":
		if strings.TrimSpace(req.Script) == "" {
			return BrowserCDPResult{}, nil, errors.New("script is required for browser_cdp action='eval'")
		}
		maxC := clampCDPInt(req.MaxChars, minBrowserMaxChars, maxBrowserMaxChars, defaultBrowserMaxChars)
		evalCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		resType, val, rawStr, totalChars, truncated, err := b.evalInCDPSession(evalCtx, ts, req.Script, maxC)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		return BrowserCDPResult{
			Action:     "eval",
			Connected:  true,
			Browser:    browserName,
			TargetID:   tid,
			Title:      target.Title,
			URL:        target.URL,
			ResultType: resType,
			Value:      val,
			Raw:        rawStr,
			TotalChars: totalChars,
			Truncated:  truncated,
		}, nil, nil

	case "read_page":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		pageRes, err := b.ReadPage(actCtx, BrowserReadPageRequest{
			CDPURL:                req.CDPURL,
			TargetID:              tid,
			Selector:              req.Selector,
			Format:                firstNonEmptyCUA(req.Format, "text"),
			MaxChars:              clampCDPInt(req.MaxChars, minBrowserMaxChars, maxBrowserMaxChars, defaultBrowserMaxChars),
			Offset:                req.Offset,
			IncludeLinks:          req.IncludeLinks,
			ExpectedURLContains:   req.ExpectedURLContains,
			ExpectedTitleContains: req.ExpectedTitleContains,
		})
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		applyBrowserContentPagination(&pageRes, req.Offset, clampCDPInt(req.MaxChars, minBrowserMaxChars, maxBrowserMaxChars, defaultBrowserMaxChars))
		return BrowserCDPResult{
			Action:       "read_page",
			Connected:    true,
			Browser:      browserName,
			TargetID:     tid,
			Title:        pageRes.Title,
			URL:          pageRes.URL,
			Content:      pageRes.Content,
			TotalChars:   pageRes.TotalChars,
			Truncated:    pageRes.Truncated,
			MatchedCount: pageRes.MatchedCount,
			Links:        pageRes.Links,
			Hint:         pageRes.Hint,
		}, nil, nil

	case "screenshot":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPScreenshot(actCtx, ts, browserName, target, req)

	case "click":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPClick(actCtx, ts, browserName, target, req)

	case "fill":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPFill(actCtx, ts, browserName, target, req)

	case "type":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPType(actCtx, ts, browserName, target, req)

	case "press_key":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPPressKey(actCtx, ts, browserName, target, req)

	case "wait_for":
		return b.handleCDPWaitFor(ctx, ts, browserName, target, req)

	case "set_files":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPSetFiles(actCtx, ts, browserName, target, req)

	case "emulate":
		actCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		return b.handleCDPEmulate(actCtx, ts, browserName, target, req)

	case "send":
		method := strings.TrimSpace(req.CDPMethod)
		if method == "" {
			return BrowserCDPResult{}, nil, errors.New("cdp_method is required for browser_cdp action='send'")
		}
		if blockedRawCDPMethods[strings.ToLower(method)] {
			return BrowserCDPResult{}, nil, fmt.Errorf("CDP method %q is blocked by privacy policy (cookie reading/injection is disabled)", method)
		}
		sendCtx, cancel := withCDPActionTimeout(ctx, req.TimeoutMS, 100, maxCDPEvalTimeoutMs)
		defer cancel()
		raw, err := ts.call(sendCtx, method, req.CDPParams)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		var val any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &val)
		}
		return BrowserCDPResult{
			Action:    "send",
			Connected: true,
			Browser:   browserName,
			TargetID:  tid,
			Title:     target.Title,
			URL:       target.URL,
			Value:     val,
		}, nil, nil

	default:
		return BrowserCDPResult{}, nil, fmt.Errorf("unsupported browser_cdp action %q", req.Action)
	}
}

func (b *nativeCDPBackend) summarizeTargetsLocked(targets []cdpTargetInfo) []BrowserCDPTargetSummary {
	out := make([]BrowserCDPTargetSummary, 0, len(targets))
	for _, t := range targets {
		tid := t.canonicalID()
		sum := BrowserCDPTargetSummary{
			TargetID: tid,
			Type:     t.Type,
			Title:    t.Title,
			URL:      t.URL,
		}
		if ts, ok := b.sessions[tid]; ok && ts.conn != nil && !ts.conn.isClosed() {
			sum.Attached = true
			sum.ConsoleCount, sum.NetworkCount = ts.counts()
		}
		out = append(out, sum)
	}
	return out
}

func (b *nativeCDPBackend) handleCDPScreenshot(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "png"
	}
	if format != "png" && format != "jpeg" {
		return BrowserCDPResult{}, nil, fmt.Errorf("invalid screenshot format %q; expected 'png' or 'jpeg'", req.Format)
	}

	jpegQuality := req.Quality
	if jpegQuality <= 0 {
		jpegQuality = defaultJPEGQuality
	}
	if jpegQuality > 100 {
		jpegQuality = 100
	}

	params := map[string]any{
		"format": format,
	}
	if format == "jpeg" {
		params["quality"] = jpegQuality
	}
	if req.FullPage {
		params["captureBeyondViewport"] = true
	}

	if sel := strings.TrimSpace(req.Selector); sel != "" {
		selJSON, _ := json.Marshal(sel)
		js := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return {error: "no element matched selector"};
			el.scrollIntoView({block: "center", inline: "center"});
			const r = el.getBoundingClientRect();
			if (r.width < 1 || r.height < 1) return {error: "matched element has zero size"};
			return {x: r.left + window.scrollX, y: r.top + window.scrollY, width: r.width, height: r.height};
		})()`, string(selJSON))
		_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, js, 2048)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		m, ok := val.(map[string]any)
		if !ok {
			return BrowserCDPResult{}, nil, fmt.Errorf("screenshot selector %q: failed to resolve element bounding box", sel)
		}
		if errMsg, ok := m["error"].(string); ok && errMsg != "" {
			return BrowserCDPResult{}, nil, fmt.Errorf("screenshot selector %q: %s", sel, errMsg)
		}
		if _, hasW := m["width"].(float64); !hasW {
			return BrowserCDPResult{}, nil, fmt.Errorf("screenshot selector %q: invalid bounding box returned", sel)
		}
		params["clip"] = map[string]any{
			"x":      m["x"],
			"y":      m["y"],
			"width":  m["width"],
			"height": m["height"],
			"scale":  1,
		}
		params["captureBeyondViewport"] = true
	}

	raw, err := ts.call(ctx, "Page.captureScreenshot", params)
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}
	var shotResp struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shotResp); err != nil || shotResp.Data == "" {
		return BrowserCDPResult{}, nil, errors.New("CDP Page.captureScreenshot returned empty image data")
	}

	imgBytes, err := base64.StdEncoding.DecodeString(shotResp.Data)
	if err != nil {
		return BrowserCDPResult{}, nil, fmt.Errorf("decode CDP screenshot base64: %w", err)
	}

	// Preserve full resolution on disk when output_path or save_temp is requested.
	savedPath := ""
	if outPath := strings.TrimSpace(req.OutputPath); outPath != "" {
		safe, err := validateSafeCDPOutputPath(outPath)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		if err := os.WriteFile(safe, imgBytes, 0o600); err != nil {
			return BrowserCDPResult{}, nil, fmt.Errorf("write screenshot to %q: %w", safe, err)
		}
		savedPath = safe
	} else if req.SaveTemp {
		ext := ".png"
		if format == "jpeg" {
			ext = ".jpg"
		}
		f, err := os.CreateTemp("", "gbx-cdp-shot-*"+ext)
		if err != nil {
			return BrowserCDPResult{}, nil, fmt.Errorf("create temp screenshot file: %w", err)
		}
		_, werr := f.Write(imgBytes)
		cerr := f.Close()
		if werr != nil {
			_ = os.Remove(f.Name())
			return BrowserCDPResult{}, nil, werr
		}
		if cerr != nil {
			_ = os.Remove(f.Name())
			return BrowserCDPResult{}, nil, cerr
		}
		savedPath = f.Name()
	}

	// Downscale oversized inline screenshots (default max_dim=1280; 0 disables)
	// so multi-screenshot contexts stay compact even when output_path is set.
	maxDim := defaultCDPScreenshotMaxDim
	if req.MaxDim != nil {
		maxDim = *req.MaxDim
	}
	inlineBytes, inlineB64, w, h, err := downscaleCDPScreenshotInline(imgBytes, shotResp.Data, format, jpegQuality, maxDim)
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}

	mimeType := "image/" + format
	res := BrowserCDPResult{
		Action:      "screenshot",
		Connected:   true,
		Browser:     browserName,
		TargetID:    target.canonicalID(),
		Title:       target.Title,
		URL:         target.URL,
		ImageWidth:  w,
		ImageHeight: h,
		MimeType:    mimeType,
		Bytes:       len(inlineBytes),
		SavedPath:   savedPath,
	}
	return res, []imageContent{{Data: inlineB64, MimeType: mimeType}}, nil
}

func downscaleCDPScreenshotInline(rawBytes []byte, rawB64, format string, jpegQuality, maxDim int) ([]byte, string, int, int, error) {
	origW, origH := 0, 0
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(rawBytes)); err == nil {
		origW, origH = cfg.Width, cfg.Height
	}
	if maxDim <= 0 || origW <= 0 || origH <= 0 {
		return rawBytes, rawB64, origW, origH, nil
	}
	longest := origW
	if origH > longest {
		longest = origH
	}
	if longest <= maxDim {
		return rawBytes, rawB64, origW, origH, nil
	}

	srcImg, _, err := image.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return rawBytes, rawB64, origW, origH, nil
	}
	ratio := float64(maxDim) / float64(longest)
	dstW := maxInt(1, int(math.Round(float64(origW)*ratio)))
	dstH := maxInt(1, int(math.Round(float64(origH)*ratio)))
	resized := resizeBilinear(srcImg, srcImg.Bounds(), dstW, dstH)

	var buf bytes.Buffer
	if format == "jpeg" {
		q := jpegQuality
		if q <= 0 {
			q = defaultJPEGQuality
		}
		if q > 100 {
			q = 100
		}
		if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", 0, 0, fmt.Errorf("encode resized CDP jpeg screenshot: %w", err)
		}
	} else {
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, resized); err != nil {
			return nil, "", 0, 0, fmt.Errorf("encode resized CDP png screenshot: %w", err)
		}
	}
	out := buf.Bytes()
	return out, base64.StdEncoding.EncodeToString(out), dstW, dstH, nil
}

func validateSafeCDPOutputPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("output_path must not be empty")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", errors.New("invalid output_path: NUL byte not allowed")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, "\\", "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid output_path %q: '..' traversal is not allowed", raw)
		}
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("invalid output_path %q: must be an absolute path", raw)
	}
	cleaned := filepath.Clean(trimmed)
	if fi, err := os.Lstat(cleaned); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("invalid output_path %q: symlinks are not allowed", raw)
		}
		if fi.IsDir() {
			return "", fmt.Errorf("invalid output_path %q: path is a directory", raw)
		}
	}
	return cleaned, nil
}

func (b *nativeCDPBackend) handleCDPClick(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	var x, y float64
	if sel := strings.TrimSpace(req.Selector); sel != "" {
		selJSON, _ := json.Marshal(sel)
		js := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return {error: "no element matched selector"};
			el.scrollIntoView({block: "center", inline: "center"});
			const r = el.getBoundingClientRect();
			if (r.width < 1 || r.height < 1) return {error: "matched element is not visible (zero size)"};
			return {x: r.left + r.width / 2, y: r.top + r.height / 2, tag: el.tagName.toLowerCase(), text: (el.innerText || el.getAttribute("aria-label") || "").trim().slice(0, 120)};
		})()`, string(selJSON))
		_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, js, 2048)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		m, ok := val.(map[string]any)
		if !ok {
			return BrowserCDPResult{}, nil, fmt.Errorf("click selector %q: failed to resolve element coordinates", sel)
		}
		if errMsg, ok := m["error"].(string); ok && errMsg != "" {
			return BrowserCDPResult{}, nil, fmt.Errorf("click selector %q: %s", sel, errMsg)
		}
		var xOk, yOk bool
		x, xOk = m["x"].(float64)
		y, yOk = m["y"].(float64)
		if !xOk || !yOk {
			return BrowserCDPResult{}, nil, fmt.Errorf("click selector %q: element coordinates unavailable", sel)
		}
	} else if req.X != nil && req.Y != nil {
		x = *req.X
		y = *req.Y
	} else {
		return BrowserCDPResult{}, nil, errors.New("click requires either selector or x and y coordinates")
	}

	button := strings.ToLower(strings.TrimSpace(req.Button))
	if button == "" {
		button = "left"
	}
	if button != "left" && button != "right" && button != "middle" {
		return BrowserCDPResult{}, nil, fmt.Errorf("invalid button %q; expected 'left', 'right', or 'middle'", req.Button)
	}
	clickCount := req.ClickCount
	if clickCount <= 0 {
		clickCount = 1
	}

	if _, err := ts.call(ctx, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved", "x": x, "y": y,
	}); err != nil {
		return BrowserCDPResult{}, nil, err
	}
	for i := 1; i <= clickCount; i++ {
		if _, err := ts.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mousePressed", "x": x, "y": y, "button": button, "clickCount": i,
		}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		if _, err := ts.call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseReleased", "x": x, "y": y, "button": button, "clickCount": i,
		}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
	}

	return BrowserCDPResult{
		Action:    "click",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     map[string]any{"x": x, "y": y, "button": button, "click_count": clickCount, "selector": req.Selector},
	}, nil, nil
}

func (b *nativeCDPBackend) handleCDPFill(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	sel := strings.TrimSpace(req.Selector)
	if sel == "" {
		return BrowserCDPResult{}, nil, errors.New("selector is required for browser_cdp action='fill'")
	}
	clearExisting := true
	if req.Clear != nil {
		clearExisting = *req.Clear
	}
	selJSON, _ := json.Marshal(sel)
	focusJS := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return {error: "no element matched selector"};
		el.scrollIntoView({block: "center", inline: "center"});
		el.focus();
		const isInput = el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement;
		const isCE = !!el.isContentEditable;
		if (%t) {
			if (isInput) {
				const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
				const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
				if (setter) setter.call(el, ""); else el.value = "";
				el.dispatchEvent(new Event("input", {bubbles: true}));
			} else if (isCE) {
				el.textContent = "";
				el.dispatchEvent(new Event("input", {bubbles: true}));
			}
		}
		return {ok: true, tag: el.tagName.toLowerCase(), is_input: isInput, is_contenteditable: isCE};
	})()`, string(selJSON), clearExisting)
	_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, focusJS, 2048)
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}
	m, _ := val.(map[string]any)
	if errMsg, ok := m["error"].(string); ok && errMsg != "" {
		return BrowserCDPResult{}, nil, fmt.Errorf("fill selector %q: %s", sel, errMsg)
	}

	if req.Text != "" {
		if _, err := ts.call(ctx, "Input.insertText", map[string]any{"text": req.Text}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		// In headless or background tabs without active OS focus, Blink may ignore
		// Input.insertText; verify the field received the text and fall back to the
		// framework-compatible native value setter + InputEvent if needed.
		textJSON, _ := json.Marshal(req.Text)
		verifyFillJS := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return false;
			const want = %s;
			const isInput = el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement;
			if (isInput) {
				if (el.value === "" || (want !== "" && el.value.indexOf(want) === -1)) {
					const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
					const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
					const nextVal = %t ? want : (el.value + want);
					if (setter) setter.call(el, nextVal); else el.value = nextVal;
					el.dispatchEvent(new InputEvent("input", {bubbles: true, data: want, inputType: "insertText"}));
				}
				el.dispatchEvent(new Event("change", {bubbles: true}));
				return true;
			}
			if (el.isContentEditable) {
				if (want !== "" && (el.textContent || "").indexOf(want) === -1) {
					el.textContent = %t ? want : ((el.textContent || "") + want);
					el.dispatchEvent(new InputEvent("input", {bubbles: true, data: want, inputType: "insertText"}));
				}
				el.dispatchEvent(new Event("change", {bubbles: true}));
				return true;
			}
			return true;
		})()`, string(selJSON), string(textJSON), clearExisting, clearExisting)
		_, _, _, _, _, _ = b.evalInCDPSession(ctx, ts, verifyFillJS, 256)
	} else {
		// Dispatch change event for frameworks listening on change after clear.
		changeJS := fmt.Sprintf(`(() => { const el = document.querySelector(%s); if (el) el.dispatchEvent(new Event("change", {bubbles: true})); return true; })()`, string(selJSON))
		_, _, _, _, _, _ = b.evalInCDPSession(ctx, ts, changeJS, 256)
	}

	if req.PressEnter {
		if err := b.dispatchKey(ctx, ts, "enter", nil); err != nil {
			return BrowserCDPResult{}, nil, err
		}
	}
	return BrowserCDPResult{
		Action:    "fill",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     map[string]any{"selector": sel, "length": len([]rune(req.Text)), "cleared": clearExisting, "pressed_enter": req.PressEnter},
	}, nil, nil
}

func (b *nativeCDPBackend) handleCDPType(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	if sel := strings.TrimSpace(req.Selector); sel != "" {
		selJSON, _ := json.Marshal(sel)
		focusJS := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return {error: "no element matched selector"};
			el.scrollIntoView({block: "center", inline: "center"});
			el.focus();
			return {ok: true};
		})()`, string(selJSON))
		_, val, _, _, _, err := b.evalInCDPSession(ctx, ts, focusJS, 1024)
		if err != nil {
			return BrowserCDPResult{}, nil, err
		}
		if m, ok := val.(map[string]any); ok {
			if errMsg, ok := m["error"].(string); ok && errMsg != "" {
				return BrowserCDPResult{}, nil, fmt.Errorf("type selector %q: %s", sel, errMsg)
			}
		}
	}
	if req.Text != "" {
		if _, err := ts.call(ctx, "Input.insertText", map[string]any{"text": req.Text}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
	}
	if req.PressEnter {
		if err := b.dispatchKey(ctx, ts, "enter", nil); err != nil {
			return BrowserCDPResult{}, nil, err
		}
	}
	return BrowserCDPResult{
		Action:    "type",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     map[string]any{"length": len([]rune(req.Text)), "pressed_enter": req.PressEnter},
	}, nil, nil
}

func (b *nativeCDPBackend) handleCDPPressKey(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	key := strings.TrimSpace(req.Key)
	if key == "" {
		return BrowserCDPResult{}, nil, errors.New("key is required for browser_cdp action='press_key'")
	}
	if err := b.dispatchKey(ctx, ts, key, req.Modifiers); err != nil {
		return BrowserCDPResult{}, nil, err
	}
	return BrowserCDPResult{
		Action:    "press_key",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     map[string]any{"key": key, "modifiers": req.Modifiers},
	}, nil, nil
}

func (b *nativeCDPBackend) dispatchKey(ctx context.Context, ts *cdpTargetSession, rawKey string, modifiers []string) error {
	modBits := 0
	for _, m := range modifiers {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "alt", "option":
			modBits |= 1
		case "ctrl", "control":
			modBits |= 2
		case "meta", "cmd", "command", "super":
			modBits |= 4
		case "shift":
			modBits |= 8
		}
	}

	type keySpec struct {
		key  string
		code string
		vk   int
		text string
	}
	known := map[string]keySpec{
		"enter":      {"Enter", "Enter", 13, "\r"},
		"return":     {"Enter", "Enter", 13, "\r"},
		"escape":     {"Escape", "Escape", 27, ""},
		"esc":        {"Escape", "Escape", 27, ""},
		"tab":        {"Tab", "Tab", 9, ""},
		"backspace":  {"Backspace", "Backspace", 8, ""},
		"delete":     {"Delete", "Delete", 46, ""},
		"space":      {" ", "Space", 32, " "},
		"up":         {"ArrowUp", "ArrowUp", 38, ""},
		"arrowup":    {"ArrowUp", "ArrowUp", 38, ""},
		"down":       {"ArrowDown", "ArrowDown", 40, ""},
		"arrowdown":  {"ArrowDown", "ArrowDown", 40, ""},
		"left":       {"ArrowLeft", "ArrowLeft", 37, ""},
		"arrowleft":  {"ArrowLeft", "ArrowLeft", 37, ""},
		"right":      {"ArrowRight", "ArrowRight", 39, ""},
		"arrowright": {"ArrowRight", "ArrowRight", 39, ""},
		"home":       {"Home", "Home", 36, ""},
		"end":        {"End", "End", 35, ""},
		"pageup":     {"PageUp", "PageUp", 33, ""},
		"pagedown":   {"PageDown", "PageDown", 34, ""},
	}

	spec, ok := known[strings.ToLower(strings.TrimSpace(rawKey))]
	if !ok {
		runes := []rune(rawKey)
		if len(runes) == 1 {
			ch := string(runes[0])
			spec = keySpec{key: ch, text: ch, vk: int(strings.ToUpper(ch)[0])}
		} else {
			spec = keySpec{key: rawKey, code: rawKey}
		}
	}

	downParams := map[string]any{
		"type":                  "rawKeyDown",
		"key":                   spec.key,
		"modifiers":             modBits,
		"windowsVirtualKeyCode": spec.vk,
	}
	if spec.code != "" {
		downParams["code"] = spec.code
	}
	if spec.text != "" && modBits&(2|4) == 0 {
		downParams["text"] = spec.text
		downParams["unmodifiedText"] = spec.text
	}
	if _, err := ts.call(ctx, "Input.dispatchKeyEvent", downParams); err != nil {
		return err
	}
	upParams := map[string]any{
		"type":                  "keyUp",
		"key":                   spec.key,
		"modifiers":             modBits,
		"windowsVirtualKeyCode": spec.vk,
	}
	if spec.code != "" {
		upParams["code"] = spec.code
	}
	_, err := ts.call(ctx, "Input.dispatchKeyEvent", upParams)
	return err
}

func (b *nativeCDPBackend) handleCDPWaitFor(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	sel := strings.TrimSpace(req.Selector)
	wantText := strings.TrimSpace(req.Text)
	if sel == "" && wantText == "" {
		return BrowserCDPResult{}, nil, errors.New("wait_for requires selector or text")
	}
	state := strings.ToLower(strings.TrimSpace(req.State))
	if state == "" {
		state = "visible"
	}
	switch state {
	case "attached", "visible", "hidden", "detached":
	default:
		return BrowserCDPResult{}, nil, fmt.Errorf("invalid wait_for state %q; expected 'visible', 'attached', 'hidden', or 'detached'", req.State)
	}

	timeout := time.Duration(clampCDPInt(req.TimeoutMS, 100, maxCDPWaitTimeout, defaultCDPWaitTimeout)) * time.Millisecond
	start := time.Now()
	deadline := start.Add(timeout)
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	selJSON, _ := json.Marshal(sel)
	textJSON, _ := json.Marshal(strings.ToLower(wantText))
	stateJSON, _ := json.Marshal(state)
	checkJS := fmt.Sprintf(`(() => {
		const sel = %s;
		const wantText = %s;
		const state = %s;
		if (sel) {
			const el = document.querySelector(sel);
			if (state === "detached") return !el;
			if (!el) return state === "hidden";
			if (state === "attached") return true;
			const cs = window.getComputedStyle(el);
			const r = el.getBoundingClientRect();
			const vis = cs.display !== "none" && cs.visibility !== "hidden" && Number(cs.opacity) !== 0 && r.width >= 1 && r.height >= 1;
			return state === "visible" ? vis : !vis;
		}
		const bodyText = ((document.body && document.body.innerText) || "").toLowerCase();
		const present = bodyText.indexOf(wantText) !== -1;
		return (state === "hidden" || state === "detached") ? !present : present;
	})()`, string(selJSON), string(textJSON), string(stateJSON))

	for {
		_, val, _, _, _, err := b.evalInCDPSession(waitCtx, ts, checkJS, 256)
		if err == nil {
			if matched, ok := val.(bool); ok && matched {
				return BrowserCDPResult{
					Action:    "wait_for",
					Connected: true,
					Browser:   browserName,
					TargetID:  target.canonicalID(),
					Title:     target.Title,
					URL:       target.URL,
					Value:     map[string]any{"matched": true, "state": state, "waited_ms": time.Since(start).Milliseconds()},
				}, nil, nil
			}
		}
		if time.Now().After(deadline) {
			return BrowserCDPResult{}, nil, fmt.Errorf("timed out after %dms waiting for selector=%q text=%q state=%q", timeout.Milliseconds(), sel, wantText, state)
		}
		select {
		case <-ctx.Done():
			return BrowserCDPResult{}, nil, ctx.Err()
		case <-waitCtx.Done():
			return BrowserCDPResult{}, nil, fmt.Errorf("timed out after %dms waiting for selector=%q text=%q state=%q", timeout.Milliseconds(), sel, wantText, state)
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func (b *nativeCDPBackend) handleCDPSetFiles(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	sel := strings.TrimSpace(req.Selector)
	if sel == "" {
		return BrowserCDPResult{}, nil, errors.New("selector is required for browser_cdp action='set_files'")
	}
	if len(req.Files) == 0 {
		return BrowserCDPResult{}, nil, errors.New("files must contain at least one local file path")
	}
	cleanFiles := make([]string, 0, len(req.Files))
	for _, raw := range req.Files {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
			return BrowserCDPResult{}, nil, fmt.Errorf("invalid file path %q", raw)
		}
		for _, seg := range strings.Split(strings.ReplaceAll(trimmed, "\\", "/"), "/") {
			if seg == ".." {
				return BrowserCDPResult{}, nil, fmt.Errorf("invalid file path %q: '..' traversal is not allowed", raw)
			}
		}
		if !filepath.IsAbs(trimmed) {
			return BrowserCDPResult{}, nil, fmt.Errorf("invalid file path %q: must be an absolute path", raw)
		}
		st, err := os.Stat(trimmed)
		if err != nil {
			return BrowserCDPResult{}, nil, fmt.Errorf("file %q not accessible: %w", trimmed, err)
		}
		if st.IsDir() {
			return BrowserCDPResult{}, nil, fmt.Errorf("file %q is a directory, expected a regular file", trimmed)
		}
		cleanFiles = append(cleanFiles, filepath.Clean(trimmed))
	}

	_, _ = ts.call(ctx, "DOM.enable", nil)
	docRaw, err := ts.call(ctx, "DOM.getDocument", map[string]any{"depth": 1})
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}
	var doc struct {
		Root struct {
			NodeID int `json:"nodeId"`
		} `json:"root"`
	}
	if err := json.Unmarshal(docRaw, &doc); err != nil || doc.Root.NodeID == 0 {
		return BrowserCDPResult{}, nil, errors.New("DOM.getDocument returned empty root nodeId")
	}
	qRaw, err := ts.call(ctx, "DOM.querySelector", map[string]any{
		"nodeId":   doc.Root.NodeID,
		"selector": sel,
	})
	if err != nil {
		return BrowserCDPResult{}, nil, err
	}
	var qResp struct {
		NodeID int `json:"nodeId"`
	}
	if err := json.Unmarshal(qRaw, &qResp); err != nil || qResp.NodeID == 0 {
		return BrowserCDPResult{}, nil, fmt.Errorf("DOM.querySelector(%q) matched no element", sel)
	}
	if _, err := ts.call(ctx, "DOM.setFileInputFiles", map[string]any{
		"nodeId": qResp.NodeID,
		"files":  cleanFiles,
	}); err != nil {
		return BrowserCDPResult{}, nil, err
	}
	return BrowserCDPResult{
		Action:    "set_files",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     map[string]any{"selector": sel, "files": cleanFiles},
	}, nil, nil
}

func (b *nativeCDPBackend) handleCDPEmulate(ctx context.Context, ts *cdpTargetSession, browserName string, target cdpTargetInfo, req BrowserCDPRequest) (BrowserCDPResult, []imageContent, error) {
	if req.Reset {
		if _, err := ts.call(ctx, "Emulation.clearDeviceMetricsOverride", nil); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		return BrowserCDPResult{
			Action:    "emulate",
			Connected: true,
			Browser:   browserName,
			TargetID:  target.canonicalID(),
			Title:     target.Title,
			URL:       target.URL,
			Value:     map[string]any{"reset": true},
		}, nil, nil
	}
	applied := map[string]any{}
	if req.Width > 0 && req.Height > 0 {
		scale := req.DeviceScaleFactor
		if scale <= 0 {
			scale = 1
		}
		if _, err := ts.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             req.Width,
			"height":            req.Height,
			"deviceScaleFactor": scale,
			"mobile":            req.Mobile,
		}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		applied["width"] = req.Width
		applied["height"] = req.Height
		applied["device_scale_factor"] = scale
		applied["mobile"] = req.Mobile
	}
	if ua := strings.TrimSpace(req.UserAgent); ua != "" {
		if _, err := ts.call(ctx, "Emulation.setUserAgentOverride", map[string]any{"userAgent": ua}); err != nil {
			return BrowserCDPResult{}, nil, err
		}
		applied["user_agent"] = ua
	}
	if len(applied) == 0 {
		return BrowserCDPResult{}, nil, errors.New("emulate requires width+height, user_agent, or reset=true")
	}
	return BrowserCDPResult{
		Action:    "emulate",
		Connected: true,
		Browser:   browserName,
		TargetID:  target.canonicalID(),
		Title:     target.Title,
		URL:       target.URL,
		Value:     applied,
	}, nil, nil
}

// cdpExtractPageBodyJS extracts sanitized text, markdown, or HTML + optional links inside a CDP page.
const cdpExtractPageBodyJS = `
const opts = __opts || {};
const format = String(opts.format || "text").toLowerCase();
const selector = String(opts.selector || "").trim();
const includeLinks = !!opts.include_links;
const maxExtract = Number(opts.max_extract_chars) > 0 ? Number(opts.max_extract_chars) : 1000000;

function isSensitiveInput(el) {
  if (!el || el.nodeType !== 1) return false;
  const tag = (el.tagName || "").toLowerCase();
  if (tag !== "input" && tag !== "textarea") return false;
  const t = String(el.getAttribute("type") || "").toLowerCase();
  if (t === "password") return true;
  const ac = String(el.getAttribute("autocomplete") || "").toLowerCase();
  if (ac.indexOf("password") !== -1 || ac.indexOf("one-time-code") !== -1) return true;
  return false;
}

function cleanText(s) {
  return String(s || "").replace(/\u00a0/g, " ").replace(/[ \t]+\n/g, "\n").replace(/\n{3,}/g, "\n\n").trim();
}

let roots = [];
let matchedCount;
if (selector) {
  try {
    roots = Array.prototype.slice.call(document.querySelectorAll(selector));
    matchedCount = roots.length;
  } catch (e) {
    return {selector_error: String(e && e.message || e)};
  }
} else {
  roots = [document.body || document.documentElement];
}

function toMarkdown(node) {
  if (!node) return "";
  if (node.nodeType === 3) return String(node.nodeValue || "").replace(/\s+/g, " ");
  if (node.nodeType !== 1) return "";
  const tag = (node.tagName || "").toLowerCase();
  if (tag === "script" || tag === "style" || tag === "noscript" || tag === "svg" || tag === "template") return "";
  if (node.hidden || node.getAttribute("aria-hidden") === "true") return "";
  if (isSensitiveInput(node)) return "[REDACTED]";
  let inner = "";
  for (let i = 0; i < node.childNodes.length; i++) inner += toMarkdown(node.childNodes[i]);
  inner = inner.replace(/[ \t]+/g, " ").trim();
  if (/^h[1-6]$/.test(tag)) return "\n\n" + "#".repeat(Number(tag[1])) + " " + inner + "\n\n";
  if (tag === "a") {
    const href = node.href || node.getAttribute("href") || "";
    return href && inner ? "[" + inner + "](" + href + ")" : inner;
  }
  if (tag === "li") return "\n- " + inner;
  if (tag === "p" || tag === "div" || tag === "section" || tag === "article" || tag === "tr") return inner ? "\n" + inner + "\n" : "";
  if (tag === "br") return "\n";
  return inner;
}

function toSanitizedHTML(root) {
  const clone = root.cloneNode(true);
  if (clone.querySelectorAll) {
    const bad = clone.querySelectorAll("script,style,noscript");
    for (let i = 0; i < bad.length; i++) bad[i].remove();
    const inputs = clone.querySelectorAll("input,textarea");
    for (let i = 0; i < inputs.length; i++) {
      if (isSensitiveInput(inputs[i])) {
        inputs[i].setAttribute("value", "[REDACTED]");
        if ("value" in inputs[i]) inputs[i].value = "[REDACTED]";
      }
    }
  }
  return clone.outerHTML || "";
}

let parts = [];
for (let i = 0; i < roots.length; i++) {
  const r = roots[i];
  if (!r) continue;
  if (format === "html") {
    parts.push(toSanitizedHTML(r));
  } else if (format === "markdown") {
    parts.push(cleanText(toMarkdown(r)));
  } else {
    parts.push(cleanText(r.innerText || r.textContent || ""));
  }
}

let content = parts.filter(Boolean).join("\n\n");
let sourceTruncated = false;
if (content.length > maxExtract) {
  content = content.slice(0, maxExtract);
  sourceTruncated = true;
}

let links;
if (includeLinks) {
  links = [];
  const seen = Object.create(null);
  for (let i = 0; i < roots.length && links.length < 100; i++) {
    const anchors = roots[i] && roots[i].querySelectorAll ? roots[i].querySelectorAll("a[href]") : [];
    for (let j = 0; j < anchors.length && links.length < 100; j++) {
      const a = anchors[j];
      const href = String(a.href || a.getAttribute("href") || "").trim();
      if (!href || seen[href]) continue;
      seen[href] = true;
      links.push({text: cleanText(a.innerText || a.textContent || a.getAttribute("aria-label") || "").slice(0, 180), href: href});
    }
  }
}

return {
  title: String(document.title || ""),
  url: String(location.href || ""),
  content: content,
  source_truncated: sourceTruncated,
  matched_count: matchedCount,
  links: links
};
`

// Ensure strconv is referenced if needed in future helpers.
var _ = strconv.Itoa
