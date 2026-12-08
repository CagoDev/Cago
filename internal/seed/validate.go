package seed

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"
)

// maxHostnameLength is the longest DNS label (RFC 1123 §2.1).
const maxHostnameLength = 63

// validate reports whether cfg can be turned into a working seed. Errors name
// the offending Config field.
func (cfg Config) validate() error {
	if err := validateInstanceID(cfg.InstanceID); err != nil {
		return fmt.Errorf("InstanceID %q: %w", cfg.InstanceID, err)
	}
	if err := validateHostname(cfg.Hostname); err != nil {
		return fmt.Errorf("Hostname %q: %w", cfg.Hostname, err)
	}
	if err := validateMAC(cfg.MACAddress); err != nil {
		return fmt.Errorf("MACAddress %q: %w", cfg.MACAddress, err)
	}
	if err := validateHostKey(cfg.HostKey); err != nil {
		return fmt.Errorf("HostKey: %w", err)
	}
	if cfg.AuthorizedKey == nil {
		return errors.New("AuthorizedKey: is nil")
	}
	// A certificate would need a cert-authority line, not a key line.
	if _, ok := cfg.AuthorizedKey.(*ssh.Certificate); ok {
		return errors.New("AuthorizedKey: is a certificate, want a plain public key")
	}
	return nil
}

// validateHostname checks that name is a single DNS label as defined by
// RFC 1123: 1 to 63 ASCII letters, digits and hyphens, neither starting nor
// ending with a hyphen.
func validateHostname(name string) error {
	if name == "" || len(name) > maxHostnameLength {
		return fmt.Errorf("must be 1 to %d characters long", maxHostnameLength)
	}
	for _, r := range name {
		if !isASCIIAlphanumeric(r) && r != '-' {
			return fmt.Errorf("contains %q; only ASCII letters, digits and '-' are allowed", r)
		}
	}
	if name[0] == '-' || name[len(name)-1] == '-' {
		return errors.New("must not start or end with '-'")
	}
	return nil
}

// validateInstanceID checks that id is usable as cloud-init's instance ID,
// which cloud-init also uses as a directory name under
// /var/lib/cloud/instances. It must consist of ASCII letters, digits, '.',
// '_' and '-', and must not start with '.'.
func validateInstanceID(id string) error {
	if id == "" {
		return errors.New("is empty")
	}
	for _, r := range id {
		if !isASCIIAlphanumeric(r) && !strings.ContainsRune("._-", r) {
			return fmt.Errorf("contains %q; only ASCII letters, digits, '.', '_' and '-' are allowed", r)
		}
	}
	if id[0] == '.' {
		return errors.New("must not start with '.'")
	}
	return nil
}

// validateHostKey checks that key is a complete ed25519 private key whose
// public half matches its seed, so that the key pair written to the guest is
// consistent.
func validateHostKey(key ed25519.PrivateKey) error {
	if len(key) != ed25519.PrivateKeySize {
		return fmt.Errorf("is %d bytes long, want an ed25519 private key of %d bytes", len(key), ed25519.PrivateKeySize)
	}
	want := ed25519.NewKeyFromSeed(key.Seed())
	if !want.Equal(key) {
		return errors.New("public half does not match the private seed")
	}
	return nil
}

// macLength is the length in bytes of an EUI-48 MAC address.
const macLength = 6

// validateMAC checks that mac is a unicast EUI-48 address, the kind a NIC
// can be given.
func validateMAC(mac net.HardwareAddr) error {
	if len(mac) != macLength {
		return fmt.Errorf("is %d bytes long, want %d", len(mac), macLength)
	}
	// The least significant bit of the first octet marks group addresses,
	// which include broadcast (IEEE 802-2014 §8.2).
	if mac[0]&0x01 != 0 {
		return errors.New("is a multicast address, want unicast")
	}
	return nil
}

// isASCIIAlphanumeric reports whether r is an ASCII letter or digit.
func isASCIIAlphanumeric(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}
