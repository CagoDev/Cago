package qemu

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// buildID identifies the QEMU build bundled with Cago. The bundled build
// reports it in parentheses after its version (architecture.md §4.7).
const buildID = "cago-whpx-nested"

// Verify checks that dir holds the QEMU build bundled with Cago: its
// qemu-system-x86_64 must identify itself as that build. Cago never uses
// another QEMU.
func Verify(ctx context.Context, dir string) error {
	out, err := runTool(ctx, dir, systemExe, "-version")
	if err != nil {
		return err
	}
	return checkVersion(out)
}

// checkVersion reports whether out, the output of qemu-system-x86_64
// -version, identifies the QEMU build that is bundled with Cago.
func checkVersion(out []byte) error {
	first, _, _ := bytes.Cut(out, []byte("\n"))
	line := strings.TrimSpace(string(first))
	rest, ok := strings.CutPrefix(line, "QEMU emulator version ")
	if !ok || !strings.HasSuffix(rest, " ("+buildID+")") {
		return fmt.Errorf("qemu: %q is not the QEMU build bundled with Cago (%s)", line, buildID)
	}
	return nil
}
