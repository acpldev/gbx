package webui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/acpldev/gbx/internal/mcpbridge"
	"github.com/acpldev/gbx/internal/paths"
)

func (s *Server) initMCPBridge(cfg Config) {
	s.mcpWorktreeRootFunc = func() (string, error) {
		if strings.TrimSpace(cfg.MCPWorktreeDir) != "" {
			return filepath.Abs(strings.TrimSpace(cfg.MCPWorktreeDir))
		}
		if strings.TrimSpace(cfg.StoreRoot) != "" {
			return filepath.Abs(strings.TrimSpace(cfg.StoreRoot))
		}
		return paths.ServeDir()
	}
}

func (s *Server) validateMCPWorkspace(rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", errors.New("workspace_path is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve workspace_path: %w", err)
	}
	clean := filepath.Clean(abs)
	if clean == filepath.Dir(clean) {
		return "", fmt.Errorf("refusing to run command directly in filesystem root %q", clean)
	}
	if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
		if filepath.Clean(home) == clean {
			return "", fmt.Errorf("refusing to run command directly in home directory %q", clean)
		}
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("workspace_path %q: %w", clean, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace_path %q is not a directory", clean)
	}
	realTarget, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve workspace_path %q: %w", clean, err)
	}

	if s.workspaces != nil && s.workspaces.isLocked() {
		if !s.workspaceAllowedLocked(realTarget) {
			return "", ErrWorkspaceNotServed
		}
	}
	return clean, nil
}

func pathWithinDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (s *Server) workspaceAllowedLocked(realTarget string) bool {
	if s.workspaces == nil {
		return false
	}
	var wtBase string
	if s.mcpWorktreeRootFunc != nil {
		if root, err := s.mcpWorktreeRootFunc(); err == nil && root != "" {
			wtDir := filepath.Join(root, ".worktrees")
			if resolved, rErr := filepath.EvalSymlinks(wtDir); rErr == nil {
				wtBase = resolved
			} else {
				wtBase = filepath.Clean(wtDir)
			}
		}
	}
	for _, ws := range s.workspaces.list() {
		if ws.real == realTarget || pathWithinDir(realTarget, ws.real) {
			return true
		}
		if wtBase != "" {
			if wsID, _, idErr := mcpbridge.WorkspaceID(ws.real); idErr == nil && wsID != "" {
				if pathWithinDir(realTarget, filepath.Join(wtBase, wsID)) {
					return true
				}
			}
		}
	}
	s.workspaces.mu.Lock()
	roots := append([]string(nil), s.workspaces.roots...)
	s.workspaces.mu.Unlock()
	for _, r := range roots {
		realRoot, err := filepath.EvalSymlinks(r)
		if err != nil {
			realRoot = r
		}
		if pathWithinDir(realTarget, realRoot) {
			return true
		}
	}
	return false
}
