package cmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/acpldev/gbx/internal/paths"
	"github.com/spf13/cobra"
)

const (
	acpMaxLogBytes         = 5 << 20 // 5 MiB rotation cap per instance log
	acpControlPingTimeout  = 800 * time.Millisecond
	acpDefaultReloadWait   = 30 * time.Second
	acpMaxControlBodyBytes = 64 << 10
)

var (
	acpIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	acpRunDirFunc    = paths.ACPDir
	acpLogDirFunc    = paths.ACPLogDir
	errACPBusyPrompt = errors.New("an ACP prompt turn is currently in progress; wait for it to finish or pass --force")
)

func validateACPInstanceID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", nil
	}
	if !acpIDPattern.MatchString(id) || strings.Contains(id, "..") {
		return "", fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("非法的 ACP 实例 ID %q（仅支持 1-64 位字母、数字、点、下划线、短横线，且不能包含 ..）", raw),
			fmt.Sprintf("invalid ACP instance id %q (must match 1-64 chars of [A-Za-z0-9._-] without '..')", raw),
		))
	}
	return id, nil
}

func randomACPToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate ACP control token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// acpLogger writes timestamped, size-rotated diagnostic logs for one `gbx acp`
// instance without ever recording API keys, control tokens, or prompt text.
type acpLogger struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	size     int64
	maxBytes int64
}

func openACPLogger(path string) (*acpLogger, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create ACP log dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open ACP log file %s: %w", path, err)
	}
	var size int64
	if info, serr := f.Stat(); serr == nil {
		size = info.Size()
	}
	return &acpLogger{
		path:     path,
		file:     f,
		size:     size,
		maxBytes: acpMaxLogBytes,
	}, nil
}

func (l *acpLogger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *acpLogger) writeLine(level, msg string) {
	if l == nil {
		return
	}
	clean := strings.TrimRight(msg, "\r\n")
	if clean == "" {
		return
	}
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02T15:04:05.000-07:00"), level, clean)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	if l.maxBytes > 0 && l.size+int64(len(line)) > l.maxBytes {
		l.rotateLocked()
	}
	if l.file == nil {
		return
	}
	if n, err := l.file.WriteString(line); err == nil {
		l.size += int64(n)
	}
}

func (l *acpLogger) rotateLocked() {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	backup := l.path + ".1"
	_ = os.Remove(backup)
	_ = os.Rename(l.path, backup)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	l.file = f
	l.size = 0
}

func (l *acpLogger) Infof(format string, args ...any) {
	l.writeLine("INFO", fmt.Sprintf(format, args...))
}

func (l *acpLogger) Warnf(format string, args ...any) {
	l.writeLine("WARN", fmt.Sprintf(format, args...))
}

func (l *acpLogger) Errorf(format string, args ...any) {
	l.writeLine("ERROR", fmt.Sprintf(format, args...))
}

func (l *acpLogger) WorkerStderr(line string) {
	l.writeLine("WORKER", line)
}

func (l *acpLogger) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

// acpWorkerStderrTee forwards child stderr untouched to passthrough (os.Stderr)
// while logging each line into the instance diagnostic log.
type acpWorkerStderrTee struct {
	passthrough io.Writer
	logger      *acpLogger
	mu          sync.Mutex
	buf         bytes.Buffer
}

func newACPWorkerStderrTee(passthrough io.Writer, logger *acpLogger) io.Writer {
	if logger == nil {
		return passthrough
	}
	return &acpWorkerStderrTee{passthrough: passthrough, logger: logger}
}

func (t *acpWorkerStderrTee) Write(p []byte) (int, error) {
	var err error
	if t.passthrough != nil {
		_, err = t.passthrough.Write(p)
	}
	t.mu.Lock()
	t.buf.Write(p)
	for {
		data := t.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			if t.buf.Len() > 8192 {
				line := string(t.buf.Next(t.buf.Len()))
				t.logger.WorkerStderr(line)
			}
			break
		}
		line := string(t.buf.Next(idx + 1))
		t.logger.WorkerStderr(line)
	}
	t.mu.Unlock()
	return len(p), err
}

