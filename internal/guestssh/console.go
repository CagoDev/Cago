package guestssh

import (
	"os"

	"golang.org/x/term"
)

// Console returns a Terminal backed by the process console: in is the console
// input, normally os.Stdin, which is put into raw mode; out is the console
// output, normally os.Stdout, whose size is reported. termType is reported to
// the VM as the terminal type.
func Console(in, out *os.File, termType string) *Terminal {
	return &Terminal{
		Type: termType,
		MakeRaw: func() (func() error, error) {
			fd := int(in.Fd())
			state, err := term.MakeRaw(fd)
			if err != nil {
				return nil, err
			}
			return func() error { return term.Restore(fd, state) }, nil
		},
		Size: func() (int, int, error) {
			return term.GetSize(int(out.Fd()))
		},
	}
}
