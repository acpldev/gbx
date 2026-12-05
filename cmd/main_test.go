package cmd

import (
	"context"
	"os"
	"testing"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/modelsdev"
)

// TestMain keeps the whole package away from the developer's real ~/.gbx and
// ~/.grok: a test that forgets t.Setenv("HOME") still lands in a throwaway
// home. The UI language is pinned to English so text assertions do not depend
// on the machine's locale or a real config's `lang`.
var initialProcessEnv []string

func TestMain(m *testing.M) {
	initialProcessEnv = os.Environ()
	home, err := os.MkdirTemp("", "gbx-cmd-test-home-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("USERPROFILE", home)
	locale.SetLanguage("en")
	// Metadata refresh tests inject local services explicitly. OAuth/config
	// tests must never contact the public catalog as a side effect.
	modelsDevRefresh = func(context.Context) (*modelsdev.Snapshot, error) {
		return &modelsdev.Snapshot{}, nil
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	if fakeGrokDir != "" {
		_ = os.RemoveAll(fakeGrokDir)
	}
	os.Exit(code)
}
