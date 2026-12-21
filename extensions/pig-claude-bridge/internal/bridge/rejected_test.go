package bridge

import (
	"context"
	"strings"
	"testing"
)

// Claude Code rejects a tool call itself (a permissions.deny rule, a PreToolUse hook,
// input that is not JSON) without calling the bridge's MCP handler (pi-claude-bridge #218).
func TestCCRejectedToolCall(t *testing.T) {
	const denied = "Permission to use mcp__custom-tools__read has been denied."
	call := toolUse("toolu_1", "mcp__custom-tools__read", map[string]any{"path": "a"})
	rejection := toolResultEcho("toolu_1")
	rejection["message"] = map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": true, "content": denied + "\n"}}}
	ctx := context.Background()

	t.Run("before pi gets the call, the turn fails with what Claude Code said", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(func(s *spawn) {
			frames := toolUseMessage("msg_1", call)
			s.client.emit(initFrame(s, "cc-1"))
			s.client.emit(frames[:len(frames)-2]...) // Claude Code answers before the message ends
			s.client.emit(rejection)
		})
		got := finalOf(t, h.call(ctx, "pi", msgs(userMsg("go")), readTool))
		want := `Claude Code rejected pi's tool call "read" before pi started running it. Claude Code said: "` + denied + `"`
		if got["stopReason"] != "error" || got["errorMessage"] != want {
			t.Fatalf("turn = %v: %v", got["stopReason"], got["errorMessage"])
		}
		h.waitLive(0)
	})

	t.Run("while pi runs the call, its result fails the turn and the next prompt starts clean", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(func(s *spawn) {
			s.client.emit(initFrame(s, "cc-1"))
			s.client.emit(toolUseMessage("msg_1", call)...)
		})
		history := msgs(userMsg("go"))
		first := finalOf(t, h.call(ctx, "pi", history, readTool))
		if first["stopReason"] != "toolUse" {
			t.Fatalf("first turn = %v", first["stopReason"])
		}
		h.lastSpawn().client.emit(rejection)
		h.waitLive(0)
		history = append(history, first, toolResultMsg("toolu_1"))
		got := finalOf(t, h.call(ctx, "pi", history, readTool))
		if got["stopReason"] != "error" || !strings.Contains(str(got["errorMessage"]), `"read" after pi had started running it. Claude Code said: "`+denied) {
			t.Fatalf("turn = %v: %v", got["stopReason"], got["errorMessage"])
		}
		// The rejection was taken: the same history now starts a fresh query.
		h.script(func(s *spawn) { s.client.emit(initFrame(s, "cc-2")); finish(s, "recovered") })
		if again := finalOf(t, h.call(ctx, "pi", history, readTool)); again["stopReason"] != "stop" {
			t.Fatalf("retry = %v: %v", again["stopReason"], again["errorMessage"])
		}
	})

	t.Run("a new run drops a rejection its session never consumed", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.b.rejectedToolCalls["pi"] = rejectedToolCall{toolCallID: "toolu_1", err: "x"}
		h.host.sessionID = "pi"
		h.b.OnAgentStart(h.host)
		if _, ok := h.b.takeRejectedToolCall("pi"); ok {
			t.Fatal("the rejection outlived agent_start")
		}
	})
}