// acpInstanceRecord is persisted under ~/.gbx/run/acp/<id>.json (0600).
type acpInstanceRecord struct {
	ID         string    `json:"id"`
	BaseID     string    `json:"base_id,omitempty"`
	PID        int       `json:"pid"`
	ControlURL string    `json:"control_url"`
	Token      string    `json:"token"`
	LogFile    string    `json:"log_file,omitempty"`
	CWD        string    `json:"cwd,omitempty"`
	StartedAt  time.Time `json:"started_at"`
}

// acpInstanceStatus is returned by GET /health and displayed by `gbx acp ls`.
type acpInstanceStatus struct {
	ID              string    `json:"id"`
	BaseID          string    `json:"base_id,omitempty"`
	PID             int       `json:"pid"`
	WorkerPID       int       `json:"worker_pid"`
	Provider        string    `json:"provider"`
	Model           string    `json:"model,omitempty"`
	Effort          string    `json:"effort,omitempty"`
	Mode            string    `json:"mode"`
	SharedSessions  bool      `json:"shared_sessions,omitempty"`
	Sessions        int       `json:"sessions"`
	SessionIDs      []string  `json:"session_ids,omitempty"`
	InFlightPrompts int       `json:"in_flight_prompts"`
	ReloadCount     int       `json:"reload_count"`
	StartedAt       time.Time `json:"started_at"`
	LastReloadAt    time.Time `json:"last_reload_at,omitempty"`
	LogFile         string    `json:"log_file,omitempty"`
	CWD             string    `json:"cwd,omitempty"`
}

