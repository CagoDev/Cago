// Package seed generates the cloud-init NoCloud seed that initialises a
// virtual machine on its first boot.
//
// The seed is an ISO9660 image labelled "cidata" containing the files
// user-data, meta-data and network-config. It creates the account User with
// SSH key login, disables SSH password login and installs sshfs; it performs
// no other provisioning.
package seed

import (
	"crypto/ed25519"
	"encoding/pem"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"golang.org/x/crypto/ssh"
)

// User is the name of the account the seed creates in the guest. It is the
// only account that can log in over SSH. Its home directory is /home/cago.
const User = "cago"

// Config describes the virtual machine the seed is generated for.
type Config struct {
	// InstanceID identifies this instance to cloud-init. It consists of
	// ASCII letters, digits, '.', '_' and '-', and does not start with '.'.
	InstanceID string
	// Hostname is the guest's host name: a single DNS label of 1 to 63
	// ASCII letters, digits and '-', neither starting nor ending with '-'.
	Hostname string
	// MACAddress is the unicast EUI-48 address of the guest's NIC. The seed
	// configures that NIC as eth0 with DHCPv4.
	MACAddress net.HardwareAddr
	// AuthorizedKey is the SSH public key allowed to log in as User.
	AuthorizedKey ssh.PublicKey
	// HostKey is the guest's SSH host key. It replaces every host key of the
	// image, so the host knows the guest's identity before connecting.
	//
	// The seed image contains this private key in its user-data file and
	// must be stored with permissions that only let the current user read it.
	HostKey ed25519.PrivateKey
}

// Build validates cfg and returns the seed ISO image for it.
func Build(cfg Config) ([]byte, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid seed config: %w", err)
	}
	userData, err := encodeUserData(cfg)
	if err != nil {
		return nil, err
	}
	metaData, err := encodeMetaData(cfg)
	if err != nil {
		return nil, err
	}
	networkConfig, err := encodeNetworkConfig(cfg)
	if err != nil {
		return nil, err
	}
	return writeImage([]seedFile{
		{"user-data", userData},
		{"meta-data", metaData},
		{"network-config", networkConfig},
	})
}

// volumeLabel is the volume identifier by which cloud-init recognises a
// NoCloud seed.
const volumeLabel = "cidata"

// seedFile is a file in the root directory of the seed image.
type seedFile struct {
	name string
	data []byte
}

// cloudConfig is the content of the user-data file after its
// "#cloud-config" header line.
type cloudConfig struct {
	Users          []cloudUser `yaml:"users"`
	SSHPwauth      bool        `yaml:"ssh_pwauth"`
	PackageUpdate  bool        `yaml:"package_update"`
	Packages       []string    `yaml:"packages"`
	SSHKeys        hostKeys    `yaml:"ssh_keys"`
	SSHDeleteKeys  bool        `yaml:"ssh_deletekeys"`
	SSHGenKeyTypes []string    `yaml:"ssh_genkeytypes"`
}

// hostKeys is the cloud-config ssh_keys map: the host key pair that
// cloud-init writes to /etc/ssh/ssh_host_ed25519_key{,.pub}.
type hostKeys struct {
	ED25519Private string `yaml:"ed25519_private"`
	ED25519Public  string `yaml:"ed25519_public"`
}

// cloudUser is an entry of the cloud-config users list.
type cloudUser struct {
	Name              string   `yaml:"name"`
	HomeDir           string   `yaml:"homedir"`
	Shell             string   `yaml:"shell"`
	Sudo              string   `yaml:"sudo"`
	LockPasswd        bool     `yaml:"lock_passwd"`
	SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys"`
}

