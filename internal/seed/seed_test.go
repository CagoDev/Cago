package seed_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"io"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
	"github.com/kdomanski/iso9660"
	"golang.org/x/crypto/ssh"

	"github.com/CagoDev/cago/internal/seed"
)

// testKey is an ed25519 public key in authorized_keys format, without a
// comment: the exact line the seed must authorise.
const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGlv8w2QF0b6m6aJ0Gq0rDqz1p0yQ3f6tR1uY2xQe4mA"

// validConfig returns a Config in which every field is valid.
func validConfig() seed.Config {
	// The comment must not appear in the generated authorized key.
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(testKey + " cago@host"))
	if err != nil {
		panic(err)
	}
	return seed.Config{
		InstanceID:    "iid-work-1",
		Hostname:      "work",
		MACAddress:    net.HardwareAddr{0x52, 0x54, 0x00, 0x12, 0x34, 0x56},
		AuthorizedKey: key,
		HostKey:       testHostKey(),
	}
}

// testHostKey returns a fixed ed25519 private key for the guest.
func testHostKey() ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))
}

// ed25519AuthorizedKeyLine returns the authorized_keys line, without a
// comment, of the ed25519 public key pub, built from the key's wire format
// (RFC 8709 §4): the string "ssh-ed25519" and the 32-byte key, each preceded
// by its length as a big-endian uint32.
func ed25519AuthorizedKeyLine(pub ed25519.PublicKey) string {
	var blob []byte
	blob = binary.BigEndian.AppendUint32(blob, uint32(len("ssh-ed25519")))
	blob = append(blob, "ssh-ed25519"...)
	blob = binary.BigEndian.AppendUint32(blob, uint32(len(pub)))
	blob = append(blob, pub...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}

// readISO parses an ISO image and returns its volume label and the contents
// of the files in its root directory, keyed by name.
func readISO(t *testing.T, image []byte) (string, map[string][]byte) {
	t.Helper()
	img, err := iso9660.OpenImage(bytes.NewReader(image))
	if err != nil {
		t.Fatalf("OpenImage: %v", err)
	}
	label, err := img.Label()
	if err != nil {
		t.Fatalf("Label: %v", err)
	}
	root, err := img.RootDir()
	if err != nil {
		t.Fatalf("RootDir: %v", err)
	}
	children, err := root.GetChildren()
	if err != nil {
		t.Fatalf("GetChildren: %v", err)
	}
	files := make(map[string][]byte)
	for _, c := range children {
		if c.IsDir() {
			t.Fatalf("unexpected directory %q in seed image", c.Name())
		}
		data, err := io.ReadAll(c.Reader())
		if err != nil {
			t.Fatalf("reading %q: %v", c.Name(), err)
		}
		files[c.Name()] = data
	}
	return label, files
}

// build runs seed.Build with cfg and returns the files of the resulting image.
func build(t *testing.T, cfg seed.Config) map[string][]byte {
	t.Helper()
	image, err := seed.Build(cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	_, files := readISO(t, image)
	return files
}

func TestBuildImageHasCidataLabelAndSeedFiles(t *testing.T) {
	t.Parallel()
	image, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	label, files := readISO(t, image)
	if label != "cidata" {
		t.Errorf("volume label = %q, want %q", label, "cidata")
	}
	var names []string
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{"meta-data", "network-config", "user-data"}
	if !slices.Equal(names, want) {
		t.Errorf("files = %q, want %q", names, want)
	}
}

func TestBuildMetaDataNamesInstanceAndHost(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var meta struct {
		InstanceID    string `yaml:"instance-id"`
		LocalHostname string `yaml:"local-hostname"`
	}
	if err := yaml.Unmarshal(files["meta-data"], &meta); err != nil {
		t.Fatalf("parsing meta-data: %v\n%s", err, files["meta-data"])
	}
	if meta.InstanceID != "iid-work-1" {
		t.Errorf("instance-id = %q, want %q", meta.InstanceID, "iid-work-1")
	}
	if meta.LocalHostname != "work" {
		t.Errorf("local-hostname = %q, want %q", meta.LocalHostname, "work")
	}
}

func TestBuildUserDataStartsWithCloudConfigHeader(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	first, _, _ := bytes.Cut(files["user-data"], []byte("\n"))
	if string(first) != "#cloud-config" {
		t.Errorf("first line of user-data = %q, want %q", first, "#cloud-config")
	}
}

// cloudUser is the subset of a cloud-config users entry that Cago sets.
type cloudUser struct {
	Name              string   `yaml:"name"`
	HomeDir           string   `yaml:"homedir"`
	Shell             string   `yaml:"shell"`
	Sudo              string   `yaml:"sudo"`
	LockPasswd        *bool    `yaml:"lock_passwd"`
	SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys"`
}

// parseUserData decodes the user-data file into v.
func parseUserData(t *testing.T, files map[string][]byte, v any) {
	t.Helper()
	if err := yaml.Unmarshal(files["user-data"], v); err != nil {
		t.Fatalf("parsing user-data: %v\n%s", err, files["user-data"])
	}
}

func TestBuildUserDataCreatesOnlyTheCagoUser(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc struct {
		Users []cloudUser `yaml:"users"`
	}
	parseUserData(t, files, &doc)
	if len(doc.Users) != 1 {
		t.Fatalf("users has %d entries, want exactly 1 (no default user)\n%s", len(doc.Users), files["user-data"])
	}
	u := doc.Users[0]
	checks := []struct{ field, got, want string }{
		{"name", u.Name, "cago"},
		{"homedir", u.HomeDir, "/home/cago"},
		{"shell", u.Shell, "/bin/bash"},
		{"sudo", u.Sudo, "ALL=(ALL) NOPASSWD:ALL"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("user %s = %q, want %q", c.field, c.got, c.want)
		}
	}
	if u.LockPasswd == nil || !*u.LockPasswd {
		t.Errorf("user lock_passwd = %v, want true", u.LockPasswd)
	}
	if !slices.Equal(u.SSHAuthorizedKeys, []string{testKey}) {
		t.Errorf("user ssh_authorized_keys = %q, want [%q]", u.SSHAuthorizedKeys, testKey)
	}
}

func TestBuildUserDataDisablesSSHPasswordAuthentication(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc struct {
		SSHPwauth *bool `yaml:"ssh_pwauth"`
	}
	parseUserData(t, files, &doc)
	if doc.SSHPwauth == nil || *doc.SSHPwauth {
		t.Errorf("ssh_pwauth = %v, want false\n%s", doc.SSHPwauth, files["user-data"])
	}
}

func TestBuildUserDataInstallsSSHFS(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc struct {
		PackageUpdate *bool    `yaml:"package_update"`
		Packages      []string `yaml:"packages"`
	}
	parseUserData(t, files, &doc)
	if doc.PackageUpdate == nil || !*doc.PackageUpdate {
		t.Errorf("package_update = %v, want true", doc.PackageUpdate)
	}
	if !slices.Equal(doc.Packages, []string{"sshfs"}) {
		t.Errorf("packages = %q, want [sshfs]", doc.Packages)
	}
}

func TestBuildUserDataContainsNothingElse(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc map[string]any
	parseUserData(t, files, &doc)
	var keys []string
	for k := range doc {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"package_update", "packages", "ssh_deletekeys", "ssh_genkeytypes", "ssh_keys", "ssh_pwauth", "users"}
	if !slices.Equal(keys, want) {
		t.Errorf("user-data top-level keys = %q, want %q", keys, want)
	}
}

func TestBuildNetworkConfigUsesDHCPOnTheNICWithTheGivenMAC(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	type ethernet struct {
		Match   map[string]string `yaml:"match"`
		SetName string            `yaml:"set-name"`
		DHCP4   *bool             `yaml:"dhcp4"`
	}
	var doc struct {
		Version   int                 `yaml:"version"`
		Ethernets map[string]ethernet `yaml:"ethernets"`
	}
	if err := yaml.Unmarshal(files["network-config"], &doc); err != nil {
		t.Fatalf("parsing network-config: %v\n%s", err, files["network-config"])
	}
	if doc.Version != 2 {
		t.Errorf("version = %d, want 2", doc.Version)
	}
	if len(doc.Ethernets) != 1 {
		t.Fatalf("ethernets has %d entries, want 1\n%s", len(doc.Ethernets), files["network-config"])
	}
	for id, eth := range doc.Ethernets {
		// Matching by MAC and renaming works with every cloud-init network
		// renderer, not only netplan.
		if !maps.Equal(eth.Match, map[string]string{"macaddress": "52:54:00:12:34:56"}) {
			t.Errorf("ethernets.%s.match = %v, want macaddress 52:54:00:12:34:56", id, eth.Match)
		}
		if eth.SetName != "eth0" {
			t.Errorf("ethernets.%s.set-name = %q, want eth0", id, eth.SetName)
		}
		if eth.DHCP4 == nil || !*eth.DHCP4 {
			t.Errorf("ethernets.%s.dhcp4 = %v, want true", id, eth.DHCP4)
		}
	}
}

func TestBuildRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		field  string // the Config field the error must name
		modify func(*seed.Config)
	}{
		{"nil key", "AuthorizedKey", func(c *seed.Config) { c.AuthorizedKey = nil }},
		{"certificate instead of key", "AuthorizedKey", func(c *seed.Config) {
			c.AuthorizedKey = &ssh.Certificate{Key: c.AuthorizedKey, CertType: ssh.UserCert}
		}},
		{"nil host key", "HostKey", func(c *seed.Config) { c.HostKey = nil }},
		{"host key of wrong length", "HostKey", func(c *seed.Config) { c.HostKey = c.HostKey[:ed25519.SeedSize] }},
		{"host key with mismatched public half", "HostKey", func(c *seed.Config) {
			other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x24}, ed25519.SeedSize))
			c.HostKey = append(slices.Clone(c.HostKey[:ed25519.SeedSize]), other[ed25519.SeedSize:]...)
		}},
		{"nil MAC", "MACAddress", func(c *seed.Config) { c.MACAddress = nil }},
		{"EUI-64 MAC", "MACAddress", func(c *seed.Config) {
			c.MACAddress = net.HardwareAddr{0x52, 0x54, 0x00, 0x12, 0x34, 0x56, 0x78, 0x9a}
		}},
		{"multicast MAC", "MACAddress", func(c *seed.Config) {
			c.MACAddress = net.HardwareAddr{0x01, 0x00, 0x5e, 0x00, 0x00, 0x01}
		}},
		{"broadcast MAC", "MACAddress", func(c *seed.Config) {
			c.MACAddress = net.HardwareAddr{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
		}},
		{"empty instance id", "InstanceID", func(c *seed.Config) { c.InstanceID = "" }},
		{"instance id with slash", "InstanceID", func(c *seed.Config) { c.InstanceID = "a/b" }},
		{"instance id of dot-dot", "InstanceID", func(c *seed.Config) { c.InstanceID = ".." }},
		{"instance id with space", "InstanceID", func(c *seed.Config) { c.InstanceID = "iid 1" }},
		{"instance id with newline", "InstanceID", func(c *seed.Config) { c.InstanceID = "iid\nfoo: bar" }},
		{"empty hostname", "Hostname", func(c *seed.Config) { c.Hostname = "" }},
		{"hostname with space", "Hostname", func(c *seed.Config) { c.Hostname = "my vm" }},
		{"hostname with newline", "Hostname", func(c *seed.Config) { c.Hostname = "work\nfoo: bar" }},
		{"hostname with colon", "Hostname", func(c *seed.Config) { c.Hostname = "work:1" }},
		{"hostname with underscore", "Hostname", func(c *seed.Config) { c.Hostname = "my_vm" }},
		{"hostname with dot", "Hostname", func(c *seed.Config) { c.Hostname = "work.example" }},
		{"hostname non-ASCII", "Hostname", func(c *seed.Config) { c.Hostname = "wörk" }},
		{"hostname leading hyphen", "Hostname", func(c *seed.Config) { c.Hostname = "-work" }},
		{"hostname trailing hyphen", "Hostname", func(c *seed.Config) { c.Hostname = "work-" }},
		{"hostname of 64 characters", "Hostname", func(c *seed.Config) { c.Hostname = strings.Repeat("a", 64) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validConfig()
			tt.modify(&cfg)
			image, err := seed.Build(cfg)
			if err == nil {
				t.Fatalf("Build(%#v) returned no error and %d bytes, want error", cfg, len(image))
			}
			// Every other field of cfg is valid, so the error must be about
			// the modified one.
			if !strings.Contains(err.Error(), tt.field) {
				t.Errorf("Build error %q does not name field %s", err, tt.field)
			}
		})
	}
}

func TestBuildAcceptsBoundaryValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		instanceID string
		hostname   string
	}{
		{"single-character hostname", "i", "a"},
		{"63-character hostname", "iid-1", strings.Repeat("a", 63)},
		{"hostname with digits, hyphens and capitals", "iid-1", "Work-2-b"},
		{"hostname starting with a digit", "iid-1", "1work"},
		{"instance id with dots and underscores", "iid_work.2-a", "work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validConfig()
			cfg.InstanceID = tt.instanceID
			cfg.Hostname = tt.hostname
			files := build(t, cfg)
			var meta map[string]string
			if err := yaml.Unmarshal(files["meta-data"], &meta); err != nil {
				t.Fatalf("parsing meta-data: %v", err)
			}
			if meta["instance-id"] != tt.instanceID || meta["local-hostname"] != tt.hostname {
				t.Errorf("meta-data = %q, want instance-id %q and local-hostname %q", meta, tt.instanceID, tt.hostname)
			}
		})
	}
}

// The quoting tests guard against values that YAML 1.2 reads as strings but
// YAML 1.1, which cloud-init's parser implements, resolves to booleans,
// numbers or dates. Such values must be written as quoted scalars. Parsing
// the output back with a YAML 1.2 parser cannot detect this, so the tests
// inspect the scalar's token instead.

