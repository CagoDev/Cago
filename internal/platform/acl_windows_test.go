package platform_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/sys/windows"
)

// fileAllAccess is FILE_ALL_ACCESS from winnt.h: GENERIC_ALL as the system
// stores it in the ACEs of files, directories and pipes.
const fileAllAccess = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF

// ace is the part of an access control entry the tests look at.
type ace struct {
	typ   byte
	flags byte
	mask  windows.ACCESS_MASK
	sid   string
}

// securityOf reads the DACL of the file or directory at path and reports
// whether it is protected from inheriting ACEs of its parent.
func securityOf(t *testing.T, path string) (aces []ace, protected bool) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%q): %v", path, err)
	}
	return parseDACL(t, sd)
}

// securityOfHandle is securityOf for an open handle.
func securityOfHandle(t *testing.T, h windows.Handle) (aces []ace, protected bool) {
	t.Helper()
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetSecurityInfo: %v", err)
	}
	return parseDACL(t, sd)
}

func parseDACL(t *testing.T, sd *windows.SECURITY_DESCRIPTOR) (aces []ace, protected bool) {
	t.Helper()
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("security descriptor control: %v", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("DACL: %v", err)
	}
	if dacl == nil {
		t.Fatal("NULL DACL, which grants everyone full access")
	}
	for i := range uint32(dacl.AceCount) {
		var a *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &a); err != nil {
			t.Fatalf("GetAce(%d): %v", i, err)
		}
		// All ACE types the tests expect share the ACCESS_ALLOWED_ACE layout.
		sid := (*windows.SID)(unsafe.Pointer(&a.SidStart))
		aces = append(aces, ace{
			typ:   a.Header.AceType,
			flags: a.Header.AceFlags,
			mask:  a.Mask,
			sid:   sid.String(),
		})
	}
	return aces, control&windows.SE_DACL_PROTECTED != 0
}

func currentUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	return user.User.Sid.String()
}

func TestRestrictToCurrentUserDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := platform.RestrictToCurrentUser(dir); err != nil {
		t.Fatalf("RestrictToCurrentUser: %v", err)
	}

	aces, protected := securityOf(t, dir)
	want := []ace{{
		typ:   windows.ACCESS_ALLOWED_ACE_TYPE,
		flags: windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE,
		mask:  fileAllAccess,
		sid:   currentUserSID(t),
	}}
	if !slices.Equal(aces, want) {
		t.Errorf("DACL = %+v, want %+v", aces, want)
	}
	if !protected {
		t.Error("DACL still inherits from the parent directory")
	}
}

func TestRestrictToCurrentUserAppliesToDirectoryContents(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	before := filepath.Join(dir, "existing")
	if err := os.WriteFile(before, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := platform.RestrictToCurrentUser(dir); err != nil {
		t.Fatalf("RestrictToCurrentUser: %v", err)
	}
	after := filepath.Join(dir, "created-later")
	if err := os.WriteFile(after, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	want := []ace{{
		typ:   windows.ACCESS_ALLOWED_ACE_TYPE,
		flags: windows.INHERITED_ACE,
		mask:  fileAllAccess,
		sid:   currentUserSID(t),
	}}
	for _, file := range []string{before, after} {
		if aces, _ := securityOf(t, file); !slices.Equal(aces, want) {
			t.Errorf("DACL of %s = %+v, want %+v", filepath.Base(file), aces, want)
		}
	}
}

func TestRestrictToCurrentUserFile(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := platform.RestrictToCurrentUser(file); err != nil {
		t.Fatalf("RestrictToCurrentUser: %v", err)
	}

	aces, protected := securityOf(t, file)
	want := []ace{{typ: windows.ACCESS_ALLOWED_ACE_TYPE, mask: fileAllAccess, sid: currentUserSID(t)}}
	if !slices.Equal(aces, want) {
		t.Errorf("DACL = %+v, want %+v", aces, want)
	}
	if !protected {
		t.Error("DACL still inherits from the parent directory")
	}
}

func TestRestrictToCurrentUserMissingPath(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing")
	err := platform.RestrictToCurrentUser(missing)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("RestrictToCurrentUser(missing) = %v, want fs.ErrNotExist", err)
	}
}
