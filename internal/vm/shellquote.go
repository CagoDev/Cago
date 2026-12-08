package vm

import "strings"

// ShellQuote joins args into a single POSIX shell command line in which every
// argument is passed through literally, as one word, whatever characters it
// contains. Each argument is wrapped in single quotes; a single quote inside an
// argument closes the quoting, adds an escaped quote and reopens it:
//
//	it's  →  'it'\''s'
func ShellQuote(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
