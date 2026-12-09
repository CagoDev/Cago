package agenttest

import (
	"fmt"
	"strconv"
	"strings"
)

// This file parses the shell syntax described in the documentation of
// Machine. Words keep their quoting so that the process can expand
// parameters when it runs the command, with the variables of that moment,
// and split only what was not quoted.

// tokenKind is the kind of a token of a command line.
type tokenKind int

const (
	wordToken     tokenKind = iota
	operatorToken           // ; newline && || and the unsupported | & ( ) <
	redirectToken           // > >> or >&N, with a file descriptor
)

type token struct {
	kind tokenKind
	text string // the operator
	word word   // the word of a wordToken
	fd   int    // the redirected file descriptor
	dup  int    // for >&N: N
	line int    // line of the command line, from 1
}

// word is a word of a command line: the pieces it is made of, in order.
type word struct {
	parts []wordPart
	raw   string // the word as written, for error messages
}

// wordPart is literal text or a parameter expansion. A quoted part comes
// from quotes or a backslash escape: its text is not split into fields, and
// it makes a field even when it is empty, as "" does.
type wordPart struct {
	text   string // the literal text, or the parameter's name
	param  bool
	quoted bool
}

// assignment returns the name and value of w if w is a variable assignment
// NAME=VALUE: NAME is a valid name, written without quotes, followed by =.
func (w word) assignment() (name string, value word, ok bool) {
	if len(w.parts) == 0 || w.parts[0].param || w.parts[0].quoted {
		return "", word{}, false
	}
	first := w.parts[0].text
	eq := strings.IndexByte(first, '=')
	if eq <= 0 || !isName(first[:eq]) {
		return "", word{}, false
	}
	value.raw = w.raw[eq+1:]
	if rest := first[eq+1:]; rest != "" {
		value.parts = append(value.parts, wordPart{text: rest})
	}
	value.parts = append(value.parts, w.parts[1:]...)
	return first[:eq], value, true
}

// isName reports whether s is a shell variable name: a letter or
// underscore, then letters, digits and underscores.
func isName(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isNameByte(s[i]) || (i == 0 && s[i] >= '0' && s[i] <= '9') {
			return false
		}
	}
	return s != ""
}

func isNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// syntaxError is an error in a command line, on line.
type syntaxError struct {
	line int
	msg  string
}

func (e *syntaxError) Error() string { return e.msg }

// scanParam reads the parameter expansion that starts with the $ at s[i]:
// $NAME, $?, $#, $0 to $9, or any of these and ${N} (N of several digits)
// in braces. It returns the parameter's name and the index of the
// expansion's last byte, or an empty name if this $ is a literal
// character, as before a blank or at the end. The other expansions
// ($(...), $@, ${NAME:-...}, ...) stay literal or are refused.
func scanParam(s string, i, line int) (name string, end int, err error) {
	switch {
	case i+1 == len(s):
		return "", i, nil
	case s[i+1] == '?' || s[i+1] == '#' || s[i+1] >= '0' && s[i+1] <= '9':
		return s[i+1 : i+2], i + 1, nil
	case s[i+1] == '{':
		close := strings.IndexByte(s[i+2:], '}')
		if close >= 0 {
			name = s[i+2 : i+2+close]
		}
		if close < 0 || (!isName(name) && !isDigits(name) && name != "?" && name != "#") {
			expr := s[i:]
			if close >= 0 {
				expr = s[i : i+3+close]
			}
			return "", i, &syntaxError{line, fmt.Sprintf(
				"unsupported syntax `%s' (the stand-in expands only $NAME, ${NAME}, $?, $# and positional parameters)", expr)}
		}
		return name, i + 2 + close, nil
	case isNameByte(s[i+1]) && !(s[i+1] >= '0' && s[i+1] <= '9'):
		j := i + 1
		for j < len(s) && isNameByte(s[j]) {
			j++
		}
		return s[i+1 : j], j - 1, nil
	}
	return "", i, nil
}

