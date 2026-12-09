package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var mentionRe = regexp.MustCompile(`@agent:([A-Za-z0-9][A-Za-z0-9_-]*)`)

// Parsed is the result of scanning a message for @agent: mentions.
type Parsed struct {
	// Target is the agent named by a mention at the very start of the message, or "".
	Target string
	// References are agents mentioned anywhere else, in order, without duplicates.
	References []string
}

// Parse scans text for @agent:<name> mentions following the rules in docs/CLI.md:
// only a mention at the start of the message routes it; any other mention is a
// reference; a backslash before the "@" escapes the mention.
// The text is never modified.
func Parse(text string) Parsed {
	var p Parsed
	lead := len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace))
	for _, m := range mentionRe.FindAllStringSubmatchIndex(text, -1) {
		start := m[0]
		if escaped(text, start) || !boundaryBefore(text, start) {
			continue
		}
		name := text[m[2]:m[3]]
		if start == lead && p.Target == "" {
			p.Target = name
			continue
		}
		p.References = appendUnique(p.References, name)
	}
	return p
}

func escaped(text string, i int) bool { return i > 0 && text[i-1] == '\\' }

func boundaryBefore(text string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return !(unicode.IsLetter(r) || unicode.IsDigit(r))
}

func appendUnique(list []string, s string) []string {
	for _, e := range list {
		if e == s {
			return list
		}
	}
	return append(list, s)
}
