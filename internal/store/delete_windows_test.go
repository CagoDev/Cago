package store_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf16"

	"github.com/CagoDev/cago/internal/vm"
	"golang.org/x/sys/windows"
)

// junction creates a directory junction (mount point) at link that points to
// the absolute directory target. Creating a junction needs no privileges.
func junction(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	subst := utf16.Encode([]rune(`\??\` + target))
	print := utf16.Encode([]rune(target))
	pathBuf := append(append(append(subst, 0), print...), 0)

	buf := make([]byte, 16+2*len(pathBuf))
	le := binary.LittleEndian
	le.PutUint32(buf[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	le.PutUint16(buf[4:], uint16(8+2*len(pathBuf)))
	le.PutUint16(buf[8:], 0)                       // SubstituteNameOffset
	le.PutUint16(buf[10:], uint16(2*len(subst)))   // SubstituteNameLength
	le.PutUint16(buf[12:], uint16(2*len(subst)+2)) // PrintNameOffset
	le.PutUint16(buf[14:], uint16(2*len(print)))   // PrintNameLength
	for i, c := range pathBuf {
		le.PutUint16(buf[16+2*i:], c)
	}

	name, err := windows.UTF16PtrFromString(link)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Skipf("cannot open %s to create a junction: %v", link, err)
	}
	defer windows.CloseHandle(h)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil); err != nil {
		t.Skipf("cannot create a junction: %v", err)
	}
}

func TestDeleteDoesNotFollowJunctions(t *testing.T) {
	t.Parallel()
	s, home := newStore(t)
	name := mustName(t, "work")
	if err := s.Create(name, vm.DefaultSpec()); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	writeFile(t, keep, "outside")
	junction(t, outside, filepath.Join(home, "data", "work", "link"))
	if _, err := os.Stat(filepath.Join(home, "data", "work", "link", "keep.txt")); err != nil {
		t.Fatalf("junction helper is broken: %v", err)
	}

	if err := s.Delete(name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, err := os.ReadFile(keep); err != nil || string(got) != "outside" {
		t.Errorf("file behind the junction = %q, %v; want it kept", got, err)
	}
	if isDir(t, filepath.Join(home, "data", "work")) {
		t.Error("data/work still exists")
	}
}
