// Package mcpserver exposes gbx's local workspace, file editing, search, Git,
// worktree, and bounded command execution tools over the Model Context Protocol
// (stdio JSON-RPC 2.0) without requiring any LLM provider configuration.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxRPCMessageBytes     = 16 << 20 // 16 MiB bound per JSON-RPC frame
	defaultProtocolVer     = "2025-06-18"
	initialRootsWaitLimit  = 3 * time.Second
	defaultLogQueueSize    = 256
	defaultLogDrainLimit   = 500 * time.Millisecond
	serveShutdownWaitLimit = 3 * time.Second
)

var supportedProtocolVersions = map[string]bool{
	"2025-11-25": true,
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
}

// Config configures a provider-free MCP coding server.
type Config struct {
	Workspaces           []string
	WorkspaceRoots       []string
	LockWorkspaces       bool
	DisableExec          bool
	BatchOnly            bool
	BatchOnlySet         bool
	NoFileTools          bool
	NoFileToolsSet       bool
	EnableComputerUse    bool
	EnableComputerUseSet bool
	ComputerUseOnly      bool
	ComputerUseOnlySet   bool
	ComputerUseDisabled  bool
	BackgroundOnly       bool
	BackgroundOnlySet    bool
	AllowedApps          []string
	AllowedAppsSet       bool
	ServeURL             string
	ServeToken           string
	ServeSocket          string
	CUABackend           CUABackend
	BrowserPageBackend   BrowserPageBackend
	BrowserCDPBackend    BrowserCDPBackend
	MobileBackend        MobileBackend
	WorktreeDir          string
	ConfigPath           string
	Version              string
	LogOut               io.Writer
	Quiet                bool
	LogFile              string
	// WatchInterval and ProgressInterval override the mcp.json poll and
	// long-command progress cadences (tests).
	WatchInterval    time.Duration
	ProgressInterval time.Duration
}

// Server serves MCP over an input/output stream pair (typically stdio).
type Server struct {
	cfg        Config
	workspaces *workspaceManager

	writeMu          sync.Mutex
	out              io.Writer
	logger           *asyncLogger
	useContentLength atomic.Bool

	protoVersion      atomic.Value // negotiated protocol version string
	initialized       atomic.Bool
	batchOnly         atomic.Bool
	batchOnlyPinned   bool // set explicitly by the caller (--batch-only / --batch-only=false)
	noFileTools       atomic.Bool
	noFileToolsPinned bool // set explicitly by the caller (--no-file-tools / --no-file-tools=false)

	nextReqID atomic.Int64
	pendingMu sync.Mutex
	pending   map[int64]chan rpcMessage

	inFlightMu sync.Mutex
	inFlight   map[string]context.CancelFunc

	rootsMu             sync.Mutex
	clientSupportsRoots bool
	initialRootsDone    chan struct{}
	initialRootsOnce    sync.Once

	tools         []ToolDef
	toolMap       map[string]toolHandler
	richToolMap   map[string]richToolHandler
	readOnlyTools map[string]bool

	cua            CUABackend
	browserPage    BrowserPageBackend
	browserCDP     BrowserCDPBackend
	mobile         MobileBackend
	allowedApps    []string
	backgroundOnly bool
	serveBridge    *serveBridge

	refGuard cuaRefGuard
	winCache cuaWindowCache
}

type toolHandler func(ctx context.Context, raw json.RawMessage) (string, error)

type imageContent struct {
	Data     string
	MimeType string
}

type toolOutput struct {
	Text   string
	Images []imageContent
}

type richToolHandler func(ctx context.Context, raw json.RawMessage) (toolOutput, error)

// ToolDef describes one MCP tool with a Gemini-compatible JSON Schema and MCP safety annotations.
type ToolDef struct {
	Name         string           `json:"name"`
	Description  string           `json:"description"`
	InputSchema  ToolInputSchema  `json:"inputSchema"`
	OutputSchema *JSONSchema      `json:"outputSchema,omitempty"`
	Annotations  *ToolAnnotations `json:"annotations,omitempty"`
}

// ToolAnnotations conveys standard MCP safety hints. Booleans omit omitempty so
// false values ("destructiveHint": false, "openWorldHint": false) are explicitly
// serialized rather than falling back to MCP's spec default of true.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

func readOnlyAnnotations(title string) *ToolAnnotations {
	return &ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   false,
	}
}

func mutatingAnnotations(title string, destructive, idempotent bool) *ToolAnnotations {
	return &ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: destructive,
		IdempotentHint:  idempotent,
		OpenWorldHint:   false,
	}
}

