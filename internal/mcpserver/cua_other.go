//go:build !darwin

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
)

type unsupportedCUABackend struct{}

func newDefaultCUABackend() CUABackend {
	return unsupportedCUABackend{}
}

func (unsupportedCUABackend) Call(context.Context, string, map[string]any) (json.RawMessage, error) {
	return nil, errors.New("desktop computer use (--enable-computer-use) is currently supported on macOS only")
}

func (unsupportedCUABackend) Close() error {
	return nil
}
