// Package mount shares a host directory with the guest: an SFTP server that
// is confined to one directory, and reverse sshfs, which mounts that server
// inside the guest over an SSH session.
package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/sftp"
)

// Serve serves dir over conn using the SFTP protocol until the client closes
// the connection or ctx is cancelled. The SFTP path "/" is dir itself; no
// file outside dir is reachable. Serve returns nil when the client ends the
// session normally and ctx.Err() when ctx is cancelled. conn is closed when
// Serve returns.
func Serve(ctx context.Context, conn io.ReadWriteCloser, dir string) error {
	h, err := newHandler(dir)
	if err != nil {
		conn.Close()
		return err
	}
	defer h.root.Close()
	return h.serve(ctx, conn)
}

// handler implements the pkg/sftp request server handlers on top of an
// os.Root, which refuses any access that would leave the directory.
type handler struct {
	root *os.Root
	// errEscapes is the error os.Root reports for a path or link that leads
	// outside the root. The os package does not export it, so it is obtained
	// from a probe when the handler is created.
	errEscapes error
}

func newHandler(dir string) (*handler, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open mount root: %w", err)
	}
	h := &handler{root: root}
	var pe *fs.PathError
	if _, err := root.Lstat(".."); errors.As(err, &pe) {
		h.errEscapes = pe.Err
	}
	return h, nil
}

func (h *handler) serve(ctx context.Context, conn io.ReadWriteCloser) error {
	srv := sftp.NewRequestServer(conn, sftp.Handlers{
		FileGet:  h,
		FilePut:  h,
		FileCmd:  h,
		FileList: h,
	})
	defer srv.Close()
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()

	err := srv.Serve()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	// The client may disconnect with files still open, which pkg/sftp reports
	// as io.ErrUnexpectedEOF.
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) {
		return nil
	}
	return fmt.Errorf("sftp server: %w", err)
}

// errInvalidName reports an SFTP path that contains characters Windows file
// names cannot hold. pkg/sftp sends it as a failure with this message.
var errInvalidName = errors.New("invalid file name")