// encodeUserData returns the user-data file for cfg.
func encodeUserData(cfg Config) ([]byte, error) {
	hostKey, err := encodeHostKeys(cfg.HostKey)
	if err != nil {
		return nil, err
	}
	body, err := yaml.Marshal(cloudConfig{
		// Listing users without "default" also suppresses the image's
		// default account, so User is the only account created.
		Users: []cloudUser{{
			Name:              User,
			HomeDir:           "/home/" + User,
			Shell:             "/bin/bash",
			Sudo:              "ALL=(ALL) NOPASSWD:ALL",
			LockPasswd:        true,
			SSHAuthorizedKeys: []string{authorizedKeyLine(cfg.AuthorizedKey)},
		}},
		SSHPwauth: false,
		// Debian cloud images ship without package lists, so they must be
		// fetched before anything can be installed.
		PackageUpdate: true,
		// sshfs serves the reverse-sshfs directory mounts.
		Packages: []string{"sshfs"},
		// The injected host key replaces every host key of the image, so
		// the guest offers only the key the host already knows.
		SSHKeys:       hostKey,
		SSHDeleteKeys: true,
		// cloud-init generates no host keys when ssh_keys is given. The
		// list still names only ed25519 so that no other type could be
		// generated; the schema does not allow an empty list.
		SSHGenKeyTypes: []string{"ed25519"},
	})
	if err != nil {
		return nil, fmt.Errorf("encoding user-data: %w", err)
	}
	return append([]byte("#cloud-config\n"), body...), nil
}

// encodeHostKeys returns the ssh_keys entries for the host key key: the
// private key in OpenSSH PEM format and the public key as an authorized_keys
// line.
func encodeHostKeys(key ed25519.PrivateKey) (hostKeys, error) {
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		return hostKeys{}, fmt.Errorf("encoding host private key: %w", err)
	}
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		return hostKeys{}, fmt.Errorf("encoding host public key: %w", err)
	}
	return hostKeys{
		ED25519Private: string(pem.EncodeToMemory(block)),
		ED25519Public:  authorizedKeyLine(pub),
	}, nil
}

// authorizedKeyLine returns key as an authorized_keys line without options,
// comment or line terminator.
func authorizedKeyLine(key ssh.PublicKey) string {
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n")
}

// metaData is the content of the meta-data file.
type metaData struct {
	InstanceID    string `yaml:"instance-id"`
	LocalHostname string `yaml:"local-hostname"`
}

// encodeMetaData returns the meta-data file for cfg.
func encodeMetaData(cfg Config) ([]byte, error) {
	data, err := yaml.Marshal(metaData{
		InstanceID:    cfg.InstanceID,
		LocalHostname: cfg.Hostname,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding meta-data: %w", err)
	}
	return data, nil
}

// guestInterface is the name the seed gives the guest's NIC.
const guestInterface = "eth0"

// networkConfig is the content of the network-config file (network config
// version 2).
type networkConfig struct {
	Version   int                 `yaml:"version"`
	Ethernets map[string]ethernet `yaml:"ethernets"`
}

// ethernet is an entry of the network config ethernets map.
type ethernet struct {
	Match   ethernetMatch `yaml:"match"`
	SetName string        `yaml:"set-name"`
	DHCP4   bool          `yaml:"dhcp4"`
}

// ethernetMatch selects the device an ethernet entry applies to.
type ethernetMatch struct {
	// MACAddress is quoted because YAML 1.1, which cloud-init's parser
	// implements, reads a MAC address made of decimal digits, such as
	// 52:54:00:12:34:56, as a base-60 integer.
	MACAddress quotedString `yaml:"macaddress"`
}

// quotedString is a string that is always encoded as a double-quoted YAML
// scalar, so that no YAML parser resolves it to another type.
type quotedString string

// MarshalYAML implements yaml.BytesMarshaler. The encoder parses the
// returned text as a YAML document; Go's quoted-string escapes are a subset
// of YAML's double-quoted escapes, so the result is the same string.
func (s quotedString) MarshalYAML() ([]byte, error) {
	return []byte(strconv.Quote(string(s))), nil
}

// encodeNetworkConfig returns the network-config file for cfg: DHCPv4 on the
// NIC with cfg.MACAddress, renamed to guestInterface.
//
// The NIC is matched by MAC address and renamed with set-name because every
// cloud-init network renderer supports that combination, whereas matching by
// driver or by name glob only works when the configuration is passed through
// to netplan.
func encodeNetworkConfig(cfg Config) ([]byte, error) {
	data, err := yaml.Marshal(networkConfig{
		Version: 2,
		Ethernets: map[string]ethernet{
			guestInterface: {
				Match:   ethernetMatch{MACAddress: quotedString(cfg.MACAddress.String())},
				SetName: guestInterface,
				DHCP4:   true,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encoding network-config: %w", err)
	}
	return data, nil
}
