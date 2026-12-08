package vm

import "strings"

// ContainingMount finds the entry of mounted (absolute Windows paths of
// directories already mounted in the virtual machine) that contains dir, so
// that dir can be reached through the existing mount instead of being mounted
// again. A directory contains itself and everything below it.
//
// It returns that entry as root and the guest path of dir under it as
// guestDir: the guest path of root (see GuestPath) followed by the remaining
// components of dir as written in dir. guestDir therefore exists in the guest
// even when dir and root differ in case, as in root E:\Project and dir
// e:\project\X, which yield /mnt/e/Project/X.
//
// Paths are compared component by component, so E:\ab is not inside E:\a, and
// case-insensitively using Unicode simple case folding (strings.EqualFold).
// This approximates Windows but differs from the NTFS upcase table for a few
// rare characters (for example U+212A KELVIN SIGN folds to 'k' here but is
// distinct on NTFS), and it ignores directories with per-directory case
// sensitivity enabled.
//
// Separators and prefixes are handled as in GuestPath. Entries of mounted that
// GuestPath would reject are ignored, and ok is false if dir itself would be
// rejected. If several entries contain dir, the deepest one is returned; among
// equally deep entries (which can only differ in case) the first one wins.
func ContainingMount(mounted []string, dir string) (root, guestDir string, ok bool) {
	drive, dParts, err := parseHostPath(dir)
	if err != nil {
		return "", "", false
	}
	depth := -1
	for _, m := range mounted {
		mDrive, mParts, err := parseHostPath(m)
		if err != nil || mDrive != drive || len(mParts) > len(dParts) || len(mParts) <= depth {
			continue
		}
		if !equalFoldAll(mParts, dParts[:len(mParts)]) {
			continue
		}
		parts := append(append([]string{drive}, mParts...), dParts[len(mParts):]...)
		root, guestDir, ok, depth = m, "/mnt/"+strings.Join(parts, "/"), true, len(mParts)
	}
	return root, guestDir, ok
}

// equalFoldAll reports whether a and b have the same length and their
// elements are equal under Unicode case folding.
func equalFoldAll(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}
