package mount_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CagoDev/cago/internal/mount"
	"github.com/pkg/sftp"
)

// newClient serves dir with mount.Serve over an in-memory pipe and returns an
// SFTP client connected to it. The connection is closed when the test ends and
// Serve is expected to return without error.
func newClient(t *testing.T, dir string) *sftp.Client {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- mount.Serve(context.Background(), serverEnd, dir) }()

	client, err := sftp.NewClientPipe(clientEnd, clientEnd)
	if err != nil {
		t.Fatalf("NewClientPipe: %v", err)
	}
	t.Cleanup(func() {
		client.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v, want nil", err)
		}
	})
	return client
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// isPermissionDenied reports whether err is the client's translation of an
// SFTP permission-denied status.
func isPermissionDenied(err error) bool {
	return errors.Is(err, os.ErrPermission)
}

func readRemote(t *testing.T, c *sftp.Client, name string) (string, error) {
	t.Helper()
	f, err := c.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

func TestReadFileInRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sub", "a.txt"), "hello")

	c := newClient(t, root)
	got, err := readRemote(t, c, "/sub/a.txt")
	if err != nil {
		t.Fatalf("read /sub/a.txt: %v", err)
	}
	if got != "hello" {
		t.Errorf("content = %q, want %q", got, "hello")
	}
}

func readLocal(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCreateAndWriteFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newClient(t, root)

	f, err := c.Create("/new.txt")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := f.Write([]byte("written by guest")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if got := readLocal(t, filepath.Join(root, "new.txt")); got != "written by guest" {
		t.Errorf("content on disk = %q, want %q", got, "written by guest")
	}
}

func TestListDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "dir", "one.txt"), "1")
	writeFile(t, filepath.Join(root, "dir", "two.txt"), "22")
	if err := os.Mkdir(filepath.Join(root, "dir", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	c := newClient(t, root)
	entries, err := c.ReadDir("/dir")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	got := map[string]string{}
	for _, e := range entries {
		kind := "file"
		if e.IsDir() {
			kind = "dir"
		}
		got[e.Name()] = kind
	}
	want := map[string]string{"one.txt": "file", "two.txt": "file", "sub": "dir"}
	if !maps.Equal(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
}

func TestStat(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "12345")
	c := newClient(t, root)

	fi, err := c.Stat("/a.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Size() != 5 || fi.IsDir() {
		t.Errorf("Stat(/a.txt) size=%d dir=%v, want size=5 dir=false", fi.Size(), fi.IsDir())
	}

	fi, err = c.Stat("/")
	if err != nil {
		t.Fatalf("Stat(/): %v", err)
	}
	if !fi.IsDir() {
		t.Errorf("Stat(/) is not a directory")
	}

	if _, err := c.Stat("/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat(/missing) error = %v, want not-exist", err)
	}
}

func TestDotDotStaysInsideRoot(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	writeFile(t, filepath.Join(parent, "secret.txt"), "outside")
	writeFile(t, filepath.Join(root, "inside.txt"), "inside")
	c := newClient(t, root)

	// ".." above the root stays at the root, where there is no secret.txt.
	for _, p := range []string{"/../secret.txt", "../secret.txt", "/a/../../secret.txt", `..\secret.txt`} {
		if got, err := readRemote(t, c, p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("read %q = %q, %v; want not-exist", p, got, err)
		}
	}
	got, err := readRemote(t, c, "/../../inside.txt")
	if err != nil || got != "inside" {
		t.Errorf("read /../../inside.txt = %q, %v; want %q, nil", got, err, "inside")
	}
	entries, err := c.ReadDir("/..")
	if err != nil {
		t.Fatalf("ReadDir(/..): %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "inside.txt" {
		t.Errorf("ReadDir(/..) lists %v, want only inside.txt", entries)
	}
}

func TestAbsoluteHostPathIsNotReachable(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	secret := filepath.Join(parent, "secret.txt")
	writeFile(t, secret, "outside")
	writeFile(t, filepath.Join(root, "inside.txt"), "inside")
	c := newClient(t, root)

	// Paths with a drive letter are not valid names under the root.
	for _, p := range []string{secret, filepath.ToSlash(secret), "/" + filepath.ToSlash(secret)} {
		if got, err := readRemote(t, c, p); !isInvalidName(err) {
			t.Errorf("read %q = %q, %v; want an invalid-name failure", p, got, err)
		}
	}
	// Without the drive letter the path is resolved inside the root.
	rooted := filepath.ToSlash(secret[len(filepath.VolumeName(secret)):])
	if got, err := readRemote(t, c, rooted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("read %q = %q, %v; want not-exist", rooted, got, err)
	}
}

// isInvalidName reports whether err is the failure the server returns for a
// name that Windows cannot store.
func isInvalidName(err error) bool {
	var se *sftp.StatusError
	return errors.As(err, &se) && se.FxCode() == sftp.ErrSSHFxFailure &&
		strings.Contains(se.Error(), "invalid file name")
}

// symlink creates a symbolic link or skips the test when the platform or the
// process's privileges do not allow it.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symbolic links here: %v", err)
	}
}

func TestSymlinkInsideRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sub", "target.txt"), "target")
	symlink(t, filepath.Join("sub", "target.txt"), filepath.Join(root, "link"))
	c := newClient(t, root)

	if got, err := readRemote(t, c, "/link"); err != nil || got != "target" {
		t.Errorf("read /link = %q, %v; want %q, nil", got, err, "target")
	}
	fi, err := c.Lstat("/link")
	if err != nil {
		t.Fatalf("Lstat(/link): %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Lstat(/link) mode = %v, want a symbolic link", fi.Mode())
	}
	if got, err := c.ReadLink("/link"); err != nil || got != "sub/target.txt" {
		t.Errorf("ReadLink(/link) = %q, %v; want %q, nil", got, err, "sub/target.txt")
	}
}

func TestSymlinksLeavingRootAreNotFollowed(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	secret := filepath.Join(parent, "secret.txt")
	writeFile(t, secret, "outside")
	writeFile(t, filepath.Join(root, "sub", "ok.txt"), "ok")
	symlink(t, filepath.Join("..", "secret.txt"), filepath.Join(root, "relative"))
	symlink(t, filepath.Join("..", "..", "secret.txt"), filepath.Join(root, "sub", "nested"))
	symlink(t, secret, filepath.Join(root, "absolute"))
	symlink(t, secret[len(filepath.VolumeName(secret)):], filepath.Join(root, "rooted"))
	symlink(t, parent, filepath.Join(root, "dirlink"))
	c := newClient(t, root)

	for _, p := range []string{"/relative", "/sub/nested", "/absolute", "/rooted"} {
		if got, err := readRemote(t, c, p); !isPermissionDenied(err) {
			t.Errorf("read %s = %q, %v; want permission denied", p, got, err)
		}
		if _, err := c.Stat(p); !isPermissionDenied(err) {
			t.Errorf("Stat(%s) error = %v, want permission denied", p, err)
		}
		if got, err := c.ReadLink(p); !isPermissionDenied(err) {
			t.Errorf("ReadLink(%s) = %q, %v; want permission denied", p, got, err)
		}
		fi, err := c.Lstat(p)
		if err != nil {
			t.Errorf("Lstat(%s): %v", p, err)
		} else if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("Lstat(%s) mode = %v, want a symbolic link", p, fi.Mode())
		}
	}

	if _, err := readRemote(t, c, "/dirlink/secret.txt"); !isPermissionDenied(err) {
		t.Errorf("read through directory link error = %v, want permission denied", err)
	}
	if _, err := c.ReadDir("/dirlink"); !isPermissionDenied(err) {
		t.Errorf("ReadDir through directory link error = %v, want permission denied", err)
	}
	if _, err := c.Create("/dirlink/new.txt"); !isPermissionDenied(err) {
		t.Errorf("Create through directory link error = %v, want permission denied", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was created outside the root: %v", err)
	}

	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir(/): %v", err)
	}
	if len(entries) != 5 {
		t.Errorf("ReadDir(/) returned %d entries, want 5 (sub and four links)", len(entries))
	}
}

func TestMkdirAndRmdir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newClient(t, root)

	if err := c.Mkdir("/made"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(root, "made")); err != nil || !fi.IsDir() {
		t.Fatalf("directory not created on disk: %v", err)
	}
	if err := c.RemoveDirectory("/made"); err != nil {
		t.Fatalf("RemoveDirectory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "made")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("directory still exists after RemoveDirectory: %v", err)
	}
}

func TestRemoveFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "f.txt"), "x")
	writeFile(t, filepath.Join(root, "d", "keep.txt"), "x")
	c := newClient(t, root)

	if err := c.Remove("/f.txt"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "f.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file still exists after Remove: %v", err)
	}
	if err := c.Remove("/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Remove(/missing) error = %v, want not-exist", err)
	}
}

func TestRmdirRefusesFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "f.txt"), "x")
	c := newClient(t, root)

	if err := c.RemoveDirectory("/f.txt"); err == nil {
		t.Errorf("RemoveDirectory on a file succeeded, want an error")
	}
	if _, err := os.Stat(filepath.Join(root, "f.txt")); err != nil {
		t.Errorf("f.txt was removed: %v", err)
	}
}

func TestRename(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	writeFile(t, filepath.Join(root, "taken.txt"), "taken")
	c := newClient(t, root)

	if err := c.Rename("/a.txt", "/dir-less/../b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got := readLocal(t, filepath.Join(root, "b.txt")); got != "a" {
		t.Errorf("b.txt = %q, want %q", got, "a")
	}
	if err := c.Rename("/b.txt", "/taken.txt"); err == nil {
		t.Errorf("Rename onto an existing file succeeded, want an error (SFTP rename does not overwrite)")
	}
	if got := readLocal(t, filepath.Join(root, "taken.txt")); got != "taken" {
		t.Errorf("taken.txt = %q, want it unchanged", got)
	}
}

func TestPosixRenameReplacesTarget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "new.txt"), "new")
	writeFile(t, filepath.Join(root, "old.txt"), "old")
	c := newClient(t, root)

	if err := c.PosixRename("/new.txt", "/old.txt"); err != nil {
		t.Fatalf("PosixRename: %v", err)
	}
	if got := readLocal(t, filepath.Join(root, "old.txt")); got != "new" {
		t.Errorf("old.txt = %q, want %q", got, "new")
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new.txt still exists: %v", err)
	}
}

func TestSetstatSize(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "0123456789")
	writeFile(t, filepath.Join(root, "b.txt"), "0123456789")
	c := newClient(t, root)

	if err := c.Truncate("/a.txt", 4); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	if got := readLocal(t, filepath.Join(root, "a.txt")); got != "0123" {
		t.Errorf("a.txt = %q, want %q", got, "0123")
	}

	f, err := c.OpenFile("/b.txt", os.O_RDWR)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if err := f.Truncate(2); err != nil {
		t.Fatalf("File.Truncate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readLocal(t, filepath.Join(root, "b.txt")); got != "01" {
		t.Errorf("b.txt = %q, want %q", got, "01")
	}
}

func TestSetstatTimes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "x")
	c := newClient(t, root)

	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := c.Chtimes("/a.txt", mtime, mtime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	fi, err := os.Stat(filepath.Join(root, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(mtime) {
		t.Errorf("mtime = %v, want %v", fi.ModTime(), mtime)
	}
}

func TestSetstatPermissionsControlWriteAccess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	name := filepath.Join(root, "a.txt")
	writeFile(t, name, "x")
	c := newClient(t, root)

	if err := c.Chmod("/a.txt", 0o444); err != nil {
		t.Fatalf("Chmod 0444: %v", err)
	}
	if fi, err := os.Stat(name); err != nil || fi.Mode().Perm()&0o200 != 0 {
		t.Fatalf("after Chmod 0444 the file is still writable (mode %v, err %v)", fi.Mode(), err)
	}
	if err := c.Chmod("/a.txt", 0o644); err != nil {
		t.Fatalf("Chmod 0644: %v", err)
	}
	if fi, err := os.Stat(name); err != nil || fi.Mode().Perm()&0o200 == 0 {
		t.Errorf("after Chmod 0644 the file is not writable (mode %v, err %v)", fi.Mode(), err)
	}
}

func TestRealPath(t *testing.T) {
	t.Parallel()
	c := newClient(t, t.TempDir())

	for in, want := range map[string]string{
		".":        "/",
		"/":        "/",
		"sub/x":    "/sub/x",
		"/a/../b":  "/b",
		"../../..": "/",
		"/a/./b/":  "/a/b",
		`a\b`:      "/a/b",
	} {
		got, err := c.RealPath(in)
		if err != nil || got != want {
			t.Errorf("RealPath(%q) = %q, %v; want %q, nil", in, got, err, want)
		}
	}
}

func TestStatVFS(t *testing.T) {
	t.Parallel()
	c := newClient(t, t.TempDir())

	st, err := c.StatVFS("/")
	if err != nil {
		t.Fatalf("StatVFS: %v", err)
	}
	if st.TotalSpace() == 0 || st.FreeSpace() > st.TotalSpace() || st.Bavail > st.Blocks {
		t.Errorf("StatVFS = %+v, want nonzero total space and free <= total", st)
	}
	if st.Namemax == 0 {
		t.Errorf("StatVFS Namemax = 0, want the maximum file name length")
	}
}

func TestServeStopsWhenContextIsCancelled(t *testing.T) {
	t.Parallel()
	serverEnd, clientEnd := net.Pipe()
	defer clientEnd.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mount.Serve(ctx, serverEnd, t.TempDir()) }()

	client, err := sftp.NewClientPipe(clientEnd, clientEnd)
	if err != nil {
		t.Fatalf("NewClientPipe: %v", err)
	}
	defer client.Close()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve returned %v, want context.Canceled", err)
	}
}

