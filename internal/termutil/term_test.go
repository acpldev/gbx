package termutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsTerminalRejectsNonTerminalDescriptors(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()

	if IsTerminal(r.Fd()) {
		t.Fatal("pipe reader must not be detected as terminal")
	}
	if IsTerminal(w.Fd()) {
		t.Fatal("pipe writer must not be detected as terminal")
	}

	f, err := os.Create(filepath.Join(t.TempDir(), "regular.txt"))
	if err != nil {
		t.Fatalf("os.Create: %v", err)
	}
	if IsTerminal(f.Fd()) {
		_ = f.Close()
		t.Fatal("regular file must not be detected as terminal")
	}
	_ = f.Close()

	if IsTerminal(^uintptr(0)) {
		t.Fatal("invalid descriptor ^uintptr(0) must not be detected as terminal")
	}
}

func TestIsCygwinOrMSYS2PTYName(t *testing.T) {
	valid := []string{
		`\msys-dd50a72ab4668b33-pty0-from-master`,
		`\msys-dd50a72ab4668b33-pty0-to-master`,
		`\msys-DD50A72AB4668B33-pty12-from-master-nat`,
		`\cygwin-e022582115c10879-pty1-to-master-nat`,
		`\Device\NamedPipe\msys-0123456789abcdef-pty3-from-master`,
	}
	for _, name := range valid {
		if !isCygwinOrMSYS2PTYName(name) {
			t.Errorf("expected %q to be recognized as Cygwin/MSYS2 PTY", name)
		}
	}

	invalid := []string{
		``,
		`\msys-dd50a72ab4668b33-2840-pipe-0x1`,
		`\cygwin-dd50a72ab4668b3-pty0-from-master`,
		`\msys-zz50a72ab4668b33-pty0-from-master`,
		`\msys-dd50a72ab4668b33-pty-from-master`,
		`\msys-dd50a72ab4668b33-pty0-from-slave`,
		`\msys-dd50a72ab4668b33-pty0-from-master-extra`,
		`\Win32Pipes.00001234.00000001`,
	}
	for _, name := range invalid {
		if isCygwinOrMSYS2PTYName(name) {
			t.Errorf("expected %q NOT to be recognized as Cygwin/MSYS2 PTY", name)
		}
	}
}