// rootName converts an SFTP path into a name relative to the root. It
// rejects names that Windows cannot store, which os.Root would otherwise
// report as leaving the root.
func rootName(p string) (string, error) {
	rel := path.Clean("/" + p)[1:]
	if strings.ContainsFunc(rel, func(r rune) bool {
		return r < 0x20 || strings.ContainsRune(`:*?<>|"\`, r)
	}) {
		return "", errInvalidName
	}
	if rel == "" {
		return ".", nil
	}
	return filepath.FromSlash(rel), nil
}

// sftpError converts a host error into one that pkg/sftp reports with the
// matching SFTP status code and a fixed message. pkg/sftp sends the error text
// to the client, and host errors carry host paths, so the original error is
// never passed on. pkg/sftp also only recognises POSIX errno values: Windows
// errors such as ERROR_ACCESS_DENIED would otherwise all become a generic
// failure. Paths and links that would leave the root are reported as
// permission denied.
func (h *handler) sftpError(err error) error {
	switch {
	case err == nil:
		return nil
	case err == io.EOF, err == errInvalidName:
		return err
	case errors.Is(err, sftp.ErrSSHFxOpUnsupported):
		return sftp.ErrSSHFxOpUnsupported
	case h.errEscapes != nil && errors.Is(err, h.errEscapes):
		return sftp.ErrSSHFxPermissionDenied
	case errors.Is(err, fs.ErrNotExist):
		return sftp.ErrSSHFxNoSuchFile
	case errors.Is(err, fs.ErrPermission):
		return sftp.ErrSSHFxPermissionDenied
	}
	return sftp.ErrSSHFxFailure
}

// Fileread implements sftp.FileReader.
func (h *handler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	name, err := rootName(r.Filepath)
	if err != nil {
		return nil, err
	}
	f, err := h.root.Open(name)
	if err != nil {
		return nil, h.sftpError(err)
	}
	return &file{h: h, f: f}, nil
}

// file is an open host file whose errors are converted with sftpError.
type file struct {
	h *handler
	f *os.File
	// appending is set for files opened with the SFTP append flag: every
	// write goes to the end of the file, whatever offset the client sends.
	appending bool
}

// ReadAt implements io.ReaderAt.
func (f *file) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.f.ReadAt(p, off)
	return n, f.h.sftpError(err)
}

// WriteAt implements io.WriterAt.
func (f *file) WriteAt(p []byte, off int64) (int, error) {
	if f.appending {
		n, err := f.f.Write(p) // the file is opened with O_APPEND
		return n, f.h.sftpError(err)
	}
	n, err := f.f.WriteAt(p, off)
	return n, f.h.sftpError(err)
}

// Close implements io.Closer.
func (f *file) Close() error {
	return f.h.sftpError(f.f.Close())
}

// Filewrite implements sftp.FileWriter.
func (h *handler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	return h.OpenFile(r)
}

// OpenFile implements sftp.OpenFileWriter.
func (h *handler) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	name, err := rootName(r.Filepath)
	if err != nil {
		return nil, err
	}
	f, err := h.root.OpenFile(name, openFlags(r.Pflags()), 0o666)
	if err != nil {
		return nil, h.sftpError(err)
	}
	return &file{h: h, f: f, appending: r.Pflags().Append}, nil
}

// openFlags converts SFTP open flags to os.OpenFile flags.
func openFlags(p sftp.FileOpenFlags) int {
	var flag int
	switch {
	case p.Read && p.Write:
		flag = os.O_RDWR
	case p.Write:
		flag = os.O_WRONLY
	default:
		flag = os.O_RDONLY
	}
	if p.Creat {
		flag |= os.O_CREATE
	}
	if p.Trunc {
		flag |= os.O_TRUNC
	}
	if p.Excl {
		flag |= os.O_EXCL
	}
	if p.Append {
		flag |= os.O_APPEND
	}
	return flag
}

// Filecmd implements sftp.FileCmder.
func (h *handler) Filecmd(r *sftp.Request) error {
	name, err := rootName(r.Filepath)
	if err != nil {
		return err
	}
	switch r.Method {
	case "Setstat":
		return h.sftpError(h.setstat(name, r.AttrFlags(), r.Attributes()))
	case "Mkdir":
		return h.sftpError(h.root.Mkdir(name, 0o777))
	case "Rmdir":
		return h.sftpError(h.remove(name, true))
	case "Remove":
		return h.sftpError(h.remove(name, false))
	case "Rename":
		target, err := rootName(r.Target)
		if err != nil {
			return err
		}
		return h.sftpError(h.rename(name, target))
	}
	return sftp.ErrSSHFxOpUnsupported
}

// rename implements SFTP version 3 rename, which does not replace an existing
// target. On a case-insensitive host file system, a target that differs only
// in case names the file itself; renaming it changes the case of its name.
func (h *handler) rename(name, target string) error {
	if tfi, err := h.root.Lstat(target); err == nil {
		fi, err := h.root.Lstat(name)
		if err != nil {
			return err
		}
		if !os.SameFile(fi, tfi) {
			return fs.ErrExist
		}
	}
	return h.root.Rename(name, target)
}

// setstat applies the attributes that the client set. Owner changes are
// ignored: host files have no POSIX owner.
func (h *handler) setstat(name string, set sftp.FileAttrFlags, attrs *sftp.FileStat) error {
	if set.Size {
		f, err := h.root.OpenFile(name, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		err = f.Truncate(int64(attrs.Size))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if set.Permissions {
		// Only the read-only attribute can be changed: the file becomes
		// read-only when no write bit is set.
		perm := fs.FileMode(0o444)
		if attrs.FileMode().Perm()&0o222 != 0 {
			perm = 0o666
		}
		if err := h.root.Chmod(name, perm); err != nil {
			return err
		}
	}
	if set.Acmodtime {
		atime := time.Unix(int64(attrs.Atime), 0)
		mtime := time.Unix(int64(attrs.Mtime), 0)
		if err := h.root.Chtimes(name, atime, mtime); err != nil {
			return err
		}
	}
	return nil
}

// PosixRename implements sftp.PosixRenameFileCmder: rename that replaces an
// existing target.
func (h *handler) PosixRename(r *sftp.Request) error {
	name, err := rootName(r.Filepath)
	if err != nil {
		return err
	}
	target, err := rootName(r.Target)
	if err != nil {
		return err
	}
	return h.sftpError(h.root.Rename(name, target))
}

// StatVFS implements sftp.StatVFSFileCmder. It describes the host volume that
// holds the root; the requested path does not matter.
func (h *handler) StatVFS(*sftp.Request) (*sftp.StatVFS, error) {
	const blockSize = 4096
	total, free, avail, err := diskSpace(h.root.Name())
	if err != nil {
		return nil, h.sftpError(err)
	}
	return &sftp.StatVFS{
		Bsize:   blockSize,
		Frsize:  blockSize,
		Blocks:  total / blockSize,
		Bfree:   free / blockSize,
		Bavail:  avail / blockSize,
		Namemax: 255,
	}, nil
}

// remove deletes name if it is a directory (dir is true) or anything other
// than a directory (dir is false), as rmdir and unlink do. Links are removed
// themselves, never their targets.
func (h *handler) remove(name string, dir bool) error {
	fi, err := h.root.Lstat(name)
	if err != nil {
		return err
	}
	switch {
	case dir && !fi.IsDir():
		return &fs.PathError{Op: "rmdir", Path: name, Err: syscall.ENOTDIR}
	case !dir && fi.IsDir():
		return &fs.PathError{Op: "remove", Path: name, Err: syscall.EISDIR}
	}
	return h.root.Remove(name)
}

// Filelist implements sftp.FileLister.
func (h *handler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	name, err := rootName(r.Filepath)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "List":
		l, err := h.list(name)
		return l, h.sftpError(err)
	case "Stat":
		fi, err := h.root.Stat(name)
		if err != nil {
			return nil, h.sftpError(err)
		}
		return listerAt{newFileInfo(fi, fi.Mode())}, nil
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

// Lstat implements sftp.LstatFileLister.
func (h *handler) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	name, err := rootName(r.Filepath)
	if err != nil {
		return nil, err
	}
	fi, err := h.root.Lstat(name)
	if err != nil {
		return nil, h.sftpError(err)
	}
	return listerAt{h.linkInfo(name, fi)}, nil
}

// linkInfo adjusts the information about name, as returned without following
// links, for SFTP clients. Go reports Windows reparse points other than
// symbolic links, such as directory junctions, as irregular files, which SFTP
// cannot represent. A reparse point that has a link target (a junction) is
// reported as a symbolic link; any other one (for example a cloud-storage
// placeholder) as the plain file or directory it behaves as.
func (h *handler) linkInfo(name string, fi fs.FileInfo) fileInfo {
	mode := fi.Mode()
	if mode&fs.ModeIrregular != 0 {
		mode &^= fs.ModeIrregular
		if _, err := h.root.Readlink(name); err == nil {
			mode = mode&^fs.ModeType | fs.ModeSymlink
		}
	}
	return newFileInfo(fi, mode)
}

// newFileInfo returns the information reported for a file of type mode. Host
// files have no POSIX permissions. As WSL's drvfs does without metadata,
// files and directories are reported as 0755, or 0555 when they are
// read-only; symbolic links as 0777.
func newFileInfo(fi fs.FileInfo, mode fs.FileMode) fileInfo {
	perm := fs.FileMode(0o755)
	switch {
	case mode&fs.ModeSymlink != 0:
		perm = 0o777
	case mode.Perm()&0o200 == 0:
		perm = 0o555
	}
	return fileInfo{FileInfo: fi, mode: mode&^fs.ModePerm | perm}
}

// fileInfo is the information about a file as reported to the client: an
// fs.FileInfo with an adjusted mode and an owner.
//
// Host files have no POSIX owner, so every file reports the same one, uid and
// gid 0. sshfs -o idmap=user maps the owner of the mount root to the guest
// user, and therefore all files appear to belong to the guest user.
type fileInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

// Mode implements fs.FileInfo.
func (fi fileInfo) Mode() fs.FileMode { return fi.mode }

// Uid implements sftp.FileInfoUidGid.
func (fi fileInfo) Uid() uint32 { return 0 }

// Gid implements sftp.FileInfoUidGid.
func (fi fileInfo) Gid() uint32 { return 0 }

// Readlink implements sftp.ReadlinkFileLister. Only relative targets that
// stay inside the root are revealed, in POSIX form, so that the client
// resolves them to the same file as the host does. Any other target is
// reported as permission denied.
func (h *handler) Readlink(p string) (string, error) {
	name, err := rootName(p)
	if err != nil {
		return "", err
	}
	target, err := h.root.Readlink(name)
	if err != nil {
		return "", h.sftpError(err)
	}
	if !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) ||
		filepath.IsAbs(target) || filepath.VolumeName(target) != "" ||
		strings.HasPrefix(filepath.ToSlash(target), "/") {
		return "", fmt.Errorf("%w: link target leaves the mount", sftp.ErrSSHFxPermissionDenied)
	}
	return filepath.ToSlash(target), nil
}

// list reads the directory name. Entries whose attributes cannot be read are
// left out so that one inaccessible entry does not fail the whole listing.
func (h *handler) list(name string) (sftp.ListerAt, error) {
	d, err := h.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	infos := make(listerAt, 0, len(entries))
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		infos = append(infos, h.linkInfo(filepath.Join(name, e.Name()), fi))
	}
	return infos, nil
}

// listerAt implements sftp.ListerAt over a slice.
type listerAt []os.FileInfo

// ListAt implements sftp.ListerAt.
func (l listerAt) ListAt(buf []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(buf, l[offset:])
	if n < len(buf) {
		return n, io.EOF
	}
	return n, nil
}
