package webui

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/acpldev/gbx/internal/mcpbridge"
	"github.com/acpldev/gbx/internal/mcpserver"
)

const (
	maxMCPCUAConcurrency = 4
	maxMCPCUACached      = 4
)

func normalizeAllowedAppSet(apps []string) []string {
	seen := make(map[string]bool, len(apps))
	out := make([]string, 0, len(apps))
	for _, raw := range apps {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

// intersectAllowedApps enforces both server-side and client-side --allow-app
// boundaries so forwarding can never widen an app allowlist on either end.
func intersectAllowedApps(serverApps, clientApps []string) ([]string, error) {
	sNorm := normalizeAllowedAppSet(serverApps)
	cNorm := normalizeAllowedAppSet(clientApps)
	if len(sNorm) == 0 {
		return cNorm, nil
	}
	if len(cNorm) == 0 {
		return sNorm, nil
	}
	allowed := make(map[string]bool, len(sNorm))
	for _, app := range sNorm {
		allowed[strings.ToLower(app)] = true
	}
	var out []string
	for _, app := range cNorm {
		if allowed[strings.ToLower(app)] {
			out = append(out, app)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("client --allow-app list has no overlap with gbx serve's --allow-app policy")
	}
	return out, nil
}

func cuaPolicyCacheKey(bgOnly bool, allowedApps []string) string {
	lower := make([]string, len(allowedApps))
	for i, a := range allowedApps {
		lower[i] = strings.ToLower(strings.TrimSpace(a))
	}
	sort.Strings(lower)
	if bgOnly {
		return "bg=1|" + strings.Join(lower, ",")
	}
	return "bg=0|" + strings.Join(lower, ",")
}

func (s *Server) getOrCreateMCPCUAServer(bgOnly bool, allowedApps []string) (*mcpserver.Server, error) {
	key := cuaPolicyCacheKey(bgOnly, allowedApps)

	s.mcpCUAMu.Lock()
	if s.mcpCUAServers == nil {
		s.mcpCUAServers = make(map[string]*mcpserver.Server)
	}
	if existing, ok := s.mcpCUAServers[key]; ok {
		s.mcpCUAMu.Unlock()
		return existing, nil
	}
	s.mcpCUAMu.Unlock()

	created, err := mcpserver.New(mcpserver.Config{
		LockWorkspaces:       true,
		ComputerUseOnly:      true,
		ComputerUseOnlySet:   true,
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		BackgroundOnly:       bgOnly,
		BackgroundOnlySet:    true,
		AllowedApps:          append([]string(nil), allowedApps...),
		AllowedAppsSet:       true,
		CUABackend:           s.mcpCUABackend,
		BrowserPageBackend:   s.mcpBrowserPageBackend,
		MobileBackend:        s.mcpMobileBackend,
		Version:              s.version,
	})
	if err != nil {
		return nil, err
	}

	var evicted *mcpserver.Server
	s.mcpCUAMu.Lock()
	if s.closing.Load() {
		s.mcpCUAMu.Unlock()
		created.Close()
		return nil, ErrClosing
	}
	if existing, ok := s.mcpCUAServers[key]; ok {
		s.mcpCUAMu.Unlock()
		created.Close()
		return existing, nil
	}
	if len(s.mcpCUAOrder) >= maxMCPCUACached {
		dropKey := s.mcpCUAOrder[0]
		s.mcpCUAOrder = s.mcpCUAOrder[1:]
		evicted = s.mcpCUAServers[dropKey]
		delete(s.mcpCUAServers, dropKey)
	}
	s.mcpCUAServers[key] = created
	s.mcpCUAOrder = append(s.mcpCUAOrder, key)
	s.mcpCUAMu.Unlock()

	if evicted != nil {
		evicted.Close()
	}
	return created, nil
}

func (s *Server) closeMCPCUA() {
	s.mcpCUAMu.Lock()
	servers := make([]*mcpserver.Server, 0, len(s.mcpCUAServers))
	for _, srv := range s.mcpCUAServers {
		servers = append(servers, srv)
	}
	s.mcpCUAServers = nil
	s.mcpCUAOrder = nil
	s.mcpCUAMu.Unlock()

	for _, srv := range servers {
		srv.Close()
	}
}

// handleMCPCUA executes an allowlisted desktop, macOS browser page reader, or
// mobile MCP tool directly on the unsandboxed host for `gbx mcp-server` clients
// (zero LLM / provider calls).
func (s *Server) handleMCPCUA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.closing.Load() {
		writeError(w, http.StatusServiceUnavailable, ErrClosing.Error())
		return
	}
	if !s.computerUse {
		writeError(w, http.StatusServiceUnavailable, "computer-use forwarding is disabled on this gbx serve instance (--no-computer-use)")
		return
	}

	var req mcpbridge.CUAToolRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	toolName := strings.TrimSpace(req.Tool)
	if !mcpserver.IsComputerUseTool(toolName) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("tool %q is not an allowlisted computer-use tool", toolName))
		return
	}

	effectiveBgOnly := s.computerUseBackgroundOnly || req.BackgroundOnly
	effectiveAllowed, err := intersectAllowedApps(s.allowedApps, req.AllowedApps)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}

	if s.mcpCUASem != nil {
		select {
		case s.mcpCUASem <- struct{}{}:
			defer func() { <-s.mcpCUASem }()
		case <-r.Context().Done():
			return
		}
	}
	if s.closing.Load() {
		writeError(w, http.StatusServiceUnavailable, ErrClosing.Error())
		return
	}
	if s.presence != nil {
		release := s.presence.acquireLease()
		defer release()
	}

	cuaSrv, err := s.getOrCreateMCPCUAServer(effectiveBgOnly, effectiveAllowed)
	if err != nil {
		if errors.Is(err, ErrClosing) {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	res, err := cuaSrv.InvokeComputerUseTool(r.Context(), toolName, req.Arguments)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
