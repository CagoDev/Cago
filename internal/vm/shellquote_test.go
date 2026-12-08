package vm_test

import (
	"testing"

	"github.com/CagoDev/cago/internal/vm"
)

func TestShellQuote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, ""},
		{"plain word", []string{"ls"}, "'ls'"},
		{"words are separate arguments", []string{"echo", "a b"}, "'echo' 'a b'"},
		{"empty argument is preserved", []string{"printf", ""}, "'printf' ''"},
		{"single quote", []string{"it's"}, `'it'\''s'`},
		{"shell metacharacters stay literal", []string{"$HOME;rm -rf /*`x`"}, "'$HOME;rm -rf /*`x`'"},
		{"newline", []string{"a\nb"}, "'a\nb'"},
		{"non-ASCII", []string{"目录"}, "'目录'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := vm.ShellQuote(tt.args); got != tt.want {
				t.Errorf("ShellQuote(%q) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}
