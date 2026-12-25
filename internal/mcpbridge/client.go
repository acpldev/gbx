// Package mcpbridge implements the provider-free host forwarding client and
// wire types shared by `gbx mcp-server` and `gbx serve` for host command
// execution (`POST /api/mcp/exec`) and desktop/browser/mobile computer use
// (`POST /api/mcp/cua`).
package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// BackendLocal identifies direct execution inside `gbx mcp-server`.
	BackendLocal = "local"
	// BackendServe identifies execution forwarded to a host `gbx serve` daemon.
	BackendServe = "gbx_serve"

	// DefaultExecTimeoutSec matches mcpserver's run_command default timeout.
	DefaultExecTimeoutSec = 60
	// MaxExecTimeoutSec matches mcpserver's run_command maximum timeout.
	MaxExecTimeoutSec = 300
	// MaxExecOutputBytes bounds each forwarded stdout/stderr stream.
	MaxExecOutputBytes = 256 << 10 // 256 KiB per stream
)

// ExecRequest is the payload sent to `gbx serve`'s provider-free
// POST /api/mcp/exec endpoint so sandboxed MCP hosts (e.g. Gemini.app) can
// run host toolchains (go test, xcodebuild, git, npm) without invoking any LLM.
type ExecRequest struct {
	WorkspacePath  string `json:"workspace_path"`
	Cwd            string `json:"cwd,omitempty"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// ExecResult mirrors mcpserver's run_command response payload.
type ExecResult struct {
	ExitCode         int    `json:"exit_code"`
	TimedOut         bool   `json:"timed_out"`
	DurationMs       int64  `json:"duration_ms"`
	Stdout           string `json:"stdout"`
	Stderr           string `json:"stderr"`
	StdoutTruncated  bool   `json:"stdout_truncated"`
	StderrTruncated  bool   `json:"stderr_truncated"`
	ExecutionBackend string `json:"execution_backend,omitempty"`
}

// CUAToolImage carries a base64-encoded screenshot image returned by a
// forwarded desktop/browser/mobile tool (`ui_screenshot`, `mobile_screenshot`,
// `ui_act(screenshot_after=true)`, `mobile_act(screenshot_after=true)`).
type CUAToolImage struct {
	Data     string `json:"data"`
	MimeType string `json:"mime_type"`
}

// CUAToolRequest is the payload sent to `gbx serve`'s provider-free
// POST /api/mcp/cua endpoint so sandboxed MCP hosts (e.g. Gemini.app) can
// inspect and automate local browsers, desktop windows, and mobile devices
// without inheriting App Sandbox restrictions or consuming LLM quota.
type CUAToolRequest struct {
	Tool           string          `json:"tool"`
	Arguments      json.RawMessage `json:"arguments,omitempty"`
	AllowedApps    []string        `json:"allowed_apps,omitempty"`
	BackgroundOnly bool            `json:"background_only,omitempty"`
}

// CUAToolResponse mirrors mcpserver's rich tool output (JSON text + optional
// screenshot images).
type CUAToolResponse struct {
	Text   string         `json:"text"`
	Images []CUAToolImage `json:"images,omitempty"`
}

// ValidateLoopbackServeURL validates that rawURL targets an HTTP loopback
// gbx serve endpoint (127.0.0.1, localhost, or [::1]) without credentials,
// query parameters, or fragments.
func ValidateLoopbackServeURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("serve URL is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid serve URL %q: %w", rawURL, err)
	}
	if u.Scheme != "http" {
		return "", fmt.Errorf("serve URL must use http:// on loopback, got %q", u.Scheme)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("serve URL must not include credentials, query, or fragment")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	isLoopback := host == "localhost"
	if !isLoopback {
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			isLoopback = true
		}
	}
	if !isLoopback {
		return "", fmt.Errorf("serve URL must point to a loopback host (127.0.0.1, localhost, or [::1]), got %q", u.Hostname())
	}
	if u.Port() == "" {
		return "", fmt.Errorf("serve URL must include an explicit port")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// RemoteClient forwards provider-free MCP host commands and computer-use tool
// calls to a running `gbx serve` instance over loopback HTTP or a local Unix
// domain socket.
type RemoteClient struct {
	baseURL    string
	token      string
	socketPath string
	transport  *http.Transport
	httpClient *http.Client
	longClient *http.Client
}

// NewRemoteHTTPClient creates a client talking to a loopback gbx serve TCP URL.
func NewRemoteHTTPClient(rawURL, token string) (*RemoteClient, error) {
	cleanURL, err := ValidateLoopbackServeURL(rawURL)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &RemoteClient{
		baseURL:   cleanURL,
		token:     strings.TrimSpace(token),
		transport: tr,
		httpClient: &http.Client{
			Timeout:       15 * time.Second,
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
		longClient: &http.Client{
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
	}, nil
}

// NewRemoteUnixClient creates a client talking to a local gbx serve Unix socket.
func NewRemoteUnixClient(socketPath, token string) (*RemoteClient, error) {
	sock := strings.TrimSpace(socketPath)
	if sock == "" {
		return nil, errors.New("serve socket path is empty")
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sock)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &RemoteClient{
		baseURL:    "http://127.0.0.1",
		token:      strings.TrimSpace(token),
		socketPath: sock,
		transport:  tr,
		httpClient: &http.Client{
			Timeout:       15 * time.Second,
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
		longClient: &http.Client{
			Transport:     tr,
			CheckRedirect: noRedirect,
		},
	}, nil
}

// Close releases idle connections held by the client.
func (c *RemoteClient) Close() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// Endpoint returns a human-readable description of the remote endpoint (never
// containing bearer tokens).
func (c *RemoteClient) Endpoint() string {
	if c == nil {
		return ""
	}
	if c.socketPath != "" {
		return "unix:" + c.socketPath
	}
	return c.baseURL
}

func (c *RemoteClient) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func decodeAPIError(status int, body []byte) error {
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		return fmt.Errorf("gbx serve (%d): %s", status, strings.TrimSpace(parsed.Error))
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("gbx serve (%d): %s", status, truncateRunes(msg, 400))
}

// ProbeExec verifies that the target gbx serve instance is reachable,
// authenticated, and advertises provider-free MCP command execution (`mcpExec`).
func (c *RemoteClient) ProbeExec(ctx context.Context) error {
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := c.newRequest(probeCtx, http.MethodGet, "/api/capabilities", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode != http.StatusOK {
		return decodeAPIError(resp.StatusCode, body)
	}
	var caps struct {
		MCPExec bool `json:"mcpExec"`
	}
	if err := json.Unmarshal(body, &caps); err != nil {
		return fmt.Errorf("decode gbx serve capabilities: %w", err)
	}
	if !caps.MCPExec {
		return fmt.Errorf("gbx serve at %s does not advertise mcpExec capability", c.Endpoint())
	}
	return nil
}

// ExecCommand forwards a non-interactive shell command to gbx serve's
// provider-free POST /api/mcp/exec endpoint. Uses longClient (no fixed 15s HTTP
// timeout) so builds up to MaxExecTimeoutSec complete cleanly under ctx.
func (c *RemoteClient) ExecCommand(ctx context.Context, execReq ExecRequest) (ExecResult, error) {
	payload, err := json.Marshal(execReq)
	if err != nil {
		return ExecResult{}, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/mcp/exec", bytes.NewReader(payload))
	if err != nil {
		return ExecResult{}, err
	}
	resp, err := c.longClient.Do(req)
	if err != nil {
		return ExecResult{}, err
	}
	defer resp.Body.Close()
	// Bound body to slightly above 2 * MaxExecOutputBytes plus JSON envelope.
	const maxRespBytes = 2*MaxExecOutputBytes + (64 << 10)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return ExecResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return ExecResult{}, decodeAPIError(resp.StatusCode, body)
	}
	var res ExecResult
	if err := json.Unmarshal(body, &res); err != nil {
		return ExecResult{}, fmt.Errorf("decode gbx serve exec result: %w", err)
	}
	if strings.TrimSpace(res.ExecutionBackend) == "" {
		res.ExecutionBackend = BackendServe
	}
	return res, nil
}

// ProbeCUA verifies that the target gbx serve instance is reachable,
// authenticated, and advertises provider-free computer-use forwarding (`mcpCUA`).
func (c *RemoteClient) ProbeCUA(ctx context.Context) error {
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := c.newRequest(probeCtx, http.MethodGet, "/api/capabilities", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode != http.StatusOK {
		return decodeAPIError(resp.StatusCode, body)
	}
	var caps struct {
		MCPCUA bool `json:"mcpCUA"`
	}
	if err := json.Unmarshal(body, &caps); err != nil {
		return fmt.Errorf("decode gbx serve capabilities: %w", err)
	}
	if !caps.MCPCUA {
		return fmt.Errorf("gbx serve at %s does not advertise mcpCUA capability (check --no-computer-use)", c.Endpoint())
	}
	return nil
}

// InvokeCUATool forwards one desktop/browser/mobile MCP tool call to gbx serve's
// provider-free POST /api/mcp/cua endpoint.
func (c *RemoteClient) InvokeCUATool(ctx context.Context, cuaReq CUAToolRequest) (CUAToolResponse, error) {
	payload, err := json.Marshal(cuaReq)
	if err != nil {
		return CUAToolResponse{}, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/mcp/cua", bytes.NewReader(payload))
	if err != nil {
		return CUAToolResponse{}, err
	}
	resp, err := c.longClient.Do(req)
	if err != nil {
		return CUAToolResponse{}, err
	}
	defer resp.Body.Close()
	// Allow up to 32 MiB for high-resolution annotated PNG screenshots.
	const maxCUARespBytes = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCUARespBytes))
	if err != nil {
		return CUAToolResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return CUAToolResponse{}, decodeAPIError(resp.StatusCode, body)
	}
	var res CUAToolResponse
	if err := json.Unmarshal(body, &res); err != nil {
		return CUAToolResponse{}, fmt.Errorf("decode gbx serve CUA response: %w", err)
	}
	return res, nil
}
