package bridge

import (
	"strings"
	"testing"
)

// Each request ends with the trailing user messages it sends; the next request's
// history says whether pi kept them (pi-claude-bridge #246).
func TestNoticeDroppedTurn(t *testing.T) {
	notices := func(t *testing.T, requests ...[]map[string]any) []string {
		b, _, _ := newTestBridge(t, false)
		host := &fakeHost{}
		for _, r := range requests {
			b.noticeDroppedTurn(host, "pi", r)
		}
		return host.noticeList()
	}
	appended := func(retries int) [][]map[string]any {
		todo := userMsg("Current todo: #1 read files (0/3 done).")
		history := msgs(userMsg("go"))
		var requests [][]map[string]any
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			request := append(append([]map[string]any(nil), history...), todo)
			for range retries {
				requests = append(requests, request)
			}
			history = append(history, toolCallMsg(id), toolResultMsg(id))
		}
		return requests
	}

	t.Run("warns once when a message appended to every request never stays in history", func(t *testing.T) {
		seen := notices(t, appended(1)...)
		if len(seen) != 1 || !strings.Contains(seen[0], `"Current todo: #1 read files (0/3 done)."`) {
			t.Fatalf("notices = %q", seen)
		}
	})
	t.Run("retries neither reset the streak nor repeat its warning", func(t *testing.T) {
		if seen := notices(t, appended(2)...); len(seen) != 1 {
			t.Fatalf("notices = %q", seen)
		}
	})
	t.Run("stays quiet when pi keeps prompts and steers, and on retries", func(t *testing.T) {
		turn1 := msgs(userMsg("go"))
		turn2 := append(turn1[:1:1], toolCallMsg("a"), toolResultMsg("a"), userMsg("steer"))
		turn3 := append(turn2[:4:4], toolCallMsg("b"), toolResultMsg("b"))
		turn4 := append(turn3[:6:6], sayMsg("done"), userMsg("next"))
		if seen := notices(t, turn1, turn2, turn2, turn3, turn4, turn4); len(seen) != 0 {
			t.Fatalf("notices = %q", seen)
		}
	})
	t.Run("a rewrite resets the streak", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		host := &fakeHost{}
		requests := appended(1)
		for i, r := range requests {
			if i == 2 {
				b.mu.Lock()
				b.historyRewritten["pi"] = struct{}{}
				b.mu.Unlock()
			}
			b.noticeDroppedTurn(host, "pi", r)
			b.clearRewriteMark("pi")
		}
		if seen := host.noticeList(); len(seen) != 0 {
			t.Fatalf("notices = %q", seen)
		}
	})
}
