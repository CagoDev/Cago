package seed

import (
	"encoding/binary"
	"slices"
	"testing"
)

// Build always stores the same three file names, none a prefix of another,
// so the directory ordering rule for such names is tested on writeImage
// directly.
func TestWriteImageSortsDirectoryRecordsByPaddedIdentifier(t *testing.T) {
	t.Parallel()
	// ECMA-119 9.3: identifiers are compared as if the shorter one were
	// padded with spaces (0x20), which sort before every allowed character.
	// Comparing the raw identifiers instead would put "user-data;1" before
	// "user;1", because '-' (0x2D) sorts before ';' (0x3B).
	image, err := writeImage([]seedFile{
		{"user-data", []byte("a")},
		{"user", []byte("b")},
		{"a_b", []byte("c")},
		{"a", []byte("d")},
	})
	if err != nil {
		t.Fatalf("writeImage: %v", err)
	}
	// Root directory extent from the root record in the primary volume
	// descriptor (ECMA-119 8.4.18, 9.1.3).
	root := binary.LittleEndian.Uint32(image[16*2048+156+2:])
	dir := image[int(root)*2048:]
	var ids []string
	for off := 0; off < 2048 && dir[off] != 0; off += int(dir[off]) {
		ids = append(ids, string(dir[off+33:off+33+int(dir[off+32])]))
	}
	want := []string{"\x00", "\x01", "a;1", "a_b;1", "user;1", "user-data;1"}
	if !slices.Equal(ids, want) {
		t.Errorf("root directory identifiers = %q, want %q", ids, want)
	}
}