func TestServeRejectsMissingDirectory(t *testing.T) {
	t.Parallel()
	serverEnd, clientEnd := net.Pipe()
	defer clientEnd.Close()
	err := mount.Serve(context.Background(), serverEnd, filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Serve error = %v, want not-exist", err)
	}
	if _, err := clientEnd.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read from the client end = %v, want io.EOF (connection closed)", err)
	}
}

// Host files carry no POSIX permissions; like WSL's drvfs without metadata,
// everything is reported as executable and writable unless read-only.
func TestPermissionsReported(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "rw.txt"), "x")
	writeFile(t, filepath.Join(root, "ro.txt"), "x")
	if err := os.Chmod(filepath.Join(root, "ro.txt"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "ro.txt"), 0o644) })
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, root)

	want := map[string]os.FileMode{
		"rw.txt": 0o755,
		"ro.txt": 0o555,
		"dir":    os.ModeDir | 0o755,
	}
	for name, mode := range want {
		for op, stat := range map[string]func(string) (os.FileInfo, error){"Stat": c.Stat, "Lstat": c.Lstat} {
			fi, err := stat("/" + name)
			if err != nil {
				t.Errorf("%s(%s): %v", op, name, err)
				continue
			}
			if fi.Mode() != mode {
				t.Errorf("%s(%s) mode = %v, want %v", op, name, fi.Mode(), mode)
			}
		}
	}
	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if e.Mode() != want[e.Name()] {
			t.Errorf("ReadDir entry %s mode = %v, want %v", e.Name(), e.Mode(), want[e.Name()])
		}
	}
}

func TestChmodWithAnyWriteBitMakesWritable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	name := filepath.Join(root, "a.txt")
	writeFile(t, name, "x")
	if err := os.Chmod(name, 0o444); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, root)

	if err := c.Chmod("/a.txt", 0o020); err != nil {
		t.Fatalf("Chmod 0020: %v", err)
	}
	if fi, err := os.Stat(name); err != nil || fi.Mode().Perm()&0o200 == 0 {
		t.Errorf("after Chmod 0020 the file is read-only (mode %v, err %v), want writable", fi.Mode(), err)
	}
}

func TestAppendWritesAtTheEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "log.txt"), "abc")
	c := newClient(t, root)

	f, err := c.OpenFile("/log.txt", os.O_WRONLY|os.O_APPEND)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	for _, s := range []string{"def", "gh"} {
		if _, err := f.Write([]byte(s)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readLocal(t, filepath.Join(root, "log.txt")); got != "abcdefgh" {
		t.Errorf("log.txt = %q, want %q", got, "abcdefgh")
	}
}

func TestRenameChangingOnlyTheCase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	c := newClient(t, root)

	if err := c.Rename("/a.txt", "/A.txt"); err != nil {
		t.Fatalf("Rename a.txt -> A.txt: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "A.txt" {
		t.Errorf("root contains %v, want only A.txt", entries)
	}
}

func TestListLargeDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const n = 250 // more than one READDIR reply (pkg/sftp sends at most 100)
	want := map[string]bool{}
	for i := range n {
		name := fmt.Sprintf("f%03d.txt", i)
		writeFile(t, filepath.Join(root, name), "x")
		want[name] = true
	}
	c := newClient(t, root)

	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		if got[e.Name()] {
			t.Errorf("entry %s listed twice", e.Name())
		}
		got[e.Name()] = true
	}
	if !maps.Equal(got, want) {
		t.Errorf("ReadDir returned %d distinct entries, want the %d files", len(got), n)
	}
}