// assertQuoted fails t unless the scalar at path in the YAML document data
// is written in single or double quotes.
func assertQuoted(t *testing.T, data []byte, path string) {
	t.Helper()
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		t.Fatalf("parsing YAML: %v\n%s", err, data)
	}
	p, err := yaml.PathString(path)
	if err != nil {
		t.Fatal(err)
	}
	node, err := p.FilterFile(file)
	if err != nil {
		t.Fatalf("finding %s: %v\n%s", path, err, data)
	}
	switch node.GetToken().Type {
	case token.SingleQuoteType, token.DoubleQuoteType:
	default:
		t.Errorf("%s is written as %q, want a quoted scalar", path, node.GetToken().Value)
	}
}

func TestBuildQuotesMetaDataThatYAML11ReadsAsNonStrings(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"no", "on", "y", "Off", "0b101", "012", "0x1f", "2024-01-02"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			cfg := validConfig()
			cfg.InstanceID = value
			cfg.Hostname = value
			files := build(t, cfg)
			assertQuoted(t, files["meta-data"], "$.instance-id")
			assertQuoted(t, files["meta-data"], "$.local-hostname")
		})
	}
}

func TestBuildQuotesMACAddress(t *testing.T) {
	t.Parallel()
	// 52:54:00:12:34:56 is a base-60 integer in YAML 1.1.
	files := build(t, validConfig())
	var doc struct {
		Ethernets map[string]any `yaml:"ethernets"`
	}
	if err := yaml.Unmarshal(files["network-config"], &doc); err != nil {
		t.Fatalf("parsing network-config: %v", err)
	}
	for id := range doc.Ethernets {
		assertQuoted(t, files["network-config"], "$.ethernets."+id+".match.macaddress")
	}
}

