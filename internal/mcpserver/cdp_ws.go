package mcpserver

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsMagicGUID        = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxCDPWSFrameBytes = 32 << 20 // 32 MiB cap for large DOM / screenshot payloads
)

// validateLoopbackCDPURL parses and normalizes a local Chrome DevTools Protocol
// URL (http://, https://, ws://, or wss://) and enforces that its host resolves
// strictly to loopback (127.0.0.1, ::1, or localhost).
func validateLoopbackCDPURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("cdp_url must not be empty")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid cdp_url %q: %w", raw, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
	case "https", "wss":
		return nil, fmt.Errorf("cdp_url %q uses TLS scheme %q; local CDP only supports loopback http:// or ws://", raw, u.Scheme)
	default:
		return nil, fmt.Errorf("invalid cdp_url %q: unsupported scheme %q (expected http:// or ws://)", raw, u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return nil, fmt.Errorf("invalid cdp_url %q: missing host", raw)
	}
	if !isLoopbackCDPHost(host) {
		return nil, fmt.Errorf("cdp_url %q rejected: only loopback hosts (127.0.0.1, localhost, ::1) are allowed for local CDP", raw)
	}
	if u.Port() == "" {
		return nil, fmt.Errorf("invalid cdp_url %q: explicit port is required (e.g. http://127.0.0.1:9222)", raw)
	}
	return u, nil
}

func isLoopbackCDPHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// cdpWSConn is a minimal, zero-dependency RFC 6455 WebSocket client tailored for
// local Chrome DevTools Protocol JSON-RPC traffic over loopback TCP.
type cdpWSConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	closeMu sync.Mutex
	closed  bool
}

func dialCDPWebSocket(ctx context.Context, rawURL string) (*cdpWSConn, error) {
	u, err := validateLoopbackCDPURL(rawURL)
	if err != nil {
		return nil, err
	}
	if strings.ToLower(u.Scheme) != "ws" {
		return nil, fmt.Errorf("expected ws:// URL for CDP WebSocket, got %q", rawURL)
	}

	dialer := &net.Dialer{Timeout: 8 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, fmt.Errorf("dial CDP WebSocket %s: %w", u.Host, err)
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	var keyRaw [16]byte
	if _, err := io.ReadFull(rand.Reader, keyRaw[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("generate WebSocket key: %w", err)
	}
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])

	reqPath := u.RequestURI()
	if reqPath == "" {
		reqPath = "/"
	}
	var reqBuf strings.Builder
	fmt.Fprintf(&reqBuf, "GET %s HTTP/1.1\r\n", reqPath)
	fmt.Fprintf(&reqBuf, "Host: %s\r\n", u.Host)
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&reqBuf, "Sec-WebSocket-Key: %s\r\n", wsKey)
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	reqBuf.WriteString("\r\n")

	if _, err := io.WriteString(conn, reqBuf.String()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write CDP WebSocket upgrade request: %w", err)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read CDP WebSocket upgrade response: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("CDP WebSocket upgrade failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	expectedAccept := computeWSAccept(wsKey)
	if got := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); got != expectedAccept {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("CDP WebSocket upgrade returned invalid Sec-WebSocket-Accept")
	}

	// Clear handshake deadline for long-lived CDP session reads/writes.
	_ = conn.SetDeadline(time.Time{})
	return &cdpWSConn{conn: conn, br: br}, nil
}

func computeWSAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsMagicGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func (c *cdpWSConn) WriteText(payload []byte) error {
	return c.writeFrame(0x1, payload)
}

func (c *cdpWSConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.isClosed() {
		return net.ErrClosed
	}

	var maskKey [4]byte
	if _, err := io.ReadFull(rand.Reader, maskKey[:]); err != nil {
		return err
	}

	n := len(payload)
	header := make([]byte, 0, 14)
	header = append(header, 0x80|(opcode&0x0F))
	switch {
	case n < 126:
		header = append(header, 0x80|byte(n))
	case n <= 0xFFFF:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		var lenBuf [8]byte
		binary.BigEndian.PutUint64(lenBuf[:], uint64(n))
		header = append(header, 0x80|127)
		header = append(header, lenBuf[:]...)
	}
	header = append(header, maskKey[:]...)

	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ maskKey[i&3]
	}

	if _, err := c.conn.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.conn.Write(masked); err != nil {
			return err
		}
	}
	return nil
}

// ReadText reads the next complete text message (reassembling fragmented frames
// and responding automatically to Ping control frames).
func (c *cdpWSConn) ReadText() ([]byte, error) {
	var assembled []byte
	inFragment := false

	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case 0x8: // Close
			_ = c.writeFrame(0x8, nil)
			return nil, io.EOF
		case 0x9: // Ping
			_ = c.writeFrame(0xA, payload)
			continue
		case 0xA: // Pong
			continue
		case 0x1, 0x2: // Text or Binary
			if fin && !inFragment {
				return payload, nil
			}
			inFragment = true
			assembled = append(assembled[:0], payload...)
			if len(assembled) > maxCDPWSFrameBytes {
				return nil, fmt.Errorf("CDP WebSocket message exceeded %d bytes", maxCDPWSFrameBytes)
			}
			if fin {
				return assembled, nil
			}
		case 0x0: // Continuation
			if !inFragment {
				return nil, errors.New("unexpected WebSocket continuation frame")
			}
			if len(assembled)+len(payload) > maxCDPWSFrameBytes {
				return nil, fmt.Errorf("CDP WebSocket fragmented message exceeded %d bytes", maxCDPWSFrameBytes)
			}
			assembled = append(assembled, payload...)
			if fin {
				return assembled, nil
			}
		default:
			return nil, fmt.Errorf("unsupported WebSocket opcode 0x%x", opcode)
		}
	}
}

func (c *cdpWSConn) readFrame() (bool, byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin := (hdr[0] & 0x80) != 0
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > maxCDPWSFrameBytes {
		return false, 0, nil, fmt.Errorf("CDP WebSocket frame too large (%d bytes)", length)
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}

	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i&3]
			}
		}
	}
	return fin, opcode, payload, nil
}

func (c *cdpWSConn) isClosed() bool {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	return c.closed
}

func (c *cdpWSConn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	return c.conn.Close()
}
