package seed

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// This file writes the minimal ISO9660 (ECMA-119) image a NoCloud seed needs:
// one primary volume descriptor, a terminator, both path tables and a root
// directory holding a few small files, each stored as a single extent. It
// uses no Rock Ridge or Joliet extensions; Linux isofs maps the identifier
// "user-data;1" to the file name "user-data".
//
// Deliberate deviations from strict ECMA-119: the volume identifier and the
// file identifiers are not restricted to d-characters (upper-case A-Z, 0-9
// and '_', 7.4.1). The volume identifier is the lower-case "cidata" that
// cloud-init's NoCloud datasource looks for, and file identifiers are the
// lower-case NoCloud file names, containing '-' and written without the '.'
// separator (7.5.1), so "user-data;1" rather than "USER_DATA.;1". Linux isofs
// mounts such identifiers unchanged apart from dropping ";1", and blkid
// reports the volume identifier as the label "cidata". Producing this form
// without Rock Ridge or Joliet is what lets the guest see the exact names.
//
// Layout, in 2048-byte sectors:
//
//	0-15  system area (zeros)
//	16    primary volume descriptor
//	17    volume descriptor set terminator
//	18    type L path table
//	19    type M path table
//	20    root directory
//	21-   file data, each file starting on its own sector

const (
	sectorSize = 2048

	pvdSector        = 16
	terminatorSector = 17
	lPathTableSector = 18
	mPathTableSector = 19
	rootDirSector    = 20
	firstDataSector  = 21

	// pathTableSize is the size of a path table holding only the root
	// directory: an 8-byte header, the 1-byte identifier and 1 padding byte
	// (ECMA-119 9.4).
	pathTableSize = 10

	// rootRecordLength is the length of a directory record with a 1-byte
	// identifier, as used for the root, "." and ".." (ECMA-119 9.1).
	rootRecordLength = 34

	// maxIdentifierLength is the longest file identifier, including the
	// ";1" version suffix, allowed in a directory record (ECMA-119 7.5.1).
	maxIdentifierLength = 30

	flagDirectory = 0x02
)

// The volume and its directory records are stamped with a fixed date,
// 2000-01-01 00:00:00 UTC, so that the same input always produces the same
// image. The date is irrelevant to cloud-init.
const (
	recordingYear  = 2000
	recordingMonth = 1
	recordingDay   = 1
)

// writeImage returns an ISO9660 image labelled volumeLabel that contains
// files in its root directory. It reports an error, instead of writing a
// broken image, when the files do not fit the layout described above.
func writeImage(files []seedFile) ([]byte, error) {
	files = slices.Clone(files)
	slices.SortFunc(files, func(a, b seedFile) int {
		return compareIdentifiers(isoIdentifier(a.name), isoIdentifier(b.name))
	})

	// Assign each file its extent and check that everything fits.
	type extent struct {
		sector uint32
		size   uint32
	}
	extents := make([]extent, len(files))
	next := uint64(firstDataSector)
	dirSize := 2 * rootRecordLength
	for i, f := range files {
		id := isoIdentifier(f.name)
		if !validIdentifier(f.name) || len(id) > maxIdentifierLength {
			return nil, fmt.Errorf("file name %q cannot be stored in the seed image", f.name)
		}
		if uint64(len(f.data)) > math.MaxUint32 {
			return nil, fmt.Errorf("file %s is %d bytes, too large for a single extent", f.name, len(f.data))
		}
		extents[i] = extent{sector: uint32(next), size: uint32(len(f.data))}
		next += sectorsFor(len(f.data))
		dirSize += recordLength(id)
	}
	if dirSize > sectorSize {
		return nil, errors.New("seed image root directory does not fit in one sector")
	}
	// The volume space size is a 32-bit field; the image must also fit in
	// memory as one slice.
	if next > math.MaxInt32 || next*sectorSize > math.MaxInt {
		return nil, errors.New("seed image is too large")
	}

	image := make([]byte, next*sectorSize)
	writePrimaryVolumeDescriptor(sector(image, pvdSector), uint32(next))
	writeTerminator(sector(image, terminatorSector))
	writePathTable(sector(image, lPathTableSector), binary.LittleEndian)
	writePathTable(sector(image, mPathTableSector), binary.BigEndian)

	dir := sector(image, rootDirSector)
	off := writeRecord(dir, "\x00", rootDirSector, sectorSize, flagDirectory)       // "."
	off += writeRecord(dir[off:], "\x01", rootDirSector, sectorSize, flagDirectory) // ".."
	for i, f := range files {
		e := extents[i]
		off += writeRecord(dir[off:], isoIdentifier(f.name), e.sector, e.size, 0)
		copy(image[int(e.sector)*sectorSize:], f.data)
	}
	return image, nil
}