// TestBuildIsDeterministic checks that the same Config yields the same image,
// so that nothing such as the current time leaks into it. The one exception
// is the host private key: the OpenSSH key format includes a random 32-bit
// check value, so its PEM text differs between calls while encoding the same
// key.
func TestBuildIsDeterministic(t *testing.T) {
	t.Parallel()
	first, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	second, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(first) != len(second) {
		t.Fatalf("image lengths differ: %d and %d", len(first), len(second))
	}
	// Everything up to the end of the root directory: system area, volume
	// descriptors with their dates, path tables and directory records.
	end := (int(pvdRootExtent(t, first)) + 1) * sectorSize
	if !bytes.Equal(first[:end], second[:end]) {
		t.Error("volume structures of two images built from the same Config differ")
	}

	_, a := readISO(t, first)
	_, b := readISO(t, second)
	for _, name := range []string{"meta-data", "network-config"} {
		if !bytes.Equal(a[name], b[name]) {
			t.Errorf("%s differs between two images built from the same Config", name)
		}
	}
	withoutPrivateKey := func(files map[string][]byte) map[string]any {
		var doc map[string]any
		parseUserData(t, files, &doc)
		keys, ok := doc["ssh_keys"].(map[string]any)
		if !ok {
			t.Fatalf("user-data has no ssh_keys map")
		}
		delete(keys, "ed25519_private")
		return doc
	}
	if !reflect.DeepEqual(withoutPrivateKey(a), withoutPrivateKey(b)) {
		t.Error("user-data, apart from the host private key, differs between two images built from the same Config")
	}
}

