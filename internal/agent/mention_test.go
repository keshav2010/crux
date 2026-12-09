package agent

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		wantTarget string
		wantRefs   []string
	}{
		{"plain text", "hello there", "", nil},
		{"leading routes", "@agent:coder fix this", "coder", nil},
		{"leading after whitespace", "  @agent:coder fix this", "coder", nil},
		{"inline is a reference", "hi orch, could u check with @agent:coder?", "", []string{"coder"}},
		{"leading plus reference", "@agent:a ask @agent:b", "a", []string{"b"}},
		{"second leading-style mention is a reference", "@agent:a @agent:b do x", "a", []string{"b"}},
		{"duplicates collapse", "see @agent:b and @agent:b", "", []string{"b"}},
		{"escaped leading is literal", `\@agent:coder fix`, "", nil},
		{"escaped inline is literal", `ask \@agent:coder`, "", nil},
		{"not at token boundary", "mail me@agent:coder", "", nil},
		{"trailing punctuation", "@agent:coder, please", "coder", nil},
		{"hyphen and underscore", "@agent:my-agent_2 go", "my-agent_2", nil},
		{"other kinds are plain text", "@file:notes.txt summarise", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Parse(tt.in)
			if got.Target != tt.wantTarget {
				t.Errorf("Target = %q, want %q", got.Target, tt.wantTarget)
			}
			if !reflect.DeepEqual(got.References, tt.wantRefs) {
				t.Errorf("References = %v, want %v", got.References, tt.wantRefs)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"main", "coder", "a1", "my-agent", "my_agent"} {
		if !ValidName(ok) {
			t.Errorf("ValidName(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "-x", "_x", "has space", "a:b", "a@b"} {
		if ValidName(bad) {
			t.Errorf("ValidName(%q) = true, want false", bad)
		}
	}
}
