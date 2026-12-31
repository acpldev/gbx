package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/acpldev/gbx/internal/mcpserver"
)

type httpFakeCUABackend struct {
	mu      sync.Mutex
	onCall  func(ctx context.Context, op string, params map[string]any) (json.RawMessage, error)
	callCnt int
}

func (f *httpFakeCUABackend) Call(ctx context.Context, op string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.callCnt++
	hook := f.onCall
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, op, params)
	}
	if op == "list_windows" {
		return json.RawMessage(`{"windows":[{"window_id":101,"app":"Notes","title":"Scratch","pid":42}]}`), nil
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func (f *httpFakeCUABackend) Close() error { return nil }

func newTestHTTPMCPServer(t *testing.T, cua *httpFakeCUABackend) *mcpserver.Server {
	t.Helper()
	if cua == nil {
		cua = &httpFakeCUABackend{}
	}
	srv, err := mcpserver.New(mcpserver.Config{
		LockWorkspaces:       true,
		ComputerUseOnly:      true,
		ComputerUseOnlySet:   true,
		EnableComputerUse:    true,
		EnableComputerUseSet: true,
		CUABackend:           cua,
		Version:              "test-http",
		Quiet:                true,
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPHandlerStreamableMCPProtocol(t *testing.T) {
	srv := newTestHTTPMCPServer(t, nil)
	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	client := ts.Client()
	doPost := func(body string, sessionID string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. GET returns 405 with Allow: POST, DELETE.
	getResp, err := client.Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed || getResp.Header.Get("Allow") != "POST, DELETE" {
		t.Fatalf("GET status=%d Allow=%q, want 405 POST, DELETE", getResp.StatusCode, getResp.Header.Get("Allow"))
	}

	// Unsupported PUT also returns 405.
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL, nil)
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("PUT status=%d, want 405", putResp.StatusCode)
	}

	// 2. initialize generates Mcp-Session-Id and returns 200 JSON.
	initResp := doPost(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`, "")
	sessionID := initResp.Header.Get("Mcp-Session-Id")
	var initBody struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.NewDecoder(initResp.Body).Decode(&initBody); err != nil {
		initResp.Body.Close()
		t.Fatalf("decode initialize: %v", err)
	}
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || !strings.HasPrefix(initResp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("initialize status=%d content-type=%q", initResp.StatusCode, initResp.Header.Get("Content-Type"))
	}
	if sessionID == "" {
		t.Fatal("expected non-empty Mcp-Session-Id header from initialize")
	}
	if initBody.Result.ProtocolVersion != "2025-03-26" || initBody.Result.ServerInfo.Name != "gbx" {
		t.Fatalf("unexpected initialize result: %+v", initBody)
	}

	// 3. Notification returns 202 Accepted with empty body.
	notifResp := doPost(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, sessionID)
	notifBytes, _ := io.ReadAll(notifResp.Body)
	notifResp.Body.Close()
	if notifResp.StatusCode != http.StatusAccepted || len(notifBytes) != 0 {
		t.Fatalf("notification status=%d body=%q, want 202 empty", notifResp.StatusCode, notifBytes)
	}

	// 4. tools/list returns ComputerUseOnly tools (no coding tools).
	listResp := doPost(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`, sessionID)
	var listBody struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listBody); err != nil {
		listResp.Body.Close()
		t.Fatalf("decode tools/list: %v", err)
	}
	listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK || len(listBody.Result.Tools) == 0 {
		t.Fatalf("tools/list status=%d tools=%+v", listResp.StatusCode, listBody.Result.Tools)
	}
	foundUIList := false
	for _, tool := range listBody.Result.Tools {
		if tool.Name == "ui_list_windows" {
			foundUIList = true
		}
		if tool.Name == "edit_file" || tool.Name == "run_command" {
			t.Fatalf("unexpected coding tool %q in ComputerUseOnly HTTP handler", tool.Name)
		}
	}
	if !foundUIList {
		t.Fatalf("expected ui_list_windows in tools/list: %+v", listBody.Result.Tools)
	}

	// 5. tools/call invokes tool through shared dispatcher.
	callResp := doPost(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ui_list_windows","arguments":{}}}`, sessionID)
	var callBody struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.NewDecoder(callResp.Body).Decode(&callBody); err != nil {
		callResp.Body.Close()
		t.Fatalf("decode tools/call: %v", err)
	}
	callResp.Body.Close()
	if callResp.StatusCode != http.StatusOK || callBody.Result.IsError || len(callBody.Result.Content) == 0 || !strings.Contains(callBody.Result.Content[0].Text, "Notes") {
		t.Fatalf("unexpected tools/call response: status=%d body=%+v", callResp.StatusCode, callBody)
	}

	// 6. Batch array (mixed request + notification) returns 200 JSON array with 1 response.
	batchResp := doPost(`[{"jsonrpc":"2.0","id":10,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"}]`, sessionID)
	var batchOut []map[string]any
	if err := json.NewDecoder(batchResp.Body).Decode(&batchOut); err != nil {
		batchResp.Body.Close()
		t.Fatalf("decode batch: %v", err)
	}
	batchResp.Body.Close()
	if batchResp.StatusCode != http.StatusOK || len(batchOut) != 1 {
		t.Fatalf("batch status=%d out=%+v", batchResp.StatusCode, batchOut)
	}

	// Notification-only batch returns 202 Accepted.
	batchNotifResp := doPost(`[{"jsonrpc":"2.0","method":"notifications/initialized"}]`, sessionID)
	batchNotifResp.Body.Close()
	if batchNotifResp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification-only batch status=%d, want 202", batchNotifResp.StatusCode)
	}

	// 7. Oversized body (> 4 MiB) returns 413 Request Entity Too Large.
	oversized := bytes.Repeat([]byte("a"), (4<<20)+1024)
	bigReq, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewReader(oversized))
	bigResp, err := client.Do(bigReq)
	if err != nil {
		t.Fatal(err)
	}
	bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d, want 413", bigResp.StatusCode)
	}

	// 8. DELETE cleans up session (204) and subsequent request with deleted session gets 404.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL, nil)
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE status=%d, want 204", delResp.StatusCode)
	}

	staleResp := doPost(`{"jsonrpc":"2.0","id":99,"method":"ping"}`, sessionID)
	staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusNotFound {
		t.Fatalf("post after DELETE status=%d, want 404", staleResp.StatusCode)
	}
}

