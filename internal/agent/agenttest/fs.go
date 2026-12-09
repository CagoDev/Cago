package agenttest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/pkg/sftp"
)

// guestFS is the guest's file system. It is a small in-memory tree holding
// the directories /, /home, /home/cago, /mnt and /tmp and whatever is
// created in it. Every file and directory belongs to root or to User;
// User can create files in its own directories and in /tmp only.
//
// A directory on which sshfs is mounted is served by the mount's SFTP
// client instead: paths below it are files of the host directory.
type guestFS struct {
	mu      sync.Mutex
	nodes   map[string]*node // by absolute clean path
	mounts  map[string]*mountPoint
	changed chan struct{} // closed and replaced when mounts change
}

type node struct {
	dir   bool
	owner string
	data  []byte
}

// mountPoint is a directory on which sshfs is mounted.
type mountPoint struct {
	client    *sftp.Client
	unmounted chan struct{} // closed by unmount
}

// fsError is a file system error, with the text a Linux tool prints.
type fsError string

func (e fsError) Error() string { return string(e) }

const (
	errNotExist fsError = "No such file or directory"
	errNotDir   fsError = "Not a directory"
	errIsDir    fsError = "Is a directory"
	errPerm     fsError = "Permission denied"
	errExist    fsError = "File exists"
	errBusy     fsError = "Device or resource busy"
	errIO       fsError = "Input/output error"
)

func newGuestFS() *guestFS {
	f := &guestFS{
		nodes:   make(map[string]*node),
		mounts:  make(map[string]*mountPoint),
		changed: make(chan struct{}),
	}
	for p, owner := range map[string]string{"/": "root", "/home": "root", homeDir: User, "/mnt": "root", "/tmp": "root"} {
		f.nodes[p] = &node{dir: true, owner: owner}
	}
	for _, p := range []string{"/proc", "/proc/sys", "/proc/sys/kernel", "/proc/sys/kernel/random"} {
		f.nodes[p] = &node{dir: true, owner: "root"}
	}
	f.newBootIDLocked()
	return f
}

// bootIDPath is the file in which Linux reports a random ID of the current
// boot.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// newBootIDLocked gives the guest a new boot ID, a random version 4 UUID as
// Linux uses. Callers hold f.mu or own f exclusively.
func (f *guestFS) newBootIDLocked() {
	u := make([]byte, 16)
	rand.Read(u)
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x\n", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
	f.nodes[bootIDPath] = &node{owner: "root", data: []byte(id)}
}

// mountOf returns the mount that p is in, and p relative to the mount's
// root, or nil. Callers hold f.mu.
func (f *guestFS) mountOf(p string) (*mountPoint, string) {
	for q := p; ; q = path.Dir(q) {
		if mp, ok := f.mounts[q]; ok {
			return mp, "/" + strings.TrimPrefix(strings.TrimPrefix(p, q), "/")
		}
		if q == "/" {
			return nil, ""
		}
	}
}

// sftpError converts an error of an SFTP client into an fsError.
func sftpError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errNotExist
	case errors.Is(err, fs.ErrPermission):
		return errPerm
	}
	return errIO
}

// stat returns the in-memory node at p. Callers hold f.mu.
func (f *guestFS) stat(p string) (*node, error) {
	if n, ok := f.nodes[p]; ok {
		return n, nil
	}
	if p == "/" {
		return nil, errNotExist
	}
	parent, err := f.stat(path.Dir(p))
	if err != nil {
		return nil, err
	}
	if !parent.dir {
		return nil, errNotDir
	}
	return nil, errNotExist
}

// isDir returns nil if p is a directory.
func (f *guestFS) isDir(p string) error {
	f.mu.Lock()
	if mp, rel := f.mountOf(p); mp != nil {
		f.mu.Unlock()
		fi, err := mp.client.Stat(rel)
		switch {
		case err != nil:
			return sftpError(err)
		case !fi.IsDir():
			return errNotDir
		}
		return nil
	}
	defer f.mu.Unlock()
	n, err := f.stat(p)
	switch {
	case err != nil:
		return err
	case !n.dir:
		return errNotDir
	}
	return nil
}

// readFile returns the content of the file p.
func (f *guestFS) readFile(p string) ([]byte, error) {
	f.mu.Lock()
	if mp, rel := f.mountOf(p); mp != nil {
		f.mu.Unlock()
		return readRemote(mp.client, rel)
	}
	defer f.mu.Unlock()
	n, err := f.stat(p)
	switch {
	case err != nil:
		return nil, err
	case n.dir:
		return nil, errIsDir
	}
	return bytes.Clone(n.data), nil
}

