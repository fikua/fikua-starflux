package acceptance

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// The `if:` conditions of GitHub Actions: enough of the language to know if a
// job runs for an event. What it does not know is an error.

type context struct {
	values map[string]string // github.ref, matrix.arch, env.X...
	failed bool              // something before this job or step failed
}

var expressionToken = regexp.MustCompile(`'[^']*'|&&|\|\||==|!=|[!(),]|[A-Za-z0-9_][A-Za-z0-9_.*-]*`)

type expressionReader struct {
	tokens []string
	ctx    context
}

// condition evaluates an `if:`. Without one, or without a status function,
// GitHub adds success().
func condition(text string, ctx context) (bool, error) {
	text = strings.TrimSpace(text)
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "${{"), "}}"))
	if text == "" {
		return !ctx.failed, nil
	}
	if left := strings.TrimSpace(expressionToken.ReplaceAllString(text, "")); left != "" {
		return false, fmt.Errorf("the tests do not understand %q in the condition %q", left, text)
	}
	r := &expressionReader{tokens: expressionToken.FindAllString(text, -1), ctx: ctx}
	hasStatus := false
	for _, t := range r.tokens {
		hasStatus = hasStatus || t == "always" || t == "failure" || t == "cancelled" || t == "success"
	}
	value, err := r.or()
	if err == nil && len(r.tokens) > 0 {
		err = fmt.Errorf("unexpected %q", r.tokens[0])
	}
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", text, err)
	}
	return truthy(value) && (hasStatus || !ctx.failed), nil
}

func truthy(value string) bool { return value != "" && value != "false" && value != "0" }

func boolean(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (r *expressionReader) take(token string) bool {
	if len(r.tokens) > 0 && r.tokens[0] == token {
		r.tokens = r.tokens[1:]
		return true
	}
	return false
}

func (r *expressionReader) or() (string, error) {
	left, err := r.and()
	for err == nil && r.take("||") {
		var right string
		right, err = r.and()
		if !truthy(left) {
			left = right
		}
	}
	return left, err
}

func (r *expressionReader) and() (string, error) {
	left, err := r.compare()
	for err == nil && r.take("&&") {
		var right string
		right, err = r.compare()
		if truthy(left) {
			left = right
		}
	}
	return left, err
}

func (r *expressionReader) compare() (string, error) {
	left, err := r.operand()
	if err != nil || len(r.tokens) == 0 || (r.tokens[0] != "==" && r.tokens[0] != "!=") {
		return left, err
	}
	equal := r.tokens[0] == "=="
	r.tokens = r.tokens[1:]
	right, err := r.operand()
	return boolean(strings.EqualFold(left, right) == equal), err
}

func (r *expressionReader) operand() (string, error) {
	if len(r.tokens) == 0 {
		return "", fmt.Errorf("it ends too soon")
	}
	token := r.tokens[0]
	r.tokens = r.tokens[1:]
	switch {
	case token == "!":
		value, err := r.operand()
		return boolean(!truthy(value)), err
	case token == "(":
		value, err := r.or()
		if err == nil && !r.take(")") {
			err = fmt.Errorf("a parenthesis is not closed")
		}
		return value, err
	case token[0] == '\'':
		return strings.Trim(token, "'"), nil
	case r.take("("):
		return r.call(token)
	}
	if token == "true" || token == "false" {
		return token, nil
	}
	return r.ctx.values[token], nil
}

func (r *expressionReader) call(name string) (string, error) {
	var args []string
	for !r.take(")") {
		arg, err := r.or()
		if err != nil {
			return "", err
		}
		args = append(args, arg)
		r.take(",")
	}
	switch {
	case name == "always":
		return "true", nil
	case name == "success":
		return boolean(!r.ctx.failed), nil
	case name == "failure":
		return boolean(r.ctx.failed), nil
	case name == "cancelled":
		return "false", nil
	case name == "startsWith" && len(args) == 2:
		return boolean(strings.HasPrefix(strings.ToLower(args[0]), strings.ToLower(args[1]))), nil
	case name == "endsWith" && len(args) == 2:
		return boolean(strings.HasSuffix(strings.ToLower(args[0]), strings.ToLower(args[1]))), nil
	case name == "contains" && len(args) == 2:
		return boolean(strings.Contains(strings.ToLower(args[0]), strings.ToLower(args[1]))), nil
	}
	return "", fmt.Errorf("the tests do not know the function %s", name)
}

var placeholder = regexp.MustCompile(`\$\{\{([^}]*)\}\}`)

// fill replaces every ${{ name }} with its value, or with unknown.
func fill(text string, values map[string]string, unknown string) string {
	return placeholder.ReplaceAllStringFunc(text, func(found string) string {
		name := strings.TrimSpace(found[3 : len(found)-2])
		if value, ok := values[name]; ok {
			return value
		}
		return unknown
	})
}

// event is something that happens on GitHub and may start a workflow.
type event struct {
	name string // push, pull_request...
	ref  string
}

func (e event) String() string { return e.name + " on " + e.ref }

func (e event) refName() string {
	for _, prefix := range []string{"refs/heads/", "refs/tags/", "refs/pull/"} {
		if name, ok := strings.CutPrefix(e.ref, prefix); ok {
			return name
		}
	}
	return e.ref
}

func (e event) isTag() bool { return strings.HasPrefix(e.ref, "refs/tags/") }

func (e event) values() map[string]string {
	refType := "branch"
	if e.isTag() {
		refType = "tag"
	}
	return map[string]string{
		"github.event_name":    e.name,
		"github.ref":           e.ref,
		"github.ref_name":      e.refName(),
		"github.ref_type":      refType,
		"github.repository":    "fikua/fikua-starflux",
		"github.token":         "test-token",
		"github.sha":           "0000000000000000000000000000000000000000",
		"secrets.GITHUB_TOKEN": "test-token",
	}
}

// startsOn reports whether the `on:` of a workflow answers to the event.
func startsOn(on any, e event) bool {
	switch v := on.(type) {
	case string:
		return v == e.name
	case []any:
		for _, name := range v {
			if name == e.name {
				return true
			}
		}
		return false
	case map[string]any:
		filters, listens := v[e.name]
		if !listens {
			return false
		}
		if e.name != "push" {
			return true
		}
		return pushFilter(asMap(filters), e)
	}
	return false
}

func pushFilter(filters map[string]any, e event) bool {
	mine, other := "branches", "tags"
	if e.isTag() {
		mine, other = other, mine
	}
	if patterns, ok := filters[mine]; ok {
		return matchesAny(patterns, e.refName())
	}
	if patterns, ok := filters[mine+"-ignore"]; ok {
		return !matchesAny(patterns, e.refName())
	}
	_, onlyOther := filters[other]
	_, onlyOtherIgnored := filters[other+"-ignore"]
	return !onlyOther && !onlyOtherIgnored
}

func matchesAny(patterns any, name string) bool {
	matched := false
	for _, p := range asList(patterns) {
		pattern, negative := strings.CutPrefix(p, "!")
		if pattern == "**" {
			matched = !negative
			continue
		}
		if ok, _ := path.Match(pattern, name); ok {
			matched = !negative
		}
	}
	return matched
}

func asMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func asText(value any) string {
	s, _ := value.(string)
	return s
}

// asList reads a list of texts, or one text alone.
func asList(value any) []string {
	if s, ok := value.(string); ok && s != "" {
		return []string{s}
	}
	items, _ := value.([]any)
	var result []string
	for _, item := range items {
		result = append(result, asText(item))
	}
	return result
}
