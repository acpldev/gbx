package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/acpldev/gbx/internal/mcpbridge"
)

// serveBridge manages explicit opt-in forwarding from `gbx mcp-server` to a
// running host `gbx serve` instance (loopback HTTP via --serve-url +
// --serve-token, or explicit Unix socket via --serve-socket). Forwarding is
// never auto-discovered so local or sandboxed MCP servers stay strictly within
// their own execution boundary unless explicitly configured by the user.
type serveBridge struct {
	mu             sync.Mutex
	explicitClient *mcpbridge.RemoteClient
}

func newServeBridge(cfg Config) (*serveBridge, error) {
	serveURL := strings.TrimSpace(cfg.ServeURL)
	serveSock := strings.TrimSpace(cfg.ServeSocket)
	serveToken := strings.TrimSpace(cfg.ServeToken)
	if serveURL != "" && serveSock != "" {
		return nil, errors.New("--serve-url cannot be combined with --serve-socket")
	}

	var explicitClient *mcpbridge.RemoteClient
	if serveURL != "" {
		c, err := mcpbridge.NewRemoteHTTPClient(serveURL, serveToken)
		if err != nil {
			return nil, err
		}
		explicitClient = c
	} else if serveSock != "" {
		c, err := mcpbridge.NewRemoteUnixClient(serveSock, serveToken)
		if err != nil {
			return nil, err
		}
		explicitClient = c
	}
	if explicitClient == nil {
		return nil, nil
	}
	return &serveBridge{
		explicitClient: explicitClient,
	}, nil
}

func (b *serveBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	explicit := b.explicitClient
	b.explicitClient = nil
	b.mu.Unlock()
	if explicit != nil {
		explicit.Close()
	}
}

func (b *serveBridge) explicit() *mcpbridge.RemoteClient {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.explicitClient
}

// selectForExec returns the explicitly configured remote client for
// provider-free `run_command` forwarding when it advertises `mcpExec`.
// Unreachable or unauthorized endpoints fail closed with an error.
func (b *serveBridge) selectForExec(ctx context.Context) (*mcpbridge.RemoteClient, error) {
	explicit := b.explicit()
	if explicit == nil {
		return nil, nil
	}
	if err := explicit.ProbeExec(ctx); err != nil {
		return nil, fmt.Errorf("configured gbx serve bridge (%s) is unreachable: %w", explicit.Endpoint(), err)
	}
	return explicit, nil
}

// selectForCUA returns the explicitly configured remote client for
// provider-free desktop/browser/mobile (`ui_*`, `browser_read_page`, `mobile_*`)
// forwarding when it advertises `mcpCUA`. Unreachable or `--no-computer-use`
// endpoints fail closed with an error.
func (b *serveBridge) selectForCUA(ctx context.Context) (*mcpbridge.RemoteClient, error) {
	explicit := b.explicit()
	if explicit == nil {
		return nil, nil
	}
	if err := explicit.ProbeCUA(ctx); err != nil {
		return nil, fmt.Errorf("configured gbx serve bridge (%s) cannot serve computer-use tools: %w", explicit.Endpoint(), err)
	}
	return explicit, nil
}
