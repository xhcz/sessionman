package sessions

import (
	"encoding/json"
	"testing"

	transcript "github.com/xhcz/sessionman/protocol/transcript"
)

func TestPiS1DeltaStaysPositionalAndRoundTrips(t *testing.T) {
	text := func(s string) []ContentBlock { return []ContentBlock{{Type: transcript.BlockText, Text: s}} }
	session := ProtocolSession{
		ProtocolVersion: transcript.ProtocolVersion, ID: "11111111-1111-4111-8111-111111111111", Provider: "claude",
		Messages: []ProtocolMessage{
			{ID: "sys", Source: transcript.SourceS1, Mutability: transcript.MutabilityConstant, Slot: "instructions", Content: text("be terse"), Timestamp: "2026-12-01T00:00:00Z"},
			{ID: "u1", Source: transcript.SourceUser, Mutability: transcript.MutabilityDelta, Content: text("hello"), Timestamp: "2026-12-01T00:00:01Z"},
			{ID: "note", Source: transcript.SourceS1, Mutability: transcript.MutabilityDelta, Content: text("budget is low"), Timestamp: "2026-12-01T00:00:02Z"},
			{ID: "a1", Source: transcript.SourceS2, Mutability: transcript.MutabilityDelta, Content: text("hi"), Timestamp: "2026-12-01T00:00:03Z"},
		},
	}
	prepared, systemPrompt := PreparePiProtocolTranscript(session, "")
	if systemPrompt != "be terse" {
		t.Fatalf("system prompt = %q, want only the constant s1", systemPrompt)
	}
	prepared.ID, prepared.ProtocolVersion = session.ID, session.ProtocolVersion

	records := SerializePiProtocol(prepared)
	var custom map[string]any
	for _, record := range records {
		if record["type"] == "custom_message" {
			custom = record
		}
		if record["type"] == "message" && record["message"].(map[string]any)["role"] == "system" {
			t.Fatalf("s1 delta written as a system message: %#v", record)
		}
	}
	if custom == nil || custom["id"] != "note" || custom["parentId"] != "u1" || custom["customType"] != PiS1CustomType ||
		custom["content"] != "budget is low" || custom["display"] != false || custom["timestamp"] != "2026-12-01T00:00:02Z" {
		t.Fatalf("unexpected custom_message record: %#v", custom)
	}
	if last := records[len(records)-1]; last["id"] != "a1" || last["parentId"] != "note" {
		t.Fatalf("assistant not chained after the s1 delta: %#v", last)
	}

	// Pi's own extension custom messages are not sessionman content.
	records = append(records, map[string]any{"type": "custom_message", "id": "ext", "parentId": "a1", "timestamp": "2026-12-01T00:00:04Z", "customType": "other-extension", "content": "x", "display": true})
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	parsed, ok := ParseProtocolRecords("pi", decoded, "test.jsonl")
	if !ok {
		t.Fatal("pi records did not parse")
	}
	var got []string
	for _, e := range parsed.Messages {
		got = append(got, e.ID+":"+e.Source+"/"+e.Mutability+":"+transcript.TextContent(e))
	}
	want := []string{"u1:user/delta:hello", "note:s1/delta:budget is low", "a1:s2/delta:hi"}
	if len(got) != len(want) {
		t.Fatalf("parsed = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parsed = %v, want %v", got, want)
		}
	}
}
