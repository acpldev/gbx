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
	return BrowserReadPageResult{}, errors.New("AppleScript browser page reading is macOS-only; connect or launch native CDP via browser_cdp(action='launch') or pass cdp_url='http://127.0.0.1:9222'")
}

func (unsupportedBrowserPageBackend) EvalJS(context.Context, BrowserEvalRequest) (BrowserEvalResult, error) {
	return BrowserEvalResult{}, errors.New("AppleScript browser JavaScript evaluation is macOS-only; connect or launch native CDP via browser_cdp(action='launch') or pass cdp_url='http://127.0.0.1:9222'")
}

func (unsupportedBrowserPageBackend) TabAction(context.Context, BrowserTabRequest) (BrowserTabResult, error) {
	return BrowserTabResult{}, errors.New("AppleScript browser tab control is macOS-only; connect or launch native CDP via browser_cdp(action='launch') or pass cdp_url='http://127.0.0.1:9222'")
}
