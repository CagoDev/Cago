package app

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/CagoDev/cago/internal/guestssh"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/platform"
	"golang.org/x/crypto/ssh"
)

// Files of the user's key pair in the store's SSH directory (architecture
// §4.4.1).
const (
	privateKeyFile = "id_ed25519"
	publicKeyFile  = "id_ed25519.pub"
)

// userKey returns the private key (an OpenSSH PEM block) and the public key
// of the user's key pair, generating the pair on first use. The SSH
// directory is made accessible to the current user only before the private
// key is written into it.
func (s *Service) userKey() (private []byte, public ssh.PublicKey, err error) {
	path := s.userKeyPath()
	private, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		private, err = createUserKey(s.cfg.Store.SSHDir())
	}
	if err != nil {
		return nil, nil, l10n.Wrap(err, msgUserKey, nil)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		return nil, nil, l10n.Wrap(err, msgUserKeyAt, l10n.Data{"Path": path})
	}
	return private, signer.PublicKey(), nil
}

// userKeyPath returns the path of the user's private key.
func (s *Service) userKeyPath() string {
	return filepath.Join(s.cfg.Store.SSHDir(), privateKeyFile)
}

// createUserKey generates the user's key pair in dir and returns the private
// key. If another process creates the key at the same time, the key that
// was stored first is returned, so every caller uses the same key.
func createUserKey(dir string) ([]byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := restrictToCurrentUser(dir); err != nil {
		return nil, err
	}
	pair, err := guestssh.GenerateKey()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, privateKeyFile)
	if err := publishNew(path, pair.PrivateKey); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return os.ReadFile(path)
		}
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, publicKeyFile), pair.AuthorizedKey, 0o644); err != nil {
		return nil, err
	}
	return pair.PrivateKey, nil
}

// publishNew creates the file at path with data, failing with an error
// wrapping fs.ErrExist if it exists. The file appears complete or not at
// all: data is written to a temporary file that is then hard-linked to
// path, which needs a file system with hard links (NTFS; see Config.Store).
func publishNew(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-"+rand.Text())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	err := os.Link(tmp, path)
	// Once linked, the file is published; a temporary name left behind
	// is only clutter.
	_ = os.Remove(tmp)
	return err
}

// restrictToCurrentUser makes path accessible to the current user only. On
// systems without ACL support it falls back to permission bits (0700 for a
// directory, 0600 for a file).
func restrictToCurrentUser(path string) error {
	err := platform.RestrictToCurrentUser(path)
	if !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if info.IsDir() {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}
