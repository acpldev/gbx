package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	maxHTTPMCPBodyBytes      = 4 << 20 // 4 MiB bound per HTTP JSON-RPC request
	maxHTTPMCPSessions       = 1024
	mcpSessionHeader         = "Mcp-Session-Id"
	mcpProtocolVersionHeader = "MCP-Protocol-Version"
)

type httpMCPSession struct {
	protocolVersion string
}

type httpMCPHandler struct {
	server *Server

	mu         sync.RWMutex
	sessions   map[string]httpMCPSession
	order      []string
	inFlightMu sync.Mutex
	inFlight   map[string]context.CancelFunc
}

// HTTPHandler returns an http.Handler implementing MCP Streamable HTTP
// (2025-03-26) directly over s's existing JSON-RPC tool dispatcher.
func (s *Server) HTTPHandler() http.Handler {
	return &httpMCPHandler{
		server:   s,
		sessions: make(map[string]httpMCPSession),
		inFlight: make(map[string]context.CancelFunc),
	}
}

func (h *httpMCPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.server == nil {
		writeHTTPMCPJSON(w, http.StatusServiceUnavailable, rpcErrorMessage(json.RawMessage("null"), -32603, "MCP server unavailable"))
		return
	}
	switch r.Method {
	case http.MethodPost:
		h.handlePost(w, r)
	case http.MethodDelete:
		h.handleDelete(w, r)
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *httpMCPHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.Header.Get(mcpSessionHeader))
	if sessionID != "" {
		h.deleteSession(sessionID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *httpMCPHandler) handlePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHTTPMCPBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeHTTPMCPJSON(w, http.StatusRequestEntityTooLarge, rpcErrorMessage(json.RawMessage("null"), -32600, "request body exceeds maximum size"))
			return
		}
		writeHTTPMCPJSON(w, http.StatusBadRequest, rpcErrorMessage(json.RawMessage("null"), -32700, "read request body: "+err.Error()))
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeHTTPMCPJSON(w, http.StatusBadRequest, rpcErrorMessage(json.RawMessage("null"), -32700, "parse error: empty body"))
		return
	}

	reqSessionID := strings.TrimSpace(r.Header.Get(mcpSessionHeader))
	headerProtoVer := strings.TrimSpace(r.Header.Get(mcpProtocolVersionHeader))

	if trimmed[0] == '[' {
		h.handleBatch(w, r.Context(), trimmed, reqSessionID, headerProtoVer)
		return
	}

	var msg rpcMessage
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		writeHTTPMCPJSON(w, http.StatusBadRequest, rpcErrorMessage(json.RawMessage("null"), -32700, "parse error: "+err.Error()))
		return
	}

	sessionProtoVer := headerProtoVer
	if reqSessionID != "" && msg.Method != "initialize" {
		sess, ok := h.lookupSession(reqSessionID)
		if !ok {
			writeHTTPMCPJSON(w, http.StatusNotFound, rpcErrorMessage(idOrNull(msg.ID), -32001, "unknown or expired MCP session"))
			return
		}
		if sess.protocolVersion != "" {
			sessionProtoVer = sess.protocolVersion
		}
	}

	resp, negotiatedVer, isResponse := h.executeMessage(r.Context(), msg, reqSessionID, sessionProtoVer)
	if !isResponse {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if msg.Method == "initialize" && resp.Error == nil {
		sid, err := h.createSession(negotiatedVer)
		if err != nil {
			writeHTTPMCPJSON(w, http.StatusInternalServerError, rpcErrorMessage(idOrNull(msg.ID), -32603, "create MCP session: "+err.Error()))
			return
		}
		w.Header().Set(mcpSessionHeader, sid)
		if negotiatedVer != "" {
			w.Header().Set(mcpProtocolVersionHeader, negotiatedVer)
		}
	}
	writeHTTPMCPJSON(w, http.StatusOK, resp)
}

