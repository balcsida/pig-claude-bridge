package bridge

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	jsonNumber              = regexp.MustCompile(`^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$`)
	jsonNumberBeforeExpDigs = regexp.MustCompile(`^(-?(?:0|[1-9]\d*)(?:\.\d+)?)[eE][+-]?$`)
)

// partialToolArgs is the object a tool call's argument text holds so far, for showing
// the call while it streams (pi-claude-bridge #294, pi-ai's rules for incomplete
// text): an unterminated string shows the characters read, an unterminated container
// its members, a member whose key or value has not started is left out, a cut
// literal or number shows once it is one. nil when the text is not an object yet or
// is malformed.
func partialToolArgs(text string) map[string]any {
	type frame struct {
		object    bool
		expectKey bool
		safe      int // text[:safe] ends this container's complete members
	}
	var stack []frame
	finish := func(repaired string) map[string]any {
		var closers strings.Builder
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].object {
				closers.WriteByte('}')
			} else {
				closers.WriteByte(']')
			}
		}
		var args map[string]any
		if json.Unmarshal([]byte(repaired+closers.String()), &args) != nil {
			return nil
		}
		return args
	}
	valueDone := func(end int) {
		top := &stack[len(stack)-1]
		top.safe, top.expectKey = end, top.object
	}
	for i := 0; i < len(text); {
		c := text[i]
		if len(stack) == 0 && c != '{' && !strings.ContainsRune(" \t\r\n", rune(c)) {
			return nil // tool arguments are an object
		}
		switch c {
		case ' ', '\t', '\r', '\n', ',':
			i++
		case ':':
			stack[len(stack)-1].expectKey = false
			i++
		case '{', '[':
			stack = append(stack, frame{object: c == '{', expectKey: c == '{', safe: i + 1})
			i++
		case '}', ']':
			stack = stack[:len(stack)-1]
			i++
			if len(stack) == 0 {
				return finish(text[:i])
			}
			valueDone(i)
		case '"':
			top := &stack[len(stack)-1]
			end := i + 1
			for end < len(text) && text[end] != '"' {
				if text[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(text) { // unterminated
				if top.object && top.expectKey {
					return finish(text[:top.safe])
				}
				return finish(text[:i+1] + withoutCutEscape(text[i+1:]) + `"`)
			}
			if top.object && top.expectKey {
				top.expectKey = false // the key; its value decides whether the member shows
			} else {
				valueDone(end + 1)
			}
			i = end + 1
		default:
			top := &stack[len(stack)-1]
			end := i
			for end < len(text) && !strings.ContainsRune(" \t\r\n,:}]", rune(text[end])) {
				end++
			}
			if end == len(text) { // unterminated
				if scalar := completedScalar(text[i:]); scalar != "" && !(top.object && top.expectKey) {
					return finish(text[:i] + scalar)
				}
				return finish(text[:top.safe])
			}
			valueDone(end)
			i = end
		}
	}
	if len(stack) == 0 {
		return nil
	}
	return finish(text[:stack[len(stack)-1].safe])
}

// withoutCutEscape drops an escape sequence the text ends in the middle of.
func withoutCutEscape(body string) string {
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		need := 2
		if i+1 < len(body) && body[i+1] == 'u' {
			need = 6
		}
		if i+need > len(body) {
			return body[:i]
		}
		i += need - 1
	}
	return body
}

// completedScalar is the literal or number an unterminated token stands for, "" when none yet.
func completedScalar(token string) string {
	for _, literal := range []string{"true", "false", "null"} {
		if strings.HasPrefix(literal, token) {
			return literal
		}
	}
	if jsonNumber.MatchString(token) {
		return token
	}
	if m := jsonNumberBeforeExpDigs.FindStringSubmatch(token); m != nil {
		return m[1]
	}
	return ""
}
