package bridge

import (
	"context"
	"testing"
)

// The turn's prompt is written into the session file, for Claude Code to resume, when
// the history before it ends at a prompt or a tool result (pi-claude-bridge #274).
func TestInlinePromptDelivery(t *testing.T) {
	afterResult := func(prompt map[string]any) []map[string]any {
		return msgs(userMsg("read a"), toolCallMsg("toolu_1"), toolResultMsg("toolu_1"), prompt)
	}
	spawned := func(t *testing.T, h *providerHarness, history []map[string]any) *spawn {
		t.Helper()
		if reply := finalOf(t, h.call(context.Background(), "pi-inline", history, readTool)); reply["stopReason"] != "stop" {
			t.Fatalf("reply = %v", reply)
		}
		return h.lastSpawn()
	}

	t.Run("a message after an unparked tool result is written inline, and the next turn reuses the session", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(answers("cc-inline", "ok"))
		history := afterResult(userMsg("follow up"))
		s := spawned(t, h, history)
		if got := h.inlinePrompt(s); got != "follow up" {
			t.Fatalf("inline prompt = %q", got)
		}
		h.waitLive(0)
		// The recording covers the inline prompt and the reply, so nothing is imported again.
		h.script(answersPrompt("cc-inline", "two"))
		next := spawned(t, h, append(history, sayMsg("ok"), userMsg("again")))
		if next.opts.Resume != ccSession(s) || next.opts.ForkSession || next.opts.ResumeInterruptedTurn {
			t.Fatalf("the next turn must reuse the session and take its prompt on stdin: %+v", next.opts)
		}
	})

	stdin := func(name string, mutate func(*providerHarness), history []map[string]any) {
		t.Run(name, func(t *testing.T) {
			h := newProviderHarness(t, nil)
			if mutate != nil {
				mutate(h)
			}
			h.script(answersPrompt("cc-stdin", "ok"))
			if s := spawned(t, h, history); s.opts.ResumeInterruptedTurn || len(s.client.writes()) != 1 {
				t.Fatalf("ResumeInterruptedTurn=%t, stdin writes=%d", s.opts.ResumeInterruptedTurn, len(s.client.writes()))
			}
		})
	}
	stdin("an ordinary prompt after a reply goes to stdin", nil, msgs(userMsg("hi"), sayMsg("hello"), userMsg("next")))
	stdin("a first prompt goes to stdin", nil, msgs(userMsg("hi")))
	stdin("text Claude Code reads as its own transcript marker goes to stdin", nil, afterResult(userMsg("/compact")))
	stdin("an unmatched tool result is dropped, leaving a reply as the tail", nil,
		msgs(userMsg("read"), sayMsg("answer"), toolResultMsg("unmatched"), userMsg("follow up")))
	// Claude Code drops a reply with no visible text and no tool call on load (#305).
	stdin("a thinking-only reply after a visible one is not a tail to resume at", nil,
		msgs(userMsg("hi"), sayMsg("hello"), assistantMsg([]any{map[string]any{"type": "thinking", "thinking": "silent", "thinkingSignature": "sig"}}, "stop"), userMsg("next")))
	stdin("a Claude Code older than the proven version keeps the stdin path", func(h *providerHarness) {
		h.exe = writeStubClaude(t, "2.1.320")
		h.b.deps.Config.Provider.PathToClaudeCodeExecutable = &h.exe
	}, afterResult(userMsg("follow up")))
}

func TestCanResumeInline(t *testing.T) {
	for prompt, want := range map[string]bool{
		"follow up":                                  true,
		"[Your context was compacted.]":              true,
		"  /compact":                                 false,
		"[Request interrupted by user]":              false,
		"[Request interrupted by user for tool use]": false,
		"<bash-input>ls</bash-input>":                false,
		"<local-command-stdout>x":                    false,
		"see <command-name> in the middle":           true,
	} {
		if got := canResumeInline(prompt); got != want {
			t.Errorf("canResumeInline(%q) = %t, want %t", prompt, got, want)
		}
	}
	blocks := []any{map[string]any{"type": "text", "text": "ok"}, map[string]any{"type": "text", "text": "/last text decides"}, map[string]any{"type": "image"}}
	if canResumeInline(blocks) {
		t.Error("blocks are judged by their last text")
	}
}
