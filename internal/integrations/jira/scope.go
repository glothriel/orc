package jira

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var issueKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-[0-9]+$`)

type jqlTokenKind int

const (
	jqlWord jqlTokenKind = iota
	jqlOpen
	jqlClose
	jqlQuoted
)

type jqlToken struct {
	kind jqlTokenKind
	text string
}

// tokenizeJQL splits jql into words, parentheses and quoted strings. A quoted
// string is delimited by " or ' and may contain backslash escapes.
func tokenizeJQL(jql string) ([]jqlToken, error) {
	var tokens []jqlToken
	rs := []rune(jql)
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case strings.ContainsRune(" \t\n\r\f\v", r):
			i++
		case r == '(':
			tokens = append(tokens, jqlToken{jqlOpen, "("})
			i++
		case r == ')':
			tokens = append(tokens, jqlToken{jqlClose, ")"})
			i++
		case r == '"' || r == '\'':
			start := i
			i++
			closed := false
			for i < len(rs) {
				if rs[i] == '\\' {
					i += 2
					continue
				}
				if rs[i] == r {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("unterminated quoted string")
			}
			tokens = append(tokens, jqlToken{jqlQuoted, string(rs[start:i])})
		default:
			start := i
			for i < len(rs) && !strings.ContainsRune(" \t\n\r\f\v()\"'", rs[i]) {
				i++
			}
			tokens = append(tokens, jqlToken{jqlWord, string(rs[start:i])})
		}
	}
	return tokens, nil
}

// checkJQL rejects JQL with unbalanced parentheses, a parenthesis closing
// below depth 0, or an ORDER BY clause. Quoted strings are not inspected.
func checkJQL(jql string) error {
	tokens, err := tokenizeJQL(jql)
	if err != nil {
		return err
	}
	depth := 0
	for i, t := range tokens {
		switch t.kind {
		case jqlOpen:
			depth++
		case jqlClose:
			depth--
			if depth < 0 {
				return errors.New("unbalanced parentheses: ')' closes nothing")
			}
		case jqlWord:
			if strings.EqualFold(t.text, "order") && i+1 < len(tokens) &&
				tokens[i+1].kind == jqlWord && strings.EqualFold(tokens[i+1].text, "by") {
				return errors.New("ORDER BY is not allowed in jql")
			}
		case jqlQuoted:
		}
	}
	if depth != 0 {
		return errors.New("unbalanced parentheses: '(' is not closed")
	}
	return nil
}

// Scoped returns `(<scope>) AND (<jql>)`; an empty jql gives the scope only,
// an empty scope gives the jql unwrapped. The jql is checked first.
func Scoped(scope, jql string) (string, error) {
	scope, jql = strings.TrimSpace(scope), strings.TrimSpace(jql)
	if err := checkJQL(jql); err != nil {
		return "", err
	}
	switch {
	case jql == "":
		return scope, nil
	case scope == "":
		return jql, nil
	}
	return fmt.Sprintf("(%s) AND (%s)", scope, jql), nil
}

// KeyInScope returns `key = K AND (<scope>)`, or `key = K` for an empty
// scope. A key not shaped like PROJ-123 is rejected.
func KeyInScope(scope, key string) (string, error) {
	if !issueKeyRE.MatchString(key) {
		return "", fmt.Errorf("invalid issue key %q", key)
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "key = " + key, nil
	}
	return fmt.Sprintf("key = %s AND (%s)", key, scope), nil
}

// Order maps an order name of jira_search to its JQL field.
func Order(name string) (string, error) {
	switch name {
	case "updated", "created", "key":
		return name, nil
	}
	return "", fmt.Errorf("invalid order %q: one of updated, created, key", name)
}