// sector returns sector n of image.
func sector(image []byte, n int) []byte {
	return image[n*sectorSize : (n+1)*sectorSize]
}

// sectorsFor returns the number of sectors that n bytes occupy.
func sectorsFor(n int) uint64 {
	return (uint64(n) + sectorSize - 1) / sectorSize
}

// isoIdentifier returns the file identifier for name: the name with the
// version suffix ";1" (ECMA-119 7.5.1).
func isoIdentifier(name string) string {
	return name + ";1"
}

// compareIdentifiers orders file identifiers of the form "name[.ext];version"
// as ECMA-119 9.3 requires for directory records: by file name, then by
// extension, each compared as if the shorter were padded with spaces (0x20),
// then by version number in descending order.
func compareIdentifiers(a, b string) int {
	aName, aExt, aVersion := splitIdentifier(a)
	bName, bExt, bVersion := splitIdentifier(b)
	if c := comparePadded(aName, bName); c != 0 {
		return c
	}
	if c := comparePadded(aExt, bExt); c != 0 {
		return c
	}
	return cmp.Compare(bVersion, aVersion)
}

// splitIdentifier splits a file identifier "name[.ext];version" into its
// parts. A missing or malformed version counts as 0.
func splitIdentifier(id string) (name, ext string, version int) {
	nameExt, v, _ := strings.Cut(id, ";")
	version, _ = strconv.Atoi(v)
	name, ext, _ = strings.Cut(nameExt, ".")
	return name, ext, version
}

// comparePadded compares a and b byte by byte as if the shorter were padded
// with spaces to the length of the longer.
func comparePadded(a, b string) int {
	for i := range max(len(a), len(b)) {
		if c := cmp.Compare(paddedByte(a, i), paddedByte(b, i)); c != 0 {
			return c
		}
	}
	return 0
}

// paddedByte returns s[i], or a space when i is past the end of s.
func paddedByte(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return ' '
}