func readRemote(c *sftp.Client, p string) ([]byte, error) {
	fi, err := c.Stat(p)
	if err != nil {
		return nil, sftpError(err)
	}
	if fi.IsDir() {
		return nil, errIsDir
	}
	file, err := c.Open(p)
	if err != nil {
		return nil, sftpError(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, sftpError(err)
	}
	return data, nil
}

// create creates or truncates the file p for User and returns a writer that
// appends to it.
func (f *guestFS) create(p string) (io.WriteCloser, error) {
	return f.open(p, true)
}

// open opens the file p for User to append to it, as > (truncate) and >>
// do, creating it if it does not exist.
func (f *guestFS) open(p string, truncate bool) (io.WriteCloser, error) {
	f.mu.Lock()
	if mp, rel := f.mountOf(p); mp != nil {
		f.mu.Unlock()
		flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
		if truncate {
			flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		}
		file, err := mp.client.OpenFile(rel, flags)
		if err != nil {
			return nil, sftpError(err)
		}
		if !truncate {
			// Servers need not honour the append flag; writing from the
			// end does the same.
			if _, err := file.Seek(0, io.SeekEnd); err != nil {
				file.Close()
				return nil, sftpError(err)
			}
		}
		return file, nil
	}
	defer f.mu.Unlock()
	n, err := f.stat(p)
	switch {
	case err == nil && n.dir:
		return nil, errIsDir
	case err == nil && n.owner != User:
		return nil, errPerm
	case err == nil && truncate:
		n.data = nil
	case err == nil:
	case err != errNotExist:
		return nil, err
	default:
		parent, err := f.stat(path.Dir(p))
		if err != nil {
			return nil, err
		}
		if parent.owner != User && path.Dir(p) != "/tmp" {
			return nil, errPerm
		}
		n = &node{owner: User}
		f.nodes[p] = n
	}
	return &fileWriter{fs: f, n: n}, nil
}

// remove removes the file p for User, who may remove files from its own
// directories and its own files from /tmp, which is sticky.
func (f *guestFS) remove(p string) error {
	f.mu.Lock()
	if mp, rel := f.mountOf(p); mp != nil {
		f.mu.Unlock()
		fi, err := mp.client.Stat(rel)
		switch {
		case err != nil:
			return sftpError(err)
		case fi.IsDir():
			return errIsDir
		}
		if err := mp.client.Remove(rel); err != nil {
			return sftpError(err)
		}
		return nil
	}
	defer f.mu.Unlock()
	n, err := f.stat(p)
	switch {
	case err != nil:
		return err
	case n.dir:
		return errIsDir
	}
	dir := path.Dir(p)
	if f.nodes[dir].owner != User && !(dir == "/tmp" && n.owner == User) {
		return errPerm
	}
	delete(f.nodes, p)
	return nil
}

// fileWriter appends to a file of a guestFS.
type fileWriter struct {
	fs *guestFS
	n  *node
}

func (w *fileWriter) Write(b []byte) (int, error) {
	w.fs.mu.Lock()
	defer w.fs.mu.Unlock()
	w.n.data = append(w.n.data, b...)
	return len(b), nil
}

func (w *fileWriter) Close() error { return nil }

// mkdirAll creates p and its missing parents as root. Without allow_other,
// root has no access to mounts.
func (f *guestFS) mkdirAll(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if mp, _ := f.mountOf(p); mp != nil {
		return errPerm
	}
	if n, err := f.stat(p); err == nil && !n.dir {
		return errExist
	}
	return f.mkdirAllLocked(p)
}

func (f *guestFS) mkdirAllLocked(p string) error {
	n, err := f.stat(p)
	switch {
	case err == nil && n.dir:
		return nil
	case err == nil:
		return errNotDir
	case err != errNotExist:
		return err
	}
	if err := f.mkdirAllLocked(path.Dir(p)); err != nil {
		return err
	}
	f.nodes[p] = &node{dir: true, owner: "root"}
	return nil
}

// chown gives p to owner, as root.
func (f *guestFS) chown(p, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if mp, _ := f.mountOf(p); mp != nil {
		return errPerm
	}
	n, err := f.stat(p)
	if err != nil {
		return err
	}
	n.owner = owner
	return nil
}

// mount mounts client's file system on the directory p, which must belong
// to User, as FUSE requires of an unprivileged mount.
func (f *guestFS) mount(p string, client *sftp.Client) (*mountPoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.checkMountPointLocked(p); err != nil {
		return nil, err
	}
	mp := &mountPoint{client: client, unmounted: make(chan struct{})}
	f.mounts[p] = mp
	f.notifyLocked()
	return mp, nil
}

// checkMountPoint returns nil if sshfs can mount on p.
func (f *guestFS) checkMountPoint(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkMountPointLocked(p)
}

func (f *guestFS) checkMountPointLocked(p string) error {
	if _, ok := f.mounts[p]; ok {
		return errBusy
	}
	if mp, _ := f.mountOf(p); mp != nil {
		return errPerm // the stand-in does not nest mounts
	}
	n, err := f.stat(p)
	switch {
	case err != nil:
		return err
	case !n.dir:
		return errNotDir
	case n.owner != User:
		return errPerm
	}
	return nil
}

// unmount detaches the mount on p, if it is mp or mp is nil, and reports
// whether it did.
func (f *guestFS) unmount(p string, mp *mountPoint) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.mounts[p]
	if !ok || (mp != nil && cur != mp) {
		return false
	}
	delete(f.mounts, p)
	close(cur.unmounted)
	f.notifyLocked()
	return true
}

func (f *guestFS) notifyLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// isMounted reports whether p is a mount point.
func (f *guestFS) isMounted(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.mounts[p]
	return ok
}

// waitMounted waits until p is a mount point or ctx is done, and reports
// whether p is mounted.
func (f *guestFS) waitMounted(ctx context.Context, p string) bool {
	for {
		f.mu.Lock()
		_, ok := f.mounts[p]
		changed := f.changed
		f.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

// files returns the sorted paths of the regular files directly in the
// directory dir, an absolute clean path, of the in-memory tree.
func (f *guestFS) files(dir string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var files []string
	for p, n := range f.nodes {
		if !n.dir && p != dir && path.Dir(p) == dir {
			files = append(files, p)
		}
	}
	slices.Sort(files)
	return files
}

// mounted returns the mount points, sorted.
func (f *guestFS) mounted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.mounts))
}

// reboot drops what does not survive a reboot: the mounts and the files in
// /tmp (a tmpfs on Debian 13). The new boot gets a new boot ID.
func (f *guestFS) reboot() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for p, mp := range f.mounts {
		delete(f.mounts, p)
		close(mp.unmounted)
	}
	f.notifyLocked()
	for p := range f.nodes {
		if strings.HasPrefix(p, "/tmp/") {
			delete(f.nodes, p)
		}
	}
	f.newBootIDLocked()
}
