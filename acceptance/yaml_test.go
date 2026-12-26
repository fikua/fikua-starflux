package acceptance

import (
	"fmt"
	"strings"
)

// The standard library has no YAML reader, so this one reads the part of the
// language that GitHub workflows use: block mappings and sequences, literal
// and folded text, flow lists and mappings, quotes and comments. Every scalar
// is a string. Anything else is an error, never a silent guess.

type yamlReader struct {
	lines []string
	pos   int
}

func parseYAML(text string) (any, error) {
	r := &yamlReader{lines: strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")}
	r.skipEmpty()
	if r.pos < len(r.lines) && strings.TrimSpace(r.lines[r.pos]) == "---" {
		r.pos++
		r.skipEmpty()
	}
	if r.pos >= len(r.lines) {
		return nil, fmt.Errorf("empty document")
	}
	value, err := r.block(indentOf(r.lines[r.pos]))
	if err != nil {
		return nil, err
	}
	r.skipEmpty()
	if r.pos < len(r.lines) {
		return nil, r.errorf("unexpected indentation or syntax")
	}
	return value, nil
}

func (r *yamlReader) errorf(format string, args ...any) error {
	return fmt.Errorf("line %d: %s", r.pos+1, fmt.Sprintf(format, args...))
}

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

func isDash(content string) bool { return content == "-" || strings.HasPrefix(content, "- ") }

func (r *yamlReader) skipEmpty() {
	for r.pos < len(r.lines) {
		content := strings.TrimSpace(r.lines[r.pos])
		if content != "" && !strings.HasPrefix(content, "#") {
			return
		}
		r.pos++
	}
}

// at reports whether the next line with content has exactly this indentation.
func (r *yamlReader) at(indent int) bool {
	r.skipEmpty()
	return r.pos < len(r.lines) && indentOf(r.lines[r.pos]) == indent
}

func (r *yamlReader) block(indent int) (any, error) {
	if isDash(r.lines[r.pos][indent:]) {
		return r.sequence(indent)
	}
	return r.mapping(indent)
}

func (r *yamlReader) sequence(indent int) (any, error) {
	list := []any{}
	for r.at(indent) && isDash(r.lines[r.pos][indent:]) {
		rest := strings.TrimLeft(r.lines[r.pos][indent+1:], " ")
		if _, _, isMap := splitKey(rest); isMap && !strings.HasPrefix(rest, "{") {
			// "- key: value": a mapping that starts on the line of the dash.
			inner := len(r.lines[r.pos]) - len(rest)
			r.lines[r.pos] = strings.Repeat(" ", inner) + rest
			item, err := r.mapping(inner)
			if err != nil {
				return nil, err
			}
			list = append(list, item)
			continue
		}
		item, err := r.value(rest, indent)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, nil
}

func (r *yamlReader) mapping(indent int) (any, error) {
	result := map[string]any{}
	for r.at(indent) {
		key, rest, ok := splitKey(r.lines[r.pos][indent:])
		if !ok {
			return nil, r.errorf("expected `key: value`")
		}
		if _, repeated := result[key]; repeated {
			return nil, r.errorf("repeated key %q", key)
		}
		value, err := r.value(rest, indent)
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

// splitKey splits `key: value`. The key may be quoted.
func splitKey(content string) (key, rest string, ok bool) {
	if content != "" && (content[0] == '"' || content[0] == '\'') {
		end := strings.IndexByte(content[1:], content[0])
		if end < 0 || !strings.HasPrefix(content[end+2:], ":") {
			return "", "", false
		}
		return content[1 : end+1], strings.TrimSpace(content[end+3:]), true
	}
	if before, after, found := strings.Cut(content, ": "); found && !strings.Contains(before, " #") {
		return strings.TrimSpace(before), strings.TrimSpace(after), true
	}
	bare := strings.TrimSpace(stripComment(content))
	if strings.HasSuffix(bare, ":") {
		return strings.TrimSuffix(bare, ":"), "", true
	}
	return "", "", false
}

// value reads what follows a key or a dash; parent is the indentation of it.
func (r *yamlReader) value(rest string, parent int) (any, error) {
	switch {
	case rest == "" || strings.HasPrefix(rest, "#"):
		return r.nested(parent)
	case rest[0] == '|' || rest[0] == '>':
		return r.literal(rest, parent)
	case rest[0] == '[' || rest[0] == '{':
		return r.flow(rest)
	case strings.ContainsRune("&*!", rune(rest[0])):
		return nil, r.errorf("anchors, aliases and types are not supported: %s", rest)
	}
	scalar, err := scalarOf(rest)
	if err != nil {
		return nil, r.errorf("%v", err)
	}
	r.pos++
	return scalar, nil
}

func (r *yamlReader) nested(parent int) (any, error) {
	wasDash := isDash(strings.TrimSpace(r.lines[r.pos]))
	r.pos++
	r.skipEmpty()
	if r.pos >= len(r.lines) {
		return "", nil
	}
	indent := indentOf(r.lines[r.pos])
	// The items of a list may sit at the indentation of its key.
	sameLevelList := indent == parent && !wasDash && isDash(r.lines[r.pos][indent:])
	if indent > parent || sameLevelList {
		return r.block(indent)
	}
	return "", nil
}

func (r *yamlReader) literal(header string, parent int) (any, error) {
	style := strings.TrimSpace(stripComment(header))
	if len(style) > 2 || (len(style) == 2 && !strings.ContainsRune("+-", rune(style[1]))) {
		return nil, r.errorf("unsupported text header %q", style)
	}
	r.pos++
	var body []string
	indent := -1
	for ; r.pos < len(r.lines); r.pos++ {
		line := r.lines[r.pos]
		if strings.TrimSpace(line) == "" {
			body = append(body, "")
			continue
		}
		if indent < 0 {
			indent = indentOf(line)
		}
		if indentOf(line) <= parent || indentOf(line) < indent {
			break
		}
		body = append(body, line[indent:])
	}
	separator := "\n"
	if style[0] == '>' {
		separator = " "
	}
	text := strings.TrimRight(strings.Join(body, separator), "\n ")
	if !strings.HasSuffix(style, "-") {
		text += "\n"
	}
	return text, nil
}

func (r *yamlReader) flow(first string) (any, error) {
	text := stripComment(first)
	for {
		value, rest, err := parseFlow(text)
		if err == nil && strings.TrimSpace(rest) != "" {
			return nil, r.errorf("text after a flow value: %s", rest)
		}
		r.pos++
		if err == nil {
			return value, nil
		}
		if r.pos >= len(r.lines) {
			return nil, r.errorf("%v", err)
		}
		text += " " + strings.TrimSpace(stripComment(r.lines[r.pos]))
	}
}

func parseFlow(text string) (value any, rest string, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", fmt.Errorf("unfinished flow value")
	}
	switch text[0] {
	case '[':
		return parseFlowList(text[1:])
	case '{':
		return parseFlowMap(text[1:])
	case '"', '\'':
		end := strings.IndexByte(text[1:], text[0])
		if end < 0 {
			return nil, "", fmt.Errorf("unfinished quote")
		}
		return text[1 : end+1], text[end+2:], nil
	}
	end := strings.IndexAny(text, ",]}")
	if strings.HasPrefix(text, "${{") {
		if closing := strings.Index(text, "}}"); closing >= 0 {
			end = closing + 2
		}
	}
	if end < 0 {
		return nil, "", fmt.Errorf("unfinished flow value")
	}
	return strings.TrimSpace(text[:end]), text[end:], nil
}

func parseFlowList(text string) (any, string, error) {
	list := []any{}
	for {
		text = strings.TrimLeft(text, " ,")
		if strings.HasPrefix(text, "]") {
			return list, text[1:], nil
		}
		value, rest, err := parseFlow(text)
		if err != nil {
			return nil, "", err
		}
		list, text = append(list, value), rest
	}
}

func parseFlowMap(text string) (any, string, error) {
	result := map[string]any{}
	for {
		text = strings.TrimLeft(text, " ,")
		if strings.HasPrefix(text, "}") {
			return result, text[1:], nil
		}
		key, after, found := strings.Cut(text, ":")
		if !found {
			return nil, "", fmt.Errorf("unfinished flow mapping")
		}
		value, rest, err := parseFlow(after)
		if err != nil {
			return nil, "", err
		}
		result[strings.Trim(strings.TrimSpace(key), `"'`)], text = value, rest
	}
}

func scalarOf(text string) (string, error) {
	if text[0] != '"' && text[0] != '\'' {
		return strings.TrimSpace(stripComment(text)), nil
	}
	end := strings.LastIndexByte(text, text[0])
	if end == 0 || strings.TrimSpace(stripComment(" "+text[end+1:])) != "" {
		return "", fmt.Errorf("unsupported quoted text %s", text)
	}
	inner := text[1:end]
	if text[0] == '\'' {
		return strings.ReplaceAll(inner, "''", "'"), nil
	}
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n").Replace(inner), nil
}

func stripComment(text string) string {
	if strings.HasPrefix(text, "#") {
		return ""
	}
	before, _, _ := strings.Cut(text, " #")
	return before
}