// validIdentifier reports whether name can be stored as a file identifier
// that Linux isofs reads back unchanged. Names are limited to lower-case
// ASCII letters, digits, '-' and '_', because isofs maps upper case to lower
// case and treats '.' and ';' as separators.
func validIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !('a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// recordLength returns the length of a directory record whose file
// identifier is id: 33 fixed bytes, the identifier, and a padding byte when
// needed to make the length even (ECMA-119 9.1.12).
func recordLength(id string) int {
	n := 33 + len(id)
	return n + n%2
}

// writeRecord writes a directory record (ECMA-119 9.1) to b and returns its
// length.
func writeRecord(b []byte, id string, extentSector, size uint32, flags byte) int {
	n := recordLength(id)
	b[0] = byte(n)
	b[1] = 0 // extended attribute record length
	putBoth32(b[2:], extentSector)
	putBoth32(b[10:], size)
	putRecordingTime(b[18:])
	b[25] = flags
	b[26] = 0 // file unit size
	b[27] = 0 // interleave gap size
	putBoth16(b[28:], 1)
	b[32] = byte(len(id))
	copy(b[33:], id)
	return n
}

// writePrimaryVolumeDescriptor writes the primary volume descriptor
// (ECMA-119 8.4) for a volume of volumeSectors sectors to b.
func writePrimaryVolumeDescriptor(b []byte, volumeSectors uint32) {
	writeDescriptorHeader(b, 1)
	putPadded(b[8:40], "")           // system identifier
	putPadded(b[40:72], volumeLabel) // volume identifier
	putBoth32(b[80:], volumeSectors)
	putBoth16(b[120:], 1) // volume set size
	putBoth16(b[124:], 1) // volume sequence number
	putBoth16(b[128:], sectorSize)
	putBoth32(b[132:], pathTableSize)
	binary.LittleEndian.PutUint32(b[140:], lPathTableSector)
	binary.BigEndian.PutUint32(b[148:], mPathTableSector)
	writeRecord(b[156:156+rootRecordLength], "\x00", rootDirSector, sectorSize, flagDirectory)
	putPadded(b[190:318], "")        // volume set identifier
	putPadded(b[318:446], "")        // publisher identifier
	putPadded(b[446:574], "")        // data preparer identifier
	putPadded(b[574:702], "")        // application identifier
	putPadded(b[702:739], "")        // copyright file identifier
	putPadded(b[739:776], "")        // abstract file identifier
	putPadded(b[776:813], "")        // bibliographic file identifier
	putVolumeTime(b[813:830], true)  // creation
	putVolumeTime(b[830:847], true)  // modification
	putVolumeTime(b[847:864], false) // expiration: not specified
	putVolumeTime(b[864:881], false) // effective: not specified
	b[881] = 1                       // file structure version
}

// writeTerminator writes a volume descriptor set terminator (ECMA-119 8.3)
// to b.
func writeTerminator(b []byte) {
	writeDescriptorHeader(b, 255)
}

// writeDescriptorHeader writes the type, standard identifier and version
// common to all volume descriptors (ECMA-119 8.1).
func writeDescriptorHeader(b []byte, descriptorType byte) {
	b[0] = descriptorType
	copy(b[1:6], "CD001")
	b[6] = 1
}

// writePathTable writes a path table (ECMA-119 9.4) holding only the root
// directory to b, with numbers in the given byte order.
func writePathTable(b []byte, order binary.ByteOrder) {
	b[0] = 1 // directory identifier length
	b[1] = 0 // extended attribute record length
	order.PutUint32(b[2:], rootDirSector)
	order.PutUint16(b[6:], 1) // parent directory number: the root itself
	b[8] = 0                  // root directory identifier
}

// putRecordingTime writes the fixed recording date in the 7-byte directory
// record format (ECMA-119 9.1.5): years since 1900, month, day, hour, minute,
// second and the offset from GMT in 15-minute units.
func putRecordingTime(b []byte) {
	copy(b[:7], []byte{recordingYear - 1900, recordingMonth, recordingDay, 0, 0, 0, 0})
}

// putVolumeTime writes a 17-byte volume descriptor date and time
// (ECMA-119 8.4.26.1): the fixed recording date when set is true, otherwise
// the "not specified" value of sixteen '0' digits and a zero offset. Both
// forms are digits for year, month, day, hour, minute, second and hundredths,
// followed by the offset from GMT.
func putVolumeTime(b []byte, set bool) {
	digits := "0000000000000000"
	if set {
		digits = fmt.Sprintf("%04d%02d%02d00000000", recordingYear, recordingMonth, recordingDay)
	}
	copy(b, digits)
	b[16] = 0
}

// putPadded writes s to b, padded with spaces to the length of b.
func putPadded(b []byte, s string) {
	n := copy(b, s)
	for i := n; i < len(b); i++ {
		b[i] = ' '
	}
}

// putBoth16 writes v in both-byte-order format (ECMA-119 7.2.3).
func putBoth16(b []byte, v uint16) {
	binary.LittleEndian.PutUint16(b, v)
	binary.BigEndian.PutUint16(b[2:], v)
}

// putBoth32 writes v in both-byte-order format (ECMA-119 7.3.3).
func putBoth32(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b, v)
	binary.BigEndian.PutUint32(b[4:], v)
}