// ISO9660 layout constants from ECMA-119.
const (
	sectorSize = 2048
	// pvdOffset is the byte offset of the primary volume descriptor, the
	// first volume descriptor, in sector 16 (ECMA-119 6.2.1).
	pvdOffset = 16 * sectorSize
)

// pvdRootExtent returns the extent location of the root directory, read from
// the root directory record in the primary volume descriptor (ECMA-119 8.4.18,
// 9.1.3).
func pvdRootExtent(t *testing.T, image []byte) uint32 {
	t.Helper()
	if len(image) < pvdOffset+sectorSize {
		t.Fatalf("image is %d bytes, too short for a primary volume descriptor", len(image))
	}
	pvd := image[pvdOffset : pvdOffset+sectorSize]
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" {
		t.Fatalf("sector 16 is not a primary volume descriptor: % x", pvd[:7])
	}
	return binary.LittleEndian.Uint32(pvd[156+2:])
}

func TestBuildWritesPathTablesForTheRootDirectory(t *testing.T) {
	t.Parallel()
	image, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	root := pvdRootExtent(t, image)
	pvd := image[pvdOffset:]
	// ECMA-119 8.4.14 to 8.4.17: path table size (both-endian), then the
	// type L table location (little-endian) and the type M table location
	// (big-endian).
	size := binary.LittleEndian.Uint32(pvd[132:])
	if bigSize := binary.BigEndian.Uint32(pvd[136:]); bigSize != size {
		t.Errorf("path table size is %d little-endian but %d big-endian", size, bigSize)
	}
	// A path table of only the root directory holds one 10-byte record
	// (ECMA-119 9.4): identifier length 1, no extended attributes, extent,
	// parent directory number 1, identifier 0x00 and one padding byte.
	if size != 10 {
		t.Fatalf("path table size = %d, want 10", size)
	}
	tables := []struct {
		name  string
		loc   uint32
		order binary.ByteOrder
	}{
		{"L", binary.LittleEndian.Uint32(pvd[140:]), binary.LittleEndian},
		{"M", binary.BigEndian.Uint32(pvd[148:]), binary.BigEndian},
	}
	for _, tbl := range tables {
		start := int(tbl.loc) * sectorSize
		if tbl.loc == 0 || start+int(size) > len(image) {
			t.Errorf("type %s path table location %d is outside the image", tbl.name, tbl.loc)
			continue
		}
		rec := image[start : start+int(size)]
		if rec[0] != 1 || rec[1] != 0 || rec[8] != 0 {
			t.Errorf("type %s root record = % x, want identifier length 1, no extended attributes, identifier 00", tbl.name, rec)
		}
		if got := tbl.order.Uint32(rec[2:]); got != root {
			t.Errorf("type %s root record extent = %d, want %d", tbl.name, got, root)
		}
		if got := tbl.order.Uint16(rec[6:]); got != 1 {
			t.Errorf("type %s root record parent = %d, want 1", tbl.name, got)
		}
	}
}

