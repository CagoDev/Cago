// Package guestssh is the SSH client the CLI uses to enter a VM or run one
// command in it: key generation, host key verification, PTY handling, window
// size synchronisation and exit status conversion.
package guestssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"

	"golang.org/x/crypto/ssh"
)

// User is the fixed user name inside every VM.
const User = "cago"

// KeyPair is an ed25519 key pair in OpenSSH formats.
type KeyPair struct {
	// PrivateKey is the private key as an OpenSSH PEM block.
	PrivateKey []byte
	// AuthorizedKey is the public key as an authorized_keys line.
	AuthorizedKey []byte
}

// GenerateKey generates a new ed25519 key pair.
func GenerateKey() (KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, fmt.Errorf("generate ed25519 key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return KeyPair{}, fmt.Errorf("marshal private key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return KeyPair{}, fmt.Errorf("convert public key: %w", err)
	}
	return KeyPair{
		PrivateKey:    pem.EncodeToMemory(block),
		AuthorizedKey: ssh.MarshalAuthorizedKey(sshPub),
	}, nil
}

// ErrHostKeyMismatch is returned by Connect when the VM presents a host key
// that differs from the recorded one.
var ErrHostKeyMismatch = errors.New("host key does not match the recorded key")

// ErrNoKnownHostKey is returned by Connect when Config.KnownHostKey is empty.
// The VM's host key is generated and recorded when the VM is created, so a
// connection without it is never trusted.
var ErrNoKnownHostKey = errors.New("no recorded host key for the VM")

// Config holds what Connect needs to authenticate both ends.
type Config struct {
	// PrivateKey is the client's private key as an OpenSSH PEM block.
	PrivateKey []byte
	// KnownHostKey is the VM's recorded host key as an authorized_keys line.
	// It is required: the VM must present exactly this key.
	KnownHostKey []byte
}

// Client is an SSH connection to a VM.
type Client struct {
	client *ssh.Client
}

// Connect performs the SSH handshake over conn, which is already connected to
// the VM's SSH port. Connect takes ownership of conn: it is closed when
// Connect fails or when the returned Client is closed.
func Connect(ctx context.Context, conn net.Conn, cfg Config) (*Client, error) {
	if len(cfg.KnownHostKey) == 0 {
		conn.Close()
		return nil, ErrNoKnownHostKey
	}
	signer, err := ssh.ParsePrivateKey(cfg.PrivateKey)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	known, _, _, _, err := ssh.ParseAuthorizedKey(cfg.KnownHostKey)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("parse known host key: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(conn, "vm", &ssh.ClientConfig{
		User: User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// Ask for the recorded key's algorithm, so that a VM offering several
		// host keys presents the recorded one.
		HostKeyAlgorithms: []string{known.Type()},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(known.Marshal(), key.Marshal()) {
				return ErrHostKeyMismatch
			}
			return nil
		},
	})
	if !stop() {
		// conn was closed because ctx ended.
		if sc != nil {
			sc.Close()
		}
		return nil, ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ssh handshake: %w", err)
	}
	return &Client{client: ssh.NewClient(sc, chans, reqs)}, nil
}

// SSHClient returns the underlying SSH connection, for callers that open
// their own sessions on it, such as internal/mount. The caller must not close
// it separately: Close on the Client closes it. Sessions opened on it are the
// caller's responsibility, and they end when the connection is closed,
// including when an Exec or Shell on the Client is canceled.
func (c *Client) SSHClient() *ssh.Client {
	return c.client
}

// Close closes the connection.
func (c *Client) Close() error {
	return c.client.Close()
}