// tokenize splits a command line into tokens.
func tokenize(s string) ([]token, error) {
	var (
		tokens    []token
		parts     []wordPart
		bare      strings.Builder // unquoted characters not yet in parts
		inWord    bool            // word has started, possibly with an empty quoted part
		line      = 1
		wordLine  int
		wordStart int
	)
	startWord := func(i int) {
		if !inWord {
			inWord, wordLine, wordStart = true, line, i
		}
	}
	flush := func() {
		if bare.Len() > 0 {
			parts = append(parts, wordPart{text: bare.String()})
			bare.Reset()
		}
	}
	endWord := func(i int) {
		if inWord {
			flush()
			tokens = append(tokens, token{kind: wordToken, word: word{parts: parts, raw: s[wordStart:i]}, line: wordLine})
		}
		parts, inWord = nil, false
		bare.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			endWord(i)
		case c == '\n':
			endWord(i)
			tokens = append(tokens, token{kind: operatorToken, text: "\n", line: line})
			line++
		case c == '#' && !inWord:
			for i < len(s) && s[i] != '\n' {
				i++
			}
			i--
		case c == '\'':
			startWord(i)
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, &syntaxError{wordLine, "unexpected EOF while looking for matching `''"}
			}
			flush()
			parts = append(parts, wordPart{text: s[i+1 : i+1+end], quoted: true})
			line += strings.Count(s[i+1:i+1+end], "\n")
			i += end + 1
		case c == '"':
			startWord(i)
			flush()
			var lit strings.Builder
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '$' {
					name, end, err := scanParam(s, i, line)
					if err != nil {
						return nil, err
					}
					if name != "" {
						if lit.Len() > 0 {
							parts = append(parts, wordPart{text: lit.String(), quoted: true})
							lit.Reset()
						}
						parts = append(parts, wordPart{text: name, param: true, quoted: true})
						i = end
						continue
					}
				}
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0 {
					i++
					if s[i] == '\n' {
						line++
						continue
					}
				}
				if s[i] == '\n' {
					line++
				}
				lit.WriteByte(s[i])
			}
			if i == len(s) {
				return nil, &syntaxError{wordLine, "unexpected EOF while looking for matching `\"'"}
			}
			// Always added, so that "" and "$UNSET" make an empty field.
			parts = append(parts, wordPart{text: lit.String(), quoted: true})
		case c == '\\':
			if i+1 < len(s) {
				i++
				if s[i] == '\n' {
					line++
				} else {
					startWord(i - 1)
					flush()
					parts = append(parts, wordPart{text: s[i : i+1], quoted: true})
				}
			}
		case c == '$':
			startWord(i)
			name, end, err := scanParam(s, i, line)
			if err != nil {
				return nil, err
			}
			if name == "" {
				bare.WriteByte(c)
				continue
			}
			flush()
			parts = append(parts, wordPart{text: name, param: true})
			i = end
		case c == '>':
			fd := 1
			if inWord && len(parts) == 0 && isDigits(bare.String()) {
				fd, _ = strconv.Atoi(bare.String())
				bare.Reset()
				inWord = false
			}
			endWord(i)
			tok := token{kind: redirectToken, text: ">", fd: fd, line: line}
			switch {
			case i+1 < len(s) && s[i+1] == '>':
				tok.text = ">>"
				i++
			case i+1 < len(s) && s[i+1] == '&':
				j := i + 2
				for j < len(s) && s[j] >= '0' && s[j] <= '9' {
					j++
				}
				if j == i+2 {
					return nil, &syntaxError{line, "syntax error near unexpected token `&'"}
				}
				tok.text = ">&"
				tok.dup, _ = strconv.Atoi(s[i+2 : j])
				i = j - 1
			}
			tokens = append(tokens, tok)
		case strings.IndexByte(";&|()<", c) >= 0:
			endWord(i)
			op := string(c)
			if (c == '&' || c == '|') && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			tokens = append(tokens, token{kind: operatorToken, text: op, line: line})
		default:
			startWord(i)
			bare.WriteByte(c)
		}
	}
	endWord(len(s))
	return tokens, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// simpleCommand is a command with its variable assignments, words and
// redirections.
type simpleCommand struct {
	assigns   []assignment // NAME=VALUE words before the command name
	words     []word       // the command name and its arguments
	redirects []redirect
	line      int // line of the command line it starts on
}

// assignment is a NAME=VALUE word.
type assignment struct {
	name  string
	value word
}

// redirect sends file descriptor fd to the file target, or for a
// duplication (>&N) to where file descriptor dup goes.
type redirect struct {
	fd     int
	append bool
	target word
	dup    int
	isDup  bool
}

// andOrList is a sequence of commands joined by && and ||: ops[i] joins
// commands[i] and commands[i+1].
type andOrList struct {
	commands []simpleCommand
	ops      []string
}

// parse parses a command line into the lists to run one after another.
func parse(s string) ([]andOrList, error) {
	tokens, err := tokenize(s)
	if err != nil {
		return nil, err
	}
	var (
		lists []andOrList
		list  andOrList
		cmd   simpleCommand
	)
	empty := func() bool { return len(cmd.assigns) == 0 && len(cmd.words) == 0 && len(cmd.redirects) == 0 }
	start := func(line int) {
		if empty() {
			cmd.line = line
		}
	}
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch tok.kind {
		case wordToken:
			start(tok.line)
			if name, value, ok := tok.word.assignment(); ok && len(cmd.words) == 0 {
				cmd.assigns = append(cmd.assigns, assignment{name: name, value: value})
				continue
			}
			cmd.words = append(cmd.words, tok.word)
		case redirectToken:
			start(tok.line)
			if tok.text == ">&" {
				cmd.redirects = append(cmd.redirects, redirect{fd: tok.fd, dup: tok.dup, isDup: true})
				continue
			}
			if i+1 == len(tokens) || tokens[i+1].kind != wordToken {
				return nil, &syntaxError{tok.line, "syntax error near unexpected token `newline'"}
			}
			i++
			cmd.redirects = append(cmd.redirects, redirect{fd: tok.fd, append: tok.text == ">>", target: tokens[i].word})
		case operatorToken:
			switch tok.text {
			case ";", "\n":
				if empty() {
					if tok.text == ";" {
						return nil, &syntaxError{tok.line, "syntax error near unexpected token `;'"}
					}
					continue // an empty line, or a line break after && or ||
				}
				list.commands = append(list.commands, cmd)
				lists = append(lists, list)
				list, cmd = andOrList{}, simpleCommand{}
			case "&&", "||":
				if empty() {
					return nil, &syntaxError{tok.line, fmt.Sprintf("syntax error near unexpected token `%s'", tok.text)}
				}
				list.commands = append(list.commands, cmd)
				list.ops = append(list.ops, tok.text)
				cmd = simpleCommand{}
			default:
				return nil, &syntaxError{tok.line, fmt.Sprintf(
					"unsupported syntax `%s' (the stand-in guest has no pipes, jobs, subshells or input redirection)", tok.text)}
			}
		}
	}
	if empty() {
		if len(list.ops) > 0 {
			last := 1
			if len(tokens) > 0 {
				last = tokens[len(tokens)-1].line
			}
			return nil, &syntaxError{last, "syntax error: unexpected end of file"}
		}
		return lists, nil
	}
	list.commands = append(list.commands, cmd)
	return append(lists, list), nil
}
