//go:build windows

package termutil

import (
	"encoding/binary"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const fileNameInfoClass = 2 // Win32 FileNameInfo (FILE_INFO_BY_HANDLE_CLASS)

// IsTerminal reports whether the given file descriptor is a Windows console
// or a Cygwin/MSYS2/Git Bash (Mintty) pseudo-terminal pipe.
func IsTerminal(fd uintptr) bool {
	if fd == ^uintptr(0) {
		return false
	}
	h := windows.Handle(fd)
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err == nil {
		return true
	}
	ft, err := windows.GetFileType(h)
	if err != nil || ft != windows.FILE_TYPE_PIPE {
		return false
	}
	// Win32 FILE_NAME_INFO: uint32 FileNameLength (in bytes) followed by UTF-16LE WCHARs.
	var buf [4 + 512*2]byte
	if err := windows.GetFileInformationByHandleEx(h, fileNameInfoClass, &buf[0], uint32(len(buf))); err != nil {
		return false
	}
	byteLen := int(binary.LittleEndian.Uint32(buf[:4]))
	if byteLen < 2 || 4+byteLen > len(buf) {
		return false
	}
	u16 := make([]uint16, byteLen/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(buf[4+i*2:])
	}
	return isCygwinOrMSYS2PTYName(string(utf16.Decode(u16)))
}
