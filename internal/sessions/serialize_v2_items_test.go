package sessions

import (
	"testing"

	transcript "github.com/xhcz/sessionman/protocol/transcript"
)

func TestSerializeCodexProtocolItemsMatchesRolloutPayloads(t *testing.T) {
	msgs := []ProtocolMessage{
		{
			ID:         "m1",
			Source:     transcript.SourceS1,
			Mutability: transcript.MutabilityCurrent,
			Slot:       "board-overview",
			Content:    []transcript.ContentBlock{{Type: transcript.BlockText, Text: "My task board"}},
		},
		{
			ID:         "m2",
			Source:     transcript.SourceUser,
			Mutability: transcript.MutabilityDelta,
			Content:    []transcript.ContentBlock{{Type: transcript.BlockText, Text: "hello"}},
		},
		{
			ID:         "m3",
			Source:     transcript.SourceS2,
			Mutability: transcript.MutabilityDelta,
			Content: []transcript.ContentBlock{
				{Type: transcript.BlockToolUse, ID: "call_1", Name: "exec_command", Input: map[string]any{"cmd": "echo hi"}},
				{Type: transcript.BlockToolUse, ID: "call_2", Name: "apply_patch", Input: map[string]any{"raw": "*** Begin Patch"}},
			},
		},
		{
			ID:         "m4",
			Source:     transcript.SourceWorld,
			Mutability: transcript.MutabilityDelta,
			ToolResult: &transcript.ToolResult{ToolUseID: "call_1", ToolName: "exec_command", Result: "hi\n"},
		},
		{
			ID:         "m5",
			Source:     transcript.SourceWorld,
			Mutability: transcript.MutabilityDelta,
			ToolResult: &transcript.ToolResult{ToolUseID: "call_2", ToolName: "apply_patch", Result: "ok"},
		},
		{
			ID:         "m6",
			Source:     transcript.SourceS2,
			Mutability: transcript.MutabilityDelta,
			Content:    []transcript.ContentBlock{{Type: transcript.BlockText, Text: "done"}},
		},
	}

	items, ok := SerializeCodexProtocolItems(msgs)
	if !ok {
		t.Fatalf("expected all standard protocol messages to be injectable")
	}
	wantTypes := []string{
		"message",                 // developer (s1)
		"message",                 // user
		"function_call",           // exec_command
		"custom_tool_call",        // apply_patch
		"function_call_output",    // call_1
		"custom_tool_call_output", // call_2
		"message",                 // assistant
	}
	if len(items) != len(wantTypes) {
		t.Fatalf("got %d items, want %d: %#v", len(items), len(wantTypes), items)
	}
	for i, wt := range wantTypes {
		if got := items[i]["type"]; got != wt {
			t.Errorf("item[%d].type = %v, want %s", i, got, wt)
		}
	}

	empty, ok := SerializeCodexProtocolItems(nil)
	if !ok || len(empty) != 0 {
		t.Fatalf("expected nil/empty items for empty input, got (%v, %v)", empty, ok)
	}
}
