package qemu

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
)

// runTool runs the program exe of the QEMU directory dir with args and
// returns its standard output. The error includes what it wrote to standard
// error.
func runTool(ctx context.Context, dir, exe string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(dir, exe), args...)
	cmd.SysProcAttr = sysProcAttr()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := bytes.TrimSpace(stderr.Bytes()); len(msg) > 0 {
			return nil, fmt.Errorf("qemu: %s: %w: %s", exe, err, msg)
		}
		return nil, fmt.Errorf("qemu: %s: %w", exe, err)
	}
	return stdout.Bytes(), nil
}
