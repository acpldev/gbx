package mcpserver

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// testWSConn is a minimal RFC 6455 server-side connection used in unit tests.
type testWSConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
}

func upgradeTestWS(w http.ResponseWriter, r *http.Request) (*testWSConn, error) {
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, fmt.Errorf("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return nil, fmt.Errorf("hijack unsupported")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + computeWSAccept(key) + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &testWSConn{conn: conn, br: rw.Reader}, nil
}

func (s *testWSConn) ReadFrame() (opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(s.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(s.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(s.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(s.br, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload = make([]byte, int(length))
	if length > 0 {
		if _, err = io.ReadFull(s.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i&3]
			}
		}
	}
	return opcode, payload, nil
}

func (s *testWSConn) WriteRawFrame(fin bool, opcode byte, payload []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	hdr := []byte{b0}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, 127)
		hdr = append(hdr, ext[:]...)
	}
	if _, err := s.conn.Write(hdr); err != nil {
		return err
	}
	if n > 0 {
		if _, err := s.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (s *testWSConn) WriteText(msg []byte) error {
	return s.WriteRawFrame(true, 0x1, msg)
}

func (s *testWSConn) Close() error {
	return s.conn.Close()
}

func TestValidateLoopbackCDPURL(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:9222",
		"127.0.0.1:9222",
		"http://localhost:9222",
		"ws://127.0.0.1:9222/devtools/browser/abc",
		"ws://[::1]:9222/devtools/page/1",
	}
	for _, raw := range valid {
		if _, err := validateLoopbackCDPURL(raw); err != nil {
			t.Fatalf("expected valid loopback URL %q, got err: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"http://example.com:9222",
		"http://10.0.0.5:9222",
		"ws://192.168.1.2:9222/devtools/browser/x",
		"https://127.0.0.1:9222",
		"wss://127.0.0.1:9222/devtools/browser/x",
		"http://127.0.0.1",
		"ftp://127.0.0.1:9222",
	}
	for _, raw := range invalid {
		if _, err := validateLoopbackCDPURL(raw); err == nil {
			t.Fatalf("expected rejection for invalid/non-loopback URL %q", raw)
		}
	}
}

func TestCDPWebSocketFramingPingFragmentationAndClose(t *testing.T) {
	pongCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgradeTestWS(w, r)
		if err != nil {
			return
		}
		defer ws.Close()

		// 1. Send server Ping -> client should reply with Pong transparently.
		_ = ws.WriteRawFrame(true, 0x9, []byte("ping-1"))
		// 2. Send fragmented text message in 3 chunks.
		_ = ws.WriteRawFrame(false, 0x1, []byte("hello-"))
		_ = ws.WriteRawFrame(false, 0x0, []byte("fragmented-"))
		_ = ws.WriteRawFrame(true, 0x0, []byte("world"))
		// 3. Send large 70KB message (tests 64-bit extended length framing).
		big := strings.Repeat("Z", 70000)
		_ = ws.WriteText([]byte(big))

		// Echo client messages until client asks for close.
		for {
			op, payload, err := ws.ReadFrame()
			if err != nil {
				return
			}
			switch op {
			case 0xA: // Pong
				select {
				case pongCh <- string(payload):
				default:
				}
			case 0x1:
				if string(payload) == "please-close" {
					_ = ws.WriteRawFrame(true, 0x8, nil)
					return
				}
				_ = ws.WriteText(payload)
			case 0x8:
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := dialCDPWebSocket(ctx, wsURL)
	if err != nil {
		t.Fatalf("dialCDPWebSocket failed: %v", err)
	}
	defer client.Close()

	msg1, err := client.ReadText()
	if err != nil || string(msg1) != "hello-fragmented-world" {
		t.Fatalf("expected fragmented reassembly, got %q err=%v", string(msg1), err)
	}

	select {
	case p := <-pongCh:
		if p != "ping-1" {
			t.Fatalf("unexpected pong payload: %q", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive Pong reply for server Ping")
	}

	msg2, err := client.ReadText()
	if err != nil || len(msg2) != 70000 {
		t.Fatalf("expected 70000-byte payload, got len=%d err=%v", len(msg2), err)
	}

	// Test 16-bit client write (5000 bytes).
	medium := strings.Repeat("M", 5000)
	if err := client.WriteText([]byte(medium)); err != nil {
		t.Fatalf("WriteText medium failed: %v", err)
	}
	echoed, err := client.ReadText()
	if err != nil || string(echoed) != medium {
		t.Fatalf("echo mismatch: len=%d err=%v", len(echoed), err)
	}

	// Request clean close.
	if err := client.WriteText([]byte("please-close")); err != nil {
		t.Fatalf("WriteText close trigger failed: %v", err)
	}
	if _, err := client.ReadText(); err != io.EOF {
		t.Fatalf("expected io.EOF after server Close frame, got %v", err)
	}
}
