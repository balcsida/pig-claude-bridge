package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccsession"
)

// --- unit-prompt-blocks.mjs ---

func textBlock(text string) map[string]any { return map[string]any{"type": "text", "text": text} }

func imageBlock(data string) map[string]any {
	return map[string]any{"type": "image", "mimeType": "image/png", "data": data}
}

func base64Image(data string) map[string]any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": data}}
}

func blockMsg(blocks ...any) map[string]any { return map[string]any{"role": "user", "content": blocks} }

func TestExtractUserPromptBlocks(t *testing.T) {
	b, _, _ := newTestBridge(t, true)
	t.Run("keeps images and text from the trailing run of user messages", func(t *testing.T) {
		got, err := b.extractUserPromptBlocks(msgs(
			blockMsg(textBlock("describe this"), imageBlock("aW1hZ2U=")),
			map[string]any{"role": "user", "content": "(attachment preview: [#image 1])"},
		))
		want := []any{textBlock("describe this"), base64Image("aW1hZ2U="), textBlock("(attachment preview: [#image 1])")}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("does not reach past the current user turn", func(t *testing.T) {
		got, err := b.extractUserPromptBlocks(msgs(
			blockMsg(imageBlock("b2xk")),
			map[string]any{"role": "assistant", "content": []any{textBlock("done")}},
			map[string]any{"role": "user", "content": "next turn"},
		))
		if err != nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("skips malformed image blocks instead of throwing", func(t *testing.T) {
		got, err := b.extractUserPromptBlocks(msgs(blockMsg(
			textBlock("look"),
			map[string]any{"type": "image", "mimeType": "image/png"},
			imageBlock("aW1hZ2U="),
		)))
		want := []any{textBlock("look"), base64Image("aW1hZ2U=")}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("throws a legible error on off-type content", func(t *testing.T) {
		_, err := b.extractUserPromptBlocks(msgs(map[string]any{"role": "user", "content": nil}))
		if err == nil || !strings.Contains(err.Error(), "content must be a string or block array, got") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestHistoryPromptSplit(t *testing.T) {
	// The turn boundary is computed once and both halves derive from it, so a message
	// can never be replayed as history and resent as the prompt.
	t.Run("does not replay the current turn as session history", func(t *testing.T) {
		b, claudeDir, _ := newTestBridge(t, false)
		cwd := t.TempDir()
		messages := msgs(
			map[string]any{"role": "user", "content": "earlier question", "timestamp": 1},
			map[string]any{"role": "assistant", "content": []any{textBlock("earlier answer")}, "timestamp": 2},
			// The current turn: the image-bearing message plus an extension's trailing
			// display-only message (issue #34).
			blockMsg(textBlock("describe this"), imageBlock("aW1hZ2U=")),
			map[string]any{"role": "user", "content": "(attachment preview: [#image 1])", "timestamp": 4},
		)
		res, err := b.syncSharedSession(nil, "", messages, nil, cwd, "claude-haiku-4-5", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		history, err := os.ReadFile(ccsession.SessionPath(claudeDir, cwd, res.SessionID))
		if err != nil {
			t.Fatalf("syncSharedSession should have written a session file: %v", err)
		}
		blocks, _ := b.extractUserPromptBlocks(messages)
		prompt, _ := json.Marshal(blocks)
		if !strings.Contains(string(prompt), "describe this") {
			t.Error("the image-bearing message belongs in the prompt")
		}
		if strings.Contains(string(history), "describe this") {
			t.Error("and must not also be replayed as history")
		}
		if !strings.Contains(string(history), "earlier question") {
			t.Error("genuinely prior turns still become history")
		}
	})
}

// --- unit-compaction-coexistence.mjs ---

// The TypeScript drives a real pi session, extension runner and native summarizer;
// PiG has no counterpart in this test, so the adaptation asserts the same contract
// at the bridge's boundary: the bridge serves each summary on an isolated process
// (never a provider query), never owns the compaction (its handlers return
// nothing), and records the rewrite only when a compaction completed.
func TestBridgeLeavesCompactionAndBranchSummaryOwnershipToPiAndOtherExtensions(t *testing.T) {
	t.Run("the before-compact and before-tree hooks only remember the session", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		host := &fakeHost{sessionID: "coexistence"}
		h.b.OnSessionBeforeCompact(host)
		if id, ok := h.b.summarySessionFor(); !ok || id != "coexistence" {
			t.Fatalf("summary session = %q %t", id, ok)
		}
		h.b.OnSessionBeforeTree(&fakeHost{sessionID: "tree"})
		if id, _ := h.b.summarySessionFor(); id != "tree" {
			t.Fatalf("summary session = %q", id)
		}
		h.b.OnSessionShutdown(host)
		if len(h.spawns()) != 0 {
			t.Fatal("no process may start")
		}
	})

	owners := []struct {
		name string
		// summaries is how many one-off summarizer calls the compaction makes; completed
		// says whether pi then observes session_compact.
		summaries int
		completed bool
	}{
		{"extension", 0, true},
		{"native", 2, true},
		{"declining-extension", 2, true},
		{"cancel", 0, false},
		{"error", 1, false},
	}
	for _, o := range owners {
		t.Run("compaction owner: "+o.name, func(t *testing.T) {
			h := newProviderHarness(t, nil)
			host := &fakeHost{sessionID: "pi-compaction"}
			h.b.OnSessionBeforeCompact(host)
			for i := 0; i < o.summaries; i++ {
				h.script(replies("summary"))
				stream, err := h.b.StreamSimple(context.Background(), host, testModel,
					map[string]any{"systemPrompt": "summarization prompt", "messages": msgs(userMsg("summarize"))},
					map[string]any{"sessionId": "pi-compaction", "cacheRetention": "none"})
				if err != nil {
					t.Fatal(err)
				}
				finalOf(t, stream)
			}
			if o.completed {
				h.b.OnSessionCompact(host, "session_compact:manual:willRetry=false")
			}
			// Every summary is one isolated process: no session persisted, no tools, closed.
			spawns := h.spawns()
			if len(spawns) != o.summaries {
				t.Fatalf("spawns = %d, want %d isolated calls", len(spawns), o.summaries)
			}
			for _, s := range spawns {
				if !s.opts.NoSessionPersistence || len(s.opts.Tools) != 0 || !s.opts.ToolsSet {
					t.Fatalf("opts = %+v, want persistSession false and tools []", s.opts)
				}
				if _, closes, _ := s.client.counts(); closes == 0 {
					t.Fatal("an isolated client was left open")
				}
			}
			if got := h.b.historyRewrittenFor("pi-compaction"); got != o.completed {
				t.Fatalf("history rewrite recorded = %t, want %t", got, o.completed)
			}
			_, pending := h.b.summarySessionFor()
			if pending == o.completed {
				t.Fatalf("summary session pending = %t after a compaction that completed = %t", pending, o.completed)
			}
		})
	}
}

// --- the event hooks ---

func TestEventHooks(t *testing.T) {
	t.Run("session_start remembers the session's cwd", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		host := &fakeHost{sessionID: "s1", cwd: "/agents/Martin"}
		b.OnSessionStart(host, "startup", "")
		if got := b.sessionCwdFor("s1"); got != "/agents/Martin" {
			t.Fatalf("cwd = %q", got)
		}
	})
	t.Run("switching pi sessions retains every other session's mirror and rewrite mark", func(t *testing.T) {
		for _, reason := range []string{"new", "resume", "fork", "startup", "reload"} {
			b, _, _ := newTestBridge(t, false)
			b.setSessionStateFor("pi-a", testState("cc-a"))
			b.markRebuildForSession("pi-a", "test")
			b.OnSessionStart(&fakeHost{sessionID: "pi-b"}, reason, "")
			if b.sessionStateFor("pi-a") == nil || !b.historyRewrittenFor("pi-a") {
				t.Fatalf("%s: another session's state was dropped", reason)
			}
		}
	})
	t.Run("session_compact and session_tree arm the rebuild for the rewriting session only", func(t *testing.T) {
		for _, fire := range []func(*Bridge, Host){
			func(b *Bridge, h Host) { b.OnSessionCompact(h, "session_compact:threshold:willRetry=false") },
			(*Bridge).OnSessionTree,
		} {
			b, _, _ := newTestBridge(t, false)
			b.setSessionStateFor("pi-a", testState("cc-a"))
			b.setSessionStateFor("pi-b", testState("cc-b"))
			b.rememberSummarySession("pi-a")
			fire(b, &fakeHost{sessionID: "pi-a"})
			if !b.sessionStateFor("pi-a").DirtyTail || b.sessionStateFor("pi-b").DirtyTail || !b.historyRewrittenFor("pi-a") {
				t.Fatal("only the compacting session is marked")
			}
			if _, pending := b.summarySessionFor(); pending {
				t.Fatal("the summary operation is over")
			}
		}
	})
	t.Run("session_compact logs the reason and retry state in its tag", func(t *testing.T) {
		b, _, agentDir := newTestBridge(t, true)
		b.setSessionStateFor("pi-a", testState("cc-a-12345678"))
		b.OnSessionCompact(&fakeHost{sessionID: "pi-a"}, "session_compact:threshold:willRetry=false")
		if log := readDebugLog(t, agentDir); !strings.Contains(log, "session_compact:threshold:willRetry=false: marking dirtyTail on session cc-a-123") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("session_compact arms a parked query so its tool result is discarded", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		q := b.addContext("pi-a")
		b.OnSessionCompact(&fakeHost{sessionID: "pi-a"}, "session_compact:threshold:willRetry=false")
		if !b.isStale(q) {
			t.Fatal("the parked query must be armed")
		}
	})
	t.Run("session_shutdown forgets the cwd and sync lock, keeps the mirror and names a leak", func(t *testing.T) {
		b, _, agentDir := newTestBridge(t, true)
		host := &fakeHost{sessionID: "s9", cwd: "/x"}
		b.OnSessionStart(host, "startup", "")
		b.setSessionStateFor("s9", testState("cc"))
		b.lockSync("s9")()
		b.addContext("s9")
		b.OnSessionShutdown(host)
		if got := b.sessionCwdFor("s9"); got == "/x" {
			t.Fatal("the cwd must be forgotten")
		}
		b.mu.Lock()
		_, lock := b.syncLocks["s9"]
		b.mu.Unlock()
		if lock || b.sessionStateFor("s9") == nil {
			t.Fatal("the lock entry must be gone and the mirror kept")
		}
		if log := readDebugLog(t, agentDir); !strings.Contains(log, "WARNING: session_shutdown left a context with no query — pendingToolCalls=0 promptStream=false") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("a clean shutdown reports no leak", func(t *testing.T) {
		b, _, agentDir := newTestBridge(t, true)
		b.OnSessionShutdown(&fakeHost{sessionID: "clean"})
		log, _ := os.ReadFile(filepath.Join(agentDir, "claude-bridge.log")) // absent when nothing was logged
		if strings.Contains(string(log), "left state behind") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("a panicking host never escapes an entry point", func(t *testing.T) {
		b, _, agentDir := newTestBridge(t, true)
		host := explodingHost{}
		b.OnSessionStart(host, "new", "")
		b.OnBeforeAgentStart(nil)
		b.OnAgentStart(host)
		b.OnSessionBeforeCompact(host)
		b.OnSessionBeforeTree(host)
		b.OnSessionCompact(host, "session_compact")
		b.OnSessionTree(host)
		b.OnSessionShutdown(host)
		if log := readDebugLog(t, agentDir); strings.Count(log, "recovered from panic: boom") < 7 {
			t.Fatalf("log:\n%s", log)
		}
	})
}

// explodingHost panics on every call.
type explodingHost struct{}

func (explodingHost) Notify(string, string)         { panic("boom") }
func (explodingHost) SessionID() (string, error)    { panic("boom") }
func (explodingHost) Cwd() string                   { panic("boom") }
func (explodingHost) AgentDir() string              { panic("boom") }
func (explodingHost) ConfigDirName() string         { panic("boom") }
func (explodingHost) SystemPrompt() (string, error) { panic("boom") }
func (explodingHost) Mode() string                  { panic("boom") }

// Claude Code parked at a tool call does not exit when its stdin ends (it keeps
// calling the API), so session_shutdown must kill it. The fake ignores SIGTERM too:
// only the kill on shutdown ends it within the wait.
func TestSessionShutdownKillsLiveClaudeCodeChildren(t *testing.T) {
	script := filepath.Join(t.TempDir(), "park.jsonl")
	if err := os.WriteFile(script, []byte(`{"type":"system","subtype":"init","session_id":"cc-shutdown"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeClaude(t, "FAKECLAUDE_SCRIPT="+script, "FAKECLAUDE_HOLD=1", "FAKECLAUDE_IGNORE_TERM=1")
	h := newProviderHarness(t, func(d *Deps) { d.Spawn = fake.spawn })
	h.host.sessionID = "pi-shutdown"
	stream := h.call(context.Background(), "pi-shutdown", msgs(userMsg("hi")))
	p := receive(t, fake.started, "Claude Code to start")
	h.liveFor("pi-shutdown")
	h.b.OnSessionShutdown(h.host)
	gone(t, p)
	// The session's own query is closed first (its progress kept), which ends its turn.
	if reply := finalOf(t, stream); reply["stopReason"] != "error" || reply["errorMessage"] != "Conversation replaced" {
		t.Fatalf("reply = %v", reply)
	}
}
