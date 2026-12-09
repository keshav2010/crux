package orchestrator

import (
	"strings"
	"testing"
)

func TestRosterBlurb(t *testing.T) {
	if got := rosterBlurb("  "); got != "(no description)" {
		t.Errorf("empty persona: %q", got)
	}
	if got := rosterBlurb("You are a code reviewer.\n\nFocus on Go."); got != "You are a code reviewer. Focus on Go." {
		t.Errorf("lines should be joined: %q", got)
	}
	long := rosterBlurb(strings.Repeat("word ", 200))
	if n := len([]rune(long)); n > rosterBlurbRunes+1 || !strings.HasSuffix(long, "…") {
		t.Errorf("long persona not cut: %d runes, %q", n, long[len(long)-5:])
	}
}