func TestHTTPHandlerConcurrentCalls(t *testing.T) {
	srv := newTestHTTPMCPServer(t, nil)
	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	sessionIDs := make(chan string, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			client := ts.Client()
			req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
				fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{}}}`, id+1),
			))
			resp, err := client.Do(req)
			if err != nil {
				errs <- err
				return
			}
			sid := resp.Header.Get("Mcp-Session-Id")
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || sid == "" {
				errs <- fmt.Errorf("worker %d init status=%d sid=%q", id, resp.StatusCode, sid)
				return
			}
			sessionIDs <- sid

			callReq, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(
				fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"ui_list_windows","arguments":{}}}`, id+100),
			))
			callReq.Header.Set("Mcp-Session-Id", sid)
			callResp, err := client.Do(callReq)
			if err != nil {
				errs <- err
				return
			}
			raw, _ := io.ReadAll(callResp.Body)
			callResp.Body.Close()
			if callResp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Notes") {
				errs <- fmt.Errorf("worker %d tools/call status=%d body=%s", id, callResp.StatusCode, raw)
				return
			}

			delReq, _ := http.NewRequest(http.MethodDelete, ts.URL, nil)
			delReq.Header.Set("Mcp-Session-Id", sid)
			delResp, err := client.Do(delReq)
			if err != nil {
				errs <- err
				return
			}
			delResp.Body.Close()
			if delResp.StatusCode != http.StatusNoContent {
				errs <- fmt.Errorf("worker %d DELETE status=%d", id, delResp.StatusCode)
			}
		}(i)
	}

	wg.Wait()
	close(errs)
	close(sessionIDs)

	for err := range errs {
		t.Fatal(err)
	}
	seen := make(map[string]struct{}, workers)
	for sid := range sessionIDs {
		if _, dup := seen[sid]; dup {
			t.Fatalf("duplicate Mcp-Session-Id %q", sid)
		}
		seen[sid] = struct{}{}
	}
	if len(seen) != workers {
		t.Fatalf("unique sessions = %d, want %d", len(seen), workers)
	}
}

func TestHTTPHandlerInFlightCancellation(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	cua := &httpFakeCUABackend{
		onCall: func(ctx context.Context, op string, _ map[string]any) (json.RawMessage, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return nil, ctx.Err()
		},
	}
	srv := newTestHTTPMCPServer(t, cua)
	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	client := ts.Client()
	initReq, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	initResp, err := client.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	sid := initResp.Header.Get("Mcp-Session-Id")
	initResp.Body.Close()

	done := make(chan *http.Response, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"ui_list_windows","arguments":{}}}`))
		req.Header.Set("Mcp-Session-Id", sid)
		resp, _ := client.Do(req)
		done <- resp
	}()

	<-started
	cancelReq, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":42}}`))
	cancelReq.Header.Set("Mcp-Session-Id", sid)
	cancelResp, err := client.Do(cancelReq)
	if err != nil {
		t.Fatal(err)
	}
	cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel status=%d, want 202", cancelResp.StatusCode)
	}

	<-canceled
	callResp := <-done
	if callResp != nil {
		callResp.Body.Close()
	}
}
