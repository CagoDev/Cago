package guestssh_test

import (
	"slices"
	"strings"
	"testing"
)

// shellWords splits a POSIX shell command line into words the way the shell
// does for the subset Cago produces: blanks separate words, single quotes
// quote literally, a backslash outside quotes escapes the next character,
// and the unquoted control operators ;, &, |, && and || are separate tokens.
// Double quotes and other expansions are not expected and fail the test.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	var (
		words  []string
		word   strings.Builder
		inWord bool
	)
	flush := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(line); i++ {
		switch ch := line[i]; ch {
		case ' ', '\t', '\n':
			flush()
		case '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				t.Fatalf("unterminated single quote in %q", line)
			}
			word.WriteString(line[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case '\\':
			if i+1 == len(line) {
				t.Fatalf("trailing backslash in %q", line)
			}
			word.WriteByte(line[i+1])
			inWord = true
			i++
		case ';', '&', '|':
			flush()
			op := string(ch)
			if ch != ';' && i+1 < len(line) && line[i+1] == ch {
				op += string(ch)
				i++
			}
			words = append(words, op)
		case '"', '$', '`', '*', '?', '<', '>', '(', ')':
			t.Fatalf("unexpected unquoted %q in %q", ch, line)
		default:
			word.WriteByte(ch)
			inWord = true
		}
	}
	flush()
	return words
}

func TestShellWords(t *testing.T) {
	t.Parallel()
	got := shellWords(t, `cd -- '/mnt/e/it'\''s' || exit 125; 'a b' '' x\ y&&z`)
	want := []string{"cd", "--", "/mnt/e/it's", "||", "exit", "125", ";", "a b", "", "x y", "&&", "z"}
	if !slices.Equal(got, want) {
		t.Errorf("shellWords = %q, want %q", got, want)
	}
}