func TestBuildNamesFilesWithVersionedIdentifiersInOrder(t *testing.T) {
	t.Parallel()
	image, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	dir := image[int(pvdRootExtent(t, image))*sectorSize:]
	// Directory records (ECMA-119 9.1): byte 0 is the record length, byte 32
	// the identifier length, the identifier starts at byte 33. A zero length
	// ends the records of a sector. Records are sorted by identifier (9.3).
	var ids []string
	for off := 0; off < sectorSize && dir[off] != 0; off += int(dir[off]) {
		n := int(dir[off+32])
		ids = append(ids, string(dir[off+33:off+33+n]))
	}
	want := []string{"\x00", "\x01", "meta-data;1", "network-config;1", "user-data;1"}
	if !slices.Equal(ids, want) {
		t.Errorf("root directory identifiers = %q, want %q", ids, want)
	}
}

// checkBoth32 reports an error unless b holds want in both-byte-order
// format: little-endian then big-endian (ECMA-119 7.3.3).
func checkBoth32(t *testing.T, what string, b []byte, want uint32) {
	t.Helper()
	le, be := binary.LittleEndian.Uint32(b), binary.BigEndian.Uint32(b[4:])
	if le != want || be != want {
		t.Errorf("%s = %d (LE) / %d (BE), want %d", what, le, be, want)
	}
}

// checkBoth16 is checkBoth32 for 16-bit fields (ECMA-119 7.2.3).
func checkBoth16(t *testing.T, what string, b []byte, want uint16) {
	t.Helper()
	le, be := binary.LittleEndian.Uint16(b), binary.BigEndian.Uint16(b[2:])
	if le != want || be != want {
		t.Errorf("%s = %d (LE) / %d (BE), want %d", what, le, be, want)
	}
}

// checkRootDirRecord checks a directory record that must describe the root
// directory: extent at root, one sector long, directory flag set
// (ECMA-119 9.1.3, 9.1.4, 9.1.6).
func checkRootDirRecord(t *testing.T, what string, rec []byte, root uint32) {
	t.Helper()
	checkBoth32(t, what+" extent", rec[2:], root)
	checkBoth32(t, what+" data length", rec[10:], sectorSize)
	if rec[25]&0x02 == 0 {
		t.Errorf("%s file flags = %#x, want the directory bit (0x02) set", what, rec[25])
	}
}

