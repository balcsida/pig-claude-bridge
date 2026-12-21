package convert

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccsession"
)

const fixturePath = "../../../../tests/fixtures/pi-history-310.jsonl"

func loadFixture(t *testing.T) []map[string]any {
	t.Helper()
	f, err := os.Open(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var msgs []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return msgs
}

// volatile are the record fields that legitimately differ between two builds
// of the same history: identity and clock, none of which reaches the prompt.
var volatile = []string{"uuid", "parentUuid", "sessionId", "timestamp", "slug", "requestId"}

// transcript is the whole write path — ConvertPiMessages, RepairToolPairing,
// Session.ImportMessages — reduced to the record content the prompt cache is
// keyed on (port of diag/lib/write-path.mjs).
func transcript(t *testing.T, piMessages []map[string]any) []string {
	t.Helper()
	anthropic, _, _, err := ConvertPiMessages(piMessages, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	repaired := ccsession.RepairToolPairing(anthropic)
	// A fixed project path, since the cwd field is not volatile; nothing is saved.
	session, err := ccsession.Create(ccsession.Options{ProjectPath: "/work", ClaudeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(repaired) > 0 {
		if err := session.ImportMessages(repaired, nil); err != nil {
			t.Fatal(err)
		}
	}
	var out []string
	for _, raw := range session.Records() {
		var r map[string]any
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		for _, k := range volatile {
			delete(r, k)
		}
		if msg, ok := r["message"].(map[string]any); ok {
			delete(msg, "id")
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

// settledPrefixes are the prefix lengths at which every tool call issued so far
// has its result. Truncating mid-turn leaves the repair no choice but to stand
// in a synthetic stub, so only settled prefixes can be expected to extend cleanly.
// A boundary whose latest assistant message holds unreplayable thinking and nothing
// that converts is left out too: ConvertPiMessages drops that message while it is the
// latest and stands a placeholder in once a later one appears (pi-claude-bridge #248).
func settledPrefixes(messages []map[string]any) []int {
	var lengths []int
	pending := map[string]bool{}
	droppedAtTail := false
	for i, msg := range messages {
		if blocks, _ := msg["content"].([]any); msg["role"] == "assistant" && len(blocks) > 0 {
			unreplayable, converts := false, false
			for _, b := range blocks {
				bm, _ := b.(map[string]any)
				replayable := msg["provider"] == ProviderID && str(bm["thinkingSignature"]) != ""
				switch bm["type"] {
				case "toolCall":
					pending[bm["id"].(string)] = true
					converts = true
				case "text":
					converts = converts || str(bm["text"]) != ""
				case "thinking":
					unreplayable = unreplayable || !replayable
					converts = converts || replayable
				}
			}
			droppedAtTail = unreplayable && !converts
		}
		if msg["role"] == "toolResult" {
			delete(pending, msg["toolCallId"].(string))
		}
		if len(pending) == 0 && !droppedAtTail {
			lengths = append(lengths, i+1)
		}
	}
	return lengths
}

func assertPrefix(t *testing.T, shorter, longer []string, label string) {
	t.Helper()
	for i := range shorter {
		if i >= len(longer) || longer[i] != shorter[i] {
			t.Fatalf("%s: record %d of %d diverged", label, i, len(shorter))
		}
	}
}

// Parallel calls, a steer landing between their results, an image result, an
// error result, empty content, exotic tool ids, thinking with and without a
// signature, and thinking from providers whose signatures we may not replay.
const exoticJSON = `[
	{"role":"user","content":"start"},
	{"role":"assistant","provider":"claude-bridge","content":[
		{"type":"thinking","thinking":"planning","thinkingSignature":"sigA"},
		{"type":"text","text":"reading two files"},
		{"type":"toolCall","id":"functions.read:0","name":"read","arguments":{"path":"a"}},
		{"type":"toolCall","id":"functions.read:1","name":"read","arguments":{"path":"b"}}]},
	{"role":"toolResult","toolCallId":"functions.read:0","content":"body a"},
	{"role":"user","content":"actually also check c"},
	{"role":"toolResult","toolCallId":"functions.read:1","content":[
		{"type":"text","text":"shot"},
		{"type":"image","data":"BASE64","mimeType":"image/png"}]},
	{"role":"assistant","provider":"openrouter","content":[
		{"type":"thinking","thinking":"foreign","thinkingSignature":"sigB"},
		{"type":"toolCall","id":"tool call#2@x","name":"my_custom_tool","arguments":{}}]},
	{"role":"toolResult","toolCallId":"tool call#2@x","content":"","isError":true},
	{"role":"assistant","provider":"claude-bridge","content":[{"type":"thinking","thinking":"unsigned"}]},
	{"role":"user","content":""},
	{"role":"user","content":[{"type":"image","data":"IMG","mimeType":"image/jpeg"}]},
	{"role":"assistant","provider":"claude-bridge","content":[{"type":"toolCall","id":"t9","name":"bash","arguments":{"cmd":"ls"}}]},
	{"role":"toolResult","toolCallId":"t9","content":[{"type":"document"}]},
	{"role":"assistant","provider":"claude-bridge","content":[{"type":"text","text":"done"}]}
]`

func TestConversionIsDeterministic(t *testing.T) {
	corpus := loadFixture(t)
	exotic := decodeMessages(t, exoticJSON)

	t.Run("a real 310-message session converts identically twice", func(t *testing.T) {
		if !reflect.DeepEqual(transcript(t, corpus), transcript(t, corpus)) {
			t.Fatal("two conversions differ")
		}
	})

	t.Run("parallel calls, images, errors and thinking blocks convert identically twice", func(t *testing.T) {
		if !reflect.DeepEqual(transcript(t, exotic), transcript(t, exotic)) {
			t.Fatal("two conversions differ")
		}
	})
}

func TestRebuildsExtendTheTranscriptInsteadOfRewritingIt(t *testing.T) {
	corpus := loadFixture(t)
	exotic := decodeMessages(t, exoticJSON)

	t.Run("every settled prefix of a real session is a prefix of the full rebuild", func(t *testing.T) {
		full := transcript(t, corpus)
		lengths := settledPrefixes(corpus)
		if len(lengths) <= 100 {
			t.Fatalf("expected many settled prefixes, got %d", len(lengths))
		}
		for _, n := range lengths {
			assertPrefix(t, transcript(t, corpus[:n]), full, fmt.Sprintf("history[0..%d]", n))
		}
	})

	t.Run("a settled prefix survives every longer history, mid-turn truncation included", func(t *testing.T) {
		for _, n := range settledPrefixes(exotic) {
			shorter := transcript(t, exotic[:n])
			for m := n + 1; m <= len(exotic); m++ {
				assertPrefix(t, shorter, transcript(t, exotic[:m]), fmt.Sprintf("exotic[0..%d] vs [0..%d]", n, m))
			}
		}
	})
}

func TestRepairToolPairingIsIdempotent(t *testing.T) {
	anthropic, _, _, err := ConvertPiMessages(loadFixture(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	once := ccsession.RepairToolPairing(anthropic)
	if !reflect.DeepEqual(ccsession.RepairToolPairing(once), once) {
		t.Fatal("a second repair changed the messages")
	}
}

func TestRealSessionRoundTripsWithEveryToolResultIntact(t *testing.T) {
	corpus := loadFixture(t)
	anthropic, _, _, err := ConvertPiMessages(corpus, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs, wantIDs []string
	for _, m := range ccsession.RepairToolPairing(anthropic) {
		blocks, _ := m.Content.([]ccsession.Block)
		for _, b := range blocks {
			if tr, ok := b.(ccsession.ToolResultBlock); ok {
				gotIDs = append(gotIDs, tr.ToolUseID)
				if strings.Contains(fmt.Sprint(tr.Content), "no tool result recorded") {
					t.Fatalf("stubbed result for %s", tr.ToolUseID)
				}
			}
		}
	}
	for _, m := range corpus {
		if m["role"] == "toolResult" {
			wantIDs = append(wantIDs, m["toolCallId"].(string))
		}
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("tool result ids differ: got %d, want %d", len(gotIDs), len(wantIDs))
	}
}

func TestMapPiToolNameToSdk(t *testing.T) {
	custom := map[string]string{"read": "mcp__custom-tools__read", "kagi_search": "mcp__custom-tools__kagi_search"}
	cases := []struct {
		name   string
		in     string
		custom map[string]string
		want   string
	}{
		{"a nil map is an empty one: the prefix, never a builtin name", "bash", nil, "mcp__custom-tools__bash"},
		{"unserved custom tool keeps its casing under the prefix", "my_Custom_tool", nil, "mcp__custom-tools__my_Custom_tool"},
		{"served tool takes its map entry", "read", custom, "mcp__custom-tools__read"},
		{"unserved tool gets the prefix, never a builtin name", "bash", custom, "mcp__custom-tools__bash"},
		{"empty name", "", custom, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, err := MapPiToolNameToSdk(c.in, c.custom); err != nil || got != c.want {
				t.Fatalf("got %q, %v, want %q", got, err, c.want)
			}
		})
	}

	t.Run("refuses an already-converted name", func(t *testing.T) {
		_, err := MapPiToolNameToSdk("mcp__custom-tools__read", nil)
		const want = `mapPiToolNameToSdk: "mcp__custom-tools__read" is already an SDK tool name — pi history holds pi tool names`
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v", err)
		}
		_, _, _, err = ConvertPiMessages(decodeMessages(t, `[{"role":"assistant","content":[{"type":"toolCall","id":"x","name":"mcp__custom-tools__read","arguments":{}}]}]`), nil, nil)
		if err == nil || err.Error() != want {
			t.Fatalf("ConvertPiMessages err = %v", err)
		}
	})
}

func TestSanitizeToolID(t *testing.T) {
	cases := map[string]string{
		"toolu_01-ok": "toolu_01-ok", "functions.read:0": "functions_read_0", "tool call#2@x": "tool_call_2_x", "é": "_", "😀": "__",
	}
	for in, want := range cases {
		if got := SanitizeToolID(in); got != want {
			t.Errorf("SanitizeToolID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConvertPiMessages(t *testing.T) {
	t.Run("drops an aborted turn, not fabricating a reply", func(t *testing.T) {
		msgs, _, origins, err := ConvertPiMessages(decodeMessages(t, `[{"role":"user","content":"hi"},{"role":"assistant","provider":"claude-bridge","content":[]}]`), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || !reflect.DeepEqual(origins, [][]int{{0}}) {
			t.Fatalf("got %d messages, origins %v", len(msgs), origins)
		}
	})

	// pi-claude-bridge #248: the tail turn must not be a placeholder, which the API rejects.
	const foreignThinking = `{"role":"assistant","provider":"other","content":[{"type":"thinking","thinking":"x","thinkingSignature":"s"},{"type":"mystery"}]}`
	placeholder := ccsession.Message{Role: "assistant", Content: []ccsession.Block{ccsession.TextBlock{Type: "text", Text: "[incompatible content omitted]"}}}
	text := func(s string) ccsession.Message {
		return ccsession.Message{Role: "assistant", Content: []ccsession.Block{ccsession.TextBlock{Type: "text", Text: s}}}
	}
	for name, c := range map[string]struct {
		messages string
		want     []ccsession.Message
	}{
		"keeps a slot when every block of an earlier turn was filtered": {
			`[` + foreignThinking + `,{"role":"assistant","content":[{"type":"text","text":"later"}]}]`, []ccsession.Message{placeholder, text("later")}},
		"drops the latest turn when its thinking cannot be replayed": {`[` + foreignThinking + `]`, []ccsession.Message{}},
		"drops the latest turn when the bridge's own thinking has no signature": {
			`[{"role":"assistant","provider":"claude-bridge","content":[{"type":"thinking","thinking":"cut off"}]}]`, []ccsession.Message{}},
		"keeps the latest turn's text beside its dropped thinking": {
			`[{"role":"assistant","provider":"other","content":[{"type":"thinking","thinking":"x"},{"type":"text","text":"answer"}]}]`, []ccsession.Message{text("answer")}},
		"an empty aborted turn after it does not hide the thinking-only turn": {`[` + foreignThinking + `,{"role":"assistant","content":[]}]`, []ccsession.Message{}},
		"a latest turn filtered for another reason keeps its slot":            {`[{"role":"assistant","content":[{"type":"mystery"}]}]`, []ccsession.Message{placeholder}},
	} {
		t.Run(name, func(t *testing.T) {
			msgs, _, _, err := ConvertPiMessages(decodeMessages(t, c.messages), nil, nil)
			if err != nil || !reflect.DeepEqual(msgs, c.want) {
				t.Fatalf("got %#v, %v", msgs, err)
			}
		})
	}

	t.Run("reads assistant content in either slice type", func(t *testing.T) {
		msgs, _, _, err := ConvertPiMessages([]map[string]any{
			{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "hi"}}},
		}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := []ccsession.Message{{Role: "assistant", Content: []ccsession.Block{ccsession.TextBlock{Type: "text", Text: "hi"}}}}
		if !reflect.DeepEqual(msgs, want) {
			t.Fatalf("got %#v", msgs)
		}
	})

	t.Run("collects parallel results into one user message after their assistant message, with their origins", func(t *testing.T) {
		msgs, ids, origins, err := ConvertPiMessages(decodeMessages(t, `[
			{"role":"assistant","provider":"claude-bridge","content":[{"type":"toolCall","id":"a:1","name":"read","arguments":{}},{"type":"toolCall","id":"b:2","name":"read","arguments":{}}]},
			{"role":"toolResult","toolCallId":"a:1","content":"A"},
			{"role":"user","content":"steer"},
			{"role":"toolResult","toolCallId":"b:2","content":"B","isError":true}]`), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 3 || msgs[1].Role != "user" || msgs[2].Content != "steer" {
			t.Fatalf("got %#v", msgs)
		}
		want := []ccsession.Block{
			ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "a_1", Content: "A"},
			ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "b_2", Content: "B", IsError: true},
		}
		if !reflect.DeepEqual(msgs[1].Content, want) {
			t.Fatalf("got %#v", msgs[1].Content)
		}
		if ids["a:1"] != "a_1" || ids["b:2"] != "b_2" {
			t.Fatalf("ids %v", ids)
		}
		if !reflect.DeepEqual(origins, [][]int{{0}, {1, 3}, {2}}) {
			t.Fatalf("origins %v", origins)
		}
	})

	// pi-claude-bridge #227: Claude Code never sends an empty tool result; live it substitutes
	// these placeholders, and the API rejects an empty result marked is_error.
	t.Run("empty tool results get Claude Code's live placeholders", func(t *testing.T) {
		msgs, _, _, err := ConvertPiMessages(decodeMessages(t, `[
			{"role":"assistant","provider":"claude-bridge","content":[{"type":"toolCall","id":"a","name":"bash","arguments":{}},{"type":"toolCall","id":"b","name":"spaces","arguments":{}}]},
			{"role":"toolResult","toolCallId":"a","toolName":"bash","content":[{"type":"text","text":""}],"isError":true},
			{"role":"toolResult","toolCallId":"b","toolName":"spaces","content":"   "}]`), map[string]string{"bash": "mcp__custom-tools__bash"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := []ccsession.Block{
			ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "a", Content: "Command failed with no output", IsError: true},
			ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "b", Content: "(mcp__custom-tools__spaces completed with no output)"},
		}
		if !reflect.DeepEqual(msgs[1].Content, want) {
			t.Fatalf("got %#v", msgs[1].Content)
		}
		if raw, _ := json.Marshal(msgs[1].Content.([]ccsession.Block)[1]); strings.Contains(string(raw), "is_error") {
			t.Fatalf("is_error is written on a success: %s", raw)
		}
	})

	t.Run("a recorded block replaces the converted result verbatim, by pi tool call id", func(t *testing.T) {
		recorded := map[string]json.RawMessage{"a:1": json.RawMessage(`{"tool_use_id":"a_1","type":"tool_result","content":"CC's copy"}`)}
		msgs, _, _, err := ConvertPiMessages(decodeMessages(t, `[
			{"role":"assistant","provider":"claude-bridge","content":[{"type":"toolCall","id":"a:1","name":"read","arguments":{}}]},
			{"role":"toolResult","toolCallId":"a:1","content":"pi's copy"}]`), nil, recorded)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(msgs[1].Content)
		if err != nil || string(raw) != `[{"tool_use_id":"a_1","type":"tool_result","content":"CC's copy"}]` {
			t.Fatalf("got %s, %v", raw, err)
		}
		if repaired := ccsession.RepairToolPairing(msgs); len(repaired) != 2 || !reflect.DeepEqual(repaired[1], msgs[1]) {
			t.Fatalf("the repair did not keep the raw block paired: %#v", repaired)
		}
	})
}
