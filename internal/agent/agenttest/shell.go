package agenttest

import (
	"fmt"
	"strconv"
	"strings"
)

// This file parses the shell syntax described in the documentation of
// Machine. Redirections to files are parsed; runCommand accepts only
// /dev/null and duplications of standard output and error.

// tokenKind is the kind of a token of a command line.
type tokenKind int

const (
	wordToken     tokenKind = iota
	operatorToken           // ; newline && || and the unsupported | & ( ) <
	redirectToken           // > >> or >&N, with a file descriptor
)

type token struct {
	kind tokenKind
	text string // the word, or the operator
	fd   int    // the redirected file descriptor
	dup  int    // for >&N: N
	line int    // line of the command line, from 1
}

// syntaxError is an error in a command line, on line.
type syntaxError struct {
	line int
	msg  string
}

func (e *syntaxError) Error() string { return e.msg }

// tokenize splits a command line into tokens.
func tokenize(s string) ([]token, error) {
	var (
		tokens   []token
		word     strings.Builder
		inWord   bool // word has started, possibly with an empty quoted part
		quoted   bool // word contains quoting
		line     = 1
		wordLine int
	)
	startWord := func() {
		if !inWord {
			inWord, wordLine = true, line
		}
	}
	endWord := func() {
		if inWord {
			tokens = append(tokens, token{kind: wordToken, text: word.String(), line: wordLine})
		}
		word.Reset()
		inWord, quoted = false, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			endWord()
		case c == '\n':
			endWord()
			tokens = append(tokens, token{kind: operatorToken, text: "\n", line: line})
			line++
		case c == '#' && !inWord:
			for i < len(s) && s[i] != '\n' {
				i++
			}
			i--
		case c == '\'':
			startWord()
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, &syntaxError{wordLine, "unexpected EOF while looking for matching `''"}
			}
			word.WriteString(s[i+1 : i+1+end])
			line += strings.Count(s[i+1:i+1+end], "\n")
			i += end + 1
			quoted = true
		case c == '"':
			startWord()
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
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
				word.WriteByte(s[i])
			}
			if i == len(s) {
				return nil, &syntaxError{wordLine, "unexpected EOF while looking for matching `\"'"}
			}
			quoted = true
		case c == '\\':
			if i+1 < len(s) {
				i++
				if s[i] == '\n' {
					line++
				} else {
					startWord()
					word.WriteByte(s[i])
					quoted = true
				}
			}
		case c == '>':
			fd := 1
			if inWord && !quoted && isDigits(word.String()) {
				fd, _ = strconv.Atoi(word.String())
				word.Reset()
				inWord = false
			}
			endWord()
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
			endWord()
			op := string(c)
			if (c == '&' || c == '|') && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			tokens = append(tokens, token{kind: operatorToken, text: op, line: line})
		default:
			startWord()
			word.WriteByte(c)
		}
	}
	endWord()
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

// simpleCommand is a command with its arguments and redirections.
type simpleCommand struct {
	argv      []string
	redirects []redirect
	line      int // line of the command line it starts on
}

// redirect sends file descriptor fd to path, or for a duplication (>&N) to
// where file descriptor dup goes.
type redirect struct {
	fd     int
	append bool
	path   string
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
	empty := func() bool { return len(cmd.argv) == 0 && len(cmd.redirects) == 0 }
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
			cmd.argv = append(cmd.argv, tok.text)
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
			cmd.redirects = append(cmd.redirects, redirect{fd: tok.fd, append: tok.text == ">>", path: tokens[i].text})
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