// ToolInputSchema is the top-level object schema for an MCP tool. Properties
// intentionally omits omitempty so zero-argument tools emit "properties": {}.
type ToolInputSchema struct {
	Type       string                `json:"type"`
	Properties map[string]JSONSchema `json:"properties"`
	Required   []string              `json:"required,omitempty"`
}

// JSONSchema represents a nested property schema in JSON Schema draft-07 subset.
// An empty Type means "any value".
type JSONSchema struct {
	Type        string                `json:"type,omitempty"`
	Description string                `json:"description,omitempty"`
	Properties  map[string]JSONSchema `json:"properties,omitempty"`
	Required    []string              `json:"required,omitempty"`
	Items       *JSONSchema           `json:"items,omitempty"`
	Enum        []string              `json:"enum,omitempty"`
}

func objectSchema(props map[string]JSONSchema, required ...string) ToolInputSchema {
	if props == nil {
		props = map[string]JSONSchema{}
	}
	return ToolInputSchema{
		Type:       "object",
		Properties: props,
		Required:   required,
	}
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Meta      struct {
		ProgressToken json.RawMessage `json:"progressToken,omitempty"`
	} `json:"_meta"`
}

type callToolResult struct {
	Content           []contentBlock  `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// New constructs a configured MCP coding server.
func New(cfg Config) (*Server, error) {
	batchPinned := cfg.BatchOnly || cfg.BatchOnlySet
	noFilePinned := cfg.NoFileTools || cfg.NoFileToolsSet
	if !cfg.LockWorkspaces {
		if persisted, err := LoadPersistedConfig(cfg.ConfigPath); err == nil {
			if !cfg.BatchOnlySet && !cfg.BatchOnly && persisted.BatchOnly {
				cfg.BatchOnly = true
			}
			if !cfg.NoFileToolsSet && !cfg.NoFileTools && persisted.NoFileTools {
				cfg.NoFileTools = true
			}
			if !cfg.EnableComputerUseSet && !cfg.EnableComputerUse && persisted.ComputerUse {
				cfg.EnableComputerUse = true
			}
			if !cfg.ComputerUseOnlySet && !cfg.ComputerUseOnly && !(cfg.EnableComputerUseSet && !cfg.EnableComputerUse) && persisted.ComputerUseOnly {
				cfg.ComputerUseOnly = true
			}
			if !cfg.BackgroundOnlySet && !cfg.BackgroundOnly && persisted.BackgroundOnly {
				cfg.BackgroundOnly = true
			}
			if !cfg.AllowedAppsSet && len(cfg.AllowedApps) == 0 && len(persisted.AllowedApps) > 0 {
				cfg.AllowedApps = append([]string(nil), persisted.AllowedApps...)
			}
		}
	}
	if cfg.ComputerUseOnly {
		cfg.EnableComputerUse = true
	}
	if cfg.ComputerUseDisabled {
		cfg.EnableComputerUse = false
	}
	wm, err := newWorkspaceManager(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	logger, err := newAsyncLogger(cfg)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:               cfg,
		workspaces:        wm,
		logger:            logger,
		batchOnlyPinned:   batchPinned,
		noFileToolsPinned: noFilePinned,
		pending:           make(map[int64]chan rpcMessage),
		inFlight:          make(map[string]context.CancelFunc),
		initialRootsDone:  make(chan struct{}),
		toolMap:           make(map[string]toolHandler),
		richToolMap:       make(map[string]richToolHandler),
		allowedApps:       cleanAllowedApps(cfg.AllowedApps),
		backgroundOnly:    cfg.BackgroundOnly,
	}
	if cfg.EnableComputerUse {
		baseCUA := cfg.CUABackend
		if baseCUA == nil {
			baseCUA = newDefaultCUABackend()
		}
		s.cua = newPolicyCUABackend(baseCUA, s.allowedApps, s.backgroundOnly)
		if cfg.BrowserPageBackend != nil {
			s.browserPage = cfg.BrowserPageBackend
		} else {
			s.browserPage = newDefaultBrowserPageBackend()
		}
		if cfg.BrowserCDPBackend != nil {
			s.browserCDP = cfg.BrowserCDPBackend
		} else {
			s.browserCDP = newDefaultBrowserCDPBackend(s.isAppAllowed, s.backgroundOnly)
		}
		if cfg.MobileBackend != nil {
			s.mobile = cfg.MobileBackend
		} else {
			mob := newDefaultMobileBackend(s.cua, s.isAppAllowed)
			mob.backgroundOnly = s.backgroundOnly
			s.mobile = mob
		}
	}
	if strings.TrimSpace(cfg.ServeURL) != "" || strings.TrimSpace(cfg.ServeSocket) != "" {
		bridge, err := newServeBridge(cfg)
		if err != nil {
			s.closeLogger()
			return nil, err
		}
		s.serveBridge = bridge
	}
	s.batchOnly.Store(cfg.BatchOnly)
	s.noFileTools.Store(cfg.NoFileTools)
	s.registerTools()
	return s, nil
}

func isFileWriteTool(name string) bool {
	return name == "edit_file" || name == "write_file"
}

type asyncLogger struct {
	out        io.Writer
	closer     io.Closer
	queueSize  int
	drainLimit time.Duration

	mu      sync.Mutex
	ch      chan string
	done    chan struct{}
	started bool
	closed  bool

	dropped         atomic.Uint64
	droppedReported atomic.Uint64
}

func expandUserLogPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if trimmed == "~" {
				return home
			}
			return filepath.Join(home, trimmed[2:])
		}
	}
	return filepath.Clean(trimmed)
}

func newAsyncLogger(cfg Config) (*asyncLogger, error) {
	if cfg.Quiet {
		return nil, nil
	}
	if logPath := expandUserLogPath(cfg.LogFile); logPath != "" {
		dir := filepath.Dir(logPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create MCP log directory: %w", err)
			}
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open MCP log file %q: %w", logPath, err)
		}
		return &asyncLogger{out: f, closer: f}, nil
	}
	if cfg.LogOut == nil {
		return nil, nil
	}
	return &asyncLogger{out: cfg.LogOut}, nil
}

func (l *asyncLogger) effectiveQueueSize() int {
	if l.queueSize > 0 {
		return l.queueSize
	}
	return defaultLogQueueSize
}

func (l *asyncLogger) effectiveDrainLimit() time.Duration {
	if l.drainLimit > 0 {
		return l.drainLimit
	}
	return defaultLogDrainLimit
}

func (l *asyncLogger) takeUnreportedDrops() uint64 {
	total := l.dropped.Load()
	for {
		prev := l.droppedReported.Load()
		if total <= prev {
			return 0
		}
		if l.droppedReported.CompareAndSwap(prev, total) {
			return total - prev
		}
		total = l.dropped.Load()
	}
}

func (l *asyncLogger) log(line string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if !l.started {
		l.ch = make(chan string, l.effectiveQueueSize())
		l.done = make(chan struct{})
		l.started = true
		go l.run(l.ch, l.done)
	}
	select {
	case l.ch <- line:
		l.mu.Unlock()
	default:
		l.mu.Unlock()
		l.dropped.Add(1)
	}
}

func (l *asyncLogger) run(ch <-chan string, done chan struct{}) {
	defer close(done)
	for line := range ch {
		if dropped := l.takeUnreportedDrops(); dropped > 0 {
			notice := fmt.Sprintf("[%s] [gbx-mcp] warning: dropped %d log messages (log output backpressure)\n",
				time.Now().Format("15:04:05.000"), dropped)
			_, _ = io.WriteString(l.out, notice)
		}
		_, _ = io.WriteString(l.out, line)
	}
	if dropped := l.takeUnreportedDrops(); dropped > 0 {
		notice := fmt.Sprintf("[%s] [gbx-mcp] warning: dropped %d log messages (log output backpressure)\n",
			time.Now().Format("15:04:05.000"), dropped)
		_, _ = io.WriteString(l.out, notice)
	}
	if l.closer != nil {
		_ = l.closer.Close()
	}
}

func (l *asyncLogger) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	started := l.started
	ch := l.ch
	done := l.done
	if started {
		close(ch)
	}
	l.mu.Unlock()

	if !started {
		if l.closer != nil {
			_ = l.closer.Close()
		}
		return
	}

	timer := time.NewTimer(l.effectiveDrainLimit())
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (s *Server) logf(format string, args ...any) {
	if s == nil || s.logger == nil {
		return
	}
	ts := time.Now().Format("15:04:05.000")
	line := fmt.Sprintf("[%s] [gbx-mcp] "+format+"\n", append([]any{ts}, args...)...)
	s.logger.log(line)
}

// DroppedLogs returns the cumulative count of diagnostic log messages dropped
// because the async log buffer was full (for example, a blocked stderr pipe).
func (s *Server) DroppedLogs() uint64 {
	if s == nil || s.logger == nil {
		return 0
	}
	return s.logger.dropped.Load()
}

func (s *Server) closeLogger() {
	if s != nil && s.logger != nil {
		s.logger.close()
	}
}

func waitGroupBounded(wg *sync.WaitGroup, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	if limit <= 0 {
		<-done
		return true
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// Serve runs the stdio JSON-RPC loop until in reaches EOF or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	s.logf("ready (version=%s workspaces=%d batch_only=%v no_file_tools=%v computer_use=%v computer_use_only=%v background_only=%v lock=%v no_exec=%v)",
		s.cfg.Version, len(s.workspaces.List()), s.batchOnly.Load(), s.noFileTools.Load(), s.cfg.EnableComputerUse, s.cfg.ComputerUseOnly, s.backgroundOnly, s.cfg.LockWorkspaces, s.cfg.DisableExec)
	ctx, cancel := context.WithCancel(ctx)

	// Defers run in LIFO order on exit:
	//   1. cancel() + cancelAllInFlight()              (interrupt all RPC contexts)
	//   2. stopWatch() + <-watchDone                   (stop mcp.json watcher)
	//   3. closeCUA / closeServeBridge                 (tear down helpers/bridges before wg.Wait so stuck calls cannot block cleanup)
	//   4. waitGroupBounded(&wg, serveShutdownWaitLimit) (wait for handlers to unwind without deadlocking)
	//   5. closeLogger()                               (bounded drain/close of async logger)
	defer s.closeLogger()

	var wg sync.WaitGroup
	defer waitGroupBounded(&wg, serveShutdownWaitLimit)

	defer func() {
		s.closeCUA()
		s.closeServeBridge()
	}()

	// Unblock reader if context cancels while blocked on pipe/stdio.
	msgCh := make(chan readResult, 16)
	go func() {
		br := bufio.NewReaderSize(in, 64<<10)
		for {
			payload, contentLenFramed, err := readRPCFrame(br)
			if contentLenFramed {
				s.useContentLength.Store(true)
			}
			select {
			case msgCh <- readResult{payload: payload, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	// Declared after backend cleanup so it runs before backends are closed.
	watchCtx, stopWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		s.watchToolList(watchCtx)
	}()
	defer func() {
		stopWatch()
		<-watchDone
	}()

	// Declared last so it runs FIRST on EOF or error: cancels every in-flight
	// tools/call context immediately so backends and handlers unwind cleanly.
	defer func() {
		cancel()
		s.cancelAllInFlight()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case res := <-msgCh:
			if len(res.payload) > 0 {
				s.dispatchFrame(ctx, &wg, res.payload)
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					// Give brief one-shot piped calls (e.g. `printf ... | gbx mcp-server`)
					// a short window to flush responses before cancelling long-running calls.
					allDone := make(chan struct{})
					go func() {
						wg.Wait()
						close(allDone)
					}()
					drain := time.NewTimer(2 * time.Second)
					select {
					case <-allDone:
						drain.Stop()
					case <-drain.C:
					case <-ctx.Done():
						drain.Stop()
					}
					return nil
				}
				return res.err
			}
		}
	}
}

type readResult struct {
	payload []byte
	err     error
}

// readRPCFrame reads either a newline-delimited JSON object (standard MCP stdio)
// or a Content-Length header-framed JSON object (legacy MCP hosts).
func readRPCFrame(br *bufio.Reader) ([]byte, bool, error) {
	for {
		b, err := br.Peek(1)
		if err != nil {
			return nil, false, err
		}
		if b[0] == '\r' || b[0] == '\n' || b[0] == ' ' || b[0] == '\t' {
			_, _ = br.ReadByte()
			continue
		}
		if b[0] == 'C' || b[0] == 'c' {
			payload, err := readContentLengthFrame(br)
			return payload, true, err
		}
		line, err := readLineBounded(br, maxRPCMessageBytes)
		if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
			return nil, false, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				return nil, false, io.EOF
			}
			continue
		}
		return trimmed, false, nil
	}
}

func readContentLengthFrame(br *bufio.Reader) ([]byte, error) {
	contentLen := -1
	for {
		line, err := readLineBounded(br, 8<<10)
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			break
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), "Content-Length") {
			n, parseErr := strconv.Atoi(strings.TrimSpace(val))
			if parseErr != nil || n < 0 || n > maxRPCMessageBytes {
				return nil, fmt.Errorf("invalid Content-Length %q", val)
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func readLineBounded(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		frag, isPrefix, err := br.ReadLine()
		out = append(out, frag...)
		if len(out) > limit {
			return nil, fmt.Errorf("JSON-RPC frame exceeds %d bytes", limit)
		}
		if err != nil {
			return out, err
		}
		if !isPrefix {
			return out, nil
		}
	}
}

func (s *Server) writeMessage(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.out == nil {
		return errors.New("output writer not initialized")
	}
	if s.useContentLength.Load() {
		header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))
		if _, err := io.WriteString(s.out, header); err != nil {
			return err
		}
		_, err = s.out.Write(data)
		return err
	}
	data = append(data, '\n')
	_, err = s.out.Write(data)
	return err
}

func (s *Server) sendResult(id json.RawMessage, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		s.sendError(id, -32603, err.Error())
		return
	}
	_ = s.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result:  raw,
	})
}

func (s *Server) sendError(id json.RawMessage, code int, message string) {
	_ = s.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Error: &rpcError{
			Code:    code,
			Message: message,
		},
	})
}

func normalizeIDKey(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var str string
	if json.Unmarshal(trimmed, &str) == nil {
		return "s:" + str
	}
	var num int64
	if json.Unmarshal(trimmed, &num) == nil {
		return "n:" + strconv.FormatInt(num, 10)
	}
	return string(trimmed)
}

func (s *Server) dispatchFrame(ctx context.Context, wg *sync.WaitGroup, payload []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		s.sendError(json.RawMessage("null"), -32700, "parse error: "+err.Error())
		return
	}

	// Response to a server-initiated request (such as roots/list).
	if msg.Method == "" && len(msg.ID) > 0 {
		var id int64
		if json.Unmarshal(msg.ID, &id) == nil {
			s.pendingMu.Lock()
			ch, ok := s.pending[id]
			if ok {
				delete(s.pending, id)
			}
			s.pendingMu.Unlock()
			if ok {
				ch <- msg
			}
		}
		return
	}

	// Notification (no ID).
	if len(msg.ID) == 0 || bytes.Equal(bytes.TrimSpace(msg.ID), []byte("null")) {
		s.handleNotification(ctx, wg, msg)
		return
	}

	// Client-initiated request. Handle handshake and metadata requests synchronously
	// in strict FIFO order so initialize always completes before notifications/initialized
	// or tools/list; run tools/call asynchronously so notifications/cancelled can interrupt it.
	idCopy := append(json.RawMessage(nil), msg.ID...)
	if msg.Method != "tools/call" {
		s.handleRequest(ctx, idCopy, msg.Method, msg.Params)
		return
	}

	idKey := normalizeIDKey(idCopy)
	reqCtx, reqCancel := context.WithCancel(ctx)
	if idKey != "" {
		s.inFlightMu.Lock()
		s.inFlight[idKey] = reqCancel
		s.inFlightMu.Unlock()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			reqCancel()
			if idKey != "" {
				s.inFlightMu.Lock()
				delete(s.inFlight, idKey)
				s.inFlightMu.Unlock()
			}
		}()
		s.handleRequest(reqCtx, idCopy, msg.Method, msg.Params)
	}()
}

func (s *Server) cancelAllInFlight() {
	s.inFlightMu.Lock()
	defer s.inFlightMu.Unlock()
	for k, cancel := range s.inFlight {
		cancel()
		delete(s.inFlight, k)
	}
}

func (s *Server) handleNotification(ctx context.Context, wg *sync.WaitGroup, msg rpcMessage) {
	switch msg.Method {
	case "notifications/initialized", "initialized":
		s.initialized.Store(true)
		s.rootsMu.Lock()
		supportsRoots := s.clientSupportsRoots
		s.rootsMu.Unlock()
		if supportsRoots && !s.workspaces.Locked() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.refreshRoots(ctx)
				s.markInitialRootsDone()
			}()
		} else {
			s.markInitialRootsDone()
		}
	case "notifications/roots/list_changed":
		if !s.workspaces.Locked() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.refreshRoots(ctx)
				s.markInitialRootsDone()
			}()
		}
	case "notifications/cancelled":
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(msg.Params, &params) == nil {
			if key := normalizeIDKey(params.RequestID); key != "" {
				s.inFlightMu.Lock()
				cancel, ok := s.inFlight[key]
				s.inFlightMu.Unlock()
				if ok {
					cancel()
				}
			}
		}
	}
}

func (s *Server) markInitialRootsDone() {
	s.initialRootsOnce.Do(func() {
		close(s.initialRootsDone)
	})
}

func (s *Server) ensureInitialRoots(ctx context.Context) {
	s.rootsMu.Lock()
	supports := s.clientSupportsRoots
	s.rootsMu.Unlock()
	if !supports || s.workspaces.Locked() {
		return
	}
	timer := time.NewTimer(initialRootsWaitLimit)
	defer timer.Stop()
	select {
	case <-s.initialRootsDone:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (s *Server) callClient(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextReqID.Add(1)
	ch := make(chan rpcMessage, 1)
	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()
	defer func() {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
	}()

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = b
	}
	rawID, _ := json.Marshal(id)
	if err := s.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		ID:      rawID,
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("client error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (s *Server) refreshRoots(ctx context.Context) {
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := s.callClient(callCtx, "roots/list", map[string]any{})
	if err != nil {
		return
	}
	var parsed struct {
		Roots []struct {
			URI  string `json:"uri"`
			Name string `json:"name,omitempty"`
		} `json:"roots"`
	}
	if json.Unmarshal(res, &parsed) != nil {
		return
	}
	uris := make([]string, 0, len(parsed.Roots))
	for _, r := range parsed.Roots {
		if strings.TrimSpace(r.URI) != "" {
			uris = append(uris, r.URI)
		}
	}
	s.workspaces.SetClientRoots(uris)
}

func (s *Server) handleRequest(ctx context.Context, id json.RawMessage, method string, params json.RawMessage) {
	resp, _ := s.processRequest(ctx, id, method, params, requestOptions{
		bidirectional: true,
		emitProgress:  true,
	})
	_ = s.writeMessage(resp)
}

type requestOptions struct {
	bidirectional   bool
	emitProgress    bool
	protocolVersion string
}

func rpcResultMessage(id json.RawMessage, result any) rpcMessage {
	raw, err := json.Marshal(result)
	if err != nil {
		return rpcErrorMessage(id, -32603, err.Error())
	}
	return rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result:  raw,
	}
}

func rpcErrorMessage(id json.RawMessage, code int, message string) rpcMessage {
	return rpcMessage{
		JSONRPC: "2.0",
		ID:      id,
		Error: &rpcError{
			Code:    code,
			Message: message,
		},
	}
}

func protocolSupportsStructuredOutput(protoVer string) bool {
	switch protoVer {
	case "2024-11-05", "2025-03-26":
		return false
	default:
		return true
	}
}

// processRequest executes one JSON-RPC 2.0 request against Server and returns
// the response envelope plus the negotiated protocol version when method is
// "initialize". Shared by stdio Serve and Streamable HTTP HTTPHandler.
func (s *Server) processRequest(ctx context.Context, id json.RawMessage, method string, params json.RawMessage, opts requestOptions) (rpcMessage, string) {
	structured := s.supportsStructuredOutput()
	if opts.protocolVersion != "" {
		structured = protocolSupportsStructuredOutput(opts.protocolVersion)
	}

	switch method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
			Capabilities    struct {
				Roots *json.RawMessage `json:"roots,omitempty"`
			} `json:"capabilities"`
		}
		_ = json.Unmarshal(params, &initParams)
		hasRoots := opts.bidirectional && initParams.Capabilities.Roots != nil && !bytes.Equal(bytes.TrimSpace(*initParams.Capabilities.Roots), []byte("null"))
		if opts.bidirectional {
			s.rootsMu.Lock()
			s.clientSupportsRoots = hasRoots
			s.rootsMu.Unlock()
		}
		if !hasRoots || s.workspaces.Locked() {
			s.markInitialRootsDone()
		}

		protoVer := defaultProtocolVer
		if supportedProtocolVersions[initParams.ProtocolVersion] {
			protoVer = initParams.ProtocolVersion
		}
		s.protoVersion.Store(protoVer)
		s.logf("initialize (protocol=%s client_roots=%v)", protoVer, hasRoots)
		instructions := "GBX local coding server. Use 'read_batch' to group several read-only inspection steps (workspace_list, list_dir, search_code, read_file, git_status, git_diff, git_log) into ONE call, and 'run_batch' to group edits/tests/commits (worktree_create, edit_file, write_file, run_command, git_commit) into ONE call. Pass each step's arguments as a JSON string in 'args_json'."
		if s.cfg.ComputerUseOnly {
			if s.cfg.ComputerUseDisabled {
				instructions = "GBX computer-use server is disabled for this session (GBX_NO_COMPUTER_USE)."
			} else {
				instructions = "GBX computer-use server (macOS / Windows desktop + macOS browser reader/eval + Android/iOS mobile). For macOS / Windows desktop: start with 'ui_list_windows' and 'ui_inspect' (generation-qualified handles s1:e1, s1:e2...) before 'ui_screenshot' + 'ui_act'. For open webpages: on macOS browsers (Chrome, Safari, Arc, Brave, Edge, etc.) use 'browser_read_page' to list windows/tabs (mapping AX window_id <-> browser_window_id <-> tab_id) or read full text/markdown/HTML in the background via AppleScript, use 'browser_eval' to run guarded in-page JavaScript pinned by tab_id/window_id/url_contains/expected_url_contains, and use 'ui_inspect(web_only=true)' (or role_root='dialog' for modals/portals, roles=['textarea','textfield','button'] for form controls, root_ref='s1:eN' for subtrees) and 'ui_screenshot(web_only=true)' when you need webpage Accessibility handles or viewport-only screenshots. 'ui_act' is background-first by default (never steals focus or moves the physical cursor; rejects stale or superseded handles explicitly; prefers AX/UIA press/set_value/menu/hit-test and window-targeted events; pass activate=true only if an app ignores background input, and previous focus is restored automatically). For Android/iOS devices & simulators: start with 'mobile_list_devices', then 'mobile_inspect' / 'mobile_screenshot' / 'mobile_act' (Android auto-accelerates with Google Android CLI layout/input selectors/CV detect_visual when installed, paired with <5ms stateful touch_down -> touch_move(dx/dy) -> touch_up, 100Hz touch_path, visual wait, and pure-Go detect_visual fallback on iOS/Android). Group multi-step reads with 'read_batch' and actions with 'run_batch'."
				if s.backgroundOnly {
					instructions += " Strict --background-only mode is active: foreground activation, physical cursor drag/move, and global clipboard paste are disabled to avoid interrupting the user."
				}
			}
		} else {
			if s.noFileTools.Load() {
				instructions = "GBX local coding server (file write tools disabled). Edit and create files with your host's native file tools. Use GBX 'read_batch' for multi-step read-only inspection (workspace_list, list_dir, search_code, read_file, git_status, git_diff, git_log) and 'run_batch' to group host toolchain commands, Git commits, and worktree operations (run_command, git_commit, worktree_create/merge/remove) into ONE call. Pass each step's arguments as a JSON string in 'args_json'."
			}
			if s.cfg.EnableComputerUse {
				instructions += " Desktop, browser & mobile computer use is enabled: use 'ui_list_windows'/'ui_inspect'/'ui_screenshot'/'ui_act' for macOS/Windows apps (background-first by default without stealing focus; prefer handles s1:e1, web_only=true for browser panes, and role_root='dialog' for modals/portals), 'browser_read_page'/'browser_eval' for background macOS AppleScript webpage reading, window_id/tab_id discovery, and guarded in-page JS evaluation, and 'mobile_list_devices'/'mobile_inspect'/'mobile_screenshot'/'mobile_act' for Android (adb + persistent low-latency touch agent, grid/marker overlays) and iOS (simctl/devicectl/WDA/Simulator)."
				if s.backgroundOnly {
					instructions += " Strict --background-only mode is active: foreground activation and physical mouse/clipboard actions are disabled."
				}
			}
		}
		return rpcResultMessage(id, map[string]any{
			"protocolVersion": protoVer,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": true},
			},
			"serverInfo": map[string]any{
				"name":    "gbx",
				"version": s.cfg.Version,
			},
			"instructions": instructions,
		}), protoVer

	case "ping":
		return rpcResultMessage(id, map[string]any{}), ""

	case "tools/list":
		batchOnly := s.batchOnly.Load()
		noFile := s.noFileTools.Load()
		advertised := make([]ToolDef, 0, len(s.tools))
		for _, t := range s.tools {
			if noFile && isFileWriteTool(t.Name) {
				continue
			}
			// batch_only hides individual mutating tools so edits go through one
			// run_batch approval; read-only tools stay visible and auto-approvable.
			readOnly := t.Annotations != nil && t.Annotations.ReadOnlyHint
			if batchOnly && t.Name != "run_batch" && !readOnly {
				continue
			}
			if noFile && t.Name == "run_batch" {
				t = s.runBatchDefWithoutFileWrites(t)
			}
			if !structured {
				t.OutputSchema = nil
			}
			advertised = append(advertised, t)
		}
		s.logf("tools/list (%d tools advertised)", len(advertised))
		return rpcResultMessage(id, map[string]any{
			"tools": advertised,
		}), ""

	case "tools/call":
		var call callToolParams
		if err := json.Unmarshal(params, &call); err != nil {
			return rpcErrorMessage(id, -32602, "invalid tools/call params: "+err.Error()), ""
		}
		if s.noFileTools.Load() && isFileWriteTool(call.Name) {
			s.logf("tools/call %s -> disabled by --no-file-tools", call.Name)
			return rpcErrorMessage(id, -32602, fmt.Sprintf("tool %q is disabled by --no-file-tools; use host native file tools instead", call.Name)), ""
		}
		args := call.Arguments
		if len(bytes.TrimSpace(args)) == 0 {
			args = json.RawMessage("{}")
		}
		if !s.hasTool(call.Name) {
			s.logf("tools/call %s -> unknown tool", call.Name)
			return rpcErrorMessage(id, -32602, fmt.Sprintf("unknown tool %q", call.Name)), ""
		}
		progressRequested := false
		if opts.emitProgress {
			if token := bytes.TrimSpace(call.Meta.ProgressToken); len(token) > 0 && !bytes.Equal(token, []byte("null")) {
				ctx = withProgress(ctx, &progressReporter{s: s, token: append(json.RawMessage(nil), token...)})
				progressRequested = true
			}
		}
		started := time.Now()
		s.logf("tools/call %s started (client_progress=%v)", call.Name, progressRequested)
		out, err := s.invokeTool(ctx, call.Name, args)
		elapsed := time.Since(started).Milliseconds()
		if err != nil {
			s.logf("tools/call %s failed (%dms): %s", call.Name, elapsed, err.Error())
			return rpcResultMessage(id, callToolResult{
				Content: []contentBlock{{Type: "text", Text: "Error: " + err.Error()}},
				IsError: true,
			}), ""
		}
		s.logf("tools/call %s ok (%dms images=%d)", call.Name, elapsed, len(out.Images))
		blocks := make([]contentBlock, 0, 1+len(out.Images))
		blocks = append(blocks, contentBlock{Type: "text", Text: out.Text})
		for _, img := range out.Images {
			if img.Data == "" {
				continue
			}
			mime := img.MimeType
			if mime == "" {
				mime = "image/png"
			}
			blocks = append(blocks, contentBlock{
				Type:     "image",
				Data:     img.Data,
				MimeType: mime,
			})
		}
		result := callToolResult{
			Content: blocks,
		}
		if structured {
			result.StructuredContent = structuredObject(out.Text)
		}
		return rpcResultMessage(id, result), ""

	case "resources/list":
		return rpcResultMessage(id, map[string]any{"resources": []any{}}), ""

	case "prompts/list":
		return rpcResultMessage(id, map[string]any{"prompts": []any{}}), ""

	default:
		return rpcErrorMessage(id, -32601, fmt.Sprintf("method %q not found", method)), ""
	}
}

func (s *Server) addTool(def ToolDef, handler toolHandler) {
	if def.InputSchema.Type == "" {
		def.InputSchema.Type = "object"
	}
	if def.InputSchema.Properties == nil {
		def.InputSchema.Properties = map[string]JSONSchema{}
	}
	if def.OutputSchema == nil {
		def.OutputSchema = outputSchemaFor(def.Name)
	}
	s.tools = append(s.tools, def)
	s.toolMap[def.Name] = handler
}

func (s *Server) addRichTool(def ToolDef, handler richToolHandler) {
	if def.InputSchema.Type == "" {
		def.InputSchema.Type = "object"
	}
	if def.InputSchema.Properties == nil {
		def.InputSchema.Properties = map[string]JSONSchema{}
	}
	if def.OutputSchema == nil {
		def.OutputSchema = outputSchemaFor(def.Name)
	}
	s.tools = append(s.tools, def)
	s.richToolMap[def.Name] = handler
}

func (s *Server) hasTool(name string) bool {
	if _, ok := s.richToolMap[name]; ok {
		return true
	}
	_, ok := s.toolMap[name]
	return ok
}

func (s *Server) invokeTool(ctx context.Context, name string, args json.RawMessage) (toolOutput, error) {
	if out, handled, err := s.tryForwardCUATool(ctx, name, args); handled {
		return out, err
	}
	return s.invokeLocalTool(ctx, name, args)
}

func (s *Server) invokeLocalTool(ctx context.Context, name string, args json.RawMessage) (toolOutput, error) {
	if rh, ok := s.richToolMap[name]; ok {
		return rh(ctx, args)
	}
	h, ok := s.toolMap[name]
	if !ok {
		return toolOutput{}, fmt.Errorf("unknown tool %q", name)
	}
	txt, err := h(ctx, args)
	return toolOutput{Text: txt}, err
}

func (s *Server) closeServeBridge() {
	if s.serveBridge != nil {
		s.serveBridge.Close()
	}
}

func (s *Server) closeCUA() {
	if s.browserCDP != nil {
		_ = s.browserCDP.Close()
	}
	if s.mobile != nil {
		_ = s.mobile.Close()
	}
	if s.cua != nil {
		_ = s.cua.Close()
	}
}

// structuredObject returns the compact JSON object form of a tool's text
// output, or nil when the output is not a JSON object.
func structuredObject(out string) json.RawMessage {
	trimmed := strings.TrimSpace(out)
	if !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(trimmed)); err != nil {
		return nil
	}
	return buf.Bytes()
}
