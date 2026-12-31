package cmd

import (
	"strings"
	"testing"

	"github.com/acpldev/gbx/internal/grokbundle"
)

func TestVersionTextPinned(t *testing.T) {
	origVer := Version
	origTag := grokbundle.Tag
	origRuntimeVer := grokbundle.Version
	origRev := grokbundle.Revision
	origSHA := grokbundle.SHA256
	defer func() {
		Version = origVer
		grokbundle.Tag = origTag
		grokbundle.Version = origRuntimeVer
		grokbundle.Revision = origRev
		grokbundle.SHA256 = origSHA
	}()

	Version = "v1.0.1-1"
	grokbundle.Tag = "v1.0.45-1"
	grokbundle.Version = "1.0.45-1"
	grokbundle.Revision = "115974f831ed43c9365cd13d80afa530c9510786"
	grokbundle.SHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	got := versionText()
	want := "gbx version v1.0.1-1\ngbx-runtime-gb version 1.0.45-1\n"
	if got != want {
		t.Fatalf("versionText() =\n%q\nwant:\n%q", got, want)
	}
}

func TestVersionTextUnpinned(t *testing.T) {
	origVer := Version
	origTag := grokbundle.Tag
	origRuntimeVer := grokbundle.Version
	origRev := grokbundle.Revision
	origSHA := grokbundle.SHA256
	defer func() {
		Version = origVer
		grokbundle.Tag = origTag
		grokbundle.Version = origRuntimeVer
		grokbundle.Revision = origRev
		grokbundle.SHA256 = origSHA
	}()

	Version = "dev"
	grokbundle.Tag = ""
	grokbundle.Version = ""
	grokbundle.Revision = ""
	grokbundle.SHA256 = ""

	got := versionText()
	if !strings.HasPrefix(got, "gbx version dev\ngbx-runtime-gb not pinned by this build") {
		t.Fatalf("unexpected unpinned versionText() = %q", got)
	}
}
