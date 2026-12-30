//go:build !darwin

package mcpserver

import (
	"context"
	"errors"
)

type unsupportedBrowserPageBackend struct{}

func newDefaultBrowserPageBackend() BrowserPageBackend {
	return unsupportedBrowserPageBackend{}
}

func (unsupportedBrowserPageBackend) ReadPage(context.Context, BrowserReadPageRequest) (BrowserReadPageResult, error) {
	return BrowserReadPageResult{}, errors.New("AppleScript browser page reading (browser_read_page) is currently supported on macOS only")
}

func (unsupportedBrowserPageBackend) EvalJS(context.Context, BrowserEvalRequest) (BrowserEvalResult, error) {
	return BrowserEvalResult{}, errors.New("AppleScript browser JavaScript execution (browser_eval) is currently supported on macOS only")
}
