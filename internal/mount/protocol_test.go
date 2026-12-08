package mount_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CagoDev/cago/internal/mount"
)

// SFTP version 3 constants (draft-ietf-secsh-filexfer-02).
const (
	fxpInit    = 1
	fxpVersion = 2
	fxpOpen    = 3
	fxpRead    = 5
	fxpWrite   = 6
	fxpRemove  = 13
	fxpRmdir   = 15
	fxpStat    = 17
	fxpRename  = 18
	fxpStatus  = 101
	fxpHandle  = 102
	fxpAttrs   = 105

	fxfRead  = 0x00000001
	fxfWrite = 0x00000002
	fxfCreat = 0x00000008
	fxOK     = 0

	attrUIDGID = 0x00000002
)

// rawConn speaks the SFTP wire protocol directly, for checks that the pkg/sftp
// client hides, such as which attributes are present in a reply.
type rawConn struct {
	t    *testing.T
	conn net.Conn
	id   uint32
}

func newRawConn(t *testing.T, dir string) *rawConn {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- mount.Serve(context.Background(), serverEnd, dir) }()
	t.Cleanup(func() {
		clientEnd.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v, want nil", err)
		}
	})
	c := &rawConn{t: t, conn: clientEnd}
	c.send(fxpInit, binary.BigEndian.AppendUint32(nil, 3))
	if typ, _ := c.recv(); typ != fxpVersion {
		t.Fatalf("reply to INIT has type %d, want VERSION", typ)
	}
	return c
}

func (c *rawConn) send(typ byte, payload []byte) {
	c.t.Helper()
	pkt := binary.BigEndian.AppendUint32(nil, uint32(1+len(payload)))
	pkt = append(pkt, typ)
	pkt = append(pkt, payload...)
	if _, err := c.conn.Write(pkt); err != nil {
		c.t.Fatalf("send: %v", err)
	}
}

func (c *rawConn) recv() (byte, []byte) {
	c.t.Helper()
	var hdr [5]byte
	if _, err := io.ReadFull(c.conn, hdr[:]); err != nil {
		c.t.Fatalf("recv: %v", err)
	}
	body := make([]byte, binary.BigEndian.Uint32(hdr[:4])-1)
	if _, err := io.ReadFull(c.conn, body); err != nil {
		c.t.Fatalf("recv: %v", err)
	}
	return hdr[4], body
}

// request sends a request that carries one path and returns the reply type
// and the reply payload after the request id.
func (c *rawConn) request(typ byte, path string) (byte, []byte) {
	c.t.Helper()
	return c.call(typ, path)
}

// call sends a request whose fields after the request id are fields (string,
// uint32 or uint64, encoded as SFTP does) and returns the reply type and the
// reply payload after the request id.
func (c *rawConn) call(typ byte, fields ...any) (byte, []byte) {
	c.t.Helper()
	c.id++
	payload := binary.BigEndian.AppendUint32(nil, c.id)
	for _, f := range fields {
		switch v := f.(type) {
		case string:
			payload = binary.BigEndian.AppendUint32(payload, uint32(len(v)))
			payload = append(payload, v...)
		case uint32:
			payload = binary.BigEndian.AppendUint32(payload, v)
		case uint64:
			payload = binary.BigEndian.AppendUint64(payload, v)
		default:
			c.t.Fatalf("unsupported field type %T", f)
		}
	}
	c.send(typ, payload)
	rtyp, body := c.recv()
	if got := binary.BigEndian.Uint32(body); got != c.id {
		c.t.Fatalf("reply id = %d, want %d", got, c.id)
	}
	return rtyp, body[4:]
}

// statOwner returns the uid in the STAT reply for path, failing the test if
// the reply carries no owner.
func (c *rawConn) statOwner(path string) uint32 {
	c.t.Helper()
	typ, body := c.request(fxpStat, path)
	if typ != fxpAttrs {
		c.t.Fatalf("STAT %s reply type = %d, want ATTRS", path, typ)
	}
	flags := binary.BigEndian.Uint32(body)
	if flags&attrUIDGID == 0 {
		c.t.Fatalf("STAT %s reply has no uid/gid (flags %#x)", path, flags)
	}
	// Attributes in order: flags, [size uint64], uid, gid, ...
	off := 4
	if flags&0x1 != 0 {
		off += 8
	}
	return binary.BigEndian.Uint32(body[off:])
}

// sshfs -o idmap=user learns the remote user from the owner of the mount's
// base directory and maps files with that owner to the local user, so every
// file must report the same owner as the root.
func TestEveryFileHasTheOwnerOfTheRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sub", "a.txt"), "a")
	c := newRawConn(t, root)

	want := c.statOwner(".")
	for _, p := range []string{"/", "/sub", "/sub/a.txt"} {
		if got := c.statOwner(p); got != want {
			t.Errorf("owner of %s = %d, want %d (the owner of the root)", p, got, want)
		}
	}
}

func TestRemoveRefusesDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := newRawConn(t, root)

	typ, body := c.request(fxpRemove, "/d")
	if typ != fxpStatus || binary.BigEndian.Uint32(body) == 0 {
		t.Errorf("REMOVE of a directory succeeded, want an error status")
	}
	if _, err := os.Stat(filepath.Join(root, "d")); err != nil {
		t.Errorf("directory was removed: %v", err)
	}
}

// status decodes a STATUS reply payload (after the request id).
func status(t *testing.T, typ byte, body []byte) (code uint32, msg string) {
	t.Helper()
	if typ != fxpStatus {
		t.Fatalf("reply type = %d, want STATUS", typ)
	}
	code = binary.BigEndian.Uint32(body)
	n := binary.BigEndian.Uint32(body[4:])
	return code, string(body[8 : 8+n])
}

// openHandle opens path with pflags and returns the handle.
func (c *rawConn) openHandle(path string, pflags uint32) string {
	c.t.Helper()
	typ, body := c.call(fxpOpen, path, pflags, uint32(0))
	if typ != fxpHandle {
		code, msg := status(c.t, typ, body)
		c.t.Fatalf("OPEN %s failed: status %d %q", path, code, msg)
	}
	return string(body[4 : 4+binary.BigEndian.Uint32(body)])
}

// checkMessage fails the test if an SFTP status message reveals anything
// about the host's file system layout.
func checkMessage(t *testing.T, what string, code uint32, msg, root string) {
	t.Helper()
	if code == fxOK {
		t.Errorf("%s succeeded, want an error", what)
	}
	if strings.Contains(strings.ToLower(msg), strings.ToLower(root)) || strings.Contains(msg, `\`) ||
		strings.Contains(msg, filepath.Base(root)) {
		t.Errorf("%s: status message %q reveals a host path", what, msg)
	}
}

func TestErrorsDoNotRevealHostPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "d", "f.txt"), "x")
	c := newRawConn(t, root)

	code, msg := c.statusOf(fxpStat, "/missing/file")
	checkMessage(t, "STAT missing", code, msg, root)
	code, msg = c.statusOf(fxpOpen, "/missing", uint32(fxfRead), uint32(0))
	checkMessage(t, "OPEN missing", code, msg, root)
	code, msg = c.statusOf(fxpRmdir, "/d")
	checkMessage(t, "RMDIR non-empty", code, msg, root)

	writeFile(t, filepath.Join(root, "d", "g.txt"), "x")
	code, msg = c.statusOf(fxpRename, "/d/f.txt", "/d/g.txt")
	checkMessage(t, "RENAME onto an existing file", code, msg, root)

	h := c.openHandle("/d", fxfRead)
	code, msg = c.statusOf(fxpRead, h, uint64(0), uint32(10))
	checkMessage(t, "READ on a directory", code, msg, root)
	code, msg = c.statusOf(fxpWrite, h, uint64(0), "data")
	checkMessage(t, "WRITE on a read-only handle", code, msg, root)
}

// statusOf sends a request that must be answered with a STATUS reply and
// returns its code and message.
func (c *rawConn) statusOf(typ byte, fields ...any) (uint32, string) {
	c.t.Helper()
	rtyp, body := c.call(typ, fields...)
	return status(c.t, rtyp, body)
}

func TestEscapeErrorsDoNotRevealHostPaths(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	writeFile(t, filepath.Join(parent, "secret.txt"), "outside")
	writeFile(t, filepath.Join(root, "inside.txt"), "inside")
	symlink(t, filepath.Join(parent, "secret.txt"), filepath.Join(root, "link"))
	c := newRawConn(t, root)

	code, msg := c.statusOf(fxpStat, "/link")
	checkMessage(t, "STAT through an escaping link", code, msg, parent)
	code, msg = c.statusOf(fxpOpen, "/link", uint32(fxfRead), uint32(0))
	checkMessage(t, "OPEN through an escaping link", code, msg, parent)
}

func TestNamesWindowsCannotStoreAreAFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newRawConn(t, root)

	const fxFailure = 4
	for _, name := range []string{"/a:b", "/a*b", "/a?b", "/a<b", "/a>b", "/a|b", `/a"b`, "/dir:x/f"} {
		code, msg := c.statusOf(fxpOpen, name, uint32(fxfWrite|fxfCreat), uint32(0))
		if code != fxFailure {
			t.Errorf("create %q: status %d %q, want failure (%d)", name, code, msg, fxFailure)
		}
		checkMessage(t, "create "+name, code, msg, root)
		code, msg = c.statusOf(fxpStat, name)
		if code != fxFailure {
			t.Errorf("stat %q: status %d %q, want failure (%d)", name, code, msg, fxFailure)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("root contains %v (err %v), want nothing created", entries, err)
	}
}
