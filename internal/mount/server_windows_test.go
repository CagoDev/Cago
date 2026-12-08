package mount_test

import (
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// setDACL replaces the DACL of name with a single entry for Everyone. When
// protected is true, inherited entries are dropped.
func setDACL(name string, access windows.ACCESS_MASK, protected bool) error {
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: access,
		AccessMode:        windows.GRANT_ACCESS,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(everyone),
		},
	}}, nil)
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if protected {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		info |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	return windows.SetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, info, nil, nil, acl, nil)
}

// denyAccess makes name inaccessible to everyone (except for changing its
// permissions back) until the test ends.
func denyAccess(t *testing.T, name string) {
	t.Helper()
	if err := setDACL(name, windows.READ_CONTROL|windows.WRITE_DAC, true); err != nil {
		t.Skipf("cannot change the ACL of %s: %v", name, err)
	}
	t.Cleanup(func() {
		if err := setDACL(name, windows.GENERIC_ALL, false); err != nil {
			t.Errorf("restore ACL of %s: %v", name, err)
		}
	})
	if f, err := os.Open(name); err == nil {
		f.Close()
		t.Skipf("%s is still readable after removing access (the process may bypass ACLs)", name)
	}
}

func TestInaccessibleFileIsPermissionDenied(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "locked.txt"), "secret")
	writeFile(t, filepath.Join(root, "open.txt"), "visible")
	denyAccess(t, filepath.Join(root, "locked.txt"))
	c := newClient(t, root)

	if _, err := readRemote(t, c, "/locked.txt"); !isPermissionDenied(err) {
		t.Errorf("read /locked.txt error = %v, want permission denied", err)
	}
	if got, err := readRemote(t, c, "/open.txt"); err != nil || got != "visible" {
		t.Errorf("read /open.txt = %q, %v; want %q, nil", got, err, "visible")
	}
}

func TestInaccessibleDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "System Volume Information", "x"), "x")
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	writeFile(t, filepath.Join(root, "b.txt"), "b")
	denyAccess(t, filepath.Join(root, "System Volume Information"))
	c := newClient(t, root)

	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir(/): %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	for _, want := range []string{"a.txt", "b.txt"} {
		if !slices.Contains(names, want) {
			t.Errorf("ReadDir(/) = %v, missing %q", names, want)
		}
	}

	if _, err := c.ReadDir("/System Volume Information"); !isPermissionDenied(err) {
		t.Errorf("ReadDir of inaccessible directory error = %v, want permission denied", err)
	}
	if _, err := readRemote(t, c, "/System Volume Information/x"); !isPermissionDenied(err) {
		t.Errorf("read inside inaccessible directory error = %v, want permission denied", err)
	}
}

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

func TestJunctionsAreNotFollowed(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	writeFile(t, filepath.Join(parent, "secret.txt"), "outside")
	writeFile(t, filepath.Join(root, "sub", "inside.txt"), "inside")
	junction(t, parent, filepath.Join(root, "outside"))
	junction(t, filepath.Join(root, "sub"), filepath.Join(root, "inner"))
	if got := readLocal(t, filepath.Join(root, "outside", "secret.txt")); got != "outside" {
		t.Fatalf("junction helper is broken: read %q through it", got)
	}
	c := newClient(t, root)

	for _, dir := range []string{"/outside", "/inner"} {
		if _, err := c.ReadDir(dir); !isPermissionDenied(err) {
			t.Errorf("ReadDir(%s) error = %v, want permission denied", dir, err)
		}
		if _, err := c.Stat(dir); !isPermissionDenied(err) {
			t.Errorf("Stat(%s) error = %v, want permission denied", dir, err)
		}
		fi, err := c.Lstat(dir)
		if err != nil {
			t.Errorf("Lstat(%s): %v", dir, err)
		} else if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("Lstat(%s) mode = %v, want a symbolic link", dir, fi.Mode())
		}
		if got, err := c.ReadLink(dir); !isPermissionDenied(err) {
			t.Errorf("ReadLink(%s) = %q, %v; want permission denied", dir, got, err)
		}
	}
	if _, err := readRemote(t, c, "/outside/secret.txt"); !isPermissionDenied(err) {
		t.Errorf("read through junction error = %v, want permission denied", err)
	}
	if _, err := c.Create("/outside/new.txt"); !isPermissionDenied(err) {
		t.Errorf("Create through junction error = %v, want permission denied", err)
	}

	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir(/): %v", err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = e.Mode()&os.ModeSymlink != 0
	}
	want := map[string]bool{"sub": false, "outside": true, "inner": true}
	if !maps.Equal(got, want) {
		t.Errorf("ReadDir(/) entries (name: is symlink) = %v, want %v", got, want)
	}
}

func TestPermissionErrorsDoNotRevealHostPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "locked", "f.txt"), "secret")
	denyAccess(t, filepath.Join(root, "locked"))
	c := newRawConn(t, root)

	code, msg := c.statusOf(fxpOpen, "/locked/f.txt", uint32(fxfRead), uint32(0))
	checkMessage(t, "OPEN in an inaccessible directory", code, msg, root)
	code, msg = c.statusOf(fxpStat, "/locked/f.txt")
	checkMessage(t, "STAT in an inaccessible directory", code, msg, root)
}