func (h *httpMCPHandler) handleBatch(w http.ResponseWriter, ctx context.Context, payload []byte, reqSessionID, headerProtoVer string) {
	var rawItems []json.RawMessage
	if err := json.Unmarshal(payload, &rawItems); err != nil {
		writeHTTPMCPJSON(w, http.StatusBadRequest, rpcErrorMessage(json.RawMessage("null"), -32700, "parse error: "+err.Error()))
		return
	}
	if len(rawItems) == 0 {
		writeHTTPMCPJSON(w, http.StatusBadRequest, rpcErrorMessage(json.RawMessage("null"), -32600, "invalid request: empty batch"))
		return
	}

	sessionProtoVer := headerProtoVer
	hasNonInit := false
	parsed := make([]rpcMessage, len(rawItems))
	valid := make([]bool, len(rawItems))
	for i, raw := range rawItems {
		if err := json.Unmarshal(raw, &parsed[i]); err == nil {
			valid[i] = true
			if parsed[i].Method != "initialize" {
				hasNonInit = true
			}
		}
	}
	if reqSessionID != "" && hasNonInit {
		sess, ok := h.lookupSession(reqSessionID)
		if !ok {
			writeHTTPMCPJSON(w, http.StatusNotFound, rpcErrorMessage(json.RawMessage("null"), -32001, "unknown or expired MCP session"))
			return
		}
		if sess.protocolVersion != "" {
			sessionProtoVer = sess.protocolVersion
		}
	}

	responses := make([]rpcMessage, 0, len(rawItems))
	var createdSessionID string
	var createdProtoVer string
	for i := range rawItems {
		if !valid[i] {
			responses = append(responses, rpcErrorMessage(json.RawMessage("null"), -32600, "invalid JSON-RPC batch item"))
			continue
		}
		msg := parsed[i]
		resp, negotiatedVer, isResponse := h.executeMessage(ctx, msg, reqSessionID, sessionProtoVer)
		if !isResponse {
			continue
		}
		if msg.Method == "initialize" && resp.Error == nil && createdSessionID == "" {
			sid, err := h.createSession(negotiatedVer)
			if err != nil {
				responses = append(responses, rpcErrorMessage(idOrNull(msg.ID), -32603, "create MCP session: "+err.Error()))
				continue
			}
			createdSessionID = sid
			createdProtoVer = negotiatedVer
			sessionProtoVer = negotiatedVer
		}
		responses = append(responses, resp)
	}

	if createdSessionID != "" {
		w.Header().Set(mcpSessionHeader, createdSessionID)
		if createdProtoVer != "" {
			w.Header().Set(mcpProtocolVersionHeader, createdProtoVer)
		}
	}
	if len(responses) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeHTTPMCPJSON(w, http.StatusOK, responses)
}

func (h *httpMCPHandler) executeMessage(ctx context.Context, msg rpcMessage, sessionID, protoVer string) (rpcMessage, string, bool) {
	// Client response to a server-initiated request (accepted, no body).
	if msg.Method == "" && len(msg.ID) > 0 {
		return rpcMessage{}, "", false
	}
	// Notification (no ID or null ID).
	if len(msg.ID) == 0 || bytes.Equal(bytes.TrimSpace(msg.ID), []byte("null")) {
		if msg.Method == "" {
			return rpcErrorMessage(json.RawMessage("null"), -32600, "invalid request: missing method"), "", true
		}
		h.handleHTTPNotification(msg, sessionID)
		return rpcMessage{}, "", false
	}

	idCopy := append(json.RawMessage(nil), msg.ID...)
	reqCtx := ctx
	var reqCancel context.CancelFunc
	flightKey := ""
	if msg.Method == "tools/call" {
		if idKey := normalizeIDKey(idCopy); idKey != "" {
			flightKey = sessionID + "\x00" + idKey
			reqCtx, reqCancel = context.WithCancel(ctx)
			h.inFlightMu.Lock()
			h.inFlight[flightKey] = reqCancel
			h.inFlightMu.Unlock()
		}
	}
	if reqCancel != nil {
		defer func() {
			reqCancel()
			h.inFlightMu.Lock()
			delete(h.inFlight, flightKey)
			h.inFlightMu.Unlock()
		}()
	}

	resp, negotiatedVer := h.server.processRequest(reqCtx, idCopy, msg.Method, msg.Params, requestOptions{
		bidirectional:   false,
		emitProgress:    false,
		protocolVersion: protoVer,
	})
	return resp, negotiatedVer, true
}

func (h *httpMCPHandler) handleHTTPNotification(msg rpcMessage, sessionID string) {
	switch msg.Method {
	case "notifications/initialized", "initialized":
		h.server.initialized.Store(true)
		h.server.markInitialRootsDone()
	case "notifications/cancelled":
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(msg.Params, &params) == nil {
			if idKey := normalizeIDKey(params.RequestID); idKey != "" {
				flightKey := sessionID + "\x00" + idKey
				h.inFlightMu.Lock()
				cancel, ok := h.inFlight[flightKey]
				h.inFlightMu.Unlock()
				if ok {
					cancel()
				}
			}
		}
	}
}

func (h *httpMCPHandler) createSession(protoVer string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	sid := hex.EncodeToString(raw)

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.order) >= maxHTTPMCPSessions {
		oldest := h.order[0]
		h.order = h.order[1:]
		delete(h.sessions, oldest)
	}
	h.sessions[sid] = httpMCPSession{protocolVersion: protoVer}
	h.order = append(h.order, sid)
	return sid, nil
}

func (h *httpMCPHandler) lookupSession(sessionID string) (httpMCPSession, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sess, ok := h.sessions[sessionID]
	return sess, ok
}

func (h *httpMCPHandler) deleteSession(sessionID string) {
	h.mu.Lock()
	delete(h.sessions, sessionID)
	for i, existing := range h.order {
		if existing == sessionID {
			h.order = append(h.order[:i], h.order[i+1:]...)
			break
		}
	}
	h.mu.Unlock()

	prefix := sessionID + "\x00"
	h.inFlightMu.Lock()
	for k, cancel := range h.inFlight {
		if strings.HasPrefix(k, prefix) {
			cancel()
			delete(h.inFlight, k)
		}
	}
	h.inFlightMu.Unlock()
}

func idOrNull(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage("null")
	}
	return append(json.RawMessage(nil), raw...)
}

func writeHTTPMCPJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
