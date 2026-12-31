package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/mcpbridge"
)

const cuaForwardTimeout = 90 * time.Second

// IsComputerUseTool reports whether name is one of the 12 desktop, browser
// automation (AppleScript + native CDP), or mobile computer-use tools eligible
// for forwarding to an unsandboxed host `gbx serve` instance.
func IsComputerUseTool(name string) bool {
	switch strings.TrimSpace(name) {
	case "ui_list_windows", "ui_inspect", "ui_screenshot", "ui_act",
		"browser_read_page", "browser_eval", "browser_tab", "browser_cdp",
		"mobile_list_devices", "mobile_inspect", "mobile_screenshot", "mobile_act":
		return true
	default:
		return false
	}
}

// Close shuts down background helper processes, bridge clients, and async logs
// owned by Server. Safe to call more than once.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeCUA()
	s.closeServeBridge()
	s.closeLogger()
}

// InvokeComputerUseTool executes one allowlisted desktop/browser/mobile tool
// directly in-process (used by `gbx serve`'s POST /api/mcp/cua bridge).
func (s *Server) InvokeComputerUseTool(ctx context.Context, name string, raw json.RawMessage) (mcpbridge.CUAToolResponse, error) {
	if !IsComputerUseTool(name) {
		return mcpbridge.CUAToolResponse{}, fmt.Errorf("tool %q is not a computer-use tool", name)
	}
	if !s.hasTool(name) {
		return mcpbridge.CUAToolResponse{}, fmt.Errorf("computer-use tool %q is not enabled", name)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	out, err := s.invokeLocalTool(ctx, name, raw)
	if err != nil {
		return mcpbridge.CUAToolResponse{}, err
	}
	resp := mcpbridge.CUAToolResponse{Text: out.Text}
	if len(out.Images) > 0 {
		resp.Images = make([]mcpbridge.CUAToolImage, 0, len(out.Images))
		for _, img := range out.Images {
			resp.Images = append(resp.Images, mcpbridge.CUAToolImage{
				Data:     img.Data,
				MimeType: img.MimeType,
			})
		}
	}
	return resp, nil
}

func (s *Server) shouldForwardCUA() bool {
	return s.serveBridge != nil && s.serveBridge.explicit() != nil
}

func (s *Server) tryForwardCUATool(ctx context.Context, name string, args json.RawMessage) (toolOutput, bool, error) {
	if !IsComputerUseTool(name) || !s.shouldForwardCUA() {
		return toolOutput{}, false, nil
	}
	remote, err := s.serveBridge.selectForCUA(ctx)
	if err != nil {
		return toolOutput{}, true, err
	}
	if remote == nil {
		return toolOutput{}, false, nil
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	callCtx, cancel := context.WithTimeout(ctx, cuaForwardTimeout)
	defer cancel()
	resp, err := remote.InvokeCUATool(callCtx, mcpbridge.CUAToolRequest{
		Tool:           name,
		Arguments:      args,
		AllowedApps:    append([]string(nil), s.allowedApps...),
		BackgroundOnly: s.backgroundOnly,
	})
	if err != nil {
		return toolOutput{}, true, err
	}
	out := toolOutput{Text: resp.Text}
	if len(resp.Images) > 0 {
		out.Images = make([]imageContent, 0, len(resp.Images))
		for _, img := range resp.Images {
			out.Images = append(out.Images, imageContent{
				Data:     img.Data,
				MimeType: img.MimeType,
			})
		}
	}
	return out, true, nil
}
