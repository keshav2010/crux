package orchestrator

import (
	"testing"

	"crux/internal/provider"
)

func TestFlattenToolsLeavesPlainMessagesAndKeepsTheExchange(t *testing.T) {
	in := []provider.Message{
		{Role: provider.RoleUser, Content: "ask coder"},
		{Role: provider.RoleAssistant, Content: "Asking.", ToolCalls: []provider.ToolCall{{ID: "1", Name: "delegate"}}},
		{Role: provider.RoleTool, ToolCallID: "1", Content: "Reply from coder: done"},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "2", Name: "delegate"}}},
	}
	out := flattenTools(in)
	want := []provider.Message{
		{Role: provider.RoleUser, Content: "ask coder"},
		{Role: provider.RoleAssistant, Content: "Asking."},
		{Role: provider.RoleUser, Content: "Reply from coder: done"},
		{Role: provider.RoleAssistant, Content: "(asking another agent)"},
	}
	if len(out) != len(want) {
		t.Fatalf("got %+v", out)
	}
	for i := range want {
		if out[i].Role != want[i].Role || out[i].Content != want[i].Content || len(out[i].ToolCalls) != 0 || out[i].ToolCallID != "" {
			t.Errorf("message %d = %+v, want %+v", i, out[i], want[i])
		}
	}
}

func TestPreviewAndTruncate(t *testing.T) {
	long := make([]rune, taskPreviewRunes+50)
	for i := range long {
		long[i] = 'é'
	}
	if got := preview(string(long)); len([]rune(got)) != taskPreviewRunes+1 {
		t.Errorf("preview kept %d runes", len([]rune(got)))
	}
	if got, cut := truncateRunes("short", 10); got != "short" || cut {
		t.Errorf("truncateRunes(short) = %q, %v", got, cut)
	}
	if got, cut := truncateRunes("abcdef", 3); got != "abc" || !cut {
		t.Errorf("truncateRunes(abcdef, 3) = %q, %v", got, cut)
	}
}
