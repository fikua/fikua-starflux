package acceptance

import (
	"regexp"
	"strings"
)

// command is one simple command that a script really runs: comments, text
// printed with echo and here-documents are not commands.
type command struct {
	words []string
	// next is the operator after the command: "||" and "|" can hide a failure.
	next string
}

func (c command) has(word string) bool {
	for _, w := range c.words {
		if w == word {
			return true
		}
	}
	return false
}

// starts reports whether the command begins with these words.
func (c command) starts(words ...string) bool {
	if len(c.words) < len(words) {
		return false
	}
	for i, w := range words {
		if c.words[i] != w {
			return false
		}
	}
	return true
}

func (c command) String() string { return strings.Join(c.words, " ") }

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	hereDoc    = regexp.MustCompile(`<<-?\s?["']?([A-Za-z_]+)["']?`)
	// Words that come before the real command.
	prefixes = map[string]bool{
		"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true,
		"!": true, "{": true, "sudo": true, "env": true, "exec": true, "command": true, "time": true,
	}
	silent = map[string]bool{"echo": true, "printf": true, ":": true, "true": true, "Write-Host": true, "Write-Output": true}
)

type script struct {
	commands []command
	// vars has the values that a loop or an assignment gives to a variable.
	vars map[string][]string
}

// parseScript reads a bash or PowerShell script. Substitutions, $(...), give
// their own commands and stay in the word as `$?`, a value nobody knows.
func parseScript(text string, powershell bool) script {
	s := script{vars: map[string][]string{}}
	s.read(dropHereDocs(text), powershell)
	return s
}

func dropHereDocs(text string) string {
	var kept []string
	end := ""
	for _, line := range strings.Split(text, "\n") {
		if end != "" {
			if strings.TrimSpace(line) == end {
				end = ""
			}
			continue
		}
		kept = append(kept, line)
		if m := hereDoc.FindStringSubmatch(line); m != nil {
			end = m[1]
		}
	}
	return strings.Join(kept, "\n")
}

// scriptReader splits a script into words and commands.
type scriptReader struct {
	out        *script
	powershell bool
	words      []string
	word       strings.Builder
	open       bool // a word has started, even if it is empty ("")
}

func (s *script) read(text string, powershell bool) {
	r := &scriptReader{out: s, powershell: powershell}
	var quote byte
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote != '\'' && strings.HasPrefix(text[i:], "$("):
			end := closingParen(text, i+2)
			s.read(text[i+2:end], powershell)
			r.write("$?")
			i = end
		case quote != 0:
			if ch == quote {
				quote = 0
				continue
			}
			if ch == '\\' && quote == '"' && !powershell && i+1 < len(text) {
				i++
			}
			r.write(text[i : i+1])
		case ch == '"' || ch == '\'':
			quote, r.open = ch, true
		default:
			i += r.plain(text[i:])
		}
	}
	r.endCommand("")
}

func (r *scriptReader) write(text string) {
	r.word.WriteString(text)
	r.open = true
}

// plain reads what is outside quotes and returns how many extra bytes it used.
func (r *scriptReader) plain(text string) int {
	ch := text[0]
	continuation := byte('\\')
	if r.powershell {
		continuation = '`'
	}
	switch {
	case ch == continuation && len(text) > 1:
		if text[1] != '\n' {
			r.write(text[1:2])
		}
		return 1
	case ch == '#' && !r.open:
		if end := strings.IndexByte(text, '\n'); end >= 0 {
			return end - 1
		}
		return len(text)
	case ch == ' ' || ch == '\t':
		r.endWord()
	case strings.HasPrefix(text, "&&") || strings.HasPrefix(text, "||"):
		r.endCommand(text[:2])
		return 1
	case strings.HasPrefix(text, "&>") || strings.HasPrefix(text, ">&"):
		r.write(text[:2])
		return 1
	case strings.IndexByte("\n;|&()", ch) >= 0:
		r.endCommand(string(ch))
	default:
		r.write(string(ch))
	}
	return 0
}

func (r *scriptReader) endWord() {
	if r.open {
		r.words = append(r.words, r.word.String())
	}
	r.word.Reset()
	r.open = false
}

func (r *scriptReader) endCommand(operator string) {
	r.endWord()
	words := r.words
	r.words = nil
	if len(words) > 3 && words[0] == "for" && words[2] == "in" {
		r.out.vars[words[1]] = append(r.out.vars[words[1]], words[3:]...)
		return
	}
	for len(words) > 0 && (prefixes[words[0]] || assignment.MatchString(words[0])) {
		if name, value, ok := strings.Cut(words[0], "="); ok {
			r.out.vars[name] = append(r.out.vars[name], value)
		}
		words = words[1:]
	}
	if len(words) > 0 && !silent[words[0]] {
		r.out.commands = append(r.out.commands, command{words: words, next: operator})
	}
}

func closingParen(text string, from int) int {
	depth := 1
	for i := from; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(text)
}

var variable = regexp.MustCompile(`\$(\{[^}]*\}|[A-Za-z_][A-Za-z0-9_]*|\?|[0-9])`)

// expand gives every value a word can take. What nobody can know before the
// script runs becomes `*`.
func expand(word string, vars map[string][]string) []string {
	return expandDepth(word, vars, 5)
}

func expandDepth(word string, vars map[string][]string, depth int) []string {
	at := variable.FindStringIndex(word)
	if at == nil {
		return []string{word}
	}
	name := strings.Trim(word[at[0]+1:at[1]], "{}")
	values := vars[name]
	if len(values) == 0 || depth == 0 {
		values = []string{"*"}
	}
	var result []string
	for _, tail := range expandDepth(word[at[1]:], vars, depth) {
		for _, value := range values {
			for _, v := range expandDepth(value, vars, max(depth-1, 0)) {
				result = append(result, word[:at[0]]+v+tail)
			}
		}
	}
	return result
}