type acpReloadRequest struct {
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Force     bool   `json:"force,omitempty"`
	Exit      bool   `json:"exit,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

type acpReloadResponse struct {
	Action            string   `json:"action"`
	ID                string   `json:"id"`
	PreviousProvider  string   `json:"previous_provider,omitempty"`
	Provider          string   `json:"provider,omitempty"`
	PreviousWorkerPID int      `json:"previous_worker_pid,omitempty"`
	WorkerPID         int      `json:"worker_pid,omitempty"`
	Mode              string   `json:"mode,omitempty"`
	InPlace           bool     `json:"in_place,omitempty"`
	RestoredSessions  int      `json:"restored_sessions"`
	FailedSessions    []string `json:"failed_sessions,omitempty"`
	ReloadCount       int      `json:"reload_count"`
	DurationMS        int64    `json:"duration_ms"`
	Exiting           bool     `json:"exiting,omitempty"`
	LogFile           string   `json:"log_file,omitempty"`
}

type acpControlHandlers struct {
	status func() acpInstanceStatus
	reload func(ctx context.Context, action string, req acpReloadRequest) (acpReloadResponse, error)
	exit   func(ctx context.Context, force bool, timeout time.Duration) (acpReloadResponse, error)
}

type acpControlServer struct {
	record     acpInstanceRecord
	recordPath string
	listener   net.Listener
	server     *http.Server
	logger     *acpLogger
	closeOnce  sync.Once
}

func startACPControlServer(requestedID string, cwd string, logPath string, handlers acpControlHandlers, logger *acpLogger) (*acpControlServer, error) {
	runDir, err := acpRunDirFunc()
	if err != nil {
		return nil, fmt.Errorf("resolve ACP run dir: %w", err)
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, fmt.Errorf("create ACP run dir: %w", err)
	}

	baseID, err := validateACPInstanceID(requestedID)
	if err != nil {
		return nil, err
	}
	resolvedID, err := pickAvailableACPID(runDir, baseID)
	if err != nil {
		return nil, err
	}
	if baseID == "" {
		baseID = resolvedID
	}

	token, err := randomACPToken()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen ACP loopback control endpoint: %w", err)
	}

	rec := acpInstanceRecord{
		ID:         resolvedID,
		BaseID:     baseID,
		PID:        os.Getpid(),
		ControlURL: "http://" + ln.Addr().String(),
		Token:      token,
		LogFile:    logPath,
		CWD:        cwd,
		StartedAt:  time.Now(),
	}

	mux := http.NewServeMux()
	authWrap := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if len(got) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				writeACPControlError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/health", authWrap(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeACPControlError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		st := handlers.status()
		st.ID = rec.ID
		st.BaseID = rec.BaseID
		st.PID = rec.PID
		st.StartedAt = rec.StartedAt
		st.CWD = rec.CWD
		if st.LogFile == "" {
			st.LogFile = rec.LogFile
		}
		writeACPControlJSON(w, http.StatusOK, st)
	}))

	handleReloadOrRestart := func(action string) http.HandlerFunc {
		return authWrap(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				writeACPControlError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			var req acpReloadRequest
			if r.Body != nil {
				raw, rerr := io.ReadAll(io.LimitReader(r.Body, acpMaxControlBodyBytes))
				if rerr != nil {
					writeACPControlError(w, http.StatusBadRequest, fmt.Sprintf("read body: %v", rerr))
					return
				}
				if len(bytes.TrimSpace(raw)) > 0 {
					if uerr := json.Unmarshal(raw, &req); uerr != nil {
						writeACPControlError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", uerr))
						return
					}
				}
			}

			timeout := acpDefaultReloadWait
			if req.TimeoutMS > 0 {
				timeout = time.Duration(req.TimeoutMS) * time.Millisecond
			}
			opCtx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			if action == "restart" && req.Exit {
				resp, eerr := handlers.exit(opCtx, req.Force, timeout)
				if eerr != nil {
					statusCode := http.StatusInternalServerError
					if errors.Is(eerr, errACPBusyPrompt) {
						statusCode = http.StatusConflict
					}
					writeACPControlError(w, statusCode, eerr.Error())
					return
				}
				resp.ID = rec.ID
				resp.LogFile = rec.LogFile
				writeACPControlJSON(w, http.StatusOK, resp)
				return
			}

			resp, rerr := handlers.reload(opCtx, action, req)
			if rerr != nil {
				statusCode := http.StatusInternalServerError
				if errors.Is(rerr, errACPBusyPrompt) {
					statusCode = http.StatusConflict
				}
				writeACPControlError(w, statusCode, rerr.Error())
				return
			}
			resp.ID = rec.ID
			resp.LogFile = rec.LogFile
			writeACPControlJSON(w, http.StatusOK, resp)
		})
	}

	mux.HandleFunc("/reload", handleReloadOrRestart("reload"))
	mux.HandleFunc("/restart", handleReloadOrRestart("restart"))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	recPath := filepath.Join(runDir, resolvedID+".json")
	if err := writeACPInstanceRecord(recPath, rec); err != nil {
		_ = ln.Close()
		return nil, err
	}

	ctrl := &acpControlServer{
		record:     rec,
		recordPath: recPath,
		listener:   ln,
		server:     srv,
		logger:     logger,
	}
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			logger.Warnf("control server stopped unexpectedly: %v", serr)
		}
	}()
	return ctrl, nil
}

func (c *acpControlServer) UpdateLogFile(path string) {
	if c == nil || strings.TrimSpace(path) == "" {
		return
	}
	c.record.LogFile = path
	_ = writeACPInstanceRecord(c.recordPath, c.record)
}

func (c *acpControlServer) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		_ = c.server.Shutdown(ctx)
		_ = c.listener.Close()
		if cur, err := readACPInstanceRecord(c.recordPath); err == nil && cur.PID == c.record.PID && cur.Token == c.record.Token {
			_ = os.Remove(c.recordPath)
		}
	})
}

func writeACPControlJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeACPControlError(w http.ResponseWriter, status int, message string) {
	writeACPControlJSON(w, status, map[string]string{"error": message})
}

func pickAvailableACPID(runDir, baseID string) (string, error) {
	if baseID == "" {
		return fmt.Sprintf("acp-%d", os.Getpid()), nil
	}
	candidate := baseID
	for suffix := 2; suffix <= 100; suffix++ {
		recPath := filepath.Join(runDir, candidate+".json")
		existing, err := readACPInstanceRecord(recPath)
		if err != nil {
			// File missing or corrupt -> safe to claim.
			return candidate, nil
		}
		if !isACPInstanceAlive(existing) {
			_ = os.Remove(recPath)
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s-%d", baseID, suffix)
	}
	return fmt.Sprintf("%s-%d", baseID, os.Getpid()), nil
}

func writeACPInstanceRecord(path string, rec acpInstanceRecord) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".acp-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp ACP record: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func readACPInstanceRecord(path string) (acpInstanceRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return acpInstanceRecord{}, err
	}
	var rec acpInstanceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return acpInstanceRecord{}, err
	}
	if strings.TrimSpace(rec.ControlURL) == "" || strings.TrimSpace(rec.Token) == "" {
		return acpInstanceRecord{}, errors.New("incomplete ACP instance record")
	}
	return rec, nil
}

func pingACPInstance(ctx context.Context, rec acpInstanceRecord) (acpInstanceStatus, error) {
	reqCtx, cancel := context.WithTimeout(ctx, acpControlPingTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(rec.ControlURL, "/")+"/health", nil)
	if err != nil {
		return acpInstanceStatus{}, err
	}
	req.Header.Set("Authorization", "Bearer "+rec.Token)
	resp, err := (&http.Client{Timeout: acpControlPingTimeout}).Do(req)
	if err != nil {
		return acpInstanceStatus{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return acpInstanceStatus{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var st acpInstanceStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return acpInstanceStatus{}, err
	}
	return st, nil
}

func isACPInstanceAlive(rec acpInstanceRecord) bool {
	_, err := pingACPInstance(context.Background(), rec)
	return err == nil
}

type liveACPInstance struct {
	Record acpInstanceRecord
	Status acpInstanceStatus
}

func listLiveACPInstances(ctx context.Context) ([]liveACPInstance, error) {
	runDir, err := acpRunDirFunc()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(runDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var live []liveACPInstance
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(runDir, entry.Name())
		rec, rerr := readACPInstanceRecord(fullPath)
		if rerr != nil {
			_ = os.Remove(fullPath)
			continue
		}
		st, perr := pingACPInstance(ctx, rec)
		if perr != nil {
			_ = os.Remove(fullPath)
			continue
		}
		live = append(live, liveACPInstance{Record: rec, Status: st})
	}
	sort.Slice(live, func(i, j int) bool {
		return live[i].Record.ID < live[j].Record.ID
	})
	return live, nil
}

func resolveACPControlTargets(ctx context.Context, idArg string, all bool) ([]liveACPInstance, []liveACPInstance, error) {
	live, err := listLiveACPInstances(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(live) == 0 {
		return nil, nil, fmt.Errorf("%s", acpLocaleT(
			"当前没有正在运行的 gbx acp 实例（可在 IDE 中以 `gbx acp --id <name>` 启动）",
			"no running gbx acp instances found (start one in your IDE with `gbx acp --id <name>`)",
		))
	}
	if all {
		return live, nil, nil
	}
	want := strings.TrimSpace(idArg)
	if want == "" {
		if len(live) == 1 {
			return live, nil, nil
		}
		ids := make([]string, 0, len(live))
		for _, item := range live {
			ids = append(ids, item.Record.ID)
		}
		return nil, nil, fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("检测到 %d 个运行中的 ACP 实例（%s），请指定实例 ID 或传入 --all", len(live), strings.Join(ids, ", ")),
			fmt.Sprintf("%d running ACP instances found (%s); specify an instance ID or pass --all", len(live), strings.Join(ids, ", ")),
		))
	}

	var exact []liveACPInstance
	var siblings []liveACPInstance
	var baseMatches []liveACPInstance
	for _, item := range live {
		if item.Record.ID == want {
			exact = append(exact, item)
		} else if item.Record.BaseID == want {
			baseMatches = append(baseMatches, item)
			siblings = append(siblings, item)
		}
	}
	if len(exact) > 0 {
		return exact, siblings, nil
	}
	if len(baseMatches) == 1 {
		return baseMatches, nil, nil
	}
	if len(baseMatches) > 1 {
		ids := make([]string, 0, len(baseMatches))
		for _, item := range baseMatches {
			ids = append(ids, item.Record.ID)
		}
		return nil, nil, fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("存在多个同名实例（%s），请指定完整 ID 或传入 --all", strings.Join(ids, ", ")),
			fmt.Sprintf("multiple instances match %q (%s); specify an exact ID or pass --all", want, strings.Join(ids, ", ")),
		))
	}
	ids := make([]string, 0, len(live))
	for _, item := range live {
		ids = append(ids, item.Record.ID)
	}
	return nil, nil, fmt.Errorf("%s", acpLocaleT(
		fmt.Sprintf("未找到运行中的 ACP 实例 %q（当前在线：%s）", want, strings.Join(ids, ", ")),
		fmt.Sprintf("no running ACP instance named %q (online: %s)", want, strings.Join(ids, ", ")),
	))
}

func postACPControlAction(ctx context.Context, rec acpInstanceRecord, endpoint string, reqBody acpReloadRequest, timeout time.Duration) (acpReloadResponse, error) {
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return acpReloadResponse{}, err
	}
	callTimeout := timeout + 5*time.Second
	reqCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(rec.ControlURL, "/")+endpoint, bytes.NewReader(raw))
	if err != nil {
		return acpReloadResponse{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+rec.Token)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: callTimeout}).Do(httpReq)
	if err != nil {
		return acpReloadResponse{}, fmt.Errorf("contact ACP instance %q: %w", rec.ID, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errPayload) == nil && strings.TrimSpace(errPayload.Error) != "" {
			return acpReloadResponse{}, fmt.Errorf("%s", errPayload.Error)
		}
		return acpReloadResponse{}, fmt.Errorf("ACP instance %q returned HTTP %d: %s", rec.ID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out acpReloadResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return acpReloadResponse{}, fmt.Errorf("decode ACP control response: %w", err)
	}
	return out, nil
}

func newACPLSCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   acpLocaleT("列出所有运行中的 gbx acp 实例", "List all running gbx acp instances"),
		Long:    acpLocaleT("扫描 ~/.gbx/run/acp 下的运行中实例并自动清理已退出的残留记录，展示实例 ID、PID、Worker PID、Provider、模式、活跃会话数与日志路径。", "Discover live gbx acp instances under ~/.gbx/run/acp (auto-pruning dead records) and display ID, PID, worker PID, provider, mode, sessions, and log path."),
		Example: acpLocaleT("  gbx acp ls\n  gbx acp ls --json", "  gbx acp ls\n  gbx acp ls --json"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			live, err := listLiveACPInstances(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				items := make([]acpInstanceStatus, 0, len(live))
				for _, item := range live {
					items = append(items, item.Status)
				}
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(items)
			}
			if len(live) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), acpLocaleT(
					"当前没有正在运行的 gbx acp 实例。",
					"No running gbx acp instances.",
				))
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tPID\tWORKER\tPROVIDER\tMODE\tSESSIONS\tIN_FLIGHT\tRELOADS\tUPTIME\tLOG")
			for _, item := range live {
				st := item.Status
				uptime := time.Since(st.StartedAt).Round(time.Second)
				fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\t%d\t%d\t%d\t%s\t%s\n",
					st.ID, st.PID, st.WorkerPID, st.Provider, st.Mode,
					st.Sessions, st.InFlightPrompts, st.ReloadCount, uptime, st.LogFile)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, acpLocaleT("以 JSON 格式输出", "Output as JSON"))
	return cmd
}

func newACPReloadCommand(isRestart bool) *cobra.Command {
	var (
		all       bool
		providerN string
		model     string
		effort    string
		mode      string
		force     bool
		exitSelf  bool
		timeout   time.Duration
	)
	use := "reload [id]"
	short := acpLocaleT("无断连热刷新指定 gbx acp 实例的配置与后端", "Hot-reload config and worker for a running gbx acp instance without disconnecting the IDE")
	longDesc := acpLocaleT(
		"向运行中的 gbx acp 实例发送热刷新请求：重新读取 ~/.gbx/config.yaml、~/.grok/config.toml（MCP、skills、hooks）与 bypass_mode，在不中断 IDE stdio 连接的前提下切换到底层新的 grok worker，并自动恢复活跃会话。\n\n省略 [id] 且仅有 1 个在线实例时会自动选中；默认会等待正在生成的回合结束，可加 --force 强制中断。",
		"Hot-reload a running gbx acp instance: re-reads ~/.gbx/config.yaml, ~/.grok/config.toml (MCP, skills, hooks), and bypass_mode, warms up a fresh grok worker, restores active sessions, and swaps atomically without dropping IDE stdio.\n\nOmitting [id] auto-selects when exactly 1 instance is running. Waits for any in-flight prompt turn unless --force is passed.",
	)
	example := acpLocaleT(
		"  gbx acp reload goland\n  gbx acp reload goland -p my-provider -m claude-sonnet-4-6\n  gbx acp reload --all",
		"  gbx acp reload goland\n  gbx acp reload goland -p my-provider -m claude-sonnet-4-6\n  gbx acp reload --all",
	)
	endpoint := "/reload"
	if isRestart {
		use = "restart [id]"
		short = acpLocaleT("重启指定 gbx acp 实例的后端进程（或加 --exit 退出由 IDE 重新拉起）", "Restart a running gbx acp worker (or pass --exit to terminate the proxy so the IDE respawns it)")
		longDesc = acpLocaleT(
			"默认原地重启指定实例的底层 grok agent stdio 与 oauthproxy 运行时（保持 IDE 连接不断并自动恢复活跃会话）。\n\n如果刚升级了 gbx 二进制本身，请加 --exit 让 gbx acp 进程优雅退出，由 IDE 在下次请求时自动拉起新版 gbx。",
			"By default, rebuilds the target instance's underlying grok agent stdio worker and oauthproxy runtime while keeping the IDE stdio connection open and restoring active sessions.\n\nPass --exit after upgrading the gbx binary itself to terminate the proxy cleanly so your IDE respawns the new binary.",
		)
		example = acpLocaleT(
			"  gbx acp restart goland\n  gbx acp restart goland --force\n  gbx acp restart goland --exit\n  gbx acp restart --all",
			"  gbx acp restart goland\n  gbx acp restart goland --force\n  gbx acp restart goland --exit\n  gbx acp restart --all",
		)
		endpoint = "/restart"
	}

	cmd := &cobra.Command{
		Use:          use,
		Short:        short,
		Long:         longDesc,
		Example:      example,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(mode) != "" {
				if _, err := resolveACPInitialMode(mode, false); err != nil {
					return err
				}
			}
			if _, err := resolveACPEffort(effort); err != nil {
				return err
			}
			idArg := ""
			if len(args) == 1 {
				idArg = args[0]
			}
			targets, siblings, err := resolveACPControlTargets(cmd.Context(), idArg, all)
			if err != nil {
				return err
			}
			if timeout <= 0 {
				timeout = acpDefaultReloadWait
			}
			req := acpReloadRequest{
				Provider:  strings.TrimSpace(providerN),
				Model:     strings.TrimSpace(model),
				Effort:    strings.TrimSpace(effort),
				Mode:      strings.TrimSpace(mode),
				Force:     force,
				Exit:      exitSelf,
				TimeoutMS: int(timeout.Milliseconds()),
			}

			var failed []string
			for _, t := range targets {
				resp, cerr := postACPControlAction(cmd.Context(), t.Record, endpoint, req, timeout)
				if cerr != nil {
					failed = append(failed, fmt.Sprintf("%s: %v", t.Record.ID, cerr))
					continue
				}
				if resp.Exiting {
					fmt.Fprintf(cmd.OutOrStdout(), "%s\n", acpLocaleT(
						fmt.Sprintf("已通知 %s 优雅退出（PID %d），IDE 将在下次请求时自动拉起新进程；日志：%s", resp.ID, t.Record.PID, resp.LogFile),
						fmt.Sprintf("Signaled %s (PID %d) to exit cleanly; your IDE will respawn it on the next request (log: %s)", resp.ID, t.Record.PID, resp.LogFile),
					))
					continue
				}
				if resp.InPlace {
					fmt.Fprintf(cmd.OutOrStdout(), "%s\n", acpLocaleT(
						fmt.Sprintf("已完成 %s 原地热刷新（%s，未重启 worker）：provider=%s→%s, worker_pid=%d, mode=%s, 耗时=%dms",
							resp.ID, resp.Action, resp.PreviousProvider, resp.Provider,
							resp.WorkerPID, resp.Mode, resp.DurationMS),
						fmt.Sprintf("%s %s complete (in-place, worker kept alive): provider=%s->%s, worker_pid=%d, mode=%s, duration=%dms",
							resp.Action, resp.ID, resp.PreviousProvider, resp.Provider,
							resp.WorkerPID, resp.Mode, resp.DurationMS),
					))
					continue
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\n", acpLocaleT(
					fmt.Sprintf("已完成 %s（%s）：provider=%s→%s, worker_pid=%d→%d, mode=%s, 恢复会话=%d, 耗时=%dms",
						resp.ID, resp.Action, resp.PreviousProvider, resp.Provider,
						resp.PreviousWorkerPID, resp.WorkerPID, resp.Mode, resp.RestoredSessions, resp.DurationMS),
					fmt.Sprintf("%s %s complete: provider=%s->%s, worker_pid=%d->%d, mode=%s, restored_sessions=%d, duration=%dms",
						resp.Action, resp.ID, resp.PreviousProvider, resp.Provider,
						resp.PreviousWorkerPID, resp.WorkerPID, resp.Mode, resp.RestoredSessions, resp.DurationMS),
				))
				if len(resp.FailedSessions) > 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s failed to restore sessions: %s\n", resp.ID, strings.Join(resp.FailedSessions, ", "))
				}
			}
			if len(siblings) > 0 {
				sibIDs := make([]string, 0, len(siblings))
				for _, s := range siblings {
					sibIDs = append(sibIDs, s.Record.ID)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\n", acpLocaleT(
					fmt.Sprintf("提示：还有其他同名实例在线（%s），如需全部生效可追加 --all", strings.Join(sibIDs, ", ")),
					fmt.Sprintf("Note: other instances share this base ID (%s); pass --all to update all of them", strings.Join(sibIDs, ", ")),
				))
			}
			if len(failed) > 0 {
				return errors.New(strings.Join(failed, "; "))
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, acpLocaleT("对所有运行中的 ACP 实例生效", "Apply to all running ACP instances"))
	cmd.Flags().StringVarP(&providerN, "provider", "p", "", acpLocaleT("切换或覆盖使用的 Provider（留空则重新读取当前激活 Provider）", "Override provider (default: reload active provider from config)"))
	cmd.Flags().StringVarP(&model, "model", "m", "", acpLocaleT("覆盖默认模型 ID", "Override default model ID"))
	cmd.Flags().StringVar(&effort, "effort", "", acpLocaleT("覆盖默认推理强度", "Override default reasoning effort"))
	cmd.Flags().StringVar(&mode, "mode", "", acpLocaleT("覆盖默认 Session Mode（default|auto|plan|yolo）", "Override default Session Mode (default|auto|plan|yolo)"))
	cmd.Flags().BoolVar(&force, "force", false, acpLocaleT("即使有进行中的对话回合也强制执行", "Force reload/restart even while a prompt turn is in progress"))
	cmd.Flags().DurationVar(&timeout, "timeout", acpDefaultReloadWait, acpLocaleT("等待当前回合结束与新后端就绪的超时时间", "Timeout waiting for in-flight turn drain and worker warmup"))
	if isRestart {
		cmd.Flags().BoolVar(&exitSelf, "exit", false, acpLocaleT("让 gbx acp 进程自身优雅退出（升级 gbx 二进制后由 IDE 自动重启）", "Exit the gbx acp process itself so the IDE respawns the latest gbx binary"))
	}
	return cmd
}

func newACPLogsCommand() *cobra.Command {
	var (
		lines  int
		follow bool
	)
	cmd := &cobra.Command{
		Use:          "logs [id]",
		Aliases:      []string{"log"},
		Short:        acpLocaleT("查看或持续追踪指定 gbx acp 实例的诊断日志", "View or follow diagnostic logs for a gbx acp instance"),
		Long:         acpLocaleT("读取 ~/.gbx/logs/acp/<id>.log（或在线实例自定义的 --log-file），包含启动参数、会话与回合耗时、热刷新/重启记录以及底层 grok worker 的 stderr 输出。省略 [id] 时自动选择当前唯一在线实例或最近更新的日志。", "Display or follow ~/.gbx/logs/acp/<id>.log (or a live instance's custom --log-file), including startup metadata, session/prompt timing, reload/restart events, and worker stderr output. Omits [id] to pick the sole running instance or most recent log."),
		Example:      acpLocaleT("  gbx acp logs goland\n  gbx acp logs goland -n 200\n  gbx acp logs goland -f", "  gbx acp logs goland\n  gbx acp logs goland -n 200\n  gbx acp logs goland -f"),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			idArg := ""
			if len(args) == 1 {
				idArg = strings.TrimSpace(args[0])
			}
			logPath, err := resolveACPLogPath(cmd.Context(), idArg)
			if err != nil {
				return err
			}
			if lines <= 0 {
				lines = 80
			}
			return streamACPLogFile(cmd.Context(), logPath, lines, follow, cmd.OutOrStdout())
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 80, acpLocaleT("显示最后 N 行日志", "Show the last N log lines"))
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, acpLocaleT("持续追踪新日志输出（Ctrl-C 退出）", "Follow appended log output until interrupted"))
	return cmd
}

func resolveACPLogPath(ctx context.Context, idArg string) (string, error) {
	live, _ := listLiveACPInstances(ctx)
	if idArg != "" {
		for _, item := range live {
			if item.Record.ID == idArg && strings.TrimSpace(item.Record.LogFile) != "" {
				return item.Record.LogFile, nil
			}
		}
		cleanID, err := validateACPInstanceID(idArg)
		if err != nil {
			return "", err
		}
		logDir, err := acpLogDirFunc()
		if err != nil {
			return "", err
		}
		candidate := filepath.Join(logDir, cleanID+".log")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		return "", fmt.Errorf("%s", acpLocaleT(
			fmt.Sprintf("未找到实例 %q 的日志文件（%s）", cleanID, candidate),
			fmt.Sprintf("log file not found for ACP instance %q (%s)", cleanID, candidate),
		))
	}

	if len(live) == 1 && strings.TrimSpace(live[0].Record.LogFile) != "" {
		return live[0].Record.LogFile, nil
	}
	logDir, err := acpLogDirFunc()
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return "", fmt.Errorf("%s", acpLocaleT("未找到任何 ACP 日志文件", "no ACP log files found"))
	}
	type logCandidate struct {
		path    string
		modTime time.Time
	}
	var found []logCandidate
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		info, serr := e.Info()
		if serr != nil {
			continue
		}
		found = append(found, logCandidate{
			path:    filepath.Join(logDir, e.Name()),
			modTime: info.ModTime(),
		})
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%s", acpLocaleT("未找到任何 ACP 日志文件", "no ACP log files found"))
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].modTime.After(found[j].modTime)
	})
	return found[0].path, nil
}

func streamACPLogFile(ctx context.Context, path string, tailLines int, follow bool, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	var all []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		all = append(all, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}
	start := 0
	if len(all) > tailLines {
		start = len(all) - tailLines
	}
	for _, ln := range all[start:] {
		fmt.Fprintln(out, ln)
	}
	if !follow {
		return nil
	}

	offset, _ := f.Seek(0, io.SeekCurrent)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			info, serr := os.Stat(path)
			if serr != nil {
				continue
			}
			if info.Size() < offset {
				// Log rotated; reopen from beginning.
				_ = f.Close()
				nf, oerr := os.Open(path)
				if oerr != nil {
					continue
				}
				f = nf
				offset = 0
			}
			if info.Size() > offset {
				_, _ = f.Seek(offset, io.SeekStart)
				data, _ := io.ReadAll(f)
				if len(data) > 0 {
					_, _ = out.Write(data)
					offset += int64(len(data))
				}
			}
		}
	}
}