// TestBuildWritesVolumeStructureLinuxRequires checks the fields Linux isofs
// relies on to mount the image and build the root inode.
func TestBuildWritesVolumeStructureLinuxRequires(t *testing.T) {
	t.Parallel()
	image, err := seed.Build(validConfig())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	root := pvdRootExtent(t, image)
	pvd := image[pvdOffset : pvdOffset+sectorSize]

	// ECMA-119 8.4.3, 8.4.31: descriptor and file structure versions.
	if pvd[6] != 1 {
		t.Errorf("volume descriptor version = %d, want 1", pvd[6])
	}
	if pvd[881] != 1 {
		t.Errorf("file structure version = %d, want 1", pvd[881])
	}
	// ECMA-119 8.4.12: logical block size.
	checkBoth16(t, "logical block size", pvd[128:], sectorSize)
	// ECMA-119 8.4.8: volume space size, in logical blocks, covers the
	// whole image.
	if len(image)%sectorSize != 0 {
		t.Errorf("image length %d is not a multiple of %d", len(image), sectorSize)
	}
	checkBoth32(t, "volume space size", pvd[80:], uint32(len(image)/sectorSize))
	// ECMA-119 8.4.18: the root directory record in the descriptor.
	checkRootDirRecord(t, "descriptor root record", pvd[156:], root)

	// ECMA-119 6.8.2.2, 9.1: the root directory starts with "." (identifier
	// 0x00) and ".." (0x01); the root's parent is the root itself.
	dir := image[int(root)*sectorSize:]
	dot := dir[:dir[0]]
	dotdot := dir[dir[0] : int(dir[0])+int(dir[dir[0]])]
	for _, r := range []struct {
		what string
		rec  []byte
		id   byte
	}{{`"."`, dot, 0x00}, {`".."`, dotdot, 0x01}} {
		if len(r.rec) < 34 || r.rec[32] != 1 || r.rec[33] != r.id {
			t.Errorf("%s record = % x, want a 34-byte record with identifier %#x", r.what, r.rec, r.id)
			continue
		}
		checkRootDirRecord(t, r.what+" record", r.rec, root)
	}
}

func TestBuildUserDataInstallsTheGivenHostKey(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc struct {
		SSHKeys map[string]string `yaml:"ssh_keys"`
	}
	parseUserData(t, files, &doc)
	keys := slices.Sorted(maps.Keys(doc.SSHKeys))
	if want := []string{"ed25519_private", "ed25519_public"}; !slices.Equal(keys, want) {
		t.Fatalf("ssh_keys entries = %q, want %q", keys, want)
	}

	want := testHostKey()
	raw, err := ssh.ParseRawPrivateKey([]byte(doc.SSHKeys["ed25519_private"]))
	if err != nil {
		t.Fatalf("parsing ed25519_private: %v\n%s", err, doc.SSHKeys["ed25519_private"])
	}
	got, ok := raw.(*ed25519.PrivateKey)
	if !ok {
		t.Fatalf("ed25519_private parses as %T, want *ed25519.PrivateKey", raw)
	}
	if !want.Equal(*got) {
		t.Error("ed25519_private is not the given host key")
	}

	wantLine := ed25519AuthorizedKeyLine(want.Public().(ed25519.PublicKey))
	if doc.SSHKeys["ed25519_public"] != wantLine {
		t.Errorf("ed25519_public = %q, want %q", doc.SSHKeys["ed25519_public"], wantLine)
	}
}

func TestBuildUserDataKeepsOnlyTheGivenHostKey(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	var doc struct {
		SSHDeleteKeys  *bool    `yaml:"ssh_deletekeys"`
		SSHGenKeyTypes []string `yaml:"ssh_genkeytypes"`
	}
	parseUserData(t, files, &doc)
	// The image's own host keys must be deleted.
	if doc.SSHDeleteKeys == nil || !*doc.SSHDeleteKeys {
		t.Errorf("ssh_deletekeys = %v, want true", doc.SSHDeleteKeys)
	}
	// cloud-init does not generate host keys when ssh_keys is given; the
	// list is limited to ed25519 so that no other type could be generated.
	// It cannot be empty: the cloud-config schema requires at least one item.
	if !slices.Equal(doc.SSHGenKeyTypes, []string{"ed25519"}) {
		t.Errorf("ssh_genkeytypes = %q, want [ed25519]", doc.SSHGenKeyTypes)
	}
}

func TestBuildWritesHostPrivateKeyOnlyToUserData(t *testing.T) {
	t.Parallel()
	files := build(t, validConfig())
	for name, data := range files {
		if name != "user-data" && bytes.Contains(data, []byte("PRIVATE KEY")) {
			t.Errorf("%s contains a private key", name)
		}
	}
}
