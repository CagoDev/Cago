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

// Config holds what Connect needs to authenticate both ends.
type Config struct {
	// PrivateKey is the client's private key as an OpenSSH PEM block.
	PrivateKey []byte
	// KnownHostKey is the VM's recorded host key as an authorized_keys line.
	// When empty, any host key is accepted (trust on first use).
	KnownHostKey []byte
}

// Client is an SSH connection to a VM.
type Client struct {
	client  *ssh.Client
	hostKey []byte
}

// Connect performs the SSH handshake over conn, which is already connected to
// the VM's SSH port. Connect takes ownership of conn: it is closed when
// Connect fails or when the returned Client is closed.
func Connect(ctx context.Context, conn net.Conn, cfg Config) (*Client, error) {
	signer, err := ssh.ParsePrivateKey(cfg.PrivateKey)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	var known ssh.PublicKey
	// On first use only ed25519 is accepted, so the recorded key does not
	// depend on x/crypto's preference order.
	hostKeyAlgorithms := []string{ssh.KeyAlgoED25519}
	if len(cfg.KnownHostKey) > 0 {
		known, _, _, _, err = ssh.ParseAuthorizedKey(cfg.KnownHostKey)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("parse known host key: %w", err)
		}
		// Ask for the recorded key's algorithm, so a VM offering several
		// host keys presents the recorded one.
		hostKeyAlgorithms = []string{known.Type()}
	}
	var hostKey []byte
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(conn, "vm", &ssh.ClientConfig{
		User:              User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyAlgorithms: hostKeyAlgorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if known != nil && !bytes.Equal(known.Marshal(), key.Marshal()) {
				return ErrHostKeyMismatch
			}
			hostKey = ssh.MarshalAuthorizedKey(key)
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
	return &Client{client: ssh.NewClient(sc, chans, reqs), hostKey: hostKey}, nil
}

// HostKey returns the host key the VM presented, as an authorized_keys line.
// The caller records it on first use and passes it as Config.KnownHostKey on
// later connections.
func (c *Client) HostKey() []byte {
	return c.hostKey
}

// Close closes the connection.
func (c *Client) Close() error {
	return c.client.Close()
}
