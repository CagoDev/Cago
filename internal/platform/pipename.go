// Package platform wraps the operating system APIs Cago depends on: named
// pipes, Job Objects, detached processes and file access control.
package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
)

// PipeName returns the named pipe path of the agent for the virtual machine
// vm under the data directory home, in the form
// \\.\pipe\cago-<hash>-<vm>.
//
// The hash is the first 12 hexadecimal digits of the SHA-256 of home after
// normalization: back slashes become forward slashes, the path is cleaned
// and lower-cased, because Windows paths are case-insensitive. Instances of
// Cago that use different data directories therefore never share a pipe.
// PipeName does not touch the file system, so it cannot tell that two
// different spellings (8.3 short names, junctions, subst drives) name the
// same directory: home is expected to be the result of CanonicalPath.
func PipeName(home, vm string) string {
	normalized := strings.ToLower(path.Clean(strings.ReplaceAll(home, `\`, "/")))
	sum := sha256.Sum256([]byte(normalized))
	return `\\.\pipe\cago-` + hex.EncodeToString(sum[:])[:12] + "-" + vm
}
